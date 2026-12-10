package io

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	stdio "io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"buytrace/internal/model"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

var csvExportHeaders = []string{
	"平台",
	"订单号",
	"商品序号",
	"商品名称",
	"规格/SKU",
	"店铺名称",
	"单价",
	"实付总额",
	"数量",
	"订单状态",
	"下单时间",
	"商品图片",
	"商品链接",
	"订单链接",
	"地址指纹",
	"收货地区",
	"收件人",
}

var reFlexibleOrderTime = regexp.MustCompile(`^(\d{4})[-/.年](\d{1,2})[-/.月](\d{1,2})日?(?:[ T]+(\d{1,2}):(\d{1,2})(?::(\d{1,2}))?(?:\.\d+)?(?:[Zz]|[+-]\d{2}:?\d{2})?)?$`)

// sanitizeCSVCell neutralizes spreadsheet formula injection (CSV injection) on text cells.
func sanitizeCSVCell(s string) string {
	if s == "" {
		return ""
	}
	trimmed := strings.TrimLeft(s, " ")
	if trimmed == "" {
		return s
	}
	switch trimmed[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + s
	default:
		return s
	}
}

// ExportOrdersCSV writes orders to path as a UTF-8 CSV file with BOM and
// Chinese column headers so Excel opens it cleanly on macOS and Windows.
func ExportOrdersCSV(path string, items []model.OrderItem) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("export path must not be empty")
	}

	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create export directory: %w", err)
		}
	}

	f, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create csv file: %w", err)
	}
	defer f.Close()

	if _, err := f.Write(utf8BOM); err != nil {
		return fmt.Errorf("write utf-8 bom: %w", err)
	}

	w := csv.NewWriter(f)
	if err := w.Write(csvExportHeaders); err != nil {
		return fmt.Errorf("write csv header: %w", err)
	}

	for _, item := range items {
		row := []string{
			item.Platform,
			sanitizeCSVCell(item.OrderID),
			strconv.Itoa(item.ItemIndex),
			sanitizeCSVCell(item.Title),
			sanitizeCSVCell(item.SKU),
			sanitizeCSVCell(item.ShopName),
			strconv.FormatFloat(item.Price, 'f', 2, 64),
			strconv.FormatFloat(item.TotalAmount, 'f', 2, 64),
			strconv.Itoa(item.Quantity),
			sanitizeCSVCell(item.Status),
			item.OrderTime,
			sanitizeCSVCell(item.ImageURL),
			sanitizeCSVCell(item.ItemURL),
			sanitizeCSVCell(item.OrderURL),
			item.AddressFP,
			sanitizeCSVCell(item.AddressRegion),
			sanitizeCSVCell(item.AddressRecipient),
		}
		if err := w.Write(row); err != nil {
			return fmt.Errorf("write csv row: %w", err)
		}
	}

	w.Flush()
	if err := w.Error(); err != nil {
		return fmt.Errorf("flush csv writer: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close csv file: %w", err)
	}
	return nil
}

// ImportOrdersFile imports order items from a JSON file (array, wrapper object
// with items/orders/data, or single object) or a UTF-8 CSV file (with or
// without UTF-8 BOM).
func ImportOrdersFile(path string) ([]model.OrderItem, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("import path must not be empty")
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read import file: %w", err)
	}
	raw = bytes.TrimPrefix(raw, utf8BOM)
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("import file is empty")
	}

	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".json" || trimmed[0] == '[' || trimmed[0] == '{' {
		return parseJSONOrders(trimmed)
	}
	return parseCSVOrders(trimmed)
}

