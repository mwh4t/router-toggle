package main

import (
	"crypto/ed25519"
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"

	"golang.org/x/crypto/ssh"

	"router-toggle/internal/api"
	"router-toggle/internal/auth"
	"router-toggle/internal/router"
	"router-toggle/internal/sshconn"
	"router-toggle/internal/store"
)

//go:embed megafort-router.sh
var installScript []byte

//go:embed megafort-router.ps1
var installScriptPS1 []byte

const (
	sessionAlphabet   = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	sessionTokenLen   = 10
	completedKeepTime = 15 * time.Minute
)

type enrollmentSession struct {
	token      string
	owner      string
	limit      int
	url        string
	port       int
	state      string // pending, claimed, completed
	routerID   int
	routerName string
	expiresAt  time.Time
	keepUntil  time.Time
}

type sessionClaimRequest struct {
	Token     string `json:"token"`
	Firmware  string `json:"firmware"`
	Model     string `json:"model"`
	TunnelKey string `json:"tunnel_key"`
	HostKey   string `json:"host_key"`
}

type sessionStatusRequest struct {
	Code  string `json:"code"`
	Owner string `json:"owner"`
	Token string `json:"token"`
}

var pairingMessages = map[string]string{
	"pairing_unavailable":  "подключение пока недоступно · попробуй позже",
	"pairing_invalid":      "некорректный запрос роутера · проверь команду",
	"pairing_registered":   "этот роутер уже подключён · открой «мои роутеры» в боте",
	"pairing_limit":        "в подписке уже заняты все места для роутеров",
	"pairing_pending":      "для этой подписки уже идёт подключение · подожди или получи новый код в боте",
	"pairing_busy":         "проверка этого роутера уже идёт · подожди несколько секунд",
	"pairing_expired":      "код подключения истёк или неверный · получи новый в боте",
	"pairing_subscription": "в подписке нет доступных нод для роутера · проверь тариф",
	"pairing_offline":      "туннель ещё поднимается · ожидание роутера",
	"pairing_config":       "настройка роутера не прошла проверку · напиши в поддержку",
	"pairing_probe":        "туннель открылся, но VPN пока не отвечает · попробуй ещё раз",
	"rate_limited":         "слишком много попыток · подожди минуту",
}

func generateSessionToken() (string, error) {
	buf := make([]byte, sessionTokenLen)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	var b strings.Builder
	for i, v := range buf {
		if i == 5 {
			b.WriteByte('-')
		}
		b.WriteByte(sessionAlphabet[int(v)%len(sessionAlphabet)])
	}
	return b.String(), nil
}

func normalizeSessionToken(raw string) string {
	clean := auth.Normalize(raw)
	if len(clean) != sessionTokenLen {
		return ""
	}
	return clean[:5] + "-" + clean[5:]
}

func cleanModelName(raw, fallback string) string {
	var b strings.Builder
	prevSpace := false
	for _, r := range strings.TrimSpace(raw) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_' || r == '+' {
			b.WriteRune(r)
			prevSpace = false
		} else if unicode.IsSpace(r) && !prevSpace && b.Len() > 0 {
			b.WriteByte(' ')
			prevSpace = true
		}
		if b.Len() >= 48 {
			break
		}
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return fallback
	}
	return out
}

func wantsPlain(r *http.Request) bool {
	return strings.Contains(r.Header.Get("Accept"), "text/plain")
}

func writeClaimError(w http.ResponseWriter, r *http.Request, status int, code string) {
	if wantsPlain(r) {
		msg := pairingMessages[code]
		if msg == "" {
			msg = pairingMessages["pairing_unavailable"]
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		fmt.Fprintf(w, "ok=0\nerror=%s\nmessage=%s\n", code, msg)
		return
	}
	enrollmentError(w, status, code)
}

func (s *server) handleInstallScript(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(installScript)
	}
}

