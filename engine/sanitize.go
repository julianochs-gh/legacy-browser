package main

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

// Elements that are removed together with their content.
var dropElements = map[string]bool{
	"script": true, "template": true, "object": true, "embed": true, "applet": true, "param": true,
	"portal": true, "svg": true, "math": true, "canvas": true, "source": true, "track": true,
	"noembed": true,
}

// Attributes that are always removed.
var dropAttrs = map[string]bool{
	"srcset": true, "sizes": true, "integrity": true, "nonce": true, "crossorigin": true, "ping": true,
	"formaction": true, "target": true, "xlink:href": true, "poster": true, "manifest": true,
	"autoplay": true, "loading": true, "decoding": true, "fetchpriority": true, "srcdoc": true,
}

var lazySrcAttrs = []string{"data-src", "data-lazy-src", "data-original", "data-lazy", "data-url", "data-hi-res-src"}

type sanitizer struct {
	s      *Server
	base   *url.URL
	page   string
	simple bool
}

func hasBadScheme(v string) bool {
	v = strings.ToLower(strings.Map(func(r rune) rune {
		if r <= ' ' {
			return -1
		}
		return r
	}, v))
	return strings.HasPrefix(v, "javascript:") || strings.HasPrefix(v, "vbscript:") ||
		strings.HasPrefix(v, "data:") || strings.HasPrefix(v, "blob:") || strings.HasPrefix(v, "filesystem:")
}

func (z *sanitizer) resolve(ref string) *url.URL {
	ref = strings.TrimSpace(ref)
	if ref == "" || hasBadScheme(ref) {
		return nil
	}
	u, err := z.base.Parse(ref)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	return u
}

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func setAttr(n *html.Node, key, val string) {
	for i, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			n.Attr[i].Val = val
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: val})
}

func removeAttr(n *html.Node, key string) {
	out := n.Attr[:0]
	for _, a := range n.Attr {
		if !strings.EqualFold(a.Key, key) {
			out = append(out, a)
		}
	}
	n.Attr = out
}

func elem(tag string, attrs ...string) *html.Node {
	n := &html.Node{Type: html.ElementNode, Data: tag, DataAtom: atom.Lookup([]byte(tag))}
	for i := 0; i+1 < len(attrs); i += 2 {
		n.Attr = append(n.Attr, html.Attribute{Key: attrs[i], Val: attrs[i+1]})
	}
	return n
}

func text(s string) *html.Node { return &html.Node{Type: html.TextNode, Data: s} }

// linkNode replaces embedded content (iframes, video...) with a plain link.
func (z *sanitizer) linkNode(label, href string) *html.Node {
	p := elem("p", "class", "lb-embed")
	a := elem("a", "href", href)
	a.AppendChild(text(label))
	p.AppendChild(a)
	return p
}

func (z *sanitizer) pageLink(raw string) string {
	ref := strings.TrimSpace(raw)
	if strings.HasPrefix(ref, "#") || strings.HasPrefix(ref, z.s.prefix+"/") {
		return ref // fragment, or a link the engine generated itself (secret token)
	}
	low := strings.ToLower(ref)
	for _, p := range []string{"mailto:", "tel:", "sms:", "geo:"} {
		if strings.HasPrefix(low, p) {
			return ref
		}
	}
	u := z.resolve(ref)
	if u == nil {
		return ""
	}
	frag := u.Fragment
	u.Fragment = ""
	out := z.s.viewLink(u.String())
	if frag != "" {
		out += "#" + url.PathEscape(frag)
	}
	return out
}

func (z *sanitizer) imgLink(raw string) string {
	u := z.resolve(raw)
	if u == nil || blocked(u.Hostname()) {
		return ""
	}
	return z.s.imageLink(u.String()) + "&r=" + url.QueryEscape(z.page)
}

// bestSrcset picks a candidate around 800px wide from a srcset.
func bestSrcset(srcset string) string {
	best, bestW := "", 0
	smallest, smallW := "", 1<<30
	for _, cand := range strings.Split(srcset, ",") {
		f := strings.Fields(strings.TrimSpace(cand))
		if len(f) == 0 {
			continue
		}
		w := 1
		if len(f) > 1 {
			d := strings.TrimRight(f[1], "wx")
			if v, err := strconv.ParseFloat(d, 64); err == nil {
				w = int(v)
				if strings.HasSuffix(f[1], "x") {
					w = int(v * 400)
				}
			}
		}
		if w <= 900 && w > bestW {
			best, bestW = f[0], w
		}
		if w < smallW {
			smallest, smallW = f[0], w
		}
	}
	if best != "" {
		return best
	}
	return smallest
}

