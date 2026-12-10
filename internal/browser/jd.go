package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"golang.org/x/net/html"

	"buytrace/internal/model"
)

const (
	jdOrdersURL     = "https://order.jd.com/center/list.action"
	jdAFSRepairsURL = "https://myjd.jd.com/afs/list/allRepairs.action"
)

func isJDAPIURL(u string) bool {
	lower := strings.ToLower(u)
	if strings.Contains(lower, "pcorder_center_list") {
		return true
	}
	return strings.Contains(lower, "order.jd.com") &&
		(strings.Contains(lower, "orderlist") ||
			strings.Contains(lower, "getorderlist") ||
			strings.Contains(lower, "newlist"))
}

func isJDBlocked(urlStr, bodyText string) (bool, string) {
	lowerURL := strings.ToLower(urlStr)
	if strings.Contains(lowerURL, "passport.jd.com") || strings.Contains(lowerURL, "login.jd.com") {
		return true, "京东登录页面"
	}
	if strings.Contains(lowerURL, "cfe.m.jd.com") ||
		strings.Contains(lowerURL, "safe.jd.com") ||
		strings.Contains(lowerURL, "captcha") ||
		strings.Contains(lowerURL, "verify") {
		return true, "京东安全验证"
	}
	if strings.Contains(bodyText, "京东登录") ||
		strings.Contains(bodyText, "扫码登录") ||
		strings.Contains(bodyText, "向右滑动完成拼图") ||
		strings.Contains(bodyText, "安全验证") {
		return true, "登录或滑块验证"
	}
	return false, ""
}

// ParseJDHTML parses JD order list HTML (order.jd.com/center/list.action) using golang.org/x/net/html.
// It extracts each order tbody[id^="tb-"] and its line items from tr.tr-bd rows.
func ParseJDHTML(htmlStr string) ([]model.OrderItem, error) {
	doc, err := html.Parse(strings.NewReader(htmlStr))
	if err != nil {
		return nil, fmt.Errorf("parse jd html: %w", err)
	}

	var tbodies []*html.Node
	walkHTML(doc, func(n *html.Node) bool {
		if n.Type == html.ElementNode && n.Data == "tbody" {
			if strings.HasPrefix(getAttr(n, "id"), "tb-") {
				tbodies = append(tbodies, n)
				return false
			}
		}
		return true
	})

	items := make([]model.OrderItem, 0, len(tbodies))
	for _, tb := range tbodies {
		orderID := strings.TrimSpace(strings.TrimPrefix(getAttr(tb, "id"), "tb-"))
		if orderID == "" {
			if numLink := findFirst(tb, func(n *html.Node) bool {
				return n.Type == html.ElementNode && n.Data == "a" && hasAncestorClass(n, "number")
			}); numLink != nil {
				orderID = strings.TrimSpace(extractText(numLink))
			}
		}
		if orderID == "" {
			continue
		}

		orderTime := ""
		if dt := findFirst(tb, func(n *html.Node) bool {
			return n.Type == html.ElementNode && n.Data == "span" && hasClass(n, "dealtime")
		}); dt != nil {
			orderTime = strings.TrimSpace(extractText(dt))
			if orderTime == "" {
				orderTime = strings.TrimSpace(getAttr(dt, "title"))
			}
		}

		shopName := ""
		if shopNode := findFirst(tb, func(n *html.Node) bool {
			return n.Type == html.ElementNode &&
				(hasClass(n, "shop-txt") || hasClass(n, "order-shop") || hasClass(n, "shop-name"))
		}); shopNode != nil {
			shopName = cleanWhitespace(extractText(shopNode))
			if shopName == "" {
				shopName = strings.TrimSpace(getAttr(shopNode, "title"))
			}
		}
		if shopName == "" {
			shopName = "京东自营"
		}

		totalAmount := 0.0
		if amtNode := findFirst(tb, func(n *html.Node) bool {
			return n.Type == html.ElementNode && n.Data == "div" && hasClass(n, "amount")
		}); amtNode != nil {
			totalAmount = parsePrice(extractText(amtNode))
		}

		status := ""
		if statusNode := findFirst(tb, func(n *html.Node) bool {
			return n.Type == html.ElementNode && n.Data == "span" && hasClass(n, "order-status")
		}); statusNode != nil {
			status = cleanWhitespace(extractText(statusNode))
		}

		orderURL := ""
		if link := findFirst(tb, func(n *html.Node) bool {
			if n.Type != html.ElementNode || n.Data != "a" {
				return false
			}
			href := getAttr(n, "href")
			return hasAncestorClass(n, "number") || strings.Contains(href, "details.jd.com")
		}); link != nil {
			orderURL = normalizeURL(getAttr(link, "href"))
		}
		if orderURL == "" {
			orderURL = fmt.Sprintf("https://details.jd.com/normal/item.action?orderid=%s", orderID)
		}

		var rows []*html.Node
		walkHTML(tb, func(n *html.Node) bool {
			if n.Type == html.ElementNode && n.Data == "tr" && hasClass(n, "tr-bd") {
				rows = append(rows, n)
				return false
			}
			return true
		})

		var orderItems []model.OrderItem
		for idx, row := range rows {
			title, itemURL := extractJDItemTitleAndURL(row)
			if title == "" {
				continue
			}

			imgURL := extractJDImageURL(row)
			qty := 1
			if qtyNode := findFirst(row, func(n *html.Node) bool {
				return n.Type == html.ElementNode && hasClass(n, "goods-number")
			}); qtyNode != nil {
				qty = parseQuantity(extractText(qtyNode))
			}

			sku := ""
			if skuNode := findFirst(row, func(n *html.Node) bool {
				return n.Type == html.ElementNode && (hasClass(n, "p-extra") || hasClass(n, "sku-info"))
			}); skuNode != nil {
				sku = cleanWhitespace(extractText(skuNode))
			}

			price := 0.0
			if priceNode := findFirst(row, func(n *html.Node) bool {
				return n.Type == html.ElementNode && hasClass(n, "goods-price")
			}); priceNode != nil {
				price = parsePrice(extractText(priceNode))
			}

			orderItems = append(orderItems, model.OrderItem{
				Platform:    model.PlatformJD,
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

		// If single-item order lacks per-item price, derive unit price from order total.
		if len(orderItems) == 1 && orderItems[0].Price == 0 && totalAmount > 0 {
			orderItems[0].Price = roundCurrency(totalAmount / float64(orderItems[0].Quantity))
		}
		items = append(items, orderItems...)
	}

	return items, nil
}

func extractJDItemTitleAndURL(row *html.Node) (string, string) {
	// Prefer link inside .p-name or .goods-item.
	link := findFirst(row, func(n *html.Node) bool {
		if n.Type != html.ElementNode || n.Data != "a" {
			return false
		}
		if hasAncestorClass(n, "p-name") {
			return true
		}
		if hasClass(n, "a-link") && hasAncestorClass(n, "goods-item") {
			return true
		}
		return false
	})
	if link == nil {
		link = findFirst(row, func(n *html.Node) bool {
			if n.Type != html.ElementNode || n.Data != "a" {
				return false
			}
			return hasAncestorClass(n, "goods-item") && cleanWhitespace(extractText(n)) != ""
		})
	}
	if link == nil {
		return "", ""
	}
	title := cleanWhitespace(extractText(link))
	if title == "" {
		title = strings.TrimSpace(getAttr(link, "title"))
	}
	return title, normalizeURL(getAttr(link, "href"))
}

func extractJDImageURL(row *html.Node) string {
	img := findFirst(row, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "img" && (hasAncestorClass(n, "p-img") || hasAncestorClass(n, "goods-item"))
	})
	if img == nil {
		img = findFirst(row, func(n *html.Node) bool {
			return n.Type == html.ElementNode && n.Data == "img"
		})
	}
	if img == nil {
		return ""
	}

	lazy := strings.TrimSpace(getAttr(img, "data-lazy-img"))
	if lazy != "" && !strings.EqualFold(lazy, "done") {
		return normalizeURL(lazy)
	}
	if src := strings.TrimSpace(getAttr(img, "src")); src != "" {
		return normalizeURL(src)
	}
	if dataSrc := strings.TrimSpace(getAttr(img, "data-src")); dataSrc != "" {
		return normalizeURL(dataSrc)
	}
	return ""
}

func walkHTML(n *html.Node, visit func(*html.Node) bool) {
	if n == nil {
		return
	}
	if !visit(n) {
		return
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkHTML(c, visit)
	}
}

func findFirst(root *html.Node, pred func(*html.Node) bool) *html.Node {
	var found *html.Node
	walkHTML(root, func(n *html.Node) bool {
		if found != nil {
			return false
		}
		if pred(n) {
			found = n
			return false
		}
		return true
	})
	return found
}

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, target string) bool {
	cls := getAttr(n, "class")
	if cls == "" {
		return false
	}
	for _, field := range strings.Fields(cls) {
		if field == target {
			return true
		}
	}
	return false
}

func hasAncestorClass(n *html.Node, target string) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.Type == html.ElementNode && hasClass(p, target) {
			return true
		}
	}
	return false
}