func parseJSONOrders(data []byte) ([]model.OrderItem, error) {
	if data[0] == '[' {
		var rawItems []map[string]any
		if err := json.Unmarshal(data, &rawItems); err != nil {
			return nil, fmt.Errorf("parse json array: %w", err)
		}
		return decodeRawOrderMaps(rawItems), nil
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return nil, fmt.Errorf("parse json object: %w", err)
	}

	for _, wrapperKey := range []string{"items", "orders", "data", "records", "list"} {
		if child, ok := obj[wrapperKey]; ok {
			childTrimmed := bytes.TrimSpace(child)
			if len(childTrimmed) > 0 && childTrimmed[0] == '[' {
				var rawItems []map[string]any
				if err := json.Unmarshal(childTrimmed, &rawItems); err != nil {
					return nil, fmt.Errorf("parse json %q array: %w", wrapperKey, err)
				}
				return decodeRawOrderMaps(rawItems), nil
			}
		}
	}

	// Treat as a single order object.
	var single map[string]any
	if err := json.Unmarshal(data, &single); err != nil {
		return nil, fmt.Errorf("parse single json order: %w", err)
	}
	items := decodeRawOrderMaps([]map[string]any{single})
	if len(items) == 0 {
		return nil, errors.New("json object contains no recognizable order fields")
	}
	return items, nil
}

func decodeRawOrderMaps(rawItems []map[string]any) []model.OrderItem {
	result := make([]model.OrderItem, 0, len(rawItems))
	for i, m := range rawItems {
		item := model.OrderItem{
			Platform:         normalizePlatform(firstString(m, "platform", "平台")),
			OrderID:          firstString(m, "orderId", "order_id", "orderNo", "order_no", "订单号"),
			ItemIndex:        firstInt(m, "itemIndex", "item_index", "商品序号"),
			Title:            firstString(m, "title", "name", "goodsName", "goods_name", "商品名称", "商品标题"),
			SKU:              firstString(m, "sku", "spec", "skuName", "sku_name", "规格", "规格/SKU"),
			ShopName:         firstString(m, "shopName", "shop_name", "seller", "店铺名称", "店铺"),
			Price:            firstFloat(m, "price", "unitPrice", "unit_price", "单价", "价格"),
			TotalAmount:      firstFloat(m, "totalAmount", "total_amount", "amount", "actualFee", "实付总额", "实付款", "金额"),
			Quantity:         firstInt(m, "quantity", "qty", "count", "数量"),
			Status:           firstString(m, "status", "orderStatus", "order_status", "订单状态", "状态"),
			OrderTime:        firstString(m, "orderTime", "order_time", "createTime", "create_time", "下单时间", "时间"),
			ImageURL:         firstString(m, "imageUrl", "image_url", "img", "pic", "商品图片"),
			ItemURL:          firstString(m, "itemUrl", "item_url", "url", "商品链接"),
			OrderURL:         firstString(m, "orderUrl", "order_url", "订单链接"),
			AddressFP:        firstString(m, "addressFp", "address_fp", "地址指纹"),
			AddressRegion:    firstString(m, "addressRegion", "address_region", "收货地区", "收货地址"),
			AddressRecipient: firstString(m, "addressRecipient", "address_recipient", "收件人", "收货人"),
			SyncedAt:         firstString(m, "syncedAt", "synced_at"),
		}
		if b, ok := firstBool(m, "isDemo", "is_demo"); ok {
			item.IsDemo = b
		}
		if normalized, ok := normalizeImportedItem(item, i); ok {
			result = append(result, normalized)
		}
	}
	return inferImportedAmounts(result)
}

