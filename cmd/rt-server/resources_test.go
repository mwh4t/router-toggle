package main

import (
	"path/filepath"
	"slices"
	"testing"

	"router-toggle/internal/nodes"
	"router-toggle/internal/store"
)

func TestResourceTargetsFromSubscription(t *testing.T) {
	fi := nodes.Node{Address: "fi.example.org", Name: "Финляндия · Роутер", Tag: "node-fi"}
	se := nodes.Node{Address: "se.example.org", Name: "Швеция · Роутер", Tag: "node-se"}
	kz := nodes.Node{Address: "kz.example.org", Name: "Казахстан · XHTTP", Tag: "node-kz", Mode: "packet-up"}
	extra := nodes.Node{Address: "unrelated.example.org", Name: "Телефон", Tag: "node-unrelated"}
	raw := nodes.Set{Nodes: []nodes.Node{fi, se, kz, extra}}
	set, targets := subscriptionNodes(raw, "· Роутер", nil, []string{kz.Address})
	if !slices.Equal(set.Tags(), []string{fi.Tag, se.Tag}) || len(targets) != 3 || targets[kz.Address].Mode != "packet-up" {
		t.Fatal("состав основной группы и доступных привязок")
	}
	choices := map[string]string{nodes.ChatGPTResource: kz.Address}
	set.ResourceRoutes = nodes.ResolveResourceRoutes(choices, targets)
	originalHash := set.Hash()
	response := resourceResponse(set, targets, "")
	wantPresets := []string{nodes.ChatGPTResource, nodes.ClaudeResource, nodes.GeminiResource}
	if len(response.Presets) != len(wantPresets) {
		t.Fatalf("пресеты API: %v", response.Presets)
	}
	for i, resource := range wantPresets {
		if response.Presets[i].Resource != resource || !nodes.IsResourcePreset(resource) {
			t.Fatalf("неизвестный пресет: %q", response.Presets[i].Resource)
		}
	}
	if response.Bindings[0].Status != "pending" {
		t.Fatal("сохранённую привязку нельзя выдавать за применённую")
	}
	other := kz
	other.Port = 8443
	raw.Nodes = append(raw.Nodes, other)
	_, targets = subscriptionNodes(raw, "· Роутер", nil, []string{kz.Address})
	set.ResourceRoutes = nodes.ResolveResourceRoutes(choices, targets)
	if set.Hash() == originalHash || set.ResourceRoutes[0].Target != nil {
		t.Fatal("неоднозначный хост должен считаться недоступным")
	}
	response = resourceResponse(set, targets, set.Hash())
	if response.Bindings[0].Status != "unavailable" {
		t.Fatal("сброс недоступного хоста должен отражаться в API")
	}
}

func TestAdditionalRouterHost(t *testing.T) {
	fi := nodes.Node{Address: "fi.example.org", Name: "Финляндия · Роутер", Tag: "node-fi"}
	se := nodes.Node{Address: "se.example.org", Name: "Швеция · Роутер", Tag: "node-se"}
	kz := nodes.Node{Address: "kz.example.org", Name: "Казахстан · XHTTP", Tag: "node-kz", Mode: "packet-up"}
	res := nodes.Node{Address: "service.example.org", Name: "Сервис", Tag: "node-service"}
	raw := nodes.Set{Nodes: []nodes.Node{kz, fi, res, se}}
	set, targets := subscriptionNodes(raw, "· Роутер", []string{kz.Address}, []string{kz.Address, res.Address})
	if !slices.Equal(set.Tags(), []string{fi.Tag, se.Tag, kz.Tag}) || len(targets) != 4 || set.Main() != fi.Tag {
		t.Fatalf("ноды: %v, доступные привязки: %d, основная: %s", set.Tags(), len(targets), set.Main())
	}
	set.Primary = kz.Tag
	if bal := set.Balancer("proxy"); bal.Selector[0] != kz.Tag || bal.FallbackTag != fi.Tag {
		t.Fatalf("балансировщик Казахстана: %+v", bal)
	}
	if choice := pickPrimary(set, map[string]float64{fi.Tag: 63, se.Tag: 65}, kz.Tag); choice != kz.Tag {
		t.Fatalf("новая приоритетная нода ещё не измерена: %s", choice)
	}
	conflicting := kz
	conflicting.Tag = "node-kz-2"
	conflicting.Port = 8443
	raw.Nodes = append(raw.Nodes, conflicting)
	set, targets = subscriptionNodes(raw, "· Роутер", []string{kz.Address}, nil)
	if _, ok := targets[kz.Address]; ok || set.Has(kz.Tag) {
		t.Fatal("неоднозначный хост попал в список выбора")
	}
}

func TestResourceRoutesPersist(t *testing.T) {
	path := filepath.Join(t.TempDir(), "routers.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	id, err := db.AddRouter(store.Router{Name: "Keenetic", Firmware: "keenetic", TunnelPort: 22001, SSHUser: "root"})
	if err != nil {
		t.Fatal(err)
	}
	old, err := db.Router(id)
	if err != nil || old.ResourceRoutes != nil {
		t.Fatalf("миграция существующего роутера: %v %v", old.ResourceRoutes, err)
	}
	if err := db.SetNodesHash(id, "old"); err != nil {
		t.Fatal(err)
	}
	if err := db.SetResourceRoutes(id, map[string]string{nodes.ChatGPTResource: "kz.example.org"}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	got, err := db.Router(id)
	if err != nil || got.ResourceRoutes[nodes.ChatGPTResource] != "kz.example.org" || got.NodesHash != "" {
		t.Fatalf("после повторного запуска: %v %v", got.ResourceRoutes, err)
	}
}