func extractText(n *html.Node) string {
	var sb strings.Builder
	walkHTML(n, func(cur *html.Node) bool {
		if cur.Type == html.TextNode {
			sb.WriteString(cur.Data)
		}
		return true
	})
	return sb.String()
}

func cleanWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// ParseJDJSON parses JD order list JSON payloads from 2026 api.m.jd.com (pcorder_center_list)
// as well as legacy order.jd.com XHR JSON responses, returning items and totalNum when reported.
func ParseJDJSON(raw []byte) ([]model.OrderItem, int, error) {
	cleaned := trimJSONP(raw)
	if len(strings.TrimSpace(string(cleaned))) == 0 {
		return nil, 0, fmt.Errorf("empty jd json")
	}

	var root struct {
		Data struct {
			TotalNum  int          `json:"totalNum"`
			OrderList []jdAPIOrder `json:"orderList"`
			// Note: parentOrderList only carries split-order parent headers with no wareList;
			// all real child orders appear in orderList, so parentOrderList is intentionally ignored.
		} `json:"data"`
		OrderList []jdLegacyOrder `json:"orderList"`
	}
	if err := json.Unmarshal(cleaned, &root); err != nil {
		return nil, 0, err
	}

	var items []model.OrderItem
	if len(root.Data.OrderList) > 0 {
		seen := make(map[string]struct{}, len(root.Data.OrderList))
		for _, o := range root.Data.OrderList {
			orderID := strings.TrimSpace(o.OrderID.String())
			if orderID == "" {
				continue
			}
			if _, dup := seen[orderID]; dup {
				continue
			}
			seen[orderID] = struct{}{}

			shopName := strings.TrimSpace(o.ShopInfo.ShopName)
			if shopName == "" {
				shopName = "京东自营"
			}
			var totalAmt float64
			if strings.TrimSpace(o.ItemPayInfo.ShouldPay.String()) != "" {
				totalAmt = parsePrice(o.ItemPayInfo.ShouldPay.String())
			} else if strings.TrimSpace(o.ItemPayInfo.TotalPrice.String()) != "" {
				totalAmt = parsePrice(o.ItemPayInfo.TotalPrice.String())
			} else {
				totalAmt = parsePrice(o.ItemPayInfo.Price.String())
			}
			orderURL := normalizeURL(o.ItemDetail.ItemURL)
			if orderURL == "" {
				orderURL = fmt.Sprintf("https://details.jd.com/normal/item.action?orderid=%s", orderID)
			}
			status := strings.TrimSpace(o.StatusInfo.OrderStateName)
			orderTime := strings.TrimSpace(o.DateSubmit)
			var deliveryHint string
			for _, cand := range []string{
				o.ExpectArrivalTime,
				o.StatusInfo.ExpectArrivalTime,
				o.DeliveryTime,
				o.StatusInfo.DeliveryTime,
				o.PromiseTime,
				o.StatusInfo.OrderStateTip,
			} {
				if cleaned := model.SanitizeDeliveryHint(cand); cleaned != "" && cleaned != status {
					deliveryHint = cleaned
					break
				}
			}
			parentID := strings.TrimSpace(o.ParentID.String())
			if parentID == "0" || parentID == orderID {
				parentID = ""
			}
			var zeroOrderKind, originOrderID string
			if totalAmt <= 0 {
				if o.OrderType == 69 {
					zeroOrderKind = "exchange"
					originOrderID = parentID
					if status == "" {
						status = "换货补发"
					}
				} else if strings.Contains(strings.ToLower(orderURL), "weixiu.jd.com") {
					zeroOrderKind = "service"
					if status == "" {
						status = "售后维修"
					}
				}
			}

			prov := strings.TrimSpace(o.ConsigneeInfo.ProvinceName)
			city := strings.TrimSpace(o.ConsigneeInfo.CityName)
			dist := strings.TrimSpace(o.ConsigneeInfo.CountyName)
			if (prov == "" || city == "" || dist == "") && strings.TrimSpace(o.ConsigneeInfo.Address) != "" {
				p2, c2, d2 := parseCoarseRegionFromAddress(o.ConsigneeInfo.Address)
				if prov == "" {
					prov = p2
				}
				if city == "" {
					city = c2
				}
				if dist == "" {
					dist = d2
				}
			}
			addrFP, addrRegion, addrRecipient := model.ComputeAddressFingerprint(
				prov, city, dist,
				o.ConsigneeInfo.Address,
				o.ConsigneeInfo.CustomerName,
				o.ConsigneeInfo.Mobile,
			)

			var orderItems []model.OrderItem
			var nonGiftIndices []int
			for idx, w := range o.WareList {
				title := strings.TrimSpace(w.Name)
				if title == "" {
					continue
				}
				qty := parseQuantity(w.Num.String())
				imgURL := normalizeURL(w.ImgPath)
				if imgURL == "" && strings.TrimSpace(w.ImgPathPostfix) != "" {
					postfix := strings.TrimLeft(strings.TrimSpace(w.ImgPathPostfix), "/")
					imgURL = "https://img10.360buyimg.com/n2/" + postfix
				}
				itemURL := normalizeURL(w.WareURL)
				if itemURL == "" {
					if pid := strings.TrimSpace(w.ProductID.String()); pid != "" && pid != "0" {
						itemURL = fmt.Sprintf("https://item.jd.com/%s.html", pid)
					}
				}

				if !w.GiftWare && w.WareType != 2 {
					nonGiftIndices = append(nonGiftIndices, len(orderItems))
				}
				orderItems = append(orderItems, model.OrderItem{
					Platform:         model.PlatformJD,
					OrderID:          orderID,
					ItemIndex:        idx,
					Title:            title,
					ShopName:         shopName,
					TotalAmount:      totalAmt,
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
					ZeroOrderKind:    zeroOrderKind,
					OriginOrderID:    originOrderID,
				})
			}
			// When an order has exactly 1 non-gift item (even if bundled with free gift wares),
			// derive its unit price from totalAmt while leaving free gifts at Price = 0.
			if len(nonGiftIndices) == 1 && totalAmt > 0 {
				paidIdx := nonGiftIndices[0]
				orderItems[paidIdx].Price = roundCurrency(totalAmt / float64(orderItems[paidIdx].Quantity))
			}
			items = append(items, orderItems...)
		}
		return items, root.Data.TotalNum, nil
	}

	// Legacy XHR JSON shape fallback.
	for _, o := range root.OrderList {
		orderID := strings.TrimSpace(o.OrderID.String())
		if orderID == "" {
			continue
		}
		shopName := strings.TrimSpace(o.ShopName)
		if shopName == "" {
			shopName = "京东自营"
		}
		var totalAmt float64
		if strings.TrimSpace(o.ShouldPay.String()) != "" {
			totalAmt = parsePrice(o.ShouldPay.String())
		} else {
			totalAmt = parsePrice(o.TotalPrice.String())
		}
		orderURL := fmt.Sprintf("https://details.jd.com/normal/item.action?orderid=%s", orderID)

		for idx, w := range o.OrderWareList {
			title := strings.TrimSpace(w.WareName)
			if title == "" {
				continue
			}
			qty := parseQuantity(w.Num.String())
			price := parsePrice(w.Price.String())
			if price == 0 && len(o.OrderWareList) == 1 && totalAmt > 0 {
				price = roundCurrency(totalAmt / float64(qty))
			}
			itemURL := ""
			if wareID := strings.TrimSpace(w.WareID.String()); wareID != "" {
				itemURL = fmt.Sprintf("https://item.jd.com/%s.html", wareID)
			}
			items = append(items, model.OrderItem{
				Platform:    model.PlatformJD,
				OrderID:     orderID,
				ItemIndex:   idx,
				Title:       title,
				ShopName:    shopName,
				Price:       price,
				TotalAmount: totalAmt,
				Quantity:    qty,
				Status:      strings.TrimSpace(o.OrderStatus),
				OrderTime:   strings.TrimSpace(o.OrderTime),
				ImageURL:    normalizeURL(w.ImageURL),
				ItemURL:     itemURL,
				OrderURL:    orderURL,
			})
		}
	}
	return items, 0, nil
}