func (s *server) handleInstallScriptPS1(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(installScriptPS1)
	}
}

func (s *server) handleEnrollmentSession(w http.ResponseWriter, r *http.Request) {
	var req enrollmentRequest
	if !s.loadEnrollment(w, r, &req) {
		return
	}
	subURL := strings.TrimSpace(req.URL)
	if !strings.HasPrefix(subURL, "https://") && !strings.HasPrefix(subURL, "http://") {
		enrollmentError(w, http.StatusBadRequest, "pairing_subscription")
		return
	}
	e := s.enroll
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	e.expire(now)
	routers, err := e.st.Routers()
	if err != nil {
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	owned := 0
	for _, rc := range routers {
		if rc.Owner == req.Owner {
			owned++
		}
	}
	if owned >= req.Limit {
		enrollmentError(w, http.StatusConflict, "pairing_limit")
		return
	}
	// replace any previous unfinished session for this owner
	keysDirty := false
	for tok, old := range e.sessions {
		if old.owner == req.Owner && old.state != "completed" {
			if old.port > 0 {
				if p, ok := e.pending[old.port]; ok && !p.inFlight {
					delete(e.pending, old.port)
					keysDirty = true
				}
			}
			delete(e.sessions, tok)
		}
	}
	if keysDirty {
		_ = e.writeKeys(now)
	}
	token, err := generateSessionToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	exp := now.Add(enrollmentWindow)
	e.sessions[token] = &enrollmentSession{
		token:     token,
		owner:     req.Owner,
		limit:     req.Limit,
		url:       subURL,
		state:     "pending",
		expiresAt: exp,
		keepUntil: exp,
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      token,
		"expires_at": exp.UTC().Format(time.RFC3339),
	})
}

