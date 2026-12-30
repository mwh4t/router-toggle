package geosite

import (
	"testing"

	"google.golang.org/protobuf/encoding/protowire"
)

func rule(typ int, value string) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(typ))
	b = protowire.AppendTag(b, 2, protowire.BytesType)
	return protowire.AppendString(b, value)
}

func site(code string, rules ...[]byte) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, code)
	for _, r := range rules {
		b = protowire.AppendTag(b, 2, protowire.BytesType)
		b = protowire.AppendBytes(b, r)
	}
	return b
}

func list(sites ...[]byte) []byte {
	var b []byte
	for _, s := range sites {
		b = protowire.AppendTag(b, 1, protowire.BytesType)
		b = protowire.AppendBytes(b, s)
	}
	return b
}

func sample() *Index {
	data := list(
		site("NETFLIX",
			rule(TypeDomain, "netflix.com"),
			rule(TypeFull, "www.netflix.net"),
			rule(TypePlain, "netflix"),
			rule(TypeRegex, `^nflx.*\.com$`)),
		site("NETFLIX-ADS", rule(TypeDomain, "ads.netflix.com")),
		site("CATEGORY-MEDIA", rule(TypeDomain, "x.com")),
	)
	sets, err := parse(data)
	if err != nil {
		panic(err)
	}
	return &Index{sets: sets}
}

func TestExpandSkipsKeywordAndRegex(t *testing.T) {
	domains, skipped := sample().Expand("netflix")
	if len(domains) != 2 || skipped != 2 {
		t.Fatalf("domains=%v skipped=%d", domains, skipped)
	}
}

func TestSearchExactFirstAndHidden(t *testing.T) {
	m := sample().Search("netflix", 10)
	if len(m) != 2 || m[0].Name != "netflix" {
		t.Fatalf("получил %+v", m)
	}
	if len(sample().Search("category", 10)) != 0 {
		t.Fatal("служебная категория попала в поиск")
	}
}

func TestSearchByDomainInside(t *testing.T) {
	x := sample()
	x.sets["wikimedia"] = []Rule{{Type: TypeDomain, Value: "wikipedia.org"}}
	m := x.Search("wikipedia", 10)
	if len(m) != 1 || m[0].Name != "wikimedia" {
		t.Fatalf("получил %+v", m)
	}
}

func TestExpandXrayAndAliases(t *testing.T) {
	x := sample()
	x.sets["openai"] = []Rule{
		{Type: TypeDomain, Value: "chatgpt.com"},
		{Type: TypeFull, Value: "cdn.openaimerge.com"},
		{Type: TypePlain, Value: "openai"},
		{Type: TypeRegex, Value: `^chatgpt.*\.azure\.com$`},
	}
	x.sets["google-gemini"] = []Rule{{Type: TypeDomain, Value: "gemini.google.com"}}
	got := x.ExpandXray("openai")
	if len(got) != 4 {
		t.Fatalf("ExpandXray=%v", got)
	}
	m := x.Search("chatgpt", 10)
	if len(m) == 0 || m[0].Name != "openai" {
		t.Fatalf("alias search chatgpt: %+v", m)
	}
	m = x.Search("gemini", 10)
	if len(m) == 0 || m[0].Name != "google-gemini" {
		t.Fatalf("alias search gemini: %+v", m)
	}
}

func TestSearchDomainSubdomainAndURL(t *testing.T) {
	x := sample()
	x.sets["epicgames"] = []Rule{
		{Type: TypeDomain, Value: "epicgames.com"},
		{Type: TypeFull, Value: "cdn.epicgames.net"},
	}
	x.sets["store-misc"] = []Rule{{Type: TypeDomain, Value: "unrelated.example"}}

	for _, q := range []string{"epicgames.com", "store.epicgames.com", "https://www.epicgames.com/store"} {
		m := x.Search(q, 10)
		if len(m) == 0 || m[0].Name != "epicgames" {
			t.Fatalf("query %q expected epicgames first, got %+v", q, m)
		}
	}
	// Exact full rule matches exact domain, not arbitrary subdomain
	m := x.Search("cdn.epicgames.net", 10)
	if len(m) == 0 || m[0].Name != "epicgames" {
		t.Fatalf("exact TypeFull match failed: %+v", m)
	}
	if m := x.Search("sub.cdn.epicgames.net", 10); len(m) != 0 {
		t.Fatalf("TypeFull matched subdomain unexpectedly: %+v", m)
	}
}

