package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/go-rod/rod"

	"buytrace/internal/model"
)

const taobaoOrdersURL = "https://buyertrade.taobao.com/trade/itemlist/list_bought_items.htm"

func isTaobaoAPIURL(u string) bool {
	lower := strings.ToLower(u)
	return strings.Contains(lower, "mtop.taobao.order.queryboughtlistv2") ||
		strings.Contains(lower, "mtop.taobao.order.queryboughtlist") ||
		strings.Contains(lower, "asyncbought.htm")
}

func isTaobaoLoginRedirect(urlStr string) bool {
	lowerURL := strings.ToLower(urlStr)
	return strings.Contains(lowerURL, "login.taobao.com") ||
		strings.Contains(lowerURL, "login.tmall.com") ||
		strings.Contains(lowerURL, "passport.taobao.com")
}

func isTaobaoBlocked(urlStr, bodyText string) (bool, string) {
	lowerURL := strings.ToLower(urlStr)
	if isTaobaoLoginRedirect(urlStr) {
		return true, "淘宝登录页面"
	}
	if strings.Contains(lowerURL, "baxia") ||
		strings.Contains(lowerURL, "punish") ||
		strings.Contains(lowerURL, "sec.taobao.com") ||
		strings.Contains(lowerURL, "x5secdata") {
		return true, "安全滑块验证"
	}
	if strings.Contains(bodyText, "请按住滑块") ||
		strings.Contains(bodyText, "拖动滑块") ||
		strings.Contains(bodyText, "安全验证") ||
		strings.Contains(bodyText, "扫码登录") ||
		strings.Contains(bodyText, "密码登录") {
		return true, "登录或安全验证"
	}
	return false, ""
}

// ParseTaobaoJSON parses Taobao/Tmall order list JSON (2026 Ultron V2
// mtop.taobao.order.queryboughtlistv2, asyncBought.htm, or legacy mainOrders) into OrderItem slices.
func ParseTaobaoJSON(raw []byte) ([]model.OrderItem, error) {
	cleaned := trimJSONP(raw)
	if len(strings.TrimSpace(string(cleaned))) == 0 {
		return nil, errors.New("empty taobao payload")
	}

	var root map[string]json.RawMessage
	if err := json.Unmarshal(cleaned, &root); err != nil {
		return nil, fmt.Errorf("parse taobao json: %w", err)
	}

	// Primary 2026 schema: Alibaba Ultron V2 (data.data + data.hierarchy).
	if ultronItems, ok := parseTaobaoUltronV2(root); ok {
		return ultronItems, nil
	}

	mainOrdersRaw := findTaobaoMainOrders(root)
	if len(mainOrdersRaw) == 0 {
		return []model.OrderItem{}, nil
	}

	var mainOrders []tbMainOrder
	if err := json.Unmarshal(mainOrdersRaw, &mainOrders); err != nil {
		return nil, fmt.Errorf("parse taobao mainOrders: %w", err)
	}

	items := make([]model.OrderItem, 0, len(mainOrders))
	for _, mo := range mainOrders {
		orderID := strings.TrimSpace(mo.ID)
		if orderID == "" {
			orderID = strings.TrimSpace(mo.OrderInfo.ID)
		}
		if orderID == "" {
			continue
		}

		orderTime := strings.TrimSpace(mo.OrderInfo.CreateTime)
		if orderTime == "" {
			orderTime = strings.TrimSpace(mo.OrderInfo.CreateDay)
		}

		shopName := strings.TrimSpace(mo.Seller.ShopName)
		if shopName == "" {
			shopName = strings.TrimSpace(mo.Seller.Nick)
		}

		totalAmount := parsePrice(mo.PayInfo.ActualFee.String())
		status := strings.TrimSpace(mo.StatusInfo.Text)

		orderURL := normalizeURL(mo.OrderInfo.OrderDetailURL)
		if orderURL == "" {
			orderURL = normalizeURL(mo.StatusInfo.URL)
		}
		if orderURL == "" {
			orderURL = fmt.Sprintf("https://trade.taobao.com/trade/detail/trade_order_detail.htm?biz_order_id=%s", orderID)
		}

		if len(mo.SubOrders) == 0 {
			continue
		}

		for idx, sub := range mo.SubOrders {
			title := strings.TrimSpace(sub.ItemInfo.Title)
			if title == "" {
				continue
			}

			sku := extractTaobaoSKU(sub.ItemInfo.SKUText)
			imgURL := normalizeURL(sub.ItemInfo.Pic)
			itemURL := normalizeURL(sub.ItemInfo.ItemURL)

			qty := parseQuantity(sub.Quantity.String())

			realTotalRaw := strings.TrimSpace(sub.PriceInfo.RealTotal.String())
			origRaw := strings.TrimSpace(sub.PriceInfo.Original.String())
			var price float64
			hasExplicitPrice := false
			switch {
			case realTotalRaw != "":
				// Legacy mainOrders realTotal is a line total; standardize Price to per-unit.
				price = roundCurrency(parsePrice(realTotalRaw) / float64(qty))
				hasExplicitPrice = true
			case origRaw != "":
				price = parsePrice(origRaw)
				hasExplicitPrice = true
			}
			if !hasExplicitPrice && price == 0 && len(mo.SubOrders) == 1 && totalAmount > 0 {
				price = roundCurrency(totalAmount / float64(qty))
			}

			items = append(items, model.OrderItem{
				Platform:    model.PlatformTaobao,
				OrderID:     orderID,
				ItemIndex:   idx,
				Title:       title,
				SKU:         sku,
				ShopName:    shopName,
				Price:       price,
				TotalAmount: totalAmount,
				Quantity:    qty,
				Status:      status,
				OrderTime:   orderTime,
				ImageURL:    imgURL,
				ItemURL:     itemURL,
				OrderURL:    orderURL,
			})
		}
	}

	return items, nil
}

