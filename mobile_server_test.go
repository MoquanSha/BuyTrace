package main

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/fstest"

	"buytrace/internal/db"
	"buytrace/internal/imgcache"
	"buytrace/internal/model"
)

func newTestMobileApp(t *testing.T) (*App, string) {
	t.Helper()
	tmpDir := t.TempDir()

	store, err := db.Open(filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.SeedDemoData(); err != nil {
		t.Fatalf("SeedDemoData: %v", err)
	}

	fakeAssets := fstest.MapFS{
		"frontend/dist/index.html": {Data: []byte("<html><body>BuyTrace Mobile</body></html>")},
	}

	app := &App{
		dataDir:    tmpDir,
		dbPath:     filepath.Join(tmpDir, "test.db"),
		cacheDir:   filepath.Join(tmpDir, "imgcache"),
		profileDir: filepath.Join(tmpDir, "profiles"),
		store:      store,
		imgHandler: imgcache.NewHandler(filepath.Join(tmpDir, "imgcache")),
		assets:     fakeAssets,
	}
	return app, "test-secret-token-123"
}

func TestMobileServerAuthAndEndpoints(t *testing.T) {
	app, token := newTestMobileApp(t)
	handler := app.buildMobileHandler(token)

	// 1. index.html should be served without token so mobile browser can load the UI.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET / expected 200, got %d", rec.Code)
	}

	// 2. API endpoints must reject missing or wrong token with 401.
	for _, path := range []string{"/api/orders", "/api/stats", "/api/accounts", "/api/addresses", "/api/img?url=https://img.alicdn.com/a.jpg"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s without token expected 401, got %d", path, rec.Code)
		}

		reqBad := httptest.NewRequest(http.MethodGet, path, nil)
		reqBad.Header.Set("X-BuyTrace-Token", "wrong-token")
		recBad := httptest.NewRecorder()
		handler.ServeHTTP(recBad, reqBad)
		if recBad.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s with wrong token expected 401, got %d", path, recBad.Code)
		}
	}

	// 3. Valid X-BuyTrace-Token header should return orders.
	reqOrders := httptest.NewRequest(http.MethodGet, "/api/orders?limit=5", nil)
	reqOrders.Header.Set("X-BuyTrace-Token", token)
	recOrders := httptest.NewRecorder()
	handler.ServeHTTP(recOrders, reqOrders)
	if recOrders.Code != http.StatusOK {
		t.Fatalf("GET /api/orders expected 200, got %d: %s", recOrders.Code, recOrders.Body.String())
	}
	var searchRes model.SearchResult
	if err := json.Unmarshal(recOrders.Body.Bytes(), &searchRes); err != nil {
		t.Fatalf("decode /api/orders: %v", err)
	}
	if searchRes.Total == 0 || len(searchRes.Items) == 0 {
		t.Fatalf("expected demo orders in /api/orders, got total=%d len=%d", searchRes.Total, len(searchRes.Items))
	}

	// 4. Valid ?token= query param should return stats.
	reqStats := httptest.NewRequest(http.MethodGet, "/api/stats?token="+token, nil)
	recStats := httptest.NewRecorder()
	handler.ServeHTTP(recStats, reqStats)
	if recStats.Code != http.StatusOK {
		t.Fatalf("GET /api/stats expected 200, got %d: %s", recStats.Code, recStats.Body.String())
	}
	var stats model.DashboardStats
	if err := json.Unmarshal(recStats.Body.Bytes(), &stats); err != nil {
		t.Fatalf("decode /api/stats: %v", err)
	}
	if stats.TotalOrders == 0 {
		t.Fatalf("expected non-zero TotalOrders in /api/stats")
	}

	// 5. Valid token on /api/img with disallowed host should pass auth and return 403 from imgcache.
	reqImg := httptest.NewRequest(http.MethodGet, "/api/img?url=https://evil.example.com/a.jpg&token="+token, nil)
	recImg := httptest.NewRecorder()
	handler.ServeHTTP(recImg, reqImg)
	if recImg.Code != http.StatusForbidden {
		t.Fatalf("GET /api/img disallowed host expected 403, got %d", recImg.Code)
	}

	// 6. Insert order with AddressFP, verify /api/addresses and /api/orders?addressFp= forwarding.
	if _, _, err := app.store.UpsertOrders([]model.OrderItem{
		{
			Platform:         model.PlatformJD,
			OrderID:          "mobile-addr-test-1",
			ItemIndex:        0,
			Title:            "测试地址过滤商品",
			Price:            99.0,
			TotalAmount:      99.0,
			Quantity:         1,
			Status:           "已完成",
			StatusCategory:   model.StatusCategoryReceived,
			OrderTime:        "2026-06-01 12:00:00",
			AddressFP:        "addr12345678",
			AddressRegion:    "上海市 浦东新区",
			AddressRecipient: "张*",
		},
	}); err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	reqAddrs := httptest.NewRequest(http.MethodGet, "/api/addresses", nil)
	reqAddrs.Header.Set("X-BuyTrace-Token", token)
	recAddrs := httptest.NewRecorder()
	handler.ServeHTTP(recAddrs, reqAddrs)
	if recAddrs.Code != http.StatusOK {
		t.Fatalf("GET /api/addresses expected 200, got %d: %s", recAddrs.Code, recAddrs.Body.String())
	}
	var addrGroups []model.AddressGroup
	if err := json.Unmarshal(recAddrs.Body.Bytes(), &addrGroups); err != nil {
		t.Fatalf("decode /api/addresses: %v", err)
	}
	foundFP := false
	for _, g := range addrGroups {
		if g.FP == "addr12345678" && g.ItemCount == 1 {
			foundFP = true
			break
		}
	}
	if !foundFP {
		t.Fatalf("expected address group addr12345678 in /api/addresses, got %+v", addrGroups)
	}

	reqAddrOrders := httptest.NewRequest(http.MethodGet, "/api/orders?addressFp=addr12345678&token="+token, nil)
	recAddrOrders := httptest.NewRecorder()
	handler.ServeHTTP(recAddrOrders, reqAddrOrders)
	if recAddrOrders.Code != http.StatusOK {
		t.Fatalf("GET /api/orders?addressFp= expected 200, got %d: %s", recAddrOrders.Code, recAddrOrders.Body.String())
	}
	var addrRes model.SearchResult
	if err := json.Unmarshal(recAddrOrders.Body.Bytes(), &addrRes); err != nil {
		t.Fatalf("decode /api/orders?addressFp=: %v", err)
	}
	if addrRes.Total != 1 || len(addrRes.Items) != 1 || addrRes.Items[0].OrderID != "mobile-addr-test-1" {
		t.Fatalf("expected 1 filtered order for addressFp=addr12345678, got total=%d items=%+v", addrRes.Total, addrRes.Items)
	}
}