type jdAPIOrder struct {
	OrderID           flexString `json:"orderId"`
	ParentID          flexString `json:"parentId"`
	OrderType         int        `json:"orderType"`
	DateSubmit        string     `json:"dateSubmit"`
	ExpectArrivalTime string     `json:"expectArrivalTime"`
	DeliveryTime      string     `json:"deliveryTime"`
	PromiseTime       string     `json:"promiseTime"`
	ItemPayInfo       struct {
		Price      flexString `json:"price"`
		TotalPrice flexString `json:"totalPrice"`
		ShouldPay  flexString `json:"shouldPay"`
	} `json:"itemPayInfo"`
	ItemDetail struct {
		ItemURL string `json:"itemUrl"`
	} `json:"itemDetail"`
	StatusInfo struct {
		OrderStateName    string `json:"orderStateName"`
		OrderStateTip     string `json:"orderStateTip"`
		ExpectArrivalTime string `json:"expectArrivalTime"`
		DeliveryTime      string `json:"deliveryTime"`
	} `json:"statusInfo"`
	ShopInfo struct {
		ShopName string `json:"shopName"`
	} `json:"shopInfo"`
	ConsigneeInfo struct {
		CustomerName string `json:"customerName"`
		Mobile       string `json:"mobile"`
		Address      string `json:"address"`
		ProvinceName string `json:"provinceName"`
		CityName     string `json:"cityName"`
		CountyName   string `json:"countyName"`
	} `json:"consigneeInfo"`
	WareList []struct {
		Name           string     `json:"name"`
		Num            flexString `json:"num"`
		ProductID      flexString `json:"productId"`
		ImgPath        string     `json:"imgPath"`
		ImgPathPostfix string     `json:"imgPathPostfix"`
		WareURL        string     `json:"wareUrl"`
		GiftWare       bool       `json:"giftWare"`
		WareType       int        `json:"wareType"`
	} `json:"wareList"`
}

type jdLegacyOrder struct {
	OrderID       flexString `json:"orderId"`
	OrderTime     string     `json:"orderTime"`
	ShopName      string     `json:"shopName"`
	ShouldPay     flexString `json:"shouldPay"`
	TotalPrice    flexString `json:"totalPrice"`
	OrderStatus   string     `json:"orderStatusName"`
	OrderWareList []struct {
		WareName string     `json:"wareName"`
		ImageURL string     `json:"imageUrl"`
		WareID   flexString `json:"wareId"`
		Num      flexString `json:"num"`
		Price    flexString `json:"price"`
	} `json:"orderWareList"`
}

var (
	reJDProvincePrefix = regexp.MustCompile(`^(北京|上海|天津|重庆|河北|山西|辽宁|吉林|黑龙江|江苏|浙江|安徽|福建|江西|山东|河南|湖北|湖南|广东|海南|四川|贵州|云南|陕西|甘肃|青海|台湾|内蒙古|广西|西藏|宁夏|新疆|香港|澳门)(?:省|市|壮族自治区|回族自治区|维吾尔自治区|自治区|特别行政区)?`)
	reJDCityPrefix     = regexp.MustCompile(`^([\p{Han}]{2,10}?(?:自治州|地区|盟|市))`)
	reJDDistrictPrefix = regexp.MustCompile(`^([\p{Han}]{2,10}?(?:新区|区|县|旗|市))`)
)

// parseCoarseRegionFromAddress extracts only coarse province/city/district prefixes from an address
// string, discarding any street, road, residential compound, or building details.
func parseCoarseRegionFromAddress(addr string) (province, city, district string) {
	compact := strings.Join(strings.Fields(strings.TrimSpace(addr)), "")
	if compact == "" {
		return "", "", ""
	}

	rest := compact
	if m := reJDProvincePrefix.FindString(rest); m != "" {
		province = m
		rest = strings.TrimPrefix(rest, m)
		// Handle repeated municipality name like "北京市北京市朝阳区..."
		if base := strings.TrimSuffix(province, "市"); base != province {
			rest = strings.TrimPrefix(rest, province)
		}
	}

	if m := reJDCityPrefix.FindString(rest); m != "" {
		city = m
		rest = strings.TrimPrefix(rest, m)
	}

	if m := reJDDistrictPrefix.FindString(rest); m != "" {
		isCompound := strings.HasSuffix(m, "小区") ||
			strings.HasSuffix(m, "社区") ||
			strings.HasSuffix(m, "园区") ||
			strings.HasSuffix(m, "工业区") ||
			strings.HasSuffix(m, "风景区")
		if !isCompound {
			district = m
		}
	}
	return province, city, district
}

// JDAFSRepairRecord represents one active after-sales service row parsed from
// https://myjd.jd.com/afs/list/allRepairs.action.
type JDAFSRepairRecord struct {
	AFSServiceID string
	OrderID      string
	WareID       string
	AFSState     string
}

// JDAFSOpEntry represents the per-ware operation flags returned by
// /afs/ajax/getOrderAfsServiceOp.action?checkPin=&orderId=<oid>.
type JDAFSOpEntry struct {
	Refund string `json:"refund"`
	Track  string `json:"track"`
}

var (
	reJDItemURLWareID = regexp.MustCompile(`item\.jd\.com/(\d+)`)
	reDigitsOnly      = regexp.MustCompile(`^\d{6,}$`)
)