func TestSearchRussianAliasesNormalized(t *testing.T) {
	x := sample()
	x.sets["tiktok"] = []Rule{{Type: TypeDomain, Value: "tiktok.com"}}
	x.sets["youtube"] = []Rule{{Type: TypeDomain, Value: "youtube.com"}}
	x.sets["telegram"] = []Rule{{Type: TypeDomain, Value: "t.me"}}
	x.sets["google-gemini"] = []Rule{{Type: TypeDomain, Value: "gemini.google.com"}}

	for _, q := range []string{"тикток", "Тик ток", "тик-ток", "тик_ток"} {
		m := x.Search(q, 5)
		if len(m) == 0 || m[0].Name != "tiktok" {
			t.Fatalf("query %q expected tiktok first, got %+v", q, m)
		}
	}
	if m := x.Search("ютьюб", 5); len(m) == 0 || m[0].Name != "youtube" {
		t.Fatalf("expected youtube for ютьюб, got %+v", m)
	}
	if m := x.Search("телега", 5); len(m) == 0 || m[0].Name != "telegram" {
		t.Fatalf("expected telegram for телега, got %+v", m)
	}
	if m := x.Search("гугл джемини", 5); len(m) == 0 || m[0].Name != "google-gemini" {
		t.Fatalf("expected google-gemini for гугл джемини, got %+v", m)
	}
}

func TestMatchAIExactNonExactAndStrictCoverage(t *testing.T) {
	x := NewIndex()
	x.sets["tiktok"] = []Rule{
		{Type: TypeDomain, Value: "tiktok.com"},
		{Type: TypeDomain, Value: "tiktokv.com"},
		{Type: TypeDomain, Value: "musical.ly"},
	}
	x.sets["bytedance"] = make([]Rule, 250)
	x.sets["bytedance"][0] = Rule{Type: TypeDomain, Value: "tiktok.com"}
	x.sets["bytedance"][1] = Rule{Type: TypeDomain, Value: "tiktokv.com"}
	x.sets["bytedance"][2] = Rule{Type: TypeDomain, Value: "musical.ly"}
	x.sets["bytedance"][3] = Rule{Type: TypeDomain, Value: "ibytedtos.com"}
	x.sets["bytedance"][4] = Rule{Type: TypeDomain, Value: "byteoversea.com"}
	for i := 5; i < 250; i++ {
		x.sets["bytedance"][i] = Rule{Type: TypeDomain, Value: "bd.example"}
	}
	x.sets["connectivity-check"] = []Rule{
		{Type: TypeFull, Value: "test.steampowered.com"},
	}
	x.sets["steam"] = []Rule{
		{Type: TypeDomain, Value: "steampowered.com"},
		{Type: TypeDomain, Value: "steamcommunity.com"},
	}
	x.sets["xai"] = []Rule{{Type: TypeDomain, Value: "x.ai"}}
	x.sets["twitter"] = []Rule{{Type: TypeDomain, Value: "x.com"}}
	x.sets["adobe"] = []Rule{{Type: TypeDomain, Value: "adobe.com"}, {Type: TypeDomain, Value: "behance.net"}}
	x.sets["telegram"] = []Rule{{Type: TypeDomain, Value: "t.me"}}
	x.sets["empty-label"] = []Rule{{Type: TypeDomain, Value: "other.example"}}

	// exact label returns single focused category and drops conglomerate
	m, exact := x.MatchAI("tiktok", []string{"tiktok.com", "tiktokv.com", "musical.ly", "ibytedtos.com", "byteoversea.com"}, 2)
	if !exact || len(m) != 1 || m[0].Name != "tiktok" {
		t.Fatalf("expected exact [tiktok], got %+v exact=%v", m, exact)
	}

	// strict coverage does not match test.steampowered.com for steampowered.com
	m, exact = x.MatchAI("steam", []string{"steampowered.com", "steamcommunity.com"}, 2)
	if !exact || len(m) != 1 || m[0].Name != "steam" {
		t.Fatalf("expected exact [steam], got %+v exact=%v", m, exact)
	}
	m, exact = x.MatchAI("valve", []string{"steampowered.com"}, 2)
	if exact || len(m) != 1 || m[0].Name != "steam" {
		t.Fatalf("expected non-exact [steam] without connectivity-check, got %+v exact=%v", m, exact)
	}

	// non-exact label still finds covering parent
	m, exact = x.MatchAI("behance", []string{"behance.net"}, 2)
	if exact || len(m) != 1 || m[0].Name != "adobe" {
		t.Fatalf("expected non-exact [adobe], got %+v exact=%v", m, exact)
	}

	// telegram is skipped and 0-hit label does not match
	if m, _ := x.MatchAI("telegram", []string{"t.me"}, 2); len(m) != 0 {
		t.Fatalf("expected telegram skipped, got %+v", m)
	}
	if m, _ := x.MatchAI("empty-label", []string{"nowhere.example"}, 2); len(m) != 0 {
		t.Fatalf("expected 0-hit label not matched, got %+v", m)
	}
}