func findTaobaoMainOrders(root map[string]json.RawMessage) json.RawMessage {
	if raw, ok := root["mainOrders"]; ok && len(raw) > 2 {
		return raw
	}
	if dataRaw, ok := root["data"]; ok && len(dataRaw) > 2 {
		var nested map[string]json.RawMessage
		if err := json.Unmarshal(dataRaw, &nested); err == nil {
			if raw, ok := nested["mainOrders"]; ok && len(raw) > 2 {
				return raw
			}
			if innerRaw, ok := nested["data"]; ok && len(innerRaw) > 2 {
				var inner map[string]json.RawMessage
				if err := json.Unmarshal(innerRaw, &inner); err == nil {
					if raw, ok := inner["mainOrders"]; ok && len(raw) > 2 {
						return raw
					}
				}
			}
		}
	}
	return nil
}

type ultronEnvelope struct {
	Data      map[string]ultronNode `json:"data"`
	Hierarchy struct {
		Root      string              `json:"root"`
		Structure map[string][]string `json:"structure"`
	} `json:"hierarchy"`
}

type ultronNode struct {
	Tag    string          `json:"tag"`
	Type   string          `json:"type"`
	Fields json.RawMessage `json:"fields"`
}

func extractUltronEnvelope(root map[string]json.RawMessage) (*ultronEnvelope, bool) {
	tryParse := func(raw json.RawMessage) (*ultronEnvelope, bool) {
		if len(raw) <= 2 {
			return nil, false
		}
		var env ultronEnvelope
		if err := json.Unmarshal(raw, &env); err == nil && len(env.Data) > 0 {
			// Confirm at least one Ultron order node or hierarchy structure exists.
			if len(env.Hierarchy.Structure) > 0 {
				return &env, true
			}
			for k := range env.Data {
				if strings.HasPrefix(k, "shopInfo_") || strings.HasPrefix(k, "orderItemInfo_") {
					return &env, true
				}
			}
		}
		return nil, false
	}

	if dataRaw, ok := root["data"]; ok {
		if env, ok := tryParse(dataRaw); ok {
			return env, true
		}
	}
	if rootBytes, err := json.Marshal(root); err == nil {
		if env, ok := tryParse(rootBytes); ok {
			return env, true
		}
	}
	return nil, false
}

