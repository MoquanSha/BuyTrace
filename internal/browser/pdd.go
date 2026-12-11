package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod"

	"buytrace/internal/model"
)

const (
	pddOrdersURL    = "https://mobile.yangkeduo.com/orders.html?type=0"
	pddComplaintURL = "https://mobile.yangkeduo.com/complaint_list.html?tab=all"
)

func isPDDAPIURL(u string) bool {
	lower := strings.ToLower(u)
	return strings.Contains(lower, "order_list") || strings.Contains(lower, "orderlist")
}

func isPDDBlocked(urlStr, bodyText string) (bool, string) {
	lowerURL := strings.ToLower(urlStr)
	if strings.Contains(lowerURL, "login.html") || strings.Contains(lowerURL, "/login") {
		return true, "拼多多登录页面"
	}
	if strings.Contains(lowerURL, "verification") ||
		strings.Contains(lowerURL, "captcha") ||
		strings.Contains(lowerURL, "anti_content") {
		return true, "拼多多安全验证"
	}
	if strings.Contains(bodyText, "手机号登录") ||
		strings.Contains(bodyText, "获取验证码") ||
		strings.Contains(bodyText, "微信一键登录") ||
		strings.Contains(bodyText, "向右滑动") ||
		strings.Contains(bodyText, "请完成安全验证") {
		return true, "登录或安全验证"
	}
	return false, ""
}

// ErrPDDAuthRequired indicates Pinduoduo returned an auth or risk-verification API error.
var ErrPDDAuthRequired = errors.New("拼多多需要重新登录或完成安全验证")

type pddAddress struct {
	AddressID string
	Province  string
	City      string
	District  string
	Address   string
	Name      string
	Mobile    string
}

// ParsePDDJSON parses Pinduoduo mobile order_list JSON or window.rawData payloads into OrderItems.
// It handles both snake_case and camelCase keys and converts prices in cents (分) to yuan (元).
func ParsePDDJSON(raw []byte) ([]model.OrderItem, error) {
	return ParsePDDJSONWithAddresses(raw, nil)
}