// ParseJDAFSRepairsHTML parses JD's myjd.jd.com/afs/list/allRepairs.action HTML table
// (table.tb-void.tb-top), returning non-cancelled after-sales records and whether a next page exists.
func ParseJDAFSRepairsHTML(htmlStr string) (records []JDAFSRepairRecord, hasNext bool, err error) {
	doc, err := html.Parse(strings.NewReader(htmlStr))
	if err != nil {
		return nil, false, fmt.Errorf("parse jd afs repairs html: %w", err)
	}

	table := findFirst(doc, func(n *html.Node) bool {
		return n.Type == html.ElementNode && n.Data == "table" && hasClass(n, "tb-void") && hasClass(n, "tb-top")
	})
	if table == nil {
		table = findFirst(doc, func(n *html.Node) bool {
			return n.Type == html.ElementNode && n.Data == "table" && hasClass(n, "tb-void")
		})
	}

	if table != nil {
		var rows []*html.Node
		walkHTML(table, func(n *html.Node) bool {
			if n.Type == html.ElementNode && n.Data == "tr" {
				rows = append(rows, n)
				return false
			}
			return true
		})

		seen := make(map[string]struct{})
		for _, tr := range rows {
			// Skip header rows containing <th>.
			if findFirst(tr, func(n *html.Node) bool {
				return n.Type == html.ElementNode && n.Data == "th"
			}) != nil {
				continue
			}

			var tds []*html.Node
			for c := tr.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.ElementNode && c.Data == "td" {
					tds = append(tds, c)
				}
			}
			if len(tds) < 4 {
				continue
			}

			var rec JDAFSRepairRecord
			// Scan links in the row for structured IDs (afsServiceId, orderId, wareId, item.jd.com/<wareId>).
			walkHTML(tr, func(n *html.Node) bool {
				if n.Type != html.ElementNode || n.Data != "a" {
					return true
				}
				href := strings.TrimSpace(getAttr(n, "href"))
				if href == "" {
					return true
				}
				if rec.WareID == "" {
					if m := reJDItemURLWareID.FindStringSubmatch(href); len(m) == 2 {
						rec.WareID = m[1]
					}
				}
				if parsed, parseErr := url.Parse(href); parseErr == nil {
					q := parsed.Query()
					if rec.AFSServiceID == "" {
						for _, k := range []string{"afsServiceId", "afsserviceid", "serviceId"} {
							if v := strings.TrimSpace(q.Get(k)); v != "" {
								rec.AFSServiceID = v
								break
							}
						}
					}
					if rec.OrderID == "" {
						for _, k := range []string{"orderId", "orderid"} {
							if v := strings.TrimSpace(q.Get(k)); v != "" {
								rec.OrderID = v
								break
							}
						}
					}
					if rec.WareID == "" {
						for _, k := range []string{"wareId", "wareid", "skuId"} {
							if v := strings.TrimSpace(q.Get(k)); v != "" {
								rec.WareID = v
								break
							}
						}
					}
				}
				return true
			})

			// Positional fallbacks for standard JD allRepairs columns:
			// [0]: afsServiceId, [1]: orderId, [2]: product/ware, [3]: applyTime, [4]: afsState, [5]: ops
			if rec.AFSServiceID == "" {
				cand := cleanWhitespace(extractText(tds[0]))
				if reDigitsOnly.MatchString(cand) {
					rec.AFSServiceID = cand
				}
			}
			if rec.OrderID == "" {
				cand := cleanWhitespace(extractText(tds[1]))
				if reDigitsOnly.MatchString(cand) {
					rec.OrderID = cand
				}
			}
			if len(tds) >= 5 {
				rec.AFSState = cleanWhitespace(extractText(tds[4]))
			} else if len(tds) == 4 {
				rec.AFSState = cleanWhitespace(extractText(tds[3]))
			}

			if rec.OrderID == "" {
				continue
			}
			// Skip cancelled after-sales service records (e.g. "服务单取消").
			if strings.Contains(rec.AFSState, "取消") {
				continue
			}

			dedupeKey := rec.AFSServiceID
			if dedupeKey == "" {
				dedupeKey = rec.OrderID + "|" + rec.WareID
			}
			if _, dup := seen[dedupeKey]; dup {
				continue
			}
			seen[dedupeKey] = struct{}{}
			records = append(records, rec)
		}
	}

	// Detect enabled next-page link in JD's GBK paginator.
	nextLink := findFirst(doc, func(n *html.Node) bool {
		if n.Type != html.ElementNode || n.Data != "a" {
			return false
		}
		if hasClass(n, "next-disabled") || hasClass(n, "disabled") || hasClass(n, "ui-page-disabled") {
			return false
		}
		href := strings.TrimSpace(getAttr(n, "href"))
		if href == "" || strings.HasPrefix(strings.ToLower(href), "javascript:") || href == "#" {
			return false
		}
		txt := cleanWhitespace(extractText(n))
		return hasClass(n, "next") || strings.Contains(txt, "下一页")
	})
	hasNext = nextLink != nil

	return records, hasNext, nil
}

// ParseJDAFSOpJSON parses the JSON response from
// /afs/ajax/getOrderAfsServiceOp.action?checkPin=&orderId=<oid>, keyed by wareId.
func ParseJDAFSOpJSON(raw []byte) (map[string]JDAFSOpEntry, error) {
	cleaned := trimJSONP(raw)
	if len(strings.TrimSpace(string(cleaned))) == 0 {
		return nil, fmt.Errorf("empty jd afs op json")
	}
	var rawMap map[string]struct {
		Refund flexString `json:"refund"`
		Track  flexString `json:"track"`
	}
	if err := json.Unmarshal(cleaned, &rawMap); err != nil {
		return nil, fmt.Errorf("parse jd afs op json: %w", err)
	}
	out := make(map[string]JDAFSOpEntry, len(rawMap))
	for wareID, v := range rawMap {
		id := strings.TrimSpace(wareID)
		if id == "" {
			continue
		}
		out[id] = JDAFSOpEntry{
			Refund: strings.TrimSpace(v.Refund.String()),
			Track:  strings.TrimSpace(v.Track.String()),
		}
	}
	return out, nil
}

// ParseJDAFSFinanceNoRefund reports whether financeInfoList.action HTML explicitly states "无退款"
// without any completed or in-progress refund status.
func ParseJDAFSFinanceNoRefund(htmlStr string) bool {
	if strings.Contains(htmlStr, "退款完成") || strings.Contains(htmlStr, "退款中") || strings.Contains(htmlStr, "已退款") {
		return false
	}
	return strings.Contains(htmlStr, "无退款")
}

// ParseJDAFSFinanceConfirmedRefund reports whether financeInfoList.action HTML explicitly
// confirms a completed or in-progress refund (used to verify legacy AFS rows whose
// getOrderAfsServiceOp entry no longer exposes the "refund" key, e.g. {"show":"<oid>"}).
func ParseJDAFSFinanceConfirmedRefund(htmlStr string) bool {
	if strings.Contains(htmlStr, "暂时无退款信息") {
		return false
	}
	return strings.Contains(htmlStr, "退款完成") || strings.Contains(htmlStr, "退款中") || strings.Contains(htmlStr, "已退款")
}

func isValidJDOrderListPayload(raw []byte) bool {
	cleaned := trimJSONP(raw)
	var probe struct {
		Data *struct {
			TotalNum  *int             `json:"totalNum"`
			OrderList *json.RawMessage `json:"orderList"`
		} `json:"data"`
		OrderList *json.RawMessage `json:"orderList"`
	}
	if err := json.Unmarshal(cleaned, &probe); err != nil {
		return false
	}
	if probe.Data != nil && (probe.Data.OrderList != nil || probe.Data.TotalNum != nil) {
		return true
	}
	return probe.OrderList != nil
}

func isJDPhraseInfoURL(u string) bool {
	return strings.Contains(strings.ToLower(u), "pcorder_center_queryorderphraseinfo")
}

// JDLogisticsInfo holds parsed pickup code, pickup station, ETA date, and delivery hint
// extracted from JD's pcorder_center_queryOrderPhraseInfo timeline batch API.
type JDLogisticsInfo struct {
	PickupCode    string
	PickupStation string
	ETADate       string
	DeliveryHint  string
}

