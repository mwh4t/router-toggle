package main

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"router-toggle/internal/api"
	"router-toggle/internal/nodes"
	"router-toggle/internal/router"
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

func TestPickPrimaryUnmeasuredAndZeros(t *testing.T) {
	set := nodes.Set{Nodes: []nodes.Node{{Tag: "node-fi1"}, {Tag: "node-se1"}, {Tag: "node-de1"}}, Primary: "node-fi1"}
	// текущая нода отсутствует в замерах (429) — не переключаем
	if got := pickPrimary(set, map[string]float64{"node-se1": 50, "node-de1": 40}); got != "node-fi1" {
		t.Fatalf("незамеренная текущая нода переключилась на %s", got)
	}
	// ни одной измеренной авто-ноды
	if got := pickPrimary(set, map[string]float64{}); got != "node-fi1" {
		t.Fatalf("пустые замеры переключили на %s", got)
	}
	// приоритетная отсутствует в замерах (429)
	set.Preferred = "node-fi1"
	if got := pickPrimary(set, map[string]float64{"node-se1": 90}); got != "node-fi1" {
		t.Fatalf("незамеренная приоритетная переключилась на %s", got)
	}
	// все нули — основная не меняется
	set.Preferred = ""
	set.Primary = "node-se1"
	if got := pickPrimary(set, map[string]float64{"node-fi1": 0, "node-se1": 0}); got != "node-se1" {
		t.Fatalf("при нулях основная сменилась на %s", got)
	}
	// текущая замерена, другая попала под 429 — переключаем только при >=1.3x
	set.Primary = "node-fi1"
	if got := pickPrimary(set, map[string]float64{"node-fi1": 30, "node-se1": 38}); got != "node-fi1" {
		t.Fatalf("при недостаточном выигрыше переключилось на %s", got)
	}
	if got := pickPrimary(set, map[string]float64{"node-fi1": 30, "node-se1": 40}); got != "node-se1" {
		t.Fatalf("при >=1.3x не переключилось на node-se1: %s", got)
	}
}

type fakeNodesCtrl struct {
	router.Controller
	tags   []string
	speeds map[string]float64
	errs   map[string]error
}

func (f fakeNodesCtrl) NodeTags(router.Runner) ([]string, error) { return f.tags, nil }
func (f fakeNodesCtrl) PlanNodes(router.Runner, nodes.Set) (*router.Plan, error) {
	return &router.Plan{}, nil
}
func (f fakeNodesCtrl) RestartProxy(router.Runner) error            { return nil }
func (f fakeNodesCtrl) NodeProbe(router.Runner, string) (bool, error) { return true, nil }
func (f fakeNodesCtrl) NodeSpeed(_ router.Runner, tag string) (float64, error) {
	if err, ok := f.errs[tag]; ok {
		return 0, err
	}
	return f.speeds[tag], nil
}

type memRunner struct{}

func (memRunner) Run(string) (string, error) { return "100000\n", nil }

func TestMeasureNodesRateLimited(t *testing.T) {
	prev := nodeMeasurePause
	nodeMeasurePause = 0
	defer func() { nodeMeasurePause = prev }()

	set := nodes.Set{Nodes: []nodes.Node{{Tag: "node-fi1"}, {Tag: "node-se1"}, {Tag: "node-de1"}}}
	ctrl := fakeNodesCtrl{
		tags:   []string{"node-fi1", "node-se1", "node-de1"},
		speeds: map[string]float64{"node-se1": 42.5, "node-de1": 31.0},
		errs:   map[string]error{"node-fi1": router.ErrRateLimited},
	}
	speeds, limited, err := measureNodes(memRunner{}, ctrl, set)
	if err != nil {
		t.Fatalf("ожидалось продолжение при 429, получили %v", err)
	}
	if _, ok := speeds["node-fi1"]; ok {
		t.Fatalf("429-нода не должна попадать в speeds: %+v", speeds)
	}
	if strings.Join(limited, ",") != "node-fi1" {
		t.Fatalf("limited = %v", limited)
	}
	if speeds["node-se1"] != 42.5 || speeds["node-de1"] != 31.0 {
		t.Fatalf("остальные ноды не замерились: %+v", speeds)
	}
}