// ParsePDDJSONWithAddresses parses Pinduoduo mobile order_list JSON and enriches each order
// with privacy-safe address fingerprints from book (or address_id fallback).
func ParsePDDJSONWithAddresses(raw []byte, book map[string]pddAddress) ([]model.OrderItem, error) {
	cleaned := trimJSONP(raw)
	if len(strings.TrimSpace(string(cleaned))) == 0 {
		return nil, errors.New("empty pdd payload")
	}

	var root map[string]any
	if err := json.Unmarshal(cleaned, &root); err != nil {
		return nil, fmt.Errorf("parse pdd json: %w", err)
	}

	if errCode := firstString(root, "error_code", "errorCode"); errCode != "" && errCode != "0" {
		errMsg := firstString(root, "error_msg", "errorMsg", "message")
		if errMsg != "" {
			return nil, fmt.Errorf("%w (%s: %s)", ErrPDDAuthRequired, errCode, errMsg)
		}
		return nil, fmt.Errorf("%w (%s)", ErrPDDAuthRequired, errCode)
	}
	if _, hasVerify := root["verify_auth_token"]; hasVerify {
		return nil, ErrPDDAuthRequired
	}

	rawOrders := extractPDDOrderArray(root)
	if len(rawOrders) == 0 {
		return []model.OrderItem{}, nil
	}

	items := make([]model.OrderItem, 0, len(rawOrders))
	for _, entry := range rawOrders {
		obj, ok := entry.(map[string]any)
		if !ok {
			continue
		}

		orderID := firstString(obj, "order_sn", "orderSn", "order_id", "orderId")
		childOrders := extractSlice(obj, "orders")
		if orderID == "" && len(childOrders) == 0 {
			continue
		}

		shopName := extractPDDShopName(obj)
		orderTime := parsePDDOrderTime(obj)
		status := extractPDDStatus(obj)
		deliveryHint := extractPDDDeliveryHint(obj, status)
		totalAmount := parsePDDTotalAmount(obj)

		orderURL := normalizeURL(firstString(obj, "order_link_url", "orderLinkUrl", "order_url", "orderUrl"))
		if orderURL == "" && orderID != "" {
			orderURL = fmt.Sprintf("https://mobile.yangkeduo.com/order.html?order_sn=%s", orderID)
		}

		addrFP, addrRegion, addrRecipient := resolvePDDAddress(obj, book)

		goodsList := extractSlice(obj, "order_goods", "orderGoods", "goods_list", "goodsList", "items")

		// Merged / 多多买菜 parent orders (type == 2, offset "MO-02-...") have no top-level
		// order_goods and store line items inside child orders[].order_goods / orderGoods.
		if len(goodsList) == 0 && len(childOrders) > 0 {
			perOrderIdx := make(map[string]int)
			perOrderStart := make(map[string]int)
			for _, cRaw := range childOrders {
				child, ok := cRaw.(map[string]any)
				if !ok {
					continue
				}
				resolvedOrderID := orderID
				if resolvedOrderID == "" {
					resolvedOrderID = firstString(child, "order_sn", "orderSn", "order_id", "orderId")
				}
				if resolvedOrderID == "" {
					continue
				}
				childShop := shopName
				if childShop == "" {
					childShop = extractPDDShopName(child)
				}
				childTime := orderTime
				if childTime == "" {
					childTime = parsePDDOrderTime(child)
				}
				childStatus := extractPDDStatus(child)
				if childStatus == "" {
					childStatus = status
				}
				childDeliveryHint := extractPDDDeliveryHint(child, childStatus)
				if childDeliveryHint == "" {
					childDeliveryHint = deliveryHint
				}
				childTotal := totalAmount
				if childTotal == 0 {
					childTotal = parsePDDTotalAmount(child)
				}
				childOrderURL := orderURL
				if childOrderURL == "" {
					childOrderURL = normalizeURL(firstString(child, "order_link_url", "orderLinkUrl", "order_url", "orderUrl"))
				}
				if childOrderURL == "" {
					childOrderURL = fmt.Sprintf("https://mobile.yangkeduo.com/order.html?order_sn=%s", resolvedOrderID)
				}
				cFP, cRegion, cRecipient := addrFP, addrRegion, addrRecipient
				if cFP == "" {
					cFP, cRegion, cRecipient = resolvePDDAddress(child, book)
				}

				if _, seen := perOrderStart[resolvedOrderID]; !seen {
					perOrderStart[resolvedOrderID] = len(items)
				}

				childGoods := extractSlice(child, "order_goods", "orderGoods", "goods_list", "goodsList", "items")
				if len(childGoods) == 0 {
					title := firstString(child, "goods_name", "goodsName", "title")
					if title == "" {
						continue
					}
					qty := parseAnyQuantity(firstAny(child, "goods_number", "goodsNumber", "quantity", "count"))
					price := parsePDDItemPrice(child)
					goodsID := firstString(child, "goods_id", "goodsId")
					itemURL := normalizeURL(firstString(child, "goods_link_url", "goodsLinkUrl", "item_url", "itemUrl"))
					if itemURL == "" && goodsID != "" {
						itemURL = fmt.Sprintf("https://mobile.yangkeduo.com/goods.html?goods_id=%s", goodsID)
					}
					idx := perOrderIdx[resolvedOrderID]
					perOrderIdx[resolvedOrderID] = idx + 1
					items = append(items, model.OrderItem{
						Platform:         model.PlatformPDD,
						OrderID:          resolvedOrderID,
						ItemIndex:        idx,
						Title:            title,
						SKU:              firstString(child, "spec", "sku_spec", "skuSpec", "spec_desc", "specDesc"),
						ShopName:         childShop,
						Price:            price,
						TotalAmount:      childTotal,
						Quantity:         qty,
						Status:           childStatus,
						DeliveryHint:     childDeliveryHint,
						OrderTime:        childTime,
						ImageURL:         normalizeURL(firstString(child, "thumb_url", "thumbUrl", "goods_img", "goodsImg", "hd_thumb_url", "hdThumbUrl", "image_url", "imageUrl")),
						ItemURL:          itemURL,
						OrderURL:         childOrderURL,
						AddressFP:        cFP,
						AddressRegion:    cRegion,
						AddressRecipient: cRecipient,
					})
					continue
				}

				for _, gRaw := range childGoods {
					g, ok := gRaw.(map[string]any)
					if !ok {
						continue
					}
					title := firstString(g, "goods_name", "goodsName", "title")
					if title == "" {
						continue
					}
					qty := parseAnyQuantity(firstAny(g, "goods_number", "goodsNumber", "quantity", "count"))
					price := parsePDDItemPrice(g)
					goodsID := firstString(g, "goods_id", "goodsId")
					itemURL := normalizeURL(firstString(g, "goods_link_url", "goodsLinkUrl", "item_url", "itemUrl"))
					if itemURL == "" && goodsID != "" {
						itemURL = fmt.Sprintf("https://mobile.yangkeduo.com/goods.html?goods_id=%s", goodsID)
					}
					idx := perOrderIdx[resolvedOrderID]
					perOrderIdx[resolvedOrderID] = idx + 1
					items = append(items, model.OrderItem{
						Platform:         model.PlatformPDD,
						OrderID:          resolvedOrderID,
						ItemIndex:        idx,
						Title:            title,
						SKU:              firstString(g, "spec", "sku_spec", "skuSpec", "spec_desc", "specDesc"),
						ShopName:         childShop,
						Price:            price,
						TotalAmount:      childTotal,
						Quantity:         qty,
						Status:           childStatus,
						DeliveryHint:     childDeliveryHint,
						OrderTime:        childTime,
						ImageURL:         normalizeURL(firstString(g, "thumb_url", "thumbUrl", "goods_img", "goodsImg", "hd_thumb_url", "hdThumbUrl", "image_url", "imageUrl")),
						ItemURL:          itemURL,
						OrderURL:         childOrderURL,
						AddressFP:        cFP,
						AddressRegion:    cRegion,
						AddressRecipient: cRecipient,
					})
				}
			}
			for oid, count := range perOrderIdx {
				if count == 1 {
					pos := perOrderStart[oid]
					if pos >= 0 && pos < len(items) && items[pos].OrderID == oid && items[pos].Price == 0 && items[pos].TotalAmount > 0 {
						items[pos].Price = roundCurrency(items[pos].TotalAmount / float64(items[pos].Quantity))
					}
				}
			}
			continue
		}

		if orderID == "" {
			continue
		}

		if len(goodsList) == 0 {
			// Single-item flattened order shape.
			title := firstString(obj, "goods_name", "goodsName", "title")
			if title == "" {
				continue
			}
			qty := parseAnyQuantity(firstAny(obj, "goods_number", "goodsNumber", "quantity", "count"))
			price := parsePDDItemPrice(obj)
			if price == 0 && totalAmount > 0 {
				price = roundCurrency(totalAmount / float64(qty))
			}
			goodsID := firstString(obj, "goods_id", "goodsId")
			itemURL := normalizeURL(firstString(obj, "goods_link_url", "goodsLinkUrl", "item_url", "itemUrl"))
			if itemURL == "" && goodsID != "" {
				itemURL = fmt.Sprintf("https://mobile.yangkeduo.com/goods.html?goods_id=%s", goodsID)
			}
			items = append(items, model.OrderItem{
				Platform:         model.PlatformPDD,
				OrderID:          orderID,
				ItemIndex:        0,
				Title:            title,
				SKU:              firstString(obj, "spec", "sku_spec", "skuSpec", "spec_desc", "specDesc"),
				ShopName:         shopName,
				Price:            price,
				TotalAmount:      totalAmount,
				Quantity:         qty,
				Status:           status,
				DeliveryHint:     deliveryHint,
				OrderTime:        orderTime,
				ImageURL:         normalizeURL(firstString(obj, "thumb_url", "thumbUrl", "goods_img", "goodsImg", "hd_thumb_url", "hdThumbUrl", "image_url", "imageUrl")),
				ItemURL:          itemURL,
				OrderURL:         orderURL,
				AddressFP:        addrFP,
				AddressRegion:    addrRegion,
				AddressRecipient: addrRecipient,
			})
			continue
		}

		for idx, gRaw := range goodsList {
			g, ok := gRaw.(map[string]any)
			if !ok {
				continue
			}
			title := firstString(g, "goods_name", "goodsName", "title")
			if title == "" {
				continue
			}
			sku := firstString(g, "spec", "sku_spec", "skuSpec", "spec_desc", "specDesc")
			imgURL := normalizeURL(firstString(g, "thumb_url", "thumbUrl", "goods_img", "goodsImg", "hd_thumb_url", "hdThumbUrl", "image_url", "imageUrl"))
			qty := parseAnyQuantity(firstAny(g, "goods_number", "goodsNumber", "quantity", "count"))
			price := parsePDDItemPrice(g)
			if price == 0 && len(goodsList) == 1 && totalAmount > 0 {
				price = roundCurrency(totalAmount / float64(qty))
			}

			goodsID := firstString(g, "goods_id", "goodsId")
			itemURL := normalizeURL(firstString(g, "goods_link_url", "goodsLinkUrl", "item_url", "itemUrl"))
			if itemURL == "" && goodsID != "" {
				itemURL = fmt.Sprintf("https://mobile.yangkeduo.com/goods.html?goods_id=%s", goodsID)
			}

			items = append(items, model.OrderItem{
				Platform:         model.PlatformPDD,
				OrderID:          orderID,
				ItemIndex:        idx,
				Title:            title,
				SKU:              sku,
				ShopName:         shopName,
				Price:            price,
				TotalAmount:      totalAmount,
				Quantity:         qty,
				Status:           status,
				DeliveryHint:     deliveryHint,
				OrderTime:        orderTime,
				ImageURL:         imgURL,
				ItemURL:          itemURL,
				OrderURL:         orderURL,
				AddressFP:        addrFP,
				AddressRegion:    addrRegion,
				AddressRecipient: addrRecipient,
			})
		}
	}

	return items, nil
}

