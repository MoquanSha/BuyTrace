package db

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"buytrace/internal/model"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "test.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%q) failed: %v", dbPath, err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})
	return store
}

func TestOpenPragmasAndSchema(t *testing.T) {
	store := openTestStore(t)

	var journalMode string
	if err := store.db.QueryRow("PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Errorf("expected journal_mode=wal, got %q", journalMode)
	}

	var busyTimeout int
	if err := store.db.QueryRow("PRAGMA busy_timeout;").Scan(&busyTimeout); err != nil {
		t.Fatalf("query busy_timeout: %v", err)
	}
	if busyTimeout != 5000 {
		t.Errorf("expected busy_timeout=5000, got %d", busyTimeout)
	}
}

func TestUpsertOrdersIdempotentAndFTSSync(t *testing.T) {
	store := openTestStore(t)

	items := []model.OrderItem{
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "TB-1001",
			ItemIndex:   0,
			Title:       "膳魔师不锈钢保温水杯 500ml",
			SKU:         "星空灰",
			ShopName:    "膳魔师官方旗舰店",
			Price:       189.0,
			TotalAmount: 189.0,
			Quantity:    1,
			Status:      "待收货",
			OrderTime:   "2026-06-15 10:20:30",
		},
		{
			Platform:    model.PlatformJD,
			OrderID:     "JD-2001",
			ItemIndex:   0,
			Title:       "罗技 MX Master 3S 无线蓝牙静音鼠标",
			SKU:         "石墨黑",
			ShopName:    "罗技京东自营旗舰店",
			Price:       599.0,
			TotalAmount: 599.0,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   "2026-06-20 18:00:00",
		},
	}

	ins, upd, err := store.UpsertOrders(items)
	if err != nil {
		t.Fatalf("first UpsertOrders: %v", err)
	}
	if ins != 2 || upd != 0 {
		t.Fatalf("expected inserted=2 updated=0, got inserted=%d updated=%d", ins, upd)
	}

	// Identical re-upsert must be idempotent.
	ins, upd, err = store.UpsertOrders(items)
	if err != nil {
		t.Fatalf("second UpsertOrders: %v", err)
	}
	if ins != 0 || upd != 0 {
		t.Fatalf("expected idempotent inserted=0 updated=0, got inserted=%d updated=%d", ins, upd)
	}

	// HasOrder check: TB-1001 is still shipping ("待收货") so it needs refresh (false),
	// whereas JD-2001 is settled ("已完成") and >30 days old so it returns true.
	exists, err := store.HasOrder(model.PlatformTaobao, "TB-1001")
	if err != nil || exists {
		t.Fatalf("HasOrder(taobao, TB-1001 shipping) = %v, %v; want false, nil", exists, err)
	}
	exists, err = store.HasOrder(model.PlatformJD, "JD-2001")
	if err != nil || !exists {
		t.Fatalf("HasOrder(jd, JD-2001 settled) = %v, %v; want true, nil", exists, err)
	}
	exists, err = store.HasOrder(model.PlatformPDD, "NON-EXISTENT")
	if err != nil || exists {
		t.Fatalf("HasOrder(pdd, NON-EXISTENT) = %v, %v; want false, nil", exists, err)
	}

	// Update title & status and verify FTS5 update trigger syncs index.
	items[0].Title = "象印钛合金便携咖啡杯 480ml"
	items[0].Status = "交易成功"
	ins, upd, err = store.UpsertOrders(items[:1])
	if err != nil {
		t.Fatalf("update UpsertOrders: %v", err)
	}
	if ins != 0 || upd != 1 {
		t.Fatalf("expected inserted=0 updated=1, got inserted=%d updated=%d", ins, upd)
	}

	// Old title must no longer match via FTS5.
	oldRes, err := store.SearchOrders(model.SearchFilter{Query: "保温水杯"})
	if err != nil {
		t.Fatalf("search old title: %v", err)
	}
	if oldRes.Total != 0 {
		t.Errorf("expected 0 results for replaced title, got %d", oldRes.Total)
	}

	// New title must match via FTS5.
	newRes, err := store.SearchOrders(model.SearchFilter{Query: "咖啡杯"})
	if err != nil {
		t.Fatalf("search new title: %v", err)
	}
	if newRes.Total != 1 || newRes.Items[0].Status != "交易成功" {
		t.Fatalf("expected 1 updated result, got %+v", newRes)
	}

	// DeleteOrder and verify FTS5 delete trigger removes it.
	if err := store.DeleteOrder(newRes.Items[0].ID); err != nil {
		t.Fatalf("DeleteOrder: %v", err)
	}
	afterDel, err := store.SearchOrders(model.SearchFilter{Query: "咖啡杯"})
	if err != nil {
		t.Fatalf("search after delete: %v", err)
	}
	if afterDel.Total != 0 {
		t.Errorf("expected 0 results after delete, got %d", afterDel.Total)
	}
}

func TestHybridCJKSearchAndFilters(t *testing.T) {
	store := openTestStore(t)

	items := []model.OrderItem{
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "ORD-A1",
			ItemIndex:   0,
			Title:       "膳魔师不锈钢保温水杯 500ml",
			SKU:         "星空灰 / 100%密封",
			ShopName:    "膳魔师官方旗舰店",
			Price:       189,
			TotalAmount: 189,
			Quantity:    1,
			Status:      "交易成功",
			OrderTime:   "2026-01-15 09:00:00",
		},
		{
			Platform:    model.PlatformJD,
			OrderID:     "ORD-B2",
			ItemIndex:   0,
			Title:       "罗技 MX Master 3S 无线静音鼠标",
			SKU:         "石墨黑",
			ShopName:    "罗技京东自营",
			Price:       599,
			TotalAmount: 599,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   "2026-02-10 14:30:00",
		},
		{
			Platform:    model.PlatformPDD,
			OrderID:     "ORD-C3",
			ItemIndex:   0,
			Title:       `Keychron "Q1" 无线机械键盘`,
			SKU:         "碳黑色_香蕉轴",
			ShopName:    "外设专营店",
			Price:       999,
			TotalAmount: 999,
			Quantity:    1,
			Status:      "已签收",
			OrderTime:   "2026-03-05 21:15:00",
		},
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "ORD-D4",
			ItemIndex:   0,
			Title:       "大益普洱茶 7542 饼茶",
			SKU:         "357g",
			ShopName:    "大益官方店",
			Price:       288,
			TotalAmount: 288,
			Quantity:    1,
			Status:      "交易成功",
			OrderTime:   "2026-03-20 11:00:00",
		},
	}
	if _, _, err := store.UpsertOrders(items); err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	tests := []struct {
		name      string
		filter    model.SearchFilter
		wantTotal int
		wantFirst string
	}{
		{
			name:      "2-rune CJK LIKE search 水杯",
			filter:    model.SearchFilter{Query: "水杯"},
			wantTotal: 1,
			wantFirst: "ORD-A1",
		},
		{
			name:      "2-rune CJK LIKE search 鼠标",
			filter:    model.SearchFilter{Query: "鼠标"},
			wantTotal: 1,
			wantFirst: "ORD-B2",
		},
		{
			name:      "1-rune CJK LIKE search 茶",
			filter:    model.SearchFilter{Query: "茶"},
			wantTotal: 1,
			wantFirst: "ORD-D4",
		},
		{
			name:      "mixed short+long tokens LIKE search",
			filter:    model.SearchFilter{Query: "罗技 鼠标"},
			wantTotal: 1,
			wantFirst: "ORD-B2",
		},
		{
			name:      "3+ rune CJK FTS5 trigram search",
			filter:    model.SearchFilter{Query: "机械键盘"},
			wantTotal: 1,
			wantFirst: "ORD-C3",
		},
		{
			name:      "FTS5 multi-token across title and shop",
			filter:    model.SearchFilter{Query: "保温水杯 膳魔师"},
			wantTotal: 1,
			wantFirst: "ORD-A1",
		},
		{
			name:      "FTS5 embedded quotes safely escaped",
			filter:    model.SearchFilter{Query: `"Q1"`},
			wantTotal: 1,
			wantFirst: "ORD-C3",
		},
		{
			name:      "LIKE percent wildcard escaped literally",
			filter:    model.SearchFilter{Query: "%"},
			wantTotal: 1,
			wantFirst: "ORD-A1",
		},
		{
			name:      "LIKE underscore wildcard escaped literally",
			filter:    model.SearchFilter{Query: "_"},
			wantTotal: 1,
			wantFirst: "ORD-C3",
		},
		{
			name:      "search by order_id",
			filter:    model.SearchFilter{Query: "ORD-B2"},
			wantTotal: 1,
			wantFirst: "ORD-B2",
		},
		{
			name:      "filter by platform",
			filter:    model.SearchFilter{Platform: model.PlatformTaobao},
			wantTotal: 2,
			wantFirst: "ORD-D4",
		},
		{
			name:      "date range inclusive of end day time",
			filter:    model.SearchFilter{StartDate: "2026-02-01", EndDate: "2026-03-05"},
			wantTotal: 2,
			wantFirst: "ORD-C3",
		},
		{
			name:      "sort amount_desc",
			filter:    model.SearchFilter{SortBy: "amount_desc"},
			wantTotal: 4,
			wantFirst: "ORD-C3",
		},
		{
			name:      "sort amount_asc",
			filter:    model.SearchFilter{SortBy: "amount_asc"},
			wantTotal: 4,
			wantFirst: "ORD-A1",
		},
		{
			name:      "pagination limit and offset",
			filter:    model.SearchFilter{SortBy: "amount_desc", Limit: 2, Offset: 1},
			wantTotal: 4,
			wantFirst: "ORD-B2",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res, err := store.SearchOrders(tc.filter)
			if err != nil {
				t.Fatalf("SearchOrders(%+v): %v", tc.filter, err)
			}
			if res.Total != tc.wantTotal {
				t.Errorf("Total = %d, want %d (items=%+v)", res.Total, tc.wantTotal, res.Items)
			}
			if tc.wantFirst != "" && (len(res.Items) == 0 || res.Items[0].OrderID != tc.wantFirst) {
				got := ""
				if len(res.Items) > 0 {
					got = res.Items[0].OrderID
				}
				t.Errorf("first item OrderID = %q, want %q", got, tc.wantFirst)
			}
			if res.QueryMs < 0 {
				t.Errorf("QueryMs = %v, want >= 0", res.QueryMs)
			}
		})
	}
}

func TestDashboardStatsMultiItemAndMonthlyLimit(t *testing.T) {
	store := openTestStore(t)

	// Empty DB check.
	emptyStats, err := store.GetDashboardStats()
	if err != nil {
		t.Fatalf("GetDashboardStats empty: %v", err)
	}
	if emptyStats.TotalOrders != 0 || emptyStats.TotalItems != 0 || emptyStats.HasDemoData {
		t.Fatalf("unexpected empty stats: %+v", emptyStats)
	}
	if len(emptyStats.Platforms) != 3 {
		t.Fatalf("expected 3 default platforms, got %d", len(emptyStats.Platforms))
	}

	// Insert multi-item order (should count as 1 order, 2 items, 150.00 total — not 300.00)
	// plus 14 months of JD orders to verify 12-month cap.
	items := []model.OrderItem{
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "TB-MULTI",
			ItemIndex:   0,
			Title:       "商品一",
			Price:       50,
			TotalAmount: 150,
			Quantity:    1,
			OrderTime:   "2026-06-01 12:00:00",
		},
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "TB-MULTI",
			ItemIndex:   1,
			Title:       "商品二",
			Price:       100,
			TotalAmount: 150,
			Quantity:    1,
			OrderTime:   "2026-06-01 12:00:00",
		},
	}
	baseMonth := time.Date(2025, 5, 10, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 14; i++ {
		m := baseMonth.AddDate(0, i, 0)
		items = append(items, model.OrderItem{
			Platform:    model.PlatformJD,
			OrderID:     fmt.Sprintf("JD-M-%02d", i),
			ItemIndex:   0,
			Title:       fmt.Sprintf("月度商品 %d", i),
			Price:       100,
			TotalAmount: 100,
			Quantity:    1,
			OrderTime:   m.Format("2006-01-02 15:04:05"),
		})
	}

	if _, _, err := store.UpsertOrders(items); err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	stats, err := store.GetDashboardStats()
	if err != nil {
		t.Fatalf("GetDashboardStats: %v", err)
	}
	if stats.TotalOrders != 15 {
		t.Errorf("TotalOrders = %d, want 15", stats.TotalOrders)
	}
	if stats.TotalItems != 16 {
		t.Errorf("TotalItems = %d, want 16", stats.TotalItems)
	}
	if stats.TotalAmount != 1550.0 {
		t.Errorf("TotalAmount = %.2f, want 1550.00", stats.TotalAmount)
	}
	if len(stats.Monthly) != 12 {
		t.Fatalf("Monthly len = %d, want 12", len(stats.Monthly))
	}
	if stats.Monthly[0].Month >= stats.Monthly[11].Month {
		t.Errorf("Monthly not ascending: first=%s last=%s", stats.Monthly[0].Month, stats.Monthly[11].Month)
	}
	if stats.Monthly[11].Month != "2026-06" {
		t.Errorf("latest month = %s, want 2026-06", stats.Monthly[11].Month)
	}
}