func parseTaobaoUltronV2(root map[string]json.RawMessage) ([]model.OrderItem, bool) {
	env, ok := extractUltronEnvelope(root)
	if !ok {
		return nil, false
	}

	// Collect order IDs in display order from hierarchy.structure["orderContainer"].
	var orderIDs []string
	seenOrderIDs := make(map[string]struct{})
	addOrderID := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, exists := seenOrderIDs[id]; exists {
			return
		}
		seenOrderIDs[id] = struct{}{}
		orderIDs = append(orderIDs, id)
	}

	for _, childKey := range env.Hierarchy.Structure["orderContainer"] {
		if strings.HasPrefix(childKey, "shopOrderContainer_") {
			addOrderID(strings.TrimPrefix(childKey, "shopOrderContainer_"))
		}
	}
	// Fallback: scan shopInfo_<orderId> keys directly if orderContainer is absent.
	if len(orderIDs) == 0 {
		for k := range env.Data {
			if strings.HasPrefix(k, "shopInfo_") {
				addOrderID(strings.TrimPrefix(k, "shopInfo_"))
			}
		}
		sort.Strings(orderIDs)
	}

	items := make([]model.OrderItem, 0, len(orderIDs))
	for _, orderID := range orderIDs {
		var shopFields struct {
			OrderID        flexString `json:"orderId"`
			ShopName       string     `json:"shopName"`
			SellerName     string     `json:"sellerName"`
			CreateTime     string     `json:"createTime"`
			CreateDay      string     `json:"createDay"`
			OrderDetailURL string     `json:"orderDetailUrl"`
			TradeTitle     string     `json:"tradeTitle"`
		}
		if node, exists := env.Data["shopInfo_"+orderID]; exists && len(node.Fields) > 0 {
			_ = json.Unmarshal(node.Fields, &shopFields)
		}

		var payFields struct {
			ActualFee struct {
				Value flexString `json:"value"`
			} `json:"actualFee"`
			TotalFee struct {
				Value flexString `json:"value"`
			} `json:"totalFee"`
		}
		if node, exists := env.Data["orderPayment_"+orderID]; exists && len(node.Fields) > 0 {
			_ = json.Unmarshal(node.Fields, &payFields)
		}

		var statusFields struct {
			Title    string `json:"title"`
			SubTitle string `json:"subTitle"`
			URL      string `json:"url"`
		}
		if node, exists := env.Data["orderStatus_"+orderID]; exists && len(node.Fields) > 0 {
			_ = json.Unmarshal(node.Fields, &statusFields)
		}

		resolvedID := strings.TrimSpace(shopFields.OrderID.String())
		if resolvedID == "" {
			resolvedID = orderID
		}
		shopName := strings.TrimSpace(shopFields.ShopName)
		if shopName == "" {
			shopName = strings.TrimSpace(shopFields.SellerName)
		}
		orderTime := strings.TrimSpace(shopFields.CreateTime)
		if orderTime == "" {
			orderTime = strings.TrimSpace(shopFields.CreateDay)
		}
		var totalAmount float64
		if strings.TrimSpace(payFields.ActualFee.Value.String()) != "" {
			totalAmount = parsePrice(payFields.ActualFee.Value.String())
		} else {
			totalAmount = parsePrice(payFields.TotalFee.Value.String())
		}
		status := strings.TrimSpace(statusFields.Title)
		if status == "" {
			status = strings.TrimSpace(shopFields.TradeTitle)
		}
		orderURL := normalizeURL(shopFields.OrderDetailURL)
		if orderURL == "" {
			orderURL = normalizeURL(statusFields.URL)
		}
		if orderURL == "" {
			orderURL = fmt.Sprintf("https://trade.taobao.com/trade/detail/trade_order_detail.htm?biz_order_id=%s", resolvedID)
		}

		// Collect orderItemInfo_* keys for this order via hierarchy traversal first.
		var itemKeys []string
		seenItemKeys := make(map[string]struct{})
		var walkStruct func(nodeKey string)
		walkStruct = func(nodeKey string) {
			if strings.HasPrefix(nodeKey, "orderItemInfo_") {
				if _, seen := seenItemKeys[nodeKey]; !seen {
					seenItemKeys[nodeKey] = struct{}{}
					itemKeys = append(itemKeys, nodeKey)
				}
				return
			}
			for _, child := range env.Hierarchy.Structure[nodeKey] {
				walkStruct(child)
			}
		}
		walkStruct("shopOrderContainer_" + orderID)

		if len(itemKeys) == 0 {
			prefix := "orderItemInfo_" + orderID + "_"
			for k := range env.Data {
				if strings.HasPrefix(k, prefix) {
					itemKeys = append(itemKeys, k)
				}
			}
			sort.Strings(itemKeys)
		}

		var orderItems []model.OrderItem
		singleExplicitPrice := false
		for _, itemKey := range itemKeys {
			node, exists := env.Data[itemKey]
			if !exists || len(node.Fields) == 0 {
				continue
			}
			var itemFields struct {
				Item struct {
					ItemID       flexString `json:"itemId"`
					Title        string     `json:"title"`
					Pic          string     `json:"pic"`
					ItemURL      string     `json:"itemUrl"`
					OuterURL     string     `json:"outerUrl"`
					SKUText      string     `json:"skuText"`
					Quantity     flexString `json:"quantity"`
					RefundStatus string     `json:"refundStatus"`
					LogisticInfo struct {
						Title    string `json:"title"`
						SubTitle string `json:"subTitle"`
					} `json:"logisticInfo"`
					PriceInfo struct {
						ActualTotalFee flexString `json:"actualTotalFee"`
						Promotion      flexString `json:"promotion"`
						Original       flexString `json:"original"`
					} `json:"priceInfo"`
					SKUInfo []struct {
						SKUKey   string `json:"skuKey"`
						SKUValue string `json:"skuValue"`
					} `json:"skuInfo"`
				} `json:"item"`
				LogisticInfo struct {
					Title    string `json:"title"`
					SubTitle string `json:"subTitle"`
				} `json:"logisticInfo"`
			}
			if err := json.Unmarshal(node.Fields, &itemFields); err != nil {
				continue
			}
			title := strings.TrimSpace(itemFields.Item.Title)
			if title == "" {
				continue
			}

			sku := strings.TrimSpace(itemFields.Item.SKUText)
			if sku == "" && len(itemFields.Item.SKUInfo) > 0 {
				parts := make([]string, 0, len(itemFields.Item.SKUInfo))
				for _, s := range itemFields.Item.SKUInfo {
					val := strings.TrimSpace(s.SKUValue)
					if val == "" {
						continue
					}
					if k := strings.TrimSpace(s.SKUKey); k != "" {
						parts = append(parts, k+":"+val)
					} else {
						parts = append(parts, val)
					}
				}
				sku = strings.Join(parts, "; ")
			}

			itemURL := normalizeURL(itemFields.Item.ItemURL)
			if itemURL == "" {
				itemURL = normalizeURL(itemFields.Item.OuterURL)
			}
			if itemURL == "" {
				if itemID := strings.TrimSpace(itemFields.Item.ItemID.String()); itemID != "" {
					itemURL = fmt.Sprintf("https://item.taobao.com/item.htm?id=%s", itemID)
				}
			}

			qty := parseQuantity(itemFields.Item.Quantity.String())
			actualTotalRaw := strings.TrimSpace(itemFields.Item.PriceInfo.ActualTotalFee.String())
			promoRaw := strings.TrimSpace(itemFields.Item.PriceInfo.Promotion.String())
			origRaw := strings.TrimSpace(itemFields.Item.PriceInfo.Original.String())
			var price float64
			hasExplicitPrice := false
			switch {
			case actualTotalRaw != "":
				price = parsePrice(actualTotalRaw)
				hasExplicitPrice = true
			case promoRaw != "":
				price = parsePrice(promoRaw)
				hasExplicitPrice = true
			case origRaw != "":
				price = parsePrice(origRaw)
				hasExplicitPrice = true
			}

			itemStatus := status
			logTitle := strings.TrimSpace(itemFields.LogisticInfo.Title)
			if logTitle == "" {
				logTitle = strings.TrimSpace(itemFields.Item.LogisticInfo.Title)
			}
			logSubTitle := strings.TrimSpace(itemFields.LogisticInfo.SubTitle)
			if logSubTitle == "" {
				logSubTitle = strings.TrimSpace(itemFields.Item.LogisticInfo.SubTitle)
			}
			refundStatus := strings.TrimSpace(itemFields.Item.RefundStatus)
			if hasTaobaoAfterSalesKeyword(logTitle) {
				itemStatus = logTitle
			} else if refundStatus != "" {
				itemStatus = refundStatus
			}

			var deliveryHint, pickupCode, pickupStation, etaDate string
			itemCat := model.ClassifyStatus(itemStatus)
			if itemCat != model.StatusCategoryClosed {
				now := time.Now()
				for _, cand := range []string{logSubTitle, logTitle, strings.TrimSpace(statusFields.SubTitle)} {
					if cand == "" || cand == itemStatus || hasTaobaoAfterSalesKeyword(cand) {
						continue
					}
					if deliveryHint == "" {
						if cleaned := model.SanitizeDeliveryHint(cand); cleaned != "" {
							deliveryHint = cleaned
						}
					}
					if itemCat != model.StatusCategoryReceived || strings.Contains(itemStatus, "待确认收货") {
						if pickupCode == "" {
							pickupCode = model.ExtractPickupCode(cand)
						}
						if pickupStation == "" {
							pickupStation = model.ExtractPickupStation(cand)
						}
						if etaDate == "" {
							etaDate = model.ParseETADate(cand, now)
						}
					}
				}
			}

			if len(orderItems) == 0 {
				singleExplicitPrice = hasExplicitPrice
			}
			orderItems = append(orderItems, model.OrderItem{
				Platform:      model.PlatformTaobao,
				OrderID:       resolvedID,
				ItemIndex:     len(orderItems),
				Title:         title,
				SKU:           sku,
				ShopName:      shopName,
				Price:         price,
				TotalAmount:   totalAmount,
				Quantity:      qty,
				Status:        itemStatus,
				DeliveryHint:  deliveryHint,
				PickupCode:    pickupCode,
				PickupStation: pickupStation,
				ETADate:       etaDate,
				OrderTime:     orderTime,
				ImageURL:      normalizeURL(itemFields.Item.Pic),
				ItemURL:       itemURL,
				OrderURL:      orderURL,
			})
		}

		if len(orderItems) == 1 && !singleExplicitPrice && orderItems[0].Price == 0 && totalAmount > 0 {
			orderItems[0].Price = roundCurrency(totalAmount / float64(orderItems[0].Quantity))
		}
		items = append(items, orderItems...)
	}

	return items, true
}