func (z *sanitizer) walk(n *html.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		switch c.Type {
		case html.CommentNode:
			n.RemoveChild(c)
		case html.ElementNode:
			z.element(n, c)
		}
		c = next
	}
}

func (z *sanitizer) element(parent, n *html.Node) {
	tag := strings.ToLower(n.Data)
	n.Data = tag
	if dropElements[tag] {
		parent.RemoveChild(n)
		return
	}
	switch tag {
	case "noscript", "frameset":
		// JavaScript is off, so the no-script fallback is exactly what we want;
		// framesets are flattened into a list of links to their frames.
		for c := n.FirstChild; c != nil; {
			next := c.NextSibling
			n.RemoveChild(c)
			parent.InsertBefore(c, n)
			if c.Type == html.ElementNode {
				z.element(parent, c)
			}
			c = next
		}
		parent.RemoveChild(n)
		return
	case "base":
		parent.RemoveChild(n)
		return
	case "iframe", "frame":
		if u := z.resolve(getAttr(n, "src")); u != nil && !blocked(u.Hostname()) {
			parent.InsertBefore(z.linkNode("▸ Eingebetteten Inhalt öffnen ("+u.Hostname()+")", z.s.viewLink(u.String())), n)
		}
		parent.RemoveChild(n)
		return
	case "video", "audio":
		src := getAttr(n, "src")
		if src == "" {
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.ElementNode && strings.EqualFold(c.Data, "source") {
					src = getAttr(c, "src")
					break
				}
			}
		}
		if u := z.resolve(src); u != nil {
			label := "▸ Video herunterladen"
			if tag == "audio" {
				label = "▸ Audio herunterladen"
			}
			parent.InsertBefore(z.linkNode(label, z.s.rawLink(u.String())), n)
		}
		parent.RemoveChild(n)
		return
	case "link":
		rel := strings.ToLower(getAttr(n, "rel"))
		u := z.resolve(getAttr(n, "href"))
		if z.simple || !strings.Contains(rel, "stylesheet") || u == nil || blocked(u.Hostname()) {
			parent.RemoveChild(n)
			return
		}
		media := getAttr(n, "media")
		n.Attr = []html.Attribute{{Key: "rel", Val: "stylesheet"}, {Key: "href", Val: z.s.cssLink(u.String())}}
		if media != "" && !strings.Contains(media, "print") {
			n.Attr = append(n.Attr, html.Attribute{Key: "media", Val: media})
		} else if strings.Contains(media, "print") {
			parent.RemoveChild(n)
		}
		return
	case "meta":
		httpEquiv := strings.ToLower(getAttr(n, "http-equiv"))
		name := strings.ToLower(getAttr(n, "name"))
		if httpEquiv == "refresh" {
			content := getAttr(n, "content")
			if i := strings.Index(strings.ToLower(content), "url="); i >= 0 {
				if link := z.pageLink(strings.Trim(content[i+4:], `'" `)); link != "" {
					n.Attr = []html.Attribute{{Key: "http-equiv", Val: "refresh"}, {Key: "content", Val: content[:i] + "url=" + link}}
					return
				}
			}
			parent.RemoveChild(n)
			return
		}
		if name == "description" {
			return
		}
		parent.RemoveChild(n)
		return
	case "style":
		if z.simple {
			parent.RemoveChild(n)
			return
		}
		var buf bytes.Buffer
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.TextNode {
				buf.WriteString(c.Data)
			}
		}
		for n.FirstChild != nil {
			n.RemoveChild(n.FirstChild)
		}
		n.AppendChild(text(z.s.sanitizeCSS(buf.String(), z.base, z.page)))
		n.Attr = nil
		return
	}

	// generic attribute filtering
	attrs := n.Attr[:0:0]
	lazy := ""
	srcset := ""
	for _, a := range n.Attr {
		key := strings.ToLower(a.Key)
		switch {
		case strings.HasPrefix(key, "on"), dropAttrs[key]:
			if key == "srcset" {
				srcset = a.Val
			}
			continue
		case key == "data-srcset" && srcset == "":
			srcset = a.Val
			continue
		case strings.HasPrefix(key, "data-"):
			for _, l := range lazySrcAttrs {
				if key == l && lazy == "" {
					lazy = a.Val
				}
			}
			continue
		case key == "style":
			if z.simple {
				continue
			}
			a.Val = z.s.sanitizeCSS(a.Val, z.base, z.page)
		case key == "href" || key == "src" || key == "action" || key == "background" || key == "cite" || key == "longdesc":
			// rewritten below
		default:
			if hasBadScheme(a.Val) && (key == "value" || strings.Contains(key, "url") || strings.Contains(key, "href")) {
				continue
			}
		}
		a.Key = key
		attrs = append(attrs, a)
	}
	n.Attr = attrs

	switch tag {
	case "a", "area":
		if h := getAttr(n, "href"); h != "" {
			if link := z.pageLink(h); link != "" {
				setAttr(n, "href", link)
			} else {
				removeAttr(n, "href") // javascript: & co. – keep the text, drop the link
			}
		}
	case "img", "input":
		src := getAttr(n, "src")
		if tag == "input" && !strings.EqualFold(getAttr(n, "type"), "image") {
			if strings.EqualFold(getAttr(n, "type"), "file") {
				setAttr(n, "disabled", "disabled")
			}
			break
		}
		if src == "" || strings.HasPrefix(strings.TrimSpace(src), "data:") || lazy != "" {
			if lazy != "" {
				src = lazy
			} else if srcset != "" {
				src = bestSrcset(srcset)
			}
		} else if srcset != "" {
			src = bestSrcset(srcset)
		}
		if link := z.imgLink(src); link != "" {
			setAttr(n, "src", link)
		} else {
			setAttr(n, "src", "")
		}
	case "form":
		action := getAttr(n, "action")
		u := z.base
		if action != "" {
			u = z.resolve(action)
		}
		if u == nil {
			setAttr(n, "action", "#")
			break
		}
		if strings.EqualFold(getAttr(n, "method"), "post") {
			setAttr(n, "action", z.s.viewLink(u.String())+"&r="+url.QueryEscape(z.page))
		} else {
			uu := *u
			uu.RawQuery = ""
			setAttr(n, "action", z.s.prefix+"/g")
			setAttr(n, "method", "get")
			hidden := elem("input", "type", "hidden", "name", "__u", "value", uu.String())
			n.InsertBefore(hidden, n.FirstChild)
		}
	case "table", "td", "th", "body", "tr":
		if bg := getAttr(n, "background"); bg != "" {
			setAttr(n, "background", z.imgLink(bg))
		}
	}
	z.walk(n)
}

