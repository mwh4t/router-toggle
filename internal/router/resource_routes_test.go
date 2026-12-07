package router

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"router-toggle/internal/nodes"
)

func TestKeeneticResourceRoutes(t *testing.T) {
	r := &nodeRunner{fakeRunner: newFakeRunner(keeneticNodeFiles(t))}
	set := nodeSet(t, nodesSub)
	target := set.Nodes[0]
	targets := map[string]nodes.Node{target.Address: target}
	pilot := nodes.ResourceRoute{Resource: nodes.ChatGPTResource, Host: target.Address, Target: &target}
	r.files[keeneticOutboundsPath] = strings.Replace(r.files[keeneticOutboundsPath], "{ \"tag\": \"direct\"",
		nodes.Compact(pilot.Outbound(0))+",\n        { \"tag\": \"direct\"", 1)
	r.files[keeneticRoutingPath], _ = keeneticResourceRules(r.files[keeneticRoutingPath], r.files[keeneticRoutingPath], []nodes.ResourceRoute{pilot})

	choices := map[string]string{"api.openai.com": target.Address, "openai.com": "missing.example.org"}
	set.ResourceRoutes = nodes.ResolveResourceRoutes(choices, targets)
	if _, err := ApplyNodes(r, Keenetic{}, set, false); err != nil {
		t.Fatal(err)
	}
	specific := set.ResourceRoutes[0].Tag()
	blocked := set.ResourceRoutes[1].Tag()
	rules := r.files[keeneticRoutingPath]
	order := []string{specific, blocked, chatGPTRouteTag, `"balancerTag": "vless-reality"`, userRuleTag}
	previous := -1
	for _, marker := range order {
		pos := strings.Index(rules, marker)
		if pos <= previous {
			t.Fatalf("порядок правил для %s:\n%s", marker, rules)
		}
		previous = pos
	}
	if out := r.files[keeneticOutboundsPath]; !strings.Contains(out, `"protocol": "blackhole",`+"\n            "+`"tag": "`+blocked+`"`) {
		t.Fatal("отсутствующий сервер должен блокировать только свой ресурс")
	}
	if res, err := ApplyNodes(r, Keenetic{}, set, false); err != nil || res.Changed {
		t.Fatalf("повтор должен быть без изменений: %+v %v", res, err)
	}

	template := routingFixture(`"domain:youtube.com"`, "443")
	if _, err := ApplyTemplate(r, Keenetic{}, template, nil, false); err != nil {
		t.Fatal(err)
	}
	for _, marker := range []string{specific, blocked, chatGPTRouteTag, userRuleTag} {
		if !strings.Contains(r.files[keeneticRoutingPath], marker) {
			t.Fatalf("эталон потерял %s", marker)
		}
	}
	set.ResourceRoutes = nodes.ResolveResourceRoutes(map[string]string{nodes.ChatGPTResource: ""}, targets)
	if _, err := ApplyNodes(r, Keenetic{}, set, false); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{keeneticRoutingPath, keeneticOutboundsPath} {
		for _, tag := range []string{specific, blocked, chatGPTRouteTag} {
			if strings.Contains(r.files[file], tag) {
				t.Fatalf("сброс оставил %s в %s", tag, file)
			}
		}
	}
}

type resourceRunner struct{ *nodeRunner }

func (r resourceRunner) Run(cmd string) (string, error) {
	if strings.HasPrefix(cmd, "dnsmasq --test ") {
		r.calls = append(r.calls, cmd)
		return "", nil
	}
	return r.nodeRunner.Run(cmd)
}

func TestOpenWrtResourceRoutes(t *testing.T) {
	const dns = "server=/openai.com/127.0.0.1#5353\n\n# added by user\n\n# example.com\nserver=/example.com/127.0.0.1#5353\n"
	r := resourceRunner{&nodeRunner{fakeRunner: newFakeRunner(map[string]string{
		openwrtXrayConfigPath: openwrtConfigSample,
		openwrtServersPath:    dns,
	})}}
	set := nodeSet(t, nodesSub)
	target := set.Nodes[0]
	set.ResourceRoutes = nodes.ResolveResourceRoutes(
		map[string]string{nodes.ChatGPTResource: target.Address}, map[string]nodes.Node{target.Address: target},
	)
	if _, err := ApplyNodes(r, OpenWrt{}, set, false); err != nil {
		t.Fatal(err)
	}
	got := r.files[openwrtXrayConfigPath]
	dnsPos, rulePos, fallbackPos := strings.Index(got, "      outboundTag: dns-out"), strings.Index(got, `"ruleTag":"rt-chatgpt"`), strings.Index(got, "      balancerTag: proxy")
	if dnsPos < 0 || rulePos <= dnsPos || fallbackPos <= rulePos {
		t.Fatalf("порядок правил OpenWrt:\n%s", got)
	}
	gotDNS := r.files[openwrtServersPath]
	if !strings.Contains(gotDNS, "server=/chatgpt.com/127.0.0.1#5353") || !strings.Contains(gotDNS, "# example.com\n") ||
		!strings.Contains(strings.Join(r.calls, "\n"), "/etc/init.d/dnsmasq restart") {
		t.Fatalf("служебные DNS для OpenWrt:\n%s", gotDNS)
	}
	if res, err := ApplyNodes(r, OpenWrt{}, set, false); err != nil || res.Changed {
		t.Fatalf("повтор должен быть без изменений: %+v %v", res, err)
	}
	if _, err := ApplyTemplate(r, OpenWrt{}, "server=/youtube.com/127.0.0.1#5353\n", nil, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.files[openwrtServersPath], "server=/chatgpt.com/") {
		t.Fatal("эталон потерял домен привязки")
	}
	set.ResourceRoutes[0].Target = nil
	if _, err := ApplyNodes(r, OpenWrt{}, set, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.files[openwrtXrayConfigPath], `{"protocol":"blackhole","tag":"rt-chatgpt"}`) {
		t.Fatal("потерянная нода должна блокировать свой ресурс")
	}
	set.ResourceRoutes = []nodes.ResourceRoute{}
	if _, err := ApplyNodes(r, OpenWrt{}, set, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.files[openwrtServersPath], resourceDNSStart) ||
		strings.Contains(r.files[openwrtXrayConfigPath], chatGPTRouteTag) {
		t.Fatal("сброс оставил правило или DNS")
	}
}

