package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/ssh"

	"router-toggle/internal/api"
	"router-toggle/internal/auth"
	"router-toggle/internal/nodes"
	"router-toggle/internal/sshconn"
	"router-toggle/internal/store"
)

func publicTestKey(t *testing.T) string {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return sshconn.AuthorizedKey(key)
}

func TestEnrollmentRejectsUntrustedInputAndKeepsPortScoped(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "routers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	cfg := enrollmentConfig{
		Host: "router.example.org", Port: 4444, User: "megafort-tunnel",
		HostKey: publicTestKey(t), AuthorizedKeys: filepath.Join(dir, "authorized_keys"),
		FirstPort: 23600, LastPort: 23620,
	}
	enroll, err := newEnrollments(cfg, st)
	if err != nil {
		t.Fatal(err)
	}
	const adminCode = "ABCDEFGHJKLMNPQRST"
	s := &server{cfg: &Config{AdminCode: adminCode}, enroll: enroll, st: st, limiter: auth.NewLimiter()}
	post := func(handler http.HandlerFunc, owner, code, key, hostKey string, port, limit int) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(enrollmentRequest{
			Owner: owner, Code: code, Firmware: "openwrt", TunnelKey: key,
			HostKey: hostKey, Port: port, Limit: limit,
		})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(string(body)))
		req.Header.Set("X-Client-Version", "1")
		out := httptest.NewRecorder()
		handler(out, req)
		return out
	}
	key, host := publicTestKey(t), publicTestKey(t)
	if bad := post(s.handleEnrollmentAuthorize, "17", "invalid", key, host, 1, 1); bad.Code != http.StatusUnauthorized {
		t.Fatalf("authorization status = %d", bad.Code)
	}
	if bad := post(s.handleEnrollmentAuthorize, "17", adminCode, key+"\n"+publicTestKey(t), host, 1, 1); bad.Code != http.StatusBadRequest {
		t.Fatalf("multiline key status = %d", bad.Code)
	}
	first := post(s.handleEnrollmentAuthorize, "17", adminCode, key, host, 1, 1)
	if first.Code != http.StatusOK {
		t.Fatalf("authorization status = %d: %s", first.Code, first.Body)
	}
	var lease struct {
		Port int
	}
	if err := json.Unmarshal(first.Body.Bytes(), &lease); err != nil {
		t.Fatal(err)
	}
	if lease.Port < cfg.FirstPort || lease.Port > cfg.LastPort {
		t.Fatalf("port from request was used: %d", lease.Port)
	}
	again := post(s.handleEnrollmentAuthorize, "17", adminCode, key, host, 0, 1)
	if again.Code != http.StatusOK || again.Body.String() != first.Body.String() {
		t.Fatalf("retry changed the lease: %d %s", again.Code, again.Body)
	}
	wrongOwner := post(s.handleEnrollmentFinish, "18", adminCode, "", "", lease.Port, 1)
	if wrongOwner.Code != http.StatusNotFound {
		t.Fatalf("wrong owner finish status = %d", wrongOwner.Code)
	}
	data, err := os.ReadFile(cfg.AuthorizedKeys)
	if err != nil {
		t.Fatal(err)
	}
	prefix := fmt.Sprintf("restrict,port-forwarding,permitlisten=\"127.0.0.1:%d\",expiry-time=", lease.Port)
	if !strings.HasPrefix(string(data), prefix) || strings.Count(string(data), "\n") != 1 {
		t.Fatalf("incorrect authorization line: %s", data)
	}
	enroll.expire(time.Now().Add(enrollmentWindow))
	if err := enroll.writeKeys(time.Now()); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(cfg.AuthorizedKeys)
	if err != nil || len(data) != 0 {
		t.Fatalf("expired key remains: %s %v", data, err)
	}
}

func TestEnrollmentPersistsRouterAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "routers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	key := publicTestKey(t)
	rc := store.Router{
		Name: "router-test", Firmware: "keenetic", TunnelPort: 23601,
		SSHUser: "root", AuthType: "key", AuthSecret: "fixture", HostKey: publicTestKey(t),
		TunnelKey: key, Owner: "17", SubURL: "https://fixture.example.org", NodesHash: "test-hash",
		Primary: "node-edge-fi1", ResourceRoutes: map[string]string{"gemini": nodes.DefaultAIResourceHost},
	}
	id, err := st.AddRouter(rc)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.Router(id)
	if err != nil || got.Owner != rc.Owner || got.SubURL != rc.SubURL || got.TunnelKey != rc.TunnelKey ||
		got.NodesHash != rc.NodesHash || got.Primary != rc.Primary || got.ResourceRoutes["gemini"] != nodes.DefaultAIResourceHost {
		t.Fatalf("registered router did not persist: %#v %v", got, err)
	}
	keysPath := filepath.Join(dir, "authorized_keys")
	_, err = newEnrollments(enrollmentConfig{
		Host: "router.example.org", Port: 4444, User: "megafort-tunnel",
		HostKey: publicTestKey(t), AuthorizedKeys: keysPath, FirstPort: 23600, LastPort: 23620,
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(keysPath)
	if err != nil || !strings.Contains(string(data), key) || strings.Contains(string(data), "expiry-time") {
		t.Fatalf("registered key not restored: %s %v", data, err)
	}
}

func TestEnrollmentRevokeScopedToRouterAndOwner(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "routers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	keyA := publicTestKey(t)
	keyB := publicTestKey(t)
	idA, err := st.AddRouter(store.Router{
		Name: "router-a", Firmware: "openwrt", TunnelPort: 23601,
		SSHUser: "root", AuthType: "key", AuthSecret: "fixture", HostKey: publicTestKey(t),
		TunnelKey: keyA, Owner: "17", SubURL: "https://a.example.org", NodesHash: "h1",
	})
	if err != nil {
		t.Fatal(err)
	}
	idB, err := st.AddRouter(store.Router{
		Name: "router-b", Firmware: "keenetic", TunnelPort: 23602,
		SSHUser: "root", AuthType: "key", AuthSecret: "fixture", HostKey: publicTestKey(t),
		TunnelKey: keyB, Owner: "18", SubURL: "https://b.example.org", NodesHash: "h2",
	})
	if err != nil {
		t.Fatal(err)
	}
	keysPath := filepath.Join(dir, "authorized_keys")
	enroll, err := newEnrollments(enrollmentConfig{
		Host: "router.example.org", Port: 4444, User: "megafort-tunnel",
		HostKey: publicTestKey(t), AuthorizedKeys: keysPath, FirstPort: 23600, LastPort: 23620,
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	const adminCode = "ABCDEFGHJKLMNPQRST"
	s := &server{cfg: &Config{AdminCode: adminCode}, enroll: enroll, st: st, limiter: auth.NewLimiter()}
	postRevoke := func(owner string, routerID, port int) *httptest.ResponseRecorder {
		t.Helper()
		body, _ := json.Marshal(enrollmentRequest{Owner: owner, Code: adminCode, RouterID: routerID, Port: port})
		req := httptest.NewRequest(http.MethodPost, "/v1/enrollment/revoke", strings.NewReader(string(body)))
		req.Header.Set("X-Client-Version", "1")
		out := httptest.NewRecorder()
		s.handleEnrollmentRevoke(out, req)
		return out
	}

	if wrong := postRevoke("18", idA, 0); wrong.Code != http.StatusNotFound {
		t.Fatalf("wrong owner revoke status = %d: %s", wrong.Code, wrong.Body)
	}
	if _, err := st.Router(idA); err != nil {
		t.Fatalf("router A should remain after wrong owner attempt: %v", err)
	}

	ok := postRevoke("17", idA, 0)
	if ok.Code != http.StatusOK {
		t.Fatalf("owner revoke status = %d: %s", ok.Code, ok.Body)
	}
	var resp struct {
		OK          bool `json:"ok"`
		RevokedPort int  `json:"revoked_port"`
		RouterID    int  `json:"router_id"`
	}
	if err := json.Unmarshal(ok.Body.Bytes(), &resp); err != nil || !resp.OK || resp.RevokedPort != 23601 || resp.RouterID != idA {
		t.Fatalf("unexpected revoke response: %s %v", ok.Body, err)
	}
	if _, err := st.Router(idA); err != store.ErrNotFound {
		t.Fatalf("router A still present: %v", err)
	}
	if _, err := st.Router(idB); err != nil {
		t.Fatalf("router B missing after router A revoke: %v", err)
	}
	data, err := os.ReadFile(keysPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), keyA) || !strings.Contains(string(data), keyB) {
		t.Fatalf("authorized_keys mismatch after revoke: %s", data)
	}
}

func TestDeleteAndRevokeSupportLegacyAndSelfEnrolled(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "routers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	legacyID, err := st.AddRouter(store.Router{
		Name: "legacy-router", Firmware: "openwrt", TunnelPort: 22001,
		SSHUser: "root", AuthType: "key", AuthSecret: "fixture", HostKey: publicTestKey(t),
		Owner: "17",
	})
	if err != nil {
		t.Fatal(err)
	}
	keysPath := filepath.Join(dir, "authorized_keys")
	enroll, err := newEnrollments(enrollmentConfig{
		Host: "router.example.org", Port: 4444, User: "megafort-tunnel",
		HostKey: publicTestKey(t), AuthorizedKeys: keysPath, FirstPort: 23600, LastPort: 23620,
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	const adminCode = "ABCDEFGHJKLMNPQRST"
	s := &server{cfg: &Config{AdminCode: adminCode}, enroll: enroll, st: st, limiter: auth.NewLimiter(), locks: newRouterLocks()}

	rcLegacy, _ := st.Router(legacyID)
	info := routerInfo(rcLegacy, actor{admin: true})
	if info.SelfEnrolled || info.TunnelPort != 22001 {
		t.Fatalf("unexpected legacy RouterInfo: %+v", info)
	}

	wrongBody, _ := json.Marshal(api.DeleteRouterRequest{Owner: "18", Code: adminCode, RouterID: legacyID, Uninstall: true})
	wrongReq := httptest.NewRequest(http.MethodPost, "/v1/routers/delete", strings.NewReader(string(wrongBody)))
	wrongReq.Header.Set("X-Client-Version", "1")
	wrongOut := httptest.NewRecorder()
	s.handleDeleteRouter(wrongOut, wrongReq)
	if wrongOut.Code != http.StatusNotFound {
		t.Fatalf("wrong owner delete status = %d: %s", wrongOut.Code, wrongOut.Body)
	}

	body, _ := json.Marshal(api.DeleteRouterRequest{Code: adminCode, RouterID: legacyID, Uninstall: true})
	req := httptest.NewRequest(http.MethodPost, "/v1/routers/delete", strings.NewReader(string(body)))
	req.Header.Set("X-Client-Version", "1")
	out := httptest.NewRecorder()
	s.handleDeleteRouter(out, req)
	if out.Code != http.StatusOK {
		t.Fatalf("legacy delete status = %d: %s", out.Code, out.Body)
	}
	var resp api.DeleteRouterResponse
	if err := json.Unmarshal(out.Body.Bytes(), &resp); err != nil || !resp.OK || resp.RevokedPort != 22001 || resp.Uninstalled || resp.Warning == "" || !strings.Contains(resp.ManualCmd, "uninstall") {
		t.Fatalf("unexpected delete response: %+v %v", resp, err)
	}
	if _, err := st.Router(legacyID); err != store.ErrNotFound {
		t.Fatalf("legacy router should be deleted: %v", err)
	}

	if enroll.expire(time.Now()) {
		t.Fatalf("expected expire()=false on empty pending")
	}
	enroll.pending[23605] = pendingRouter{
		router:    store.Router{TunnelPort: 23605, Owner: "17"},
		expiresAt: time.Now().Add(-time.Second),
	}
	if !enroll.expire(time.Now()) {
		t.Fatalf("expected expire()=true when lease expires")
	}
}

func TestEnrollmentSessionClaimStatusAndInstallScript(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "routers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	keysPath := filepath.Join(dir, "authorized_keys")
	enroll, err := newEnrollments(enrollmentConfig{
		Host: "home.example.org", Port: 4444, User: "megafort-tunnel",
		HostKey: publicTestKey(t), AuthorizedKeys: keysPath, FirstPort: 23600, LastPort: 23620,
	}, st)
	if err != nil {
		t.Fatal(err)
	}
	const adminCode = "ABCDEFGHJKLMNPQRST"
	s := &server{cfg: &Config{AdminCode: adminCode}, enroll: enroll, st: st, limiter: auth.NewLimiter()}

	// embedded install script served over GET /v1/install.sh
	reqGet := httptest.NewRequest(http.MethodGet, "/v1/install.sh", nil)
	recGet := httptest.NewRecorder()
	s.handleInstallScript(recGet, reqGet)
	if recGet.Code != http.StatusOK || !strings.HasPrefix(recGet.Body.String(), "#!/bin/sh\n") {
		t.Fatalf("install.sh status=%d body_prefix=%q", recGet.Code, recGet.Body.String()[:min(30, recGet.Body.Len())])
	}

	// create enrollment session
	sessBody, _ := json.Marshal(enrollmentRequest{
		Code: adminCode, Owner: "13", Limit: 2, URL: "https://sub.example.org/test",
	})
	reqSess := httptest.NewRequest(http.MethodPost, "/v1/enrollment/session", strings.NewReader(string(sessBody)))
	reqSess.Header.Set("X-Client-Version", "1")
	recSess := httptest.NewRecorder()
	s.handleEnrollmentSession(recSess, reqSess)
	if recSess.Code != http.StatusOK {
		t.Fatalf("session status=%d body=%s", recSess.Code, recSess.Body)
	}
	var sessResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(recSess.Body.Bytes(), &sessResp); err != nil || len(sessResp.Token) != 11 || sessResp.Token[5] != '-' {
		t.Fatalf("unexpected token: %s %v", recSess.Body, err)
	}

	// status before claim is pending
	stBody, _ := json.Marshal(sessionStatusRequest{Code: adminCode, Owner: "13", Token: sessResp.Token})
	reqSt := httptest.NewRequest(http.MethodPost, "/v1/enrollment/status", strings.NewReader(string(stBody)))
	reqSt.Header.Set("X-Client-Version", "1")
	recSt := httptest.NewRecorder()
	s.handleEnrollmentStatus(recSt, reqSt)
	if recSt.Code != http.StatusOK || !strings.Contains(recSt.Body.String(), `"pending"`) {
		t.Fatalf("pending status mismatch: %d %s", recSt.Code, recSt.Body)
	}

	// invalid token returns plain error
	badClaim := httptest.NewRequest(http.MethodPost, "/v1/enrollment/claim", strings.NewReader(`{"token":"WRONG-TOKEN","firmware":"openwrt"}`))
	badClaim.Header.Set("Accept", "text/plain")
	recBad := httptest.NewRecorder()
	s.handleEnrollmentClaim(recBad, badClaim)
	if recBad.Code != http.StatusNotFound || !strings.Contains(recBad.Body.String(), "error=pairing_expired") {
		t.Fatalf("bad token claim = %d %s", recBad.Code, recBad.Body)
	}

	// valid claim with plain text response and model display name
	tKey, hKey := publicTestKey(t), publicTestKey(t)
	claimPayload, _ := json.Marshal(sessionClaimRequest{
		Token:     strings.ToLower(sessResp.Token),
		Firmware:  "openwrt",
		Model:     "Xiaomi Mi Router 3G \"quoted\"\n",
		TunnelKey: tKey,
		HostKey:   hKey,
	})
	reqClaim := httptest.NewRequest(http.MethodPost, "/v1/enrollment/claim", strings.NewReader(string(claimPayload)))
	reqClaim.Header.Set("Accept", "text/plain")
	recClaim := httptest.NewRecorder()
	s.handleEnrollmentClaim(recClaim, reqClaim)
	if recClaim.Code != http.StatusOK {
		t.Fatalf("claim status=%d body=%s", recClaim.Code, recClaim.Body)
	}
	plain := recClaim.Body.String()
	for _, want := range []string{"ok=1\n", "host=home.example.org\n", "ssh_port=4444\n", "user=megafort-tunnel\n", "port=236", "host_key=", "management_key="} {
		if !strings.Contains(plain, want) {
			t.Fatalf("claim plain missing %q in:\n%s", want, plain)
		}
	}

	// idempotent retry returns exact same plain payload
	reqClaim2 := httptest.NewRequest(http.MethodPost, "/v1/enrollment/claim", strings.NewReader(string(claimPayload)))
	reqClaim2.Header.Set("Accept", "text/plain")
	recClaim2 := httptest.NewRecorder()
	s.handleEnrollmentClaim(recClaim2, reqClaim2)
	if recClaim2.Code != http.StatusOK || recClaim2.Body.String() != plain {
		t.Fatalf("claim retry changed response: %d %s", recClaim2.Code, recClaim2.Body)
	}

	// check model sanitized in pending router and status is claimed
	enroll.mu.Lock()
	sess := enroll.sessions[sessResp.Token]
	pending := enroll.pending[sess.port]
	enroll.mu.Unlock()
	if pending.router.DisplayName != "Xiaomi Mi Router 3G quoted" {
		t.Fatalf("unexpected cleaned DisplayName: %q", pending.router.DisplayName)
	}
	reqSt2 := httptest.NewRequest(http.MethodPost, "/v1/enrollment/status", strings.NewReader(string(stBody)))
	reqSt2.Header.Set("X-Client-Version", "1")
	recSt2 := httptest.NewRecorder()
	s.handleEnrollmentStatus(recSt2, reqSt2)
	if recSt2.Code != http.StatusOK || !strings.Contains(recSt2.Body.String(), `"claimed"`) {
		t.Fatalf("claimed status mismatch: %d %s", recSt2.Code, recSt2.Body)
	}

	// creating a new session for same owner replaces old unfinished one
	reqSess2 := httptest.NewRequest(http.MethodPost, "/v1/enrollment/session", strings.NewReader(string(sessBody)))
	reqSess2.Header.Set("X-Client-Version", "1")
	recSess2 := httptest.NewRecorder()
	s.handleEnrollmentSession(recSess2, reqSess2)
	if recSess2.Code != http.StatusOK {
		t.Fatalf("reissue session status=%d body=%s", recSess2.Code, recSess2.Body)
	}
	reqStOld := httptest.NewRequest(http.MethodPost, "/v1/enrollment/status", strings.NewReader(string(stBody)))
	reqStOld.Header.Set("X-Client-Version", "1")
	recStOld := httptest.NewRecorder()
	s.handleEnrollmentStatus(recStOld, reqStOld)
	if recStOld.Code != http.StatusOK || !strings.Contains(recStOld.Body.String(), `"expired"`) {
		t.Fatalf("old session should expire on reissue: %d %s", recStOld.Code, recStOld.Body)
	}
}

func TestInstallScriptsServedAndLowerPortRangeAllowed(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "routers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	keysPath := filepath.Join(dir, "keys")
	cfg := enrollmentConfig{
		Host: "home.example.org", Port: 4444, User: "megafort-tunnel",
		HostKey: publicTestKey(t), AuthorizedKeys: keysPath, FirstPort: 22100, LastPort: 22199,
	}
	enroll, err := newEnrollments(cfg, st)
	if err != nil {
		t.Fatalf("newEnrollments(22100..22199): %v", err)
	}
	s := &server{st: st, cfg: &Config{AdminCode: "ADM", Enrollment: &cfg}, enroll: enroll}

	reqSh := httptest.NewRequest(http.MethodGet, "/v1/install.sh", nil)
	recSh := httptest.NewRecorder()
	s.handleInstallScript(recSh, reqSh)
	if recSh.Code != http.StatusOK || !strings.Contains(recSh.Header().Get("Content-Type"), "charset=utf-8") || recSh.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("install.sh headers mismatch: %d %v", recSh.Code, recSh.Header())
	}
	shBody := recSh.Body.String()
	for _, want := range []string{"run_from_pc()", "prompt_wifi_openwrt()", "apply_wifi_openwrt()", "dhcp.lan.ra"} {
		if !strings.Contains(shBody, want) {
			t.Fatalf("install.sh missing %q", want)
		}
	}

	reqPs := httptest.NewRequest(http.MethodGet, "/v1/install.ps1", nil)
	recPs := httptest.NewRecorder()
	s.handleInstallScriptPS1(recPs, reqPs)
	if recPs.Code != http.StatusOK || recPs.Header().Get("Content-Type") != "text/plain; charset=utf-8" || recPs.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("install.ps1 headers mismatch: %d %v", recPs.Code, recPs.Header())
	}
	psBody := recPs.Body.String()
	for _, want := range []string{"[string]$Token", "Test-TcpPort", "https://megafort.org/r"} {
		if !strings.Contains(psBody, want) {
			t.Fatalf("install.ps1 missing %q", want)
		}
	}
}

