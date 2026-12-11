package model

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Supported e-commerce platform identifiers.
const (
	PlatformTaobao = "taobao"
	PlatformJD     = "jd"
	PlatformPDD    = "pdd"
)

// Unified order status categories across platforms.
const (
	StatusCategoryInbox     = "inbox"      // 待收包裹（在路上 + 已到站 + 待发货/待付）
	StatusCategoryActive    = "active"     // 有效订单（排除已退/取消）
	StatusCategoryReceived  = "received"   // 已收到 / 已完成
	StatusCategoryShipping  = "shipping"   // 在路上 / 待收货 / 待自提（含已到站）
	StatusCategoryArrived   = "arrived"    // 已到站 / 已送达 / 待取件（有取件码或已送达家门口/自提点）
	StatusCategoryInTransit = "in_transit" // 仅在路上（未到站）
	StatusCategoryPending   = "pending"    // 待发货 / 待付款 / 拼单中
	StatusCategoryClosed    = "closed"     // 已结束 / 退款 / 取消
)

// ClassifyStatus maps raw platform status text into one of the unified status categories.
// Rejected/cancelled refunds, partial refunds, and active exchanges/disputes are handled
// explicitly before full-order closed/refund keywords so active spend is never wrongly zeroed.
func ClassifyStatus(status string) string {
	s := strings.TrimSpace(status)
	if s == "" {
		return ""
	}
	// 1. Rejected/cancelled refunds, partial refunds, and completed exchanges stay received.
	for _, kw := range []string{
		"退款关闭", "退款取消", "退款失败", "撤销退款", "售后关闭",
		"部分退款",
		"换货成功",
	} {
		if strings.Contains(s, kw) {
			return StatusCategoryReceived
		}
	}
	// 2. Active exchanges & open disputes are in-progress (shipping), NOT closed.
	for _, kw := range []string{
		"待用户寄回换货商品", "换货中", "换货待发货", "换货待收货",
		"待用户处理售后申请", "售后处理中", "退款申请中", "维权中",
	} {
		if strings.Contains(s, kw) {
			return StatusCategoryShipping
		}
	}
	// 3. Full-order refunds, cancellations, and closed/failed states.
	for _, kw := range []string{
		"退货退款", "退款成功", "极速退款", "已退款", "仅退款",
		"拼单失败", "未成团", "交易失败", "交易关闭", "已取消",
		"已关闭", "订单关闭", "已作废", "已过期", "拒收",
		"退款", "退货", "取消", "关闭", "撤单",
	} {
		if strings.Contains(s, kw) {
			return StatusCategoryClosed
		}
	}
	// 4. Signed-for check BEFORE "待确认收货" so "已签收，待确认收货" stays received.
	if strings.Contains(s, "已签收") {
		return StatusCategoryReceived
	}
	// 5. In-transit / awaiting delivery / pickup.
	for _, kw := range []string{
		"待收货", "等待收货", "等待买家确认收货", "待确认收货",
		"卖家已发货", "卖家部分发货", "部分发货", "已发货", "已发出",
		"已揽件", "待揽收", "揽收", "运输中",
		"派送中", "派送", "配送", "派件中", "派件", "清关中",
		"上门自提", "待自提", "自提", "待取件",
	} {
		if strings.Contains(s, kw) {
			return StatusCategoryShipping
		}
	}
	// 6. Unpaid, awaiting shipment, group-buy pending, presale.
	for _, kw := range []string{
		"待付款", "等待付款", "等待买家付款", "待买家付款", "未付款", "未支付", "待支付", "等待支付",
		"待发货", "等待发货", "等待卖家发货", "待卖家发货", "等待商家发货", "未发货",
		"待出库", "备货中", "出库中", "配货",
		"待分享", "待成团", "待拼单", "拼单中", "拼单成功",
		"已支付", "已付款", "预售",
	} {
		if strings.Contains(s, kw) {
			return StatusCategoryPending
		}
	}
	// 7. Completed / received (including completed repair/service orders).
	for _, kw := range []string{
		"已签收", "已收货", "交易成功", "交易完成", "已完成",
		"已提货", "待评价", "已评价", "拼过", "换货成功", "售后维修",
		"电子券码已使用", "已使用", "已核销",
		"成功", "完成", "签收",
	} {
		if strings.Contains(s, kw) {
			return StatusCategoryReceived
		}
	}
	return ""
}

