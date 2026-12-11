package imgcache

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// Minimal valid 1x1 PNG header bytes for testing.
var samplePNG = []byte{
	0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
	0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
	0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41,
	0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
	0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
	0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
	0x42, 0x60, 0x82,
}

func TestAllowlistSecurity(t *testing.T) {
	allowed := []string{
		"https://alicdn.com/a.jpg",
		"https://img.alicdn.com/bao/uploaded/i1/123.jpg",
		"http://gd2.taobaocdn.com/item.png",
		"https://img.tbcdn.cn/test.webp",
		"https://img14.360buyimg.com/n1/jfs/t1/123.jpg",
		"https://jd.com/logo.png",
		"https://img.pddpic.com/mms-material-img/2026/a.jpeg",
		"https://himg.pddugc.com/goods/123.jpg",
		"https://t00img.yangkeduo.com/goods/images/1.jpg",
		"https://cdn.pinduoduo.com/pic.png",
	}
	for _, raw := range allowed {
		u, err := url.Parse(raw)
		if err != nil || !IsAllowedURL(u) {
			t.Errorf("expected %q to be allowed", raw)
		}
	}

	blocked := []string{
		"https://evil.com/a.jpg",
		"https://evilalicdn.com/a.jpg",
		"https://alicdn.com.evil.com/a.jpg",
		"https://alicdn.com@evil.com/a.jpg",
		"https://user:pass@img.alicdn.com/a.jpg",
		"http://127.0.0.1/secret.png",
		"http://localhost:8080/img.png",
		"file:///etc/passwd",
		"ftp://img.alicdn.com/a.jpg",
		"javascript:alert(1)",
		"data:image/png;base64,AAAA",
	}
	h := NewHandler(t.TempDir())
	for _, raw := range blocked {
		req := httptest.NewRequest(http.MethodGet, "/api/img?url="+url.QueryEscape(raw), nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("URL %q: got status %d, want 403 Forbidden", raw, rec.Code)
		}
	}
}

func TestRequestValidation(t *testing.T) {
	h := NewHandler(t.TempDir())

	// Missing url param -> 400.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/img", nil))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("missing url: got %d, want 400", rec.Code)
	}

	// Unrelated path -> 404 (safe for Wails AssetServer fallback).
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/other", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("other path: got %d, want 404", rec.Code)
	}

	// POST -> 405.
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/img?url=https://img.alicdn.com/a.png", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST method: got %d, want 405", rec.Code)
	}
}

func TestDiskCacheHitMissAndHeaders(t *testing.T) {
	cacheDir := t.TempDir()
	h := NewHandler(cacheDir)

	var upstreamHits atomic.Int32
	var seenUA, seenReferer string
	h.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		upstreamHits.Add(1)
		seenUA = req.Header.Get("User-Agent")
		seenReferer = req.Header.Get("Referer")
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(samplePNG)),
			Request:    req,
		}, nil
	})

	imgURL := "https://img.alicdn.com/bao/uploaded/test-item.png"
	reqURL := "/api/img?url=" + url.QueryEscape(imgURL)

	// First request: cache miss -> fetches upstream.
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, httptest.NewRequest(http.MethodGet, reqURL, nil))
	if rec1.Code != http.StatusOK {
		t.Fatalf("first fetch status = %d, want 200 (body=%s)", rec1.Code, rec1.Body.String())
	}
	if !bytes.Equal(rec1.Body.Bytes(), samplePNG) {
		t.Fatalf("first fetch body mismatch")
	}
	if rec1.Header().Get("Cache-Control") != cacheControl {
		t.Errorf("Cache-Control = %q, want %q", rec1.Header().Get("Cache-Control"), cacheControl)
	}
	if rec1.Header().Get("Content-Type") != "image/png" {
		t.Errorf("Content-Type = %q, want image/png", rec1.Header().Get("Content-Type"))
	}
	if seenUA == "" || seenReferer != "https://www.taobao.com/" {
		t.Errorf("unexpected upstream headers UA=%q Referer=%q", seenUA, seenReferer)
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("upstreamHits = %d, want 1", upstreamHits.Load())
	}
	if h.CacheSize() < int64(len(samplePNG)) {
		t.Errorf("CacheSize() = %d, expected >= %d", h.CacheSize(), len(samplePNG))
	}

	// Second request: served from disk cache, zero new upstream hits.
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, reqURL, nil))
	if rec2.Code != http.StatusOK {
		t.Fatalf("second fetch status = %d, want 200", rec2.Code)
	}
	if !bytes.Equal(rec2.Body.Bytes(), samplePNG) {
		t.Fatalf("cached body mismatch")
	}
	if upstreamHits.Load() != 1 {
		t.Errorf("expected disk cache hit (upstreamHits=1), got %d", upstreamHits.Load())
	}
}