func TestInstallScriptPS1Safety(t *testing.T) {
	if bytes.HasPrefix(installScriptPS1, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("install.ps1 must not have UTF-8 BOM")
	}
	if !bytes.HasPrefix(installScriptPS1, []byte("param(")) {
		t.Fatalf("install.ps1 must start with param(, got %q", installScriptPS1[:16])
	}
	for i, b := range installScriptPS1 {
		if b >= 0x80 {
			t.Fatalf("install.ps1 byte %d is non-ASCII: 0x%02x", i, b)
		}
	}
	for _, line := range strings.Split(string(installScriptPS1), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "exit ") || trimmed == "exit" {
			t.Fatalf("install.ps1 uses exit (%q) instead of return, which closes user PowerShell window", trimmed)
		}
	}
	re := regexp.MustCompile(`_u '([^']+)'`)
	matches := re.FindAllStringSubmatch(string(installScriptPS1), -1)
	if len(matches) == 0 {
		t.Fatal("expected base64-encoded UTF-8 messages in install.ps1")
	}
	for _, m := range matches {
		raw, err := base64.StdEncoding.DecodeString(m[1])
		if err != nil {
			t.Fatalf("invalid base64 %q: %v", m[1], err)
		}
		if !utf8.Valid(raw) {
			t.Fatalf("decoded message is not valid UTF-8: %q", m[1])
		}
	}
}