// IsUnconfirmedDeliveryStatus reports whether raw platform status represents a
// courier-signed or JD auto-completed delivery that has not been explicitly
// confirmed by the buyer (unlike "交易成功", "已评价", or virtual voucher statuses).
func IsUnconfirmedDeliveryStatus(status string) bool {
	s := strings.TrimSpace(status)
	switch s {
	case "已完成", "已签收", "已签收，待确认收货", "已签收,待确认收货", "已收货":
		return true
	}
	return strings.Contains(s, "已签收") && strings.Contains(s, "待确认收货")
}

// IsWithinRecentDays reports whether orderTime (YYYY-MM-DD...) falls within the
// last `days` calendar days inclusive of today (matching the UI's "近7天" preset:
// for days=7 on 2026-12-09, 2026-12-03 through 2026-12-09).
func IsWithinRecentDays(orderTime string, days int, now time.Time) bool {
	s := strings.TrimSpace(orderTime)
	if len(s) < 10 || days <= 0 {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -(days - 1))
	return s[:10] >= cutoff.Format("2006-01-02")
}

// OrderItem represents a single line item within an order.
type OrderItem struct {
	ID          int64   `json:"id"`
	Platform    string  `json:"platform"`
	OrderID     string  `json:"orderId"`
	ItemIndex   int     `json:"itemIndex"`
	Title       string  `json:"title"`
	SKU         string  `json:"sku"`
	ShopName    string  `json:"shopName"`
	Price       float64 `json:"price"`
	TotalAmount float64 `json:"totalAmount"`
	Quantity       int     `json:"quantity"`
	Status         string  `json:"status"`
	StatusCategory string  `json:"statusCategory"`
	OrderTime        string  `json:"orderTime"`
	ImageURL         string  `json:"imageUrl"`
	ItemURL          string  `json:"itemUrl"`
	OrderURL         string  `json:"orderUrl"`
	AddressFP        string  `json:"addressFp"`
	AddressRegion    string  `json:"addressRegion"`
	AddressRecipient string  `json:"addressRecipient"`
	AddressLabel        string   `json:"addressLabel"`
	OrderItemCount      int      `json:"orderItemCount"`
	OrderHasPricedItems bool     `json:"orderHasPricedItems"`
	GiftTitles          []string `json:"giftTitles,omitempty"`
	ExchangeNotes       []string `json:"exchangeNotes,omitempty"`
	ZeroOrderKind       string   `json:"zeroOrderKind,omitempty"`
	OriginOrderID       string   `json:"originOrderId,omitempty"`
	UserReceived        bool     `json:"userReceived"`
	UserReceivedAt      string   `json:"userReceivedAt,omitempty"`
	UserRefunded        bool     `json:"userRefunded"`
	UserRefundedAt      string   `json:"userRefundedAt,omitempty"`
	DeliveryHint        string   `json:"deliveryHint,omitempty"`
	PickupCode          string   `json:"pickupCode,omitempty"`
	PickupStation       string   `json:"pickupStation,omitempty"`
	ETADate             string   `json:"etaDate,omitempty"`
	IsDemo              bool     `json:"isDemo"`
	SyncedAt            string   `json:"syncedAt"`
}

// SearchFilter specifies query parameters for searching orders.
type SearchFilter struct {
	Query          string `json:"query"`
	Platform       string `json:"platform"`
	StatusCategory string `json:"statusCategory"`
	AddressFP      string `json:"addressFp"`
	StartDate      string `json:"startDate"`
	EndDate        string `json:"endDate"`
	SortBy         string `json:"sortBy"`
	Limit          int    `json:"limit"`
	Offset         int    `json:"offset"`
	SkipStats      bool   `json:"skipStats,omitempty"`
}

// SearchResult holds paginated order search results, query latency, and live filtered stats.
type SearchResult struct {
	Items        []OrderItem     `json:"items"`
	Total        int             `json:"total"`
	RelaxedTotal int             `json:"relaxedTotal"`
	QueryMs      float64         `json:"queryMs"`
	Stats        *DashboardStats `json:"stats,omitempty"`
}