func TestAccountStatusesAndSyncMeta(t *testing.T) {
	store := openTestStore(t)
	profileBase := t.TempDir()

	// Create a non-empty profile dir for taobao only.
	tbDir := filepath.Join(profileBase, model.PlatformTaobao)
	if err := os.MkdirAll(tbDir, 0o755); err != nil {
		t.Fatalf("mkdir taobao profile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tbDir, "Local State"), []byte("{}"), 0o644); err != nil {
		t.Fatalf("write profile file: %v", err)
	}

	if err := store.UpdateSyncMeta(model.PlatformTaobao, "success", "同步完成 5 笔"); err != nil {
		t.Fatalf("UpdateSyncMeta: %v", err)
	}
	if _, _, err := store.UpsertOrders([]model.OrderItem{
		{Platform: model.PlatformTaobao, OrderID: "TB-1", ItemIndex: 0, Title: "测试商品A"},
		{Platform: model.PlatformTaobao, OrderID: "TB-1", ItemIndex: 1, Title: "测试商品B"},
		{Platform: model.PlatformJD, OrderID: "JD-1", ItemIndex: 0, Title: "测试商品C"},
	}); err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	statuses, err := store.GetAccountStatuses(profileBase)
	if err != nil {
		t.Fatalf("GetAccountStatuses: %v", err)
	}
	if len(statuses) != 3 {
		t.Fatalf("expected 3 statuses, got %d", len(statuses))
	}

	tb := statuses[0]
	if tb.Platform != model.PlatformTaobao || !tb.HasProfile || tb.LastStatus != "success" || tb.OrderCount != 1 {
		t.Errorf("unexpected taobao status: %+v", tb)
	}
	if _, err := time.Parse(time.RFC3339, tb.LastSyncAt); err != nil {
		t.Errorf("LastSyncAt %q is not RFC3339: %v", tb.LastSyncAt, err)
	}

	jd := statuses[1]
	if jd.Platform != model.PlatformJD || jd.HasProfile || jd.OrderCount != 1 {
		t.Errorf("unexpected jd status: %+v", jd)
	}
}

func TestSeedAndClearDemoData(t *testing.T) {
	store := openTestStore(t)

	// Insert one real order first.
	if _, _, err := store.UpsertOrders([]model.OrderItem{
		{
			Platform:    model.PlatformJD,
			OrderID:     "REAL-001",
			ItemIndex:   0,
			Title:       "真实购买的显示器",
			Price:       1999,
			TotalAmount: 1999,
			Quantity:    1,
			OrderTime:   "2026-05-01 10:00:00",
			IsDemo:      false,
		},
	}); err != nil {
		t.Fatalf("insert real order: %v", err)
	}

	n1, err := store.SeedDemoData()
	if err != nil {
		t.Fatalf("SeedDemoData: %v", err)
	}
	if n1 < 10 {
		t.Fatalf("expected >= 10 demo items inserted, got %d", n1)
	}

	// Second seed must be idempotent.
	n2, err := store.SeedDemoData()
	if err != nil {
		t.Fatalf("second SeedDemoData: %v", err)
	}
	if n2 != 0 {
		t.Errorf("expected 0 newly inserted demo items on second call, got %d", n2)
	}

	stats, err := store.GetDashboardStats()
	if err != nil {
		t.Fatalf("GetDashboardStats: %v", err)
	}
	if !stats.HasDemoData {
		t.Errorf("expected HasDemoData=true after SeedDemoData")
	}

	// Verify short Chinese demo query works.
	res, err := store.SearchOrders(model.SearchFilter{Query: "水杯"})
	if err != nil || res.Total == 0 {
		t.Fatalf("expected demo search for 水杯 to match, got total=%d err=%v", res.Total, err)
	}

	// Clear demo data and confirm real order remains intact.
	if err := store.ClearDemoData(); err != nil {
		t.Fatalf("ClearDemoData: %v", err)
	}
	statsAfter, err := store.GetDashboardStats()
	if err != nil {
		t.Fatalf("GetDashboardStats after clear: %v", err)
	}
	if statsAfter.HasDemoData {
		t.Errorf("expected HasDemoData=false after ClearDemoData")
	}
	if statsAfter.TotalOrders != 1 {
		t.Errorf("expected real order to survive ClearDemoData, TotalOrders=%d", statsAfter.TotalOrders)
	}
}

func TestConcurrentAccess(t *testing.T) {
	store := openTestStore(t)

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 10; i++ {
				_, _, err := store.UpsertOrders([]model.OrderItem{
					{
						Platform:    model.PlatformTaobao,
						OrderID:     fmt.Sprintf("CONC-%d-%d", worker, i),
						ItemIndex:   0,
						Title:       fmt.Sprintf("并发测试保温水杯 %d-%d", worker, i),
						Price:       99.5,
						TotalAmount: 99.5,
						Quantity:    1,
						OrderTime:   "2026-06-01 12:00:00",
					},
				})
				if err != nil {
					t.Errorf("concurrent upsert: %v", err)
					return
				}
				if _, err := store.SearchOrders(model.SearchFilter{Query: "水杯"}); err != nil {
					t.Errorf("concurrent search: %v", err)
					return
				}
				if _, err := store.GetDashboardStats(); err != nil {
					t.Errorf("concurrent stats: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestStatusClassificationAndFilteredStats(t *testing.T) {
	cases := []struct {
		status string
		want   string
	}{
		{"交易成功", model.StatusCategoryReceived},
		{"已完成", model.StatusCategoryReceived},
		{"已签收", model.StatusCategoryReceived},
		{"换货成功", model.StatusCategoryReceived},
		{"卖家已发货", model.StatusCategoryShipping},
		{"运输中", model.StatusCategoryShipping},
		{"等待收货", model.StatusCategoryShipping},
		{"请上门自提", model.StatusCategoryShipping},
		{"待付款", model.StatusCategoryPending},
		{"待发货", model.StatusCategoryPending},
		{"退款成功", model.StatusCategoryClosed},
		{"极速退款", model.StatusCategoryClosed},
		{"交易关闭", model.StatusCategoryClosed},
		{"已取消", model.StatusCategoryClosed},
	}
	for _, tc := range cases {
		if got := model.ClassifyStatus(tc.status); got != tc.want {
			t.Errorf("ClassifyStatus(%q) = %q, want %q", tc.status, got, tc.want)
		}
	}

	store := openTestStore(t)
	_, _, err := store.UpsertOrders([]model.OrderItem{
		{Platform: model.PlatformTaobao, OrderID: "S-1", ItemIndex: 0, Title: "电脑保护壳", TotalAmount: 100, Status: "交易成功", OrderTime: "2026-12-01 10:00:00"},
		{Platform: model.PlatformJD, OrderID: "S-2", ItemIndex: 0, Title: "电脑支架", TotalAmount: 200, Status: "等待收货", OrderTime: "2026-12-05 10:00:00"},
		{Platform: model.PlatformTaobao, OrderID: "S-3", ItemIndex: 0, Title: "电脑鼠标", TotalAmount: 128, Status: "极速退款", OrderTime: "2026-12-06 10:00:00"},
		{Platform: model.PlatformPDD, OrderID: "S-4", ItemIndex: 0, Title: "咖啡豆", TotalAmount: 50, Status: "待发货", OrderTime: "2026-10-01 10:00:00"},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// Filter by query="电脑" + StartDate="2026-12-01": 3 matching orders, EffectiveAmount=300 (excludes refunded 128)
	res, err := store.SearchOrders(model.SearchFilter{
		Query:     "电脑",
		StartDate: "2026-12-01",
		EndDate:   "2026-12-09",
	})
	if err != nil {
		t.Fatalf("SearchOrders: %v", err)
	}
	if res.Total != 3 || res.Stats == nil {
		t.Fatalf("expected 3 items with stats, got total=%d stats=%v", res.Total, res.Stats)
	}
	if res.Stats.TotalOrders != 3 || res.Stats.EffectiveAmount != 300 || res.Stats.ClosedAmount != 128 {
		t.Errorf("unexpected filtered stats: %+v", res.Stats)
	}
	if res.Stats.StatusCounts[model.StatusCategoryReceived] != 1 ||
		res.Stats.StatusCounts[model.StatusCategoryShipping] != 1 ||
		res.Stats.StatusCounts[model.StatusCategoryClosed] != 1 {
		t.Errorf("unexpected status counts: %+v", res.Stats.StatusCounts)
	}

	// Filter by StatusCategory="shipping" while preserving StatusCounts for the outer filter
	shipRes, err := store.SearchOrders(model.SearchFilter{
		Query:          "电脑",
		StatusCategory: model.StatusCategoryShipping,
	})
	if err != nil {
		t.Fatalf("SearchOrders shipping: %v", err)
	}
	if shipRes.Total != 1 || shipRes.Items[0].OrderID != "S-2" || shipRes.Items[0].StatusCategory != model.StatusCategoryShipping {
		t.Errorf("unexpected shipping filter result: %+v", shipRes)
	}
	if shipRes.Stats == nil || shipRes.Stats.StatusCounts[model.StatusCategoryReceived] != 1 || shipRes.Stats.StatusCounts[model.StatusCategoryClosed] != 1 {
		t.Errorf("expected outer statusCounts preserved when status tab active, got %+v", shipRes.Stats)
	}
}

func TestRelaxedTotalAndDateSwap(t *testing.T) {
	store := openTestStore(t)
	_, _, err := store.UpsertOrders([]model.OrderItem{
		{Platform: model.PlatformTaobao, OrderID: "R-1", ItemIndex: 0, Title: "蓝牙降噪耳机", TotalAmount: 300, Status: "交易成功", OrderTime: "2026-05-10 10:00:00"},
		{Platform: model.PlatformJD, OrderID: "R-2", ItemIndex: 0, Title: "蓝牙机械键盘", TotalAmount: 500, Status: "已完成", OrderTime: "2026-05-20 10:00:00"},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// Query matches 2 items overall, but filtering by platform=pdd yields 0 -> RelaxedTotal=2
	res, err := store.SearchOrders(model.SearchFilter{
		Query:    "蓝牙",
		Platform: model.PlatformPDD,
	})
	if err != nil {
		t.Fatalf("SearchOrders relaxed: %v", err)
	}
	if res.Total != 0 || res.RelaxedTotal != 2 {
		t.Errorf("expected Total=0 RelaxedTotal=2, got Total=%d RelaxedTotal=%d", res.Total, res.RelaxedTotal)
	}

	// Swapped StartDate and EndDate should still return both items.
	swapped, err := store.SearchOrders(model.SearchFilter{
		StartDate: "2026-05-31",
		EndDate:   "2026-05-01",
	})
	if err != nil {
		t.Fatalf("SearchOrders swapped dates: %v", err)
	}
	if swapped.Total != 2 {
		t.Errorf("expected Total=2 with swapped dates, got %d", swapped.Total)
	}
}

func TestSoftDeleteRestoreAndCacheInvalidation(t *testing.T) {
	store := openTestStore(t)
	_, _, err := store.UpsertOrders([]model.OrderItem{
		{Platform: model.PlatformTaobao, OrderID: "D-1", ItemIndex: 0, Title: "测试商品A", TotalAmount: 100, Status: "交易成功", OrderTime: "2026-06-01 10:00:00"},
		{Platform: model.PlatformTaobao, OrderID: "D-1", ItemIndex: 1, Title: "测试商品B", TotalAmount: 100, Status: "交易成功", OrderTime: "2026-06-01 10:00:00"},
		{Platform: model.PlatformJD, OrderID: "D-2", ItemIndex: 0, Title: "测试商品C", TotalAmount: 200, Status: "已完成", OrderTime: "2026-06-02 10:00:00"},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// Prime cache
	stats1, err := store.GetDashboardStats()
	if err != nil || stats1.TotalItems != 3 {
		t.Fatalf("initial GetDashboardStats: %+v, err=%v", stats1, err)
	}

	res, err := store.SearchOrders(model.SearchFilter{Query: "测试商品A"})
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("SearchOrders A: %+v, err=%v", res, err)
	}
	if res.Items[0].OrderItemCount != 2 {
		t.Errorf("expected OrderItemCount=2, got %d", res.Items[0].OrderItemCount)
	}
	targetID := res.Items[0].ID

	if err := store.DeleteOrder(targetID); err != nil {
		t.Fatalf("DeleteOrder: %v", err)
	}

	// Search and stats should reflect soft deletion
	resAfterDel, err := store.SearchOrders(model.SearchFilter{})
	if err != nil || resAfterDel.Total != 2 {
		t.Fatalf("expected Total=2 after soft delete, got %d, err=%v", resAfterDel.Total, err)
	}
	stats2, err := store.GetDashboardStats()
	if err != nil || stats2.TotalItems != 2 {
		t.Fatalf("expected cached stats invalidated (TotalItems=2), got %+v, err=%v", stats2, err)
	}

	// Restore order
	if err := store.RestoreOrder(targetID); err != nil {
		t.Fatalf("RestoreOrder: %v", err)
	}
	stats3, err := store.GetDashboardStats()
	if err != nil || stats3.TotalItems != 3 {
		t.Fatalf("expected TotalItems=3 after restore, got %+v, err=%v", stats3, err)
	}
}

func TestAddressGroupingAliasingAndEffectiveAmount(t *testing.T) {
	store := openTestStore(t)
	fp1, reg1, rec1 := model.ComputeAddressFingerprint("上海市", "上海市", "浦东新区", "张江路100号", "张三", "138****1111")
	fp2, reg2, rec2 := model.ComputeAddressFingerprint("北京市", "北京市", "海淀区", "中关村大街1号", "李四", "139****2222")

	_, _, err := store.UpsertOrders([]model.OrderItem{
		{
			Platform: model.PlatformTaobao, OrderID: "A-1", ItemIndex: 0, Title: "商品1",
			TotalAmount: 100, Status: "交易成功", OrderTime: "2026-07-01 10:00:00",
			AddressFP: fp1, AddressRegion: reg1, AddressRecipient: rec1,
		},
		{
			Platform: model.PlatformTaobao, OrderID: "A-2", ItemIndex: 0, Title: "商品2",
			TotalAmount: 80, Status: "极速退款", OrderTime: "2026-07-05 10:00:00",
			AddressFP: fp1, AddressRegion: reg1, AddressRecipient: rec1,
		},
		{
			Platform: model.PlatformJD, OrderID: "A-3", ItemIndex: 0, Title: "商品3",
			TotalAmount: 250, Status: "已完成", OrderTime: "2026-07-10 10:00:00",
			AddressFP: fp2, AddressRegion: reg2, AddressRecipient: rec2,
		},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// Re-sync A-1 with updated status and empty address fields -> must preserve existing address fields!
	_, upd, err := store.UpsertOrders([]model.OrderItem{
		{
			Platform: model.PlatformTaobao, OrderID: "A-1", ItemIndex: 0, Title: "商品1",
			TotalAmount: 100, Status: "已完成", OrderTime: "2026-07-01 10:00:00",
		},
	})
	if err != nil || upd != 1 {
		t.Fatalf("re-sync A-1: upd=%d err=%v", upd, err)
	}

	groups, err := store.GetAddressGroups()
	if err != nil {
		t.Fatalf("GetAddressGroups: %v", err)
	}
	if len(groups) != 2 || groups[0].FP != fp1 || groups[0].ItemCount != 2 || groups[0].OrderCount != 2 {
		t.Fatalf("unexpected address groups: %+v", groups)
	}

	if err := store.SetAddressAlias(fp1, "公司地址"); err != nil {
		t.Fatalf("SetAddressAlias: %v", err)
	}

	// Filter by AddressFP
	addrRes, err := store.SearchOrders(model.SearchFilter{AddressFP: fp1})
	if err != nil {
		t.Fatalf("SearchOrders AddressFP: %v", err)
	}
	if addrRes.Total != 2 || addrRes.Items[0].AddressLabel != "公司地址" {
		t.Errorf("unexpected AddressFP search result: %+v", addrRes)
	}

	// Verify EffectiveAmount consistency across DashboardStats, PlatformStat, MonthlyStat
	stats, err := store.GetDashboardStats()
	if err != nil {
		t.Fatalf("GetDashboardStats: %v", err)
	}
	if stats.EffectiveAmount != 350 || stats.ClosedAmount != 80 || stats.TotalAmount != 430 {
		t.Errorf("unexpected dashboard amounts: %+v", stats)
	}
	if len(stats.Platforms) < 2 || stats.Platforms[0].EffectiveAmount != 100 || stats.Platforms[1].EffectiveAmount != 250 {
		t.Errorf("unexpected platform effective amounts: %+v", stats.Platforms)
	}
	if len(stats.Monthly) != 1 || stats.Monthly[0].EffectiveAmount != 350 || stats.Monthly[0].TotalAmount != 430 {
		t.Errorf("unexpected monthly effective amounts: %+v", stats.Monthly)
	}
	if len(stats.Addresses) != 2 || stats.Addresses[0].Alias != "公司地址" || stats.Addresses[0].Label != "公司地址" {
		t.Errorf("unexpected dashboard addresses: %+v", stats.Addresses)
	}

	// Virtual orders without address_fp still count as known once settled and older than 30 days.
	if _, _, err := store.UpsertOrders([]model.OrderItem{
		{Platform: model.PlatformJD, OrderID: "JD-NOADDR", ItemIndex: 0, Title: "无地址虚拟京东单", TotalAmount: 10, Status: "已完成", OrderTime: "2026-01-01 10:00:00"},
		{Platform: model.PlatformTaobao, OrderID: "TB-NOADDR", ItemIndex: 0, Title: "无地址淘宝单", TotalAmount: 20, Status: "交易成功", OrderTime: "2026-01-01 10:00:00"},
	}); err != nil {
		t.Fatalf("UpsertOrders no-addr: %v", err)
	}
	if ok, err := store.HasOrder(model.PlatformJD, "JD-NOADDR"); err != nil || !ok {
		t.Errorf("expected HasOrder=true for settled virtual JD order without address_fp, got ok=%v err=%v", ok, err)
	}
	if ok, err := store.HasOrder(model.PlatformTaobao, "TB-NOADDR"); err != nil || !ok {
		t.Errorf("expected HasOrder=true for settled Taobao order without address_fp, got ok=%v err=%v", ok, err)
	}

	// __empty__ address filter matches only unaddressed items.
	emptyRes, err := store.SearchOrders(model.SearchFilter{AddressFP: "__empty__"})
	if err != nil {
		t.Fatalf("SearchOrders __empty__: %v", err)
	}
	if emptyRes.Total != 2 {
		t.Errorf("expected 2 unaddressed items, got %d", emptyRes.Total)
	}

	// Duplicate coarse labels without custom aliases get disambiguated as #1, #2.
	if _, _, err := store.UpsertOrders([]model.OrderItem{
		{Platform: model.PlatformJD, OrderID: "JD-D1", ItemIndex: 0, Title: "同区A", AddressFP: "fp_dup_a", AddressRegion: "上海市 · 浦东新区", AddressRecipient: "张*"},
		{Platform: model.PlatformJD, OrderID: "JD-D2", ItemIndex: 0, Title: "同区B", AddressFP: "fp_dup_b", AddressRegion: "上海市 · 浦东新区", AddressRecipient: "张*"},
	}); err != nil {
		t.Fatalf("UpsertOrders dup-label: %v", err)
	}
	groups, err = store.GetAddressGroups()
	if err != nil {
		t.Fatalf("GetAddressGroups dup: %v", err)
	}
	var dupLabels []string
	for _, g := range groups {
		if g.FP == "fp_dup_a" || g.FP == "fp_dup_b" {
			dupLabels = append(dupLabels, g.Label)
		}
	}
	if len(dupLabels) != 2 || dupLabels[0] == dupLabels[1] || !strings.Contains(dupLabels[0], "#1") || !strings.Contains(dupLabels[1], "#2") {
		t.Errorf("expected disambiguated #1/#2 labels, got %v", dupLabels)
	}
}

func TestSameAliasAddressGroupingAndGlobalDisambiguation(t *testing.T) {
	store := openTestStore(t)

	_, _, err := store.UpsertOrders([]model.OrderItem{
		// Two different FPs (e.g. JD and PDD) that will share the same alias "家里"
		{Platform: model.PlatformJD, OrderID: "JD-H1", ItemIndex: 0, Title: "家用纸巾", TotalAmount: 50, Status: "已完成", OrderTime: "2026-06-01 10:00:00", AddressFP: "fp_jd_home", AddressRegion: "上海市 · 浦东新区 · 世纪大道", AddressRecipient: "张*"},
		{Platform: model.PlatformPDD, OrderID: "PDD-H1", ItemIndex: 0, Title: "家用咖啡", TotalAmount: 80, Status: "已签收", OrderTime: "2026-06-02 10:00:00", AddressFP: "fp_pdd_home", AddressRegion: "拼多多地址 #6362", AddressRecipient: ""},
		{Platform: model.PlatformPDD, OrderID: "PDD-H2", ItemIndex: 0, Title: "家用洗发水", TotalAmount: 60, Status: "已签收", OrderTime: "2026-06-03 10:00:00", AddressFP: "fp_pdd_home", AddressRegion: "拼多多地址 #6362", AddressRecipient: ""},
		// Two unaliased FPs sharing identical coarse label -> #1 (2 items) and #2 (1 item) globally
		{Platform: model.PlatformJD, OrderID: "JD-U1", ItemIndex: 0, Title: "办公键盘", TotalAmount: 200, Status: "已完成", OrderTime: "2026-05-01 10:00:00", AddressFP: "fp_dup_1", AddressRegion: "北京市 · 海淀区", AddressRecipient: "李*"},
		{Platform: model.PlatformJD, OrderID: "JD-U2", ItemIndex: 0, Title: "办公鼠标", TotalAmount: 100, Status: "已完成", OrderTime: "2026-05-02 10:00:00", AddressFP: "fp_dup_1", AddressRegion: "北京市 · 海淀区", AddressRecipient: "李*"},
		{Platform: model.PlatformPDD, OrderID: "PDD-U1", ItemIndex: 0, Title: "办公垫", TotalAmount: 30, Status: "已签收", OrderTime: "2026-06-05 10:00:00", AddressFP: "fp_dup_2", AddressRegion: "北京市 · 海淀区", AddressRecipient: "李*"},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// Give both home FPs the same alias "家里"
	if err := store.SetAddressAlias("fp_jd_home", "家里"); err != nil {
		t.Fatalf("SetAddressAlias jd: %v", err)
	}
	if err := store.SetAddressAlias("fp_pdd_home", "家里"); err != nil {
		t.Fatalf("SetAddressAlias pdd: %v", err)
	}

	groups, err := store.GetAddressGroups()
	if err != nil {
		t.Fatalf("GetAddressGroups: %v", err)
	}
	if len(groups) != 3 {
		t.Fatalf("expected 3 address groups (1 merged alias + 2 unaliased), got %d: %+v", len(groups), groups)
	}
	home := groups[0]
	if home.FP != "alias:家里" || home.GroupKey != "alias:家里" || home.Alias != "家里" || home.Label != "家里" || home.ItemCount != 3 || home.OrderCount != 3 {
		t.Errorf("unexpected merged alias group: %+v", home)
	}
	if len(home.FPs) != 2 || home.FPs[0] != "fp_jd_home" || home.FPs[1] != "fp_pdd_home" {
		t.Errorf("expected sorted member FPs [fp_jd_home fp_pdd_home], got %v", home.FPs)
	}

	// Filtering by alias:家里 returns all 3 items across JD and PDD
	resHome, err := store.SearchOrders(model.SearchFilter{AddressFP: "alias:家里"})
	if err != nil {
		t.Fatalf("SearchOrders alias:家里: %v", err)
	}
	if resHome.Total != 3 {
		t.Errorf("expected Total=3 for alias:家里, got %d", resHome.Total)
	}

	// Global #1/#2 must match between SearchOrders items and AddressGroup, even when filtered to PDD only!
	resPDD, err := store.SearchOrders(model.SearchFilter{Platform: model.PlatformPDD})
	if err != nil {
		t.Fatalf("SearchOrders pdd: %v", err)
	}
	var pddDupItemLabel string
	for _, it := range resPDD.Items {
		if it.AddressFP == "fp_dup_2" {
			pddDupItemLabel = it.AddressLabel
		}
	}
	var pddDupGroupLabel string
	for _, g := range resPDD.Stats.Addresses {
		if g.FP == "fp_dup_2" {
			pddDupGroupLabel = g.Label
		}
	}
	if pddDupItemLabel != "北京市 · 海淀区 · 李* #2" || pddDupGroupLabel != "北京市 · 海淀区 · 李* #2" {
		t.Errorf("expected stable global #2 label under platform filter, got item=%q group=%q", pddDupItemLabel, pddDupGroupLabel)
	}

	// Renaming alias group "alias:家里" -> "新家" updates all member FPs
	if err := store.SetAddressAlias("alias:家里", "新家"); err != nil {
		t.Fatalf("rename alias group: %v", err)
	}
	resNewHome, err := store.SearchOrders(model.SearchFilter{AddressFP: "alias:新家"})
	if err != nil || resNewHome.Total != 3 {
		t.Fatalf("expected 3 items under alias:新家, got total=%d err=%v", resNewHome.Total, err)
	}

	// Clearing alias group "alias:新家" -> "" unmerges member FPs
	if err := store.SetAddressAlias("alias:新家", ""); err != nil {
		t.Fatalf("clear alias group: %v", err)
	}
	unmerged, err := store.GetAddressGroups()
	if err != nil {
		t.Fatalf("GetAddressGroups after clear: %v", err)
	}
	if len(unmerged) != 4 {
		t.Errorf("expected 4 unmerged groups after clearing alias, got %d: %+v", len(unmerged), unmerged)
	}
}

func TestPartialRefundMultiItemAndUnpaidStats(t *testing.T) {
	store := openTestStore(t)

	_, _, err := store.UpsertOrders([]model.OrderItem{
		// 1. Multi-item partial refund (exact match): total 40.40, item0 refunded (13.50), item1 active (26.90)
		{Platform: model.PlatformTaobao, OrderID: "TB-PART-1", ItemIndex: 0, Title: "退款子项", Price: 13.50, TotalAmount: 40.40, Quantity: 1, Status: "退款成功", OrderTime: "2026-08-05 10:00:00"},
		{Platform: model.PlatformTaobao, OrderID: "TB-PART-1", ItemIndex: 1, Title: "保留子项", Price: 26.90, TotalAmount: 40.40, Quantity: 1, Status: "卖家已发货", OrderTime: "2026-08-05 10:00:00"},
		// 2. Multi-item partial refund with order coupon (pro-rated): total 90.00, item0 40 (closed), item1 60 (received) -> closed 36, effective 54
		{Platform: model.PlatformTaobao, OrderID: "TB-PART-2", ItemIndex: 0, Title: "优惠退款项", Price: 40.00, TotalAmount: 90.00, Quantity: 1, Status: "极速退款", OrderTime: "2026-08-06 10:00:00"},
		{Platform: model.PlatformTaobao, OrderID: "TB-PART-2", ItemIndex: 1, Title: "优惠保留项", Price: 60.00, TotalAmount: 90.00, Quantity: 1, Status: "交易成功", OrderTime: "2026-08-06 10:00:00"},
		// 3. Unpaid pending order: excluded from EffectiveAmount (and NOT counted in ClosedAmount)
		{Platform: model.PlatformPDD, OrderID: "PDD-UNPAID", ItemIndex: 0, Title: "未付款订单", Price: 100.00, TotalAmount: 100.00, Quantity: 1, Status: "待付款", OrderTime: "2026-08-07 10:00:00"},
		// 4. Paid pending order: INCLUDED in EffectiveAmount
		{Platform: model.PlatformPDD, OrderID: "PDD-PAID-PEND", ItemIndex: 0, Title: "待发货订单", Price: 50.00, TotalAmount: 50.00, Quantity: 1, Status: "待发货", OrderTime: "2026-08-08 10:00:00"},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	stats, err := store.GetDashboardStats()
	if err != nil {
		t.Fatalf("GetDashboardStats: %v", err)
	}
	// TotalAmount: 40.40 + 90.00 + 100.00 + 50.00 = 280.40
	// ClosedAmount: 13.50 + 36.00 = 49.50
	// EffectiveAmount: 26.90 + 54.00 + 0 (unpaid) + 50.00 = 130.90
	if stats.TotalAmount != 280.40 || stats.ClosedAmount != 49.50 || stats.EffectiveAmount != 130.90 {
		t.Errorf("unexpected overall amounts: total=%.2f closed=%.2f eff=%.2f", stats.TotalAmount, stats.ClosedAmount, stats.EffectiveAmount)
	}
	if len(stats.Monthly) != 1 || stats.Monthly[0].Month != "2026-08" || stats.Monthly[0].EffectiveAmount != 130.90 || stats.Monthly[0].TotalAmount != 280.40 {
		t.Errorf("unexpected monthly amounts: %+v", stats.Monthly)
	}
	if stats.Platforms[0].Platform != model.PlatformTaobao || stats.Platforms[0].EffectiveAmount != 80.90 {
		t.Errorf("unexpected taobao effective amount: %+v", stats.Platforms[0])
	}
	if stats.Platforms[2].Platform != model.PlatformPDD || stats.Platforms[2].EffectiveAmount != 50.00 {
		t.Errorf("unexpected pdd effective amount: %+v", stats.Platforms[2])
	}
}

func TestSoftDeleteNonResurrectionAndHasOrderFreshness(t *testing.T) {
	store := openTestStore(t)
	now := time.Now()
	recentTime := now.AddDate(0, 0, -5).Format("2006-01-02 15:04:05")
	oldTime := now.AddDate(0, 0, -45).Format("2006-01-02 15:04:05")

	_, _, err := store.UpsertOrders([]model.OrderItem{
		{Platform: model.PlatformJD, OrderID: "FRESH-SHIP", ItemIndex: 0, Title: "在途老单", Status: "等待收货", OrderTime: oldTime},
		{Platform: model.PlatformJD, OrderID: "FRESH-PEND", ItemIndex: 0, Title: "待发老单", Status: "待发货", OrderTime: oldTime},
		{Platform: model.PlatformJD, OrderID: "FRESH-REC-NEW", ItemIndex: 0, Title: "近30天已签收", Status: "已完成", OrderTime: recentTime},
		{Platform: model.PlatformJD, OrderID: "FRESH-CLOSED-NEW", ItemIndex: 0, Title: "近30天已退款", Status: "退款成功", OrderTime: recentTime},
		{Platform: model.PlatformJD, OrderID: "FRESH-REC-OLD", ItemIndex: 0, Title: "45天前已完成虚拟单", Status: "已完成", OrderTime: oldTime},
		{Platform: model.PlatformPDD, OrderID: "DEL-1", ItemIndex: 0, Title: "软删商品", Status: "待收货", OrderTime: recentTime},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// Soft-delete DEL-1
	res, err := store.SearchOrders(model.SearchFilter{Query: "软删商品"})
	if err != nil || len(res.Items) != 1 {
		t.Fatalf("find DEL-1: %+v err=%v", res, err)
	}
	if err := store.DeleteOrder(res.Items[0].ID); err != nil {
		t.Fatalf("DeleteOrder: %v", err)
	}

	// Re-upserting DEL-1 with changed fields must NOT resurrect or mutate it (inserted=0, updated=0)
	ins, upd, err := store.UpsertOrders([]model.OrderItem{
		{Platform: model.PlatformPDD, OrderID: "DEL-1", ItemIndex: 0, Title: "软删商品修改标题", Status: "已签收", OrderTime: recentTime},
	})
	if err != nil || ins != 0 || upd != 0 {
		t.Fatalf("expected deleted row skipped (0, 0), got ins=%d upd=%d err=%v", ins, upd, err)
	}
	afterRes, _ := store.SearchOrders(model.SearchFilter{Query: "软删商品"})
	if afterRes.Total != 0 {
		t.Errorf("soft-deleted row must remain hidden, got Total=%d", afterRes.Total)
	}

	// HasOrder freshness checks
	checks := []struct {
		platform string
		orderID  string
		want     bool
	}{
		{model.PlatformJD, "FRESH-SHIP", false},
		{model.PlatformJD, "FRESH-PEND", false},
		{model.PlatformJD, "FRESH-REC-NEW", false},
		{model.PlatformJD, "FRESH-CLOSED-NEW", true},
		{model.PlatformJD, "FRESH-REC-OLD", true},
		{model.PlatformPDD, "DEL-1", true}, // soft-deleted counts as known
		{model.PlatformPDD, "MISSING", false},
	}
	for _, c := range checks {
		got, err := store.HasOrder(c.platform, c.orderID)
		if err != nil || got != c.want {
			t.Errorf("HasOrder(%s, %s) = (%v, %v), want (%v, nil)", c.platform, c.orderID, got, err, c.want)
		}
	}
}

func TestUpdateOrderItemStatusCountAndExport(t *testing.T) {
	store := openTestStore(t)

	_, _, err := store.UpsertOrders([]model.OrderItem{
		// Multi-item JD order
		{Platform: model.PlatformJD, OrderID: "JD-AFS-1", ItemIndex: 0, Title: "商品A", Price: 100, TotalAmount: 300, Quantity: 1, Status: "已完成", ItemURL: "https://item.jd.com/100111.html", OrderTime: "2026-09-01 10:00:00"},
		{Platform: model.PlatformJD, OrderID: "JD-AFS-1", ItemIndex: 1, Title: "商品B", Price: 200, TotalAmount: 300, Quantity: 1, Status: "已完成", ItemURL: "https://item.jd.com/100222.html", OrderTime: "2026-09-01 10:00:00"},
		// Single-item JD order without wareId in URL (tests single-row fallback)
		{Platform: model.PlatformJD, OrderID: "JD-AFS-2", ItemIndex: 0, Title: "商品C", Price: 298, TotalAmount: 298, Quantity: 1, Status: "已完成", OrderTime: "2026-09-02 10:00:00"},
		// PDD order for empty-hint full-order update
		{Platform: model.PlatformPDD, OrderID: "PDD-AFS-1", ItemIndex: 0, Title: "商品D", Price: 50, TotalAmount: 50, Quantity: 1, Status: "已签收", OrderTime: "2026-09-03 10:00:00"},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// Prime cache
	if _, err := store.GetDashboardStats(); err != nil {
		t.Fatalf("GetDashboardStats: %v", err)
	}

	// 1. Update only item 0 of JD-AFS-1 via wareId hint
	n, err := store.UpdateOrderItemStatus(model.PlatformJD, "JD-AFS-1", "100111", "退货退款")
	if err != nil || n != 1 {
		t.Fatalf("UpdateOrderItemStatus matched hint: n=%d err=%v, want 1", n, err)
	}
	// Repeat call is idempotent (0 affected)
	nRepeat, err := store.UpdateOrderItemStatus(model.PlatformJD, "JD-AFS-1", "100111", "退货退款")
	if err != nil || nRepeat != 0 {
		t.Fatalf("UpdateOrderItemStatus repeat: n=%d err=%v, want 0", nRepeat, err)
	}
	// Non-matching hint on multi-item order must NOT fall back to updating other items
	nMiss, err := store.UpdateOrderItemStatus(model.PlatformJD, "JD-AFS-1", "999999", "退货退款")
	if err != nil || nMiss != 0 {
		t.Fatalf("UpdateOrderItemStatus miss on multi-item: n=%d err=%v, want 0", nMiss, err)
	}

	// 2. Non-matching hint on single-item order falls back to updating that single row
	nFallback, err := store.UpdateOrderItemStatus(model.PlatformJD, "JD-AFS-2", "100230882817", "退货退款")
	if err != nil || nFallback != 1 {
		t.Fatalf("UpdateOrderItemStatus single-row fallback: n=%d err=%v, want 1", nFallback, err)
	}

	// 3. Empty itemHint updates all active rows for order
	nAll, err := store.UpdateOrderItemStatus(model.PlatformPDD, "PDD-AFS-1", "", "退款成功")
	if err != nil || nAll != 1 {
		t.Fatalf("UpdateOrderItemStatus empty hint: n=%d err=%v, want 1", nAll, err)
	}

	// Stats cache must be invalidated: JD-AFS-1 has 200 effective + 100 closed, JD-AFS-2 298 closed, PDD-AFS-1 50 closed
	stats, err := store.GetDashboardStats()
	if err != nil {
		t.Fatalf("GetDashboardStats after AFS: %v", err)
	}
	if stats.EffectiveAmount != 200 || stats.ClosedAmount != 448 {
		t.Errorf("expected eff=200 closed=448 after AFS updates, got eff=%.2f closed=%.2f", stats.EffectiveAmount, stats.ClosedAmount)
	}

	// CountPlatformOrders & ExportOrders
	jdCnt, err := store.CountPlatformOrders(model.PlatformJD)
	if err != nil || jdCnt != 2 {
		t.Errorf("CountPlatformOrders(jd) = (%d, %v), want (2, nil)", jdCnt, err)
	}
	exported, err := store.ExportOrders(model.SearchFilter{Platform: model.PlatformJD})
	if err != nil || len(exported) != 3 {
		t.Errorf("ExportOrders(jd) len=%d err=%v, want 3", len(exported), err)
	}
}

func TestBackfillStatusCategoryReclassifiesExistingRows(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "reclassify.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open 1: %v", err)
	}
	// Insert rows directly with stale/wrong status_category values (simulating old DB)
	if _, err := store.db.Exec(`
		INSERT INTO orders (platform, order_id, item_index, title, status, status_category, order_time)
		VALUES
		  ('pdd', 'OLD-EX-1', 0, '换货中商品', '待用户寄回换货商品', 'closed', '2026-11-01 10:00:00'),
		  ('pdd', 'OLD-DISP-1', 0, '售后中商品', '待用户处理售后申请', 'closed', '2026-11-02 10:00:00'),
		  ('taobao', 'OLD-REJ-1', 0, '退款关闭商品', '退款关闭', 'closed', '2026-11-03 10:00:00')
	`); err != nil {
		t.Fatalf("seed stale rows: %v", err)
	}
	_ = store.Close()

	// Re-open triggers backfillStatusCategory on all rows WHERE status != ''
	store2, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open 2: %v", err)
	}
	defer store2.Close()

	res, err := store2.SearchOrders(model.SearchFilter{})
	if err != nil || len(res.Items) != 3 {
		t.Fatalf("SearchOrders after reopen: %+v err=%v", res, err)
	}
	got := make(map[string]string)
	for _, it := range res.Items {
		got[it.OrderID] = it.StatusCategory
	}
	if got["OLD-EX-1"] != model.StatusCategoryShipping ||
		got["OLD-DISP-1"] != model.StatusCategoryShipping ||
		got["OLD-REJ-1"] != model.StatusCategoryReceived {
		t.Errorf("expected stale rows reclassified on startup, got %+v", got)
	}
}

func TestSearchOrdersFacetedStatsByTimeAndFilters(t *testing.T) {
	store := openTestStore(t)
	fpA, regA, recA := model.ComputeAddressFingerprint("上海市", "上海市", "浦东新区", "张江路100号", "张三", "138****1111")
	fpB, regB, recB := model.ComputeAddressFingerprint("北京市", "北京市", "海淀区", "中关村大街1号", "李四", "139****2222")
	fpC, regC, recC := model.ComputeAddressFingerprint("江苏省", "南京市", "江宁区", "秣陵街道9号", "王五", "137****3333")

	now := time.Now()
	recentTime := now.AddDate(0, 0, -2).Format("2006-01-02 12:00:00")
	oldTime := now.AddDate(0, 0, -40).Format("2006-01-02 12:00:00")
	sevenDaysAgo := now.AddDate(0, 0, -6).Format("2006-01-02")

	_, _, err := store.UpsertOrders([]model.OrderItem{
		// Recent (last 7 days): Address A on JD (shipping), unaddressed on Taobao (received)
		{
			Platform: model.PlatformJD, OrderID: "REC-JD-1", ItemIndex: 0, Title: "近7天京东有地址",
			TotalAmount: 100, Status: "待收货", OrderTime: recentTime,
			AddressFP: fpA, AddressRegion: regA, AddressRecipient: recA,
		},
		{
			Platform: model.PlatformTaobao, OrderID: "REC-TB-1", ItemIndex: 0, Title: "近7天淘宝无地址",
			TotalAmount: 50, Status: "交易成功", OrderTime: recentTime,
		},
		// Old (40 days ago): Address B on JD (received), Address C on PDD (closed), unaddressed on PDD (shipping)
		{
			Platform: model.PlatformJD, OrderID: "OLD-JD-1", ItemIndex: 0, Title: "40天前京东地址B",
			TotalAmount: 200, Status: "已完成", OrderTime: oldTime,
			AddressFP: fpB, AddressRegion: regB, AddressRecipient: recB,
		},
		{
			Platform: model.PlatformPDD, OrderID: "OLD-PDD-1", ItemIndex: 0, Title: "40天前拼多多地址C",
			TotalAmount: 30, Status: "已退款", OrderTime: oldTime,
			AddressFP: fpC, AddressRegion: regC, AddressRecipient: recC,
		},
		{
			Platform: model.PlatformPDD, OrderID: "OLD-PDD-2", ItemIndex: 0, Title: "40天前拼多多无地址",
			TotalAmount: 20, Status: "待收货", OrderTime: oldTime,
		},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// 1. Time filter only (last 7 days): only Address A should appear, unaddressed = 1, platformCounts only recent.
	res7d, err := store.SearchOrders(model.SearchFilter{StartDate: sevenDaysAgo})
	if err != nil {
		t.Fatalf("SearchOrders 7d: %v", err)
	}
	if res7d.Stats == nil {
		t.Fatalf("expected non-nil Stats")
	}
	if len(res7d.Stats.Addresses) != 1 || res7d.Stats.Addresses[0].FP != fpA {
		t.Errorf("expected only Address A in 7d window, got %+v", res7d.Stats.Addresses)
	}
	if res7d.Stats.UnaddressedItems != 1 || res7d.Stats.UnaddressedOrders != 1 {
		t.Errorf("expected UnaddressedItems=1, UnaddressedOrders=1 in 7d window, got items=%d orders=%d",
			res7d.Stats.UnaddressedItems, res7d.Stats.UnaddressedOrders)
	}
	if res7d.Stats.PlatformCounts[model.PlatformJD] != 1 ||
		res7d.Stats.PlatformCounts[model.PlatformTaobao] != 1 ||
		res7d.Stats.PlatformCounts[model.PlatformPDD] != 0 {
		t.Errorf("unexpected 7d PlatformCounts: %+v", res7d.Stats.PlatformCounts)
	}

	// 2. Time filter + Address A selected: items filtered to Address A, but Address facet & unaddressed omit AddressFP.
	resAddr, err := store.SearchOrders(model.SearchFilter{StartDate: sevenDaysAgo, AddressFP: fpA})
	if err != nil {
		t.Fatalf("SearchOrders 7d + AddressA: %v", err)
	}
	if resAddr.Total != 1 || len(resAddr.Items) != 1 {
		t.Errorf("expected 1 item for Address A, got total=%d", resAddr.Total)
	}
	if len(resAddr.Stats.Addresses) != 1 || resAddr.Stats.Addresses[0].FP != fpA {
		t.Errorf("expected Addresses facet to still contain Address A, got %+v", resAddr.Stats.Addresses)
	}
	if resAddr.Stats.UnaddressedItems != 1 {
		t.Errorf("expected UnaddressedItems=1 (omitting AddressFP), got %d", resAddr.Stats.UnaddressedItems)
	}

	// 3. Time filter + StatusCategory = shipping: StatusCounts still shows both shipping and received in 7d window.
	resShip, err := store.SearchOrders(model.SearchFilter{
		StartDate:      sevenDaysAgo,
		StatusCategory: model.StatusCategoryShipping,
	})
	if err != nil {
		t.Fatalf("SearchOrders 7d + shipping: %v", err)
	}
	if resShip.Total != 1 {
		t.Errorf("expected 1 shipping item in 7d, got %d", resShip.Total)
	}
	sc := resShip.Stats.StatusCounts
	if sc[model.StatusCategoryShipping] != 1 || sc[model.StatusCategoryReceived] != 1 || sc[model.StatusCategoryClosed] != 0 {
		t.Errorf("expected StatusCounts shipping=1 received=1 closed=0, got %+v", sc)
	}
}

func TestActiveAndInboxFilteringAndRelaxedTotal(t *testing.T) {
	store := openTestStore(t)
	fpA, regA, recA := model.ComputeAddressFingerprint("上海市", "上海市", "浦东新区", "张江路1号", "张三", "")
	fpB, regB, recB := model.ComputeAddressFingerprint("北京市", "北京市", "海淀区", "中关村1号", "李四", "")

	_, _, err := store.UpsertOrders([]model.OrderItem{
		{Platform: model.PlatformJD, OrderID: "ST-1", ItemIndex: 0, Title: "在途机械键盘", Price: 300, TotalAmount: 300, Quantity: 1, Status: "运输中", OrderTime: "2026-12-08 10:00:00", AddressFP: fpA, AddressRegion: regA, AddressRecipient: recA},
		{Platform: model.PlatformTaobao, OrderID: "ST-2", ItemIndex: 0, Title: "待发显示器", Price: 1200, TotalAmount: 1200, Quantity: 1, Status: "待发货", OrderTime: "2026-12-07 10:00:00", AddressFP: fpA, AddressRegion: regA, AddressRecipient: recA},
		{Platform: model.PlatformPDD, OrderID: "ST-3", ItemIndex: 0, Title: "已收咖啡豆", Price: 80, TotalAmount: 80, Quantity: 1, Status: "电子券码已使用", OrderTime: "2026-12-06 10:00:00", AddressFP: fpA, AddressRegion: regA, AddressRecipient: recA},
		{Platform: model.PlatformJD, OrderID: "ST-4", ItemIndex: 0, Title: "退款蓝牙耳机", Price: 500, TotalAmount: 500, Quantity: 1, Status: "退款成功", OrderTime: "2026-12-05 10:00:00", AddressFP: fpB, AddressRegion: regB, AddressRecipient: recB},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// 1. statusCategory="active" excludes closed from items, stats, addresses, platform counts,
	// while keeping StatusCounts across all categories (including closed & inbox).
	activeRes, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryActive})
	if err != nil {
		t.Fatalf("SearchOrders active: %v", err)
	}
	if activeRes.Total != 3 || len(activeRes.Items) != 3 {
		t.Fatalf("expected 3 active items, got total=%d len=%d", activeRes.Total, len(activeRes.Items))
	}
	if activeRes.Stats == nil {
		t.Fatalf("expected non-nil stats")
	}
	if activeRes.Stats.TotalOrders != 3 || activeRes.Stats.PlatformCounts[model.PlatformJD] != 1 {
		t.Errorf("active stats should exclude closed JD order: totalOrders=%d platCounts=%+v", activeRes.Stats.TotalOrders, activeRes.Stats.PlatformCounts)
	}
	if len(activeRes.Stats.Addresses) != 1 || activeRes.Stats.Addresses[0].FP != fpA {
		t.Errorf("active addresses should exclude closed-only fpB, got %+v", activeRes.Stats.Addresses)
	}
	sc := activeRes.Stats.StatusCounts
	if sc[model.StatusCategoryActive] != 3 || sc[model.StatusCategoryInbox] != 2 ||
		sc[model.StatusCategoryShipping] != 1 || sc[model.StatusCategoryPending] != 1 ||
		sc[model.StatusCategoryReceived] != 1 || sc[model.StatusCategoryClosed] != 1 {
		t.Errorf("unexpected StatusCounts: %+v", sc)
	}

	// 2. statusCategory="inbox" returns only shipping + pending (2 items).
	inboxRes, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryInbox})
	if err != nil {
		t.Fatalf("SearchOrders inbox: %v", err)
	}
	if inboxRes.Total != 2 || len(inboxRes.Items) != 2 {
		t.Fatalf("expected 2 inbox items, got total=%d len=%d", inboxRes.Total, len(inboxRes.Items))
	}

	// 3. RelaxedTotal reports closed match when searching on statusCategory="active".
	relaxedRes, err := store.SearchOrders(model.SearchFilter{
		Query:          "退款蓝牙耳机",
		StatusCategory: model.StatusCategoryActive,
	})
	if err != nil {
		t.Fatalf("SearchOrders relaxed: %v", err)
	}
	if relaxedRes.Total != 0 || relaxedRes.RelaxedTotal != 1 {
		t.Errorf("expected Total=0 RelaxedTotal=1, got Total=%d RelaxedTotal=%d", relaxedRes.Total, relaxedRes.RelaxedTotal)
	}
}

func TestFreeGiftsFoldingSortingAndZeroOrderLinks(t *testing.T) {
	store := openTestStore(t)

	_, _, err := store.UpsertOrders([]model.OrderItem{
		// Laptop order + 2 in-order free gifts
		{Platform: model.PlatformJD, OrderID: "LAP-1", ItemIndex: 0, Title: "ThinkBook 16+ 笔记本电脑", ShopName: "联想京东自营", Price: 9274, TotalAmount: 9274, Quantity: 1, Status: "已完成", OrderTime: "2026-11-10 10:00:00"},
		{Platform: model.PlatformJD, OrderID: "LAP-1", ItemIndex: 1, Title: "赠品游戏鼠标垫", ShopName: "联想京东自营", Price: 0, TotalAmount: 9274, Quantity: 1, Status: "已完成", OrderTime: "2026-11-10 10:00:00"},
		{Platform: model.PlatformJD, OrderID: "LAP-1", ItemIndex: 2, Title: "赠品有线鼠标", ShopName: "联想京东自营", Price: 0, TotalAmount: 9274, Quantity: 1, Status: "已完成", OrderTime: "2026-11-10 10:00:00"},
		// All-zero-price multi-item JD order (OrderHasPricedItems must be false, must NOT fold/hide!)
		{Platform: model.PlatformJD, OrderID: "MULTI-0", ItemIndex: 0, Title: "合单物品甲", ShopName: "京东自营", Price: 0, TotalAmount: 300, Quantity: 1, Status: "已完成", OrderTime: "2026-11-08 10:00:00"},
		{Platform: model.PlatformJD, OrderID: "MULTI-0", ItemIndex: 1, Title: "合单物品乙", ShopName: "京东自营", Price: 0, TotalAmount: 300, Quantity: 1, Status: "已完成", OrderTime: "2026-11-08 10:00:00"},
		// Single-item PDD order where price > total_amount (discount coupon): must sort by total_amount (6699), not price (7099)!
		{Platform: model.PlatformPDD, OrderID: "PDD-DISC", ItemIndex: 0, Title: "折叠屏手机", ShopName: "数码旗舰店", Price: 7099, TotalAmount: 6699, Quantity: 1, Status: "已签收", OrderTime: "2026-11-09 10:00:00"},
		// Paid order + split-order companion ¥0 gift (10s later) + exchange replacement ¥0 order (3 days later)
		{Platform: model.PlatformJD, OrderID: "COAT-PAID", ItemIndex: 0, Title: "波司登（BOSIDENG）26秋新款90鹅绒立领轻暖羽绒服", ShopName: "波司登官方旗舰店", Price: 381.38, TotalAmount: 381.38, Quantity: 1, Status: "已完成", OrderTime: "2026-11-01 10:00:00"},
		{Platform: model.PlatformJD, OrderID: "COAT-COMP", ItemIndex: 0, Title: "【商家赠送】衣鞋清洗服务", ShopName: "波司登官方旗舰店", Price: 0, TotalAmount: 0, Quantity: 1, Status: "已完成", OrderTime: "2026-11-01 10:00:10"},
		{Platform: model.PlatformJD, OrderID: "COAT-EXCH", ItemIndex: 0, Title: "波司登(BOSIDENG)26秋新款90鹅绒立领轻暖羽绒服", ShopName: "波司登官方旗舰店", Price: 0, TotalAmount: 0, Quantity: 1, Status: "已完成", OrderTime: "2026-11-04 10:00:00"},
		// Standalone JD weixiu service shell -> hidden during browse
		{Platform: model.PlatformJD, OrderID: "WX-1", ItemIndex: 0, Title: "京东自营洗衣服务", ShopName: "京东", Price: 0, TotalAmount: 0, Quantity: 1, Status: "", OrderTime: "2026-10-01 10:00:00", OrderURL: "https://weixiu.jd.com/order/detail/1"},
		// Mid-priced item to verify sorting order
		{Platform: model.PlatformTaobao, OrderID: "TB-MID", ItemIndex: 0, Title: "鼠标垫单独购买款", ShopName: "外设店", Price: 50, TotalAmount: 50, Quantity: 1, Status: "交易成功", OrderTime: "2026-11-05 10:00:00"},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// 1. Default browse (Query == "") hides the 2 in-order gifts, 1 companion, 1 exchange, and 1 weixiu service shell!
	// Remaining browsable items: LAP-1 (1), MULTI-0 (2), PDD-DISC (1), COAT-PAID (1), TB-MID (1) = 6 items.
	browseRes, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryActive, SortBy: "amount_desc"})
	if err != nil {
		t.Fatalf("SearchOrders browse: %v", err)
	}
	if browseRes.Total != 6 || len(browseRes.Items) != 6 {
		t.Fatalf("expected 6 browsable cards, got total=%d len=%d", browseRes.Total, len(browseRes.Items))
	}
	if browseRes.Stats.StatusCounts[model.StatusCategoryActive] != 6 {
		t.Errorf("expected StatusCounts.active=6 matching browsable cards, got %d", browseRes.Stats.StatusCounts[model.StatusCategoryActive])
	}

	// Check amount_desc order: LAP-1 (9274) > PDD-DISC (6699) > COAT-PAID (381.38) > MULTI-0 (300,300) > TB-MID (50)
	if browseRes.Items[0].OrderID != "LAP-1" || browseRes.Items[1].OrderID != "PDD-DISC" || browseRes.Items[2].OrderID != "COAT-PAID" {
		t.Errorf("unexpected amount_desc order: %s, %s, %s", browseRes.Items[0].OrderID, browseRes.Items[1].OrderID, browseRes.Items[2].OrderID)
	}

	// Laptop card has its 2 gifts folded in GiftTitles
	if len(browseRes.Items[0].GiftTitles) != 2 || browseRes.Items[0].GiftTitles[0] != "赠品游戏鼠标垫" {
		t.Errorf("expected 2 folded gifts on LAP-1, got %+v", browseRes.Items[0].GiftTitles)
	}
	// Coat paid card has companion gift in GiftTitles AND exchange note in ExchangeNotes!
	if len(browseRes.Items[2].GiftTitles) != 1 || browseRes.Items[2].GiftTitles[0] != "【商家赠送】衣鞋清洗服务" {
		t.Errorf("expected companion gift folded on COAT-PAID, got %+v", browseRes.Items[2].GiftTitles)
	}
	if len(browseRes.Items[2].ExchangeNotes) != 1 || !strings.Contains(browseRes.Items[2].ExchangeNotes[0], "COAT-EXCH") {
		t.Errorf("expected exchange note linking COAT-EXCH on COAT-PAID, got %+v", browseRes.Items[2].ExchangeNotes)
	}
	// All-zero-price multi-item JD order has OrderHasPricedItems=false and empty GiftTitles
	if browseRes.Items[3].OrderHasPricedItems || len(browseRes.Items[3].GiftTitles) != 0 {
		t.Errorf("MULTI-0 should not be treated as gift bundle: hasPriced=%v gifts=%+v", browseRes.Items[3].OrderHasPricedItems, browseRes.Items[3].GiftTitles)
	}

	// 2. Keyword search finds the free gift AND sorts it at ¥0 (BELOW the ¥50 paid mouse pad!)
	searchRes, err := store.SearchOrders(model.SearchFilter{Query: "鼠标垫", SortBy: "amount_desc"})
	if err != nil {
		t.Fatalf("SearchOrders keyword: %v", err)
	}
	if searchRes.Total != 2 || len(searchRes.Items) != 2 {
		t.Fatalf("expected 2 mouse pad results, got %d", searchRes.Total)
	}
	if searchRes.Items[0].OrderID != "TB-MID" || searchRes.Items[1].OrderID != "LAP-1" {
		t.Errorf("expected ¥50 TB-MID before ¥0 gift LAP-1, got %s then %s", searchRes.Items[0].OrderID, searchRes.Items[1].OrderID)
	}
	if !searchRes.Items[1].OrderHasPricedItems {
		t.Errorf("expected OrderHasPricedItems=true on free gift row")
	}
}

func TestMarkOrderReceivedAndResyncProtection(t *testing.T) {
	store := openTestStore(t)

	_, _, err := store.UpsertOrders([]model.OrderItem{
		{Platform: model.PlatformTaobao, OrderID: "RCV-1", ItemIndex: 0, Title: "在途商品", Price: 100, TotalAmount: 150, Quantity: 1, Status: "卖家已发货", DeliveryHint: "预计明天送达", OrderTime: "2026-12-08 12:00:00"},
		{Platform: model.PlatformTaobao, OrderID: "RCV-1", ItemIndex: 1, Title: "已退款子项", Price: 50, TotalAmount: 150, Quantity: 1, Status: "退款成功", OrderTime: "2026-12-08 12:00:00"},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	inbox1, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryInbox})
	if err != nil || inbox1.Total != 1 {
		t.Fatalf("expected 1 inbox item before mark received, got total=%d err=%v", inbox1.Total, err)
	}
	targetID := inbox1.Items[0].ID
	if inbox1.Items[0].DeliveryHint != "预计明天送达" {
		t.Errorf("expected DeliveryHint preserved, got %q", inbox1.Items[0].DeliveryHint)
	}

	// 1. Mark received -> moves out of inbox into received, does NOT overwrite closed sibling.
	if err := store.MarkOrderReceived(targetID, true); err != nil {
		t.Fatalf("MarkOrderReceived(true): %v", err)
	}
	inbox2, _ := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryInbox})
	if inbox2.Total != 0 {
		t.Errorf("expected 0 inbox items after mark received, got %d", inbox2.Total)
	}
	rcvRes, _ := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryReceived})
	if rcvRes.Total != 1 || !rcvRes.Items[0].UserReceived || rcvRes.Items[0].UserReceivedAt == "" {
		t.Fatalf("expected 1 user-received item, got %+v", rcvRes.Items)
	}
	closedRes, _ := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryClosed})
	if closedRes.Total != 1 {
		t.Errorf("closed sibling row must remain closed, got %d", closedRes.Total)
	}

	// 2. Re-sync with old shipping status and empty delivery hint -> MUST keep received & DeliveryHint!
	_, _, err = store.UpsertOrders([]model.OrderItem{
		{Platform: model.PlatformTaobao, OrderID: "RCV-1", ItemIndex: 0, Title: "在途商品", Price: 100, TotalAmount: 150, Quantity: 1, Status: "卖家已发货", OrderTime: "2026-12-08 12:00:00"},
	})
	if err != nil {
		t.Fatalf("UpsertOrders resync: %v", err)
	}
	rcvAfterSync, _ := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryReceived})
	if rcvAfterSync.Total != 1 || !rcvAfterSync.Items[0].UserReceived || rcvAfterSync.Items[0].DeliveryHint != "预计明天送达" {
		t.Errorf("resync must preserve user_received & delivery_hint, got %+v", rcvAfterSync.Items)
	}

	// 3. Undo mark received -> restores back to shipping/inbox!
	if err := store.MarkOrderReceived(targetID, false); err != nil {
		t.Fatalf("MarkOrderReceived(false): %v", err)
	}
	inbox3, _ := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryInbox})
	if inbox3.Total != 1 || inbox3.Items[0].UserReceived || inbox3.Items[0].StatusCategory != model.StatusCategoryShipping {
		t.Errorf("expected item restored to inbox/shipping after undo, got %+v", inbox3.Items)
	}
}

func BenchmarkSearchOrders10k(b *testing.B) {
	dbPath := filepath.Join(b.TempDir(), "bench10k.db")
	store, err := Open(dbPath)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	defer store.Close()

	const totalRows = 10000
	items := make([]model.OrderItem, 0, totalRows)
	platforms := []string{model.PlatformTaobao, model.PlatformJD, model.PlatformPDD}
	statuses := []string{"交易成功", "待收货", "待发货", "极速退款"}
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	for i := 0; i < totalRows; i++ {
		p := platforms[i%len(platforms)]
		st := statuses[i%len(statuses)]
		t := base.Add(time.Duration(i) * time.Minute).Format("2006-01-02 15:04:05")
		title := fmt.Sprintf("测试商品编号 %d 无线蓝牙外设", i)
		if i%50 == 0 {
			title = fmt.Sprintf("机械键盘客制化套件 %d", i)
		}
		items = append(items, model.OrderItem{
			Platform:    p,
			OrderID:     fmt.Sprintf("ORD-%06d", i),
			ItemIndex:   0,
			Title:       title,
			SKU:         "标准版",
			ShopName:    "官方旗舰店",
			Price:       99.0,
			TotalAmount: 99.0,
			Quantity:    1,
			Status:      st,
			OrderTime:   t,
		})
	}
	if _, _, err := store.UpsertOrders(items); err != nil {
		b.Fatalf("UpsertOrders 10k: %v", err)
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res, err := store.SearchOrders(model.SearchFilter{
			Query:          "机械键盘",
			StatusCategory: model.StatusCategoryReceived,
			Limit:          50,
		})
		if err != nil {
			b.Fatalf("SearchOrders: %v", err)
		}
		if res.Total == 0 {
			b.Fatalf("expected non-zero results")
		}
	}
}

func TestUpdateOrderLogisticsAndLockerInbox(t *testing.T) {
	store := openTestStore(t)
	_, _, err := store.UpsertOrders([]model.OrderItem{
		{
			Platform: model.PlatformPDD, OrderID: "PDD-LOCKER-1", ItemIndex: 0,
			Title: "快递柜未取包裹", TotalAmount: 29.9, Status: "已签收，待确认收货",
			OrderTime: "2026-12-08 10:00:00",
		},
		{
			Platform: model.PlatformJD, OrderID: "JD-TRANSIT-1", ItemIndex: 0,
			Title: "京东运输中包裹", TotalAmount: 99.0, Status: "等待收货",
			OrderTime: "2026-12-09 09:00:00",
		},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// Update PDD unconfirmed locker parcel with active pickup code -> should surface in inbox!
	upd, err := store.UpdateOrderLogistics(model.PlatformPDD, "PDD-LOCKER-1", "42-3-1089", "丰巢快递柜", "", "待取件")
	if err != nil || upd != 1 {
		t.Fatalf("UpdateOrderLogistics PDD: upd=%d err=%v", upd, err)
	}
	// Update JD in-transit parcel with ETA date
	upd, err = store.UpdateOrderLogistics(model.PlatformJD, "JD-TRANSIT-1", "", "", "2026-12-10", "运输中")
	if err != nil || upd != 1 {
		t.Fatalf("UpdateOrderLogistics JD: upd=%d err=%v", upd, err)
	}

	res, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryInbox})
	if err != nil {
		t.Fatalf("SearchOrders inbox: %v", err)
	}
	if res.Total != 2 {
		t.Fatalf("expected 2 inbox parcels (locker + transit), got %d", res.Total)
	}
	byID := make(map[string]model.OrderItem)
	for _, it := range res.Items {
		byID[it.OrderID] = it
	}
	if byID["PDD-LOCKER-1"].PickupCode != "42-3-1089" || byID["PDD-LOCKER-1"].PickupStation != "丰巢快递柜" {
		t.Errorf("unexpected PDD locker item: %+v", byID["PDD-LOCKER-1"])
	}
	if byID["JD-TRANSIT-1"].ETADate != "2026-12-10" {
		t.Errorf("unexpected JD transit item: %+v", byID["JD-TRANSIT-1"])
	}

	// Verify arrived vs in_transit split cleanly!
	if res.Stats == nil || res.Stats.StatusCounts[model.StatusCategoryArrived] != 1 || res.Stats.StatusCounts[model.StatusCategoryInTransit] != 1 {
		t.Errorf("expected arrived=1 in_transit=1, got %+v", res.Stats.StatusCounts)
	}
	arrivedRes, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryArrived})
	if err != nil || arrivedRes.Total != 1 || arrivedRes.Items[0].OrderID != "PDD-LOCKER-1" {
		t.Errorf("unexpected arrived filter result: %+v err=%v", arrivedRes, err)
	}
	transitRes, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryInTransit})
	if err != nil || transitRes.Total != 1 || transitRes.Items[0].OrderID != "JD-TRANSIT-1" {
		t.Errorf("unexpected in_transit filter result: %+v err=%v", transitRes, err)
	}

	// Marking received archives it cleanly out of inbox.
	if err := store.MarkOrderReceived(byID["PDD-LOCKER-1"].ID, true); err != nil {
		t.Fatalf("MarkOrderReceived: %v", err)
	}
	resAfter, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryInbox})
	if err != nil || resAfter.Total != 1 {
		t.Fatalf("expected 1 inbox parcel after MarkOrderReceived, got %d err=%v", resAfter.Total, err)
	}
}