func TestDisallowedRedirectBlocked(t *testing.T) {
	h := NewHandler(t.TempDir())
	h.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusFound,
			Header:     http.Header{"Location": []string{"http://127.0.0.1/internal"}},
			Body:       io.NopCloser(strings.NewReader("")),
			Request:    req,
		}, nil
	})

	req := httptest.NewRequest(http.MethodGet, "/api/img?url="+url.QueryEscape("https://img.alicdn.com/redirect.jpg"), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("disallowed redirect status = %d, want 403", rec.Code)
	}
}

func TestOversizedImageRejectedAndNotCached(t *testing.T) {
	h := NewHandler(t.TempDir())
	oversized := bytes.Repeat([]byte("A"), maxBodyBytes+10)
	h.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/jpeg"}},
			Body:       io.NopCloser(bytes.NewReader(oversized)),
			Request:    req,
		}, nil
	})

	req := httptest.NewRequest(http.MethodGet, "/api/img?url="+url.QueryEscape("https://img14.360buyimg.com/huge.jpg"), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized status = %d, want 413", rec.Code)
	}
	if h.CacheSize() != 0 {
		t.Errorf("oversized image should not be cached, CacheSize=%d", h.CacheSize())
	}
}

func TestConcurrencySemaphoreLimit(t *testing.T) {
	h := NewHandler(t.TempDir())

	var active atomic.Int32
	var maxObserved atomic.Int32
	h.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		cur := active.Add(1)
		for {
			prev := maxObserved.Load()
			if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
		active.Add(-1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(samplePNG)),
			Request:    req,
		}, nil
	})

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			imgURL := fmt.Sprintf("https://img.pddpic.com/pic-%d.png", idx)
			req := httptest.NewRequest(http.MethodGet, "/api/img?url="+url.QueryEscape(imgURL), nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Errorf("concurrent request %d status = %d, want 200", idx, rec.Code)
			}
		}(i)
	}
	wg.Wait()

	if maxObserved.Load() > maxConcurrency {
		t.Errorf("max concurrent upstream fetches = %d, exceeded limit %d", maxObserved.Load(), maxConcurrency)
	}
}

