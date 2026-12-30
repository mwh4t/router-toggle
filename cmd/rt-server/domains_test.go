package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"

	"google.golang.org/protobuf/encoding/protowire"

	"router-toggle/internal/api"
	"router-toggle/internal/auth"
	"router-toggle/internal/geosite"
	"router-toggle/internal/router"
	"router-toggle/internal/store"
)

func TestPrepareBatchDomains(t *testing.T) {
	s := &server{}
	rc := store.Router{ID: 1, Firmware: router.FirmwareOpenWrt}
	a := actor{admin: true}

	entries, code := s.prepareBatchDomains(rc, a, router.KindDomain, []string{
		"https://www.Letterboxd.com/films",
		"letterboxd.com",
		" ltrbxd.com ",
	})
	if code != "" {
		t.Fatalf("unexpected error code: %s", code)
	}
	want := []router.DomainEntry{
		{Kind: router.KindDomain, Name: "letterboxd.com"},
		{Kind: router.KindDomain, Name: "ltrbxd.com"},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("got %+v, want %+v", entries, want)
	}

	if _, code := s.prepareBatchDomains(rc, a, router.KindCategory, []string{"youtube"}); code != api.ErrDomainInvalid {
		t.Fatalf("category batch must fail with ErrDomainInvalid, got %s", code)
	}
	if _, code := s.prepareBatchDomains(rc, a, router.KindDomain, []string{"not a domain"}); code != api.ErrDomainInvalid {
		t.Fatalf("invalid domain must fail with ErrDomainInvalid, got %s", code)
	}
	if _, code := s.prepareBatchDomains(rc, a, router.KindDomain, []string{"letterboxd.com", "   "}); code != api.ErrDomainInvalid {
		t.Fatalf("blank entry in batch must fail with ErrDomainInvalid, got %s", code)
	}
	tooMany := make([]string, maxBatchDomains+1)
	for i := range tooMany {
		tooMany[i] = "example.com"
	}
	if _, code := s.prepareBatchDomains(rc, a, router.KindDomain, tooMany); code != api.ErrDomainInvalid {
		t.Fatalf("oversized batch must fail with ErrDomainInvalid, got %s", code)
	}
}

func TestMergeBatchDomains(t *testing.T) {
	current := []router.DomainEntry{{Kind: router.KindDomain, Name: "existing.com"}}
	batch := []router.DomainEntry{
		{Kind: router.KindDomain, Name: "existing.com"},
		{Kind: router.KindDomain, Name: "elsewhere.com"},
		{Kind: router.KindDomain, Name: "fresh.com"},
	}
	next, added := mergeBatchDomains(current, batch, func(e router.DomainEntry) bool {
		return e.Name == "elsewhere.com"
	})
	if !reflect.DeepEqual(added, []string{"fresh.com"}) {
		t.Fatalf("got added=%v, want [fresh.com]", added)
	}
	if len(next) != 2 || next[1].Name != "fresh.com" {
		t.Fatalf("unexpected merged entries: %+v", next)
	}

	_, addedAll := mergeBatchDomains(next, batch, func(e router.DomainEntry) bool {
		return e.Name == "elsewhere.com"
	})
	if len(addedAll) != 0 {
		t.Fatalf("expected no newly added domains, got %v", addedAll)
	}
}

func TestHandleDomainSearchMatchAI(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/rt.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	makeRule := func(typ int, value string) []byte {
		var b []byte
		b = protowire.AppendTag(b, 1, protowire.VarintType)
		b = protowire.AppendVarint(b, uint64(typ))
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		return protowire.AppendString(b, value)
	}
	makeSite := func(code string, rules ...[]byte) []byte {
		var b []byte
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendString(b, code)
		for _, r := range rules {
			b = protowire.AppendTag(b, 2, protowire.BytesType)
			b = protowire.AppendBytes(b, r)
		}
		return b
	}
	var dlc []byte
	dlc = protowire.AppendTag(dlc, 1, protowire.BytesType)
	dlc = protowire.AppendBytes(dlc, makeSite("TIKTOK", makeRule(geosite.TypeDomain, "tiktok.com")))
	dlc = protowire.AppendTag(dlc, 1, protowire.BytesType)
	dlc = protowire.AppendBytes(dlc, makeSite("BYTEDANCE", makeRule(geosite.TypeDomain, "tiktok.com"), makeRule(geosite.TypeDomain, "byteoversea.com")))
	dlc = protowire.AppendTag(dlc, 1, protowire.BytesType)
	dlc = protowire.AppendBytes(dlc, makeSite("ADOBE", makeRule(geosite.TypeDomain, "adobe.com"), makeRule(geosite.TypeDomain, "behance.net")))

	tmp := t.TempDir() + "/dlc.dat"
	if err := os.WriteFile(tmp, dlc, 0o600); err != nil {
		t.Fatalf("write dlc: %v", err)
	}
	geo := geosite.NewIndex()
	if err := geo.Load(tmp); err != nil {
		t.Fatalf("load dlc: %v", err)
	}

	rid, err := st.AddRouter(store.Router{Name: "test", Firmware: router.FirmwareOpenWrt, TunnelPort: 22001})
	if err != nil {
		t.Fatalf("add router: %v", err)
	}

	s := &server{cfg: &Config{AdminCode: "ADMIN-CODE"}, st: st, geo: geo, limiter: auth.NewLimiter()}

	// exact label match
	body, _ := json.Marshal(api.DomainSearchRequest{Code: "ADMIN-CODE", RouterID: rid, Label: "tiktok", Domains: []string{"tiktok.com", "byteoversea.com"}})
	req := httptest.NewRequest(http.MethodPost, "/v1/domains/search", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	s.handleDomainSearch(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp api.DomainSearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode resp: %v", err)
	}
	if !resp.ExactLabel || len(resp.Matches) != 1 || resp.Matches[0].Name != "tiktok" {
		t.Fatalf("unexpected exact response: %+v", resp)
	}

	// non-exact match
	body2, _ := json.Marshal(api.DomainSearchRequest{Code: "ADMIN-CODE", RouterID: rid, Label: "behance", Domains: []string{"behance.net"}})
	req2 := httptest.NewRequest(http.MethodPost, "/v1/domains/search", bytes.NewReader(body2))
	rec2 := httptest.NewRecorder()
	s.handleDomainSearch(rec2, req2)
	var resp2 api.DomainSearchResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &resp2); err != nil {
		t.Fatalf("decode resp2: %v", err)
	}
	if resp2.ExactLabel || len(resp2.Matches) != 1 || resp2.Matches[0].Name != "adobe" {
		t.Fatalf("unexpected non-exact response: %+v", resp2)
	}
}
