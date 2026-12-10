package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"router-toggle/internal/api"
	"router-toggle/internal/router"
	"router-toggle/internal/sshconn"
	"router-toggle/internal/store"
)

const enrollmentWindow = 25 * time.Minute

var tunnelAccount = regexp.MustCompile("^megafort-[a-z][a-z0-9-]{1,20}$")

type enrollmentConfig struct {
	Host           string `json:"host"`
	Port           int    `json:"port"`
	User           string `json:"user"`
	HostKey        string `json:"host_key"`
	AuthorizedKeys string `json:"authorized_keys"`
	FirstPort      int    `json:"first_port"`
	LastPort       int    `json:"last_port"`
}

type enrollmentRequest struct {
	Code      string `json:"code"`
	Owner     string `json:"owner"`
	Firmware  string `json:"firmware"`
	TunnelKey string `json:"tunnel_key"`
	HostKey   string `json:"host_key"`
	Limit     int    `json:"limit"`
	Port      int    `json:"port"`
	RouterID  int    `json:"router_id"`
	URL       string `json:"url"`
}

type pendingRouter struct {
	router        store.Router
	managementKey string
	expiresAt     time.Time
	inFlight      bool
}

type enrollments struct {
	mu      sync.Mutex
	cfg     enrollmentConfig
	st      *store.Store
	pending map[int]pendingRouter
}

func publicKey(text string, kinds ...string) (string, bool) {
	key, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(text))
	if err != nil || len(options) > 0 || len(rest) > 0 || strings.ContainsAny(text, "\r\n") {
		return "", false
	}
	for _, kind := range kinds {
		if key.Type() == kind {
			return sshconn.AuthorizedKey(key), true
		}
	}
	return "", false
}

func newEnrollments(cfg enrollmentConfig, st *store.Store) (*enrollments, error) {
	key, ok := publicKey(cfg.HostKey, ssh.KeyAlgoED25519)
	if !ok || !router.ValidDomain(cfg.Host) || cfg.Port < 1 || cfg.Port > 65535 ||
		!tunnelAccount.MatchString(cfg.User) || !filepath.IsAbs(cfg.AuthorizedKeys) ||
		cfg.FirstPort < 23000 || cfg.LastPort > 65000 || cfg.FirstPort > cfg.LastPort ||
		cfg.LastPort-cfg.FirstPort > 999 || cfg.Port >= cfg.FirstPort && cfg.Port <= cfg.LastPort {
		return nil, fmt.Errorf("некорректные параметры отдельного входа для роутеров")
	}
	cfg.HostKey = key
	e := &enrollments{cfg: cfg, st: st, pending: map[int]pendingRouter{}}
	if err := e.writeKeys(time.Now()); err != nil {
		return nil, err
	}
	return e, nil
}

func tunnelKeyLine(port int, key string, expires time.Time) string {
	options := fmt.Sprintf("restrict,port-forwarding,permitlisten=\"127.0.0.1:%d\"", port)
	if !expires.IsZero() {
		options += fmt.Sprintf(",expiry-time=\"%s\"", expires.UTC().Format("20060102150405Z"))
	}
	return options + " " + key + "\n"
}

// A dedicated sshd Match User block denies shell and local forwarding.
// Rebuild its file exclusively from registered devices and in-flight leases.
func (e *enrollments) writeKeys(now time.Time) error {
	routers, err := e.st.Routers()
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(e.cfg.AuthorizedKeys), ".megafort-keys-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	for _, r := range routers {
		if r.TunnelKey != "" {
			if _, err := f.WriteString(tunnelKeyLine(r.TunnelPort, r.TunnelKey, time.Time{})); err != nil {
				return err
			}
		}
	}
	for _, p := range e.pending {
		if now.Before(p.expiresAt) {
			if _, err := f.WriteString(tunnelKeyLine(p.router.TunnelPort, p.router.TunnelKey, p.expiresAt)); err != nil {
				return err
			}
		}
	}
	if err := f.Chmod(0644); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), e.cfg.AuthorizedKeys)
}

func (e *enrollments) expire(now time.Time) bool {
	changed := false
	for port, claim := range e.pending {
		if !now.Before(claim.expiresAt) {
			delete(e.pending, port)
			changed = true
		}
	}
	return changed
}