func TestRewriteThumbURL(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{
			in:   "https://img.alicdn.com/imgextra/i1/123/O1CN01abc.jpg",
			want: "https://img.alicdn.com/imgextra/i1/123/O1CN01abc.jpg_160x160q80.jpg",
		},
		{
			in:   "https://img.alicdn.com/imgextra/i1/123/O1CN01abc.jpg_200x200.jpg",
			want: "https://img.alicdn.com/imgextra/i1/123/O1CN01abc.jpg_200x200.jpg",
		},
		{
			in:   "https://gsnapshot.alicdn.com/imgextra/O1CN01abc.jpg?time=1741055411000",
			want: "https://gsnapshot.alicdn.com/imgextra/O1CN01abc.jpg?time=1741055411000",
		},
		{
			in:   "https://img.alicdn.com/imgextra/i1/123/O1CN01abc.webp",
			want: "https://img.alicdn.com/imgextra/i1/123/O1CN01abc.webp",
		},
		{
			in:   "https://img.alicdn.com/imgextra/i1/123/O1CN01abc.avif",
			want: "https://img.alicdn.com/imgextra/i1/123/O1CN01abc.avif",
		},
		{
			in:   "https://gd1.taobaocdn.com/bao/uploaded/i1/test.png",
			want: "https://gd1.taobaocdn.com/bao/uploaded/i1/test.png_160x160q80.jpg",
		},
		{
			in:   "https://img10.360buyimg.com/n0/jfs/t1/12345/a.jpg",
			want: "https://img10.360buyimg.com/n7/jfs/t1/12345/a.jpg",
		},
		{
			in:   "https://img10.360buyimg.com/n0/s500x500_jfs/t1/foo.jpg",
			want: "https://img10.360buyimg.com/n7/jfs/t1/foo.jpg",
		},
		{
			in:   "https://img10.360buyimg.com/n1/s450x450_jfs/t1/12345/a.jpg",
			want: "https://img10.360buyimg.com/n7/jfs/t1/12345/a.jpg",
		},
		{
			in:   "https://img10.360buyimg.com/s300x300_jfs/t1/12345/a.jpg",
			want: "https://img10.360buyimg.com/n7/jfs/t1/12345/a.jpg",
		},
		{
			in:   "https://img10.360buyimg.com/n7/jfs/t1/12345/a.jpg",
			want: "https://img10.360buyimg.com/n7/jfs/t1/12345/a.jpg",
		},
		{
			in:   "https://img.pddpic.com/mms-material-img/2026-01-01/abc.jpeg",
			want: "https://img.pddpic.com/mms-material-img/2026-01-01/abc.jpeg?imageView2/2/w/160/q/80",
		},
		{
			in:   "https://img.pddpic.com/mms-material-img/2026-01-01/abc.jpeg?imageView2/2/w/400",
			want: "https://img.pddpic.com/mms-material-img/2026-01-01/abc.jpeg?imageView2/2/w/400",
		},
	}

	for _, tc := range cases {
		if got := rewriteThumbURL(tc.in); got != tc.want {
			t.Errorf("rewriteThumbURL(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDiskCacheLRUEviction(t *testing.T) {
	dir := t.TempDir()
	h := NewHandler(dir)
	// Set a small limit so 3 entries exceed it and evict the oldest.
	payload := bytes.Repeat([]byte("A"), 200)
	h.maxBytes = 450

	u1 := "https://img.alicdn.com/1.jpg"
	u2 := "https://img.alicdn.com/2.jpg"
	u3 := "https://img.alicdn.com/3.jpg"

	h.writeCache(u1, payload, "image/jpeg")
	time.Sleep(15 * time.Millisecond)
	h.writeCache(u2, payload, "image/jpeg")
	time.Sleep(15 * time.Millisecond)

	// Touch u1 via readCache so u2 becomes the oldest.
	if _, _, ok := h.readCache(u1); !ok {
		t.Fatalf("expected u1 in cache")
	}
	time.Sleep(15 * time.Millisecond)

	// Writing u3 should evict u2 (leaving u1 and u3).
	h.writeCache(u3, payload, "image/jpeg")

	if _, _, ok := h.readCache(u2); ok {
		t.Errorf("expected u2 to be evicted as LRU")
	}
	if _, _, ok := h.readCache(u1); !ok {
		t.Errorf("expected u1 to remain in cache")
	}
	if _, _, ok := h.readCache(u3); !ok {
		t.Errorf("expected u3 to remain in cache")
	}
	if h.CacheSize() > h.maxBytes {
		t.Errorf("CacheSize() = %d exceeded maxBytes %d", h.CacheSize(), h.maxBytes)
	}
}

func TestFallbackToRawURLOnRewritten404(t *testing.T) {
	h := NewHandler(t.TempDir())

	rawURL := "https://img10.360buyimg.com/n0/s500x500_jfs/t1/100631/foo.png"
	rewrittenURL := "https://img10.360buyimg.com/n7/jfs/t1/100631/foo.png"

	var requested []string
	h.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requested = append(requested, req.URL.String())
		if req.URL.String() == rewrittenURL {
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Header:     http.Header{"Content-Type": []string{"text/plain"}},
				Body:       io.NopCloser(strings.NewReader("not found")),
				Request:    req,
			}, nil
		}
		if req.URL.String() == rawURL {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"image/png"}},
				Body:       io.NopCloser(bytes.NewReader(samplePNG)),
				Request:    req,
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Body:       io.NopCloser(strings.NewReader("unexpected")),
			Request:    req,
		}, nil
	})

	reqPath := "/api/img?url=" + url.QueryEscape(rawURL)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, reqPath, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after fallback to rawURL, got %d (body=%s)", rec.Code, rec.Body.String())
	}
	if !bytes.Equal(rec.Body.Bytes(), samplePNG) {
		t.Fatalf("fallback response body mismatch")
	}
	if len(requested) != 2 || requested[0] != rewrittenURL || requested[1] != rawURL {
		t.Fatalf("expected upstream requests [%s, %s], got %v", rewrittenURL, rawURL, requested)
	}

	// Second request hits disk cache without re-requesting upstream.
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, reqPath, nil))
	if rec2.Code != http.StatusOK || len(requested) != 2 {
		t.Fatalf("expected cached 200 with 2 total upstream hits, got code=%d hits=%d", rec2.Code, len(requested))
	}
}