func extractPDDShopName(obj map[string]any) string {
	shopName := firstString(obj, "mall_name", "mallName", "shop_name", "shopName")
	if shopName == "" {
		if mall, ok := obj["mall"].(map[string]any); ok {
			shopName = firstString(mall, "mall_name", "mallName", "name")
		}
	}
	return shopName
}

func extractPDDStatus(obj map[string]any) string {
	return firstString(obj, "order_status_prompt", "orderStatusPrompt", "chat_status_prompt", "chatStatusPrompt", "status_prompt", "statusPrompt", "order_status_str", "orderStatusStr", "status")
}

func extractPDDDeliveryHint(obj map[string]any, status string) string {
	for _, k := range []string{
		"express_hint", "expressHint",
		"shipping_hint", "shippingHint",
		"delivery_hint", "deliveryHint",
		"logistics_desc", "logisticsDesc",
		"promise_delivery_time", "promiseDeliveryTime",
		"shipping_status_prompt", "shippingStatusPrompt",
		"shipping_status", "shippingStatus",
	} {
		v, ok := obj[k]
		if !ok || v == nil {
			continue
		}
		var cand string
		switch t := v.(type) {
		case string:
			cand = strings.TrimSpace(t)
		case map[string]any:
			cand = firstString(t, "message", "text", "desc", "title", "prompt")
		}
		if cand == "" || cand == status {
			continue
		}
		if cleaned := model.SanitizeDeliveryHint(cand); cleaned != "" && cleaned != status {
			return cleaned
		}
	}
	return ""
}

func resolvePDDAddress(obj map[string]any, book map[string]pddAddress) (fp, region, recipient string) {
	addressID := firstString(obj, "address_id", "addressId")
	if addressID == "" || addressID == "0" {
		return "", "", ""
	}
	if a, ok := book[addressID]; ok {
		return model.ComputeAddressFingerprint(
			a.Province, a.City, a.District, a.Address, a.Name, a.Mobile,
		)
	}
	fp, region = model.ComputePlatformAddressIDFingerprint(model.PlatformPDD, addressID)
	return fp, region, ""
}

// parsePDDTotalAmount extracts the order paid total in yuan, preferring cent-guaranteed
// fields (display_amount/displayAmount/order_amount_cent/orderAmountCent) before falling
// back to order_amount/pay_amount/payAmount (cents) and finally camelCase SSR orderAmount
// (which is formatted in YUAN as a string like "483" or "75.05").
func parsePDDTotalAmount(obj map[string]any) float64 {
	for _, k := range []string{"display_amount", "displayAmount", "order_amount_cent", "orderAmountCent"} {
		if v, ok := obj[k]; ok && v != nil {
			if amt := parsePDDAmount(v); amt > 0 {
				return amt
			}
		}
	}
	for _, k := range []string{"order_amount", "pay_amount", "payAmount"} {
		if v, ok := obj[k]; ok && v != nil {
			if amt := parsePDDAmount(v); amt > 0 {
				return amt
			}
		}
	}
	if v, ok := obj["orderAmount"]; ok && v != nil {
		return parsePDDCamelAmount(v)
	}
	return 0
}

// parsePDDItemPrice extracts item unit price in yuan, distinguishing snake_case cent
// fields (goods_price) from camelCase SSR yuan strings (goodsPrice: "79" / "483").
func parsePDDItemPrice(m map[string]any) float64 {
	if v, ok := m["goods_price"]; ok && v != nil {
		if amt := parsePDDAmount(v); amt > 0 {
			return amt
		}
	}
	if v, ok := m["goodsPrice"]; ok && v != nil {
		if amt := parsePDDCamelAmount(v); amt > 0 {
			return amt
		}
	}
	if v, ok := m["price"]; ok && v != nil {
		return parsePDDAmount(v)
	}
	return 0
}

// parsePDDCamelAmount parses camelCase SSR currency fields (orderAmount, goodsPrice, refundAmount).
// String values in PDD's SSR window.rawData are ALWAYS in YUAN (with trailing ".00" stripped,
// e.g. "483" or "79"), so they must NEVER be divided by 100. Numeric values remain in cents.
func parsePDDCamelAmount(v any) float64 {
	if v == nil {
		return 0
	}
	switch t := v.(type) {
	case string:
		return parsePrice(t)
	default:
		return parsePDDAmount(v)
	}
}

func parsePDDOrderTime(obj map[string]any) string {
	if ts := parsePDDTime(firstAny(obj, "order_time", "orderTime", "created_at", "createdAt", "pay_time", "payTime")); ts != "" {
		return ts
	}
	for _, gk := range []string{"group_order", "groupOrder"} {
		if gObj, ok := obj[gk].(map[string]any); ok {
			if ts := parsePDDTime(firstAny(gObj, "create_at", "createAt", "created_at", "createdAt", "order_time", "orderTime")); ts != "" {
				return ts
			}
		}
	}
	if sortID := firstString(obj, "sort_id", "sortId"); len(sortID) >= 10 {
		prefix := sortID[:10]
		if parsed, err := strconv.ParseInt(prefix, 10, 64); err == nil && parsed > 1_000_000_000 {
			return parsePDDTime(parsed)
		}
	}
	return ""
}

func extractPDDOrderArray(root map[string]any) []any {
	if arr := extractSlice(root, "orders", "order_list", "orderList"); len(arr) > 0 {
		return arr
	}
	for _, containerKey := range []string{"data", "result", "ordersStore", "store"} {
		if sub, ok := root[containerKey].(map[string]any); ok {
			if arr := extractSlice(sub, "orders", "order_list", "orderList"); len(arr) > 0 {
				return arr
			}
			if nested, ok := sub["ordersStore"].(map[string]any); ok {
				if arr := extractSlice(nested, "orders", "order_list", "orderList"); len(arr) > 0 {
					return arr
				}
			}
		}
	}
	return nil
}

func extractSlice(m map[string]any, keys ...string) []any {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			if arr, ok := v.([]any); ok && len(arr) > 0 {
				return arr
			}
		}
	}
	return nil
}