func (e *enrollments) cleanupLoop() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for now := range ticker.C {
		e.mu.Lock()
		changed := e.expire(now)
		var err error
		if changed {
			err = e.writeKeys(now)
		}
		e.mu.Unlock()
		if err != nil {
			log.Printf("подключение роутеров: обновление ключей: %v", err)
		}
	}
}

func (e *enrollments) checkoutPort(routers []store.Router) int {
	used := make(map[int]bool, len(routers))
	for _, r := range routers {
		used[r.TunnelPort] = true
	}
	for port := e.cfg.FirstPort; port <= e.cfg.LastPort; port++ {
		if used[port] || e.pending[port].router.TunnelPort != 0 {
			continue
		}
		listener, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
		if err == nil {
			_ = listener.Close()
			return port
		}
	}
	return 0
}

func enrollmentError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, api.ErrorResponse{Code: code})
}

func (s *server) loadEnrollment(w http.ResponseWriter, r *http.Request, req *enrollmentRequest) bool {
	if !s.decodeLimit(w, r, req, 8192) || !s.adminOnly(w, r, req.Code) {
		return false
	}
	if s.enroll == nil {
		enrollmentError(w, http.StatusServiceUnavailable, "pairing_unavailable")
		return false
	}
	if !panelIDRe.MatchString(req.Owner) || req.Limit < 1 || req.Limit > 20 {
		enrollmentError(w, http.StatusBadRequest, "pairing_invalid")
		return false
	}
	return true
}

