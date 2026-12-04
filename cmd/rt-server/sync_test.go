package main

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"router-toggle/internal/api"
	"router-toggle/internal/nodes"
	"router-toggle/internal/store"
)

func TestMaskSub(t *testing.T) {
	got := maskSub("https://sub.example.org/AbCdEf123456")
	if got != "https://sub.example.org/…3456" || strings.Contains(got, "AbCd") {
		t.Fatal(got)
	}
	if maskSub("") != "" {
		t.Fatal("пустая ссылка")
	}
}

func TestNextSync(t *testing.T) {
	loc := time.FixedZone("msk", 3*3600)
	before := time.Date(2026, 10, 12, 5, 0, 0, 0, loc)
	if got := nextSync(before); !got.Equal(time.Date(2026, 10, 12, 6, 30, 0, 0, loc)) {
		t.Fatal(got)
	}
	after := time.Date(2026, 10, 12, 6, 30, 0, 0, loc)
	if got := nextSync(after); !got.Equal(time.Date(2026, 10, 13, 6, 30, 0, 0, loc)) {
		t.Fatal(got)
	}
}

func TestSyncReport(t *testing.T) {
	added, removed := tagDiff([]string{"node-fi1", "node-old"}, []string{"node-fi1", "node-se1"})
	r := api.SyncResult{Router: api.RouterInfo{Name: "r-test"}, Status: "applied", Added: added, Removed: removed}
	if got := syncReport([]api.SyncResult{r}, false); !strings.Contains(got, "r-test · +se1 −old") {
		t.Fatal(got)
	}
	first := api.SyncResult{Router: api.RouterInfo{Name: "r-new"}, Status: "applied", First: true, Added: []string{"fi1", "se1"}}
	if got := syncReport([]api.SyncResult{first}, true); !strings.Contains(got, "переведён на ноды: fi1, se1") {
		t.Fatal(got)
	}
}

func TestPickPrimary(t *testing.T) {
	set := nodes.Set{Nodes: []nodes.Node{{Tag: "node-fi1"}, {Tag: "node-se1"}}}
	cases := []struct {
		fi, se float64
		want   string
	}{
		{50, 60, "node-fi1"},
		{50, 70, "node-se1"},
		{0, 10, "node-se1"},
		{0, 0, "node-fi1"},
		{15, 15, "node-fi1"},
	}
	for _, c := range cases {
		if got := pickPrimary(set, map[string]float64{"node-fi1": c.fi, "node-se1": c.se}); got != c.want {
			t.Fatalf("%v: %s", c, got)
		}
	}
	set.Primary = "node-se1"
	if got := pickPrimary(set, map[string]float64{"node-fi1": 70, "node-se1": 60}); got != "node-se1" {
		t.Fatal("без запаса основная не меняется", got)
	}
}

func TestPickPreferred(t *testing.T) {
	set := nodes.Set{Nodes: []nodes.Node{{Tag: "node-fi1"}, {Tag: "node-se1"}}, Preferred: "node-se1"}
	cases := []struct {
		fi, se float64
		want   string
	}{
		{90, 50, "node-se1"},
		{110, 50, "node-fi1"},
		{30, 0, "node-fi1"},
		{0, 0, "node-se1"},
	}
	for _, c := range cases {
		if got := pickPrimary(set, map[string]float64{"node-fi1": c.fi, "node-se1": c.se}); got != c.want {
			t.Fatalf("%v: %s", c, got)
		}
	}
	set.Primary = "node-fi1"
	if got := pickPrimary(set, map[string]float64{"node-fi1": 60, "node-se1": 50}); got != "node-se1" {
		t.Fatal("приоритетная возвращается при следующем замере", got)
	}
}

func TestManualOnlyNodeIsNeverAnAutomaticChoiceOrBackup(t *testing.T) {
	kz := nodes.Node{Tag: "node-kz1", Address: "kz1.example.org", ManualOnly: true}
	fi := nodes.Node{Tag: "node-edge-fi1"}
	de := nodes.Node{Tag: "node-de1"}
	set := nodes.Set{Nodes: []nodes.Node{kz, fi, de}, Primary: kz.Tag}
	speeds := map[string]float64{kz.Tag: 900, fi.Tag: 25, de.Tag: 49}

	if set.Main() != fi.Tag || set.Backup() != de.Tag || pickPrimary(set, speeds) != de.Tag {
		t.Fatal("автовыбор должен учитывать только обычные ноды")
	}
	if !set.Has(kz.Tag) {
		t.Fatal("Казахстан должен остаться доступен для выбора")
	}
	routes := nodes.ResolveResourceRoutes(map[string]string{nodes.ChatGPTResource: kz.Address}, map[string]nodes.Node{kz.Address: kz})
	if len(routes) != 1 || routes[0].Target == nil || routes[0].Target.Tag != kz.Tag {
		t.Fatal("явная маршрутизация ресурса через Казахстан должна сохраниться")
	}

	set.Preferred = kz.Tag
	if set.Main() != kz.Tag || set.Backup() != fi.Tag || pickPrimary(set, speeds) != kz.Tag {
		t.Fatal("ручная установка приоритета не должна пропадать")
	}

	set.Preferred = ""
	set.Nodes = []nodes.Node{kz}
	if set.Main() != "" || set.Backup() != "" || pickPrimary(set, speeds) != "" {
		t.Fatal("единственная нода для ручного выбора не должна становиться основной автоматически")
	}
}

func TestDevice(t *testing.T) {
	d := device(store.Router{TunnelPort: 22007, Firmware: "openwrt"})
	if !regexp.MustCompile(`^[A-Za-z0-9=-]{10,64}$`).MatchString(d.HWID) {
		t.Fatal(d.HWID)
	}
}

func TestSwitchReport(t *testing.T) {
	r := api.SyncResult{Router: api.RouterInfo{Name: "r-test"}, Status: "applied", Switched: true,
		Primary: "edge-se1", Speeds: map[string]float64{"edge-fi1": 20, "edge-se1": 41.5}}
	if got := syncReport([]api.SyncResult{r}, true); !strings.Contains(got, "основная теперь edge-se1 (edge-fi1 20, edge-se1 42 Мбит/с)") {
		t.Fatal(got)
	}
}

func TestLowMemMessage(t *testing.T) {
	var err error = &lowMemError{37448}
	var low *lowMemError
	if !errors.As(err, &low) || err.Error() != "замер пропущен, у роутера свободно 36 МБ" {
		t.Fatal(err)
	}
}