func firstAny(m map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			return v
		}
	}
	return nil
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case string:
			if s := strings.TrimSpace(t); s != "" {
				return s
			}
		case float64:
			if math.Trunc(t) == t {
				return strconv.FormatInt(int64(t), 10)
			}
			return strconv.FormatFloat(t, 'f', -1, 64)
		case json.Number:
			if s := strings.TrimSpace(t.String()); s != "" {
				return s
			}
		}
	}
	return ""
}

// parsePDDAmount converts PDD currency values from cents (分) to yuan (元).
// Numeric values and integer strings (e.g. 2990 or "2990") are treated as cents and divided by 100.
// Decimal strings (e.g. "29.90" or "¥29.90") are parsed directly as yuan.
func parsePDDAmount(v any) float64 {
	if v == nil {
		return 0
	}
	switch t := v.(type) {
	case float64:
		return roundCurrency(t / 100.0)
	case int:
		return roundCurrency(float64(t) / 100.0)
	case int64:
		return roundCurrency(float64(t) / 100.0)
	case json.Number:
		s := strings.TrimSpace(t.String())
		if strings.Contains(s, ".") {
			return parsePrice(s)
		}
		if iv, err := strconv.ParseFloat(s, 64); err == nil {
			return roundCurrency(iv / 100.0)
		}
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return 0
		}
		if strings.Contains(s, ".") || strings.Contains(s, "¥") || strings.Contains(s, "￥") {
			return parsePrice(s)
		}
		if iv, err := strconv.ParseFloat(s, 64); err == nil {
			return roundCurrency(iv / 100.0)
		}
		return parsePrice(s)
	}
	return 0
}

func parseAnyQuantity(v any) int {
	if v == nil {
		return 1
	}
	switch t := v.(type) {
	case float64:
		if int(t) > 0 {
			return int(t)
		}
		return 1
	case int:
		if t > 0 {
			return t
		}
		return 1
	case string:
		return parseQuantity(t)
	default:
		return 1
	}
}

func parsePDDTime(v any) string {
	if v == nil {
		return ""
	}
	var ts int64
	switch t := v.(type) {
	case float64:
		ts = int64(t)
	case int64:
		ts = t
	case int:
		ts = int64(t)
	case string:
		s := strings.TrimSpace(t)
		if s == "" {
			return ""
		}
		if parsed, err := strconv.ParseInt(s, 10, 64); err == nil && parsed > 0 {
			ts = parsed
		} else {
			return s
		}
	}
	if ts <= 0 {
		return ""
	}
	if ts > 1_000_000_000_000 {
		ts = ts / 1000
	}
	return time.Unix(ts, 0).Format("2006-01-02 15:04:05")
}

