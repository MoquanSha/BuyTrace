package db

import (
	"database/sql"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"buytrace/internal/model"

	_ "modernc.org/sqlite"
)

const (
	defaultSearchLimit = 50
	maxSearchLimit     = 500

	orderHasPricedItemsSQL = `EXISTS(SELECT 1 FROM orders o2 WHERE o2.platform = o.platform AND o2.order_id = o.order_id AND o2.deleted_at = '' AND o2.price > 0)`
	freeGiftRowSQL         = `(o.price <= 0 AND ` + orderHasPricedItemsSQL + `)`
	browsableRowSQL        = `(o.zero_order_kind = '' AND NOT ` + freeGiftRowSQL + `)`
	arrivedParcelSQL       = `(o.pickup_code != '' OR o.status = '已完成' OR o.status LIKE '%已签收%' OR o.status LIKE '%自提%' OR o.status LIKE '%待取件%' OR o.status LIKE '%已送达%' OR o.delivery_hint LIKE '%已送达%' OR o.delivery_hint LIKE '%已签收%' OR o.delivery_hint LIKE '%已取件%' OR o.delivery_hint LIKE '%待取件%' OR o.delivery_hint LIKE '%自提%')`
	itemSpendExprSQL       = `CASE WHEN (SELECT COUNT(*) FROM orders o2 WHERE o2.platform = o.platform AND o2.order_id = o.order_id AND o2.deleted_at = '') <= 1 AND o.total_amount > 0 THEN o.total_amount WHEN o.price > 0 THEN o.price * CASE WHEN o.quantity > 0 THEN o.quantity ELSE 1 END WHEN ` + orderHasPricedItemsSQL + ` THEN 0 ELSE o.total_amount END`
)

var defaultPlatforms = []string{
	model.PlatformTaobao,
	model.PlatformJD,
	model.PlatformPDD,
}

// Store manages the local SQLite database for BuyTrace orders and sync state.
type Store struct {
	db                 *sql.DB
	mu                 sync.RWMutex
	cacheMu            sync.RWMutex
	statsCache         *model.DashboardStats
	statsCacheValid    bool
	addrLabelsCache    map[string]string
	filteredStatsCache map[model.SearchFilter]model.DashboardStats
}

// Open opens (or creates) the SQLite database at dbPath, applies performance
// PRAGMAs, and ensures tables, indexes, FTS5 virtual table, and triggers exist.
func Open(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("dbPath must not be empty")
	}

	if dbPath != ":memory:" && !strings.HasPrefix(dbPath, "file::memory:") {
		dir := filepath.Dir(dbPath)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return nil, fmt.Errorf("create db directory: %w", err)
			}
		}
	}

	sqlDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}

	// Single connection keeps per-connection PRAGMAs active and prevents
	// SQLITE_BUSY write contention across goroutines in modernc.org/sqlite.
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)

	if err := sqlDB.Ping(); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}

	s := &Store{db: sqlDB}
	if err := s.initPragmas(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	if err := s.initSchema(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return s, nil
}

// Close checkpoints the WAL and closes the underlying database connection.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return nil
	}
	_, _ = s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE);")
	return s.db.Close()
}

func (s *Store) initPragmas() error {
	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA cache_size=-16000;",
		"PRAGMA temp_store=MEMORY;",
		"PRAGMA mmap_size=67108864;",
		"PRAGMA busy_timeout=5000;",
	}
	for _, p := range pragmas {
		if _, err := s.db.Exec(p); err != nil {
			return fmt.Errorf("apply pragma %q: %w", p, err)
		}
	}
	return nil
}

func (s *Store) initSchema() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS orders (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			platform TEXT NOT NULL,
			order_id TEXT NOT NULL,
			item_index INTEGER NOT NULL DEFAULT 0,
			title TEXT NOT NULL DEFAULT '',
			sku TEXT NOT NULL DEFAULT '',
			shop_name TEXT NOT NULL DEFAULT '',
			price REAL NOT NULL DEFAULT 0,
			total_amount REAL NOT NULL DEFAULT 0,
			quantity INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT '',
			status_category TEXT NOT NULL DEFAULT '',
			order_time TEXT NOT NULL DEFAULT '',
			image_url TEXT NOT NULL DEFAULT '',
			item_url TEXT NOT NULL DEFAULT '',
			order_url TEXT NOT NULL DEFAULT '',
			address_fp TEXT NOT NULL DEFAULT '',
			address_region TEXT NOT NULL DEFAULT '',
			address_recipient TEXT NOT NULL DEFAULT '',
			zero_order_kind TEXT NOT NULL DEFAULT '',
			origin_order_id TEXT NOT NULL DEFAULT '',
			user_received_at TEXT NOT NULL DEFAULT '',
			user_refunded_at TEXT NOT NULL DEFAULT '',
			user_refunded_prev_status TEXT NOT NULL DEFAULT '',
			delivery_hint TEXT NOT NULL DEFAULT '',
			deleted_at TEXT NOT NULL DEFAULT '',
			is_demo INTEGER NOT NULL DEFAULT 0,
			synced_at TEXT NOT NULL DEFAULT '',
			UNIQUE(platform, order_id, item_index)
		);`,
		`CREATE TABLE IF NOT EXISTS address_aliases (
			fp TEXT PRIMARY KEY,
			alias TEXT NOT NULL DEFAULT '',
			region TEXT NOT NULL DEFAULT '',
			recipient TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE INDEX IF NOT EXISTS idx_orders_order_time ON orders(order_time DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_orders_platform_time ON orders(platform, order_time DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_orders_is_demo ON orders(is_demo);`,
		`CREATE TABLE IF NOT EXISTS sync_meta (
			platform TEXT PRIMARY KEY,
			last_sync_at TEXT NOT NULL DEFAULT '',
			last_status TEXT NOT NULL DEFAULT '',
			last_message TEXT NOT NULL DEFAULT ''
		);`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS orders_fts USING fts5(
			title,
			sku,
			shop_name,
			order_id,
			content='orders',
			content_rowid='id',
			tokenize='trigram'
		);`,
		`CREATE TRIGGER IF NOT EXISTS orders_ai AFTER INSERT ON orders BEGIN
			INSERT INTO orders_fts(rowid, title, sku, shop_name, order_id)
			VALUES (new.id, new.title, new.sku, new.shop_name, new.order_id);
		END;`,
		`CREATE TRIGGER IF NOT EXISTS orders_ad AFTER DELETE ON orders BEGIN
			INSERT INTO orders_fts(orders_fts, rowid, title, sku, shop_name, order_id)
			VALUES ('delete', old.id, old.title, old.sku, old.shop_name, old.order_id);
		END;`,
	}

	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("init schema: %w", err)
		}
	}

	var existingTriggerSQL string
	_ = s.db.QueryRow(`SELECT COALESCE(sql, '') FROM sqlite_master WHERE type = 'trigger' AND name = 'orders_au'`).Scan(&existingTriggerSQL)
	if existingTriggerSQL != "" && !strings.Contains(strings.ToUpper(existingTriggerSQL), "AFTER UPDATE OF TITLE") {
		if _, err := s.db.Exec(`DROP TRIGGER IF EXISTS orders_au;`); err != nil {
			return fmt.Errorf("drop legacy orders_au trigger: %w", err)
		}
	}
	if _, err := s.db.Exec(`
		CREATE TRIGGER IF NOT EXISTS orders_au AFTER UPDATE OF title, sku, shop_name, order_id ON orders
		WHEN old.title != new.title OR old.sku != new.sku OR old.shop_name != new.shop_name OR old.order_id != new.order_id
		BEGIN
			INSERT INTO orders_fts(orders_fts, rowid, title, sku, shop_name, order_id)
			VALUES ('delete', old.id, old.title, old.sku, old.shop_name, old.order_id);
			INSERT INTO orders_fts(rowid, title, sku, shop_name, order_id)
			VALUES (new.id, new.title, new.sku, new.shop_name, new.order_id);
		END;
	`); err != nil {
		return fmt.Errorf("create orders_au trigger: %w", err)
	}

	if err := s.migrateOrdersColumns(); err != nil {
		return err
	}

	postMigrationIndexes := []string{
		`DROP INDEX IF EXISTS idx_orders_deleted;`,
		`CREATE INDEX IF NOT EXISTS idx_orders_time_id ON orders(order_time DESC, id DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_orders_status_time ON orders(status_category, order_time DESC, id DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_orders_addr_time ON orders(address_fp, order_time DESC, id DESC);`,
		`CREATE INDEX IF NOT EXISTS idx_orders_origin ON orders(platform, origin_order_id);`,
		`CREATE INDEX IF NOT EXISTS idx_orders_active_time_id ON orders(order_time DESC, id DESC) WHERE deleted_at = '';`,
		`CREATE INDEX IF NOT EXISTS idx_orders_active_status_time ON orders(status_category, order_time DESC, id DESC) WHERE deleted_at = '';`,
		`CREATE INDEX IF NOT EXISTS idx_orders_active_plat_time ON orders(platform, order_time DESC, id DESC) WHERE deleted_at = '';`,
		`CREATE INDEX IF NOT EXISTS idx_orders_active_addr_time ON orders(address_fp, order_time DESC, id DESC) WHERE deleted_at = '';`,
		`CREATE INDEX IF NOT EXISTS idx_orders_active_origin ON orders(platform, origin_order_id) WHERE deleted_at = '' AND origin_order_id != '';`,
	}
	for _, stmt := range postMigrationIndexes {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("create index: %w", err)
		}
	}

	if err := s.backfillStatusCategory(); err != nil {
		return err
	}
	if err := s.backfillLogisticsFromHintsLocked(); err != nil {
		return err
	}
	if err := s.backfillZeroOrderLinksLocked(); err != nil {
		return err
	}
	_, _ = s.db.Exec("PRAGMA optimize;")
	return nil
}

func (s *Store) migrateOrdersColumns() error {
	rows, err := s.db.Query(`PRAGMA table_info(orders)`)
	if err != nil {
		return fmt.Errorf("inspect orders table: %w", err)
	}
	defer rows.Close()

	existing := make(map[string]bool)
	for rows.Next() {
		var (
			cid       int
			name      string
			colType   string
			notNull   int
			dfltValue sql.NullString
			pk        int
		)
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dfltValue, &pk); err != nil {
			return fmt.Errorf("scan table_info(orders): %w", err)
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate table_info(orders): %w", err)
	}

	migrations := []struct {
		col string
		ddl string
	}{
		{"status_category", `ALTER TABLE orders ADD COLUMN status_category TEXT NOT NULL DEFAULT ''`},
		{"address_fp", `ALTER TABLE orders ADD COLUMN address_fp TEXT NOT NULL DEFAULT ''`},
		{"address_region", `ALTER TABLE orders ADD COLUMN address_region TEXT NOT NULL DEFAULT ''`},
		{"address_recipient", `ALTER TABLE orders ADD COLUMN address_recipient TEXT NOT NULL DEFAULT ''`},
		{"zero_order_kind", `ALTER TABLE orders ADD COLUMN zero_order_kind TEXT NOT NULL DEFAULT ''`},
		{"origin_order_id", `ALTER TABLE orders ADD COLUMN origin_order_id TEXT NOT NULL DEFAULT ''`},
		{"user_received_at", `ALTER TABLE orders ADD COLUMN user_received_at TEXT NOT NULL DEFAULT ''`},
		{"user_refunded_at", `ALTER TABLE orders ADD COLUMN user_refunded_at TEXT NOT NULL DEFAULT ''`},
		{"user_refunded_prev_status", `ALTER TABLE orders ADD COLUMN user_refunded_prev_status TEXT NOT NULL DEFAULT ''`},
		{"delivery_hint", `ALTER TABLE orders ADD COLUMN delivery_hint TEXT NOT NULL DEFAULT ''`},
		{"pickup_code", `ALTER TABLE orders ADD COLUMN pickup_code TEXT NOT NULL DEFAULT ''`},
		{"pickup_station", `ALTER TABLE orders ADD COLUMN pickup_station TEXT NOT NULL DEFAULT ''`},
		{"eta_date", `ALTER TABLE orders ADD COLUMN eta_date TEXT NOT NULL DEFAULT ''`},
		{"deleted_at", `ALTER TABLE orders ADD COLUMN deleted_at TEXT NOT NULL DEFAULT ''`},
	}
	for _, m := range migrations {
		if !existing[m.col] {
			if _, err := s.db.Exec(m.ddl); err != nil {
				return fmt.Errorf("migrate orders.%s: %w", m.col, err)
			}
		}
	}
	return nil
}

const recentUnconfirmedDeliveryDays = 7

// resolveOrderStatusCategory derives the effective status_category for an order row.
// Recent courier-signed or JD auto-completed orders ("已完成" / "已签收" / "已签收，待确认收货")
// within the last 7 days stay in shipping/inbox ("已到站·待取") until the user clicks ✓ or
// 7 days elapse, while older or explicitly confirmed ("交易成功") orders settle in received.
func resolveOrderStatusCategory(status, orderTime, pickupCode, userReceivedAt, userRefundedAt, zeroOrderKind string, now time.Time) string {
	if userRefundedAt != "" {
		return model.StatusCategoryClosed
	}
	cat := model.ClassifyStatus(status)
	if cat == model.StatusCategoryClosed {
		return model.StatusCategoryClosed
	}
	if userReceivedAt != "" {
		return model.StatusCategoryReceived
	}
	if pickupCode != "" && strings.Contains(status, "待确认收货") {
		return model.StatusCategoryShipping
	}
	if cat == model.StatusCategoryReceived &&
		zeroOrderKind == "" &&
		model.IsUnconfirmedDeliveryStatus(status) &&
		model.IsWithinRecentDays(orderTime, recentUnconfirmedDeliveryDays, now) {
		return model.StatusCategoryShipping
	}
	return cat
}