func hasTaobaoAfterSalesKeyword(s string) bool {
	if s == "" {
		return false
	}
	for _, kw := range []string{"退款", "退货", "售后", "换货"} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

func parseTaobaoHasNextPage(raw []byte) (hasNext bool, known bool) {
	cleaned := trimJSONP(raw)
	var root map[string]json.RawMessage
	if err := json.Unmarshal(cleaned, &root); err != nil {
		return false, false
	}
	env, ok := extractUltronEnvelope(root)
	if !ok {
		return false, false
	}
	node, exists := env.Data["pagination"]
	if !exists || len(node.Fields) == 0 {
		return false, false
	}
	var pag struct {
		HasMore     *bool      `json:"hasMore"`
		CurrentPage flexString `json:"currentPage"`
		PageSize    flexString `json:"pageSize"`
		TotalNum    flexString `json:"totalNum"`
		TotalCount  flexString `json:"totalCount"`
		TotalPage   flexString `json:"totalPage"`
	}
	if err := json.Unmarshal(node.Fields, &pag); err != nil {
		return false, false
	}
	if pag.HasMore != nil {
		return *pag.HasMore, true
	}
	cur := int(parsePrice(pag.CurrentPage.String()))
	pageSize := int(parsePrice(pag.PageSize.String()))
	totalNum := int(parsePrice(pag.TotalNum.String()))
	if cur > 0 && pageSize > 0 && totalNum > 0 {
		return cur*pageSize < totalNum, true
	}
	totalPage := int(parsePrice(pag.TotalPage.String()))
	if cur > 0 && totalPage > 0 {
		return cur < totalPage, true
	}
	totalCount := int(parsePrice(pag.TotalCount.String()))
	if cur > 0 && totalCount > 0 && pageSize > 0 {
		return cur*pageSize < totalCount, true
	}
	return false, false
}

type flexString string

func (f *flexString) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*f = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*f = flexString(s)
		return nil
	}
	*f = flexString(trimmed)
	return nil
}