func TestWriteCacheSkipsDirScanUnderLimitAndSkipsRedundantCTFile(t *testing.T) {
	dir := t.TempDir()
	h := NewHandler(dir)
	h.maxBytes = 10 << 20 // 10 MB

	if got := h.CacheSize(); got != 0 {
		t.Fatalf("initial CacheSize() = %d, want 0", got)
	}

	// Place an untracked file directly in dir AFTER sizeOnce ran.
	// If writeCache does NOT re-scan dir when under maxBytes, CacheSize() reflects
	// only incremental atomic accounting (len(samplePNG)) rather than a full ReadDir scan.
	probePath := filepath.Join(dir, "untracked_probe.img")
	if err := os.WriteFile(probePath, bytes.Repeat([]byte("Z"), 123), 0o644); err != nil {
		t.Fatalf("write probe file: %v", err)
	}

	imgURL := "https://img.alicdn.com/fast-no-scan.png"
	h.writeCache(imgURL, samplePNG, "image/png")

	if got, want := h.CacheSize(), int64(len(samplePNG)); got != want {
		t.Fatalf("CacheSize() = %d, want %d (expected no directory re-scan while under maxBytes)", got, want)
	}

	// Verify .ct sidecar was omitted for detectable PNG content, while readCache still returns image/png
	// and does not touch disk mtime via os.Chtimes.
	bodyPath, ctPath := h.cachePaths(imgURL)
	if _, err := os.Stat(ctPath); !os.IsNotExist(err) {
		t.Fatalf("expected no .ct sidecar for detectable image/png, got err=%v", err)
	}
	oldTime := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	if err := os.Chtimes(bodyPath, oldTime, oldTime); err != nil {
		t.Fatalf("Chtimes setup: %v", err)
	}

	data, ct, ok := h.readCache(imgURL)
	if !ok || ct != "image/png" || !bytes.Equal(data, samplePNG) {
		t.Fatalf("readCache got ok=%v ct=%q len=%d", ok, ct, len(data))
	}
	info, err := os.Stat(bodyPath)
	if err != nil {
		t.Fatalf("Stat bodyPath: %v", err)
	}
	if !info.ModTime().Equal(oldTime) {
		t.Fatalf("expected readCache not to mutate disk mtime: got %v, want %v", info.ModTime(), oldTime)
	}
}

func TestSingleflightCoalescesConcurrentSameURL(t *testing.T) {
	h := NewHandler(t.TempDir())

	var upstreamHits atomic.Int32
	h.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		upstreamHits.Add(1)
		time.Sleep(35 * time.Millisecond)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"image/png"}},
			Body:       io.NopCloser(bytes.NewReader(samplePNG)),
			Request:    req,
		}, nil
	})

	const callers = 12
	reqPath := "/api/img?url=" + url.QueryEscape("https://img.alicdn.com/coalesce-me.png")
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, reqPath, nil))
			if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), samplePNG) {
				t.Errorf("unexpected coalesced response code=%d len=%d", rec.Code, rec.Body.Len())
			}
		}()
	}
	wg.Wait()

	if hits := upstreamHits.Load(); hits != 1 {
		t.Fatalf("expected singleflight to coalesce %d concurrent requests into 1 upstream fetch, got %d", callers, hits)
	}
}

func BenchmarkWriteAndReadCacheUnderLimit(b *testing.B) {
	dir := b.TempDir()
	h := NewHandler(dir)
	h.maxBytes = 100 << 20

	// Pre-populate 400 cached thumbnails to demonstrate O(1) writeCache without O(N) ReadDir/Stat.
	for i := 0; i < 400; i++ {
		u := fmt.Sprintf("https://img.alicdn.com/seed-%d.png", i)
		h.writeCache(u, samplePNG, "image/png")
	}

	b.Run("WriteCacheUnderMaxBytes", func(b *testing.B) {
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			u := fmt.Sprintf("https://img.alicdn.com/bench-%d.png", i%256)
			h.writeCache(u, samplePNG, "image/png")
		}
	})

	b.Run("ReadCacheHitPNG", func(b *testing.B) {
		target := "https://img.alicdn.com/seed-0.png"
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, ct, ok := h.readCache(target); !ok || ct != "image/png" {
				b.Fatalf("cache miss or wrong ct=%q", ct)
			}
		}
	})
}
