package router

import (
	"fmt"
	"path"
	"strings"

	"router-toggle/internal/nodes"
)

const chatGPTRouteTag = "rt-chatgpt"

func resourceTag(tag string) bool {
	return tag == chatGPTRouteTag || strings.HasPrefix(tag, "rt-resource-")
}

func replaceResourceTag(tag string, routes []nodes.ResourceRoute) bool {
	if routes == nil {
		return false
	}
	if tag == chatGPTRouteTag {
		// Пилот остаётся до первого явного выбора или сброса ChatGPT.
		for _, route := range routes {
			if route.Resource == nodes.ChatGPTResource {
				return true
			}
		}
		return false
	}
	return resourceTag(tag)
}

func resourceRule(route nodes.ResourceRoute, inbounds ...string) string {
	return nodes.Compact(map[string]any{
		"type": "field", "ruleTag": route.Tag(), "outboundTag": route.Tag(),
		"inboundTag": inbounds, "domain": route.Matchers(),
	})
}

const voiceSuffix = "-voice"

func discordVoiceRule(routes []nodes.ResourceRoute, inbounds ...string) string {
	tag := nodes.DiscordVoiceTag(routes)
	if tag == "" {
		return ""
	}
	return nodes.Compact(map[string]any{
		"type": "field", "ruleTag": tag + voiceSuffix, "outboundTag": tag,
		"inboundTag": inbounds, "network": "udp", "port": nodes.DiscordVoicePorts,
	})
}

func keeneticResourceRules(current, base string, routes []nodes.ResourceRoute) (string, error) {
	old, err := routingRules(current)
	if err != nil {
		return "", err
	}
	voice := discordVoiceRule(routes, "redirect", "tproxy")
	var rules []string
	for _, route := range routes {
		if route.Host != "" && len(route.Matchers()) > 0 {
			rules = append(rules, resourceRule(route, "redirect", "tproxy"))
		}
	}
	for _, span := range old {
		tag := span.rule.RuleTag
		if resourceTag(tag) && !replaceResourceTag(tag, routes) {
			if strings.HasSuffix(tag, voiceSuffix) {
				// Applying a template preserves the existing binding, including its priority.
				voice = current[span.start:span.end]
			} else {
				rules = append(rules, current[span.start:span.end])
			}
		}
	}

	spans, err := routingRules(base)
	if err != nil {
		return "", err
	}
	if len(spans) == 0 {
		return "", fmt.Errorf("%w: пустой список правил Keenetic", ErrUnknownFormat)
	}
	var items []string
	placed := false
	for _, span := range spans {
		if resourceTag(span.rule.RuleTag) {
			continue
		}
		main := span.rule.BalancerTag == keeneticMainTag || span.rule.OutboundTag == keeneticMainTag
		// The stock template lists general UDP ports before the domain rule.
		if main && voice != "" {
			items = append(items, voice)
			voice = ""
		}
		if main && !placed && span.rule.RuleTag == "" && len(span.rule.Domain) > 0 {
			items = append(items, rules...)
			placed = true
		}
		items = append(items, base[span.start:span.end])
	}
	if voice != "" || (len(rules) > 0 && !placed) {
		return "", fmt.Errorf("%w: нет основного правила VPN с доменами", ErrUnknownFormat)
	}
	if len(items) == len(spans) {
		same := true
		for i, span := range spans {
			same = same && items[i] == base[span.start:span.end]
		}
		if same {
			return base, nil
		}
	}
	if len(items) == 0 {
		return "", fmt.Errorf("%w: нет обычных правил Keenetic", ErrUnknownFormat)
	}
	first, last := spans[0].start, spans[len(spans)-1].end
	indent := base[strings.LastIndexByte(base[:first], '\n')+1 : first]
	if strings.TrimSpace(indent) != "" {
		indent = ""
	}
	return base[:first] + strings.Join(items, ",\n"+indent) + base[last:], nil
}

const keeneticXrayEnvironment = `PATH=/opt/sbin:/opt/bin:$PATH
export PATH
if [ -z "${XRAY_LOCATION_ASSET:-}" ] && [ -d /opt/etc/xray/dat ]; then
    export XRAY_LOCATION_ASSET=/opt/etc/xray/dat
fi`

func keeneticCheckStagedConfig(changes []FileChange) string {
	lines := []string{
		"set -e",
		"umask 077",
		`rt_dir=$(mktemp -d /tmp/rt-xray-test.XXXXXX)`,
		`trap 'rm -rf "$rt_dir"' EXIT`,
		`cp /opt/etc/xray/configs/*.json "$rt_dir/"`,
	}
	for i, change := range changes {
		source := shq(change.Path + tmpSuffix)
		if i == len(changes)-1 {
			source = "%s"
		}
		lines = append(lines, "cp "+source+` "$rt_dir"/`+shq(path.Base(change.Path)))
	}
	lines = append(lines, keeneticXrayEnvironment, `xray run -test -confdir "$rt_dir" >/dev/null 2>&1`)
	return strings.Join(lines, "\n")
}