func (m *SyncManager) syncPDD(
	ctx context.Context,
	opts model.SyncOptions,
	hasOrder HasOrderFunc,
	saveBatch SaveBatchFunc,
) (totalInserted, totalUpdated int, err error) {
	// Use desktop Chrome UA (mobile=false) matching LoginPlatform("pdd") so PDD does not invalidate
	// PDDAccessToken on UA/fingerprint mismatch and headless=false recovery can show "扫码登录".
	browser, cleanup, err := LaunchBrowser(ctx, m.ProfileDir(model.PlatformPDD), opts.Headless, false)
	if err != nil {
		return 0, 0, err
	}
	defer cleanup()

	page, err := newStealthPage(ctx, browser, false)
	if err != nil {
		return 0, 0, err
	}
	blockHeavyResources(page)

	collector, err := startNetworkCollector(ctx, page, isPDDAPIURL)
	if err != nil {
		return 0, 0, err
	}
	defer collector.close()

	seenOrders := make(map[string]struct{})
	activeLogisticsSNs := make([]string, 0, 25)
	activeLogisticsSeen := make(map[string]struct{})
	totalFetched := 0
	var addrBook map[string]pddAddress

	allMaxPages := opts.MaxPages
	if opts.Incremental && allMaxPages < 10 {
		allMaxPages = 10
	}

	type pddTabSpec struct {
		label          string
		url            string
		maxBatches     int
		allowEarlyStop bool
	}
	tabs := []pddTabSpec{
		{label: "待发货", url: "https://mobile.yangkeduo.com/orders.html?type=2", maxBatches: 5, allowEarlyStop: false},
		{label: "待分享", url: "https://mobile.yangkeduo.com/orders.html?type=5", maxBatches: 3, allowEarlyStop: false},
		{label: "待收货", url: "https://mobile.yangkeduo.com/orders.html?type=3", maxBatches: 10, allowEarlyStop: false},
		{label: "待付款", url: "https://mobile.yangkeduo.com/orders.html?type=1", maxBatches: 2, allowEarlyStop: false},
		{label: "全部订单", url: pddOrdersURL, maxBatches: allMaxPages, allowEarlyStop: opts.Incremental},
	}

	anyAPIValid := false
	var lastAuthErr error

	for tabIdx, tab := range tabs {
		if ctx.Err() != nil {
			return totalInserted, totalUpdated, ctx.Err()
		}

		m.send(model.SyncProgressEvent{
			Platform: model.PlatformPDD,
			Stage:    "navigating",
			Message:  fmt.Sprintf("正在读取拼多多%s...", tab.label),
			Fetched:  totalFetched,
			Inserted: totalInserted,
			Updated:  totalUpdated,
		})

		collector.reset()
		if err := page.Navigate(tab.url); err != nil {
			if tabIdx == 0 {
				return 0, 0, fmt.Errorf("打开拼多多订单页失败: %w", err)
			}
			continue
		}

		parsePDD := func(raw []byte) ([]model.OrderItem, bool) {
			parsed, parseErr := ParsePDDJSONWithAddresses(raw, addrBook)
			if parseErr != nil {
				if errors.Is(parseErr, ErrPDDAuthRequired) {
					lastAuthErr = parseErr
				}
				return nil, false
			}
			return parsed, true
		}

		hasSSRStore := waitPDDTabReady(ctx, page, collector, 2500*time.Millisecond)
		var (
			initialPayloads [][]byte
			initialItems    []model.OrderItem
			initialValid    bool
		)
		for _, raw := range collector.drainBuffered() {
			initialPayloads = append(initialPayloads, raw)
			if parsed, ok := parsePDD(raw); ok {
				initialValid = true
				if len(parsed) > 0 {
					initialItems = append(initialItems, parsed...)
				}
			}
		}
		if !hasSSRStore && len(initialPayloads) == 0 {
			initialPayloads, initialItems, initialValid = waitForParsedPayloads(ctx, collector, 4*time.Second, parsePDD)
		}

		if err := m.waitForManualAuth(ctx, page, model.PlatformPDD, opts.Headless, isPDDBlocked); err != nil {
			return totalInserted, totalUpdated, err
		}

		// Fetch PDD address book whenever not yet loaded so address_id resolves to privacy-safe
		// province/city/district + hint labels across SSR and API batches.
		if len(addrBook) == 0 {
			addrBook = fetchPDDAddressBook(ctx, page)
			if len(addrBook) > 0 && len(initialPayloads) > 0 {
				var enriched []model.OrderItem
				for _, raw := range initialPayloads {
					if parsed, parseErr := ParsePDDJSONWithAddresses(raw, addrBook); parseErr == nil {
						enriched = append(enriched, parsed...)
					}
				}
				if len(enriched) > 0 {
					initialItems = enriched
				}
			}
		}

		if lastAuthErr != nil && totalFetched == 0 && opts.Headless {
			return totalInserted, totalUpdated, lastAuthErr
		}

		var (
			pendingItems []model.OrderItem
			pendingValid bool
		)
		emptyScrolls := 0
		for batchNum := 1; batchNum <= tab.maxBatches; batchNum++ {
			if ctx.Err() != nil {
				return totalInserted, totalUpdated, ctx.Err()
			}

			if batchNum > 1 {
				if err := m.waitForManualAuth(ctx, page, model.PlatformPDD, opts.Headless, isPDDBlocked); err != nil {
					return totalInserted, totalUpdated, err
				}
			}

			var (
				batchItems         []model.OrderItem
				apiConfirmedEmpty  bool
				ssrSinglePageFinal bool
			)
			if batchNum == 1 {
				// PDD renders Page 1 (newest 10 orders) exclusively in SSR window.rawData and
				// prefetches Page 2 (#11-#20) via order_list_v4. ALWAYS extract SSR and prepend
				// ahead of initial API items before deduping.
				ssrItems, ssrExplicitArray := extractPDDSSRWithMeta(ctx, page, addrBook)
				if ssrExplicitArray || len(ssrItems) > 0 {
					anyAPIValid = true
				}
				var apiItems []model.OrderItem
				if len(initialItems) > 0 || len(initialPayloads) > 0 || initialValid {
					apiItems = initialItems
					apiConfirmedEmpty = initialValid && len(initialItems) == 0
					if initialValid {
						anyAPIValid = true
					}
					initialPayloads = nil
					initialItems = nil
					initialValid = false
				} else if hasSSRStore {
					for _, raw := range collector.drainBuffered() {
						if parsed, ok := parsePDD(raw); ok {
							anyAPIValid = true
							if len(parsed) > 0 {
								apiItems = append(apiItems, parsed...)
							} else {
								apiConfirmedEmpty = true
							}
						}
					}
				} else {
					var valid bool
					_, apiItems, valid = waitForParsedPayloads(ctx, collector, 2500*time.Millisecond, parsePDD)
					if valid {
						anyAPIValid = true
					}
					apiConfirmedEmpty = valid && len(apiItems) == 0
				}

				if len(ssrItems) > 0 || len(apiItems) > 0 {
					batchItems = make([]model.OrderItem, 0, len(ssrItems)+len(apiItems))
					batchItems = append(batchItems, ssrItems...)
					batchItems = append(batchItems, apiItems...)
				} else if !(hasSSRStore && ssrExplicitArray) {
					// Run DOM fallback ONLY when both SSR and API yield 0 items and SSR did not explicitly confirm an empty orders array.
					batchItems = extractPDDDOMFallback(ctx, page)
				}

				if hasSSRStore && len(ssrItems) < 10 && len(apiItems) == 0 && len(batchItems) < 10 {
					ssrSinglePageFinal = true
				}
			} else if len(pendingItems) > 0 || pendingValid {
				batchItems = pendingItems
				apiConfirmedEmpty = pendingValid && len(pendingItems) == 0
				if pendingValid {
					anyAPIValid = true
				}
				pendingItems = nil
				pendingValid = false
			} else {
				var valid bool
				_, batchItems, valid = waitForParsedPayloads(ctx, collector, 4500*time.Millisecond, parsePDD)
				if valid {
					anyAPIValid = true
				}
				apiConfirmedEmpty = valid && len(batchItems) == 0
			}

			batchItems = stampAndDedupe(model.PlatformPDD, batchItems)

			nowForPDD := time.Now()
			var freshItems []model.OrderItem
			for _, it := range batchItems {
				isRecentUnconfirmed := model.IsUnconfirmedDeliveryStatus(it.Status) &&
					model.IsWithinRecentDays(it.OrderTime, 7, nowForPDD)
				if (tab.label == "待收货" || isRecentUnconfirmed) && len(activeLogisticsSNs) < 35 {
					if _, added := activeLogisticsSeen[it.OrderID]; !added {
						activeLogisticsSeen[it.OrderID] = struct{}{}
						activeLogisticsSNs = append(activeLogisticsSNs, it.OrderID)
					}
				}
				key := fmt.Sprintf("%s#%d", it.OrderID, it.ItemIndex)
				if _, seen := seenOrders[key]; seen {
					continue
				}
				seenOrders[key] = struct{}{}
				freshItems = append(freshItems, it)
			}

			if len(freshItems) == 0 {
				if apiConfirmedEmpty || ssrSinglePageFinal {
					break
				}
				emptyScrolls++
				if emptyScrolls >= 2 {
					break
				}
			} else {
				emptyScrolls = 0
				totalFetched += len(freshItems)

				allKnown := false
				if tab.allowEarlyStop {
					known, checkErr := allOrdersExist(model.PlatformPDD, freshItems, hasOrder)
					if checkErr != nil {
						return totalInserted, totalUpdated, checkErr
					}
					allKnown = known
				}

				if saveBatch != nil {
					ins, upd, saveErr := saveBatch(freshItems)
					if saveErr != nil {
						return totalInserted, totalUpdated, saveErr
					}
					totalInserted += ins
					totalUpdated += upd
				}

				m.send(model.SyncProgressEvent{
					Platform: model.PlatformPDD,
					Stage:    "syncing",
					Message:  fmt.Sprintf("拼多多（%s）第 %d 批已抓取 %d 条商品记录", tab.label, batchNum, len(freshItems)),
					Page:     batchNum,
					Fetched:  totalFetched,
					Inserted: totalInserted,
					Updated:  totalUpdated,
				})

				if allKnown || apiConfirmedEmpty || (ssrSinglePageFinal && len(collector.ch) == 0) {
					break
				}
			}

			if batchNum >= tab.maxBatches {
				break
			}

			// Drain any already-buffered order_list_v4 payloads before scrolling so no
			// 10-order batch is ever dropped between scroll ticks.
			var carryItems []model.OrderItem
			var carryValid bool
			for _, raw := range collector.drainBuffered() {
				if parsed, ok := parsePDD(raw); ok {
					carryValid = true
					carryItems = append(carryItems, parsed...)
				}
			}
			if len(carryItems) > 0 || carryValid {
				pendingItems = carryItems
				pendingValid = carryValid
				continue
			}

			if err := humanDelay(ctx, 400, 750); err != nil {
				return totalInserted, totalUpdated, err
			}

			if err := smoothScrollPDD(ctx, page); err != nil {
				break
			}
		}
	}

	// Enrich active PDD parcels (待收货 & unconfirmed locker orders) with real-time ETA
	// and pickup codes via fast in-page /proxy/api/order/<sn>/shipping fetches (<1.5s).
	if len(activeLogisticsSNs) > 0 && ctx.Err() == nil {
		if upd := m.enrichPDDLogistics(ctx, page, activeLogisticsSNs); upd > 0 {
			totalUpdated += upd
		}
	}

	// Best-effort after-sales/refund refresh from complaint_list.html so recent post-completion
	// refunds past Page 1 of type=0 still get marked 退款成功.
	if m.hasStatusUpdater() && ctx.Err() == nil {
		if upd := m.reconcilePDDComplaints(ctx, page); upd > 0 {
			totalUpdated += upd
		}
	}

	if totalFetched == 0 && anyAPIValid {
		m.send(model.SyncProgressEvent{
			Platform: model.PlatformPDD,
			Stage:    "syncing",
			Message:  "拼多多当前登录账号暂无订单（若平时用微信下单，请点击「扫码/换号」选择微信登录）",
		})
	} else if totalFetched == 0 && lastAuthErr != nil {
		return totalInserted, totalUpdated, lastAuthErr
	}

	persistSessionCookies(ctx, page, model.PlatformPDD)
	return totalInserted, totalUpdated, nil
}

