package main

import (
	"reflect"
	"testing"

	"router-toggle/internal/api"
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