// PlatformStat aggregates order counts and spend for a single platform.
type PlatformStat struct {
	Platform        string  `json:"platform"`
	OrderCount      int     `json:"orderCount"`
	ItemCount       int     `json:"itemCount"`
	TotalAmount     float64 `json:"totalAmount"`
	EffectiveAmount float64 `json:"effectiveAmount"`
}

// MonthlyStat aggregates order counts and spend for a single month (YYYY-MM).
type MonthlyStat struct {
	Month           string  `json:"month"`
	OrderCount      int     `json:"orderCount"`
	TotalAmount     float64 `json:"totalAmount"`
	EffectiveAmount float64 `json:"effectiveAmount"`
}

// AddressGroup summarizes orders grouped by a normalized shipping address fingerprint
// or a shared user-defined alias.
type AddressGroup struct {
	FP         string   `json:"fp"`
	GroupKey   string   `json:"groupKey"`
	FPs        []string `json:"fps,omitempty"`
	Alias      string   `json:"alias"`
	Region     string   `json:"region"`
	Recipient  string   `json:"recipient"`
	Label      string   `json:"label"`
	ItemCount  int      `json:"itemCount"`
	OrderCount int      `json:"orderCount"`
}

// DashboardStats summarizes overall order statistics for the dashboard.
type DashboardStats struct {
	TotalOrders       int            `json:"totalOrders"`
	TotalItems        int            `json:"totalItems"`
	TotalAmount       float64        `json:"totalAmount"`
	EffectiveAmount   float64        `json:"effectiveAmount"`
	ClosedAmount      float64        `json:"closedAmount"`
	HasDemoData       bool           `json:"hasDemoData"`
	Platforms         []PlatformStat `json:"platforms"`
	PlatformCounts    map[string]int `json:"platformCounts"`
	Monthly           []MonthlyStat  `json:"monthly"`
	StatusCounts      map[string]int `json:"statusCounts"`
	Addresses         []AddressGroup `json:"addresses"`
	UnaddressedItems  int            `json:"unaddressedItems"`
	UnaddressedOrders int            `json:"unaddressedOrders"`
}

// AccountStatus describes the login and sync state of a platform account.
type AccountStatus struct {
	Platform    string `json:"platform"`
	HasProfile  bool   `json:"hasProfile"`
	LastSyncAt  string `json:"lastSyncAt"`
	LastStatus  string `json:"lastStatus"`
	LastMessage string `json:"lastMessage"`
	OrderCount  int    `json:"orderCount"`
}

// SyncOptions configures how platform order syncing behaves.
type SyncOptions struct {
	Incremental bool `json:"incremental"`
	MaxPages    int  `json:"maxPages"`
	Headless    bool `json:"headless"`
}

// SyncProgressEvent is emitted to the frontend during order synchronization.
type SyncProgressEvent struct {
	Platform string `json:"platform"`
	Stage    string `json:"stage"`
	Message  string `json:"message"`
	Page     int    `json:"page"`
	Fetched  int    `json:"fetched"`
	Inserted int    `json:"inserted"`
	Updated  int    `json:"updated"`
	Done     bool   `json:"done"`
	Error    string `json:"error"`
}

// SystemInfo reports local runtime paths and cache usage.
type SystemInfo struct {
	ChromeFound bool   `json:"chromeFound"`
	ChromePath  string `json:"chromePath"`
	DBPath      string `json:"dbPath"`
	CacheBytes  int64  `json:"cacheBytes"`
}

// MobileServerInfo describes the status and access URL of the LAN mobile server.
type MobileServerInfo struct {
	Running bool   `json:"running"`
	URL     string `json:"url"`
	Token   string `json:"token"`
}