func parseCSVOrders(data []byte) ([]model.OrderItem, error) {
	r := csv.NewReader(bytes.NewReader(data))
	r.FieldsPerRecord = -1
	r.LazyQuotes = true

	headerRow, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("read csv header: %w", err)
	}

	colMap := make(map[string]int, len(headerRow))
	for idx, rawH := range headerRow {
		key := canonicalHeader(rawH)
		if key != "" {
			if _, exists := colMap[key]; !exists {
				colMap[key] = idx
			}
		}
	}
	if len(colMap) == 0 {
		return nil, errors.New("csv file has no recognizable columns")
	}

	getCol := func(row []string, key string) string {
		idx, ok := colMap[key]
		if !ok || idx < 0 || idx >= len(row) {
			return ""
		}
		return strings.TrimSpace(row[idx])
	}

	var (
		items  []model.OrderItem
		rowNum int
	)
	for {
		row, err := r.Read()
		if errors.Is(err, stdio.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read csv row %d: %w", rowNum+2, err)
		}
		rowNum++

		if isBlankRow(row) {
			continue
		}

		item := model.OrderItem{
			Platform:         normalizePlatform(getCol(row, "platform")),
			OrderID:          getCol(row, "order_id"),
			ItemIndex:        parseIntFlexible(getCol(row, "item_index")),
			Title:            getCol(row, "title"),
			SKU:              getCol(row, "sku"),
			ShopName:         getCol(row, "shop_name"),
			Price:            parseFloatFlexible(getCol(row, "price")),
			TotalAmount:      parseFloatFlexible(getCol(row, "total_amount")),
			Quantity:         parseIntFlexible(getCol(row, "quantity")),
			Status:           getCol(row, "status"),
			OrderTime:        getCol(row, "order_time"),
			ImageURL:         getCol(row, "image_url"),
			ItemURL:          getCol(row, "item_url"),
			OrderURL:         getCol(row, "order_url"),
			AddressFP:        getCol(row, "address_fp"),
			AddressRegion:    getCol(row, "address_region"),
			AddressRecipient: getCol(row, "address_recipient"),
		}
		if normalized, ok := normalizeImportedItem(item, rowNum); ok {
			items = append(items, normalized)
		}
	}

	return inferImportedAmounts(items), nil
}

func normalizeImportedItem(item model.OrderItem, seq int) (model.OrderItem, bool) {
	item.Platform = normalizePlatform(item.Platform)
	item.OrderID = strings.TrimSpace(item.OrderID)
	item.Title = strings.TrimSpace(item.Title)
	item.SKU = strings.TrimSpace(item.SKU)
	item.ShopName = strings.TrimSpace(item.ShopName)
	item.Status = strings.TrimSpace(item.Status)
	item.OrderTime = normalizeOrderTime(item.OrderTime)
	item.ImageURL = strings.TrimSpace(item.ImageURL)
	item.ItemURL = strings.TrimSpace(item.ItemURL)
	item.OrderURL = strings.TrimSpace(item.OrderURL)
	item.AddressFP = strings.TrimSpace(item.AddressFP)
	item.AddressRegion = strings.TrimSpace(item.AddressRegion)
	item.AddressRecipient = strings.TrimSpace(item.AddressRecipient)

	if item.OrderID == "" && item.Title == "" {
		return model.OrderItem{}, false
	}
	if item.Platform == "" {
		item.Platform = "imported"
	}
	if item.OrderID == "" {
		sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%s|%s|%s|%d", item.Platform, item.Title, item.OrderTime, item.ShopName, seq)))
		item.OrderID = "IMP-" + hex.EncodeToString(sum[:6])
	}
	if item.Quantity <= 0 {
		item.Quantity = 1
	}
	return item, true
}

// inferImportedAmounts fills missing TotalAmount or Price ONLY on single-item orders
// so multi-item orders with Price=0 never duplicate the combined order TotalAmount onto each item.
func inferImportedAmounts(items []model.OrderItem) []model.OrderItem {
	orderCounts := make(map[string]int, len(items))
	for _, it := range items {
		orderCounts[it.Platform+"|"+it.OrderID]++
	}
	for i := range items {
		if orderCounts[items[i].Platform+"|"+items[i].OrderID] != 1 {
			continue
		}
		if items[i].TotalAmount == 0 && items[i].Price > 0 {
			items[i].TotalAmount = items[i].Price * float64(items[i].Quantity)
		} else if items[i].Price == 0 && items[i].TotalAmount > 0 {
			items[i].Price = items[i].TotalAmount / float64(items[i].Quantity)
		}
	}
	return items
}

func normalizeOrderTime(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	m := reFlexibleOrderTime.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	year, _ := strconv.Atoi(m[1])
	month, _ := strconv.Atoi(m[2])
	day, _ := strconv.Atoi(m[3])
	hour, _ := strconv.Atoi(m[4])
	minute, _ := strconv.Atoi(m[5])
	sec, _ := strconv.Atoi(m[6])
	if month < 1 || month > 12 || day < 1 || day > 31 || hour < 0 || hour > 23 || minute < 0 || minute > 59 || sec < 0 || sec > 59 {
		return s
	}
	return fmt.Sprintf("%04d-%02d-%02d %02d:%02d:%02d", year, month, day, hour, minute, sec)
}