func TestPickPreferredLANIPSkipsVPNPrefersEn0(t *testing.T) {
	candidates := []lanIPCandidate{
		{ifaceName: "utun3", ip: net.ParseIP("10.0.0.2")},
		{ifaceName: "en1", ip: net.ParseIP("192.168.1.50")},
		{ifaceName: "en0", ip: net.ParseIP("192.168.1.20")},
	}
	if got := pickPreferredLANIP(candidates); got != "192.168.1.20" {
		t.Errorf("expected en0 192.168.1.20, got %q", got)
	}

	// Only VPN + non-en0 LAN interface -> skips utun, picks eth0 RFC1918
	candidates2 := []lanIPCandidate{
		{ifaceName: "utun0", ip: net.ParseIP("198.18.0.1")},
		{ifaceName: "utun4", ip: net.ParseIP("10.8.0.5")},
		{ifaceName: "eth0", ip: net.ParseIP("172.16.5.10")},
	}
	if got := pickPreferredLANIP(candidates2); got != "172.16.5.10" {
		t.Errorf("expected eth0 172.16.5.10, got %q", got)
	}

	// Only VPN -> returns empty so detectLANIP falls back cleanly
	onlyVPN := []lanIPCandidate{
		{ifaceName: "utun3", ip: net.ParseIP("10.0.0.2")},
	}
	if got := pickPreferredLANIP(onlyVPN); got != "" {
		t.Errorf("expected empty when only utun present, got %q", got)
	}
}