func (f flexString) String() string {
	return string(f)
}

type tbMainOrder struct {
	ID        string `json:"id"`
	OrderInfo struct {
		ID             string `json:"id"`
		CreateTime     string `json:"createTime"`
		CreateDay      string `json:"createDay"`
		OrderDetailURL string `json:"orderDetailUrl"`
	} `json:"orderInfo"`
	Seller struct {
		ShopName string `json:"shopName"`
		Nick     string `json:"nick"`
	} `json:"seller"`
	PayInfo struct {
		ActualFee flexString `json:"actualFee"`
	} `json:"payInfo"`
	StatusInfo struct {
		Text string `json:"text"`
		URL  string `json:"url"`
	} `json:"statusInfo"`
	SubOrders []struct {
		ItemInfo struct {
			Title   string          `json:"title"`
			Pic     string          `json:"pic"`
			ItemURL string          `json:"itemUrl"`
			SKUText json.RawMessage `json:"skuText"`
		} `json:"itemInfo"`
		PriceInfo struct {
			RealTotal flexString `json:"realTotal"`
			Original  flexString `json:"original"`
		} `json:"priceInfo"`
		Quantity flexString `json:"quantity"`
	} `json:"subOrders"`
}

func extractTaobaoSKU(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var strVal string
	if err := json.Unmarshal(raw, &strVal); err == nil {
		return strings.TrimSpace(strVal)
	}
	var pairs []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &pairs); err == nil && len(pairs) > 0 {
		parts := make([]string, 0, len(pairs))
		for _, p := range pairs {
			name := strings.TrimSpace(p.Name)
			val := strings.TrimSpace(p.Value)
			switch {
			case name != "" && val != "":
				parts = append(parts, name+":"+val)
			case val != "":
				parts = append(parts, val)
			case name != "":
				parts = append(parts, name)
			}
		}
		return strings.Join(parts, "; ")
	}
	var strList []string
	if err := json.Unmarshal(raw, &strList); err == nil && len(strList) > 0 {
		parts := make([]string, 0, len(strList))
		for _, s := range strList {
			if t := strings.TrimSpace(s); t != "" {
				parts = append(parts, t)
			}
		}
		return strings.Join(parts, "; ")
	}
	return ""
}

