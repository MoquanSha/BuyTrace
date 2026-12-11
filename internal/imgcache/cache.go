package imgcache

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxConcurrency = 8
	fetchTimeout   = 8 * time.Second
	maxBodyBytes   = 5 * 1024 * 1024 // 5 MB
	maxCacheBytes  = 100 << 20       // 100 MB
	cacheControl   = "public, max-age=604800"
	defaultUA      = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"
)

var (
	reAliSize = regexp.MustCompile(`_\d+x\d+`)
	reJDSize  = regexp.MustCompile(`^/(?:n[0-5]/(?:s\d+x\d+_)?jfs/|s\d+x\d+_jfs/)`)
)

var allowedHostSuffixes = []string{
	"alicdn.com",
	"taobaocdn.com",
	"tbcdn.cn",
	"360buyimg.com",
	"jd.com",
	"pddpic.com",
	"pddugc.com",
	"yangkeduo.com",
	"pinduoduo.com",
}

type inflightCall struct {
	done       chan struct{}
	data       []byte
	ct         string
	statusCode int
	err        error
}

// Handler is an http.Handler that proxies and disk-caches product thumbnails
// from an explicit allowlist of Chinese e-commerce image CDNs.
type Handler struct {
	cacheDir string
	maxBytes int64
	client   *http.Client
	sem      chan struct{}
	lruMu    sync.Mutex

	totalBytes atomic.Int64
	sizeOnce   sync.Once
	lastAccess sync.Map // key -> int64 (UnixNano)

	inflightMu sync.Mutex
	inflight   map[string]*inflightCall
}

// NewHandler creates a new image cache HTTP handler storing cached files in cacheDir.
func NewHandler(cacheDir string) *Handler {
	if cacheDir != "" {
		_ = os.MkdirAll(cacheDir, 0o755)
	}

	var transport http.RoundTripper
	if dt, ok := http.DefaultTransport.(*http.Transport); ok {
		cloned := dt.Clone()
		cloned.MaxIdleConns = 64
		cloned.MaxIdleConnsPerHost = 16
		cloned.IdleConnTimeout = 90 * time.Second
		transport = cloned
	}

	h := &Handler{
		cacheDir: cacheDir,
		maxBytes: maxCacheBytes,
		sem:      make(chan struct{}, maxConcurrency),
		inflight: make(map[string]*inflightCall),
	}
	h.client = &http.Client{
		Timeout:   fetchTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("stopped after 5 redirects")
			}
			if !IsAllowedURL(req.URL) {
				return errors.New("redirect target is not in allowlist")
			}
			return nil
		},
	}
	return h
}

// IsAllowedURL reports whether u uses http/https and targets an allowlisted
// e-commerce CDN hostname (exact match or subdomain).
func IsAllowedURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	if u.User != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return false
	}
	for _, suffix := range allowedHostSuffixes {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return true
		}
	}
	return false
}

// ServeHTTP handles GET /api/img?url=... requests.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/img" && r.URL.Path != "/" && r.URL.Path != "" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	rawURL := strings.TrimSpace(r.URL.Query().Get("url"))
	if rawURL == "" {
		http.Error(w, "missing url parameter", http.StatusBadRequest)
		return
	}

	parsed, err := url.Parse(rawURL)
	if err != nil || !IsAllowedURL(parsed) {
		http.Error(w, "forbidden image url", http.StatusForbidden)
		return
	}

	// Serve from disk cache when present.
	if data, ct, ok := h.readCache(rawURL); ok {
		writeImageResponse(w, r, data, ct)
		return
	}

	data, ct, statusCode, err := h.fetchAndCacheSingleflight(r.Context(), rawURL, parsed)
	if err != nil {
		if statusCode == 0 {
			statusCode = http.StatusBadGateway
		}
		http.Error(w, err.Error(), statusCode)
		return
	}

	writeImageResponse(w, r, data, ct)
}