func (s *server) handleEnrollmentAuthorize(w http.ResponseWriter, r *http.Request) {
	var req enrollmentRequest
	if !s.loadEnrollment(w, r, &req) {
		return
	}
	ctrl, err := router.For(req.Firmware)
	tunnelKey, tunnelOK := publicKey(req.TunnelKey, ssh.KeyAlgoED25519)
	hostKey, hostOK := publicKey(req.HostKey, ssh.KeyAlgoED25519, ssh.KeyAlgoRSA, ssh.KeyAlgoECDSA256)
	if err != nil || !tunnelOK || !hostOK || tunnelKey == hostKey {
		enrollmentError(w, http.StatusBadRequest, "pairing_invalid")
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
		if rc.TunnelKey == tunnelKey || rc.HostKey == hostKey {
			enrollmentError(w, http.StatusConflict, "pairing_registered")
			return
		}
		if rc.Owner == req.Owner {
			owned++
		}
	}
	if owned >= req.Limit {
		enrollmentError(w, http.StatusConflict, "pairing_limit")
		return
	}
	for _, p := range e.pending {
		if p.router.Owner == req.Owner && p.router.TunnelKey == tunnelKey &&
			p.router.HostKey == hostKey && p.router.Firmware == req.Firmware {
			e.replyLease(w, p)
			return
		}
		if p.router.Owner == req.Owner || p.router.TunnelKey == tunnelKey || p.router.HostKey == hostKey {
			enrollmentError(w, http.StatusConflict, "pairing_pending")
			return
		}
	}
	port := e.checkoutPort(routers)
	if port == 0 {
		enrollmentError(w, http.StatusServiceUnavailable, "pairing_unavailable")
		return
	}
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	pemKey, err := ssh.MarshalPrivateKey(private, "megafort-router")
	if err != nil {
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	displayName := "OpenWrt"
	if ctrl.Firmware() == router.FirmwareKeenetic {
		displayName = "Keenetic"
	}
	p := pendingRouter{
		router: store.Router{
			Name: fmt.Sprintf("router-%d", port), DisplayName: displayName,
			Firmware: ctrl.Firmware(), TunnelPort: port, SSHUser: "root",
			AuthType: "key", AuthSecret: string(pem.EncodeToMemory(pemKey)),
			Owner: req.Owner, HostKey: hostKey, TunnelKey: tunnelKey,
		},
		managementKey: sshconn.AuthorizedKey(key),
		expiresAt:     now.Add(enrollmentWindow),
	}
	e.pending[port] = p
	if err := e.writeKeys(now); err != nil {
		delete(e.pending, port)
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	e.replyLease(w, p)
}

func (e *enrollments) replyLease(w http.ResponseWriter, p pendingRouter) {
	writeJSON(w, http.StatusOK, map[string]any{
		"port": p.router.TunnelPort, "host": e.cfg.Host, "ssh_port": e.cfg.Port,
		"user": e.cfg.User, "host_key": e.cfg.HostKey, "management_key": p.managementKey,
	})
}

var sshdPIDRe = regexp.MustCompile(`"sshd",pid=(\d+)`)

func killTunnelSession(port int) {
	if port <= 0 {
		return
	}
	out, err := exec.Command("ss", "-H", "-ltnp", "sport", "=", fmt.Sprintf(":%d", port)).Output()
	if err != nil {
		return
	}
	listenAddr := fmt.Sprintf("127.0.0.1:%d", port)
	selfPID := os.Getpid()
	for _, line := range strings.Split(string(out), "\n") {
		if !strings.Contains(line, listenAddr) {
			continue
		}
		for _, m := range sshdPIDRe.FindAllStringSubmatch(line, -1) {
			pid, convErr := strconv.Atoi(m[1])
			if convErr != nil || pid <= 1 || pid == selfPID {
				continue
			}
			_ = syscall.Kill(pid, syscall.SIGTERM)
		}
	}
}

func (s *server) handleEnrollmentFinish(w http.ResponseWriter, r *http.Request) {
	var req enrollmentRequest
	if !s.loadEnrollment(w, r, &req) {
		return
	}
	e := s.enroll
	e.mu.Lock()
	e.expire(time.Now())
	routers, err := e.st.Routers()
	if err != nil {
		e.mu.Unlock()
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	owned := 0
	for _, rc := range routers {
		if rc.Owner == req.Owner {
			if rc.TunnelPort == req.Port && rc.TunnelKey != "" {
				e.mu.Unlock()
				writeJSON(w, http.StatusOK, map[string]any{"router": routerInfo(rc, actor{admin: true}), "created": false})
				return
			}
			owned++
		}
	}
	if owned >= req.Limit {
		e.mu.Unlock()
		enrollmentError(w, http.StatusConflict, "pairing_limit")
		return
	}
	p, exists := e.pending[req.Port]
	if !exists || p.router.Owner != req.Owner {
		e.mu.Unlock()
		enrollmentError(w, http.StatusNotFound, "pairing_expired")
		return
	}
	if p.inFlight {
		e.mu.Unlock()
		enrollmentError(w, http.StatusConflict, "pairing_busy")
		return
	}
	p.inFlight = true
	e.pending[req.Port] = p
	rc := p.router
	e.mu.Unlock()

	clearInFlight := true
	defer func() {
		if !clearInFlight {
			return
		}
		e.mu.Lock()
		if cur, ok := e.pending[req.Port]; ok && cur.router.Owner == req.Owner {
			cur.inFlight = false
			e.pending[req.Port] = cur
		}
		e.mu.Unlock()
	}()

	rc.SubURL = strings.TrimSpace(req.URL)
	set, err := s.fetch(rc, rc.SubURL)
	if err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_subscription): %v", req.Port, err)
		enrollmentError(w, http.StatusBadRequest, "pairing_subscription")
		return
	}
	client, ctrl, err := s.connect(rc)
	if err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_offline): %v", req.Port, err)
		enrollmentError(w, http.StatusBadGateway, "pairing_offline")
		return
	}
	defer client.Close()
	template := s.loadTemplates()[rc.Firmware]
	templateCtrl, err := router.AsTemplate(ctrl)
	if err != nil || template == "" {
		log.Printf("подключение роутеров: finish port=%d (pairing_unavailable): fw=%s err=%v", req.Port, rc.Firmware, err)
		enrollmentError(w, http.StatusServiceUnavailable, "pairing_unavailable")
		return
	}
	if _, err := router.ApplyNodes(client, ctrl, set, true); err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_config dry): %v", req.Port, err)
		enrollmentError(w, http.StatusUnprocessableEntity, "pairing_config")
		return
	}
	if _, err := router.ApplyTemplate(client, templateCtrl, template, s.expand, false); err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_config template): %v", req.Port, err)
		enrollmentError(w, http.StatusUnprocessableEntity, "pairing_config")
		return
	}
	if _, err := router.ApplyNodes(client, ctrl, set, false); err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_config apply): %v", req.Port, err)
		enrollmentError(w, http.StatusUnprocessableEntity, "pairing_config")
		return
	}
	wasOn, err := ctrl.VPNState(client)
	if err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_config vpn_state): %v", req.Port, err)
		enrollmentError(w, http.StatusUnprocessableEntity, "pairing_config")
		return
	}
	if !wasOn {
		if err := ctrl.SetVPN(client, true); err != nil {
			log.Printf("подключение роутеров: finish port=%d (pairing_probe set_vpn): %v", req.Port, err)
			enrollmentError(w, http.StatusBadGateway, "pairing_probe")
			return
		}
	}
	nodesCtrl, _ := router.AsNodes(ctrl)
	candidates := []string{set.Main()}
	for _, tag := range set.Tags() {
		if tag != set.Main() {
			candidates = append(candidates, tag)
		}
	}
	reachable := false
	var probeErr error
	for _, tag := range candidates {
		ok, err := nodesCtrl.NodeProbe(client, tag)
		if err == nil && ok {
			reachable = true
			break
		}
		if err != nil {
			probeErr = err
		}
	}
	if !reachable {
		if !wasOn {
			_ = ctrl.SetVPN(client, false)
		}
		log.Printf("подключение роутеров: finish port=%d (pairing_probe): %v", req.Port, probeErr)
		enrollmentError(w, http.StatusBadGateway, "pairing_probe")
		return
	}

	e.mu.Lock()
	e.expire(time.Now())
	routers, err = e.st.Routers()
	if err != nil {
		e.mu.Unlock()
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	owned = 0
	for _, item := range routers {
		if item.Owner == req.Owner {
			owned++
		}
	}
	if owned >= req.Limit {
		e.mu.Unlock()
		enrollmentError(w, http.StatusConflict, "pairing_limit")
		return
	}
	if _, stillPending := e.pending[req.Port]; !stillPending {
		e.mu.Unlock()
		enrollmentError(w, http.StatusNotFound, "pairing_expired")
		return
	}
	rc.NodesHash = set.Hash()
	rc.ID, err = e.st.AddRouter(rc)
	if err != nil {
		e.mu.Unlock()
		if !wasOn {
			_ = ctrl.SetVPN(client, false)
		}
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	delete(e.pending, req.Port)
	clearInFlight = false
	keyErr := e.writeKeys(time.Now())
	e.mu.Unlock()
	if keyErr != nil {
		log.Printf("подключение роутеров: обновление ключей: %v", keyErr)
	}
	e.st.Log(rc.ID, "owner", "enroll", true, "ok", rc.Firmware)
	writeJSON(w, http.StatusOK, map[string]any{"router": routerInfo(rc, actor{admin: true}), "created": true})
}

func (s *server) handleEnrollmentRevoke(w http.ResponseWriter, r *http.Request) {
	var req enrollmentRequest
	if !s.decodeLimit(w, r, &req, 8192) || !s.adminOnly(w, r, req.Code) {
		return
	}
	if s.enroll == nil {
		enrollmentError(w, http.StatusServiceUnavailable, "pairing_unavailable")
		return
	}
	if !panelIDRe.MatchString(req.Owner) || (req.RouterID <= 0 && req.Port <= 0) {
		enrollmentError(w, http.StatusBadRequest, "pairing_invalid")
		return
	}
	e := s.enroll
	e.mu.Lock()
	defer e.mu.Unlock()
	e.expire(time.Now())
	routers, err := e.st.Routers()
	if err != nil {
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	var target store.Router
	found := false
	for _, rc := range routers {
		if req.RouterID > 0 && rc.ID == req.RouterID {
			target, found = rc, true
			break
		}
		if req.RouterID <= 0 && req.Port > 0 && rc.TunnelPort == req.Port {
			target, found = rc, true
			break
		}
	}
	if !found || target.Owner != req.Owner {
		enrollmentError(w, http.StatusNotFound, "pairing_not_found")
		return
	}
	if target.TunnelKey == "" {
		enrollmentError(w, http.StatusConflict, "pairing_unavailable")
		return
	}
	delete(e.pending, target.TunnelPort)
	if err := e.st.DeleteRouter(target.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			enrollmentError(w, http.StatusNotFound, "pairing_not_found")
			return
		}
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	if err := e.writeKeys(time.Now()); err != nil {
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	killTunnelSession(target.TunnelPort)
	e.st.Log(target.ID, "owner", "revoke", false, "ok", strconv.Itoa(target.TunnelPort))
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"revoked_port": target.TunnelPort,
		"router_id":    target.ID,
	})
}