func TestOpenWrtResourceDNSFiltersRegexAndKeyword(t *testing.T) {
	set := nodeSet(t, nodesSub)
	target := set.Nodes[0]
	routes := nodes.ResolveResourceRoutesWith(
		map[string]string{nodes.ChatGPTResource: target.Address, "category:roblox": target.Address},
		map[string]nodes.Node{target.Address: target},
		func(category string) []string {
			if category == "openai" {
				return []string{
					"domain:chatgpt.com",
					"full:cdn.openaimerge.com",
					"keyword:openai",
					`regexp:^chatgpt-async-webps-prod-\S+\.webpubsub\.azure\.com$`,
				}
			}
			if category == "roblox" {
				return []string{"domain:roblox.com", "domain:rbxcdn.com"}
			}
			return nil
		},
	)
	dns, err := openwrtWithResourceDNS("server=/telegram.org/127.0.0.1#5353\n", routes)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"server=/chatgpt.com/", "server=/cdn.openaimerge.com/", "server=/roblox.com/", "server=/rbxcdn.com/"} {
		if !strings.Contains(dns, want) {
			t.Fatalf("в dnsmasq не хватает %s:\n%s", want, dns)
		}
	}
	for _, bad := range []string{"keyword:", "regexp:", "webpubsub"} {
		if strings.Contains(dns, bad) {
			t.Fatalf("в dnsmasq попало не-доменное правило %q:\n%s", bad, dns)
		}
	}
	xrayRule := resourceRule(routes[0], "all-in")
	if !strings.Contains(xrayRule, `"domain:chatgpt.com"`) && !strings.Contains(xrayRule, `"domain:roblox.com"`) {
		t.Fatalf("xray правило: %s", xrayRule)
	}
}

func TestResourceConfigsWithXray(t *testing.T) {
	binary := os.Getenv("XRAY_TEST_BINARY")
	if binary == "" {
		t.Skip("set XRAY_TEST_BINARY to validate generated JSON and YAML with Xray")
	}
	set := nodeSet(t, nodesSub)
	third := set.Nodes[0]
	third.Tag = "node-kz1"
	third.Address = "kz1.example.org"
	set.Nodes = append(set.Nodes, third)
	set.Primary = third.Tag
	for i := range set.Nodes {
		set.Nodes[i].PublicKey = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	}
	targets := make(map[string]nodes.Node, len(set.Nodes))
	for _, node := range set.Nodes {
		targets[node.Address] = node
	}
	set.ResourceRoutes = nodes.ResolveResourceRoutes(map[string]string{
		nodes.ChatGPTResource: set.Nodes[0].Address,
		nodes.ClaudeResource:  set.Nodes[1].Address,
		nodes.GeminiResource:  third.Address,
		"example.com":         "missing.example.org",
		"my-site.example.org": set.Nodes[0].Address,
	}, targets)
	presetDomains := []string{"claude.ai", "gemini.google.com", "generativelanguage.googleapis.com"}
	t.Run("keenetic", func(t *testing.T) {
		routing := routingFixture(`"domain:telegram.org"`, "443")
		plan, err := (Keenetic{}).PlanNodes(newFakeRunner(map[string]string{
			keeneticOutboundsPath: keeneticOutboundsSample, keeneticRoutingPath: routing,
		}), set)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		for _, ch := range plan.Changes {
			if ch.Path == keeneticRoutingPath {
				if !strings.Contains(ch.Content, `"selector":["node-kz1"]`) {
					t.Fatal("Keenetic не выбрал Казахстан основным")
				}
				for _, domain := range presetDomains {
					if !strings.Contains(ch.Content, `"domain:`+domain+`"`) {
						t.Fatalf("Keenetic: нет маршрута для %s", domain)
					}
				}
			}
			if err := os.WriteFile(filepath.Join(dir, filepath.Base(ch.Path)), []byte(ch.Content), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if out, err := exec.Command(binary, "run", "-test", "-confdir", dir).CombinedOutput(); err != nil {
			t.Fatalf("Xray: %v\n%s", err, out)
		}
	})
	t.Run("openwrt", func(t *testing.T) {
		text, err := openwrtWithNodes(openwrtConfigSample, set)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, `"selector":["node-kz1"]`) {
			t.Fatal("OpenWrt не выбрал Казахстан основным")
		}
		dns, err := openwrtWithResourceDNS("server=/telegram.org/127.0.0.1#5353\n", set.ResourceRoutes)
		if err != nil {
			t.Fatal(err)
		}
		for _, domain := range presetDomains {
			if !strings.Contains(text, `"domain:`+domain+`"`) || !strings.Contains(dns, "server=/"+domain+"/") {
				t.Fatalf("OpenWrt: нет маршрута или FakeDNS для %s", domain)
			}
		}
		if strings.Contains(dns, "server=/google.com/") {
			t.Fatal("Gemini направил в VPN все домены Google")
		}
		file := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(file, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(binary, "run", "-test", "-c", file).CombinedOutput(); err != nil {
			t.Fatalf("Xray: %v\n%s", err, out)
		}
	})
}