func TestMarkOrderRefundedAndResyncProtection(t *testing.T) {
	store := openTestStore(t)

	// Insert two completed JD orders: one auto-reconciled via AFS, one manually marked refunded.
	_, _, err := store.UpsertOrders([]model.OrderItem{
		{
			Platform:    model.PlatformJD,
			OrderID:     "JD-AFS-1",
			ItemIndex:   0,
			Title:       "防晒外套",
			Price:       278.90,
			TotalAmount: 278.90,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   "2026-06-17 23:24:56",
		},
		{
			Platform:    model.PlatformJD,
			OrderID:     "JD-MANUAL-1",
			ItemIndex:   0,
			Title:       "8GB USB2.0 U盘",
			Price:       14.50,
			TotalAmount: 14.50,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   "2026-10-24 18:52:42",
		},
	})
	if err != nil {
		t.Fatalf("UpsertOrders seed: %v", err)
	}

	// 1. Platform AFS updates JD-AFS-1 -> 退货退款
	if n, err := store.UpdateOrderItemStatus(model.PlatformJD, "JD-AFS-1", "", "退货退款"); err != nil || n != 1 {
		t.Fatalf("UpdateOrderItemStatus: n=%d err=%v", n, err)
	}

	// 2. User manually marks JD-MANUAL-1 -> 退货退款
	recRes, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryReceived})
	if err != nil || recRes.Total != 1 || recRes.Items[0].OrderID != "JD-MANUAL-1" {
		t.Fatalf("expected only JD-MANUAL-1 in received, got %+v err=%v", recRes, err)
	}
	manualID := recRes.Items[0].ID
	if err := store.MarkOrderRefunded(manualID, true); err != nil {
		t.Fatalf("MarkOrderRefunded(true): %v", err)
	}

	// Both should now be in closed and excluded from active spend.
	closedRes, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryClosed})
	if err != nil || closedRes.Total != 2 {
		t.Fatalf("expected 2 closed orders, got %d err=%v", closedRes.Total, err)
	}
	if closedRes.Stats == nil || closedRes.Stats.StatusCounts[model.StatusCategoryActive] != 0 {
		t.Fatalf("expected 0 active orders, got %+v", closedRes.Stats)
	}

	// 3. Re-syncing JD order list with Status="已完成" must NEVER overwrite either refund!
	_, _, err = store.UpsertOrders([]model.OrderItem{
		{
			Platform:    model.PlatformJD,
			OrderID:     "JD-AFS-1",
			ItemIndex:   0,
			Title:       "防晒外套",
			Price:       278.90,
			TotalAmount: 278.90,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   "2026-06-17 23:24:56",
		},
		{
			Platform:    model.PlatformJD,
			OrderID:     "JD-MANUAL-1",
			ItemIndex:   0,
			Title:       "8GB USB2.0 U盘",
			Price:       14.50,
			TotalAmount: 14.50,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   "2026-10-24 18:52:42",
		},
	})
	if err != nil {
		t.Fatalf("UpsertOrders re-sync: %v", err)
	}
	closedAfter, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryClosed})
	if err != nil || closedAfter.Total != 2 {
		t.Fatalf("expected 2 closed orders preserved after re-sync, got %d err=%v", closedAfter.Total, err)
	}
	byID := make(map[string]model.OrderItem)
	for _, it := range closedAfter.Items {
		byID[it.OrderID] = it
	}
	if byID["JD-AFS-1"].Status != "退货退款" || byID["JD-AFS-1"].UserRefunded {
		t.Errorf("unexpected JD-AFS-1 after resync: %+v", byID["JD-AFS-1"])
	}
	if byID["JD-MANUAL-1"].Status != "退货退款" || !byID["JD-MANUAL-1"].UserRefunded {
		t.Errorf("unexpected JD-MANUAL-1 after resync: %+v", byID["JD-MANUAL-1"])
	}

	// 4. Undoing manual refund losslessly restores previous status "已完成" and category "received".
	if err := store.MarkOrderRefunded(manualID, false); err != nil {
		t.Fatalf("MarkOrderRefunded(false): %v", err)
	}
	restoredRes, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryReceived})
	if err != nil || restoredRes.Total != 1 {
		t.Fatalf("expected 1 restored received order, got %d err=%v", restoredRes.Total, err)
	}
	if restoredRes.Items[0].Status != "已完成" || restoredRes.Items[0].UserRefunded {
		t.Errorf("unexpected restored item: %+v", restoredRes.Items[0])
	}
}

