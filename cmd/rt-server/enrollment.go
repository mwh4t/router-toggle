package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"maps"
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
	"router-toggle/internal/nodes"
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
	mu       sync.Mutex
	cfg      enrollmentConfig
	st       *store.Store
	pending  map[int]pendingRouter
	sessions map[string]*enrollmentSession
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
		cfg.FirstPort < 22100 || cfg.LastPort > 65000 || cfg.FirstPort > cfg.LastPort ||
		cfg.LastPort-cfg.FirstPort > 999 || cfg.Port >= cfg.FirstPort && cfg.Port <= cfg.LastPort {
		return nil, fmt.Errorf("некорректные параметры отдельного входа для роутеров")
	}
	cfg.HostKey = key
	e := &enrollments{
		cfg:      cfg,
		st:       st,
		pending:  map[int]pendingRouter{},
		sessions: map[string]*enrollmentSession{},
	}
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
	for token, sess := range e.sessions {
		if !now.Before(sess.keepUntil) {
			delete(e.sessions, token)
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

func (s *server) finishPending(owner string, limit, port int, subURL string) (store.Router, bool, int, string, error) {
	e := s.enroll
	e.mu.Lock()
	e.expire(time.Now())
	routers, err := e.st.Routers()
	if err != nil {
		e.mu.Unlock()
		return store.Router{}, false, http.StatusInternalServerError, api.ErrInternal, err
	}
	owned := 0
	for _, rc := range routers {
		if rc.Owner == owner {
			if rc.TunnelPort == port && rc.TunnelKey != "" {
				e.mu.Unlock()
				return rc, false, http.StatusOK, "", nil
			}
			owned++
		}
	}
	if owned >= limit {
		e.mu.Unlock()
		return store.Router{}, false, http.StatusConflict, "pairing_limit", nil
	}
	p, exists := e.pending[port]
	if !exists || p.router.Owner != owner {
		e.mu.Unlock()
		return store.Router{}, false, http.StatusNotFound, "pairing_expired", nil
	}
	if p.inFlight {
		e.mu.Unlock()
		return store.Router{}, false, http.StatusConflict, "pairing_busy", nil
	}
	p.inFlight = true
	e.pending[port] = p
	rc := p.router
	e.mu.Unlock()

	clearInFlight := true
	defer func() {
		if !clearInFlight {
			return
		}
		e.mu.Lock()
		if cur, ok := e.pending[port]; ok && cur.router.Owner == owner {
			cur.inFlight = false
			e.pending[port] = cur
		}
		e.mu.Unlock()
	}()

	rc.SubURL = strings.TrimSpace(subURL)
	set, targets, err := s.subscription(rc, rc.SubURL)
	if err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_subscription): %v", port, err)
		return store.Router{}, false, http.StatusBadRequest, "pairing_subscription", nil
	}
	if defaultHost := s.defaultAIHost(targets); defaultHost != "" {
		if defaults := nodes.DefaultAIResourceRoutes(defaultHost, targets); len(defaults) > 0 {
			nextRoutes := maps.Clone(rc.ResourceRoutes)
			if nextRoutes == nil {
				nextRoutes = make(map[string]string, len(defaults))
			}
			for key, host := range defaults {
				if _, exists := nextRoutes[key]; !exists {
					nextRoutes[key] = host
				}
			}
			rc.ResourceRoutes = nextRoutes
			set.ResourceRoutes = nodes.ResolveResourceRoutesWith(rc.ResourceRoutes, targets, s.geo.ExpandXray)
		}
	}
	if main := set.Main(); main != "" {
		rc.Primary = main
		set.Primary = main
	}
	client, ctrl, err := s.connect(rc)
	if err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_offline): %v", port, err)
		return store.Router{}, false, http.StatusBadGateway, "pairing_offline", nil
	}
	defer client.Close()
	template := s.loadTemplates()[rc.Firmware]
	templateCtrl, err := router.AsTemplate(ctrl)
	if err != nil || template == "" {
		log.Printf("подключение роутеров: finish port=%d (pairing_unavailable): fw=%s err=%v", port, rc.Firmware, err)
		return store.Router{}, false, http.StatusServiceUnavailable, "pairing_unavailable", nil
	}
	if _, err := router.ApplyNodes(client, ctrl, set, true); err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_config dry): %v", port, err)
		return store.Router{}, false, http.StatusUnprocessableEntity, "pairing_config", nil
	}
	if _, err := router.ApplyTemplate(client, templateCtrl, template, s.expand, false); err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_config template): %v", port, err)
		return store.Router{}, false, http.StatusUnprocessableEntity, "pairing_config", nil
	}
	if _, err := router.ApplyNodes(client, ctrl, set, false); err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_config apply): %v", port, err)
		return store.Router{}, false, http.StatusUnprocessableEntity, "pairing_config", nil
	}
	wasOn, err := ctrl.VPNState(client)
	if err != nil {
		log.Printf("подключение роутеров: finish port=%d (pairing_config vpn_state): %v", port, err)
		return store.Router{}, false, http.StatusUnprocessableEntity, "pairing_config", nil
	}
	if !wasOn {
		if err := ctrl.SetVPN(client, true); err != nil {
			log.Printf("подключение роутеров: finish port=%d (pairing_probe set_vpn): %v", port, err)
			return store.Router{}, false, http.StatusBadGateway, "pairing_probe", nil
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
		log.Printf("подключение роутеров: finish port=%d (pairing_probe): %v", port, probeErr)
		return store.Router{}, false, http.StatusBadGateway, "pairing_probe", nil
	}

	e.mu.Lock()
	e.expire(time.Now())
	routers, err = e.st.Routers()
	if err != nil {
		e.mu.Unlock()
		return store.Router{}, false, http.StatusInternalServerError, api.ErrInternal, err
	}
	owned = 0
	for _, item := range routers {
		if item.Owner == owner {
			owned++
		}
	}
	if owned >= limit {
		e.mu.Unlock()
		return store.Router{}, false, http.StatusConflict, "pairing_limit", nil
	}
	if _, stillPending := e.pending[port]; !stillPending {
		e.mu.Unlock()
		return store.Router{}, false, http.StatusNotFound, "pairing_expired", nil
	}
	rc.NodesHash = set.Hash()
	rc.ID, err = e.st.AddRouter(rc)
	if err != nil {
		e.mu.Unlock()
		if !wasOn {
			_ = ctrl.SetVPN(client, false)
		}
		return store.Router{}, false, http.StatusInternalServerError, api.ErrInternal, err
	}
	delete(e.pending, port)
	clearInFlight = false
	keyErr := e.writeKeys(time.Now())
	e.mu.Unlock()
	if keyErr != nil {
		log.Printf("подключение роутеров: обновление ключей: %v", keyErr)
	}
	e.st.Log(rc.ID, "owner", "enroll", true, "ok", rc.Firmware)
	return rc, true, http.StatusOK, "", nil
}