func TestPickPrimaryWeights(t *testing.T) {
	set := nodes.Set{
		Nodes: []nodes.Node{
			{Tag: "node-edge-fi1", Weight: 1.0},
			{Tag: "node-edge-se1", Weight: 1.05},
			{Tag: "node-edge-de1", Weight: 1.0},
			{Tag: "node-ru-fi1", Weight: 0.85},
			{Tag: "node-kz1", Weight: 0.45},
		},
		Primary: "node-kz1",
	}
	// равные скорости: kz1 (0.45) проигрывает edge-se1 (1.05) более чем в 2 раза
	speeds := map[string]float64{
		"node-edge-fi1": 9.0,
		"node-edge-se1": 9.0,
		"node-edge-de1": 9.0,
		"node-ru-fi1":   9.0,
		"node-kz1":      9.0,
	}
	if got := pickPrimary(set, speeds); got != "node-edge-se1" {
		t.Fatalf("weighted pick want node-edge-se1, got %s", got)
	}
	// ручной приоритет kz1 сравнивается по сырой скорости и не слетает
	set.Preferred = "node-kz1"
	if got := pickPrimary(set, speeds); got != "node-kz1" {
		t.Fatalf("preferred kz1 must stay on raw speeds, got %s", got)
	}
}

func TestRecordMeasureOutcome(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "rt.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id, err := st.AddRouter(store.Router{
		Name:       "r1",
		Firmware:   "openwrt",
		TunnelPort: 22199,
		SSHUser:    "root",
		AuthType:   "key",
		AuthSecret: "x",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPrimary(id, "node-fi1"); err != nil {
		t.Fatal(err)
	}
	initSpeeds := map[string]float64{"node-fi1": 10, "node-se1": 10}
	if err := st.SetSpeeds(id, initSpeeds); err != nil {
		t.Fatal(err)
	}
	rc, err := st.Router(id)
	if err != nil {
		t.Fatal(err)
	}
	set := nodes.Set{
		Nodes:   []nodes.Node{{Tag: "node-fi1"}, {Tag: "node-se1"}},
		Primary: "node-fi1",
	}
	s := &server{st: st}

	// dry=true must preview switch without persisting primary_tag
	var dryRes api.SyncResult
	drySet := set
	applyMeasureResult(s, rc, &drySet, &dryRes, map[string]float64{"node-fi1": 10, "node-se1": 50}, nil, true)
	if !dryRes.Switched || drySet.Primary != "node-se1" {
		t.Fatalf("dry preview expected switch to node-se1, got switched=%v primary=%s", dryRes.Switched, drySet.Primary)
	}
	afterDry, err := st.Router(id)
	if err != nil {
		t.Fatal(err)
	}
	if afterDry.Primary != "node-fi1" {
		t.Fatalf("dry run mutated stored primary: %s", afterDry.Primary)
	}
	if afterDry.Speeds["node-se1"] != 50 {
		t.Fatalf("dry run did not save full speeds: %+v", afterDry.Speeds)
	}

	// rate-limited partial measure must not mutate stored primary or speeds
	if err := st.SetSpeeds(id, initSpeeds); err != nil {
		t.Fatal(err)
	}
	var limRes api.SyncResult
	limSet := set
	applyMeasureResult(s, rc, &limSet, &limRes, map[string]float64{"node-fi1": 10, "node-se1": 90}, []string{"node-de1"}, false)
	if limRes.Switched || limSet.Primary != "node-fi1" {
		t.Fatalf("partial measure switched primary: switched=%v primary=%s", limRes.Switched, limSet.Primary)
	}
	afterLim, err := st.Router(id)
	if err != nil {
		t.Fatal(err)
	}
	if afterLim.Primary != "node-fi1" || afterLim.Speeds["node-se1"] != 10 {
		t.Fatalf("partial measure mutated DB: primary=%s speeds=%+v", afterLim.Primary, afterLim.Speeds)
	}
}