func (m *SyncManager) syncTaobao(
	ctx context.Context,
	opts model.SyncOptions,
	hasOrder HasOrderFunc,
	saveBatch SaveBatchFunc,
) (totalInserted, totalUpdated int, err error) {
	browser, cleanup, err := LaunchBrowser(ctx, m.ProfileDir(model.PlatformTaobao), opts.Headless, false)
	if err != nil {
		return 0, 0, err
	}
	defer cleanup()

	page, err := newStealthPage(ctx, browser, false)
	if err != nil {
		return 0, 0, err
	}
	blockHeavyResources(page)

	collector, err := startNetworkCollector(ctx, page, isTaobaoAPIURL)
	if err != nil {
		return 0, 0, err
	}
	defer collector.close()

	m.send(model.SyncProgressEvent{
		Platform: model.PlatformTaobao,
		Stage:    "navigating",
		Message:  "正在打开淘宝已买到的宝贝页面...",
	})

	if err := page.Navigate(taobaoOrdersURL); err != nil {
		return 0, 0, fmt.Errorf("打开淘宝订单页失败: %w", err)
	}

	parseTB := func(raw []byte) ([]model.OrderItem, bool) {
		parsed, parseErr := ParseTaobaoJSON(raw)
		if parseErr != nil {
			return nil, false
		}
		return parsed, len(parsed) > 0
	}

	// Wait for the first real MTOP/API payload (ignores HTML document responses).
	initialPayloads, initialItems, _ := waitForParsedPayloads(ctx, collector, 10*time.Second, parseTB)

	// Root Cause C: if headless Page 1 was redirected to login.taobao.com, try ONE silent SSO warmup
	// via www.taobao.com so persistent sgcookie/skt/t can mint a fresh cookie2 before retrying buyertrade.
	if opts.Headless && len(initialItems) == 0 {
		if curURL, _, stateErr := inspectPageState(ctx, page); stateErr == nil && isTaobaoLoginRedirect(curURL) {
			m.send(model.SyncProgressEvent{
				Platform: model.PlatformTaobao,
				Stage:    "navigating",
				Message:  "正在自动续期淘宝登录会话...",
			})
			if navErr := page.Context(ctx).Timeout(10 * time.Second).Navigate("https://www.taobao.com/"); navErr == nil {
				_ = page.Context(ctx).Timeout(6 * time.Second).WaitLoad()
				select {
				case <-time.After(2500 * time.Millisecond):
				case <-ctx.Done():
					return 0, 0, ctx.Err()
				}
				collector.reset()
				if retryNavErr := page.Navigate(taobaoOrdersURL); retryNavErr == nil {
					initialPayloads, initialItems, _ = waitForParsedPayloads(ctx, collector, 10*time.Second, parseTB)
					if retryURL, retryBody, retryStateErr := inspectPageState(ctx, page); retryStateErr == nil {
						if stillBlocked, _ := isTaobaoBlocked(retryURL, retryBody); !stillBlocked {
							persistSessionCookies(ctx, page, model.PlatformTaobao)
						}
					}
				}
			}
		}
	}

	if err := m.waitForManualAuth(ctx, page, model.PlatformTaobao, opts.Headless, isTaobaoBlocked); err != nil {
		return 0, 0, err
	}

	totalFetched := 0
	for pageNum := 1; pageNum <= opts.MaxPages; pageNum++ {
		if ctx.Err() != nil {
			return totalInserted, totalUpdated, ctx.Err()
		}

		if pageNum > 1 {
			if err := m.waitForManualAuth(ctx, page, model.PlatformTaobao, opts.Headless, isTaobaoBlocked); err != nil {
				return totalInserted, totalUpdated, err
			}
		}

		var (
			payloads  [][]byte
			pageItems []model.OrderItem
		)
		if pageNum == 1 && (len(initialItems) > 0 || len(initialPayloads) > 0) {
			payloads = initialPayloads
			pageItems = initialItems
			initialPayloads = nil
			initialItems = nil
		} else {
			payloads, pageItems, _ = waitForParsedPayloads(ctx, collector, 7*time.Second, parseTB)
		}

		hasMoreKnown := false
		hasMore := true
		for _, raw := range payloads {
			if next, ok := parseTaobaoHasNextPage(raw); ok {
				hasMoreKnown = true
				hasMore = next
			}
		}

		// Layer 2: embedded script data or DOM fallback.
		if len(pageItems) == 0 {
			pageItems = extractTaobaoFallback(ctx, page)
		}

		pageItems = stampAndDedupe(model.PlatformTaobao, pageItems)
		if len(pageItems) == 0 {
			if pageNum == 1 {
				// Retry once briefly in case MTOP finished slightly later after auth check.
				var retryPayloads [][]byte
				retryPayloads, pageItems, _ = waitForParsedPayloads(ctx, collector, 3*time.Second, parseTB)
				for _, raw := range retryPayloads {
					if next, ok := parseTaobaoHasNextPage(raw); ok {
						hasMoreKnown = true
						hasMore = next
					}
				}
				if len(pageItems) == 0 {
					pageItems = extractTaobaoFallback(ctx, page)
				}
				pageItems = stampAndDedupe(model.PlatformTaobao, pageItems)
			}
			if len(pageItems) == 0 {
				break
			}
		}

		totalFetched += len(pageItems)

		allKnown := false
		if opts.Incremental {
			known, checkErr := allOrdersExist(model.PlatformTaobao, pageItems, hasOrder)
			if checkErr != nil {
				return totalInserted, totalUpdated, checkErr
			}
			allKnown = known
		}

		if saveBatch != nil {
			ins, upd, saveErr := saveBatch(pageItems)
			if saveErr != nil {
				return totalInserted, totalUpdated, saveErr
			}
			totalInserted += ins
			totalUpdated += upd
		}

		m.send(model.SyncProgressEvent{
			Platform: model.PlatformTaobao,
			Stage:    "syncing",
			Message:  fmt.Sprintf("淘宝第 %d 页已抓取 %d 条商品记录", pageNum, len(pageItems)),
			Page:     pageNum,
			Fetched:  totalFetched,
			Inserted: totalInserted,
			Updated:  totalUpdated,
		})

		if allKnown {
			m.send(model.SyncProgressEvent{
				Platform: model.PlatformTaobao,
				Stage:    "syncing",
				Message:  fmt.Sprintf("淘宝第 %d 页全部订单已在本地，增量同步提前结束", pageNum),
				Page:     pageNum,
				Fetched:  totalFetched,
				Inserted: totalInserted,
				Updated:  totalUpdated,
			})
			break
		}

		if pageNum >= opts.MaxPages || (hasMoreKnown && !hasMore) {
			break
		}

		if err := humanDelay(ctx, 300, 600); err != nil {
			return totalInserted, totalUpdated, err
		}

		collector.reset()
		hasNext, clickErr := clickTaobaoNextPage(ctx, page, pageNum+1)
		if clickErr != nil || !hasNext {
			break
		}
	}

	persistSessionCookies(ctx, page, model.PlatformTaobao)
	return totalInserted, totalUpdated, nil
}