func (s *server) handleEnrollmentClaim(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.enroll == nil {
		writeClaimError(w, r, http.StatusServiceUnavailable, "pairing_unavailable")
		return
	}
	ip, known := clientIP(r)
	if known && s.limiter.Blocked(ip) {
		writeClaimError(w, r, http.StatusTooManyRequests, "rate_limited")
		return
	}
	var req sessionClaimRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&req); err != nil {
		writeClaimError(w, r, http.StatusBadRequest, "pairing_invalid")
		return
	}
	token := normalizeSessionToken(req.Token)
	if token == "" {
		if known {
			s.limiter.Fail(ip)
		}
		writeClaimError(w, r, http.StatusNotFound, "pairing_expired")
		return
	}
	ctrl, err := router.For(req.Firmware)
	tunnelKey, tunnelOK := publicKey(req.TunnelKey, ssh.KeyAlgoED25519)
	hostKey, hostOK := publicKey(req.HostKey, ssh.KeyAlgoED25519, ssh.KeyAlgoRSA, ssh.KeyAlgoECDSA256)
	if err != nil || !tunnelOK || !hostOK || tunnelKey == hostKey {
		writeClaimError(w, r, http.StatusBadRequest, "pairing_invalid")
		return
	}

	e := s.enroll
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	e.expire(now)

	sess, ok := e.sessions[token]
	if !ok || !now.Before(sess.expiresAt) {
		if known {
			s.limiter.Fail(ip)
		}
		writeClaimError(w, r, http.StatusNotFound, "pairing_expired")
		return
	}
	if known {
		s.limiter.Reset(ip)
	}
	if sess.state == "completed" {
		writeClaimError(w, r, http.StatusConflict, "pairing_registered")
		return
	}

	routers, err := e.st.Routers()
	if err != nil {
		writeClaimError(w, r, http.StatusInternalServerError, "pairing_unavailable")
		return
	}
	owned := 0
	for _, rc := range routers {
		if rc.TunnelKey == tunnelKey || rc.HostKey == hostKey {
			writeClaimError(w, r, http.StatusConflict, "pairing_registered")
			return
		}
		if rc.Owner == sess.owner {
			owned++
		}
	}
	if owned >= sess.limit {
		writeClaimError(w, r, http.StatusConflict, "pairing_limit")
		return
	}

	if sess.port > 0 {
		if p, exists := e.pending[sess.port]; exists {
			if p.router.TunnelKey == tunnelKey && p.router.HostKey == hostKey && p.router.Firmware == ctrl.Firmware() {
				e.replyClaim(w, r, p)
				return
			}
			if !p.inFlight {
				delete(e.pending, sess.port)
				sess.port = 0
			}
		}
	}
	for _, p := range e.pending {
		if p.router.Owner == sess.owner || p.router.TunnelKey == tunnelKey || p.router.HostKey == hostKey {
			writeClaimError(w, r, http.StatusConflict, "pairing_pending")
			return
		}
	}

	port := e.checkoutPort(routers)
	if port == 0 {
		writeClaimError(w, r, http.StatusServiceUnavailable, "pairing_unavailable")
		return
	}
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		writeClaimError(w, r, http.StatusInternalServerError, "pairing_unavailable")
		return
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		writeClaimError(w, r, http.StatusInternalServerError, "pairing_unavailable")
		return
	}
	pemKey, err := ssh.MarshalPrivateKey(private, "megafort-router")
	if err != nil {
		writeClaimError(w, r, http.StatusInternalServerError, "pairing_unavailable")
		return
	}
	fallbackName := "OpenWrt"
	if ctrl.Firmware() == router.FirmwareKeenetic {
		fallbackName = "Keenetic"
	}
	displayName := cleanModelName(req.Model, fallbackName)
	p := pendingRouter{
		router: store.Router{
			Name: fmt.Sprintf("router-%d", port), DisplayName: displayName,
			Firmware: ctrl.Firmware(), TunnelPort: port, SSHUser: "root",
			AuthType: "key", AuthSecret: string(pem.EncodeToMemory(pemKey)),
			Owner: sess.owner, HostKey: hostKey, TunnelKey: tunnelKey,
		},
		managementKey: sshconn.AuthorizedKey(key),
		expiresAt:     sess.expiresAt,
	}
	e.pending[port] = p
	sess.port = port
	sess.state = "claimed"
	if err := e.writeKeys(now); err != nil {
		delete(e.pending, port)
		sess.port = 0
		sess.state = "pending"
		writeClaimError(w, r, http.StatusInternalServerError, "pairing_unavailable")
		return
	}
	e.replyClaim(w, r, p)
}

func (e *enrollments) replyClaim(w http.ResponseWriter, r *http.Request, p pendingRouter) {
	hostParts := strings.Fields(e.cfg.HostKey)
	mgmtParts := strings.Fields(p.managementKey)
	hostB64, mgmtB64 := "", ""
	if len(hostParts) >= 2 {
		hostB64 = hostParts[1]
	}
	if len(mgmtParts) >= 2 {
		mgmtB64 = mgmtParts[1]
	}
	if wantsPlain(r) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "ok=1\nhost=%s\nssh_port=%d\nuser=%s\nport=%d\nhost_key=%s\nmanagement_key=%s\n",
			e.cfg.Host, e.cfg.Port, e.cfg.User, p.router.TunnelPort, hostB64, mgmtB64)
		return
	}
	e.replyLease(w, p)
}