var (
	reTownSubdistrictPrefix = regexp.MustCompile(`^[\p{Han}]{1,8}?(?:街道办事处|街道|镇|乡|苏木)`)
	reDeliveryPhone         = regexp.MustCompile(`(?:\+?86[-\s]?)?1[3-9]\d[\d\*\-]{7,9}\d|\b(?:400|800)[-\s]?\d{3}[-\s]?\d{4}\b|\b0\d{2,3}[-\s]\d{7,8}\b`)
	reDeliveryEmptyParens   = regexp.MustCompile(`[（(【\[]\s*[:：\-·,，]?\s*[）)】\]]`)

	provinceSuffixes = []string{
		"壮族自治区",
		"回族自治区",
		"维吾尔自治区",
		"特别行政区",
		"自治区",
		"省",
		"市",
	}
	citySuffixes = []string{
		"自治州",
		"地区",
		"盟",
		"市",
	}
	municipalitySet = map[string]bool{
		"北京": true,
		"上海": true,
		"天津": true,
		"重庆": true,
	}
	provinceDisplayMap = map[string]string{
		"北京":  "北京市",
		"上海":  "上海市",
		"天津":  "天津市",
		"重庆":  "重庆市",
		"河北":  "河北省",
		"山西":  "山西省",
		"辽宁":  "辽宁省",
		"吉林":  "吉林省",
		"黑龙江": "黑龙江省",
		"江苏":  "江苏省",
		"浙江":  "浙江省",
		"安徽":  "安徽省",
		"福建":  "福建省",
		"江西":  "江西省",
		"山东":  "山东省",
		"河南":  "河南省",
		"湖北":  "湖北省",
		"湖南":  "湖南省",
		"广东":  "广东省",
		"海南":  "海南省",
		"四川":  "四川省",
		"贵州":  "贵州省",
		"云南":  "云南省",
		"陕西":  "陕西省",
		"甘肃":  "甘肃省",
		"青海":  "青海省",
		"台湾":  "台湾省",
		"内蒙古": "内蒙古自治区",
		"广西":  "广西壮族自治区",
		"西藏":  "西藏自治区",
		"宁夏":  "宁夏回族自治区",
		"新疆":  "新疆维吾尔自治区",
		"香港":  "香港特别行政区",
		"澳门":  "澳门特别行政区",
	}
)

func normalizeFullwidth(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == 0x3000:
			b.WriteByte(' ')
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func normalizeAddrPart(s string) string {
	s = normalizeFullwidth(s)
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func cleanRegionPart(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(normalizeFullwidth(s))), " ")
}

func cleanAdminDivision(s string) string {
	s = cleanRegionPart(s)
	if s == "" {
		return ""
	}
	hasHan := false
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			hasHan = true
			break
		}
	}
	if !hasHan {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func canonicalizeProvince(province string) string {
	p := normalizeAddrPart(province)
	if p == "" {
		return ""
	}
	for _, suf := range provinceSuffixes {
		if strings.HasSuffix(p, suf) {
			trimmed := strings.TrimSuffix(p, suf)
			if trimmed != "" {
				return trimmed
			}
		}
	}
	return p
}

func canonicalizeCity(canonProv, city string) string {
	c := normalizeAddrPart(city)
	if municipalitySet[canonProv] {
		if c == "" || c == "市辖区" || c == "县" || c == "直辖县" || c == canonProv || c == canonProv+"市" {
			return canonProv
		}
	}
	if c == "" {
		return ""
	}
	for _, suf := range citySuffixes {
		if strings.HasSuffix(c, suf) {
			trimmed := strings.TrimSuffix(c, suf)
			if trimmed != "" {
				return trimmed
			}
		}
	}
	return c
}

func formatDisplayProvince(canonProv, rawProv string) string {
	if canonProv == "" {
		return ""
	}
	if disp, ok := provinceDisplayMap[canonProv]; ok {
		return disp
	}
	return cleanAdminDivision(rawProv)
}

func formatDisplayCity(canonProv, canonCity, rawCity string) string {
	if canonCity == "" {
		return ""
	}
	if municipalitySet[canonProv] && canonCity == canonProv {
		return ""
	}
	cleaned := cleanAdminDivision(rawCity)
	if cleaned == "" {
		cleaned = canonCity
	}
	for _, suf := range []string{"自治州", "地区", "盟", "市", "区", "县", "旗"} {
		if strings.HasSuffix(cleaned, suf) {
			return cleaned
		}
	}
	// Bare Chinese city name (e.g. "深圳") -> standard display "深圳市".
	allHan := true
	runeCnt := 0
	for _, r := range cleaned {
		runeCnt++
		if !unicode.Is(unicode.Han, r) {
			allHan = false
			break
		}
	}
	if allHan && runeCnt >= 2 {
		return cleaned + "市"
	}
	return cleaned
}

func trimAddrSeparators(s string) string {
	return strings.TrimLeftFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || r == '·' || r == '•' || r == '-' || r == ',' || r == '，' || r == '/' || r == '\\'
	})
}

