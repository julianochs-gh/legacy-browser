package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/publicsuffix"
)

// ---------------------------------------------------------------- cookies

// resetJar is a cookie jar that can be wiped ("Cookies löschen").
type resetJar struct {
	mu  sync.RWMutex
	jar *cookiejar.Jar
}

func newResetJar() *resetJar {
	j := &resetJar{}
	j.reset()
	return j
}

func (j *resetJar) reset() {
	n, _ := cookiejar.New(&cookiejar.Options{PublicSuffixList: publicsuffix.List})
	j.mu.Lock()
	j.jar = n
	j.mu.Unlock()
}

func (j *resetJar) SetCookies(u *url.URL, c []*http.Cookie) {
	j.mu.RLock()
	defer j.mu.RUnlock()
	j.jar.SetCookies(u, c)
}

func (j *resetJar) Cookies(u *url.URL) []*http.Cookie {
	j.mu.RLock()
	defer j.mu.RUnlock()
	return j.jar.Cookies(u)
}

// ---------------------------------------------------------------- DNS

// Android has no /etc/resolv.conf; give Go's resolver real servers to ask.
// Only used as a fallback when DNS-over-HTTPS is unavailable.
func setupSystemDNS(list string) {
	var servers []string
	for _, s := range strings.Split(list, ",") {
		s = strings.TrimSpace(s)
		if net.ParseIP(s) != nil {
			servers = append(servers, s)
		}
	}
	servers = append(servers, "9.9.9.9", "1.1.1.1", "8.8.8.8")
	var next uint32
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 4 * time.Second}
			start := int(atomic.AddUint32(&next, 1))
			var lastErr error
			for i := range servers {
				c, err := d.DialContext(ctx, network, net.JoinHostPort(servers[(start+i)%len(servers)], "53"))
				if err == nil {
					return c, nil
				}
				lastErr = err
			}
			return nil, lastErr
		},
	}
}

// DoH resolves names over encrypted DNS-over-HTTPS (Quad9, Cloudflare, Google),
// so nobody on the network can see or forge the lookups.
type DoH struct {
	client *http.Client
	mu     sync.Mutex
	cache  map[string]dohEntry
	dialer net.Dialer
}

type dohEntry struct {
	ips     []string
	expires time.Time
}

// The resolvers are addressed by IP, so no DNS is needed to reach them;
// their certificates are valid for those IPs.
var dohServers = []string{
	"https://1.1.1.1/dns-query",
	"https://9.9.9.9:5053/dns-query",
	"https://8.8.8.8/resolve",
}

func newDoH() *DoH {
	d := &DoH{cache: map[string]dohEntry{}, dialer: net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}}
	d.client = &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			DialContext:         d.dialer.DialContext,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
			ForceAttemptHTTP2:   true,
			MaxIdleConnsPerHost: 2,
			IdleConnTimeout:     90 * time.Second,
		},
	}
	return d
}

func (d *DoH) lookup(ctx context.Context, host string) ([]string, error) {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	d.mu.Lock()
	if e, ok := d.cache[host]; ok && time.Now().Before(e.expires) {
		d.mu.Unlock()
		return e.ips, nil
	}
	d.mu.Unlock()

	var lastErr error
	for _, typ := range []string{"A", "AAAA"} {
		for _, srv := range dohServers {
			ips, ttl, err := d.query(ctx, srv, host, typ)
			if err != nil {
				var dnsErr *net.DNSError
				if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
					return nil, err
				}
				lastErr = err
				continue
			}
			if len(ips) == 0 {
				break // authoritative "no records of this type"
			}
			if ttl < 60 {
				ttl = 60
			}
			d.mu.Lock()
			d.cache[host] = dohEntry{ips: ips, expires: time.Now().Add(time.Duration(ttl) * time.Second)}
			d.mu.Unlock()
			return ips, nil
		}
	}
	if lastErr == nil {
		lastErr = &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return nil, lastErr
}

func (d *DoH) query(ctx context.Context, server, host, typ string) ([]string, uint32, error) {
	u := server + "?name=" + url.QueryEscape(host) + "&type=" + typ
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/dns-json")
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, 0, fmt.Errorf("DoH %s: %s", server, resp.Status)
	}
	var out struct {
		Status int
		Answer []struct {
			Type int    `json:"type"`
			TTL  uint32 `json:"TTL"`
			Data string `json:"data"`
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, 0, err
	}
	if out.Status == 3 { // NXDOMAIN
		return nil, 0, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	if out.Status != 0 {
		return nil, 0, fmt.Errorf("DoH status %d", out.Status)
	}
	want := 1
	if typ == "AAAA" {
		want = 28
	}
	var ips []string
	var ttl uint32 = 3600
	for _, a := range out.Answer {
		if a.Type == want && net.ParseIP(a.Data) != nil {
			ips = append(ips, a.Data)
			if a.TTL < ttl {
				ttl = a.TTL
			}
		}
	}
	return ips, ttl, nil
}

// DialContext resolves via DoH (falling back to plain DNS) and connects.
func (d *DoH) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if net.ParseIP(host) != nil {
		return d.dialer.DialContext(ctx, network, addr)
	}
	ips, err := d.lookup(ctx, host)
	if err != nil {
		var dnsErr *net.DNSError
		if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
			return nil, err
		}
		fmt.Println("DoH failed, using plain DNS:", err)
		ips, err = net.DefaultResolver.LookupHost(ctx, host)
		if err != nil {
			return nil, err
		}
	}
	var lastErr error
	for _, ip := range ips {
		if p := net.ParseIP(ip); p != nil && (p.IsLoopback() || p.IsUnspecified()) {
			lastErr = errors.New("Adresse zeigt auf dieses Gerät – gesperrt")
			continue
		}
		c, err := d.dialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
		if err == nil {
			return c, nil
		}
		lastErr = err
	}
	return nil, lastErr
}