func (h *Handler) fetchAndCacheSingleflight(ctx context.Context, rawURL string, parsed *url.URL) ([]byte, string, int, error) {
	h.inflightMu.Lock()
	if call, ok := h.inflight[rawURL]; ok {
		h.inflightMu.Unlock()
		select {
		case <-call.done:
			return call.data, call.ct, call.statusCode, call.err
		case <-ctx.Done():
			return nil, "", http.StatusGatewayTimeout, errors.New("request canceled")
		}
	}
	call := &inflightCall{done: make(chan struct{})}
	h.inflight[rawURL] = call
	h.inflightMu.Unlock()

	go func() {
		defer func() {
			h.inflightMu.Lock()
			delete(h.inflight, rawURL)
			h.inflightMu.Unlock()
			close(call.done)
		}()

		bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), fetchTimeout)
		defer cancel()

		select {
		case h.sem <- struct{}{}:
			defer func() { <-h.sem }()
		case <-bgCtx.Done():
			call.statusCode = http.StatusGatewayTimeout
			call.err = errors.New("request canceled")
			return
		}

		if data, ct, ok := h.readCache(rawURL); ok {
			call.data = data
			call.ct = ct
			call.statusCode = http.StatusOK
			return
		}

		rewritten := rewriteThumbURL(rawURL)
		fetchTarget, err := url.Parse(rewritten)
		if err != nil || !IsAllowedURL(fetchTarget) {
			fetchTarget = parsed
		}

		data, ct, statusCode, err := h.fetchUpstream(bgCtx, fetchTarget)
		if err != nil &&
			fetchTarget.String() != parsed.String() &&
			statusCode != http.StatusForbidden &&
			statusCode != http.StatusRequestEntityTooLarge &&
			bgCtx.Err() == nil {
			// Automatically retry rawURL directly when a rewritten thumbnail URL fails (e.g. 404/403).
			data, ct, statusCode, err = h.fetchUpstream(bgCtx, parsed)
		}
		if err != nil {
			if statusCode == 0 {
				statusCode = http.StatusBadGateway
			}
			call.statusCode = statusCode
			call.err = err
			return
		}

		h.writeCache(rawURL, data, ct)
		call.data = data
		call.ct = ct
		call.statusCode = http.StatusOK
	}()

	select {
	case <-call.done:
		return call.data, call.ct, call.statusCode, call.err
	case <-ctx.Done():
		return nil, "", http.StatusGatewayTimeout, errors.New("request canceled")
	}
}

func (h *Handler) ensureSizeInit() {
	if h.cacheDir == "" {
		return
	}
	h.sizeOnce.Do(func() {
		var total int64
		entries, err := os.ReadDir(h.cacheDir)
		if err == nil {
			for _, d := range entries {
				if d.IsDir() {
					continue
				}
				name := d.Name()
				if strings.HasPrefix(name, ".imgcache-") {
					continue
				}
				info, statErr := d.Info()
				if statErr != nil {
					continue
				}
				total += info.Size()
				if strings.HasSuffix(name, ".img") {
					key := strings.TrimSuffix(name, ".img")
					h.lastAccess.LoadOrStore(key, info.ModTime().UnixNano())
				}
			}
		}
		h.totalBytes.Store(total)
	})
}

// CacheSize returns the total size in bytes of cached files in cacheDir.
func (h *Handler) CacheSize() int64 {
	if h.cacheDir == "" {
		return 0
	}
	h.ensureSizeInit()
	sz := h.totalBytes.Load()
	if sz < 0 {
		return 0
	}
	return sz
}

func (h *Handler) cacheKeyAndPaths(rawURL string) (key, bodyPath, ctPath string) {
	sum := sha256.Sum256([]byte(rawURL))
	key = hex.EncodeToString(sum[:])
	return key, filepath.Join(h.cacheDir, key+".img"), filepath.Join(h.cacheDir, key+".ct")
}

func (h *Handler) cachePaths(rawURL string) (bodyPath, ctPath string) {
	_, bodyPath, ctPath = h.cacheKeyAndPaths(rawURL)
	return bodyPath, ctPath
}

func rewriteThumbURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	switch {
	case host == "alicdn.com" || strings.HasSuffix(host, ".alicdn.com"),
		host == "taobaocdn.com" || strings.HasSuffix(host, ".taobaocdn.com"),
		host == "tbcdn.cn" || strings.HasSuffix(host, ".tbcdn.cn"):
		lowerPath := strings.ToLower(u.Path)
		if u.RawQuery == "" &&
			u.Path != "" &&
			!strings.HasSuffix(u.Path, "/") &&
			!reAliSize.MatchString(u.Path) &&
			!strings.HasSuffix(lowerPath, ".webp") &&
			!strings.HasSuffix(lowerPath, ".avif") {
			u.Path += "_160x160q80.jpg"
		}
	case host == "360buyimg.com" || strings.HasSuffix(host, ".360buyimg.com"):
		u.Path = reJDSize.ReplaceAllString(u.Path, "/n7/jfs/")
	case host == "pddpic.com" || strings.HasSuffix(host, ".pddpic.com"):
		if u.RawQuery == "" {
			u.RawQuery = "imageView2/2/w/160/q/80"
		}
	}
	return u.String()
}

func (h *Handler) readCache(rawURL string) ([]byte, string, bool) {
	if h.cacheDir == "" {
		return nil, "", false
	}
	key, bodyPath, ctPath := h.cacheKeyAndPaths(rawURL)
	data, err := os.ReadFile(bodyPath)
	if err != nil || len(data) == 0 {
		return nil, "", false
	}
	h.lastAccess.Store(key, time.Now().UnixNano())
	ct := detectImageContentType(data)
	if ct == "application/octet-stream" {
		if ctBytes, ctErr := os.ReadFile(ctPath); ctErr == nil {
			if savedCT := strings.TrimSpace(string(ctBytes)); savedCT != "" {
				ct = savedCT
			}
		}
	}
	return data, ct, true
}

func (h *Handler) writeCache(rawURL string, data []byte, contentType string) {
	if h.cacheDir == "" || len(data) == 0 {
		return
	}
	if err := os.MkdirAll(h.cacheDir, 0o755); err != nil {
		return
	}
	h.ensureSizeInit()

	h.lruMu.Lock()
	defer h.lruMu.Unlock()

	key, bodyPath, ctPath := h.cacheKeyAndPaths(rawURL)
	var prevSize int64
	if info, err := os.Stat(bodyPath); err == nil {
		prevSize += info.Size()
	}
	if info, err := os.Stat(ctPath); err == nil {
		prevSize += info.Size()
	}

	if err := atomicWriteFile(bodyPath, data); err != nil {
		return
	}

	var newCtSize int64
	if detectImageContentType(data) == contentType {
		_ = os.Remove(ctPath)
	} else {
		if err := atomicWriteFile(ctPath, []byte(contentType)); err == nil {
			newCtSize = int64(len(contentType))
		} else {
			_ = os.Remove(ctPath)
		}
	}

	h.lastAccess.Store(key, time.Now().UnixNano())
	newTotal := h.totalBytes.Add(int64(len(data)) + newCtSize - prevSize)
	if h.maxBytes > 0 && newTotal > h.maxBytes {
		h.evictLRULocked()
	}
}

type cacheEntry struct {
	key        string
	accessNano int64
	size       int64
}

func (h *Handler) evictLRULocked() {
	limit := h.maxBytes
	if limit <= 0 || h.cacheDir == "" {
		return
	}
	dirEntries, err := os.ReadDir(h.cacheDir)
	if err != nil {
		return
	}

	byKey := make(map[string]*cacheEntry)
	var total int64
	for _, d := range dirEntries {
		if d.IsDir() {
			continue
		}
		name := d.Name()
		var key string
		isImg := false
		switch {
		case strings.HasSuffix(name, ".img"):
			key = strings.TrimSuffix(name, ".img")
			isImg = true
		case strings.HasSuffix(name, ".ct"):
			key = strings.TrimSuffix(name, ".ct")
		default:
			continue
		}
		info, statErr := d.Info()
		if statErr != nil {
			continue
		}
		sz := info.Size()
		total += sz
		ce, ok := byKey[key]
		if !ok {
			ce = &cacheEntry{key: key, accessNano: info.ModTime().UnixNano()}
			byKey[key] = ce
		} else if isImg {
			ce.accessNano = info.ModTime().UnixNano()
		}
		ce.size += sz
	}

	for key, ce := range byKey {
		if v, ok := h.lastAccess.Load(key); ok {
			if ts, ok := v.(int64); ok && ts > 0 {
				ce.accessNano = ts
			}
		}
	}

	if total <= limit {
		h.totalBytes.Store(total)
		return
	}

	target := limit
	if limit >= 10<<20 {
		target = limit * 85 / 100
	}

	entries := make([]*cacheEntry, 0, len(byKey))
	for _, ce := range byKey {
		entries = append(entries, ce)
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].accessNano < entries[j].accessNano
	})

	for _, ce := range entries {
		if total <= target {
			break
		}
		_ = os.Remove(filepath.Join(h.cacheDir, ce.key+".img"))
		_ = os.Remove(filepath.Join(h.cacheDir, ce.key+".ct"))
		h.lastAccess.Delete(ce.key)
		total -= ce.size
	}
	if total < 0 {
		total = 0
	}
	h.totalBytes.Store(total)
}