func TestRecent7DayCompletedSurfacesInArrivedInbox(t *testing.T) {
	store := openTestStore(t)
	now := time.Now()
	twoDaysAgo := now.AddDate(0, 0, -2).Format("2006-01-02 12:00:00")
	twentyDaysAgo := now.AddDate(0, 0, -20).Format("2006-01-02 12:00:00")

	_, _, err := store.UpsertOrders([]model.OrderItem{
		{
			Platform: model.PlatformJD, OrderID: "JD-RECENT-DONE", ItemIndex: 0,
			Title: "近7天京东自动已完成", Price: 29.76, TotalAmount: 29.76, Quantity: 1,
			Status: "已完成", DeliveryHint: "已送达 · 家门口", OrderTime: twoDaysAgo,
		},
		{
			Platform: model.PlatformPDD, OrderID: "PDD-RECENT-SIGN", ItemIndex: 0,
			Title: "近7天拼多多已签收待确认", Price: 9.39, TotalAmount: 9.39, Quantity: 1,
			Status: "已签收，待确认收货", DeliveryHint: "已送达 · 物业门口", OrderTime: twoDaysAgo,
		},
		{
			Platform: model.PlatformTaobao, OrderID: "TB-RECENT-BUYER-OK", ItemIndex: 0,
			Title: "近7天淘宝已确认交易成功", Price: 50, TotalAmount: 50, Quantity: 1,
			Status: "交易成功", OrderTime: twoDaysAgo,
		},
		{
			Platform: model.PlatformJD, OrderID: "JD-OLD-DONE", ItemIndex: 0,
			Title: "20天前京东已完成", Price: 99, TotalAmount: 99, Quantity: 1,
			Status: "已完成", OrderTime: twentyDaysAgo,
		},
	})
	if err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// Recent JD "已完成" & PDD "已签收，待确认收货" surface in inbox -> arrived;
	// Taobao "交易成功" & 20-day-old JD "已完成" stay in received.
	arrRes, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryArrived})
	if err != nil || arrRes.Total != 2 {
		t.Fatalf("expected 2 arrived parcels, got total=%d err=%v", arrRes.Total, err)
	}
	if arrRes.Stats == nil || arrRes.Stats.StatusCounts[model.StatusCategoryInTransit] != 0 || arrRes.Stats.StatusCounts[model.StatusCategoryReceived] != 2 {
		t.Fatalf("unexpected counts: %+v", arrRes.Stats)
	}

	// Marking JD-RECENT-DONE as received archives it cleanly, and undo restores it to arrived.
	var jdID int64
	for _, it := range arrRes.Items {
		if it.OrderID == "JD-RECENT-DONE" {
			jdID = it.ID
		}
	}
	if err := store.MarkOrderReceived(jdID, true); err != nil {
		t.Fatalf("MarkOrderReceived(true): %v", err)
	}
	arrAfter, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryArrived})
	if err != nil || arrAfter.Total != 1 {
		t.Fatalf("expected 1 arrived parcel after confirm, got %d err=%v", arrAfter.Total, err)
	}
	if err := store.MarkOrderReceived(jdID, false); err != nil {
		t.Fatalf("MarkOrderReceived(false): %v", err)
	}
	arrUndo, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryArrived})
	if err != nil || arrUndo.Total != 2 {
		t.Fatalf("expected 2 arrived parcels after undo, got %d err=%v", arrUndo.Total, err)
	}
}