// ParseJDPhraseInfoJSON parses pcorder_center_queryOrderPhraseInfo (QUERY_ORDER_LIST_TIMELINES)
// JSON responses into per-order JDLogisticsInfo records.
func ParseJDPhraseInfoJSON(raw []byte, now time.Time) map[string]JDLogisticsInfo {
	cleaned := trimJSONP(raw)
	if len(strings.TrimSpace(string(cleaned))) == 0 {
		return nil
	}
	var root struct {
		Data []struct {
			OrderID         flexString `json:"orderId"`
			OperationRemark string     `json:"operationRemark"`
			PhraseStatus    []struct {
				PhraseContent string `json:"phraseContent"`
				PhraseStatus  string `json:"phraseStatus"`
			} `json:"phraseStatus"`
		} `json:"data"`
	}
	if err := json.Unmarshal(cleaned, &root); err != nil || len(root.Data) == 0 {
		return nil
	}

	out := make(map[string]JDLogisticsInfo, len(root.Data))
	for _, entry := range root.Data {
		oid := strings.TrimSpace(entry.OrderID.String())
		if oid == "" {
			continue
		}
		var texts []string
		var primaryStatus string
		var primaryContent string
		for _, ps := range entry.PhraseStatus {
			c := strings.TrimSpace(ps.PhraseContent)
			st := strings.TrimSpace(ps.PhraseStatus)
			if c != "" {
				texts = append(texts, c)
				if primaryContent == "" {
					primaryContent = c
				}
			}
			if st != "" && primaryStatus == "" {
				primaryStatus = st
			}
		}
		remark := strings.TrimSpace(entry.OperationRemark)
		if remark != "" {
			texts = append(texts, remark)
		}

		pickupCode := model.ExtractPickupCode(texts...)
		pickupStation := model.ExtractPickupStation(texts...)
		etaDate := ""
		for _, t := range texts {
			if eta := model.ParseETADate(t, now); eta != "" {
				etaDate = eta
				break
			}
		}

		deliveredHint := model.ExtractDeliveredHint(texts...)
		hint := ""
		switch {
		case pickupCode != "":
			if primaryStatus != "" {
				hint = primaryStatus
			} else {
				hint = "待取件"
			}
		case deliveredHint != "":
			hint = deliveredHint
		case primaryStatus != "" && primaryStatus != "已完成" && primaryStatus != "已取消":
			hint = primaryStatus
			if primaryContent != "" && !strings.Contains(primaryContent, "取件码") && len([]rune(primaryContent)) <= 20 {
				hint = primaryContent
			}
		}

		if pickupCode != "" || pickupStation != "" || etaDate != "" || hint != "" {
			out[oid] = JDLogisticsInfo{
				PickupCode:    pickupCode,
				PickupStation: pickupStation,
				ETADate:       etaDate,
				DeliveryHint:  model.SanitizeDeliveryHint(hint),
			}
		}
	}
	return out
}

// ParseJDTraceJSON parses JD's pcdetail_traceMultiPackage JSON payload, extracting
// structured locker/station pickup codes from orderTrackShowList[].virtualNumber
// (where virtualNumberText contains "取件码"/"提货码"/"自提码"), pickup station names
// from orderCarriageInfo.carrier or trace content, and doorstep delivery hints / ETA.
func ParseJDTraceJSON(raw []byte, now time.Time) JDLogisticsInfo {
	cleaned := trimJSONP(raw)
	if len(strings.TrimSpace(string(cleaned))) == 0 {
		return JDLogisticsInfo{}
	}
	var root struct {
		MultiPackageTrackInfoList []struct {
			TrackGroupInfo struct {
				OrderCarriageInfo struct {
					Carrier string `json:"carrier"`
				} `json:"orderCarriageInfo"`
				OrderTrackShowList []struct {
					Content           string     `json:"Content"`
					StatusName        string     `json:"StatusName"`
					VirtualNumber     flexString `json:"virtualNumber"`
					VirtualNumberText string     `json:"virtualNumberText"`
				} `json:"orderTrackShowList"`
			} `json:"trackGroupInfo"`
		} `json:"multiPackageTrackInfoList"`
	}
	if err := json.Unmarshal(cleaned, &root); err != nil || len(root.MultiPackageTrackInfoList) == 0 {
		return JDLogisticsInfo{}
	}

	var pickupCode, pickupStation, etaDate, deliveredHint, latestStatus string
	for _, mp := range root.MultiPackageTrackInfoList {
		tg := mp.TrackGroupInfo
		if pickupStation == "" {
			pickupStation = model.ExtractPickupStation(tg.OrderCarriageInfo.Carrier)
		}
		tracks := tg.OrderTrackShowList
		// Walk newest -> oldest so the latest delivery stage and pickup code win.
		for i := len(tracks) - 1; i >= 0; i-- {
			tr := tracks[i]
			if latestStatus == "" && strings.TrimSpace(tr.StatusName) != "" {
				latestStatus = strings.TrimSpace(tr.StatusName)
			}
			vNum := strings.TrimSpace(tr.VirtualNumber.String())
			vText := strings.TrimSpace(tr.VirtualNumberText)
			if pickupCode == "" && vNum != "" &&
				(strings.Contains(vText, "取件码") || strings.Contains(vText, "提货码") || strings.Contains(vText, "自提码") || strings.Contains(vText, "取货码")) {
				pickupCode = vNum
			}
			if pickupCode == "" && tr.Content != "" {
				pickupCode = model.ExtractPickupCode(tr.Content)
			}
			if pickupStation == "" && tr.Content != "" {
				pickupStation = model.ExtractPickupStation(tr.Content)
			}
			if deliveredHint == "" && i == len(tracks)-1 && tr.Content != "" {
				deliveredHint = model.ExtractDeliveredHint(tr.Content)
			}
			if etaDate == "" && deliveredHint == "" && pickupCode == "" && tr.Content != "" {
				etaDate = model.ParseETADate(tr.Content, now)
			}
		}
	}

	hint := ""
	switch {
	case pickupCode != "":
		hint = "待取件"
	case deliveredHint != "":
		hint = deliveredHint
	case latestStatus != "" && latestStatus != "已完成" && latestStatus != "已取消" && latestStatus != "已下单":
		hint = latestStatus
	}

	return JDLogisticsInfo{
		PickupCode:    strings.TrimSpace(pickupCode),
		PickupStation: strings.TrimSpace(pickupStation),
		ETADate:       strings.TrimSpace(etaDate),
		DeliveryHint:  model.SanitizeDeliveryHint(hint),
	}
}

// enrichJDTraceLogistics fetches JD's lightweight pcdetail_traceMultiPackage JSON API
// in-page (no h5st required) for active & recent-7-day orders missing a pickup code.
// JD's order-list timeline API drops pickup codes once an order flips to 已完成/已签收,
// while pcdetail_traceMultiPackage preserves virtualNumber ("取件码") and locker carrier.
func (m *SyncManager) enrichJDTraceLogistics(ctx context.Context, page *rod.Page, orderIDs []string) int {
	if len(orderIDs) == 0 {
		return 0
	}
	res, err := page.Context(ctx).Timeout(15*time.Second).Eval(`async (orderIds) => {
		const out = {};
		const queue = orderIds.slice();
		const workers = Array.from({ length: Math.min(4, queue.length) }, async () => {
			while (queue.length > 0) {
				const oid = queue.shift();
				try {
					const body = JSON.stringify({orderId: oid, orderType: '0', orderStatus: '18', orderStoreId: '0', pickDate: '0'});
					const url = 'https://api.m.jd.com/api?functionId=pcdetail_traceMultiPackage&appid=details-jd-com&client=pc&clientVersion=1.0.0&loginType=3&t=' + Date.now() + '&body=' + encodeURIComponent(body);
					const resp = await fetch(url, { credentials: 'include' });
					if (!resp.ok) continue;
					const txt = await resp.text();
					if (txt && txt.includes('multiPackageTrackInfoList')) {
						out[oid] = txt;
					}
				} catch (_) {}
			}
		});
		await Promise.all(workers);
		return JSON.stringify(out);
	}`, orderIDs)
	if err != nil || res == nil || res.Value.Str() == "" {
		return 0
	}

	var payloadMap map[string]string
	if err := json.Unmarshal([]byte(res.Value.Str()), &payloadMap); err != nil {
		return 0
	}

	now := time.Now()
	updated := 0
	for oid, raw := range payloadMap {
		info := ParseJDTraceJSON([]byte(raw), now)
		if info.PickupCode == "" && info.PickupStation == "" && info.ETADate == "" && info.DeliveryHint == "" {
			continue
		}
		if n, updErr := m.updateOrderLogistics(
			model.PlatformJD, oid,
			info.PickupCode, info.PickupStation, info.ETADate, info.DeliveryHint,
		); updErr == nil {
			updated += n
		}
	}
	return updated
}

