// LegacyBrowser engine: runs on the phone and acts as a "security gateway"
// for the old Android 4 WebView. It fetches pages with modern TLS, current
// root certificates and DNS-over-HTTPS, strips all scripts and active content,
// re-encodes images and rewrites every link back through itself, so the old
// browser engine only ever renders sanitized HTML from 127.0.0.1.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

const userAgent = "Mozilla/5.0 (Android 10; Mobile; rv:140.0) Gecko/140.0 Firefox/140.0"

type Server struct {
	prefix string // "/<token>"
	port   int

	page   *http.Client // no automatic redirects: we hand them to the WebView
	follow *http.Client // follows redirects (images, CSS, downloads)
	jar    *resetJar
	images *imageCache

	mu        sync.Mutex
	mode      string // normal | simple | reader
	plainHTTP map[string]bool
}

func main() {
	listen := flag.String("listen", "127.0.0.1:0", "listen address")
	dns := flag.String("dns", "", "comma separated fallback DNS servers")
	flag.Parse()

	setupSystemDNS(*dns)
	token := os.Getenv("LEGACY_TOKEN")
	if token == "" {
		token = "dev"
	}

	jar := newResetJar()
	doh := newDoH()
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           doh.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   20 * time.Second,
		ResponseHeaderTimeout: 45 * time.Second,
		IdleConnTimeout:       60 * time.Second,
		MaxIdleConnsPerHost:   4,
	}
	s := &Server{
		prefix:    "/" + token,
		jar:       jar,
		images:    newImageCache(24 << 20),
		mode:      "normal",
		plainHTTP: map[string]bool{},
	}
	s.page = &http.Client{Transport: tr, Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	s.follow = &http.Client{Transport: tr, Jar: jar}

	port := 0
	if _, p, err := net.SplitHostPort(*listen); err == nil {
		port, _ = strconv.Atoi(p)
	}
	ln, err := listenLocal(port)
	if err != nil {
		fmt.Println("FATAL listen:", err)
		os.Exit(1)
	}
	s.port = ln.Addr().(*net.TCPAddr).Port
	fmt.Printf("ENGINE_READY %d\n", s.port)
	for {
		err := http.Serve(ln, s)
		fmt.Println("http server stopped, restarting:", err)
		time.Sleep(time.Second)
	}
}

// ---------------------------------------------------------------- routing

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, s.prefix+"/") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch strings.TrimPrefix(r.URL.Path, s.prefix) {
	case "/v":
		s.view(w, r)
	case "/g":
		s.formGet(w, r)
	case "/i":
		s.image(w, r)
	case "/c":
		s.css(w, r)
	case "/raw":
		s.raw(w, r)
	case "/home":
		s.home(w, r)
	case "/set":
		s.set(w, r)
	case "/clear":
		s.jar.reset()
		s.mu.Lock()
		s.plainHTTP = map[string]bool{}
		s.mu.Unlock()
		s.images.clear()
		w.Write([]byte("ok"))
	case "/status":
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ok":true,"mode":%q}`, s.getMode())
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) getMode() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode
}

func (s *Server) set(w http.ResponseWriter, r *http.Request) {
	switch m := r.URL.Query().Get("mode"); m {
	case "normal", "simple", "reader":
		s.mu.Lock()
		s.mode = m
		s.mu.Unlock()
	}
	w.Write([]byte("ok"))
}

// Links that the WebView follows. All of them stay on 127.0.0.1.
func (s *Server) viewLink(u string) string  { return s.prefix + "/v?u=" + url.QueryEscape(u) }
func (s *Server) imageLink(u string) string { return s.prefix + "/i?u=" + url.QueryEscape(u) }
func (s *Server) cssLink(u string) string   { return s.prefix + "/c?u=" + url.QueryEscape(u) }
func (s *Server) rawLink(u string) string   { return s.prefix + "/raw?u=" + url.QueryEscape(u) }

// parseTarget validates the u= parameter: only http(s), never this device.
func parseTarget(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("keine Adresse angegeben")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("ungültige Adresse: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("Adressen vom Typ %q werden nicht unterstützt", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return nil, errors.New("ungültige Adresse")
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return nil, errors.New("Zugriff auf dieses Gerät ist gesperrt")
	}
	if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsUnspecified()) {
		return nil, errors.New("Zugriff auf dieses Gerät ist gesperrt")
	}
	u.Fragment = ""
	return u, nil
}

