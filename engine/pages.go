package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"

	readability "github.com/go-shiori/go-readability"
)

const pageCSS = `body{font-family:sans-serif;margin:0;padding:16px;color:#222;background:#fafafa;line-height:1.45}
h1{font-size:22px;margin:8px 0 12px}p{margin:8px 0}a{color:#0645ad}
.box{background:#fff;border:1px solid #ddd;border-radius:6px;padding:14px;margin:12px 0}
.warn{border-color:#e0a000;background:#fff8e1}.err{border-color:#d33;background:#fff0f0}
.btn{display:inline-block;padding:10px 14px;margin:6px 6px 0 0;background:#1a73e8;color:#fff;text-decoration:none;border-radius:4px}
.btn.grey{background:#777}.small{font-size:13px;color:#666}
input[type=text],input[type=search]{width:100%;font-size:18px;padding:8px;box-sizing:border-box}
input[type=submit]{font-size:17px;padding:8px 14px;margin-top:8px}
ul.q{padding-left:18px}ul.q li{margin:6px 0}`

func (s *Server) writePage(w http.ResponseWriter, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!DOCTYPE html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>%s</title><style>%s</style></head><body>%s</body></html>`,
		html.EscapeString(title), pageCSS, body)
}

func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	ddg := "https://html.duckduckgo.com/html/"
	mojeek := "https://www.mojeek.com/search"
	link := func(label, u string) string {
		return `<li><a href="` + html.EscapeString(s.viewLink(u)) + `">` + label + `</a></li>`
	}
	body := `<h1>LegacyBrowser</h1>
<form action="` + s.prefix + `/g" method="get" class="box">
<input type="hidden" name="__u" value="` + ddg + `">
<input type="search" name="q" placeholder="Suchen mit DuckDuckGo…">
<input type="submit" value="Suchen">
</form>
<form action="` + s.prefix + `/g" method="get" class="box">
<input type="hidden" name="__u" value="` + mojeek + `">
<input type="search" name="q" placeholder="Alternativ: Suchen mit Mojeek…">
<input type="submit" value="Suchen">
</form>
<div class="box"><b>Schnellzugriff</b><ul class="q">` +
		link("Wikipedia", "https://de.m.wikipedia.org/") +
		link("tagesschau.de", "https://www.tagesschau.de/") +
		link("Wetter (wttr.in)", "https://wttr.in/?format=4") +
		`</ul></div>
<p class="small">Sicherheit: Verbindungen mit TLS 1.2/1.3 und aktuellen Zertifikaten, verschlüsseltes DNS,
JavaScript ist abgeschaltet, Bilder werden neu kodiert, Werbe- und Tracking-Server sind gesperrt.
Für Online-Banking und Zahlungen bitte ein aktuelles Gerät verwenden.</p>`
	s.writePage(w, 200, "Startseite", body)
}

func (s *Server) errorPage(w http.ResponseWriter, status int, title, msg, retry string) {
	body := `<h1>` + html.EscapeString(title) + `</h1><div class="box err"><p>` + msg + `</p></div>`
	if retry != "" {
		body += `<a class="btn" href="` + html.EscapeString(retry) + `">Erneut versuchen</a>`
	}
	body += `<a class="btn grey" href="` + s.prefix + `/home">Startseite</a>`
	s.writePage(w, status, title, body)
}

func (s *Server) plainWarning(w http.ResponseWriter, u *url.URL) {
	insecure := s.viewLink(u.String()) + "&insecure=1"
	body := `<h1>Unverschlüsselte Seite</h1><div class="box warn">
<p><b>` + html.EscapeString(u.Host) + `</b> bietet keine sichere (HTTPS-)Verbindung an.</p>
<p>Alles, was du dort liest oder eingibst, kann unterwegs mitgelesen oder verändert werden.
Gib dort keine Passwörter oder persönlichen Daten ein.</p></div>
<a class="btn" href="` + s.prefix + `/home">Zurück zur Startseite</a>
<a class="btn grey" href="` + html.EscapeString(insecure) + `">Trotzdem unverschlüsselt öffnen</a>`
	s.writePage(w, 200, "Unverschlüsselte Seite", body)
}

func friendlyError(err error) string {
	var dnsErr *net.DNSError
	var certErr *x509.CertificateInvalidError
	var unknownCA x509.UnknownAuthorityError
	var hostErr x509.HostnameError
	msg := err.Error()
	switch {
	case errors.As(err, &dnsErr) && dnsErr.IsNotFound:
		return "Diese Adresse existiert nicht (Domain nicht gefunden). Bitte die Schreibweise prüfen."
	case errors.As(err, &certErr) && certErr.Reason == x509.Expired:
		return "Das Sicherheitszertifikat ist abgelaufen oder noch nicht gültig. <b>Bitte prüfe Datum und Uhrzeit des Handys</b> – " +
			"ist beides korrekt, ist die Seite nicht vertrauenswürdig."
	case errors.As(err, &certErr):
		return "Das Sicherheitszertifikat der Seite ist ungültig. Die Verbindung wurde zu deinem Schutz abgebrochen."
	case errors.As(err, &unknownCA):
		return "Das Zertifikat der Seite stammt von keiner vertrauenswürdigen Stelle. Die Verbindung wurde zu deinem Schutz abgebrochen."
	case errors.As(err, &hostErr):
		return "Das Zertifikat passt nicht zu dieser Adresse. Möglicherweise wird die Verbindung manipuliert – abgebrochen."
	case errors.Is(err, context.DeadlineExceeded) || strings.Contains(msg, "timeout"):
		return "Die Seite antwortet nicht (Zeitüberschreitung). Ist das Handy mit dem Internet verbunden?"
	case strings.Contains(msg, "connection refused"):
		return "Der Server hat die Verbindung abgelehnt."
	case strings.Contains(msg, "network is unreachable") || strings.Contains(msg, "no route"):
		return "Keine Internetverbindung."
	}
	return html.EscapeString(msg)
}

func (s *Server) fetchError(w http.ResponseWriter, u *url.URL, err error) {
	fmt.Println("fetch", u.Redacted(), "failed:", err)
	s.errorPage(w, 502, "Seite konnte nicht geladen werden", friendlyError(err), s.viewLink(u.String()))
}

func (s *Server) imagePage(w http.ResponseWriter, u *url.URL) {
	body := `<p><img src="` + html.EscapeString(s.imageLink(u.String())) + `" style="max-width:100%"></p>
<a class="btn" href="` + html.EscapeString(s.rawLink(u.String())) + `">Originalbild herunterladen</a>`
	s.writePage(w, 200, u.Host, body)
}

func (s *Server) textPage(w http.ResponseWriter, resp *http.Response, u *url.URL) {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	body := `<p><a class="btn" href="` + html.EscapeString(s.rawLink(u.String())) + `">Herunterladen</a></p>
<pre style="white-space:pre-wrap;word-wrap:break-word;font-size:13px">` + html.EscapeString(string(b)) + `</pre>`
	s.writePage(w, resp.StatusCode, u.Host, body)
}

// readerPage extracts the main article and renders it through the sanitizer.
func (s *Server) readerPage(w http.ResponseWriter, raw []byte, u *url.URL, status int) bool {
	art, err := readability.FromReader(bytes.NewReader(raw), u)
	if err != nil || len(strings.TrimSpace(art.TextContent)) < 200 {
		return false
	}
	var page bytes.Buffer
	page.WriteString(`<!DOCTYPE html><html><head><title>` + html.EscapeString(art.Title) + `</title></head><body>`)
	page.WriteString(`<h1>` + html.EscapeString(art.Title) + `</h1>`)
	if art.Byline != "" {
		page.WriteString(`<p class="small"><i>` + html.EscapeString(art.Byline) + `</i></p>`)
	}
	page.WriteString(art.Content)
	page.WriteString(`<hr><p><a href="` + html.EscapeString(s.viewLink(u.String())+"&m=normal") + `">Originalseite anzeigen</a></p></body></html>`)
	resp := &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
		Body:       io.NopCloser(&page),
	}
	s.renderHTML(w, resp, u, "simple")
	return true
}