func (m *SyncManager) syncJD(
	ctx context.Context,
	opts model.SyncOptions,
	hasOrder HasOrderFunc,
	saveBatch SaveBatchFunc,
) (totalInserted, totalUpdated int, err error) {
	browser, cleanup, err := LaunchBrowser(ctx, m.ProfileDir(model.PlatformJD), opts.Headless, false)
	if err != nil {
		return 0, 0, err
	}
	defer cleanup()

	page, err := newStealthPage(ctx, browser, false)
	if err != nil {
		return 0, 0, err
	}
	blockHeavyResources(page)

	collector, err := startNetworkCollector(ctx, page, isJDAPIURL)
	if err != nil {
		return 0, 0, err
	}
	defer collector.close()

	phraseCollector, err := startNetworkCollector(ctx, page, isJDPhraseInfoURL)
	if err == nil {
		defer phraseCollector.close()
	}
	jdLogisticsMap := make(map[string]JDLogisticsInfo)
	drainJDPhrases := func(waitIfEmpty bool) {
		if phraseCollector == nil {
			return
		}
		raws := phraseCollector.drainBuffered()
		if len(raws) == 0 && waitIfEmpty {
			raws = phraseCollector.waitBatch(ctx, 2500*time.Millisecond, 200*time.Millisecond)
		}
		now := time.Now()
		for _, raw := range raws {
			for oid, info := range ParseJDPhraseInfoJSON(raw, now) {
				jdLogisticsMap[oid] = info
			}
		}
	}

	type jdWindowSpec struct {
		param string
		label string
	}
	var windows []jdWindowSpec
	if opts.Incremental {
		if opts.MaxPages >= 10 {
			windows = []jdWindowSpec{{param: "2", label: "今年内"}}
		} else {
			windows = []jdWindowSpec{{param: "1", label: "近3个月"}}
		}
	} else {
		curYear := time.Now().Year()
		windows = []jdWindowSpec{
			{param: "2", label: "今年内"},
			{param: strconv.Itoa(curYear - 1), label: fmt.Sprintf("%d年", curYear-1)},
			{param: strconv.Itoa(curYear - 2), label: fmt.Sprintf("%d年", curYear-2)},
			{param: strconv.Itoa(curYear - 3), label: fmt.Sprintf("%d年", curYear-3)},
			{param: strconv.Itoa(curYear - 4), label: fmt.Sprintf("%d年", curYear-4)},
		}
	}

	totalFetched := 0
	totalPagesSynced := 0
	consecutiveEmptyWindows := 0
	traceCheckOIDs := make([]string, 0, 20)
	traceCheckSeen := make(map[string]struct{}, 20)

	for winIdx, win := range windows {
		if ctx.Err() != nil {
			return totalInserted, totalUpdated, ctx.Err()
		}
		if totalPagesSynced >= opts.MaxPages {
			break
		}

		winURL := fmt.Sprintf("%s?d=%s", jdOrdersURL, win.param)
		m.send(model.SyncProgressEvent{
			Platform: model.PlatformJD,
			Stage:    "navigating",
			Message:  fmt.Sprintf("正在打开京东订单页（%s）...", win.label),
			Fetched:  totalFetched,
			Inserted: totalInserted,
			Updated:  totalUpdated,
		})

		// Scope knownTotalOrders and seenOrders strictly per ?d= window.
		knownTotalOrders := 0
		seenOrders := make(map[string]struct{})
		parseJD := func(raw []byte) ([]model.OrderItem, bool) {
			parsed, totalNum, parseErr := ParseJDJSON(raw)
			if totalNum > knownTotalOrders {
				knownTotalOrders = totalNum
			}
			if parseErr != nil {
				return nil, false
			}
			if len(parsed) > 0 {
				return parsed, true
			}
			return nil, isValidJDOrderListPayload(raw)
		}

		collector.reset()
		if err := page.Navigate(winURL); err != nil {
			if winIdx == 0 {
				return 0, 0, fmt.Errorf("打开京东订单页失败: %w", err)
			}
			continue
		}

		initialPayloads, initialItems, initialValid := waitForParsedPayloads(ctx, collector, 10*time.Second, parseJD)

		if err := m.waitForManualAuth(ctx, page, model.PlatformJD, opts.Headless, isJDBlocked); err != nil {
			return totalInserted, totalUpdated, err
		}

		// On Page 1 of the first window, if pcorder_center_list failed/timed out and the page
		// isn't blocked, retry once before failing explicitly instead of silently succeeding with 0 items.
		if winIdx == 0 && !initialValid && len(initialItems) == 0 {
			collector.reset()
			if navErr := page.Navigate(winURL); navErr == nil {
				initialPayloads, initialItems, initialValid = waitForParsedPayloads(ctx, collector, 10*time.Second, parseJD)
			}
			if err := m.waitForManualAuth(ctx, page, model.PlatformJD, opts.Headless, isJDBlocked); err != nil {
				return totalInserted, totalUpdated, err
			}
			if !initialValid && len(initialItems) == 0 {
				// Last-resort legacy HTML check before surfacing explicit error.
				if htmlStr, htmlErr := page.Context(ctx).Timeout(5 * time.Second).HTML(); htmlErr == nil && htmlStr != "" {
					if parsed, parseErr := ParseJDHTML(htmlStr); parseErr == nil && len(parsed) > 0 {
						initialItems = parsed
						initialValid = true
					}
				}
			}
			if !initialValid && len(initialItems) == 0 {
				return totalInserted, totalUpdated, fmt.Errorf("京东订单接口（pcorder_center_list）未返回有效数据，请检查登录态或稍后重试")
			}
		}

		windowOrdersCount := 0
		for pageNum := 1; totalPagesSynced < opts.MaxPages; pageNum++ {
			if ctx.Err() != nil {
				return totalInserted, totalUpdated, ctx.Err()
			}

			if pageNum > 1 {
				if err := m.waitForManualAuth(ctx, page, model.PlatformJD, opts.Headless, isJDBlocked); err != nil {
					return totalInserted, totalUpdated, err
				}
			}

			var (
				pageItems []model.OrderItem
				pageValid bool
			)
			if pageNum == 1 && (len(initialItems) > 0 || len(initialPayloads) > 0 || initialValid) {
				pageItems = initialItems
				pageValid = initialValid
				initialPayloads = nil
				initialItems = nil
				initialValid = false
			} else {
				_, pageItems, pageValid = waitForParsedPayloads(ctx, collector, 7*time.Second, parseJD)
			}

			// Legacy HTML fallback only when XHR JSON yielded neither items nor a valid empty response.
			if len(pageItems) == 0 && !pageValid {
				htmlStr, htmlErr := page.Context(ctx).Timeout(5 * time.Second).HTML()
				if htmlErr == nil && htmlStr != "" {
					if parsed, parseErr := ParseJDHTML(htmlStr); parseErr == nil {
						pageItems = parsed
					}
				}
			}

			pageItems = stampAndDedupe(model.PlatformJD, pageItems)
			if len(pageItems) == 0 {
				break
			}

			// Enrich active JD orders AND recent 7-day auto-completed ("已完成") deliveries with
			// passively captured pcorder_center_queryOrderPhraseInfo (pickup codes, doorstep
			// drop-off "已送达 · 家门口", ETA) without extra page navigations.
			nowForPhrase := time.Now()
			needsPhraseEnrich := func(it model.OrderItem) bool {
				cat := model.ClassifyStatus(it.Status)
				if cat == model.StatusCategoryShipping || cat == model.StatusCategoryPending {
					return true
				}
				return cat == model.StatusCategoryReceived &&
					it.ZeroOrderKind == "" &&
					model.IsUnconfirmedDeliveryStatus(it.Status) &&
					model.IsWithinRecentDays(it.OrderTime, 7, nowForPhrase)
			}
			hasActiveOnPage := false
			for _, it := range pageItems {
				if needsPhraseEnrich(it) {
					hasActiveOnPage = true
					break
				}
			}
			drainJDPhrases(hasActiveOnPage)
			for i := range pageItems {
				if !needsPhraseEnrich(pageItems[i]) {
					continue
				}
				if info, ok := jdLogisticsMap[pageItems[i].OrderID]; ok {
					if info.PickupCode != "" {
						pageItems[i].PickupCode = info.PickupCode
					}
					if info.PickupStation != "" {
						pageItems[i].PickupStation = info.PickupStation
					}
					if info.ETADate != "" {
						pageItems[i].ETADate = info.ETADate
					}
					if info.DeliveryHint != "" {
						pageItems[i].DeliveryHint = info.DeliveryHint
					}
				}
				if pageItems[i].PickupCode == "" && len(traceCheckOIDs) < 20 {
					if _, dup := traceCheckSeen[pageItems[i].OrderID]; !dup {
						traceCheckSeen[pageItems[i].OrderID] = struct{}{}
						traceCheckOIDs = append(traceCheckOIDs, pageItems[i].OrderID)
					}
				}
			}

			for _, it := range pageItems {
				seenOrders[it.OrderID] = struct{}{}
			}
			windowOrdersCount += len(pageItems)
			totalFetched += len(pageItems)
			totalPagesSynced++

			allKnown := false
			if opts.Incremental {
				known, checkErr := allOrdersExist(model.PlatformJD, pageItems, hasOrder)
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
				Platform: model.PlatformJD,
				Stage:    "syncing",
				Message:  fmt.Sprintf("京东（%s）第 %d 页已抓取 %d 条商品记录", win.label, pageNum, len(pageItems)),
				Page:     totalPagesSynced,
				Fetched:  totalFetched,
				Inserted: totalInserted,
				Updated:  totalUpdated,
			})

			if allKnown {
				m.send(model.SyncProgressEvent{
					Platform: model.PlatformJD,
					Stage:    "syncing",
					Message:  fmt.Sprintf("京东第 %d 页全部订单已在本地，增量同步提前结束", totalPagesSynced),
					Page:     totalPagesSynced,
					Fetched:  totalFetched,
					Inserted: totalInserted,
					Updated:  totalUpdated,
				})
				break
			}

			if totalPagesSynced >= opts.MaxPages || (knownTotalOrders > 0 && len(seenOrders) >= knownTotalOrders) {
				break
			}

			if err := humanDelay(ctx, 300, 550); err != nil {
				return totalInserted, totalUpdated, err
			}

			collector.reset()
			if phraseCollector != nil {
				phraseCollector.reset()
			}
			hasNext, clickErr := clickJDNextPage(ctx, page)
			if clickErr != nil || !hasNext {
				break
			}
		}

		if windowOrdersCount == 0 {
			consecutiveEmptyWindows++
			if !opts.Incremental && winIdx > 0 && consecutiveEmptyWindows >= 2 {
				break
			}
		} else {
			consecutiveEmptyWindows = 0
		}
	}

	// Enrich active & recent-7-day JD orders via pcdetail_traceMultiPackage before navigating
	// away from order.jd.com so pickup codes preserved in virtualNumber are never missed.
	if len(traceCheckOIDs) > 0 && ctx.Err() == nil {
		if upd := m.enrichJDTraceLogistics(ctx, page, traceCheckOIDs); upd > 0 {
			totalUpdated += upd
		}
	}

	// Always run JD After-Sales (AFS) reconciliation at the end of syncJD (even when order
	// pagination early-stops!) so returned/refunded orders are updated from 已完成 -> 退货退款.
	if m.hasStatusUpdater() && ctx.Err() == nil {
		afsUpdated := m.reconcileJDAfterSales(ctx, page, opts.Incremental)
		totalUpdated += afsUpdated
	}

	persistSessionCookies(ctx, page, model.PlatformJD)
	return totalInserted, totalUpdated, nil
}