func (h *Handler) fetchUpstream(parentCtx context.Context, target *url.URL) ([]byte, string, int, error) {
	ctx, cancel := context.WithTimeout(parentCtx, fetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, "", http.StatusBadRequest, fmt.Errorf("build upstream request: %w", err)
	}
	req.Header.Set("User-Agent", defaultUA)
	req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/*,*/*;q=0.8")
	if ref := cleanRefererForHost(target.Hostname()); ref != "" {
		req.Header.Set("Referer", ref)
	}

	resp, err := h.client.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, "", http.StatusGatewayTimeout, errors.New("upstream image fetch timed out")
		}
		if strings.Contains(err.Error(), "allowlist") {
			return nil, "", http.StatusForbidden, errors.New("forbidden redirect target")
		}
		return nil, "", http.StatusBadGateway, errors.New("failed to fetch upstream image")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", http.StatusBadGateway, fmt.Errorf("upstream returned status %d", resp.StatusCode)
	}

	limited := io.LimitReader(resp.Body, maxBodyBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, "", http.StatusBadGateway, errors.New("failed reading upstream image")
	}
	if len(data) == 0 {
		return nil, "", http.StatusBadGateway, errors.New("empty upstream image")
	}
	if len(data) > maxBodyBytes {
		return nil, "", http.StatusRequestEntityTooLarge, errors.New("image exceeds 5MB limit")
	}

	ct := normalizeContentType(resp.Header.Get("Content-Type"), data)
	return data, ct, http.StatusOK, nil
}

func cleanRefererForHost(host string) string {
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	switch {
	case h == "alicdn.com" || strings.HasSuffix(h, ".alicdn.com"),
		h == "taobaocdn.com" || strings.HasSuffix(h, ".taobaocdn.com"),
		h == "tbcdn.cn" || strings.HasSuffix(h, ".tbcdn.cn"):
		return "https://www.taobao.com/"
	case h == "360buyimg.com" || strings.HasSuffix(h, ".360buyimg.com"),
		h == "jd.com" || strings.HasSuffix(h, ".jd.com"):
		return "https://www.jd.com/"
	case h == "pddpic.com" || strings.HasSuffix(h, ".pddpic.com"),
		h == "pddugc.com" || strings.HasSuffix(h, ".pddugc.com"),
		h == "yangkeduo.com" || strings.HasSuffix(h, ".yangkeduo.com"),
		h == "pinduoduo.com" || strings.HasSuffix(h, ".pinduoduo.com"):
		return "https://mobile.yangkeduo.com/"
	default:
		return ""
	}
}

func normalizeContentType(headerVal string, data []byte) string {
	ct := strings.TrimSpace(strings.Split(headerVal, ";")[0])
	if strings.HasPrefix(strings.ToLower(ct), "image/") {
		return ct
	}
	return detectImageContentType(data)
}

func detectImageContentType(data []byte) string {
	detected := http.DetectContentType(data)
	if strings.HasPrefix(detected, "image/") {
		return detected
	}
	return "application/octet-stream"
}

func writeImageResponse(w http.ResponseWriter, r *http.Request, data []byte, contentType string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(data)
}

func atomicWriteFile(dst string, data []byte) error {
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".imgcache-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}