func stripPrefixWithSuffixes(s, base string, suffixes []string) string {
	if s == "" || base == "" {
		return s
	}
	// Strip leading whitespace/punct first, then match base (tolerant of internal spaces in s).
	s = trimAddrSeparators(s)
	if !strings.HasPrefix(s, base) {
		// Handle internal spaces inside prefix (e.g. "上海 市 浦东新区 ...").
		compactRunes := []rune(base)
		sRunes := []rune(s)
		i, j := 0, 0
		for i < len(compactRunes) && j < len(sRunes) {
			if unicode.IsSpace(sRunes[j]) || sRunes[j] == '·' || sRunes[j] == '-' {
				j++
				continue
			}
			if unicode.ToLower(sRunes[j]) != unicode.ToLower(compactRunes[i]) {
				return s
			}
			i++
			j++
		}
		if i < len(compactRunes) {
			return s
		}
		rest := trimAddrSeparators(string(sRunes[j:]))
		for _, suf := range suffixes {
			if strings.HasPrefix(rest, suf) {
				rest = strings.TrimPrefix(rest, suf)
				break
			}
		}
		return trimAddrSeparators(rest)
	}
	rest := trimAddrSeparators(strings.TrimPrefix(s, base))
	for _, suf := range suffixes {
		if strings.HasPrefix(rest, suf) {
			rest = strings.TrimPrefix(rest, suf)
			break
		}
	}
	return trimAddrSeparators(rest)
}

func stripDetailAddressPrefix(canonProv, canonCity, canonDist, detailAddr string) string {
	s := cleanRegionPart(detailAddr)
	if s == "" {
		return ""
	}
	s = trimAddrSeparators(s)

	// 1. Strip leading province (up to twice to handle repeated municipality names like "上海市上海市...").
	if canonProv != "" {
		s = stripPrefixWithSuffixes(s, canonProv, provinceSuffixes)
		if municipalitySet[canonProv] {
			s = stripPrefixWithSuffixes(s, canonProv, provinceSuffixes)
			s = stripPrefixWithSuffixes(s, "市辖区", nil)
		}
	}

	// 2. Strip leading city (with optional 市/地区/自治州/盟 suffix).
	if canonCity != "" && canonCity != canonProv {
		s = stripPrefixWithSuffixes(s, canonCity, citySuffixes)
	}

	// 3. Strip leading district (exact or base + optional 区/县/旗/市).
	if canonDist != "" {
		before := s
		s = stripPrefixWithSuffixes(s, canonDist, nil)
		if s == before {
			for _, suf := range []string{"新区", "区", "县", "旗", "市"} {
				if strings.HasSuffix(canonDist, suf) {
					base := strings.TrimSuffix(canonDist, suf)
					if len([]rune(base)) >= 2 {
						s = stripPrefixWithSuffixes(s, base, []string{"新区", "区", "县", "旗", "市"})
						break
					}
				}
			}
		}
	}

	// 4. Strip leading town/subdistrict (e.g. "三林镇", "秣陵街道", "XX街道办事处") when remainder is non-empty.
	if loc := reTownSubdistrictPrefix.FindStringIndex(s); loc != nil && loc[0] == 0 {
		rest := trimAddrSeparators(s[loc[1]:])
		if rest != "" {
			s = rest
		}
	}

	return trimAddrSeparators(s)
}

func firstRecipientRune(recipient string) string {
	nr := normalizeAddrPart(recipient)
	if nr == "" {
		return ""
	}
	runes := []rune(nr)
	return string(runes[0])
}

func maskRecipientName(s string) string {
	cleaned := cleanRegionPart(s)
	if cleaned == "" {
		return ""
	}
	runes := []rune(cleaned)
	return string(runes[0]) + "*"
}

