package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"buytrace/internal/model"
)

// StartMobileServer starts a read-only LAN HTTP server for mobile browsing.
// If already running, it returns the current server info.
func (a *App) StartMobileServer() (model.MobileServerInfo, error) {
	a.mobileMu.Lock()
	defer a.mobileMu.Unlock()

	if a.mobileSrv != nil && a.mobileInfo.Running {
		return a.mobileInfo, nil
	}

	token, err := generateToken(16)
	if err != nil {
		return model.MobileServerInfo{}, fmt.Errorf("generate token: %w", err)
	}

	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return model.MobileServerInfo{}, fmt.Errorf("listen lan port: %w", err)
	}

	port := ln.Addr().(*net.TCPAddr).Port
	lanIP := detectLANIP()
	accessURL := fmt.Sprintf("http://%s:%d/?token=%s", lanIP, port, token)

	handler := a.buildMobileHandler(token)
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}

	a.mobileSrv = srv
	a.mobileInfo = model.MobileServerInfo{
		Running: true,
		URL:     accessURL,
		Token:   token,
	}

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.mobileMu.Lock()
			if a.mobileSrv == srv {
				a.mobileSrv = nil
				a.mobileInfo = model.MobileServerInfo{}
			}
			a.mobileMu.Unlock()
		}
	}()

	return a.mobileInfo, nil
}

// StopMobileServer gracefully stops the LAN mobile HTTP server.
func (a *App) StopMobileServer() error {
	a.mobileMu.Lock()
	srv := a.mobileSrv
	a.mobileSrv = nil
	a.mobileInfo = model.MobileServerInfo{}
	a.mobileMu.Unlock()

	if srv == nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}

// GetMobileServerInfo returns the current LAN mobile server status.
func (a *App) GetMobileServerInfo() model.MobileServerInfo {
	a.mobileMu.Lock()
	defer a.mobileMu.Unlock()
	return a.mobileInfo
}

func (a *App) buildMobileHandler(token string) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("/api/orders", a.withTokenAuth(token, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		q := r.URL.Query()
		limit, _ := strconv.Atoi(q.Get("limit"))
		offset, _ := strconv.Atoi(q.Get("offset"))
		filter := model.SearchFilter{
			Query:          q.Get("query"),
			Platform:       q.Get("platform"),
			StatusCategory: q.Get("statusCategory"),
			AddressFP:      q.Get("addressFp"),
			StartDate:      q.Get("startDate"),
			EndDate:        q.Get("endDate"),
			SortBy:         q.Get("sortBy"),
			Limit:          limit,
			Offset:         offset,
			SkipStats:      q.Get("skipStats") == "true" || q.Get("skipStats") == "1",
		}
		res, err := a.SearchOrders(filter)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	}))

	mux.HandleFunc("/api/stats", a.withTokenAuth(token, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		stats, err := a.GetDashboardStats()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, stats)
	}))

	mux.HandleFunc("/api/accounts", a.withTokenAuth(token, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		accounts, err := a.GetAccountStatuses()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, accounts)
	}))

	mux.HandleFunc("/api/addresses", a.withTokenAuth(token, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		groups, err := a.GetAddressGroups()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, groups)
	}))

	mux.HandleFunc("/api/img", a.withTokenAuth(token, func(w http.ResponseWriter, r *http.Request) {
		if a.imgHandler == nil {
			http.NotFound(w, r)
			return
		}
		a.imgHandler.ServeHTTP(w, r)
	}))

	var staticHandler http.Handler
	if a.assets != nil {
		if distFS, err := fs.Sub(a.assets, "frontend/dist"); err == nil {
			staticHandler = http.FileServer(http.FS(distFS))
		} else {
			staticHandler = http.FileServer(http.FS(a.assets))
		}
	} else {
		staticHandler = http.NotFoundHandler()
	}
	mux.Handle("/", staticHandler)

	return mux
}

func (a *App) withTokenAuth(expected string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		provided := strings.TrimSpace(r.Header.Get("X-BuyTrace-Token"))
		if provided == "" {
			provided = strings.TrimSpace(r.URL.Query().Get("token"))
		}
		if expected == "" || len(provided) != len(expected) || subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) != 1 {
			writeJSONError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func generateToken(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

type lanIPCandidate struct {
	ifaceName string
	ip        net.IP
}

func isRFC1918IPv4(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	return v4[0] == 10 ||
		(v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31) ||
		(v4[0] == 192 && v4[1] == 168)
}

func isVPNOrVirtualIface(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, prefix := range []string{"utun", "tun", "tap", "ppp", "wg", "tailscale", "awdl", "llw", "bridge", "docker", "veth", "lo", "gif", "stf", "anpi"} {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

// pickPreferredLANIP chooses a reachable LAN IPv4 address, preferring non-VPN RFC1918
// addresses on en0/en1 first, then other non-VPN RFC1918 interfaces.
func pickPreferredLANIP(candidates []lanIPCandidate) string {
	// 1. Prefer en0, then en1 with RFC1918 IPv4.
	for _, preferred := range []string{"en0", "en1"} {
		for _, c := range candidates {
			if strings.EqualFold(c.ifaceName, preferred) && isRFC1918IPv4(c.ip) {
				return c.ip.To4().String()
			}
		}
	}
	// 2. Any other non-VPN/non-virtual interface with RFC1918 IPv4.
	for _, c := range candidates {
		if !isVPNOrVirtualIface(c.ifaceName) && isRFC1918IPv4(c.ip) {
			return c.ip.To4().String()
		}
	}
	return ""
}

func detectLANIP() string {
	var candidates []lanIPCandidate
	var fallbackIPv4 string

	if ifaces, err := net.Interfaces(); err == nil {
		for _, iface := range ifaces {
			if (iface.Flags&net.FlagUp) == 0 || (iface.Flags&net.FlagLoopback) != 0 {
				continue
			}
			addrs, err := iface.Addrs()
			if err != nil {
				continue
			}
			for _, addr := range addrs {
				var ip net.IP
				switch v := addr.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
					continue
				}
				v4 := ip.To4()
				if v4 == nil {
					continue
				}
				candidates = append(candidates, lanIPCandidate{
					ifaceName: iface.Name,
					ip:        v4,
				})
				if fallbackIPv4 == "" && !isVPNOrVirtualIface(iface.Name) {
					fallbackIPv4 = v4.String()
				}
			}
		}
	}

	if ip := pickPreferredLANIP(candidates); ip != "" {
		return ip
	}

	// Fallback: dial a UDP address (no packets sent) to find the preferred outbound interface IP.
	if conn, err := net.Dial("udp", "223.5.5.5:80"); err == nil {
		defer conn.Close()
		if addr, ok := conn.LocalAddr().(*net.UDPAddr); ok && addr.IP != nil && !addr.IP.IsLoopback() {
			if v4 := addr.IP.To4(); v4 != nil {
				return v4.String()
			}
		}
	}

	if fallbackIPv4 != "" {
		return fallbackIPv4
	}
	if len(candidates) > 0 {
		return candidates[0].ip.To4().String()
	}
	return "127.0.0.1"
}