func explainQueryPlanDetails(t *testing.T, store *Store, query string, args ...any) []string {
	t.Helper()
	rows, err := store.db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN QUERY PLAN failed: %v\nSQL: %s", err, query)
	}
	defer rows.Close()

	var details []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatalf("scan EXPLAIN QUERY PLAN: %v", err)
		}
		details = append(details, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate EXPLAIN QUERY PLAN: %v", err)
	}
	return details
}

func assertNoBadIndexOrFullOrdersScan(t *testing.T, label string, details []string) {
	t.Helper()
	joined := strings.Join(details, " | ")
	if strings.Contains(joined, "idx_orders_deleted") {
		t.Fatalf("%s unexpectedly used idx_orders_deleted: %s", label, joined)
	}
	for _, d := range details {
		trimmed := strings.TrimSpace(d)
		if trimmed == "SCAN orders" || trimmed == "SCAN o" ||
			strings.HasPrefix(trimmed, "SCAN orders ") && !strings.Contains(trimmed, "USING ") ||
			strings.HasPrefix(trimmed, "SCAN o ") && !strings.Contains(trimmed, "USING ") {
			t.Fatalf("%s performed full table scan (%q) in plan: %s", label, trimmed, joined)
		}
	}
}

func TestQueryPlansActiveIndexesAndRelatedItems(t *testing.T) {
	store := openTestStore(t)

	// Verify idx_orders_deleted does not exist in sqlite_master.
	var badIdxCount int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_orders_deleted'`).Scan(&badIdxCount); err != nil {
		t.Fatalf("check sqlite_master for idx_orders_deleted: %v", err)
	}
	if badIdxCount != 0 {
		t.Fatalf("expected idx_orders_deleted to be absent, got count=%d", badIdxCount)
	}

	// Seed a representative dataset across platforms/statuses + gifts & exchanges.
	batch := make([]model.OrderItem, 0, 120)
	statuses := []string{"待收货", "待发货", "交易成功", "退款成功"}
	platforms := []string{model.PlatformTaobao, model.PlatformJD, model.PlatformPDD}
	for i := 0; i < 100; i++ {
		batch = append(batch, model.OrderItem{
			Platform:    platforms[i%len(platforms)],
			OrderID:     fmt.Sprintf("ORD-PLAN-%04d", i),
			ItemIndex:   0,
			Title:       fmt.Sprintf("性能索引测试商品 %04d 无线蓝牙耳机", i),
			SKU:         "标准版",
			ShopName:    "测试旗舰店",
			Price:       199.0,
			TotalAmount: 199.0,
			Quantity:    1,
			Status:      statuses[i%len(statuses)],
			OrderTime:   fmt.Sprintf("2026-06-%02d 12:00:00", (i%28)+1),
			AddressFP:   fmt.Sprintf("fp_%02d", i%4),
		})
	}
	// Add in-order free gift + linked exchange order on ORD-PLAN-0001.
	batch = append(batch,
		model.OrderItem{
			Platform:    model.PlatformJD,
			OrderID:     "ORD-PLAN-0001",
			ItemIndex:   1,
			Title:       "【赠品】硅胶保护套",
			Price:       0,
			TotalAmount: 199.0,
			Quantity:    1,
			Status:      "待发货",
			OrderTime:   "2026-06-02 12:00:00",
		},
		model.OrderItem{
			Platform:      model.PlatformJD,
			OrderID:       "ORD-EXCH-9001",
			ItemIndex:     0,
			Title:         "性能索引测试商品 0001 换货补发",
			Price:         0,
			TotalAmount:   0,
			Quantity:      1,
			Status:        "待收货",
			ZeroOrderKind: "exchange",
			OriginOrderID: "ORD-PLAN-0001",
			OrderTime:     "2026-06-05 09:30:00",
		},
	)
	if _, _, err := store.UpsertOrders(batch); err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}
	_, _ = store.db.Exec("PRAGMA optimize;")

	searchCases := []struct {
		name   string
		filter model.SearchFilter
	}{
		{name: "inbox", filter: model.SearchFilter{StatusCategory: model.StatusCategoryInbox}},
		{name: "active", filter: model.SearchFilter{StatusCategory: model.StatusCategoryActive}},
		{name: "platform=jd", filter: model.SearchFilter{Platform: model.PlatformJD}},
	}
	for _, tc := range searchCases {
		fromClause, whereSQL, args := buildFilterWhereWithOpts(tc.filter, filterWhereOpts{excludeAux: true})
		selectSQL := `SELECT o.id, o.platform, o.order_id, o.item_index, o.title, o.sku,
		                     o.shop_name, o.price, o.total_amount, o.quantity, o.status,
		                     o.status_category, o.order_time, o.image_url, o.item_url, o.order_url,
		                     o.address_fp, o.address_region, o.address_recipient,
		                     COALESCE(aa.alias, '') AS address_alias,
		                     (SELECT COUNT(*) FROM orders o2 WHERE o2.platform = o.platform AND o2.order_id = o.order_id AND o2.deleted_at = '') AS order_item_count,
		                     ` + orderHasPricedItemsSQL + ` AS order_has_priced_items,
		                     o.zero_order_kind, o.origin_order_id, o.user_received_at, o.user_refunded_at, o.delivery_hint,
		                     o.pickup_code, o.pickup_station, o.eta_date,
		                     o.is_demo, o.synced_at ` + fromClause + ` LEFT JOIN address_aliases aa ON aa.fp = o.address_fp ` + whereSQL + ` ORDER BY o.order_time DESC, o.id DESC LIMIT ? OFFSET ?`
		queryArgs := append(append([]any{}, args...), 50, 0)
		details := explainQueryPlanDetails(t, store, selectSQL, queryArgs...)
		assertNoBadIndexOrFullOrdersScan(t, "SearchOrders("+tc.name+")", details)
	}

	// Verify both populateRelatedItemsLocked queries use indexes (zero full table scan).
	sameOrderConds := []string{"(platform = ? AND order_id = ?)", "(platform = ? AND order_id = ?)"}
	sameArgs := []any{model.PlatformJD, "ORD-PLAN-0001", model.PlatformTaobao, "ORD-PLAN-0000"}
	giftQuery := `
		SELECT platform, order_id, title, order_time, item_index, id
		FROM orders
		WHERE deleted_at = ''
		  AND price <= 0
		  AND (` + strings.Join(sameOrderConds, " OR ") + `)
		  AND EXISTS(SELECT 1 FROM orders o2 WHERE o2.platform = orders.platform AND o2.order_id = orders.order_id AND o2.deleted_at = '' AND o2.price > 0)
		ORDER BY order_time ASC, item_index ASC, id ASC
	`
	assertNoBadIndexOrFullOrdersScan(t, "populateRelatedItems(Query1-gifts)", explainQueryPlanDetails(t, store, giftQuery, sameArgs...))

	originQuery := `
		SELECT platform, order_id, origin_order_id, zero_order_kind, title, order_time, item_index, id
		FROM orders
		WHERE deleted_at = ''
		  AND origin_order_id != ''
		  AND zero_order_kind IN ('companion', 'exchange')
		  AND (` + strings.Join([]string{"(platform = ? AND origin_order_id = ?)", "(platform = ? AND origin_order_id = ?)"}, " OR ") + `)
		ORDER BY order_time ASC, item_index ASC, id ASC
	`
	assertNoBadIndexOrFullOrdersScan(t, "populateRelatedItems(Query2-origin)", explainQueryPlanDetails(t, store, originQuery, sameArgs...))

	// Verify functional correctness of populateRelatedItemsLocked on ORD-PLAN-0001.
	res, err := store.SearchOrders(model.SearchFilter{Platform: model.PlatformJD, Limit: 50})
	if err != nil {
		t.Fatalf("SearchOrders(jd): %v", err)
	}
	var found *model.OrderItem
	for i := range res.Items {
		if res.Items[i].OrderID == "ORD-PLAN-0001" {
			found = &res.Items[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("ORD-PLAN-0001 not found in JD results")
	}
	if len(found.GiftTitles) != 1 || found.GiftTitles[0] != "【赠品】硅胶保护套" {
		t.Fatalf("expected GiftTitles=[【赠品】硅胶保护套], got %+v", found.GiftTitles)
	}
	if len(found.ExchangeNotes) != 1 || !strings.Contains(found.ExchangeNotes[0], "ORD-EXCH-9001") {
		t.Fatalf("expected ExchangeNotes mentioning ORD-EXCH-9001, got %+v", found.ExchangeNotes)
	}
}

func TestSearchOrdersSkipStatsFilteredCacheAndScopedFTSTrigger(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy_upgrade.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Simulate legacy un-scoped orders_au trigger and idx_orders_deleted, then re-open to verify migration.
	if _, err := store.db.Exec(`
		DROP TRIGGER IF EXISTS orders_au;
		CREATE TRIGGER orders_au AFTER UPDATE ON orders BEGIN
			INSERT INTO orders_fts(orders_fts, rowid, title, sku, shop_name, order_id)
			VALUES ('delete', old.id, old.title, old.sku, old.shop_name, old.order_id);
			INSERT INTO orders_fts(rowid, title, sku, shop_name, order_id)
			VALUES (new.id, new.title, new.sku, new.shop_name, new.order_id);
		END;
		CREATE INDEX idx_orders_deleted ON orders(deleted_at);
	`); err != nil {
		t.Fatalf("setup legacy schema objects: %v", err)
	}
	_ = store.Close()

	store, err = Open(dbPath)
	if err != nil {
		t.Fatalf("re-open migrated db: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	var trigSQL string
	if err := store.db.QueryRow(`SELECT sql FROM sqlite_master WHERE type = 'trigger' AND name = 'orders_au'`).Scan(&trigSQL); err != nil {
		t.Fatalf("read migrated orders_au sql: %v", err)
	}
	if !strings.Contains(strings.ToUpper(trigSQL), "AFTER UPDATE OF TITLE") {
		t.Fatalf("expected scoped orders_au trigger, got: %s", trigSQL)
	}
	var badIdx int
	_ = store.db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_orders_deleted'`).Scan(&badIdx)
	if badIdx != 0 {
		t.Fatalf("expected legacy idx_orders_deleted to be dropped on open")
	}

	items := []model.OrderItem{
		{
			Platform:         model.PlatformTaobao,
			OrderID:          "TB-FTS-01",
			ItemIndex:        0,
			Title:            "索尼超轻碳纤维降噪耳机 XM6",
			SKU:              "曜石黑",
			ShopName:         "音频专营店",
			Price:            2299,
			TotalAmount:      2299,
			Quantity:         1,
			Status:           "待收货",
			OrderTime:        "2026-06-18 10:00:00",
			AddressFP:        "fp_home_001",
			AddressRegion:    "上海市 · 浦东新区",
			AddressRecipient: "春*",
		},
		{
			Platform:         model.PlatformJD,
			OrderID:          "JD-FTS-02",
			ItemIndex:        0,
			Title:            "安克氮化镓桌面快充插座 140W",
			SKU:              "太空银",
			ShopName:         "安克自营旗舰店",
			Price:            399,
			TotalAmount:      399,
			Quantity:         1,
			Status:           "待收货",
			OrderTime:        "2026-06-19 11:00:00",
			AddressFP:        "fp_home_001",
			AddressRegion:    "上海市 · 浦东新区",
			AddressRecipient: "春*",
		},
	}
	if _, _, err := store.UpsertOrders(items); err != nil {
		t.Fatalf("UpsertOrders: %v", err)
	}

	// 1. SearchOrders with SkipStats: false returns non-nil Stats; SkipStats: true returns nil Stats and accurate Items/Total.
	fullRes, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryInbox, Limit: 1, Offset: 0})
	if err != nil {
		t.Fatalf("SearchOrders(SkipStats=false): %v", err)
	}
	if fullRes.Stats == nil || fullRes.Total != 2 || len(fullRes.Items) != 1 {
		t.Fatalf("unexpected fullRes: total=%d len=%d stats=%v", fullRes.Total, len(fullRes.Items), fullRes.Stats)
	}

	page2Res, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryInbox, Limit: 1, Offset: 1, SkipStats: true})
	if err != nil {
		t.Fatalf("SearchOrders(SkipStats=true): %v", err)
	}
	if page2Res.Stats != nil {
		t.Fatalf("expected Stats == nil when SkipStats=true, got %+v", page2Res.Stats)
	}
	if page2Res.Total != 2 || len(page2Res.Items) != 1 || page2Res.Items[0].OrderID != "TB-FTS-01" {
		t.Fatalf("unexpected page2Res: total=%d items=%+v", page2Res.Total, page2Res.Items)
	}

	// 2. Address alias update must invalidate addrLabelsCache and filteredStatsCache immediately.
	if err := store.SetAddressAlias("fp_home_001", "浦东家里"); err != nil {
		t.Fatalf("SetAddressAlias: %v", err)
	}
	aliasedRes, err := store.SearchOrders(model.SearchFilter{StatusCategory: model.StatusCategoryInbox})
	if err != nil {
		t.Fatalf("SearchOrders after alias: %v", err)
	}
	if len(aliasedRes.Items) == 0 || aliasedRes.Items[0].AddressLabel != "浦东家里" {
		t.Fatalf("expected updated AddressLabel='浦东家里', got %+v", aliasedRes.Items)
	}
	if aliasedRes.Stats == nil || len(aliasedRes.Stats.Addresses) != 1 || aliasedRes.Stats.Addresses[0].Label != "浦东家里" {
		t.Fatalf("expected cached filtered stats invalidated with new alias, got %+v", aliasedRes.Stats)
	}

	// 3. Updating non-text columns (UpdateOrderLogistics & MarkOrderReceived) must keep FTS search accurate.
	if _, err := store.UpdateOrderLogistics(model.PlatformTaobao, "TB-FTS-01", "8-2-1024", "菜鸟驿站", "2026-06-20", "已到达驿站"); err != nil {
		t.Fatalf("UpdateOrderLogistics: %v", err)
	}
	var tbID int64
	for _, it := range aliasedRes.Items {
		if it.OrderID == "TB-FTS-01" {
			tbID = it.ID
		}
	}
	if err := store.MarkOrderReceived(tbID, true); err != nil {
		t.Fatalf("MarkOrderReceived: %v", err)
	}

	ftsAfterNonText, err := store.SearchOrders(model.SearchFilter{Query: "碳纤维降噪耳机"})
	if err != nil {
		t.Fatalf("FTS search after non-text updates: %v", err)
	}
	if ftsAfterNonText.Total != 1 || ftsAfterNonText.Items[0].OrderID != "TB-FTS-01" || !ftsAfterNonText.Items[0].UserReceived {
		t.Fatalf("expected FTS match preserved after MarkOrderReceived/UpdateOrderLogistics, got %+v", ftsAfterNonText)
	}

	// 4. Updating title via UpsertOrders must update FTS5 index (old title gone, new title searchable).
	items[0].Title = "森海塞尔大馒头四代无线耳机 Momentum4"
	if _, upd, err := store.UpsertOrders(items[:1]); err != nil || upd != 1 {
		t.Fatalf("UpsertOrders title update: upd=%d err=%v", upd, err)
	}
	oldFTS, err := store.SearchOrders(model.SearchFilter{Query: "碳纤维降噪耳机"})
	if err != nil || oldFTS.Total != 0 {
		t.Fatalf("expected 0 results for old title, got total=%d err=%v", oldFTS.Total, err)
	}
	newFTS, err := store.SearchOrders(model.SearchFilter{Query: "大馒头四代"})
	if err != nil || newFTS.Total != 1 || newFTS.Items[0].OrderID != "TB-FTS-01" {
		t.Fatalf("expected 1 result for updated title '大馒头四代', got total=%d err=%v", newFTS.Total, err)
	}
}