func extractTaobaoFallback(ctx context.Context, page *rod.Page) []model.OrderItem {
	// Fallback 2a: embedded JSON data inside window or <script> tags.
	res, err := page.Context(ctx).Timeout(5 * time.Second).Eval(`() => {
		if (window.data && window.data.mainOrders) {
			return JSON.stringify(window.data);
		}
		const scripts = Array.from(document.querySelectorAll('script'));
		for (const s of scripts) {
			const txt = s.textContent || '';
			if (!txt.includes('mainOrders')) continue;
			const m = txt.match(/var\s+data\s*=\s*JSON\.parse\((['"])([\s\S]*?)\1\)/);
			if (m && m[2]) {
				try { return JSON.parse('"' + m[2] + '"'); } catch (_) {}
			}
			const m2 = txt.match(/var\s+data\s*=\s*(\{[\s\S]*?"mainOrders"[\s\S]*?\});/);
			if (m2 && m2[1]) {
				return m2[1];
			}
		}
		return "";
	}`)
	if err == nil && res != nil && res.Value.Str() != "" {
		if parsed, parseErr := ParseTaobaoJSON([]byte(res.Value.Str())); parseErr == nil && len(parsed) > 0 {
			return parsed
		}
	}

	// Fallback 2b: direct DOM extraction.
	domRes, err := page.Context(ctx).Timeout(5 * time.Second).Eval(`() => {
		const containers = Array.from(document.querySelectorAll('.js-order-container, [data-reactid*="order"]'));
		const out = [];
		for (const el of containers) {
			const idEl = el.querySelector('[data-id]');
			const orderId = (idEl && idEl.getAttribute('data-id')) || '';
			if (!orderId) continue;
			const timeEl = el.querySelector('[class*="create-time"], .bought-wrapper-mod__create-time___yNWVS');
			const shopEl = el.querySelector('a[href*="shop"], [class*="seller"]');
			const statusEl = el.querySelector('[class*="status"] span, .text-mod__link___1rXmw');
			const priceEl = el.querySelector('strong, [class*="price"]');
			const links = Array.from(el.querySelectorAll('a[href*="item.taobao.com"], a[href*="detail.tmall.com"]'));
			const img = el.querySelector('img');
			if (links.length === 0) continue;
			links.forEach((lnk, idx) => {
				const title = (lnk.textContent || '').trim();
				if (!title) return;
				out.push({
					orderId,
					itemIndex: idx,
					title,
					shopName: shopEl ? shopEl.textContent.trim() : '',
					orderTime: timeEl ? timeEl.textContent.trim() : '',
					status: statusEl ? statusEl.textContent.trim() : '',
					priceText: priceEl ? priceEl.textContent.trim() : '',
					imageUrl: img ? (img.getAttribute('src') || '') : '',
					itemUrl: lnk.getAttribute('href') || ''
				});
			});
		}
		return JSON.stringify(out);
	}`)
	if err != nil || domRes == nil || domRes.Value.Str() == "" {
		return nil
	}

	var rawItems []struct {
		OrderID   string `json:"orderId"`
		ItemIndex int    `json:"itemIndex"`
		Title     string `json:"title"`
		ShopName  string `json:"shopName"`
		OrderTime string `json:"orderTime"`
		Status    string `json:"status"`
		PriceText string `json:"priceText"`
		ImageURL  string `json:"imageUrl"`
		ItemURL   string `json:"itemUrl"`
	}
	if err := json.Unmarshal([]byte(domRes.Value.Str()), &rawItems); err != nil {
		return nil
	}

	items := make([]model.OrderItem, 0, len(rawItems))
	for _, r := range rawItems {
		amt := parsePrice(r.PriceText)
		items = append(items, model.OrderItem{
			Platform:    model.PlatformTaobao,
			OrderID:     r.OrderID,
			ItemIndex:   r.ItemIndex,
			Title:       r.Title,
			ShopName:    r.ShopName,
			Price:       amt,
			TotalAmount: amt,
			Quantity:    1,
			Status:      r.Status,
			OrderTime:   r.OrderTime,
			ImageURL:    normalizeURL(r.ImageURL),
			ItemURL:     normalizeURL(r.ItemURL),
			OrderURL:    fmt.Sprintf("https://trade.taobao.com/trade/detail/trade_order_detail.htm?biz_order_id=%s", r.OrderID),
		})
	}
	return items
}