func (s *server) handleEnrollmentComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if s.enroll == nil {
		writeClaimError(w, r, http.StatusServiceUnavailable, "pairing_unavailable")
		return
	}
	ip, known := clientIP(r)
	if known && s.limiter.Blocked(ip) {
		writeClaimError(w, r, http.StatusTooManyRequests, "rate_limited")
		return
	}
	var req sessionClaimRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		writeClaimError(w, r, http.StatusBadRequest, "pairing_invalid")
		return
	}
	token := normalizeSessionToken(req.Token)
	if token == "" {
		if known {
			s.limiter.Fail(ip)
		}
		writeClaimError(w, r, http.StatusNotFound, "pairing_expired")
		return
	}

	e := s.enroll
	e.mu.Lock()
	now := time.Now()
	e.expire(now)
	sess, ok := e.sessions[token]
	if !ok {
		e.mu.Unlock()
		if known {
			s.limiter.Fail(ip)
		}
		writeClaimError(w, r, http.StatusNotFound, "pairing_expired")
		return
	}
	if known {
		s.limiter.Reset(ip)
	}
	if sess.state == "completed" {
		name, rid := sess.routerName, sess.routerID
		e.mu.Unlock()
		writeCompleteOK(w, r, rid, name, nil, false)
		return
	}
	if !now.Before(sess.expiresAt) {
		e.mu.Unlock()
		writeClaimError(w, r, http.StatusNotFound, "pairing_expired")
		return
	}
	owner, limit, port, subURL := sess.owner, sess.limit, sess.port, sess.url
	e.mu.Unlock()

	if port <= 0 {
		writeClaimError(w, r, http.StatusConflict, "pairing_invalid")
		return
	}

	rc, created, status, code, _ := s.finishPending(owner, limit, port, subURL)
	if code != "" {
		writeClaimError(w, r, status, code)
		return
	}

	e.mu.Lock()
	if cur, exists := e.sessions[token]; exists {
		cur.state = "completed"
		cur.routerID = rc.ID
		cur.routerName = rc.DisplayName
		cur.keepUntil = time.Now().Add(completedKeepTime)
	}
	e.mu.Unlock()

	if created && s.tg != nil {
		s.tg.Send(
			fmt.Sprintf("enroll:%d", rc.TunnelPort),
			fmt.Sprintf("🆕 самоподключение роутера: %s (%s, порт %d, owner=%s)", rc.DisplayName, rc.Firmware, rc.TunnelPort, rc.Owner),
		)
	}

	info := routerInfo(rc, actor{admin: true})
	writeCompleteOK(w, r, rc.ID, rc.DisplayName, &info, created)
}

func writeCompleteOK(w http.ResponseWriter, r *http.Request, id int, name string, info *api.RouterInfo, created bool) {
	if wantsPlain(r) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "ok=1\nid=%d\nname=%s\n", id, name)
		return
	}
	resp := map[string]any{"ok": true, "id": id, "name": name, "created": created}
	if info != nil {
		resp["router"] = info
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *server) handleEnrollmentStatus(w http.ResponseWriter, r *http.Request) {
	var req sessionStatusRequest
	if !s.decodeLimit(w, r, &req, 4096) || !s.adminOnly(w, r, req.Code) {
		return
	}
	if s.enroll == nil {
		enrollmentError(w, http.StatusServiceUnavailable, "pairing_unavailable")
		return
	}
	token := normalizeSessionToken(req.Token)
	if token == "" || !panelIDRe.MatchString(req.Owner) {
		enrollmentError(w, http.StatusBadRequest, "pairing_invalid")
		return
	}
	e := s.enroll
	e.mu.Lock()
	now := time.Now()
	e.expire(now)
	sess, ok := e.sessions[token]
	if !ok || sess.owner != req.Owner {
		e.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"status": "expired"})
		return
	}
	if sess.state != "completed" && !now.Before(sess.expiresAt) {
		e.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"status": "expired"})
		return
	}
	state, port, rid, rname := sess.state, sess.port, sess.routerID, sess.routerName
	e.mu.Unlock()

	resp := map[string]any{"status": state}
	if port > 0 {
		resp["port"] = port
	}
	if state == "completed" && rid > 0 {
		if rc, err := e.st.Router(rid); err == nil {
			resp["router"] = routerInfo(rc, actor{admin: true})
		} else {
			resp["router_id"] = rid
			resp["router_name"] = rname
		}
	}
	writeJSON(w, http.StatusOK, resp)
}