func (s *server) handleEnrollmentFinish(w http.ResponseWriter, r *http.Request) {
	var req enrollmentRequest
	if !s.loadEnrollment(w, r, &req) {
		return
	}
	rc, created, status, code, err := s.finishPending(req.Owner, req.Limit, req.Port, req.URL)
	if code != "" {
		if err != nil {
			writeError(w, status, code, err)
		} else {
			enrollmentError(w, status, code)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"router": routerInfo(rc, actor{admin: true}), "created": created})
}

func (s *server) defaultAIHost(targets map[string]nodes.Node) string {
	if _, ok := targets[nodes.DefaultAIResourceHost]; ok && contains(s.cfg.ResourceHosts, nodes.DefaultAIResourceHost) {
		return nodes.DefaultAIResourceHost
	}
	for _, host := range s.cfg.ResourceHosts {
		if _, ok := targets[host]; ok {
			return host
		}
	}
	return ""
}

func (s *server) deleteRouter(w http.ResponseWriter, req api.DeleteRouterRequest) {
	if req.Owner != "" && !panelIDRe.MatchString(req.Owner) {
		enrollmentError(w, http.StatusBadRequest, "pairing_invalid")
		return
	}
	if req.RouterID <= 0 && req.Port <= 0 {
		enrollmentError(w, http.StatusBadRequest, "pairing_invalid")
		return
	}
	routers, err := s.st.Routers()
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
	if !found || (req.Owner != "" && target.Owner != req.Owner) {
		enrollmentError(w, http.StatusNotFound, "pairing_not_found")
		return
	}
	if s.locks != nil {
		if !s.locks.acquire(target.ID) {
			writeError(w, http.StatusConflict, api.ErrRouterBusy, nil)
			return
		}
		defer s.locks.release(target.ID)
	}
	if refreshed, err := s.st.Router(target.ID); err == nil {
		if req.Owner != "" && refreshed.Owner != req.Owner {
			enrollmentError(w, http.StatusNotFound, "pairing_not_found")
			return
		}
		target = refreshed
	}

	uninstalled := false
	warning := ""
	if req.Uninstall {
		client, _, connErr := s.connect(target)
		if connErr != nil {
			warning = "роутер не ответил, отвязан только из панели"
			log.Printf("удаление роутера: id=%d connect: %v", target.ID, connErr)
		} else {
			unErr := router.Uninstall(client, target.Firmware)
			_ = client.Close()
			if unErr != nil {
				warning = "не удалось очистить роутер, отвязан только из панели"
				log.Printf("удаление роутера: id=%d uninstall: %v", target.ID, unErr)
			} else {
				uninstalled = true
				time.Sleep(500 * time.Millisecond)
			}
		}
	}

	if err := s.st.DeleteRouter(target.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			enrollmentError(w, http.StatusNotFound, "pairing_not_found")
			return
		}
		writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
		return
	}
	if s.enroll != nil {
		e := s.enroll
		e.mu.Lock()
		delete(e.pending, target.TunnelPort)
		var keyErr error
		if target.TunnelKey != "" {
			keyErr = e.writeKeys(time.Now())
		}
		e.mu.Unlock()
		if keyErr != nil {
			writeError(w, http.StatusInternalServerError, api.ErrInternal, keyErr)
			return
		}
	}
	killTunnelSession(target.TunnelPort)
	who := "admin"
	if req.Owner != "" {
		who = "owner"
	}
	result := "ok"
	if req.Uninstall && !uninstalled {
		result = "offline_unlink"
	}
	s.st.Log(target.ID, who, "delete", req.Uninstall, result, strconv.Itoa(target.TunnelPort))
	writeJSON(w, http.StatusOK, api.DeleteRouterResponse{
		OK:          true,
		RouterID:    target.ID,
		RevokedPort: target.TunnelPort,
		Uninstalled: uninstalled,
		Warning:     warning,
		ManualCmd:   router.ManualUninstallCmd(target.Firmware),
	})
}

func (s *server) handleDeleteRouter(w http.ResponseWriter, r *http.Request) {
	var req api.DeleteRouterRequest
	if !s.decodeLimit(w, r, &req, 8192) || !s.adminOnly(w, r, req.Code) {
		return
	}
	s.deleteRouter(w, req)
}

func (s *server) handleEnrollmentRevoke(w http.ResponseWriter, r *http.Request) {
	var req enrollmentRequest
	if !s.decodeLimit(w, r, &req, 8192) || !s.adminOnly(w, r, req.Code) {
		return
	}
	if !panelIDRe.MatchString(req.Owner) {
		enrollmentError(w, http.StatusBadRequest, "pairing_invalid")
		return
	}
	s.deleteRouter(w, api.DeleteRouterRequest{
		Code:     req.Code,
		RouterID: req.RouterID,
		Port:     req.Port,
		Owner:    req.Owner,
	})
}