func sanitizeAddressHint(province, city, district, detailAddr string) string {
	canonProv := canonicalizeProvince(province)
	canonCity := canonicalizeCity(canonProv, city)
	canonDist := normalizeAddrPart(district)
	s := stripDetailAddressPrefix(canonProv, canonCity, canonDist, detailAddr)
	if s == "" {
		return ""
	}

	// Keep only the leading road/community/campus words before any digits, '*', or building/unit markers.
	var b strings.Builder
	count := 0
	for _, r := range s {
		if unicode.IsDigit(r) || r == '*' {
			break
		}
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			if count > 0 {
				break
			}
			continue
		}
		// Stop before standalone building/room unit suffixes once we have a short hint.
		if count >= 2 && strings.ContainsRune("号栋楼室单元层座弄排幢", r) {
			break
		}
		b.WriteRune(r)
		count++
		if count >= 8 {
			break
		}
	}
	return b.String()
}

// ComputeAddressFingerprint canonicalizes address components and recipient info across
// platforms (stripping province/city administrative suffixes, collapsing municipality
// city variations, stripping redundant region and town/subdistrict prefixes from detailAddr,
// normalizing fullwidth characters, and excluding raw/masked phone from the hash).
// It returns a 12-char lowercase hex SHA-256 fingerprint, a clean privacy-safe coarse region
// label, and a masked recipient.
func ComputeAddressFingerprint(province, city, district, detailAddr, recipient, maskedPhone string) (fp, region, maskedRecipient string) {
	canonProv := canonicalizeProvince(province)
	canonCity := canonicalizeCity(canonProv, city)
	canonDist := normalizeAddrPart(district)
	strippedDetail := stripDetailAddressPrefix(canonProv, canonCity, canonDist, detailAddr)
	canonDetail := normalizeAddrPart(strippedDetail)
	firstRec := firstRecipientRune(recipient)

	if canonProv == "" && canonCity == "" && canonDist == "" && canonDetail == "" && firstRec == "" {
		return "", "", ""
	}

	raw := strings.Join([]string{canonProv, canonCity, canonDist, canonDetail, firstRec}, "|")
	sum := sha256.Sum256([]byte(raw))
	fp = hex.EncodeToString(sum[:])[:12]

	dispProv := formatDisplayProvince(canonProv, province)
	dispCity := formatDisplayCity(canonProv, canonCity, city)
	dispDist := cleanAdminDivision(district)

	var parts []string
	if dispProv != "" {
		parts = append(parts, dispProv)
	}
	if dispCity != "" {
		if len(parts) == 0 || dispCity != parts[len(parts)-1] {
			parts = append(parts, dispCity)
		}
	}
	if dispDist != "" {
		if len(parts) == 0 || dispDist != parts[len(parts)-1] {
			parts = append(parts, dispDist)
		}
	}
	if hint := sanitizeAddressHint(province, city, district, detailAddr); hint != "" {
		parts = append(parts, hint)
	}
	region = strings.Join(parts, " · ")
	maskedRecipient = maskRecipientName(recipient)
	return fp, region, maskedRecipient
}

// ComputePlatformAddressIDFingerprint derives a deterministic 12-char SHA-256 fingerprint
// and safe fallback label from a platform-specific address_id when full text is unavailable.
func ComputePlatformAddressIDFingerprint(platform, addressID string) (fp, region string) {
	id := strings.TrimSpace(addressID)
	if id == "" {
		return "", ""
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(platform) + ":addr:" + id))
	fp = hex.EncodeToString(sum[:])[:12]

	tail := id
	if len(tail) > 4 {
		tail = tail[len(tail)-4:]
	}
	prefix := "收货地址"
	if platform == PlatformPDD {
		prefix = "拼多多地址"
	} else if platform == PlatformJD {
		prefix = "京东地址"
	} else if platform == PlatformTaobao {
		prefix = "淘宝地址"
	}
	return fp, prefix + " #" + tail
}