func clickTaobaoNextPage(ctx context.Context, page *rod.Page, targetPage int) (bool, error) {
	res, err := page.Context(ctx).Timeout(5*time.Second).Eval(`(targetPage) => {
		const selectors = [
			'li.ant-pagination-next:not(.ant-pagination-disabled) button',
			'li.ant-pagination-next:not(.ant-pagination-disabled)',
			'li.ant-pagination-item-' + targetPage + ' a',
			'li.pagination-next:not(.pagination-disabled)',
			'button.next-next:not([disabled])',
			'.pagination-next:not(.pagination-disabled)',
			'a.page-next:not(.disabled)'
		];
		for (const sel of selectors) {
			const el = document.querySelector(sel);
			if (el) {
				el.scrollIntoView({ behavior: 'instant', block: 'center' });
				el.click();
				return true;
			}
		}
		const buttons = Array.from(document.querySelectorAll('button, a, li'));
		for (const btn of buttons) {
			const txt = (btn.textContent || '').trim();
			if (txt === '下一页' && !btn.disabled && !btn.classList.contains('ant-pagination-disabled') && !btn.classList.contains('pagination-disabled') && !btn.classList.contains('disabled')) {
				btn.scrollIntoView({ behavior: 'instant', block: 'center' });
				btn.click();
				return true;
			}
		}
		return false;
	}`, targetPage)
	if err != nil || res == nil {
		return false, err
	}
	return res.Value.Bool(), nil
}