// PDDComplaintRecord represents a single entry from PDD's complaint_list.html SSR data.
type PDDComplaintRecord struct {
	OrderID      string
	GoodsID      string
	StatusText   string
	OrderAmount  float64
	RefundAmount float64
}

// PDDLogisticsInfo holds real-time ETA, pickup code, pickup station, and stage hint
// parsed from PDD's /proxy/api/order/<sn>/shipping JSON endpoint.
type PDDLogisticsInfo struct {
	PickupCode    string
	PickupStation string
	ETADate       string
	DeliveryHint  string
}

func extractPDDRichText(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case []any:
		var sb strings.Builder
		for _, el := range t {
			if m, ok := el.(map[string]any); ok {
				sb.WriteString(firstString(m, "text", "content", "title"))
			} else if s, ok := el.(string); ok {
				sb.WriteString(s)
			}
		}
		return strings.TrimSpace(sb.String())
	case map[string]any:
		return firstString(t, "text", "content", "title")
	}
	return ""
}

// ParsePDDShippingJSON parses /proxy/api/order/<sn>/shipping JSON into PDDLogisticsInfo.
func ParsePDDShippingJSON(raw []byte, now time.Time) PDDLogisticsInfo {
	cleaned := trimJSONP(raw)
	if len(strings.TrimSpace(string(cleaned))) == 0 {
		return PDDLogisticsInfo{}
	}
	var root map[string]any
	if err := json.Unmarshal(cleaned, &root); err != nil {
		return PDDLogisticsInfo{}
	}
	ship, _ := root["shipping"].(map[string]any)
	if ship == nil {
		ship = root
	}

	var etaCandidates []string
	var hint string
	if tf, ok := ship["time_forecast"].(map[string]any); ok {
		for _, k := range []string{"time_forecast_desc", "order_detail_status_desc", "trace_status_desc"} {
			if s := firstString(tf, k); s != "" {
				etaCandidates = append(etaCandidates, s)
			}
		}
		hint = firstString(tf, "trace_status_desc", "order_detail_status_desc")
	}
	for _, k := range []string{"head_time_forecast_rich_text", "sub_head_time_forecast_rich_text", "title_rich_text", "title", "sub_title_text"} {
		if s := extractPDDRichText(ship[k]); s != "" {
			etaCandidates = append(etaCandidates, s)
		}
	}

	var firstTraceInfo string
	if traces := extractSlice(ship, "traces"); len(traces) > 0 {
		if tm, ok := traces[0].(map[string]any); ok {
			firstTraceInfo = firstString(tm, "info")
			if hint == "" {
				hint = firstString(tm, "trace_status_tip", "status_tag")
			}
		}
	}
	if firstTraceInfo != "" {
		etaCandidates = append(etaCandidates, firstTraceInfo)
	}

	etaDate := ""
	for _, cand := range etaCandidates {
		if eta := model.ParseETADate(cand, now); eta != "" {
			etaDate = eta
			break
		}
	}

	pickupCode := ""
	pickupStation := ""
	if cab, ok := ship["cabinet_info"].(map[string]any); ok {
		cabStatus := int(parseAnyQuantity(firstAny(cab, "status")))
		// status == 3 means stored in cabinet awaiting pickup; also check if code is present without picked-up status (4/5).
		rawStatus := firstString(cab, "status")
		code := firstString(cab, "code", "pick_code", "pickup_code")
		if code != "" && (cabStatus == 3 || rawStatus == "3" || (rawStatus != "4" && rawStatus != "5" && rawStatus != "0")) {
			pickupCode = code
			pickupStation = firstString(cab, "company_name", "companyName")
			if pickupStation == "" {
				pickupStation = model.ExtractPickupStation(firstString(cab, "address"))
			}
		}
	}
	if pickupCode == "" {
		if pc := firstString(ship, "pick_code", "pickCode"); pc != "" && len(pc) >= 3 && len(pc) <= 16 {
			pickupCode = pc
		}
	}
	if pickupCode == "" && firstTraceInfo != "" {
		pickupCode = model.ExtractPickupCode(firstTraceInfo)
	}
	if pickupStation == "" && firstTraceInfo != "" {
		pickupStation = model.ExtractPickupStation(firstTraceInfo)
	}
	if pickupCode != "" {
		hint = "待取件"
	} else if delivered := model.ExtractDeliveredHint(firstTraceInfo); delivered != "" {
		hint = delivered
	}

	return PDDLogisticsInfo{
		PickupCode:    strings.TrimSpace(pickupCode),
		PickupStation: strings.TrimSpace(pickupStation),
		ETADate:       strings.TrimSpace(etaDate),
		DeliveryHint:  model.SanitizeDeliveryHint(hint),
	}
}

