package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"router-toggle/internal/auth"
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
	}
	id, err := st.AddRouter(rc)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.Router(id)
	if err != nil || got.Owner != rc.Owner || got.SubURL != rc.SubURL || got.TunnelKey != rc.TunnelKey || got.NodesHash != rc.NodesHash {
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
