package main

import (
	"bytes"
	"container/list"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"strings"
	"sync"

	_ "golang.org/x/image/bmp"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const maxImageWidth = 1080

// A transparent 1x1 GIF used for blocked or undecodable images.
var blankGIF = []byte{0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00, 0x01, 0x00, 0x80, 0x00, 0x00, 0x00, 0x00,
	0x00, 0xff, 0xff, 0xff, 0x21, 0xf9, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00, 0x2c, 0x00, 0x00, 0x00, 0x00, 0x01,
	0x00, 0x01, 0x00, 0x00, 0x02, 0x02, 0x44, 0x01, 0x00, 0x3b}

// image fetches a picture, decodes it with Go's memory-safe decoders and
// re-encodes it as a plain JPEG/PNG. The old Android image decoders (which
// have known security holes) only ever see these freshly generated files.
func (s *Server) image(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	raw := q.Get("u")
	if b, ct, ok := s.images.get(raw); ok {
		serveImage(w, b, ct)
		return
	}
	target, err := parseTarget(raw)
	if err != nil || blocked(target.Hostname()) {
		serveImage(w, blankGIF, "image/gif")
		return
	}
	req, _ := s.newRequest(r.Context(), "GET", target, nil, q.Get("r"))
	req.Header.Set("Accept", "image/jpeg,image/png,image/gif,image/webp;q=0.8,*/*;q=0.1")
	resp, err := s.follow.Do(req)
	if err != nil {
		serveImage(w, blankGIF, "image/gif")
		return
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil || resp.StatusCode >= 400 {
		serveImage(w, blankGIF, "image/gif")
		return
	}
	out, ct := reencode(data)
	if out == nil {
		out, ct = blankGIF, "image/gif"
	}
	s.images.put(raw, out, ct)
	serveImage(w, out, ct)
}

func serveImage(w http.ResponseWriter, b []byte, ct string) {
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "private, max-age=86400")
	w.Write(b)
}

func reencode(data []byte) ([]byte, string) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width*cfg.Height > 24_000_000 {
		return nil, ""
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, ""
	}
	b := img.Bounds()
	if b.Dx() > maxImageWidth {
		h := b.Dy() * maxImageWidth / b.Dx()
		if h < 1 {
			h = 1
		}
		dst := image.NewRGBA(image.Rect(0, 0, maxImageWidth, h))
		xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		img = dst
	}
	var buf bytes.Buffer
	if opaque(img) {
		// flatten onto white and use JPEG (small, fast to decode)
		if _, isYCbCr := img.(*image.YCbCr); !isYCbCr {
			rgb := image.NewRGBA(img.Bounds())
			draw.Draw(rgb, rgb.Bounds(), &image.Uniform{C: color.White}, image.Point{}, draw.Src)
			draw.Draw(rgb, rgb.Bounds(), img, img.Bounds().Min, draw.Over)
			img = rgb
		}
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 78}); err != nil {
			return nil, ""
		}
		return buf.Bytes(), "image/jpeg"
	}
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, img); err != nil {
		return nil, ""
	}
	return buf.Bytes(), "image/png"
}

func opaque(img image.Image) bool {
	if o, ok := img.(interface{ Opaque() bool }); ok {
		return o.Opaque()
	}
	return false
}

// ---------------------------------------------------------------- cache

type imageCache struct {
	mu    sync.Mutex
	max   int
	size  int
	order *list.List
	items map[string]*list.Element
}

type cacheItem struct {
	key string
	b   []byte
	ct  string
}

func newImageCache(max int) *imageCache {
	return &imageCache{max: max, order: list.New(), items: map[string]*list.Element{}}
}

func (c *imageCache) get(k string) ([]byte, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.items[k]; ok {
		c.order.MoveToFront(e)
		it := e.Value.(*cacheItem)
		return it.b, it.ct, true
	}
	return nil, "", false
}

func (c *imageCache) put(k string, b []byte, ct string) {
	if len(b) > c.max/4 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.items[k]; ok {
		return
	}
	c.items[k] = c.order.PushFront(&cacheItem{key: k, b: b, ct: ct})
	c.size += len(b)
	for c.size > c.max {
		e := c.order.Back()
		it := e.Value.(*cacheItem)
		c.order.Remove(e)
		delete(c.items, it.key)
		c.size -= len(it.b)
	}
}

func (c *imageCache) clear() {
	c.mu.Lock()
	c.order.Init()
	c.items = map[string]*list.Element{}
	c.size = 0
	c.mu.Unlock()
}

// ---------------------------------------------------------------- blocklist

// Common ad, tracking and fingerprinting hosts. Content from them is dropped.
var blockList = []string{
	"doubleclick.net", "googlesyndication.com", "googleadservices.com", "google-analytics.com",
	"googletagmanager.com", "googletagservices.com", "adservice.google.com", "pagead2.googlesyndication.com",
	"facebook.net", "connect.facebook.net", "scorecardresearch.com", "criteo.com", "criteo.net",
	"taboola.com", "outbrain.com", "adnxs.com", "amazon-adsystem.com", "pubmatic.com", "rubiconproject.com",
	"openx.net", "quantserve.com", "hotjar.com", "chartbeat.com", "chartbeat.net", "ioam.de", "xiti.com",
	"yieldlove.com", "adform.net", "smartadserver.com", "moatads.com", "teads.tv", "360yield.com",
	"clarity.ms", "tiqcdn.com", "adsrvr.org", "casalemedia.com", "bidswitch.net", "media.net",
	"yieldlab.net", "theadex.com", "permutive.com", "sentry-cdn.com", "newrelic.com", "nr-data.net",
	"cookielaw.org", "onetrust.com", "consensu.org", "usercentrics.eu", "sourcepoint.com", "privacy-mgmt.com",
	"segment.io", "segment.com", "mixpanel.com", "branch.io", "adition.com", "emetriq.de", "mookie1.com",
	"stroeerdigitalgroup.de", "adalliance.io", "doubleverify.com", "ads-twitter.com", "analytics.twitter.com",
}

func blocked(host string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	for _, b := range blockList {
		if host == b || strings.HasSuffix(host, "."+b) {
			return true
		}
	}
	return false
}