func (m *SyncManager) enrichPDDLogistics(ctx context.Context, page *rod.Page, orderSNs []string) int {
	if len(orderSNs) == 0 {
		return 0
	}
	snJSON, err := json.Marshal(orderSNs)
	if err != nil {
		return 0
	}
	res, err := page.Context(ctx).Timeout(15 * time.Second).Eval(fmt.Sprintf(`async () => {
		const sns = %s;
		const results = {};
		let idx = 0;
		const worker = async () => {
			while (idx < sns.length) {
				const sn = sns[idx++];
				try {
					const resp = await fetch('/proxy/api/order/' + encodeURIComponent(sn) + '/shipping?scene_type=1&query_type=2', { credentials: 'include' });
					if (!resp.ok) continue;
					const txt = await resp.text();
					if (txt && txt.includes('shipping')) results[sn] = txt;
				} catch (_) {}
			}
		};
		const workers = [];
		for (let i = 0; i < Math.min(4, sns.length); i++) workers.push(worker());
		await Promise.all(workers);
		return JSON.stringify(results);
	}`, string(snJSON)))
	if err != nil || res == nil || res.Value.Str() == "" {
		return 0
	}

	var payloadMap map[string]string
	if err := json.Unmarshal([]byte(res.Value.Str()), &payloadMap); err != nil {
		return 0
	}

	now := time.Now()
	updated := 0
	for sn, raw := range payloadMap {
		info := ParsePDDShippingJSON([]byte(raw), now)
		if info.PickupCode == "" && info.ETADate == "" && info.DeliveryHint == "" {
			continue
		}
		if n, updErr := m.updateOrderLogistics(
			model.PlatformPDD, sn,
			info.PickupCode, info.PickupStation, info.ETADate, info.DeliveryHint,
		); updErr == nil {
			updated += n
		}
	}
	return updated
}

// ParsePDDComplaintListJSON parses window.rawData from complaint_list.html?tab=all
// (store.listDataMap["all"].list) into structured after-sales records.
func ParsePDDComplaintListJSON(raw []byte) ([]PDDComplaintRecord, error) {
	cleaned := trimJSONP(raw)
	if len(strings.TrimSpace(string(cleaned))) == 0 {
		return nil, errors.New("empty pdd complaint payload")
	}

	var root map[string]any
	if err := json.Unmarshal(cleaned, &root); err != nil {
		return nil, fmt.Errorf("parse pdd complaint json: %w", err)
	}

	var list []any
	if store, ok := root["store"].(map[string]any); ok {
		if ldm, ok := store["listDataMap"].(map[string]any); ok {
			if allTab, ok := ldm["all"].(map[string]any); ok {
				list = extractSlice(allTab, "list")
			}
		}
	}
	if len(list) == 0 {
		if ldm, ok := root["listDataMap"].(map[string]any); ok {
			if allTab, ok := ldm["all"].(map[string]any); ok {
				list = extractSlice(allTab, "list")
			}
		}
	}
	if len(list) == 0 {
		list = extractSlice(root, "list")
	}
	if len(list) == 0 {
		return []PDDComplaintRecord{}, nil
	}

	out := make([]PDDComplaintRecord, 0, len(list))
	for _, entry := range list {
		item, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		orderID := firstString(item, "orderSn", "order_sn", "orderId", "order_id")
		if orderID == "" {
			if extra, ok := item["listItemExtraVo"].(map[string]any); ok {
				navURL := firstString(extra, "navToDetailPageUrl", "detailUrl", "url")
				orderID = extractQueryParam(navURL, "order_sn", "orderSn")
			}
		}
		if orderID == "" {
			continue
		}

		goodsID := firstString(item, "goodsId", "goods_id")
		if goodsID == "" {
			if gVo, ok := item["listItemGoodsVo"].(map[string]any); ok {
				goodsID = firstString(gVo, "goodsId", "goods_id")
			}
		}

		statusText := ""
		if statusVo, ok := item["listItemStatusVo"].(map[string]any); ok {
			statusText = firstString(statusVo, "statusText", "status_text", "title")
		}
		if statusText == "" {
			statusText = firstString(item, "statusText", "status_text", "orderStatusPrompt", "order_status_prompt")
		}

		var orderAmt, refundAmt float64
		if amtVo, ok := item["listItemAmountVo"].(map[string]any); ok {
			orderAmt = parsePDDCamelAmount(firstAny(amtVo, "orderAmount", "order_amount"))
			refundAmt = parsePDDCamelAmount(firstAny(amtVo, "refundAmount", "refund_amount"))
		}

		out = append(out, PDDComplaintRecord{
			OrderID:      orderID,
			GoodsID:      goodsID,
			StatusText:   statusText,
			OrderAmount:  orderAmt,
			RefundAmount: refundAmt,
		})
	}
	return out, nil
}

func extractQueryParam(rawURL string, keys ...string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	q := parsed.Query()
	for _, k := range keys {
		if v := strings.TrimSpace(q.Get(k)); v != "" {
			return v
		}
	}
	return ""
}

func (m *SyncManager) reconcilePDDComplaints(ctx context.Context, page *rod.Page) int {
	if err := page.Context(ctx).Timeout(8 * time.Second).Navigate(pddComplaintURL); err != nil {
		return 0
	}
	_ = page.Context(ctx).Timeout(6 * time.Second).WaitLoad()
	_ = humanDelay(ctx, 400, 700)

	urlStr, bodyText, err := inspectPageState(ctx, page)
	if err != nil {
		return 0
	}
	if blocked, _ := isPDDBlocked(urlStr, bodyText); blocked {
		return 0
	}

	res, err := page.Context(ctx).Timeout(5 * time.Second).Eval(`() => {
		if (window.rawData) {
			try { return JSON.stringify(window.rawData); } catch (_) {}
		}
		return "";
	}`)
	if err != nil || res == nil || res.Value.Str() == "" {
		return 0
	}

	records, err := ParsePDDComplaintListJSON([]byte(res.Value.Str()))
	if err != nil || len(records) == 0 {
		return 0
	}

	updated := 0
	for _, rec := range records {
		if (!strings.Contains(rec.StatusText, "退款成功") && !strings.Contains(rec.StatusText, "已退款")) || rec.RefundAmount <= 0 {
			continue
		}
		status := "退款成功"
		if rec.OrderAmount > 0 && rec.RefundAmount < rec.OrderAmount-0.01 {
			status = "部分退款"
		}
		if n, updErr := m.updateItemStatus(model.PlatformPDD, rec.OrderID, rec.GoodsID, status); updErr == nil && n > 0 {
			updated += n
		}
	}
	return updated
}

func fetchPDDAddressBook(ctx context.Context, page *rod.Page) map[string]pddAddress {
	res, err := page.Context(ctx).Timeout(3 * time.Second).Eval(`async () => {
		const endpoints = [
			'/proxy/api/addresses',
			'/proxy/api/api/galen/v2/addresses'
		];
		for (const ep of endpoints) {
			try {
				const resp = await fetch(ep, { credentials: 'include' });
				if (!resp.ok) continue;
				const txt = await resp.text();
				if (txt && txt.includes('address_id')) return txt;
			} catch (_) {}
		}
		return '';
	}`)
	if err != nil || res == nil || res.Value.Str() == "" {
		return nil
	}

	var parsed any
	if err := json.Unmarshal([]byte(res.Value.Str()), &parsed); err != nil {
		return nil
	}
	var list []any
	switch v := parsed.(type) {
	case []any:
		list = v
	case map[string]any:
		list = extractSlice(v, "addresses", "list", "result", "data")
	}
	if len(list) == 0 {
		return nil
	}

	book := make(map[string]pddAddress, len(list))
	for _, entry := range list {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		id := firstString(m, "address_id", "addressId", "id")
		if id == "" || id == "0" {
			continue
		}
		book[id] = pddAddress{
			AddressID: id,
			Province:  firstString(m, "province_name", "provinceName", "province"),
			City:      firstString(m, "city_name", "cityName", "city"),
			District:  firstString(m, "district_name", "districtName", "district"),
			Address:   firstString(m, "address", "detail_address", "detailAddress"),
			Name:      firstString(m, "name", "receive_name", "receiveName"),
			Mobile:    firstString(m, "mobile", "phone"),
		}
	}
	return book
}