func (s *Server) newRequest(ctx context.Context, method string, u *url.URL, body io.Reader, referer string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept-Language", "de-DE,de;q=0.9,en;q=0.7")
	req.Header.Set("DNT", "1")
	req.Header.Set("Sec-GPC", "1")
	if referer != "" {
		if ru, err := url.Parse(referer); err == nil && !(ru.Scheme == "https" && u.Scheme == "http") {
			req.Header.Set("Referer", ru.Scheme+"://"+ru.Host+"/") // origin only
		}
	}
	return req, nil
}

// ---------------------------------------------------------------- pages

func (s *Server) view(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	target, err := parseTarget(q.Get("u"))
	if err != nil {
		s.errorPage(w, http.StatusBadRequest, "Adresse ungültig", err.Error(), "")
		return
	}

	// HTTPS-only: try the encrypted version first, warn before plain HTTP.
	if target.Scheme == "http" && q.Get("insecure") != "1" && !s.allowedPlain(target.Host) {
		secure := *target
		secure.Scheme = "https"
		ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
		req, _ := s.newRequest(ctx, "GET", &secure, nil, "")
		resp, err := s.page.Do(req)
		cancel()
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 500 {
				http.Redirect(w, r, s.viewLink(secure.String()), http.StatusFound)
				return
			}
		}
		s.plainWarning(w, target)
		return
	}
	if target.Scheme == "http" && q.Get("insecure") == "1" {
		s.mu.Lock()
		s.plainHTTP[target.Host] = true
		s.mu.Unlock()
	}

	method := "GET"
	var body io.Reader
	if r.Method == http.MethodPost {
		method = "POST"
		body = http.MaxBytesReader(w, r.Body, 8<<20)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 90*time.Second)
	defer cancel()
	req, err := s.newRequest(ctx, method, target, body, q.Get("r"))
	if err != nil {
		s.errorPage(w, 400, "Anfrage fehlgeschlagen", err.Error(), "")
		return
	}
	if method == "POST" {
		req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
		req.Header.Set("Origin", target.Scheme+"://"+target.Host)
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	resp, err := s.page.Do(req)
	if err != nil {
		s.fetchError(w, target, err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if loc, err := resp.Location(); err == nil {
			code := http.StatusFound
			if resp.StatusCode == 307 || resp.StatusCode == 308 {
				code = resp.StatusCode // keep POST
			}
			http.Redirect(w, r, s.viewLink(loc.String()), code)
			return
		}
	}

	ctype := resp.Header.Get("Content-Type")
	mt, _, _ := mime.ParseMediaType(ctype)
	switch {
	case mt == "" || mt == "text/html" || mt == "application/xhtml+xml":
		s.renderHTML(w, resp, target, q.Get("m"))
	case strings.HasPrefix(mt, "image/"):
		s.imagePage(w, target)
	case mt == "text/plain" || mt == "application/json" || mt == "text/csv" || mt == "text/xml" || mt == "application/xml":
		s.textPage(w, resp, target)
	default:
		// PDFs, archives, media...: hand over to the app's downloader
		http.Redirect(w, r, s.rawLink(target.String()), http.StatusFound)
	}
}

func (s *Server) allowedPlain(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.plainHTTP[host]
}

// GET forms: the target URL travels in __u, the other fields become its query.
func (s *Server) formGet(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	target, err := parseTarget(q.Get("__u"))
	if err != nil {
		s.errorPage(w, 400, "Formular ungültig", err.Error(), "")
		return
	}
	q.Del("__u")
	target.RawQuery = q.Encode()
	http.Redirect(w, r, s.viewLink(target.String()), http.StatusFound)
}

// raw streams a file unchanged as a download (never rendered by the WebView).
func (s *Server) raw(w http.ResponseWriter, r *http.Request) {
	target, err := parseTarget(r.URL.Query().Get("u"))
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	req, _ := s.newRequest(r.Context(), "GET", target, nil, "")
	resp, err := s.follow.Do(req)
	if err != nil {
		http.Error(w, friendlyError(err), 502)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		http.Error(w, resp.Status, resp.StatusCode)
		return
	}
	name := ""
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		name = params["filename"]
	}
	if name == "" {
		name = path.Base(resp.Request.URL.Path)
	}
	if name == "" || name == "/" || name == "." {
		name = "download"
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	if resp.ContentLength > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	io.Copy(w, resp.Body)
}