func BenchmarkSearchOrdersInboxAndSkipStats(b *testing.B) {
	dbPath := filepath.Join(b.TempDir(), "bench.db")
	store, err := Open(dbPath)
	if err != nil {
		b.Fatalf("Open: %v", err)
	}
	defer store.Close()

	batch := make([]model.OrderItem, 0, 1500)
	statuses := []string{"待收货", "待发货", "交易成功", "已完成", "退款成功"}
	platforms := []string{model.PlatformTaobao, model.PlatformJD, model.PlatformPDD}
	for i := 0; i < 1500; i++ {
		batch = append(batch, model.OrderItem{
			Platform:         platforms[i%3],
			OrderID:          fmt.Sprintf("BENCH-ORD-%05d", i),
			ItemIndex:        0,
			Title:            fmt.Sprintf("基准测试商品 %05d 机械键盘无线鼠标", i),
			SKU:              "默认规格",
			ShopName:         "数码旗舰店",
			Price:            129.0,
			TotalAmount:      129.0,
			Quantity:         1,
			Status:           statuses[i%len(statuses)],
			OrderTime:        fmt.Sprintf("2026-%02d-%02d 12:00:00", (i%12)+1, (i%28)+1),
			AddressFP:        fmt.Sprintf("bench_fp_%02d", i%6),
			AddressRegion:    "上海市 · 浦东新区",
			AddressRecipient: "张*",
		})
	}
	if _, _, err := store.UpsertOrders(batch); err != nil {
		b.Fatalf("UpsertOrders: %v", err)
	}

	b.Run("InboxCachedStats", func(b *testing.B) {
		filter := model.SearchFilter{StatusCategory: model.StatusCategoryInbox, Limit: 50, Offset: 0}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := store.SearchOrders(filter); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("InboxPage2SkipStats", func(b *testing.B) {
		filter := model.SearchFilter{StatusCategory: model.StatusCategoryInbox, Limit: 50, Offset: 50, SkipStats: true}
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			if _, err := store.SearchOrders(filter); err != nil {
				b.Fatal(err)
			}
		}
	})
}