func waitPDDTabReady(ctx context.Context, page *rod.Page, collector *networkCollector, maxWait time.Duration) (hasSSRStore bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := time.Now().Add(maxWait)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	evalState := func() (ssrReady bool, completeWithRaw bool) {
		res, err := page.Context(ctx).Timeout(800 * time.Millisecond).Eval(`() => {
			if (document.readyState === 'loading') return 0;
			if (Boolean(window.rawData && (window.rawData.ordersStore || window.rawData.store || window.rawData.data))) {
				return 2;
			}
			if (document.readyState === 'complete' && window.rawData !== undefined) {
				return 1;
			}
			return 0;
		}`)
		if err != nil || res == nil {
			return false, false
		}
		v := res.Value.Int()
		return v == 2, v == 1
	}

	for {
		if ctx.Err() != nil {
			return false
		}
		ssrReady, completeWithRaw := evalState()
		if ssrReady {
			return true
		}
		if collector != nil && len(collector.ch) > 0 {
			return false
		}
		if completeWithRaw {
			ssrReadyAgain, _ := evalState()
			return ssrReadyAgain
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-ticker.C:
		}
	}
}

func hasExplicitPDDOrderArray(raw []byte) bool {
	var root map[string]any
	if err := json.Unmarshal(trimJSONP(raw), &root); err != nil {
		return false
	}
	hasArrKey := func(m map[string]any) bool {
		for _, k := range []string{"orders", "order_list", "orderList"} {
			if v, ok := m[k]; ok {
				if _, isArr := v.([]any); isArr {
					return true
				}
			}
		}
		return false
	}
	if hasArrKey(root) {
		return true
	}
	for _, containerKey := range []string{"data", "result", "ordersStore", "store"} {
		if sub, ok := root[containerKey].(map[string]any); ok {
			if hasArrKey(sub) {
				return true
			}
			if nested, ok := sub["ordersStore"].(map[string]any); ok && hasArrKey(nested) {
				return true
			}
		}
	}
	return false
}

func extractPDDSSRWithMeta(ctx context.Context, page *rod.Page, addrBook map[string]pddAddress) ([]model.OrderItem, bool) {
	res, err := page.Context(ctx).Timeout(5 * time.Second).Eval(`() => {
		if (window.rawData) {
			try { return JSON.stringify(window.rawData); } catch (_) {}
		}
		return "";
	}`)
	if err == nil && res != nil && res.Value.Str() != "" {
		raw := []byte(res.Value.Str())
		explicitArr := hasExplicitPDDOrderArray(raw)
		if parsed, parseErr := ParsePDDJSONWithAddresses(raw, addrBook); parseErr == nil {
			return parsed, explicitArr
		}
		return nil, explicitArr
	}
	return nil, false
}

func extractPDDSSR(ctx context.Context, page *rod.Page, addrBook map[string]pddAddress) []model.OrderItem {
	items, _ := extractPDDSSRWithMeta(ctx, page, addrBook)
	return items
}

func extractPDDFallback(ctx context.Context, page *rod.Page, addrBook map[string]pddAddress) []model.OrderItem {
	if ssr := extractPDDSSR(ctx, page, addrBook); len(ssr) > 0 {
		return ssr
	}
	return extractPDDDOMFallback(ctx, page)
}

func extractPDDDOMFallback(ctx context.Context, page *rod.Page) []model.OrderItem {
	// Fallback 2b: DOM extraction of visible mobile order cards.
	domRes, err := page.Context(ctx).Timeout(5 * time.Second).Eval(`() => {
		const cards = Array.from(document.querySelectorAll('[data-order-sn], .order-item, [class*="order-card"]'));
		const out = [];
		cards.forEach((card, idx) => {
			const orderSn = card.getAttribute('data-order-sn') || '';
			const titleEl = card.querySelector('[class*="goods-name"], [class*="title"]');
			const shopEl = card.querySelector('[class*="mall-name"], [class*="shop"]');
			const statusEl = card.querySelector('[class*="status"]');
			const priceEl = card.querySelector('[class*="price"], [class*="amount"]');
			const img = card.querySelector('img');
			const title = titleEl ? titleEl.textContent.trim() : '';
			if (!orderSn || !title) return;
			out.push({
				orderId: orderSn,
				title,
				shopName: shopEl ? shopEl.textContent.trim() : '',
				status: statusEl ? statusEl.textContent.trim() : '',
				priceText: priceEl ? priceEl.textContent.trim() : '',
				imageUrl: img ? (img.getAttribute('src') || '') : ''
			});
		});
		return JSON.stringify(out);
	}`)
	if err != nil || domRes == nil || domRes.Value.Str() == "" {
		return nil
	}

	var domItems []struct {
		OrderID   string `json:"orderId"`
		Title     string `json:"title"`
		ShopName  string `json:"shopName"`
		Status    string `json:"status"`
		PriceText string `json:"priceText"`
		ImageURL  string `json:"imageUrl"`
	}
	if err := json.Unmarshal([]byte(domRes.Value.Str()), &domItems); err != nil {
		return nil
	}

	items := make([]model.OrderItem, 0, len(domItems))
	for _, d := range domItems {
		amt := parsePrice(d.PriceText)
		items = append(items, model.OrderItem{
			Platform:    model.PlatformPDD,
			OrderID:     d.OrderID,
			ItemIndex:   0,
			Title:       d.Title,
			ShopName:    d.ShopName,
			Price:       amt,
			TotalAmount: amt,
			Quantity:    1,
			Status:      d.Status,
			ImageURL:    normalizeURL(d.ImageURL),
			OrderURL:    fmt.Sprintf("https://mobile.yangkeduo.com/order.html?order_sn=%s", d.OrderID),
		})
	}
	return items
}

func smoothScrollPDD(ctx context.Context, page *rod.Page) error {
	_, err := page.Context(ctx).Timeout(5 * time.Second).Eval(`() => {
		window.scrollTo({ top: document.body.scrollHeight, behavior: 'auto' });
	}`)
	return err
}