// reconcileJDAfterSales inspects JD's myjd.jd.com/afs/list/allRepairs.action and verifies
// each non-cancelled after-sales record against getOrderAfsServiceOp.action and
// financeInfoList.action to mark returned/refunded items as "退货退款" without touching exchanges.
func (m *SyncManager) reconcileJDAfterSales(ctx context.Context, page *rod.Page, incremental bool) int {
	maxPages := 20
	if incremental {
		maxPages = 8
	}

	m.send(model.SyncProgressEvent{
		Platform: model.PlatformJD,
		Stage:    "syncing",
		Message:  "正在核对京东售后退货退款记录...",
	})

	var records []JDAFSRepairRecord
	seenKey := make(map[string]struct{})
	addPageRecs := func(pageRecs []JDAFSRepairRecord) int {
		added := 0
		for _, rec := range pageRecs {
			k := rec.AFSServiceID
			if k == "" {
				k = rec.OrderID + "|" + rec.WareID
			}
			if _, dup := seenKey[k]; dup {
				continue
			}
			seenKey[k] = struct{}{}
			records = append(records, rec)
			added++
		}
		return added
	}

	// Navigate once to Page 1 of allRepairs (dateType=0 covers all history in reverse-chronological order),
	// then fetch subsequent pages in-page via same-origin fetch() + GB18030 decode (~1s for 8 pages).
	firstURL := fmt.Sprintf("%s?dateType=0&page=1", jdAFSRepairsURL)
	if err := page.Context(ctx).Timeout(10 * time.Second).Navigate(firstURL); err != nil {
		return 0
	}
	_ = page.Context(ctx).Timeout(8 * time.Second).WaitLoad()

	urlStr, bodyText, stateErr := inspectPageState(ctx, page)
	if stateErr != nil {
		return 0
	}
	if blocked, _ := isJDBlocked(urlStr, bodyText); blocked {
		return 0
	}

	firstHTML, htmlErr := page.Context(ctx).Timeout(5 * time.Second).HTML()
	if htmlErr != nil || firstHTML == "" {
		return 0
	}

	page1Recs, hasNext, parseErr := ParseJDAFSRepairsHTML(firstHTML)
	if parseErr != nil {
		return 0
	}
	addPageRecs(page1Recs)

	if hasNext && maxPages > 1 && ctx.Err() == nil {
		extraRes, extraErr := page.Context(ctx).Timeout(20*time.Second).Eval(`async (maxPages) => {
			const decoder = new TextDecoder('gb18030');
			const pages = [];
			for (let p = 2; p <= maxPages; p++) {
				try {
					const resp = await fetch('/afs/list/allRepairs.action?dateType=0&page=' + p, {
						credentials: 'include'
					});
					if (!resp.ok) break;
					const buf = await resp.arrayBuffer();
					const html = decoder.decode(buf);
					pages.push(html);
					const doc = new DOMParser().parseFromString(html, 'text/html');
					const rows = doc.querySelectorAll('table.tb-void tr td');
					const nextEl = doc.querySelector('a.next:not(.next-disabled):not(.disabled)');
					if (!rows.length || !nextEl) break;
				} catch (_) {
					break;
				}
			}
			return JSON.stringify(pages);
		}`, maxPages)
		if extraErr == nil && extraRes != nil && extraRes.Value.Str() != "" {
			var extraHTMLs []string
			if json.Unmarshal([]byte(extraRes.Value.Str()), &extraHTMLs) == nil {
				for _, pageHTML := range extraHTMLs {
					pageRecs, _, pErr := ParseJDAFSRepairsHTML(pageHTML)
					if pErr != nil || len(pageRecs) == 0 {
						break
					}
					if addPageRecs(pageRecs) == 0 {
						break
					}
				}
			}
		}
	}

	if len(records) == 0 {
		return 0
	}

	// Collect unique orderIDs for batch op lookup inside myjd.jd.com origin.
	uniqueOrderIDs := make([]string, 0, len(records))
	seenOID := make(map[string]struct{}, len(records))
	for _, r := range records {
		if r.OrderID == "" {
			continue
		}
		if _, ok := seenOID[r.OrderID]; !ok {
			seenOID[r.OrderID] = struct{}{}
			uniqueOrderIDs = append(uniqueOrderIDs, r.OrderID)
		}
	}

	opRes, err := page.Context(ctx).Timeout(25*time.Second).Eval(`async (orderIds) => {
		const out = {};
		const queue = orderIds.slice();
		const workers = Array.from({ length: Math.min(4, queue.length) }, async () => {
			while (queue.length > 0) {
				const oid = queue.shift();
				try {
					const resp = await fetch('/afs/ajax/getOrderAfsServiceOp.action?checkPin=&orderId=' + encodeURIComponent(oid), {
						credentials: 'include'
					});
					if (resp.ok) {
						out[oid] = await resp.text();
					}
				} catch (_) {}
			}
		});
		await Promise.all(workers);
		return JSON.stringify(out);
	}`, uniqueOrderIDs)
	if err != nil || opRes == nil || opRes.Value.Str() == "" {
		return 0
	}

	var opRawMap map[string]string
	if err := json.Unmarshal([]byte(opRes.Value.Str()), &opRawMap); err != nil {
		return 0
	}

	type refundCandidate struct {
		orderID                string
		wareID                 string
		afsServiceID           string
		requireConfirmedRefund bool
	}
	var candidates []refundCandidate
	seenCandidate := make(map[string]struct{})
	addCandidate := func(orderID, wareID, afsID string, requireConfirmed bool) {
		key := orderID + "|" + wareID + "|" + afsID
		if _, dup := seenCandidate[key]; dup {
			return
		}
		seenCandidate[key] = struct{}{}
		candidates = append(candidates, refundCandidate{
			orderID:                orderID,
			wareID:                 wareID,
			afsServiceID:           afsID,
			requireConfirmedRefund: requireConfirmed,
		})
	}

	for _, rec := range records {
		rawOp, ok := opRawMap[rec.OrderID]
		if !ok || strings.TrimSpace(rawOp) == "" {
			continue
		}
		ops, parseErr := ParseJDAFSOpJSON([]byte(rawOp))
		if parseErr != nil || len(ops) == 0 {
			continue
		}

		if rec.WareID != "" {
			if entry, exists := ops[rec.WareID]; exists {
				if entry.Refund != "" {
					afsID := rec.AFSServiceID
					if afsID == "" {
						afsID = entry.Refund
					}
					addCandidate(rec.OrderID, rec.WareID, afsID, false)
				} else if entry.Track == "" && rec.AFSServiceID != "" {
					// Legacy completed returns may drop "refund" from op JSON (leaving only "show").
					// Verify strictly against financeInfoList.action before marking refunded.
					addCandidate(rec.OrderID, rec.WareID, rec.AFSServiceID, true)
				}
			}
		} else {
			matchedRefund := false
			hasTrack := false
			for wid, entry := range ops {
				if entry.Track != "" {
					hasTrack = true
				}
				if entry.Refund == "" {
					continue
				}
				matchedRefund = true
				afsID := rec.AFSServiceID
				if afsID == "" {
					afsID = entry.Refund
				}
				addCandidate(rec.OrderID, wid, afsID, false)
			}
			if !matchedRefund && !hasTrack && rec.AFSServiceID != "" {
				addCandidate(rec.OrderID, "", rec.AFSServiceID, true)
			}
		}
	}

	if len(candidates) == 0 {
		return 0
	}

	// Verify financeInfoList.action (GB18030 decoded) for candidates with afsServiceId to skip "无退款"
	// and confirm legacy non-op candidates actually refunded.
	afsIDs := make([]string, 0, len(candidates))
	seenAFSID := make(map[string]struct{}, len(candidates))
	for _, c := range candidates {
		if c.afsServiceID == "" {
			continue
		}
		if _, ok := seenAFSID[c.afsServiceID]; !ok {
			seenAFSID[c.afsServiceID] = struct{}{}
			afsIDs = append(afsIDs, c.afsServiceID)
		}
	}

	financeHTMLMap := make(map[string]string)
	if len(afsIDs) > 0 {
		finRes, finErr := page.Context(ctx).Timeout(25*time.Second).Eval(`async (afsIds) => {
			const out = {};
			const queue = afsIds.slice();
			const decoder = new TextDecoder('gb18030');
			const workers = Array.from({ length: Math.min(4, queue.length) }, async () => {
				while (queue.length > 0) {
					const id = queue.shift();
					try {
						const resp = await fetch('/afs/list/financeInfoList.action?afsServiceId=' + encodeURIComponent(id), {
							credentials: 'include'
						});
						if (resp.ok) {
							const buf = await resp.arrayBuffer();
							out[id] = decoder.decode(buf);
						}
					} catch (_) {}
				}
			});
			await Promise.all(workers);
			return JSON.stringify(out);
		}`, afsIDs)
		if finErr == nil && finRes != nil && finRes.Value.Str() != "" {
			_ = json.Unmarshal([]byte(finRes.Value.Str()), &financeHTMLMap)
		}
	}

	updated := 0
	for _, c := range candidates {
		finHTML, hasFin := financeHTMLMap[c.afsServiceID]
		if c.requireConfirmedRefund {
			if !hasFin || !ParseJDAFSFinanceConfirmedRefund(finHTML) {
				continue
			}
		} else if hasFin && ParseJDAFSFinanceNoRefund(finHTML) {
			continue
		}
		if n, updErr := m.updateItemStatus(model.PlatformJD, c.orderID, c.wareID, "退货退款"); updErr == nil && n > 0 {
			updated += n
		}
	}
	return updated
}

func clickJDNextPage(ctx context.Context, page *rod.Page) (bool, error) {
	res, err := page.Context(ctx).Timeout(5 * time.Second).Eval(`() => {
		const selectors = [
			'button[class*="nextBtn"]:not([disabled])',
			'.pagin a.next:not(.next-disabled)',
			'a.next:not(.next-disabled)',
			'.ui-page-next:not(.ui-page-disabled)'
		];
		for (const sel of selectors) {
			const el = document.querySelector(sel);
			if (el) {
				el.scrollIntoView({ behavior: 'instant', block: 'center' });
				el.click();
				return true;
			}
		}
		const buttons = Array.from(document.querySelectorAll('button, a'));
		for (const btn of buttons) {
			const txt = (btn.textContent || '').trim();
			if (txt === '下一页' && !btn.disabled && !btn.classList.contains('next-disabled') && !btn.classList.contains('disabled')) {
				btn.scrollIntoView({ behavior: 'instant', block: 'center' });
				btn.click();
				return true;
			}
		}
		return false;
	}`)
	if err != nil || res == nil {
		return false, err
	}
	return res.Value.Bool(), nil
}