const baseCSS = `img,video{max-width:100%!important;height:auto!important}
table{max-width:100%}pre{white-space:pre-wrap;word-wrap:break-word}
.lb-embed{padding:6px;border:1px dashed #999;background:#f4f4f4}`

const simpleCSS = `body{font-family:sans-serif;font-size:16px;line-height:1.5;margin:10px;color:#111;background:#fff;word-wrap:break-word}
a{color:#0645ad}img{max-width:100%;height:auto}table{border-collapse:collapse;max-width:100%}
td,th{border:1px solid #ccc;padding:3px}pre,code{white-space:pre-wrap;background:#f4f4f4}
nav ul,header ul,footer ul{padding-left:18px}h1{font-size:1.5em}h2{font-size:1.3em}
input,select,textarea,button{font-size:16px;max-width:100%}`

// renderHTML sanitizes a page and writes it to the WebView.
func (s *Server) renderHTML(w http.ResponseWriter, resp *http.Response, pageURL *url.URL, modeOverride string) {
	mode := s.getMode()
	if modeOverride == "normal" || modeOverride == "simple" || modeOverride == "reader" {
		mode = modeOverride
	}
	reader, err := charset.NewReader(io.LimitReader(resp.Body, 12<<20), resp.Header.Get("Content-Type"))
	if err != nil {
		reader = io.LimitReader(resp.Body, 12<<20)
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		s.fetchError(w, pageURL, err)
		return
	}
	if mode == "reader" {
		if s.readerPage(w, raw, pageURL, resp.StatusCode) {
			return
		}
		mode = "simple"
	}
	doc, err := html.ParseWithOptions(bytes.NewReader(raw), html.ParseOptionEnableScripting(false))
	if err != nil {
		s.errorPage(w, 502, "Seite fehlerhaft", err.Error(), "")
		return
	}
	z := &sanitizer{s: s, base: pageURL, page: pageURL.String(), simple: mode == "simple"}
	// honour <base href> before rewriting anything
	var findBase func(*html.Node) bool
	findBase = func(n *html.Node) bool {
		if n.Type == html.ElementNode && strings.EqualFold(n.Data, "base") {
			if u, err := pageURL.Parse(getAttr(n, "href")); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
				z.base = u
			}
			return true
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if findBase(c) {
				return true
			}
		}
		return false
	}
	findBase(doc)
	z.walk(doc)

	head := findTag(doc, "head")
	if head != nil {
		css := baseCSS
		if z.simple {
			css = simpleCSS
		}
		style := elem("style")
		style.AppendChild(text(css))
		head.InsertBefore(style, head.FirstChild)
		head.InsertBefore(elem("meta", "name", "viewport", "content", "width=device-width, initial-scale=1"), head.FirstChild)
		head.InsertBefore(elem("meta", "charset", "utf-8"), head.FirstChild)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	status := resp.StatusCode
	if status < 200 || status >= 600 {
		status = 200
	}
	w.WriteHeader(status)
	html.Render(w, doc)
}