func openwrtResourceRules(lines []string, routes []nodes.ResourceRoute) ([]string, error) {
	start, end, ok := yamlSection(lines, "routing")
	if !ok {
		return nil, fmt.Errorf("%w: нет routing", ErrUnknownFormat)
	}
	for start++; start < end && strings.TrimSpace(lines[start]) != "rules:"; start++ {
	}
	if start == end {
		return nil, fmt.Errorf("%w: нет routing.rules", ErrUnknownFormat)
	}
	rulesIndent := indentOf(lines[start])
	rulesEnd := start + 1
	for ; rulesEnd < end; rulesEnd++ {
		line := strings.TrimSpace(lines[rulesEnd])
		if line != "" && !strings.HasPrefix(line, "#") &&
			(indentOf(lines[rulesEnd]) < rulesIndent ||
				indentOf(lines[rulesEnd]) == rulesIndent && !strings.HasPrefix(line, "- ")) {
			break
		}
	}
	items, indent, err := yamlItems(lines[start+1 : rulesEnd])
	if err != nil {
		return nil, fmt.Errorf("%w: routing.rules: %v", ErrUnknownFormat, err)
	}
	var rules []string
	prefix := strings.Repeat(" ", indent) + "- "
	if voice := discordVoiceRule(routes, "all-in"); voice != "" {
		rules = append(rules, prefix+voice)
	}
	for _, route := range routes {
		if route.Host != "" && len(route.Matchers()) > 0 {
			rules = append(rules, prefix+resourceRule(route, "all-in"))
		}
	}
	var output []string
	placed := false
	for _, item := range items {
		tag := yamlItemField(item.lines, indent, "ruleTag")
		if resourceTag(tag) {
			continue
		}
		if !placed && (yamlItemField(item.lines, indent, "balancerTag") == openwrtMainTag ||
			yamlItemField(item.lines, indent, "outboundTag") == openwrtMainTag) {
			output = append(output, rules...)
			placed = true
		}
		output = append(output, item.lines...)
	}
	if len(rules) > 0 && !placed {
		return nil, fmt.Errorf("%w: нет основного правила proxy", ErrUnknownFormat)
	}
	return append(append(append([]string{}, lines[:start+1]...), output...), lines[rulesEnd:]...), nil
}

const (
	resourceDNSStart = "# router-toggle resource routes"
	resourceDNSEnd   = "# end router-toggle resource routes"
)

func splitResourceDNS(lines []string) (base, domains []string, err error) {
	inBlock := false
	for _, line := range lines {
		switch strings.TrimSpace(line) {
		case resourceDNSStart:
			if inBlock {
				return nil, nil, fmt.Errorf("%w: повреждена секция DNS привязок", ErrUnknownFormat)
			}
			inBlock = true
		case resourceDNSEnd:
			if !inBlock {
				return nil, nil, fmt.Errorf("%w: повреждена секция DNS привязок", ErrUnknownFormat)
			}
			inBlock = false
		default:
			if !inBlock {
				base = append(base, line)
				continue
			}
			m := serverLineRe.FindStringSubmatch(strings.TrimSpace(line))
			if m == nil || !ValidDomain(m[1]) {
				return nil, nil, fmt.Errorf("%w: неверная строка в секции DNS привязок", ErrUnknownFormat)
			}
			domains = append(domains, m[1])
		}
	}
	if inBlock {
		return nil, nil, fmt.Errorf("%w: незакрытая секция DNS привязок", ErrUnknownFormat)
	}
	return base, domains, nil
}

func openwrtResourceDNS(head, domains []string) []string {
	if len(domains) == 0 {
		return head
	}
	target := serversTarget(head)
	result := append(append([]string{}, head...), resourceDNSStart)
	for _, name := range domains {
		result = append(result, "server=/"+name+"/"+target)
	}
	return append(result, resourceDNSEnd)
}

func openwrtWithResourceDNS(text string, routes []nodes.ResourceRoute) (string, error) {
	head, user := splitSection(text)
	withoutRes, _, err := splitResourceDNS(head)
	if err != nil {
		return "", err
	}
	base, gamingOn, err := splitGamingDNS(withoutRes)
	if err != nil {
		return "", err
	}
	var domains []string
	for _, route := range routes {
		if route.Host == "" {
			continue
		}
		for _, raw := range route.Matchers() {
			kind, domain, ok := strings.Cut(raw, ":")
			if !ok || (kind != "domain" && kind != "full") || !ValidDomain(domain) {
				continue
			}
			if !contains(domains, domain) {
				domains = append(domains, domain)
			}
		}
	}
	lines := openwrtGamingDNS(openwrtResourceDNS(base, domains), gamingOn)
	if user != nil {
		lines = append(append(lines, userSection), user...)
	}
	return strings.Join(lines, "\n") + "\n", nil
}