func canonicalHeader(raw string) string {
	h := strings.TrimSpace(strings.TrimPrefix(raw, "\uFEFF"))
	lower := strings.ToLower(h)
	switch lower {
	case "平台", "platform", "来源", "渠道":
		return "platform"
	case "订单号", "订单编号", "orderid", "order_id", "orderno", "order_no":
		return "order_id"
	case "商品序号", "序号", "itemindex", "item_index":
		return "item_index"
	case "商品名称", "商品标题", "商品", "名称", "标题", "title", "name", "goods_name", "goodsname":
		return "title"
	case "规格/sku", "规格", "sku", "spec", "颜色分类", "商品规格":
		return "sku"
	case "店铺名称", "店铺", "商家", "卖家", "shopname", "shop_name", "seller":
		return "shop_name"
	case "单价", "价格", "商品单价", "price", "unit_price", "unitprice":
		return "price"
	case "实付总额", "实付款", "总价", "金额", "订单金额", "实付金额", "totalamount", "total_amount", "amount":
		return "total_amount"
	case "数量", "件数", "quantity", "qty", "count":
		return "quantity"
	case "订单状态", "状态", "status", "order_status", "orderstatus":
		return "status"
	case "下单时间", "成交时间", "购买时间", "时间", "日期", "ordertime", "order_time", "create_time", "createtime":
		return "order_time"
	case "商品图片", "图片", "图片链接", "imageurl", "image_url", "img":
		return "image_url"
	case "商品链接", "itemurl", "item_url", "url":
		return "item_url"
	case "订单链接", "orderurl", "order_url":
		return "order_url"
	case "地址指纹", "address_fp", "addressfp":
		return "address_fp"
	case "收货地区", "收货地址", "地区", "address_region", "addressregion":
		return "address_region"
	case "收件人", "收货人", "address_recipient", "addressrecipient":
		return "address_recipient"
	default:
		return ""
	}
}

func normalizePlatform(raw string) string {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "taobao", "tmall", "淘宝", "天猫", "淘宝/天猫", "淘宝 / 天猫":
		return model.PlatformTaobao
	case "jd", "jingdong", "京东", "京东商城":
		return model.PlatformJD
	case "pdd", "pinduoduo", "yangkeduo", "拼多多":
		return model.PlatformPDD
	default:
		return p
	}
}

func parseFloatFlexible(s string) float64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	replacer := strings.NewReplacer("¥", "", "￥", "", ",", "", " ", "", "元", "")
	cleaned := replacer.Replace(s)
	v, err := strconv.ParseFloat(cleaned, 64)
	if err != nil {
		return 0
	}
	return v
}

func parseIntFlexible(s string) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0
	}
	s = strings.TrimPrefix(strings.TrimPrefix(s, "x"), "×")
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil {
		return 0
	}
	return v
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch val := v.(type) {
		case string:
			if strings.TrimSpace(val) != "" {
				return strings.TrimSpace(val)
			}
		case float64:
			return strconv.FormatFloat(val, 'f', -1, 64)
		case bool:
			return strconv.FormatBool(val)
		}
	}
	return ""
}

func firstFloat(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch val := v.(type) {
		case float64:
			return val
		case string:
			if strings.TrimSpace(val) != "" {
				return parseFloatFlexible(val)
			}
		}
	}
	return 0
}

func firstInt(m map[string]any, keys ...string) int {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch val := v.(type) {
		case float64:
			return int(val)
		case string:
			if strings.TrimSpace(val) != "" {
				return parseIntFlexible(val)
			}
		}
	}
	return 0
}

func firstBool(m map[string]any, keys ...string) (bool, bool) {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch val := v.(type) {
		case bool:
			return val, true
		case float64:
			return val != 0, true
		case string:
			b, err := strconv.ParseBool(strings.TrimSpace(val))
			if err == nil {
				return b, true
			}
		}
	}
	return false, false
}

func isBlankRow(row []string) bool {
	for _, cell := range row {
		if strings.TrimSpace(cell) != "" {
			return false
		}
	}
	return true
}
