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
	set.Primary, set.Preferred = kz.Tag, kz.Tag
	if bal := set.Balancer("proxy"); bal.Selector[0] != kz.Tag || bal.FallbackTag != fi.Tag {
		t.Fatalf("балансировщик Казахстана: %+v", bal)
	}
	if choice := pickPrimary(set, map[string]float64{fi.Tag: 63, se.Tag: 65}); choice != kz.Tag {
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

func TestRelayKeepsNodeTagsAndResourceBindings(t *testing.T) {
	fi := nodes.Node{
		Address: "edge-fi.example.org", Port: 8443, ServerName: "edge-fi.example.org",
		Name: "Финляндия · Роутер", Tag: "node-edge-fi",
	}
	se := nodes.Node{
		Address: "edge-se.example.org", Port: 443, ServerName: "edge-se.example.org",
		Name: "Швеция · Роутер", Tag: "node-edge-se",
	}
	set, targets := subscriptionNodes(nodes.Set{Nodes: []nodes.Node{fi, se}}, "· Роутер", nil, nil)
	endpoints := map[string]RouterEndpoint{fi.Address: {Host: se.Address, Port: 443, RouterIDs: []int{2}}}
	applyRouterEndpoints(1, set, targets, endpoints)
	if set.Nodes[0].Address != fi.Address || set.Nodes[0].Port != fi.Port ||
		targets[fi.Address].Address != fi.Address {
		t.Fatal("изменилось прямое подключение роутера вне списка")
	}
	applyRouterEndpoints(2, set, targets, endpoints)

	if !slices.Equal(set.Tags(), []string{fi.Tag, se.Tag}) {
		t.Fatalf("изменились теги нод: %v", set.Tags())
	}
	if set.Nodes[0].Address != se.Address || set.Nodes[0].Port != 443 || set.Nodes[0].ServerName != fi.ServerName {
		t.Fatal("фиксация адреса нарушила TLS-имя или не направила ноду на ретранслятор")
	}
	if set.Nodes[1].Address != se.Address || set.Nodes[1].ServerName != se.ServerName || len(targets) != 2 {
		t.Fatal("поменялся соседний сервер")
	}
	routes := nodes.ResolveResourceRoutes(map[string]string{nodes.GeminiResource: fi.Address}, targets)
	if len(routes) != 1 || routes[0].Host != fi.Address || routes[0].Target == nil ||
		routes[0].Target.Tag != fi.Tag || routes[0].Target.Address != se.Address {
		t.Fatal("привязка к прежнему адресу не сохранилась")
	}
}

func TestDesktopRelayDoesNotRenumberRouterHost(t *testing.T) {
	fi := nodes.Node{Address: "edge-fi1.example.org", Name: "Финляндия · Роутер", Port: 8443, Tag: "node-edge-fi1"}
	se := nodes.Node{Address: "edge-se1.example.org", Name: "Швеция · Роутер", Port: 443, Tag: "node-edge-se1-2"}
	desktop := nodes.Node{
		Address: se.Address, Port: 443, Name: "Финляндия · XHTTP",
		ServerName: "cdn-fi1.example.org", Tag: "node-edge-se1",
	}
	raw := nodes.Set{Nodes: []nodes.Node{desktop, fi, se}}
	set, targets := subscriptionNodes(raw, "· Роутер", nil, nil)
	if !slices.Equal(set.Tags(), []string{"node-edge-fi1", "node-edge-se1"}) {
		t.Fatalf("теги роутеров: %v", set.Tags())
	}
	target := targets[se.Address]
	if target.Tag != "node-edge-se1" || target.Name != se.Name {
		t.Fatalf("привязка к Швеции: %+v", target)
	}
	speeds := shortSpeeds(set, map[string]float64{
		fi.Tag: 21.14, "node-edge-se1": 39.56, "node-edge-se1-2": 75,
	})
	if len(speeds) != 2 || speeds["edge-se1"] != 39.6 || speeds["edge-fi1"] != 21.1 {
		t.Fatalf("замеры роутеров: %v", speeds)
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

func TestResolveResourceRoutesUsesV2flyExpander(t *testing.T) {
	kz := nodes.Node{Address: "kz.example.org", Name: "Казахстан · XHTTP", Tag: "node-kz"}
	targets := map[string]nodes.Node{kz.Address: kz}
	called := []string{}
	routes := nodes.ResolveResourceRoutesWith(
		map[string]string{
			nodes.ChatGPTResource: kz.Address,
			nodes.ClaudeResource:  kz.Address,
			nodes.GeminiResource:  kz.Address,
			"category:roblox":     kz.Address,
		},
		targets,
		func(category string) []string {
			called = append(called, category)
			return map[string][]string{
				"openai":        {"domain:chatgpt.com", "domain:openai.com", "full:openaicom.imgix.net"},
				"anthropic":     {"domain:claude.ai", "domain:anthropic.com"},
				"google-gemini": {"domain:gemini.google.com", "domain:deepmind.google"},
				"roblox":        {"domain:roblox.com", "domain:rbxcdn.com"},
			}[category]
		},
	)
	if len(called) != 4 {
		t.Fatalf("ожидали 4 категории, получили %v", called)
	}
	byRes := map[string]nodes.ResourceRoute{}
	for _, r := range routes {
		byRes[r.Resource] = r
	}
	if !slices.Contains(byRes[nodes.GeminiResource].Matchers(), "domain:deepmind.google") {
		t.Fatalf("Gemini должен брать домены из google-gemini: %v", byRes[nodes.GeminiResource].Matchers())
	}
	if !slices.Contains(byRes["category:roblox"].Matchers(), "domain:rbxcdn.com") {
		t.Fatalf("category:roblox должен раскрываться через v2fly: %v", byRes["category:roblox"].Matchers())
	}
}