func (s *Store) backfillStatusCategory() error {
	rows, err := s.db.Query(`SELECT id, status, status_category, order_time, user_received_at, user_refunded_at, pickup_code, zero_order_kind FROM orders WHERE status != '' OR user_received_at != '' OR user_refunded_at != '' OR pickup_code != ''`)
	if err != nil {
		return fmt.Errorf("query status_category backfill: %w", err)
	}
	type rowItem struct {
		id  int64
		cat string
	}
	now := time.Now()
	var toUpdate []rowItem
	for rows.Next() {
		var (
			id             int64
			status         string
			existingCat    string
			orderTime      string
			userReceivedAt string
			userRefundedAt string
			pickupCode     string
			zeroOrderKind  string
		)
		if err := rows.Scan(&id, &status, &existingCat, &orderTime, &userReceivedAt, &userRefundedAt, &pickupCode, &zeroOrderKind); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan status_category backfill: %w", err)
		}
		cat := resolveOrderStatusCategory(status, orderTime, pickupCode, userReceivedAt, userRefundedAt, zeroOrderKind, now)
		if cat != existingCat {
			toUpdate = append(toUpdate, rowItem{id: id, cat: cat})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate status_category backfill: %w", err)
	}
	_ = rows.Close()

	if len(toUpdate) == 0 {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin backfill tx: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	stmt, err := tx.Prepare(`UPDATE orders SET status_category = ? WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare backfill stmt: %w", err)
	}
	defer stmt.Close()

	for _, item := range toUpdate {
		if _, err = stmt.Exec(item.cat, item.id); err != nil {
			return fmt.Errorf("backfill status_category id=%d: %w", item.id, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit backfill tx: %w", err)
	}
	return nil
}

// backfillLogisticsFromHintsLocked parses eta_date and pickup_code from existing delivery_hint
// values and re-sanitizes verbose courier boilerplate on active/recent rows on startup.
func (s *Store) backfillLogisticsFromHintsLocked() error {
	rows, err := s.db.Query(`
		SELECT id, delivery_hint, synced_at, eta_date, pickup_code, pickup_station, status_category
		FROM orders
		WHERE deleted_at = ''
		  AND delivery_hint != ''
		  AND (
		      status_category IN ('shipping', 'pending')
		      OR delivery_hint LIKE '%您的快件%'
		      OR delivery_hint LIKE '%您的订单已送达%'
		      OR delivery_hint LIKE '%请联系快递员%'
		      OR delivery_hint LIKE '%联系配送员%'
		  )
	`)
	if err != nil {
		return fmt.Errorf("query logistics hint backfill: %w", err)
	}
	type logUpd struct {
		id      int64
		hint    string
		eta     string
		code    string
		station string
	}
	var updates []logUpd
	for rows.Next() {
		var id int64
		var hint, syncedAt, curETA, curCode, curStation, cat string
		if scanErr := rows.Scan(&id, &hint, &syncedAt, &curETA, &curCode, &curStation, &cat); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("scan logistics hint backfill: %w", scanErr)
		}
		refTime, ok := parseOrderTimestamp(syncedAt)
		if !ok {
			refTime = time.Now()
		}
		cleanHint := model.SanitizeDeliveryHint(hint)
		newETA := curETA
		newCode := curCode
		newStation := curStation
		if cat == model.StatusCategoryShipping || cat == model.StatusCategoryPending {
			if newETA == "" {
				newETA = model.ParseETADate(hint, refTime)
			}
			if newCode == "" {
				newCode = model.ExtractPickupCode(hint)
			}
			if newStation == "" {
				newStation = model.ExtractPickupStation(hint)
			}
		}
		if cleanHint != hint || newETA != curETA || newCode != curCode || newStation != curStation {
			updates = append(updates, logUpd{id: id, hint: cleanHint, eta: newETA, code: newCode, station: newStation})
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate logistics hint backfill: %w", err)
	}
	_ = rows.Close()

	if len(updates) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin logistics backfill tx: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	stmt, err := tx.Prepare(`UPDATE orders SET delivery_hint = ?, eta_date = ?, pickup_code = ?, pickup_station = ? WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare logistics backfill stmt: %w", err)
	}
	defer stmt.Close()
	for _, u := range updates {
		if _, err = stmt.Exec(u.hint, u.eta, u.code, u.station, u.id); err != nil {
			return fmt.Errorf("backfill logistics id=%d: %w", u.id, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit logistics backfill tx: %w", err)
	}
	return nil
}

var reModelToken = regexp.MustCompile(`[a-z]+[0-9]+[a-z0-9]*|[0-9]+[a-z]+[a-z0-9]*`)

func normalizeProductTitleForMatch(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func extractModelTokens(norm string) map[string]struct{} {
	matches := reModelToken.FindAllString(norm, -1)
	if len(matches) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(matches))
	for _, m := range matches {
		if len(m) >= 3 {
			out[m] = struct{}{}
			// Also store leading alpha+digit+alpha prefix (e.g. "s6s" from "s6sultra"/"s6sproai")
			// so minor model suffix edits on warranty replacements still match.
			if len(m) > 3 {
				out[m[:3]] = struct{}{}
			}
		}
	}
	return out
}

func titlesShareProductIdentity(a, b string) bool {
	na := normalizeProductTitleForMatch(a)
	nb := normalizeProductTitleForMatch(b)
	if na == "" || nb == "" {
		return false
	}
	ra := []rune(na)
	rb := []rune(nb)
	minLen := len(ra)
	if len(rb) < minLen {
		minLen = len(rb)
	}
	if minLen < 5 {
		return na == nb
	}
	// Exact normalized prefix match of >= 8 chars covers nearly all JD exchange/replacement orders.
	prefixLen := 8
	if minLen < prefixLen {
		prefixLen = minLen
	}
	if string(ra[:prefixLen]) == string(rb[:prefixLen]) {
		return true
	}
	// Same leading brand prefix (>= 5 chars) + shared alphanumeric model code (e.g. SANAG + S6S).
	if string(ra[:5]) == string(rb[:5]) {
		tokA := extractModelTokens(na)
		tokB := extractModelTokens(nb)
		for tok := range tokA {
			if _, ok := tokB[tok]; ok {
				return true
			}
		}
	}
	return false
}

func parseOrderTimestamp(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	if len(s) < 19 {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339, "2006-01-02T15:04:05"} {
		if t, err := time.ParseInLocation(layout, s[:min(len(s), len(layout))], time.Local); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func isZeroServiceShell(title, status, orderURL string) bool {
	lowerURL := strings.ToLower(orderURL)
	if strings.Contains(lowerURL, "weixiu.jd.com") ||
		strings.Contains(lowerURL, "svp.jd.com") ||
		strings.Contains(lowerURL, "kami.jd.com") {
		return true
	}
	if strings.Contains(status, "换货补发") || strings.Contains(status, "售后维修") {
		return true
	}
	upperTitle := strings.ToUpper(title)
	for _, kw := range []string{
		"不满意包退换",
		"回购补贴",
		"年年换新",
		"购物津贴",
		"【商家赠送】",
		"请勿从此页面下单",
		"【赠券】",
		"权益卡",
		"非卖品",
		"购药开方",
		"PLUS积分兑换",
	} {
		if strings.Contains(upperTitle, kw) {
			return true
		}
	}
	return false
}

// backfillZeroOrderLinksLocked classifies standalone ¥0 non-closed auxiliary orders
// (split-order companion gifts, traceable exchange/warranty replacements, and repair/voucher shells)
// and links companion/exchange orders back to their original paid order_id.
func (s *Store) backfillZeroOrderLinksLocked() error {
	type zeroRow struct {
		id         int64
		platform   string
		orderID    string
		title      string
		shopName   string
		status     string
		orderTime  string
		itemURL    string
		orderURL   string
		curKind    string
		curOrigin  string
		parsedTime time.Time
		hasTime    bool
	}
	rows, err := s.db.Query(`
		SELECT o.id, o.platform, o.order_id, o.title, o.shop_name, o.status,
		       o.order_time, o.item_url, o.order_url, o.zero_order_kind, o.origin_order_id
		FROM orders o
		WHERE o.deleted_at = ''
		  AND o.status_category != 'closed'
		  AND o.total_amount <= 0
		  AND o.price <= 0
		  AND NOT ` + freeGiftRowSQL + `
		ORDER BY o.order_time ASC, o.id ASC
	`)
	if err != nil {
		return fmt.Errorf("query zero-amount candidates: %w", err)
	}
	var candidates []zeroRow
	platSet := make(map[string]struct{})
	for rows.Next() {
		var z zeroRow
		if err := rows.Scan(
			&z.id, &z.platform, &z.orderID, &z.title, &z.shopName, &z.status,
			&z.orderTime, &z.itemURL, &z.orderURL, &z.curKind, &z.curOrigin,
		); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan zero-amount candidate: %w", err)
		}
		z.parsedTime, z.hasTime = parseOrderTimestamp(z.orderTime)
		candidates = append(candidates, z)
		platSet[z.platform] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate zero-amount candidates: %w", err)
	}
	_ = rows.Close()

	if len(candidates) == 0 {
		return nil
	}

	type paidRow struct {
		platform   string
		orderID    string
		title      string
		shopName   string
		itemURL    string
		parsedTime time.Time
		hasTime    bool
	}
	paidByPlat := make(map[string][]paidRow, len(platSet))
	for plat := range platSet {
		pRows, err := s.db.Query(`
			SELECT platform, order_id, title, shop_name, item_url, order_time
			FROM orders
			WHERE platform = ? AND deleted_at = '' AND total_amount > 0
			ORDER BY order_time DESC, id DESC
		`, plat)
		if err != nil {
			return fmt.Errorf("query paid orders for zero-link backfill (%s): %w", plat, err)
		}
		for pRows.Next() {
			var p paidRow
			var ts string
			if err := pRows.Scan(&p.platform, &p.orderID, &p.title, &p.shopName, &p.itemURL, &ts); err != nil {
				_ = pRows.Close()
				return fmt.Errorf("scan paid order for zero-link backfill: %w", err)
			}
			p.parsedTime, p.hasTime = parseOrderTimestamp(ts)
			paidByPlat[plat] = append(paidByPlat[plat], p)
		}
		if err := pRows.Err(); err != nil {
			_ = pRows.Close()
			return fmt.Errorf("iterate paid orders for zero-link backfill: %w", err)
		}
		_ = pRows.Close()
	}

	type linkUpdate struct {
		id     int64
		kind   string
		origin string
	}
	var updates []linkUpdate
	// Track already-linked companion orders so a subsequent exchange of a companion gift can trace to its paid order.
	linkedOriginByKey := make(map[string]string)

	for _, z := range candidates {
		newKind := z.curKind
		newOrigin := z.curOrigin

		// Preserve explicit exchange links already captured from platform APIs (e.g. JD orderType=69 + parentId).
		if newKind == "exchange" && newOrigin != "" {
			linkedOriginByKey[z.platform+"\x00"+z.orderID] = newOrigin
			continue
		}

		paidList := paidByPlat[z.platform]

		// 1. Split-order companion ¥0 gift/service within ±120s of a paid order on the same platform.
		if z.hasTime {
			bestDiff := 121 * time.Second
			bestOrigin := ""
			for _, p := range paidList {
				if !p.hasTime || p.orderID == z.orderID {
					continue
				}
				diff := z.parsedTime.Sub(p.parsedTime)
				if diff < 0 {
					diff = -diff
				}
				if diff <= 120*time.Second && diff < bestDiff {
					bestDiff = diff
					bestOrigin = p.orderID
				}
			}
			if bestOrigin != "" {
				newKind = "companion"
				newOrigin = bestOrigin
			}
		}

		// 2. Traceable exchange/warranty replacement linked to an earlier paid order.
		if newKind == "" || (newKind == "exchange" && newOrigin == "") {
			if z.hasTime {
				var bestOrigin string
				var bestTime time.Time
				for _, p := range paidList {
					if !p.hasTime || p.orderID == z.orderID || p.parsedTime.After(z.parsedTime) {
						continue
					}
					age := z.parsedTime.Sub(p.parsedTime)
					matched := false
					if z.itemURL != "" && p.itemURL == z.itemURL && age <= 450*24*time.Hour {
						matched = true
					} else if z.shopName != "" && p.shopName == z.shopName && age <= 1100*24*time.Hour && titlesShareProductIdentity(z.title, p.title) {
						matched = true
					}
					if matched && (bestOrigin == "" || p.parsedTime.After(bestTime)) {
						bestOrigin = p.orderID
						bestTime = p.parsedTime
					}
				}
				if bestOrigin != "" {
					newKind = "exchange"
					newOrigin = bestOrigin
				}
			}
		}

		// 3. Explicit repair / voucher / subsidy / non-sale service shells.
		if newKind == "" && isZeroServiceShell(z.title, z.status, z.orderURL) {
			newKind = "service"
		}

		if newOrigin != "" {
			linkedOriginByKey[z.platform+"\x00"+z.orderID] = newOrigin
		}
		if newKind != z.curKind || newOrigin != z.curOrigin {
			updates = append(updates, linkUpdate{id: z.id, kind: newKind, origin: newOrigin})
		}
	}

	if len(updates) == 0 {
		return nil
	}

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin zero-link backfill tx: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	stmt, err := tx.Prepare(`UPDATE orders SET zero_order_kind = ?, origin_order_id = ? WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare zero-link backfill stmt: %w", err)
	}
	defer stmt.Close()

	for _, u := range updates {
		if _, err = stmt.Exec(u.kind, u.origin, u.id); err != nil {
			return fmt.Errorf("backfill zero_order_kind id=%d: %w", u.id, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit zero-link backfill tx: %w", err)
	}
	return nil
}

// UpsertOrders inserts new order items or updates existing ones matching
// (platform, order_id, item_index) within a single transaction.
// Re-upserting identical data is idempotent and yields inserted=0, updated=0.
func (s *Store) UpsertOrders(items []model.OrderItem) (inserted, updated int, err error) {
	if len(items) == 0 {
		return 0, 0, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, fmt.Errorf("begin tx: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	selectStmt, err := tx.Prepare(`
		SELECT id, title, sku, shop_name, price, total_amount, quantity,
		       status, status_category, order_time, image_url, item_url, order_url,
		       address_fp, address_region, address_recipient,
		       zero_order_kind, origin_order_id, user_received_at, user_refunded_at, delivery_hint,
		       pickup_code, pickup_station, eta_date,
		       deleted_at, is_demo
		FROM orders
		WHERE platform = ? AND order_id = ? AND item_index = ?
	`)
	if err != nil {
		return 0, 0, fmt.Errorf("prepare select: %w", err)
	}
	defer selectStmt.Close()

	insertStmt, err := tx.Prepare(`
		INSERT INTO orders (
			platform, order_id, item_index, title, sku, shop_name,
			price, total_amount, quantity, status, status_category, order_time,
			image_url, item_url, order_url, address_fp, address_region, address_recipient,
			zero_order_kind, origin_order_id, delivery_hint,
			pickup_code, pickup_station, eta_date,
			is_demo, synced_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, 0, fmt.Errorf("prepare insert: %w", err)
	}
	defer insertStmt.Close()

	updateStmt, err := tx.Prepare(`
		UPDATE orders
		SET title = ?, sku = ?, shop_name = ?, price = ?, total_amount = ?,
		    quantity = ?, status = ?, status_category = ?, order_time = ?, image_url = ?,
		    item_url = ?, order_url = ?, address_fp = ?, address_region = ?, address_recipient = ?,
		    zero_order_kind = ?, origin_order_id = ?, delivery_hint = ?,
		    pickup_code = ?, pickup_station = ?, eta_date = ?,
		    is_demo = ?, synced_at = ?
		WHERE id = ?
	`)
	if err != nil {
		return 0, 0, fmt.Errorf("prepare update: %w", err)
	}
	defer updateStmt.Close()

	nowTime := time.Now()
	nowStr := nowTime.Format(time.RFC3339)
	hasZeroUpsert := false

	for _, item := range items {
		platform := strings.TrimSpace(item.Platform)
		orderID := strings.TrimSpace(item.OrderID)
		if platform == "" || orderID == "" {
			continue
		}

		syncedAt := strings.TrimSpace(item.SyncedAt)
		if syncedAt == "" {
			syncedAt = nowStr
		}
		isDemoInt := boolToInt(item.IsDemo)
		itemStatus := item.Status
		rawBaseCat := model.ClassifyStatus(itemStatus)
		addrFP := strings.TrimSpace(item.AddressFP)
		addrRegion := strings.TrimSpace(item.AddressRegion)
		addrRecipient := strings.TrimSpace(item.AddressRecipient)
		zeroKind := strings.TrimSpace(item.ZeroOrderKind)
		originOrderID := strings.TrimSpace(item.OriginOrderID)
		deliveryHint := model.SanitizeDeliveryHint(item.DeliveryHint)
		pickupCode := strings.TrimSpace(item.PickupCode)
		pickupStation := strings.TrimSpace(item.PickupStation)
		etaDate := strings.TrimSpace(item.ETADate)
		statusCat := resolveOrderStatusCategory(itemStatus, item.OrderTime, pickupCode, "", "", zeroKind, nowTime)

		var (
			existingID       int64
			exTitle          string
			exSKU            string
			exShop           string
			exPrice          float64
			exTotal          float64
			exQty            int
			exStatus         string
			exStatusCat      string
			exOrderTime      string
			exImageURL       string
			exItemURL        string
			exOrderURL       string
			exAddrFP         string
			exAddrRegion     string
			exAddrRecipient  string
			exZeroKind       string
			exOriginOrderID  string
			exUserReceivedAt string
			exUserRefundedAt string
			exDeliveryHint   string
			exPickupCode     string
			exPickupStation  string
			exETADate        string
			exDeletedAt      string
			exIsDemo         int
		)

		scanErr := selectStmt.QueryRow(platform, orderID, item.ItemIndex).Scan(
			&existingID, &exTitle, &exSKU, &exShop, &exPrice, &exTotal, &exQty,
			&exStatus, &exStatusCat, &exOrderTime, &exImageURL, &exItemURL, &exOrderURL,
			&exAddrFP, &exAddrRegion, &exAddrRecipient,
			&exZeroKind, &exOriginOrderID, &exUserReceivedAt, &exUserRefundedAt, &exDeliveryHint,
			&exPickupCode, &exPickupStation, &exETADate,
			&exDeletedAt, &exIsDemo,
		)
		if errors.Is(scanErr, sql.ErrNoRows) {
			if _, err = insertStmt.Exec(
				platform, orderID, item.ItemIndex,
				item.Title, item.SKU, item.ShopName,
				item.Price, item.TotalAmount, item.Quantity,
				item.Status, statusCat, item.OrderTime,
				item.ImageURL, item.ItemURL, item.OrderURL,
				addrFP, addrRegion, addrRecipient,
				zeroKind, originOrderID, deliveryHint,
				pickupCode, pickupStation, etaDate,
				isDemoInt, syncedAt,
			); err != nil {
				return 0, 0, fmt.Errorf("insert order %s/%s[%d]: %w", platform, orderID, item.ItemIndex, err)
			}
			inserted++
			if item.TotalAmount <= 0 || item.Price <= 0 {
				hasZeroUpsert = true
			}
			continue
		}
		if scanErr != nil {
			err = fmt.Errorf("query existing order %s/%s[%d]: %w", platform, orderID, item.ItemIndex, scanErr)
			return 0, 0, err
		}

		// Do not mutate or resurrect soft-deleted rows during re-sync.
		if exDeletedAt != "" {
			continue
		}

		// Preserve existing address, zero-order link, and delivery hint metadata if incoming is empty.
		if addrFP == "" {
			addrFP = exAddrFP
		}
		if addrRegion == "" {
			addrRegion = exAddrRegion
		}
		if addrRecipient == "" {
			addrRecipient = exAddrRecipient
		}
		if zeroKind == "" {
			zeroKind = exZeroKind
		}
		if originOrderID == "" {
			originOrderID = exOriginOrderID
		}
		if deliveryHint == "" {
			deliveryHint = exDeliveryHint
		}
		// Protect user-marked refunds AND previously detected after-sales refunds across re-syncs
		// (e.g. JD pcorder_center_list keeps returning "已完成" even after AFS return/refund).
		if exUserRefundedAt != "" {
			if exStatus != "" {
				itemStatus = exStatus
			} else {
				itemStatus = "退货退款"
			}
			statusCat = model.StatusCategoryClosed
		} else if exStatusCat == model.StatusCategoryClosed && isAfterSalesRefundStatus(exStatus) && rawBaseCat == model.StatusCategoryReceived {
			itemStatus = exStatus
			statusCat = model.StatusCategoryClosed
		} else {
			effectiveOrderTime := item.OrderTime
			if effectiveOrderTime == "" {
				effectiveOrderTime = exOrderTime
			}
			statusCat = resolveOrderStatusCategory(itemStatus, effectiveOrderTime, pickupCode, exUserReceivedAt, exUserRefundedAt, zeroKind, nowTime)
		}

		terminalCompleted := statusCat == model.StatusCategoryClosed ||
			(statusCat == model.StatusCategoryReceived && !strings.Contains(itemStatus, "待确认收货"))
		if terminalCompleted {
			pickupCode = ""
			pickupStation = ""
			etaDate = ""
		} else {
			if pickupCode == "" {
				pickupCode = exPickupCode
			}
			if pickupStation == "" {
				pickupStation = exPickupStation
			}
			if etaDate == "" {
				etaDate = exETADate
			}
			// Re-resolve if preserved pickupCode keeps an unconfirmed locker parcel in shipping.
			if statusCat != model.StatusCategoryClosed && exUserReceivedAt == "" {
				effectiveOrderTime := item.OrderTime
				if effectiveOrderTime == "" {
					effectiveOrderTime = exOrderTime
				}
				statusCat = resolveOrderStatusCategory(itemStatus, effectiveOrderTime, pickupCode, exUserReceivedAt, exUserRefundedAt, zeroKind, nowTime)
			}
		}

		// Only update when at least one content field changed so re-syncing
		// identical records stays idempotent and skips unnecessary FTS writes.
		if exTitle == item.Title &&
			exSKU == item.SKU &&
			exShop == item.ShopName &&
			exPrice == item.Price &&
			exTotal == item.TotalAmount &&
			exQty == item.Quantity &&
			exStatus == itemStatus &&
			exStatusCat == statusCat &&
			exOrderTime == item.OrderTime &&
			exImageURL == item.ImageURL &&
			exItemURL == item.ItemURL &&
			exOrderURL == item.OrderURL &&
			exAddrFP == addrFP &&
			exAddrRegion == addrRegion &&
			exAddrRecipient == addrRecipient &&
			exZeroKind == zeroKind &&
			exOriginOrderID == originOrderID &&
			exDeliveryHint == deliveryHint &&
			exPickupCode == pickupCode &&
			exPickupStation == pickupStation &&
			exETADate == etaDate &&
			exIsDemo == isDemoInt {
			continue
		}

		if _, err = updateStmt.Exec(
			item.Title, item.SKU, item.ShopName,
			item.Price, item.TotalAmount, item.Quantity,
			itemStatus, statusCat, item.OrderTime,
			item.ImageURL, item.ItemURL, item.OrderURL,
			addrFP, addrRegion, addrRecipient,
			zeroKind, originOrderID, deliveryHint,
			pickupCode, pickupStation, etaDate,
			isDemoInt, syncedAt, existingID,
		); err != nil {
			return 0, 0, fmt.Errorf("update order %s/%s[%d]: %w", platform, orderID, item.ItemIndex, err)
		}
		updated++
		if item.TotalAmount <= 0 || item.Price <= 0 {
			hasZeroUpsert = true
		}
	}

	if err = tx.Commit(); err != nil {
		return 0, 0, fmt.Errorf("commit tx: %w", err)
	}
	if hasZeroUpsert {
		_ = s.backfillZeroOrderLinksLocked()
	}
	if inserted > 0 || updated > 0 {
		s.invalidateStatsCache()
	}
	return inserted, updated, nil
}

// HasOrder reports whether the given platform/orderID is already known and settled.
// Soft-deleted rows count as known (so incremental sync doesn't stall on them).
// Returns false (needs refresh) if no row exists OR if any active row is still in a
// non-terminal/unclassified state ('pending', 'shipping', '') or is non-closed within
// the last 30 days (so status transitions and post-delivery refunds always refresh).
func (s *Store) HasOrder(platform, orderID string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	p := strings.TrimSpace(platform)
	oid := strings.TrimSpace(orderID)
	if p == "" || oid == "" {
		return false, nil
	}

	cutoff := time.Now().AddDate(0, 0, -30).Format("2006-01-02 15:04:05")
	var totalRows, needsRefresh int
	err := s.db.QueryRow(`
		SELECT COUNT(*),
		       COALESCE(SUM(CASE
		           WHEN deleted_at = '' AND (
		               status_category IN ('pending', 'shipping', '')
		               OR (status_category != 'closed' AND order_time >= ?)
		           ) THEN 1 ELSE 0 END), 0)
		FROM orders
		WHERE platform = ? AND order_id = ?
	`, cutoff, p, oid).Scan(&totalRows, &needsRefresh)
	if err != nil {
		return false, fmt.Errorf("check order exists: %w", err)
	}
	if totalRows == 0 {
		return false, nil
	}
	return needsRefresh == 0, nil
}

// UpdateOrderItemStatus updates the raw status and derived status_category for active
// line items matching (platform, orderID) and optional itemHint (matched against item_url
// or sku). If itemHint matches 0 rows and the order has exactly 1 active row, it falls
// back to updating that single active row.
func (s *Store) UpdateOrderItemStatus(platform, orderID, itemHint, status string) (int, error) {
	p := strings.TrimSpace(platform)
	oid := strings.TrimSpace(orderID)
	hint := strings.TrimSpace(itemHint)
	st := strings.TrimSpace(status)
	if p == "" || oid == "" || st == "" {
		return 0, nil
	}
	statusCat := model.ClassifyStatus(st)

	s.mu.Lock()
	defer s.mu.Unlock()

	var totalAffected int64
	if hint != "" {
		pattern := "%" + escapeLike(hint) + "%"
		res, err := s.db.Exec(`
			UPDATE orders
			SET status = ?, status_category = ?
			WHERE platform = ? AND order_id = ? AND deleted_at = ''
			  AND (item_url LIKE ? ESCAPE '\' OR sku LIKE ? ESCAPE '\')
			  AND (status != ? OR status_category != ?)
		`, st, statusCat, p, oid, pattern, pattern, st, statusCat)
		if err != nil {
			return 0, fmt.Errorf("update order item status %s/%s: %w", p, oid, err)
		}
		affected, _ := res.RowsAffected()
		totalAffected = affected

		if totalAffected == 0 {
			var activeCount int
			if err := s.db.QueryRow(
				`SELECT COUNT(*) FROM orders WHERE platform = ? AND order_id = ? AND deleted_at = ''`,
				p, oid,
			).Scan(&activeCount); err != nil {
				return 0, fmt.Errorf("count active rows for %s/%s: %w", p, oid, err)
			}
			if activeCount == 1 {
				res2, err := s.db.Exec(`
					UPDATE orders
					SET status = ?, status_category = ?
					WHERE platform = ? AND order_id = ? AND deleted_at = ''
					  AND (status != ? OR status_category != ?)
				`, st, statusCat, p, oid, st, statusCat)
				if err != nil {
					return 0, fmt.Errorf("fallback update order item status %s/%s: %w", p, oid, err)
				}
				if aff2, _ := res2.RowsAffected(); aff2 > 0 {
					totalAffected = aff2
				}
			}
		}
	} else {
		res, err := s.db.Exec(`
			UPDATE orders
			SET status = ?, status_category = ?
			WHERE platform = ? AND order_id = ? AND deleted_at = ''
			  AND (status != ? OR status_category != ?)
		`, st, statusCat, p, oid, st, statusCat)
		if err != nil {
			return 0, fmt.Errorf("update order status %s/%s: %w", p, oid, err)
		}
		affected, _ := res.RowsAffected()
		totalAffected = affected
	}

	if totalAffected > 0 {
		s.invalidateStatsCache()
	}
	return int(totalAffected), nil
}

// CountPlatformOrders returns the number of distinct non-deleted orders for platform.
func (s *Store) CountPlatformOrders(platform string) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	p := strings.TrimSpace(platform)
	if p == "" {
		return 0, nil
	}
	var cnt int
	if err := s.db.QueryRow(
		`SELECT COUNT(DISTINCT order_id) FROM orders WHERE platform = ? AND deleted_at = ''`,
		p,
	).Scan(&cnt); err != nil {
		return 0, fmt.Errorf("count platform orders %s: %w", p, err)
	}
	return cnt, nil
}

type filterWhereOpts struct {
	omitStatus   bool
	omitAddress  bool
	omitPlatform bool
	excludeAux   bool
}

func buildFilterWhere(filter model.SearchFilter, includeStatus bool) (fromClause string, whereSQL string, args []any) {
	return buildFilterWhereWithOpts(filter, filterWhereOpts{omitStatus: !includeStatus})
}

func buildFilterWhereWithOpts(filter model.SearchFilter, opts filterWhereOpts) (fromClause string, whereSQL string, args []any) {
	fromClause = "FROM orders o"
	whereClauses := []string{"o.deleted_at = ''"}
	if opts.excludeAux {
		whereClauses = append(whereClauses, browsableRowSQL)
	}

	tokens := strings.Fields(strings.TrimSpace(filter.Query))
	if len(tokens) > 0 {
		useFTS := true
		for _, tok := range tokens {
			if utf8.RuneCountInString(tok) < 3 {
				useFTS = false
				break
			}
		}

		if useFTS {
			fromClause = "FROM orders o JOIN orders_fts ON orders_fts.rowid = o.id"
			whereClauses = append(whereClauses, "orders_fts MATCH ?")
			args = append(args, buildFTSQuery(tokens))
		} else {
			for _, tok := range tokens {
				pattern := "%" + escapeLike(tok) + "%"
				whereClauses = append(whereClauses,
					`(o.title LIKE ? ESCAPE '\' OR o.sku LIKE ? ESCAPE '\' OR o.shop_name LIKE ? ESCAPE '\' OR o.order_id LIKE ? ESCAPE '\')`,
				)
				args = append(args, pattern, pattern, pattern, pattern)
			}
		}
	}

	if !opts.omitPlatform {
		if p := strings.TrimSpace(filter.Platform); p != "" && p != "all" {
			whereClauses = append(whereClauses, "o.platform = ?")
			args = append(args, p)
		}
	}

	if !opts.omitAddress {
		if afp := strings.TrimSpace(filter.AddressFP); afp != "" && afp != "all" {
			if afp == "__empty__" {
				whereClauses = append(whereClauses, "o.address_fp = ''")
			} else if strings.HasPrefix(afp, "alias:") {
				aliasName := strings.TrimPrefix(afp, "alias:")
				whereClauses = append(whereClauses, "o.address_fp IN (SELECT fp FROM address_aliases WHERE alias = ?)")
				args = append(args, aliasName)
			} else {
				whereClauses = append(whereClauses, "o.address_fp = ?")
				args = append(args, afp)
			}
		}
	}

	sd := strings.TrimSpace(filter.StartDate)
	ed := strings.TrimSpace(filter.EndDate)
	if sd != "" && ed != "" && sd > ed {
		sd, ed = ed, sd
	}

	if sd != "" {
		whereClauses = append(whereClauses, "o.order_time >= ?")
		args = append(args, sd)
	}

	if ed != "" {
		upper := ed
		if len(ed) == 10 {
			// Covers YYYY-MM-DD, YYYY-MM-DD HH:MM:SS, and YYYY-MM-DDTHH:MM:SSZ.
			upper = ed + "~"
		}
		whereClauses = append(whereClauses, "o.order_time != '' AND o.order_time <= ?")
		args = append(args, upper)
	}

	if !opts.omitStatus {
		if sc := strings.TrimSpace(filter.StatusCategory); sc != "" && sc != "all" {
			switch sc {
			case model.StatusCategoryInbox:
				whereClauses = append(whereClauses, "o.status_category IN (?, ?)")
				args = append(args, model.StatusCategoryShipping, model.StatusCategoryPending)
			case model.StatusCategoryArrived:
				whereClauses = append(whereClauses, "o.status_category = ? AND "+arrivedParcelSQL)
				args = append(args, model.StatusCategoryShipping)
			case model.StatusCategoryInTransit:
				whereClauses = append(whereClauses, "o.status_category = ? AND NOT "+arrivedParcelSQL)
				args = append(args, model.StatusCategoryShipping)
			case model.StatusCategoryActive:
				whereClauses = append(whereClauses, "o.status_category != ?")
				args = append(args, model.StatusCategoryClosed)
			default:
				whereClauses = append(whereClauses, "o.status_category = ?")
				args = append(args, sc)
			}
		}
	}

	whereSQL = " WHERE " + strings.Join(whereClauses, " AND ")
	return fromClause, whereSQL, args
}

// SearchOrders performs hybrid FTS5 trigram / parameterized LIKE search with
// platform, status category, date range, sorting, pagination, and live filtered stats.
func (s *Store) SearchOrders(filter model.SearchFilter) (model.SearchResult, error) {
	start := time.Now()
	res := model.SearchResult{
		Items: make([]model.OrderItem, 0),
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	limit := filter.Limit
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}

	excludeAux := strings.TrimSpace(filter.Query) == ""
	fromClause, whereSQL, args := buildFilterWhereWithOpts(filter, filterWhereOpts{excludeAux: excludeAux})

	var orderBy string
	switch strings.TrimSpace(filter.SortBy) {
	case "amount_desc":
		orderBy = " ORDER BY " + itemSpendExprSQL + " DESC, o.order_time DESC, o.id DESC"
	case "amount_asc":
		orderBy = " ORDER BY " + itemSpendExprSQL + " ASC, o.order_time DESC, o.id DESC"
	default:
		orderBy = " ORDER BY o.order_time DESC, o.id DESC"
	}

	countSQL := "SELECT COUNT(*) " + fromClause + whereSQL
	if err := s.db.QueryRow(countSQL, args...).Scan(&res.Total); err != nil {
		return res, fmt.Errorf("count orders: %w", err)
	}

	selectSQL := `SELECT o.id, o.platform, o.order_id, o.item_index, o.title, o.sku,
	                     o.shop_name, o.price, o.total_amount, o.quantity, o.status,
	                     o.status_category, o.order_time, o.image_url, o.item_url, o.order_url,
	                     o.address_fp, o.address_region, o.address_recipient,
	                     COALESCE(aa.alias, '') AS address_alias,
	                     (SELECT COUNT(*) FROM orders o2 WHERE o2.platform = o.platform AND o2.order_id = o.order_id AND o2.deleted_at = '') AS order_item_count,
	                     ` + orderHasPricedItemsSQL + ` AS order_has_priced_items,
	                     o.zero_order_kind, o.origin_order_id, o.user_received_at, o.user_refunded_at, o.delivery_hint,
	                     o.pickup_code, o.pickup_station, o.eta_date,
	                     o.is_demo, o.synced_at ` + fromClause + ` LEFT JOIN address_aliases aa ON aa.fp = o.address_fp ` + whereSQL + orderBy + " LIMIT ? OFFSET ?"

	globalAddrLabels, err := s.globalAddressLabelsLocked()
	if err != nil {
		return res, err
	}

	queryArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.Query(selectSQL, queryArgs...)
	if err != nil {
		return res, fmt.Errorf("search orders: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var (
			item                model.OrderItem
			addrAlias           string
			orderHasPricedInt   int
			isDemoInt           int
		)
		if err := rows.Scan(
			&item.ID, &item.Platform, &item.OrderID, &item.ItemIndex,
			&item.Title, &item.SKU, &item.ShopName,
			&item.Price, &item.TotalAmount, &item.Quantity,
			&item.Status, &item.StatusCategory, &item.OrderTime,
			&item.ImageURL, &item.ItemURL, &item.OrderURL,
			&item.AddressFP, &item.AddressRegion, &item.AddressRecipient,
			&addrAlias, &item.OrderItemCount,
			&orderHasPricedInt,
			&item.ZeroOrderKind, &item.OriginOrderID, &item.UserReceivedAt, &item.UserRefundedAt, &item.DeliveryHint,
			&item.PickupCode, &item.PickupStation, &item.ETADate,
			&isDemoInt, &item.SyncedAt,
		); err != nil {
			return res, fmt.Errorf("scan order row: %w", err)
		}
		item.OrderHasPricedItems = orderHasPricedInt != 0
		item.UserReceived = item.UserReceivedAt != ""
		item.UserRefunded = item.UserRefundedAt != ""
		item.IsDemo = isDemoInt != 0
		if item.StatusCategory == "" {
			item.StatusCategory = model.ClassifyStatus(item.Status)
		}
		if item.AddressFP != "" {
			if lbl, ok := globalAddrLabels[item.AddressFP]; ok && lbl != "" {
				item.AddressLabel = lbl
			}
		}
		if item.AddressLabel == "" {
			item.AddressLabel = formatAddressLabel(addrAlias, item.AddressRegion, item.AddressRecipient)
		}
		res.Items = append(res.Items, item)
	}
	if err := rows.Err(); err != nil {
		return res, fmt.Errorf("iterate order rows: %w", err)
	}

	if err := s.populateRelatedItemsLocked(res.Items); err != nil {
		return res, err
	}

	if strings.TrimSpace(filter.Query) != "" && res.Total == 0 && hasFacetFilter(filter) {
		relaxedFrom, relaxedWhere, relaxedArgs := buildFilterWhere(model.SearchFilter{Query: filter.Query}, false)
		if err := s.db.QueryRow("SELECT COUNT(*) "+relaxedFrom+relaxedWhere, relaxedArgs...).Scan(&res.RelaxedTotal); err != nil {
			return res, fmt.Errorf("count relaxed orders: %w", err)
		}
	}

	if filter.SkipStats {
		res.Stats = nil
		res.QueryMs = round2(float64(time.Since(start).Microseconds()) / 1000.0)
		return res, nil
	}

	normKey := model.SearchFilter{
		Query:          strings.TrimSpace(filter.Query),
		Platform:       strings.TrimSpace(filter.Platform),
		StatusCategory: strings.TrimSpace(filter.StatusCategory),
		AddressFP:      strings.TrimSpace(filter.AddressFP),
		StartDate:      strings.TrimSpace(filter.StartDate),
		EndDate:        strings.TrimSpace(filter.EndDate),
	}

	if isUnfilteredSearch(filter) {
		if cached, ok := s.getCachedStats(); ok {
			res.Stats = &cached
			res.QueryMs = round2(float64(time.Since(start).Microseconds()) / 1000.0)
			return res, nil
		}
	}
	if cached, ok := s.getCachedFilteredStats(normKey); ok {
		res.Stats = &cached
		res.QueryMs = round2(float64(time.Since(start).Microseconds()) / 1000.0)
		return res, nil
	}

	filteredStats, err := s.computeStatsLocked(filter)
	if err != nil {
		return res, err
	}
	s.setCachedFilteredStats(normKey, filteredStats)
	if isUnfilteredSearch(filter) {
		s.setCachedStats(filteredStats)
	}
	clonedStats := cloneDashboardStats(filteredStats)
	res.Stats = &clonedStats

	res.QueryMs = round2(float64(time.Since(start).Microseconds()) / 1000.0)
	return res, nil
}

// populateRelatedItemsLocked batch-loads in-order free gifts, split-order companion ¥0 gifts,
// and linked ¥0 exchange/replacement notes for a single page of main order items (zero N+1).
func (s *Store) populateRelatedItemsLocked(items []model.OrderItem) error {
	if len(items) == 0 {
		return nil
	}
	type orderKey struct {
		platform string
		orderID  string
	}
	type orderedGift struct {
		title     string
		orderTime string
		itemIndex int
		id        int64
	}
	keys := make([]orderKey, 0, len(items))
	seen := make(map[orderKey]struct{}, len(items))
	for _, it := range items {
		if it.Platform == "" || it.OrderID == "" {
			continue
		}
		// Never attach gift/exchange summaries onto a gift or auxiliary ¥0 shell row itself.
		if it.ZeroOrderKind != "" || (it.Price <= 0 && it.OrderHasPricedItems) {
			continue
		}
		k := orderKey{platform: it.Platform, orderID: it.OrderID}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		keys = append(keys, k)
	}
	if len(keys) == 0 {
		return nil
	}

	giftEntries := make(map[orderKey][]orderedGift)
	exchangeMap := make(map[orderKey][]string)

	const chunkSize = 80
	for start := 0; start < len(keys); start += chunkSize {
		end := start + chunkSize
		if end > len(keys) {
			end = len(keys)
		}
		chunk := keys[start:end]

		sameOrderConds := make([]string, 0, len(chunk))
		sameArgs := make([]any, 0, len(chunk)*2)
		originConds := make([]string, 0, len(chunk))
		originArgs := make([]any, 0, len(chunk)*2)
		for _, k := range chunk {
			sameOrderConds = append(sameOrderConds, "(platform = ? AND order_id = ?)")
			sameArgs = append(sameArgs, k.platform, k.orderID)
			originConds = append(originConds, "(platform = ? AND origin_order_id = ?)")
			originArgs = append(originArgs, k.platform, k.orderID)
		}

		// 1. In-order free gifts (indexed by UNIQUE(platform, order_id, item_index)).
		giftQuery := `
			SELECT platform, order_id, title, order_time, item_index, id
			FROM orders
			WHERE deleted_at = ''
			  AND price <= 0
			  AND (` + strings.Join(sameOrderConds, " OR ") + `)
			  AND EXISTS(SELECT 1 FROM orders o2 WHERE o2.platform = orders.platform AND o2.order_id = orders.order_id AND o2.deleted_at = '' AND o2.price > 0)
			ORDER BY order_time ASC, item_index ASC, id ASC
		`
		giftRows, err := s.db.Query(giftQuery, sameArgs...)
		if err != nil {
			return fmt.Errorf("query related in-order gift items: %w", err)
		}
		for giftRows.Next() {
			var (
				plat, oid, title, oTime string
				itemIdx                 int
				rowID                   int64
			)
			if err := giftRows.Scan(&plat, &oid, &title, &oTime, &itemIdx, &rowID); err != nil {
				_ = giftRows.Close()
				return fmt.Errorf("scan related in-order gift item: %w", err)
			}
			title = strings.TrimSpace(title)
			if title != "" {
				k := orderKey{platform: plat, orderID: oid}
				giftEntries[k] = append(giftEntries[k], orderedGift{
					title:     title,
					orderTime: oTime,
					itemIndex: itemIdx,
					id:        rowID,
				})
			}
		}
		if err := giftRows.Err(); err != nil {
			_ = giftRows.Close()
			return fmt.Errorf("iterate related in-order gift items: %w", err)
		}
		_ = giftRows.Close()

		// 2. Linked companion/exchange orders (indexed by idx_orders_active_origin).
		originQuery := `
			SELECT platform, order_id, origin_order_id, zero_order_kind, title, order_time, item_index, id
			FROM orders
			WHERE deleted_at = ''
			  AND origin_order_id != ''
			  AND zero_order_kind IN ('companion', 'exchange')
			  AND (` + strings.Join(originConds, " OR ") + `)
			ORDER BY order_time ASC, item_index ASC, id ASC
		`
		originRows, err := s.db.Query(originQuery, originArgs...)
		if err != nil {
			return fmt.Errorf("query related companion/exchange items: %w", err)
		}
		for originRows.Next() {
			var (
				plat, oid, originID, zKind, title, oTime string
				itemIdx                                  int
				rowID                                    int64
			)
			if err := originRows.Scan(&plat, &oid, &originID, &zKind, &title, &oTime, &itemIdx, &rowID); err != nil {
				_ = originRows.Close()
				return fmt.Errorf("scan related companion/exchange item: %w", err)
			}
			title = strings.TrimSpace(title)
			switch zKind {
			case "exchange":
				if originID != "" {
					datePart := strings.TrimSpace(oTime)
					if len(datePart) >= 10 {
						datePart = datePart[:10]
					}
					note := fmt.Sprintf("换货/补发（单号 %s）", oid)
					if datePart != "" {
						note = fmt.Sprintf("%s 换货/补发（单号 %s）", datePart, oid)
					}
					k := orderKey{platform: plat, orderID: originID}
					exchangeMap[k] = append(exchangeMap[k], note)
				}
			case "companion":
				if originID != "" && title != "" {
					k := orderKey{platform: plat, orderID: originID}
					giftEntries[k] = append(giftEntries[k], orderedGift{
						title:     title,
						orderTime: oTime,
						itemIndex: itemIdx,
						id:        rowID,
					})
				}
			}
		}
		if err := originRows.Err(); err != nil {
			_ = originRows.Close()
			return fmt.Errorf("iterate related companion/exchange items: %w", err)
		}
		_ = originRows.Close()
	}

	giftMap := make(map[orderKey][]string, len(giftEntries))
	for k, list := range giftEntries {
		if len(list) > 1 {
			sort.SliceStable(list, func(i, j int) bool {
				if list[i].orderTime != list[j].orderTime {
					return list[i].orderTime < list[j].orderTime
				}
				if list[i].itemIndex != list[j].itemIndex {
					return list[i].itemIndex < list[j].itemIndex
				}
				return list[i].id < list[j].id
			})
		}
		titles := make([]string, len(list))
		for i, g := range list {
			titles[i] = g.title
		}
		giftMap[k] = titles
	}

	for i := range items {
		it := &items[i]
		if it.ZeroOrderKind != "" || (it.Price <= 0 && it.OrderHasPricedItems) {
			continue
		}
		k := orderKey{platform: it.Platform, orderID: it.OrderID}
		if titles := giftMap[k]; len(titles) > 0 {
			it.GiftTitles = append([]string(nil), titles...)
		}
		if notes := exchangeMap[k]; len(notes) > 0 {
			it.ExchangeNotes = append([]string(nil), notes...)
		}
	}
	return nil
}

// ExportOrders returns all active orders matching filter in a single snapshot query
// without recomputing DashboardStats.
func (s *Store) ExportOrders(filter model.SearchFilter) ([]model.OrderItem, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	fromClause, whereSQL, args := buildFilterWhere(filter, true)

	var orderBy string
	switch strings.TrimSpace(filter.SortBy) {
	case "amount_desc":
		orderBy = " ORDER BY " + itemSpendExprSQL + " DESC, o.order_time DESC, o.id DESC"
	case "amount_asc":
		orderBy = " ORDER BY " + itemSpendExprSQL + " ASC, o.order_time DESC, o.id DESC"
	default:
		orderBy = " ORDER BY o.order_time DESC, o.id DESC"
	}

	selectSQL := `SELECT o.id, o.platform, o.order_id, o.item_index, o.title, o.sku,
	                     o.shop_name, o.price, o.total_amount, o.quantity, o.status,
	                     o.status_category, o.order_time, o.image_url, o.item_url, o.order_url,
	                     o.address_fp, o.address_region, o.address_recipient,
	                     COALESCE(aa.alias, '') AS address_alias,
	                     (SELECT COUNT(*) FROM orders o2 WHERE o2.platform = o.platform AND o2.order_id = o.order_id AND o2.deleted_at = '') AS order_item_count,
	                     ` + orderHasPricedItemsSQL + ` AS order_has_priced_items,
	                     o.zero_order_kind, o.origin_order_id, o.user_received_at, o.delivery_hint,
	                     o.pickup_code, o.pickup_station, o.eta_date,
	                     o.is_demo, o.synced_at ` + fromClause + ` LEFT JOIN address_aliases aa ON aa.fp = o.address_fp ` + whereSQL + orderBy

	globalAddrLabels, err := s.globalAddressLabelsLocked()
	if err != nil {
		return nil, err
	}

	rows, err := s.db.Query(selectSQL, args...)
	if err != nil {
		return nil, fmt.Errorf("export orders: %w", err)
	}
	defer rows.Close()

	items := make([]model.OrderItem, 0)
	for rows.Next() {
		var (
			item              model.OrderItem
			addrAlias         string
			orderHasPricedInt int
			isDemoInt         int
		)
		if err := rows.Scan(
			&item.ID, &item.Platform, &item.OrderID, &item.ItemIndex,
			&item.Title, &item.SKU, &item.ShopName,
			&item.Price, &item.TotalAmount, &item.Quantity,
			&item.Status, &item.StatusCategory, &item.OrderTime,
			&item.ImageURL, &item.ItemURL, &item.OrderURL,
			&item.AddressFP, &item.AddressRegion, &item.AddressRecipient,
			&addrAlias, &item.OrderItemCount,
			&orderHasPricedInt,
			&item.ZeroOrderKind, &item.OriginOrderID, &item.UserReceivedAt, &item.DeliveryHint,
			&item.PickupCode, &item.PickupStation, &item.ETADate,
			&isDemoInt, &item.SyncedAt,
		); err != nil {
			return nil, fmt.Errorf("scan export order row: %w", err)
		}
		item.OrderHasPricedItems = orderHasPricedInt != 0
		item.UserReceived = item.UserReceivedAt != ""
		item.IsDemo = isDemoInt != 0
		if item.StatusCategory == "" {
			item.StatusCategory = model.ClassifyStatus(item.Status)
		}
		if item.AddressFP != "" {
			if lbl, ok := globalAddrLabels[item.AddressFP]; ok && lbl != "" {
				item.AddressLabel = lbl
			}
		}
		if item.AddressLabel == "" {
			item.AddressLabel = formatAddressLabel(addrAlias, item.AddressRegion, item.AddressRecipient)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate export order rows: %w", err)
	}
	return items, nil
}

// GetDashboardStats computes overall, per-platform, status-category, address-group, and last-12-month order statistics.
func (s *Store) GetDashboardStats() (model.DashboardStats, error) {
	if cached, ok := s.getCachedStats(); ok {
		return cached, nil
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	stats, err := s.computeStatsLocked(model.SearchFilter{})
	if err != nil {
		return stats, err
	}
	s.setCachedStats(stats)
	return cloneDashboardStats(stats), nil
}

func (s *Store) computeStatsLocked(filter model.SearchFilter) (model.DashboardStats, error) {
	excludeAux := strings.TrimSpace(filter.Query) == ""
	fromClause, whereSQL, args := buildFilterWhereWithOpts(filter, filterWhereOpts{excludeAux: excludeAux})
	statusFrom, statusWhere, statusArgs := buildFilterWhereWithOpts(filter, filterWhereOpts{omitStatus: true, excludeAux: excludeAux})
	addrFrom, addrWhere, addrArgs := buildFilterWhereWithOpts(filter, filterWhereOpts{omitAddress: true, excludeAux: excludeAux})
	platFacetFrom, platFacetWhere, platFacetArgs := buildFilterWhereWithOpts(filter, filterWhereOpts{omitPlatform: true, excludeAux: excludeAux})

	stats := model.DashboardStats{
		Platforms: make([]model.PlatformStat, 0, len(defaultPlatforms)),
		PlatformCounts: map[string]int{
			model.PlatformTaobao: 0,
			model.PlatformJD:     0,
			model.PlatformPDD:    0,
		},
		Monthly:   make([]model.MonthlyStat, 0),
		Addresses: make([]model.AddressGroup, 0),
		StatusCounts: map[string]int{
			model.StatusCategoryInbox:     0,
			model.StatusCategoryActive:    0,
			model.StatusCategoryReceived:  0,
			model.StatusCategoryShipping:  0,
			model.StatusCategoryArrived:   0,
			model.StatusCategoryInTransit: 0,
			model.StatusCategoryPending:   0,
			model.StatusCategoryClosed:    0,
		},
	}

	var demoFlag int
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM orders WHERE is_demo = 1 AND deleted_at = '')`).Scan(&demoFlag); err != nil {
		return stats, fmt.Errorf("check demo data: %w", err)
	}
	stats.HasDemoData = demoFlag != 0

	platformMap := make(map[string]model.PlatformStat, len(defaultPlatforms))
	for _, p := range defaultPlatforms {
		platformMap[p] = model.PlatformStat{Platform: p}
	}

	const unpaidStatusCond = `(o.status LIKE '%待付款%' OR o.status LIKE '%等待付款%' OR o.status LIKE '%等待买家付款%' OR o.status LIKE '%待买家付款%' OR o.status LIKE '%待支付%' OR o.status LIKE '%未支付%' OR o.status LIKE '%未付款%')`

	platQuery := `
		WITH per_order AS (
			SELECT o.platform,
			       o.order_id,
			       COUNT(*) AS item_cnt,
			       MIN(CASE WHEN o.status_category = ? THEN 1 ELSE 0 END) AS min_closed,
			       MAX(CASE WHEN o.status_category = ? THEN 1 ELSE 0 END) AS max_closed,
			       MIN(CASE WHEN ` + unpaidStatusCond + ` THEN 1 ELSE 0 END) AS all_unpaid,
			       CASE
			           WHEN MAX(o.total_amount) > 0 THEN MAX(o.total_amount)
			           ELSE SUM(o.price * CASE WHEN o.quantity > 0 THEN o.quantity ELSE 1 END)
			       END AS order_amt,
			       SUM(o.price * CASE WHEN o.quantity > 0 THEN o.quantity ELSE 1 END) AS all_items_sum,
			       SUM(CASE WHEN o.status_category = ? THEN o.price * CASE WHEN o.quantity > 0 THEN o.quantity ELSE 1 END ELSE 0.0 END) AS closed_items_sum
			` + fromClause + whereSQL + `
			GROUP BY o.platform, o.order_id
		),
		per_order_calc AS (
			SELECT platform,
			       item_cnt,
			       order_amt,
			       all_unpaid,
			       CASE
			           WHEN min_closed = 1 THEN order_amt
			           WHEN max_closed = 0 THEN 0.0
			           WHEN all_items_sum > 0 THEN MIN(order_amt, MAX(0.0, order_amt * (closed_items_sum * 1.0 / all_items_sum)))
			           ELSE MIN(order_amt, MAX(0.0, closed_items_sum))
			       END AS closed_amt
			FROM per_order
		)
		SELECT platform,
		       COUNT(*) AS order_count,
		       COALESCE(SUM(item_cnt), 0) AS item_count,
		       COALESCE(SUM(order_amt), 0) AS total_amount,
		       COALESCE(SUM(CASE WHEN all_unpaid = 1 THEN 0.0 ELSE MAX(0.0, order_amt - closed_amt) END), 0) AS effective_amount,
		       COALESCE(SUM(closed_amt), 0) AS closed_amount
		FROM per_order_calc
		GROUP BY platform
	`
	platArgs := append([]any{model.StatusCategoryClosed, model.StatusCategoryClosed, model.StatusCategoryClosed}, args...)
	platRows, err := s.db.Query(platQuery, platArgs...)
	if err != nil {
		return stats, fmt.Errorf("query platform stats: %w", err)
	}
	defer platRows.Close()

	var extraPlatforms []string
	for platRows.Next() {
		var (
			ps        model.PlatformStat
			effAmt    float64
			closedAmt float64
		)
		if err := platRows.Scan(&ps.Platform, &ps.OrderCount, &ps.ItemCount, &ps.TotalAmount, &effAmt, &closedAmt); err != nil {
			return stats, fmt.Errorf("scan platform stat: %w", err)
		}
		ps.TotalAmount = round2(ps.TotalAmount)
		ps.EffectiveAmount = round2(effAmt)
		if _, exists := platformMap[ps.Platform]; !exists {
			extraPlatforms = append(extraPlatforms, ps.Platform)
		}
		platformMap[ps.Platform] = ps

		stats.TotalOrders += ps.OrderCount
		stats.TotalItems += ps.ItemCount
		stats.TotalAmount += ps.TotalAmount
		stats.EffectiveAmount += effAmt
		stats.ClosedAmount += closedAmt
	}
	if err := platRows.Err(); err != nil {
		return stats, fmt.Errorf("iterate platform stats: %w", err)
	}
	stats.TotalAmount = round2(stats.TotalAmount)
	stats.EffectiveAmount = round2(stats.EffectiveAmount)
	stats.ClosedAmount = round2(stats.ClosedAmount)

	for _, p := range defaultPlatforms {
		stats.Platforms = append(stats.Platforms, platformMap[p])
	}
	for _, p := range extraPlatforms {
		stats.Platforms = append(stats.Platforms, platformMap[p])
	}

	// Status counts across current non-status filter (splitting arrived vs in_transit cleanly).
	statusRows, err := s.db.Query(
		`SELECT o.status_category, CASE WHEN `+arrivedParcelSQL+` THEN 1 ELSE 0 END AS is_arrived, COUNT(*) `+
			statusFrom+statusWhere+` GROUP BY o.status_category, is_arrived`,
		statusArgs...,
	)
	if err != nil {
		return stats, fmt.Errorf("query status counts: %w", err)
	}
	defer statusRows.Close()
	for statusRows.Next() {
		var (
			cat       string
			isArrived int
			cnt       int
		)
		if err := statusRows.Scan(&cat, &isArrived, &cnt); err != nil {
			return stats, fmt.Errorf("scan status count: %w", err)
		}
		if cat != "" {
			stats.StatusCounts[cat] += cnt
		}
		if cat != model.StatusCategoryClosed {
			stats.StatusCounts[model.StatusCategoryActive] += cnt
		}
		if cat == model.StatusCategoryShipping || cat == model.StatusCategoryPending {
			stats.StatusCounts[model.StatusCategoryInbox] += cnt
		}
		if cat == model.StatusCategoryShipping {
			if isArrived != 0 {
				stats.StatusCounts[model.StatusCategoryArrived] += cnt
			} else {
				stats.StatusCounts[model.StatusCategoryInTransit] += cnt
			}
		}
	}
	if err := statusRows.Err(); err != nil {
		return stats, fmt.Errorf("iterate status counts: %w", err)
	}

	monthTimeCond := "length(o.order_time) >= 7 AND o.order_time LIKE '____-__%'"
	monthWhere := whereSQL
	if monthWhere == "" {
		monthWhere = " WHERE " + monthTimeCond
	} else {
		monthWhere += " AND " + monthTimeCond
	}

	monthArgs := append([]any{model.StatusCategoryClosed, model.StatusCategoryClosed, model.StatusCategoryClosed}, args...)
	monthRows, err := s.db.Query(`
		WITH per_order AS (
			SELECT o.platform,
			       o.order_id,
			       substr(MIN(o.order_time), 1, 7) AS month,
			       MIN(CASE WHEN o.status_category = ? THEN 1 ELSE 0 END) AS min_closed,
			       MAX(CASE WHEN o.status_category = ? THEN 1 ELSE 0 END) AS max_closed,
			       MIN(CASE WHEN `+unpaidStatusCond+` THEN 1 ELSE 0 END) AS all_unpaid,
			       CASE
			           WHEN MAX(o.total_amount) > 0 THEN MAX(o.total_amount)
			           ELSE SUM(o.price * CASE WHEN o.quantity > 0 THEN o.quantity ELSE 1 END)
			       END AS order_amt,
			       SUM(o.price * CASE WHEN o.quantity > 0 THEN o.quantity ELSE 1 END) AS all_items_sum,
			       SUM(CASE WHEN o.status_category = ? THEN o.price * CASE WHEN o.quantity > 0 THEN o.quantity ELSE 1 END ELSE 0.0 END) AS closed_items_sum
			`+fromClause+monthWhere+`
			GROUP BY o.platform, o.order_id
		),
		per_order_calc AS (
			SELECT month,
			       order_amt,
			       all_unpaid,
			       CASE
			           WHEN min_closed = 1 THEN order_amt
			           WHEN max_closed = 0 THEN 0.0
			           WHEN all_items_sum > 0 THEN MIN(order_amt, MAX(0.0, order_amt * (closed_items_sum * 1.0 / all_items_sum)))
			           ELSE MIN(order_amt, MAX(0.0, closed_items_sum))
			       END AS closed_amt
			FROM per_order
		)
		SELECT month,
		       COUNT(*) AS order_count,
		       COALESCE(SUM(order_amt), 0) AS total_amount,
		       COALESCE(SUM(CASE WHEN all_unpaid = 1 THEN 0.0 ELSE MAX(0.0, order_amt - closed_amt) END), 0) AS effective_amount
		FROM per_order_calc
		GROUP BY month
		ORDER BY month DESC
		LIMIT 12
	`, monthArgs...)
	if err != nil {
		return stats, fmt.Errorf("query monthly stats: %w", err)
	}
	defer monthRows.Close()

	for monthRows.Next() {
		var ms model.MonthlyStat
		if err := monthRows.Scan(&ms.Month, &ms.OrderCount, &ms.TotalAmount, &ms.EffectiveAmount); err != nil {
			return stats, fmt.Errorf("scan monthly stat: %w", err)
		}
		ms.TotalAmount = round2(ms.TotalAmount)
		ms.EffectiveAmount = round2(ms.EffectiveAmount)
		stats.Monthly = append(stats.Monthly, ms)
	}
	if err := monthRows.Err(); err != nil {
		return stats, fmt.Errorf("iterate monthly stats: %w", err)
	}

	// Reverse to ascending chronological order (oldest -> newest).
	for i, j := 0, len(stats.Monthly)-1; i < j; i, j = i+1, j-1 {
		stats.Monthly[i], stats.Monthly[j] = stats.Monthly[j], stats.Monthly[i]
	}

	// Platform item counts across current non-platform filter.
	platCountRows, err := s.db.Query(`SELECT o.platform, COUNT(*) `+platFacetFrom+platFacetWhere+` GROUP BY o.platform`, platFacetArgs...)
	if err != nil {
		return stats, fmt.Errorf("query platform facet counts: %w", err)
	}
	defer platCountRows.Close()
	for platCountRows.Next() {
		var (
			plat string
			cnt  int
		)
		if err := platCountRows.Scan(&plat, &cnt); err != nil {
			return stats, fmt.Errorf("scan platform facet count: %w", err)
		}
		if plat != "" {
			stats.PlatformCounts[plat] += cnt
		}
	}
	if err := platCountRows.Err(); err != nil {
		return stats, fmt.Errorf("iterate platform facet counts: %w", err)
	}

	// Address groups & unaddressed counts across current non-address filter.
	addrs, err := s.queryAddressGroupsLocked(addrFrom, addrWhere, addrArgs)
	if err != nil {
		return stats, err
	}
	stats.Addresses = addrs

	unaddrWhere := addrWhere
	if unaddrWhere == "" {
		unaddrWhere = " WHERE o.address_fp = ''"
	} else {
		unaddrWhere += " AND o.address_fp = ''"
	}
	if err := s.db.QueryRow(
		`SELECT COUNT(*), COUNT(DISTINCT o.platform || '|' || o.order_id) `+addrFrom+unaddrWhere,
		addrArgs...,
	).Scan(&stats.UnaddressedItems, &stats.UnaddressedOrders); err != nil {
		return stats, fmt.Errorf("query unaddressed counts: %w", err)
	}

	return stats, nil
}

// GetAccountStatuses returns login profile presence, sync metadata, and order
// counts for Taobao, JD, and PDD.
func (s *Store) GetAccountStatuses(profileBaseDir string) ([]model.AccountStatus, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	type metaRow struct {
		lastSyncAt  string
		lastStatus  string
		lastMessage string
	}
	metaMap := make(map[string]metaRow, len(defaultPlatforms))

	rows, err := s.db.Query(`SELECT platform, last_sync_at, last_status, last_message FROM sync_meta`)
	if err != nil {
		return nil, fmt.Errorf("query sync_meta: %w", err)
	}
	for rows.Next() {
		var (
			p string
			m metaRow
		)
		if err := rows.Scan(&p, &m.lastSyncAt, &m.lastStatus, &m.lastMessage); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan sync_meta: %w", err)
		}
		metaMap[p] = m
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate sync_meta: %w", err)
	}
	_ = rows.Close()

	countMap := make(map[string]int, len(defaultPlatforms))
	cntRows, err := s.db.Query(`SELECT platform, COUNT(DISTINCT order_id) FROM orders WHERE deleted_at = '' GROUP BY platform`)
	if err != nil {
		return nil, fmt.Errorf("query platform order counts: %w", err)
	}
	for cntRows.Next() {
		var (
			p   string
			cnt int
		)
		if err := cntRows.Scan(&p, &cnt); err != nil {
			_ = cntRows.Close()
			return nil, fmt.Errorf("scan platform order count: %w", err)
		}
		countMap[p] = cnt
	}
	if err := cntRows.Err(); err != nil {
		_ = cntRows.Close()
		return nil, fmt.Errorf("iterate platform order counts: %w", err)
	}
	_ = cntRows.Close()

	statuses := make([]model.AccountStatus, 0, len(defaultPlatforms))
	for _, p := range defaultPlatforms {
		m := metaMap[p]
		statuses = append(statuses, model.AccountStatus{
			Platform:    p,
			HasProfile:  dirHasFiles(profileBaseDir, p),
			LastSyncAt:  m.lastSyncAt,
			LastStatus:  m.lastStatus,
			LastMessage: m.lastMessage,
			OrderCount:  countMap[p],
		})
	}
	return statuses, nil
}

// UpdateSyncMeta records the latest sync status and message for a platform.
func (s *Store) UpdateSyncMeta(platform, status, message string) error {
	platform = strings.TrimSpace(platform)
	if platform == "" {
		return errors.New("platform must not be empty")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	nowStr := time.Now().Format(time.RFC3339)
	_, err := s.db.Exec(`
		INSERT INTO sync_meta (platform, last_sync_at, last_status, last_message)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(platform) DO UPDATE SET
			last_sync_at = excluded.last_sync_at,
			last_status = excluded.last_status,
			last_message = excluded.last_message
	`, platform, nowStr, status, message)
	if err != nil {
		return fmt.Errorf("update sync_meta for %s: %w", platform, err)
	}
	return nil
}

// SeedDemoData inserts realistic Chinese Taobao/JD/PDD sample orders marked
// is_demo=1 (idempotent). Returns the number of newly inserted items.
func (s *Store) SeedDemoData() (int, error) {
	now := time.Now()
	baseDay := time.Date(now.Year(), now.Month(), now.Day(), 14, 30, 0, 0, now.Location())
	ts := func(monthsAgo, daysAgo, hour, minute int) string {
		t := baseDay.AddDate(0, -monthsAgo, -daysAgo)
		t = time.Date(t.Year(), t.Month(), t.Day(), hour, minute, 0, 0, t.Location())
		return t.Format("2006-01-02 15:04:05")
	}

	demoItems := []model.OrderItem{
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "DEMO-TB-20260001",
			ItemIndex:   0,
			Title:       "膳魔师不锈钢保温水杯 500ml 轻量化车载便携直饮杯",
			SKU:         "星空灰 / 500ml",
			ShopName:    "膳魔师官方旗舰店",
			Price:       189.00,
			TotalAmount: 189.00,
			Quantity:    1,
			Status:      "交易成功",
			OrderTime:   ts(0, 2, 10, 15),
			ItemURL:     "https://detail.tmall.com/item.htm?id=demo1001",
			OrderURL:    "https://buyertrade.taobao.com/trade/itemlist/list_bought_items.htm",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformJD,
			OrderID:     "DEMO-JD-20260002",
			ItemIndex:   0,
			Title:       "罗技 MX Master 3S 无线蓝牙静音鼠标 人体工学办公鼠标",
			SKU:         "石墨黑 / 静音版",
			ShopName:    "罗技京东自营旗舰店",
			Price:       599.00,
			TotalAmount: 599.00,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   ts(0, 6, 20, 42),
			ItemURL:     "https://item.jd.com/100020001.html",
			OrderURL:    "https://order.jd.com/center/list.action",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformPDD,
			OrderID:     "DEMO-PDD-20260003",
			ItemIndex:   0,
			Title:       "维达超韧抽纸 3层120抽 24包整箱装 家用实惠餐巾纸",
			SKU:         "M码 24包整箱",
			ShopName:    "维达官方旗舰店",
			Price:       42.90,
			TotalAmount: 42.90,
			Quantity:    1,
			Status:      "已签收",
			OrderTime:   ts(0, 10, 9, 18),
			OrderURL:    "https://mobile.yangkeduo.com/orders.html",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "DEMO-TB-20260004",
			ItemIndex:   0,
			Title:       "Keychron Q1 Pro 客制化铝坨坨无线机械键盘 三模热插拔",
			SKU:         "碳黑色 / 香蕉轴",
			ShopName:    "Keychron旗舰店",
			Price:       1198.00,
			TotalAmount: 1327.00,
			Quantity:    1,
			Status:      "交易成功",
			OrderTime:   ts(1, 3, 21, 5),
			ItemURL:     "https://detail.tmall.com/item.htm?id=demo1004",
			OrderURL:    "https://buyertrade.taobao.com/trade/itemlist/list_bought_items.htm",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "DEMO-TB-20260004",
			ItemIndex:   1,
			Title:       "胡桃木机械键盘手托 75配列实木腕托 防滑静音",
			SKU:         "北美黑胡桃木 75%配列",
			ShopName:    "Keychron旗舰店",
			Price:       129.00,
			TotalAmount: 1327.00,
			Quantity:    1,
			Status:      "交易成功",
			OrderTime:   ts(1, 3, 21, 5),
			ItemURL:     "https://detail.tmall.com/item.htm?id=demo1005",
			OrderURL:    "https://buyertrade.taobao.com/trade/itemlist/list_bought_items.htm",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformJD,
			OrderID:     "DEMO-JD-20260005",
			ItemIndex:   0,
			Title:       "安克 Anker 65W 氮化镓三口快充充电器套装 含1.8米C-C数据线",
			SKU:         "幻影黑 65W套装",
			ShopName:    "安克京东自营旗舰店",
			Price:       169.00,
			TotalAmount: 169.00,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   ts(1, 14, 15, 20),
			ItemURL:     "https://item.jd.com/100020005.html",
			OrderURL:    "https://order.jd.com/center/list.action",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformPDD,
			OrderID:     "DEMO-PDD-20260006",
			ItemIndex:   0,
			Title:       "云南保山小粒意式拼配咖啡豆 中深烘焙 500g 新鲜现烘",
			SKU:         "500g 意式浓香拼配",
			ShopName:    "滇南庄园咖啡烘焙馆",
			Price:       58.50,
			TotalAmount: 117.00,
			Quantity:    2,
			Status:      "已签收",
			OrderTime:   ts(2, 4, 11, 30),
			OrderURL:    "https://mobile.yangkeduo.com/orders.html",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformJD,
			OrderID:     "DEMO-JD-20260007",
			ItemIndex:   0,
			Title:       "索尼 WH-1000XM5 头戴式无线降噪蓝牙耳机 高解析音质",
			SKU:         "铂金银",
			ShopName:    "索尼京东自营官方旗舰店",
			Price:       2199.00,
			TotalAmount: 2199.00,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   ts(2, 18, 22, 10),
			ItemURL:     "https://item.jd.com/100020007.html",
			OrderURL:    "https://order.jd.com/center/list.action",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "DEMO-TB-20260008",
			ItemIndex:   0,
			Title:       "明基 ScreenBar Halo 显示器挂灯 无线旋钮护眼台灯",
			SKU:         "Halo无线控制器版",
			ShopName:    "明基照明官方旗舰店",
			Price:       1099.00,
			TotalAmount: 1099.00,
			Quantity:    1,
			Status:      "交易成功",
			OrderTime:   ts(3, 5, 19, 45),
			ItemURL:     "https://detail.tmall.com/item.htm?id=demo1008",
			OrderURL:    "https://buyertrade.taobao.com/trade/itemlist/list_bought_items.htm",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformPDD,
			OrderID:     "DEMO-PDD-20260009",
			ItemIndex:   0,
			Title:       "网易严选全价冻干双拼猫粮 7.2kg 成猫幼猫通用高蛋白",
			SKU:         "7.2kg大包装 / 鸡肉冻干",
			ShopName:    "网易严选宠物官方旗舰店",
			Price:       238.00,
			TotalAmount: 238.00,
			Quantity:    1,
			Status:      "已签收",
			OrderTime:   ts(3, 19, 13, 12),
			OrderURL:    "https://mobile.yangkeduo.com/orders.html",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformJD,
			OrderID:     "DEMO-JD-20260010",
			ItemIndex:   0,
			Title:       "三星 990 PRO 2TB SSD固态硬盘 NVMe M.2 PCIe 4.0",
			SKU:         "2TB 散热片版",
			ShopName:    "三星存储京东自营旗舰店",
			Price:       1249.00,
			TotalAmount: 1249.00,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   ts(4, 7, 16, 0),
			ItemURL:     "https://item.jd.com/100020010.html",
			OrderURL:    "https://order.jd.com/center/list.action",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "DEMO-TB-20260011",
			ItemIndex:   0,
			Title:       "优衣库 男装 Airism 宽松圆领短袖T恤 透气凉感基础款",
			SKU:         "藏青色 / L码",
			ShopName:    "优衣库官方旗舰店",
			Price:       99.00,
			TotalAmount: 198.00,
			Quantity:    2,
			Status:      "交易成功",
			OrderTime:   ts(5, 2, 12, 30),
			ItemURL:     "https://detail.tmall.com/item.htm?id=demo1011",
			OrderURL:    "https://buyertrade.taobao.com/trade/itemlist/list_bought_items.htm",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformPDD,
			OrderID:     "DEMO-PDD-20260012",
			ItemIndex:   0,
			Title:       "绿联 Type-C 100W 编织快充数据线 2米 适用MacBook/iPad",
			SKU:         "2米 灰色尼龙编织",
			ShopName:    "绿联数码官方旗舰店",
			Price:       24.90,
			TotalAmount: 49.80,
			Quantity:    2,
			Status:      "已签收",
			OrderTime:   ts(5, 16, 18, 22),
			OrderURL:    "https://mobile.yangkeduo.com/orders.html",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformJD,
			OrderID:     "DEMO-JD-20260013",
			ItemIndex:   0,
			Title:       "米家智能空气炸锅 5.5L 可视窗免翻面 家用大容量无油电炸锅",
			SKU:         "白色 5.5L 可视版",
			ShopName:    "小米京东自营旗舰店",
			Price:       349.00,
			TotalAmount: 349.00,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   ts(6, 8, 10, 5),
			ItemURL:     "https://item.jd.com/100020013.html",
			OrderURL:    "https://order.jd.com/center/list.action",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "DEMO-TB-20260014",
			ItemIndex:   0,
			Title:       "大益普洱茶 7542 经典生茶饼 357g 云南勐海陈香礼盒",
			SKU:         "357g/饼 单饼装",
			ShopName:    "大益茶叶官方旗舰店",
			Price:       288.00,
			TotalAmount: 288.00,
			Quantity:    1,
			Status:      "交易成功",
			OrderTime:   ts(7, 11, 14, 50),
			ItemURL:     "https://detail.tmall.com/item.htm?id=demo1014",
			OrderURL:    "https://buyertrade.taobao.com/trade/itemlist/list_bought_items.htm",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformPDD,
			OrderID:     "DEMO-PDD-20260015",
			ItemIndex:   0,
			Title:       "得力中性笔 0.5mm 速干按动黑色水笔 12支盒装办公签字笔",
			SKU:         "黑色 0.5mm 12支装",
			ShopName:    "得力文具官方旗舰店",
			Price:       15.80,
			TotalAmount: 15.80,
			Quantity:    1,
			Status:      "已签收",
			OrderTime:   ts(8, 3, 9, 40),
			OrderURL:    "https://mobile.yangkeduo.com/orders.html",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformJD,
			OrderID:     "DEMO-JD-20260016",
			ItemIndex:   0,
			Title:       "飞利浦电动牙刷 HX6730 声波震动成人充电式防水牙刷",
			SKU:         "雾霾蓝 标配2刷头",
			ShopName:    "飞利浦个护京东自营旗舰店",
			Price:       259.00,
			TotalAmount: 259.00,
			Quantity:    1,
			Status:      "已完成",
			OrderTime:   ts(9, 12, 20, 15),
			ItemURL:     "https://item.jd.com/100020016.html",
			OrderURL:    "https://order.jd.com/center/list.action",
			IsDemo:      true,
		},
		{
			Platform:    model.PlatformTaobao,
			OrderID:     "DEMO-TB-20260017",
			ItemIndex:   0,
			Title:       "网易严选人体工学椅 小蛮腰 Pro 电脑办公椅 透气网布可躺",
			SKU:         "曜石黑 / 带脚踏",
			ShopName:    "网易严选家居旗舰店",
			Price:       1299.00,
			TotalAmount: 1299.00,
			Quantity:    1,
			Status:      "交易成功",
			OrderTime:   ts(10, 4, 17, 25),
			ItemURL:     "https://detail.tmall.com/item.htm?id=demo1017",
			OrderURL:    "https://buyertrade.taobao.com/trade/itemlist/list_bought_items.htm",
			IsDemo:      true,
		},
	}

	inserted, _, err := s.UpsertOrders(demoItems)
	return inserted, err
}

// ClearDemoData removes all rows marked is_demo=1 from the database.
func (s *Store) ClearDemoData() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.db.Exec(`DELETE FROM orders WHERE is_demo = 1`); err != nil {
		return fmt.Errorf("clear demo data: %w", err)
	}
	s.invalidateStatsCache()
	return nil
}

// DeleteOrder soft-deletes a single order item by setting its deleted_at timestamp.
func (s *Store) DeleteOrder(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	nowStr := time.Now().Format(time.RFC3339)
	if _, err := s.db.Exec(`UPDATE orders SET deleted_at = ? WHERE id = ? AND deleted_at = ''`, nowStr, id); err != nil {
		return fmt.Errorf("delete order %d: %w", id, err)
	}
	s.invalidateStatsCache()
	return nil
}

// RestoreOrder clears deleted_at on a soft-deleted order item.
func (s *Store) RestoreOrder(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.db.Exec(`UPDATE orders SET deleted_at = '' WHERE id = ?`, id); err != nil {
		return fmt.Errorf("restore order %d: %w", id, err)
	}
	s.invalidateStatsCache()
	return nil
}

// MarkOrderReceived marks all active non-closed items of the order containing id as locally
// received/archived (when received=true), or clears the local confirmation and recomputes
// status_category from raw status (when received=false).
func (s *Store) MarkOrderReceived(id int64, received bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var platform, orderID string
	err := s.db.QueryRow(
		`SELECT platform, order_id FROM orders WHERE id = ? AND deleted_at = ''`,
		id,
	).Scan(&platform, &orderID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("order %d not found", id)
	}
	if err != nil {
		return fmt.Errorf("lookup order %d: %w", id, err)
	}

	if received {
		nowStr := time.Now().Format(time.RFC3339)
		if _, err := s.db.Exec(`
			UPDATE orders
			SET user_received_at = ?, status_category = ?
			WHERE platform = ? AND order_id = ? AND deleted_at = '' AND status_category != ?
		`, nowStr, model.StatusCategoryReceived, platform, orderID, model.StatusCategoryClosed); err != nil {
			return fmt.Errorf("mark order %d received: %w", id, err)
		}
		s.invalidateStatsCache()
		return nil
	}

	rows, err := s.db.Query(`
		SELECT id, status, order_time, pickup_code, user_refunded_at, zero_order_kind
		FROM orders
		WHERE platform = ? AND order_id = ? AND deleted_at = ''
	`, platform, orderID)
	if err != nil {
		return fmt.Errorf("query order %d rows for undo received: %w", id, err)
	}
	type rowStatus struct {
		rowID int64
		cat   string
	}
	now := time.Now()
	var toRestore []rowStatus
	for rows.Next() {
		var rowID int64
		var st, oTime, pCode, uRefund, zKind string
		if scanErr := rows.Scan(&rowID, &st, &oTime, &pCode, &uRefund, &zKind); scanErr != nil {
			_ = rows.Close()
			return fmt.Errorf("scan order %d row for undo received: %w", id, scanErr)
		}
		toRestore = append(toRestore, rowStatus{
			rowID: rowID,
			cat:   resolveOrderStatusCategory(st, oTime, pCode, "", uRefund, zKind, now),
		})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate order %d rows for undo received: %w", id, err)
	}
	_ = rows.Close()

	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin undo received tx: %w", err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()
	stmt, err := tx.Prepare(`UPDATE orders SET user_received_at = '', status_category = ? WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("prepare undo received stmt: %w", err)
	}
	defer stmt.Close()
	for _, r := range toRestore {
		if _, err = stmt.Exec(r.cat, r.rowID); err != nil {
			return fmt.Errorf("undo received id=%d: %w", r.rowID, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("commit undo received tx: %w", err)
	}
	s.invalidateStatsCache()
	return nil
}

func isAfterSalesRefundStatus(status string) bool {
	s := strings.TrimSpace(status)
	for _, kw := range []string{"退货退款", "退款成功", "已退款", "仅退款", "极速退款", "已退货"} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// MarkOrderRefunded marks a specific order item as locally returned/refunded (closed),
// preserving its previous status for lossless undo and protecting it from re-sync overwrite.
func (s *Store) MarkOrderRefunded(id int64, refunded bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var platform, orderID, curStatus, prevStatus, orderTime, pickupCode, userReceivedAt, zeroOrderKind string
	err := s.db.QueryRow(`
		SELECT platform, order_id, status, user_refunded_prev_status, order_time, pickup_code, user_received_at, zero_order_kind
		FROM orders
		WHERE id = ? AND deleted_at = ''
	`, id).Scan(&platform, &orderID, &curStatus, &prevStatus, &orderTime, &pickupCode, &userReceivedAt, &zeroOrderKind)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("order %d not found", id)
	}
	if err != nil {
		return fmt.Errorf("lookup order %d: %w", id, err)
	}

	if refunded {
		savedPrev := prevStatus
		if savedPrev == "" {
			savedPrev = curStatus
		}
		nowStr := time.Now().Format(time.RFC3339)
		if _, err := s.db.Exec(`
			UPDATE orders
			SET user_refunded_at = ?,
			    user_refunded_prev_status = ?,
			    status = '退货退款',
			    status_category = ?,
			    pickup_code = '',
			    pickup_station = '',
			    eta_date = ''
			WHERE id = ? AND deleted_at = ''
		`, nowStr, savedPrev, model.StatusCategoryClosed, id); err != nil {
			return fmt.Errorf("mark order %d refunded: %w", id, err)
		}
		// If all priced items of this order are now closed, also close ¥0 sibling gift rows.
		_, _ = s.db.Exec(`
			UPDATE orders
			SET status = '退货退款', status_category = ?
			WHERE platform = ? AND order_id = ? AND deleted_at = ''
			  AND price <= 0 AND status_category != ?
			  AND NOT EXISTS (
			      SELECT 1 FROM orders o2
			      WHERE o2.platform = orders.platform AND o2.order_id = orders.order_id
			        AND o2.deleted_at = '' AND o2.price > 0 AND o2.status_category != ?
			  )
		`, model.StatusCategoryClosed, platform, orderID, model.StatusCategoryClosed, model.StatusCategoryClosed)
		s.invalidateStatsCache()
		return nil
	}

	restoredStatus := strings.TrimSpace(prevStatus)
	if restoredStatus == "" || isAfterSalesRefundStatus(restoredStatus) {
		if platform == model.PlatformJD {
			restoredStatus = "已完成"
		} else {
			restoredStatus = "交易成功"
		}
	}
	restoredCat := resolveOrderStatusCategory(restoredStatus, orderTime, pickupCode, userReceivedAt, "", zeroOrderKind, time.Now())
	if _, err := s.db.Exec(`
		UPDATE orders
		SET user_refunded_at = '',
		    user_refunded_prev_status = '',
		    status = ?,
		    status_category = ?
		WHERE id = ? AND deleted_at = ''
	`, restoredStatus, restoredCat, id); err != nil {
		return fmt.Errorf("undo mark order %d refunded: %w", id, err)
	}
	s.invalidateStatsCache()
	return nil
}

// UpdateOrderLogistics updates pickup code, pickup station, ETA date, and delivery hint
// on active non-closed rows of (platform, orderID). If an unconfirmed locker parcel
// receives an active pickup code and was not locally marked received, it surfaces in shipping/inbox.
func (s *Store) UpdateOrderLogistics(platform, orderID, pickupCode, pickupStation, etaDate, deliveryHint string) (int, error) {
	platform = strings.TrimSpace(platform)
	orderID = strings.TrimSpace(orderID)
	pickupCode = strings.TrimSpace(pickupCode)
	pickupStation = strings.TrimSpace(pickupStation)
	etaDate = strings.TrimSpace(etaDate)
	deliveryHint = model.SanitizeDeliveryHint(deliveryHint)
	if platform == "" || orderID == "" || (pickupCode == "" && pickupStation == "" && etaDate == "" && deliveryHint == "") {
		return 0, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := s.db.Exec(`
		UPDATE orders
		SET pickup_code = CASE WHEN ? != '' THEN ? ELSE pickup_code END,
		    pickup_station = CASE WHEN ? != '' THEN ? ELSE pickup_station END,
		    eta_date = CASE WHEN ? != '' THEN ? ELSE eta_date END,
		    delivery_hint = CASE WHEN ? != '' THEN ? ELSE delivery_hint END,
		    status_category = CASE
		        WHEN ? != '' AND user_received_at = '' AND status LIKE '%待确认收货%' AND status_category != ?
		        THEN ?
		        ELSE status_category
		    END
		WHERE platform = ? AND order_id = ? AND deleted_at = '' AND status_category != ?
	`,
		pickupCode, pickupCode,
		pickupStation, pickupStation,
		etaDate, etaDate,
		deliveryHint, deliveryHint,
		pickupCode, model.StatusCategoryClosed, model.StatusCategoryShipping,
		platform, orderID, model.StatusCategoryClosed,
	)
	if err != nil {
		return 0, fmt.Errorf("update order logistics %s/%s: %w", platform, orderID, err)
	}
	affected, _ := res.RowsAffected()
	if affected > 0 {
		s.invalidateStatsCache()
	}
	return int(affected), nil
}

// SetAddressAlias sets or updates a user-friendly alias for an address fingerprint
// or an entire alias group ("alias:<oldAlias>").
func (s *Store) SetAddressAlias(fp, alias string) error {
	fp = strings.TrimSpace(fp)
	if fp == "" {
		return errors.New("address fingerprint must not be empty")
	}
	alias = strings.TrimSpace(alias)

	s.mu.Lock()
	defer s.mu.Unlock()

	nowStr := time.Now().Format(time.RFC3339)

	if strings.HasPrefix(fp, "alias:") {
		oldAlias := strings.TrimSpace(strings.TrimPrefix(fp, "alias:"))
		if oldAlias == "" {
			return errors.New("alias group name must not be empty")
		}
		if alias == "" {
			if _, err := s.db.Exec(`DELETE FROM address_aliases WHERE alias = ?`, oldAlias); err != nil {
				return fmt.Errorf("clear address alias group %q: %w", oldAlias, err)
			}
		} else {
			if _, err := s.db.Exec(
				`UPDATE address_aliases SET alias = ?, updated_at = ? WHERE alias = ?`,
				alias, nowStr, oldAlias,
			); err != nil {
				return fmt.Errorf("rename address alias group %q: %w", oldAlias, err)
			}
		}
		s.invalidateStatsCache()
		return nil
	}

	var region, recipient string
	_ = s.db.QueryRow(
		`SELECT address_region, address_recipient FROM orders WHERE address_fp = ? AND deleted_at = '' LIMIT 1`,
		fp,
	).Scan(&region, &recipient)

	_, err := s.db.Exec(`
		INSERT INTO address_aliases (fp, alias, region, recipient, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(fp) DO UPDATE SET
			alias = excluded.alias,
			region = CASE WHEN excluded.region != '' THEN excluded.region ELSE address_aliases.region END,
			recipient = CASE WHEN excluded.recipient != '' THEN excluded.recipient ELSE address_aliases.recipient END,
			updated_at = excluded.updated_at
	`, fp, alias, region, recipient, nowStr)
	if err != nil {
		return fmt.Errorf("set address alias for %s: %w", fp, err)
	}
	s.invalidateStatsCache()
	return nil
}

// GetAddressGroups returns all address groups across non-deleted orders, ordered by ItemCount DESC.
func (s *Store) GetAddressGroups() ([]model.AddressGroup, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	fromClause, whereSQL, args := buildFilterWhere(model.SearchFilter{}, false)
	return s.queryAddressGroupsLocked(fromClause, whereSQL, args)
}

// globalAddressLabelsLocked computes deterministic display labels (including global #1/#2
// disambiguation for unaliased fingerprints sharing the same coarse region/recipient)
// across all active orders so labels never swap across filter changes and match SearchOrders.
func (s *Store) globalAddressLabelsLocked() (map[string]string, error) {
	s.cacheMu.RLock()
	if s.addrLabelsCache != nil {
		cached := make(map[string]string, len(s.addrLabelsCache))
		for k, v := range s.addrLabelsCache {
			cached[k] = v
		}
		s.cacheMu.RUnlock()
		return cached, nil
	}
	s.cacheMu.RUnlock()

	rows, err := s.db.Query(`
		SELECT o.address_fp,
		       COALESCE(MAX(aa.alias), '') AS alias,
		       COALESCE(NULLIF(MAX(o.address_region), ''), MAX(aa.region), '') AS region,
		       COALESCE(NULLIF(MAX(o.address_recipient), ''), MAX(aa.recipient), '') AS recipient,
		       COUNT(*) AS item_count,
		       COUNT(DISTINCT o.platform || '|' || o.order_id) AS order_count
		FROM orders o
		LEFT JOIN address_aliases aa ON aa.fp = o.address_fp
		WHERE o.deleted_at = '' AND o.address_fp != ''
		GROUP BY o.address_fp
		ORDER BY item_count DESC, order_count DESC, o.address_fp ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("query global address labels: %w", err)
	}
	defer rows.Close()

	type addrRow struct {
		fp    string
		alias string
		label string
	}
	var list []addrRow
	for rows.Next() {
		var (
			fp, alias, region, recipient string
			itemCnt, orderCnt            int
		)
		if err := rows.Scan(&fp, &alias, &region, &recipient, &itemCnt, &orderCnt); err != nil {
			return nil, fmt.Errorf("scan global address label: %w", err)
		}
		list = append(list, addrRow{
			fp:    fp,
			alias: alias,
			label: formatAddressLabel(alias, region, recipient),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate global address labels: %w", err)
	}

	labelCounts := make(map[string]int, len(list))
	for _, item := range list {
		if item.alias == "" && item.label != "" {
			labelCounts[item.label]++
		}
	}

	seenIdx := make(map[string]int, len(list))
	result := make(map[string]string, len(list))
	for _, item := range list {
		lbl := item.label
		if item.alias == "" && labelCounts[lbl] > 1 {
			seenIdx[lbl]++
			lbl = fmt.Sprintf("%s #%d", lbl, seenIdx[lbl])
		}
		result[item.fp] = lbl
	}

	cachedCopy := make(map[string]string, len(result))
	for k, v := range result {
		cachedCopy[k] = v
	}
	s.cacheMu.Lock()
	s.addrLabelsCache = cachedCopy
	s.cacheMu.Unlock()

	return result, nil
}

func (s *Store) queryAddressGroupsLocked(fromClause, whereSQL string, args []any) ([]model.AddressGroup, error) {
	addrWhere := whereSQL
	if addrWhere == "" {
		addrWhere = " WHERE o.address_fp != ''"
	} else {
		addrWhere += " AND o.address_fp != ''"
	}

	globalLabels, err := s.globalAddressLabelsLocked()
	if err != nil {
		return nil, err
	}

	query := `
		SELECT CASE WHEN COALESCE(aa.alias, '') != '' THEN 'alias:' || aa.alias ELSE o.address_fp END AS group_key,
		       COALESCE(MAX(CASE WHEN COALESCE(aa.alias, '') != '' THEN aa.alias ELSE '' END), '') AS alias,
		       COALESCE(NULLIF(MAX(o.address_region), ''), MAX(aa.region), '') AS region,
		       COALESCE(NULLIF(MAX(o.address_recipient), ''), MAX(aa.recipient), '') AS recipient,
		       COALESCE(GROUP_CONCAT(DISTINCT o.address_fp), '') AS member_fps,
		       COUNT(*) AS item_count,
		       COUNT(DISTINCT o.platform || '|' || o.order_id) AS order_count
		` + fromClause + ` LEFT JOIN address_aliases aa ON aa.fp = o.address_fp ` + addrWhere + `
		GROUP BY group_key
		ORDER BY item_count DESC, order_count DESC, group_key ASC
	`

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("query address groups: %w", err)
	}
	defer rows.Close()

	groups := make([]model.AddressGroup, 0)
	for rows.Next() {
		var (
			g         model.AddressGroup
			groupKey  string
			memberFPs string
		)
		if err := rows.Scan(&groupKey, &g.Alias, &g.Region, &g.Recipient, &memberFPs, &g.ItemCount, &g.OrderCount); err != nil {
			return nil, fmt.Errorf("scan address group: %w", err)
		}

		fpSet := make(map[string]struct{})
		for _, part := range strings.Split(memberFPs, ",") {
			p := strings.TrimSpace(part)
			if p != "" {
				fpSet[p] = struct{}{}
			}
		}
		if len(fpSet) > 0 {
			fps := make([]string, 0, len(fpSet))
			for p := range fpSet {
				fps = append(fps, p)
			}
			sort.Strings(fps)
			g.FPs = fps
		}

		g.GroupKey = groupKey
		if g.Alias != "" {
			g.FP = "alias:" + g.Alias
			g.GroupKey = g.FP
			g.Label = g.Alias
		} else {
			g.FP = groupKey
			if lbl, ok := globalLabels[g.FP]; ok && lbl != "" {
				g.Label = lbl
			} else {
				g.Label = formatAddressLabel("", g.Region, g.Recipient)
			}
		}
		groups = append(groups, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate address groups: %w", err)
	}
	return groups, nil
}

func formatAddressLabel(alias, region, recipient string) string {
	if alias != "" {
		return alias
	}
	if region != "" && recipient != "" {
		return region + " · " + recipient
	}
	if region != "" {
		return region
	}
	return recipient
}

func hasFacetFilter(filter model.SearchFilter) bool {
	p := strings.TrimSpace(filter.Platform)
	sc := strings.TrimSpace(filter.StatusCategory)
	afp := strings.TrimSpace(filter.AddressFP)
	return (p != "" && p != "all") ||
		(sc != "" && sc != "all") ||
		(afp != "" && afp != "all") ||
		strings.TrimSpace(filter.StartDate) != "" ||
		strings.TrimSpace(filter.EndDate) != ""
}

func isUnfilteredSearch(filter model.SearchFilter) bool {
	return strings.TrimSpace(filter.Query) == "" && !hasFacetFilter(filter)
}

func (s *Store) getCachedStats() (model.DashboardStats, bool) {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	if !s.statsCacheValid || s.statsCache == nil {
		return model.DashboardStats{}, false
	}
	return cloneDashboardStats(*s.statsCache), true
}

func (s *Store) setCachedStats(stats model.DashboardStats) {
	cloned := cloneDashboardStats(stats)
	s.cacheMu.Lock()
	s.statsCache = &cloned
	s.statsCacheValid = true
	s.cacheMu.Unlock()
}

func (s *Store) getCachedFilteredStats(key model.SearchFilter) (model.DashboardStats, bool) {
	s.cacheMu.RLock()
	defer s.cacheMu.RUnlock()
	if s.filteredStatsCache == nil {
		return model.DashboardStats{}, false
	}
	st, ok := s.filteredStatsCache[key]
	if !ok {
		return model.DashboardStats{}, false
	}
	return cloneDashboardStats(st), true
}

func (s *Store) setCachedFilteredStats(key model.SearchFilter, stats model.DashboardStats) {
	cloned := cloneDashboardStats(stats)
	s.cacheMu.Lock()
	if s.filteredStatsCache == nil || len(s.filteredStatsCache) >= 16 {
		s.filteredStatsCache = make(map[model.SearchFilter]model.DashboardStats, 16)
	}
	s.filteredStatsCache[key] = cloned
	s.cacheMu.Unlock()
}

func (s *Store) invalidateStatsCache() {
	s.cacheMu.Lock()
	s.statsCacheValid = false
	s.statsCache = nil
	s.addrLabelsCache = nil
	s.filteredStatsCache = nil
	s.cacheMu.Unlock()
}

func cloneDashboardStats(src model.DashboardStats) model.DashboardStats {
	dst := src
	if src.Platforms != nil {
		dst.Platforms = append([]model.PlatformStat(nil), src.Platforms...)
	}
	if src.PlatformCounts != nil {
		dst.PlatformCounts = make(map[string]int, len(src.PlatformCounts))
		for k, v := range src.PlatformCounts {
			dst.PlatformCounts[k] = v
		}
	}
	if src.Monthly != nil {
		dst.Monthly = append([]model.MonthlyStat(nil), src.Monthly...)
	}
	if src.Addresses != nil {
		dst.Addresses = make([]model.AddressGroup, len(src.Addresses))
		for i, g := range src.Addresses {
			if g.FPs != nil {
				g.FPs = append([]string(nil), g.FPs...)
			}
			dst.Addresses[i] = g
		}
	}
	if src.StatusCounts != nil {
		dst.StatusCounts = make(map[string]int, len(src.StatusCounts))
		for k, v := range src.StatusCounts {
			dst.StatusCounts[k] = v
		}
	}
	return dst
}

func buildFTSQuery(tokens []string) string {
	quoted := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		escaped := strings.ReplaceAll(tok, `"`, `""`)
		quoted = append(quoted, `"`+escaped+`"`)
	}
	return strings.Join(quoted, " ")
}

func escapeLike(s string) string {
	replacer := strings.NewReplacer(
		`\`, `\\`,
		`%`, `\%`,
		`_`, `\_`,
	)
	return replacer.Replace(s)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func dirHasFiles(baseDir, sub string) bool {
	if strings.TrimSpace(baseDir) == "" {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(baseDir, sub))
	if err != nil {
		return false
	}
	return len(entries) > 0
}