// SanitizeDeliveryHint cleans logistics/arrival text for display by stripping phone numbers
// (mobile, masked, 400/landline), turning raw courier sign-off boilerplate into concise
// location hints, collapsing whitespace, and truncating cleanly to <= 32 runes.
func SanitizeDeliveryHint(raw string) string {
	s := strings.TrimSpace(normalizeFullwidth(raw))
	if s == "" {
		return ""
	}
	// Replace verbose courier boilerplate (e.g. "您的快件已由【未收到联】收取,如遇问题请联系快递员…")
	// with a concise privacy-safe hint before truncation.
	if strings.Contains(s, "您的快件") ||
		strings.Contains(s, "您的订单已送达") ||
		strings.Contains(s, "请联系快递员") ||
		strings.Contains(s, "联系配送员") ||
		strings.Contains(s, "电联快递员") ||
		strings.Contains(s, "如有疑问") {
		if cleaned := ExtractDeliveredHint(s); cleaned != "" {
			return cleaned
		}
	}
	s = reDeliveryPhone.ReplaceAllString(s, "")
	s = reDeliveryEmptyParens.ReplaceAllString(s, "")
	s = strings.Join(strings.Fields(s), " ")
	s = strings.Trim(s, " ,，;；:：·•-|/")
	if s == "" {
		return ""
	}
	runes := []rune(s)
	if len(runes) > 32 {
		return strings.TrimRight(string(runes[:31]), " ,，;；:：·•-|/") + "…"
	}
	return s
}

var (
	rePickupCodeExtract    = regexp.MustCompile(`(?:取件码|提货码|取货码|自提码|取件凭码|凭码)[为是:：\s【\[]*([0-9A-Za-z][0-9A-Za-z\-]{2,15})`)
	reDeliveredPlace       = regexp.MustCompile(`(?:已送达至?|已投递至?|已放[置在至]?|已存入|已代收|已由|签收人|收件人)[:：\s]*(?:[【\[]([^】\]]{1,20})[】\]]|([^】\]，,。；;\s]{1,16}))`)
	reETAYMD               = regexp.MustCompile(`(20\d{2})[-/.年](\d{1,2})[-/.月](\d{1,2})[日号]?`)
	reETAMD                = regexp.MustCompile(`(\d{1,2})\s*月\s*(\d{1,2})\s*[日号]`)
)

