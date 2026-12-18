package router

import (
	"strings"
	"testing"

	"router-toggle/internal/nodes"
)

func TestDiscordVoiceRoutes(t *testing.T) {
	for _, resource := range []string{"category:discord", "discord.com", "discord.gg"} {
		t.Run(resource, func(t *testing.T) {
			set := nodeSet(t, nodesSub)
			target := set.Nodes[1]
			set.ResourceRoutes = nodes.ResolveResourceRoutesWith(map[string]string{resource: target.Address}, map[string]nodes.Node{target.Address: target}, func(string) []string { return []string{"domain:discord.com", "domain:discord.gg"} })
			tag := set.ResourceRoutes[0].Tag()
			udp := `"network":"udp","outboundTag":"` + tag + `","port":"50000-50030","ruleTag":"` + tag + `-voice"`
			check := func(s, inbounds, main string) {
				t.Helper()
				if strings.Count(s, udp) != 1 || !strings.Contains(s, inbounds+","+udp) || strings.Index(s, udp) >= strings.Index(s, main) || !strings.Contains(s, `"ruleTag":"`+tag+`"`) {
					t.Errorf("expected one priority voice rule and domain rule for %s, before %s", tag, main)
				}
			}
			// Keep the real Keenetic order: the catch-all UDP rule precedes domains.
			k := routingFixture(`"domain:discord.com"`, "443,50000-50030")
			spans, err := routingRules(k)
			if err != nil {
				t.Fatal(err)
			}
			one, two := spans[0], spans[1]
			k = k[:one.start] + k[two.start:two.end] + k[one.end:two.start] + k[one.start:one.end] + k[two.end:]
			updated, err := keeneticResourceRules(k, k, set.ResourceRoutes)
			if err != nil {
				t.Fatal(err)
			}
			check(updated, `"inboundTag":["redirect","tproxy"]`, `"outboundTag": "vless-reality"`)
			for _, routes := range [][]nodes.ResourceRoute{nil, set.ResourceRoutes} {
				again, err := keeneticResourceRules(updated, k, routes)
				if err != nil || again != updated {
					t.Fatalf("Keenetic reapply/template changed voice priority: %v", err)
				}
			}
			reset, err := keeneticResourceRules(updated, updated, []nodes.ResourceRoute{})
			if err != nil || reset != k {
				t.Fatalf("Keenetic reset: %v", err)
			}
			ow := resourceRunner{&nodeRunner{fakeRunner: newFakeRunner(map[string]string{openwrtXrayConfigPath: openwrtConfigSample, openwrtServersPath: "server=/example.org/127.0.0.1#5353\n"})}}
			if _, err := ApplyNodes(ow, OpenWrt{}, set, false); err != nil {
				t.Fatal(err)
			}
			check(ow.files[openwrtXrayConfigPath], `"inboundTag":["all-in"]`, "balancerTag: proxy")
			if res, err := ApplyNodes(ow, OpenWrt{}, set, false); err != nil || res.Changed {
				t.Fatalf("OpenWrt reapply: %v", err)
			}
			set.ResourceRoutes = []nodes.ResourceRoute{}
			if _, err := ApplyNodes(ow, OpenWrt{}, set, false); err != nil {
				t.Fatal(err)
			}
			if got := ow.files[openwrtXrayConfigPath]; strings.Contains(got, tag) || !strings.Contains(got, "balancerTag: proxy") {
				t.Fatal("OpenWrt reset lost fallback or kept voice binding")
			}
		})
	}
}
func TestDiscordVoiceSelection(t *testing.T) {
	for _, key := range []string{"chatgpt", "category:discord-other", "notdiscord.com", "voice.discord.com", "discord.gg.example.org"} {
		if discordVoiceRule([]nodes.ResourceRoute{{Resource: key, Host: "se.example.org"}}, "all-in") != "" {
			t.Fatalf("unexpected voice binding for %s", key)
		}
	}
	routes := nodes.ResolveResourceRoutes(map[string]string{"category:discord": "fi.example.org", "discord.com": "se.example.org", "discord.gg": ""}, nil)
	if nodes.DiscordVoiceTag(routes) != routes[0].Tag() || routes[0].Resource != "discord.com" {
		t.Fatal("explicit domain should take priority")
	}
	if nodes.DiscordVoiceTag([]nodes.ResourceRoute{{Resource: "category:discord"}}) != "" {
		t.Fatal("empty host should use default")
	}
}
