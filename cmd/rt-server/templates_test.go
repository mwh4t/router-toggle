package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"router-toggle/internal/api"
	"router-toggle/internal/auth"
	"router-toggle/internal/router"
	"router-toggle/internal/store"
)

func newTestTemplateServer(t *testing.T, script string) (*server, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "routers.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	tplDir := filepath.Join(dir, "templates")
	if err := os.MkdirAll(tplDir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(dir, templateManifest)
	if err := os.WriteFile(manifestPath, []byte(`{"dns_upstream":"127.0.0.1#5353","groups":[{"name":"base","entries":[{"v2fly":"telegram"}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tplDir, router.TemplateServers), []byte("server=/t.me/127.0.0.1#5353\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	syncBin := filepath.Join(dir, "fake-dns-sync.sh")
	if script != "" {
		if err := os.WriteFile(syncBin, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	const adminCode = "ABCDEFGHJKLMNPQRST"
	s := &server{
		cfg: &Config{
			AdminCode:    adminCode,
			TemplatesDir: tplDir,
			ManifestPath: manifestPath,
			DNSSyncBin:   syncBin,
		},
		st:      st,
		limiter: auth.NewLimiter(),
	}
	return s, adminCode
}

func TestTemplatesManifestEndpointsAndUpload(t *testing.T) {
	fakeScript := `#!/bin/sh
set -e
case " $* " in *" --force "*) exit 1 ;; esac
if echo " $* " | grep -q " --plan "; then
  if grep -q "broken-manifest" "$2"; then
    echo "v2fly category missing in dlc.dat: broken-manifest" >&2
    exit 1
  fi
  echo "dlc_categories=1561, dnsmasq_domains=2137 (was 2137, +1/-0, delta=0.0%), keenetic_rules=191"
  exit 0
fi
if echo " $* " | grep -q " --apply "; then
  echo "dlc_categories=1561, dnsmasq_domains=2138 (was 2137, +1/-0, delta=0.0%), keenetic_rules=192"
  echo "templates uploaded"
  exit 0
fi
exit 1
`
	s, code := newTestTemplateServer(t, fakeScript)

	// /v1/templates включает manifest
	body, _ := json.Marshal(api.StatusRequest{Code: code})
	req := httptest.NewRequest(http.MethodPost, "/v1/templates", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	s.handleTemplates(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("templates status=%d body=%s", rec.Code, rec.Body.String())
	}
	var listResp api.TemplatesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatal(err)
	}
	if listResp.Manifest == nil || listResp.Manifest.Name != templateManifest || listResp.Manifest.Size == 0 {
		t.Fatalf("ожидали manifest в ответе /v1/templates: %+v", listResp.Manifest)
	}

	// /v1/templates/manifest возвращает содержимое
	req = httptest.NewRequest(http.MethodPost, "/v1/templates/manifest", strings.NewReader(string(body)))
	rec = httptest.NewRecorder()
	s.handleTemplateManifest(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("manifest status=%d body=%s", rec.Code, rec.Body.String())
	}
	var manResp api.ManifestResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &manResp); err != nil {
		t.Fatal(err)
	}
	if manResp.Name != templateManifest || !strings.Contains(manResp.Content, "v2fly") {
		t.Fatalf("неожиданный ответ manifest: %+v", manResp)
	}

	// невалидный JSON отклоняется с 400
	badReq, _ := json.Marshal(api.TemplateUploadRequest{Code: code, Name: templateManifest, Content: "{not-json"})
	req = httptest.NewRequest(http.MethodPost, "/v1/templates/upload", strings.NewReader(string(badReq)))
	rec = httptest.NewRecorder()
	s.handleTemplateUpload(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("ожидали 400 на невалидный JSON, получили %d", rec.Code)
	}

	// ошибка dry-run отклоняется и сохраняет прежний файл
	brokenJSON := `{"dns_upstream":"127.0.0.1#5353","groups":[{"name":"bad","entries":[{"v2fly":"broken-manifest"}]}]}`
	brokenReq, _ := json.Marshal(api.TemplateUploadRequest{Code: code, Name: templateManifest, Content: brokenJSON})
	req = httptest.NewRequest(http.MethodPost, "/v1/templates/upload", strings.NewReader(string(brokenReq)))
	rec = httptest.NewRecorder()
	s.handleTemplateUpload(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "broken-manifest") {
		t.Fatalf("ожидали 400 от --plan, получили %d %s", rec.Code, rec.Body.String())
	}
	kept, _ := os.ReadFile(s.cfg.ManifestPath)
	if strings.Contains(string(kept), "broken-manifest") {
		t.Fatal("битый манифест не должен перезаписывать рабочий файл")
	}

	// валидный манифест сохраняется, делает .prev и пересобирает эталоны
	goodJSON := `{"dns_upstream":"127.0.0.1#5353","groups":[{"name":"base","entries":[{"v2fly":"telegram"},{"v2fly":"discord"}]}]}`
	goodReq, _ := json.Marshal(api.TemplateUploadRequest{Code: code, Name: templateManifest, Content: goodJSON})
	req = httptest.NewRequest(http.MethodPost, "/v1/templates/upload", strings.NewReader(string(goodReq)))
	rec = httptest.NewRecorder()
	s.handleTemplateUpload(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload manifest status=%d body=%s", rec.Code, rec.Body.String())
	}
	var upResp api.TemplatesResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &upResp); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(upResp.Summary, "dnsmasq_domains=2138") {
		t.Fatalf("ожидали summary в ответе, получили %+v", upResp)
	}
	prev, err := os.ReadFile(s.cfg.ManifestPath + ".prev")
	if err != nil || !strings.Contains(string(prev), "telegram") {
		t.Fatalf("должен сохраниться .prev манифеста: %v", err)
	}

	// /v1/templates/sync-v2fly
	req = httptest.NewRequest(http.MethodPost, "/v1/templates/sync-v2fly", strings.NewReader(string(body)))
	rec = httptest.NewRecorder()
	s.handleTemplatesSyncV2Fly(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "dnsmasq_domains=2138") {
		t.Fatalf("sync-v2fly status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestManifestApplyFailureRestoresPriorState(t *testing.T) {
	for _, exists := range []bool{true, false} {
		s, _ := newTestTemplateServer(t, `#!/bin/sh
case " $* " in *" --plan "*) exit 0 ;; *) exit 1 ;; esac
`)
		path := s.cfg.ManifestPath
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !exists {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
		rec := httptest.NewRecorder()
		s.uploadManifest(rec, `{"dns_upstream":"localhost","groups":[{"name":"replacement"}]}`)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("expected failed apply, status=%d", rec.Code)
		}
		after, err := os.ReadFile(path)
		if exists && (err != nil || string(after) != string(before)) {
			t.Fatal("old manifest was not restored")
		}
		if !exists && !os.IsNotExist(err) {
			t.Fatal("failed first upload left an active manifest")
		}
	}
}