// ExtractDeliveredHint detects doorstep / delivered / signed-for logistics remarks
// (such as "您的订单已送达至【家门口】", "您的快件已代收【物业代收，门口】", or
// "您的快件已领取，收件人在[丰巢]取件") and returns a concise privacy-safe hint.
func ExtractDeliveredHint(texts ...string) string {
	for _, raw := range texts {
		s := normalizeFullwidth(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		// Locker pickup already completed (e.g. PDD "您的快件已领取，收件人在[丰巢]...取件").
		if strings.Contains(s, "已领取") || (strings.Contains(s, "取件") && strings.Contains(s, "已签收")) {
			if station := ExtractPickupStation(s); station != "" {
				return "已取件 · " + station
			}
			if strings.Contains(s, "丰巢") {
				return "已取件 · 丰巢"
			}
			return "已取件 · 待确认"
		}
		if m := reDeliveredPlace.FindStringSubmatch(s); len(m) >= 2 {
			place := strings.TrimSpace(m[1])
			if place == "" && len(m) >= 3 {
				place = strings.TrimSpace(m[2])
			}
			place = reDeliveryPhone.ReplaceAllString(place, "")
			if station := ExtractPickupStation(place); station != "" {
				return "已送达 · " + station
			}
			if strings.Contains(place, "物业") && strings.Contains(place, "门口") {
				return "已送达 · 物业门口"
			}
			for _, shortPlace := range []string{"家门口", "门口", "物业", "前台", "门卫", "保安室", "代收点", "收发室", "本人", "家人"} {
				if strings.Contains(place, shortPlace) {
					if shortPlace == "门口" {
						return "已送达 · 家门口"
					}
					return "已送达 · " + shortPlace
				}
			}
		}
		// Fallback keyword scan across full text for delivered/signed/deposited remarks.
		if strings.Contains(s, "已送达") || strings.Contains(s, "已签收") || strings.Contains(s, "已投递") ||
			strings.Contains(s, "已代收") || strings.Contains(s, "已由") || strings.Contains(s, "签收完成") || strings.Contains(s, "投递完成") {
			if station := ExtractPickupStation(s); station != "" {
				return "已送达 · " + station
			}
			if strings.Contains(s, "物业") && strings.Contains(s, "门口") {
				return "已送达 · 物业门口"
			}
			for _, shortPlace := range []string{"家门口", "门口", "物业", "前台", "门卫", "保安室", "代收点", "收发室"} {
				if strings.Contains(s, shortPlace) {
					if shortPlace == "门口" {
						return "已送达 · 家门口"
					}
					return "已送达 · " + shortPlace
				}
			}
			return "已送达 · 待确认"
		}
	}
	return ""
}

// ExtractPickupCode extracts a locker/station pickup code from one or more logistics strings.
func ExtractPickupCode(texts ...string) string {
	for _, raw := range texts {
		s := normalizeFullwidth(strings.TrimSpace(raw))
		if s == "" {
			continue
		}
		if m := rePickupCodeExtract.FindStringSubmatch(s); len(m) >= 2 {
			code := strings.Trim(m[1], "-_ ")
			if len(code) >= 3 && len(code) <= 16 && !reDeliveryPhone.MatchString(code) {
				return code
			}
		}
	}
	return ""
}

// ExtractPickupStation extracts a short privacy-safe pickup station or locker brand name
// without exposing full street/room addresses.
func ExtractPickupStation(texts ...string) string {
	stations := []string{
		"丰巢快递柜", "丰巢柜", "菜鸟驿站", "兔喜生活", "兔喜快递超市",
		"妈妈驿站", "中通驿站", "圆通驿站", "韵达驿站", "申通驿站",
		"京东自提柜", "京东帮", "京东便利店", "快递超市", "快递柜",
		"自提柜", "自提点", "驿站", "收发室",
	}
	for _, raw := range texts {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		for _, brand := range stations {
			if strings.Contains(s, brand) {
				if brand == "丰巢柜" {
					return "丰巢快递柜"
				}
				return brand
			}
		}
	}
	return ""
}

// ParseETADate parses Chinese estimated arrival phrases (such as "预计明天送达", "承诺后天送达",
// "预计【12月10日】到达", or "2026-12-10") into a normalized YYYY-MM-DD date string relative to ref.
func ParseETADate(text string, ref time.Time) string {
	s := normalizeFullwidth(strings.TrimSpace(text))
	if s == "" {
		return ""
	}
	if ref.IsZero() {
		ref = time.Now()
	}
	baseDay := time.Date(ref.Year(), ref.Month(), ref.Day(), 0, 0, 0, 0, ref.Location())

	// Require an arrival/ETA context for relative day words to avoid matching unrelated dates.
	hasETAContext := strings.Contains(s, "预计") ||
		strings.Contains(s, "承诺") ||
		strings.Contains(s, "送达") ||
		strings.Contains(s, "到达") ||
		strings.Contains(s, "派送")

	if hasETAContext {
		switch {
		case strings.Contains(s, "大后天"):
			return baseDay.AddDate(0, 0, 3).Format("2006-01-02")
		case strings.Contains(s, "后天"):
			return baseDay.AddDate(0, 0, 2).Format("2006-01-02")
		case strings.Contains(s, "明天") || strings.Contains(s, "明日") || strings.Contains(s, "次日"):
			return baseDay.AddDate(0, 0, 1).Format("2006-01-02")
		case strings.Contains(s, "今天") || strings.Contains(s, "今日") || strings.Contains(s, "当日"):
			return baseDay.Format("2006-01-02")
		}
	}

	if m := reETAYMD.FindStringSubmatch(s); len(m) == 4 {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
			return fmt.Sprintf("%04d-%02d-%02d", y, mo, d)
		}
	}

	if m := reETAMD.FindStringSubmatch(s); len(m) == 3 {
		mo, _ := strconv.Atoi(m[1])
		d, _ := strconv.Atoi(m[2])
		if mo >= 1 && mo <= 12 && d >= 1 && d <= 31 {
			candidate := time.Date(baseDay.Year(), time.Month(mo), d, 0, 0, 0, 0, baseDay.Location())
			// Year wraparound (e.g. Dec 30 seeing "1月2日" -> next year).
			if candidate.Sub(baseDay) < -180*24*time.Hour {
				candidate = time.Date(baseDay.Year()+1, time.Month(mo), d, 0, 0, 0, 0, baseDay.Location())
			}
			return candidate.Format("2006-01-02")
		}
	}
	return ""
}