func findTag(n *html.Node, tag string) *html.Node {
	if n.Type == html.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := findTag(c, tag); f != nil {
			return f
		}
	}
	return nil
}

// ---------------------------------------------------------------- CSS

var (
	cssURL    = regexp.MustCompile(`(?i)(@import\s+)?url\(\s*(['"]?)([^'")]*)(['"]?)\s*\)`)
	cssImport = regexp.MustCompile(`(?i)@import\s+(['"])([^'"]+)(['"])`)
	cssDanger = regexp.MustCompile(`(?i)(expression\s*\(|behavior\s*:|-moz-binding|javascript:|vbscript:)`)
	fontExt   = regexp.MustCompile(`(?i)\.(woff2?|ttf|otf|eot)(\?|#|$)`)
)

func (s *Server) sanitizeCSS(css string, base *url.URL, page string) string {
	css = cssDanger.ReplaceAllString(css, "x-blocked-")
	css = cssImport.ReplaceAllStringFunc(css, func(m string) string {
		sub := cssImport.FindStringSubmatch(m)
		u, err := base.Parse(sub[2])
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || blocked(u.Hostname()) {
			return ""
		}
		return `@import url("` + s.cssLink(u.String()) + `")`
	})
	css = cssURL.ReplaceAllStringFunc(css, func(m string) string {
		sub := cssURL.FindStringSubmatch(m)
		isImport, ref := sub[1] != "", strings.TrimSpace(sub[3])
		low := strings.ToLower(ref)
		if strings.HasPrefix(low, s.prefix) {
			return m // already rewritten (@import above)
		}
		if strings.HasPrefix(low, "data:image/png") || strings.HasPrefix(low, "data:image/gif") || strings.HasPrefix(low, "data:image/jpeg") {
			return m
		}
		if ref == "" || strings.HasPrefix(low, "#") {
			return m
		}
		u, err := base.Parse(ref)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || blocked(u.Hostname()) || fontExt.MatchString(u.Path) {
			if isImport {
				return ""
			}
			return "url()"
		}
		if isImport || strings.HasSuffix(strings.ToLower(u.Path), ".css") {
			return sub[1] + `url("` + s.cssLink(u.String()) + `")`
		}
		return `url("` + s.imageLink(u.String()) + "&r=" + url.QueryEscape(page) + `")`
	})
	return css
}

func (s *Server) css(w http.ResponseWriter, r *http.Request) {
	target, err := parseTarget(r.URL.Query().Get("u"))
	if err != nil || blocked(target.Hostname()) {
		w.Header().Set("Content-Type", "text/css")
		return
	}
	req, _ := s.newRequest(r.Context(), "GET", target, nil, "")
	req.Header.Set("Accept", "text/css,*/*;q=0.1")
	resp, err := s.follow.Do(req)
	if err != nil {
		w.Header().Set("Content-Type", "text/css")
		return
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 3<<20))
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	if resp.StatusCode >= 400 {
		return
	}
	io.WriteString(w, s.sanitizeCSS(string(b), resp.Request.URL, r.URL.Query().Get("r")))
}
