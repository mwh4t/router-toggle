package nodes

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
)

const (
	DiscordVoicePorts      = "50000-50030"
	DiscordCategory        = "category:discord"
	ChatGPTResource        = "chatgpt"
	ClaudeResource         = "claude"
	GeminiResource         = "gemini"
	ResourceCategoryPrefix = "category:"
	DefaultAIResourceHost  = "kz1.morningwalkhomefortea.org"
)

var DefaultAIResourceKeys = []string{GeminiResource, ChatGPTResource, ClaudeResource}

// DefaultAIResourceRoutes returns default AI resource bindings when preferredHost is present in targets.
func DefaultAIResourceRoutes(preferredHost string, targets map[string]Node) map[string]string {
	host := strings.ToLower(strings.TrimSpace(preferredHost))
	if host == "" {
		return nil
	}
	if _, ok := targets[host]; !ok {
		return nil
	}
	routes := make(map[string]string, len(DefaultAIResourceKeys))
	for _, key := range DefaultAIResourceKeys {
		routes[key] = host
	}
	return routes
}

type ResourcePreset struct {
	Resource string `json:"resource"`
	Name     string `json:"name"`
	Category string `json:"-"`
	matchers []string
}

var resourcePresets = []ResourcePreset{
	{
		Resource: ChatGPTResource,
		Name:     "ChatGPT / OpenAI",
		Category: "openai",
		matchers: []string{
			"domain:chatgpt.com",
			"domain:openai.com",
			"domain:oaistatic.com",
			"domain:oaiusercontent.com",
			"domain:oaistatsig.com",
			"full:cdn.openaimerge.com",
		},
	},
	{
		Resource: ClaudeResource,
		Name:     "Claude / Anthropic",
		Category: "anthropic",
		matchers: []string{
			"domain:claude.ai",
			"domain:claude.com",
			"domain:anthropic.com",
			"domain:claudeusercontent.com",
			"domain:claudemcpcontent.com",
		},
	},
	{
		Resource: GeminiResource,
		Name:     "Google DeepMind (Gemini)",
		Category: "google-gemini",
		matchers: []string{
			"domain:gemini.google.com",
			"domain:aistudio.google.com",
			"domain:generativelanguage.googleapis.com",
			"domain:ai.google.dev",
		},
	},
}

func ResourceCategory(resource string) (string, bool) {
	if !strings.HasPrefix(resource, ResourceCategoryPrefix) {
		return "", false
	}
	name := strings.TrimPrefix(resource, ResourceCategoryPrefix)
	return name, name != ""
}

func ResourcePresets() []ResourcePreset {
	return slices.Clone(resourcePresets)
}

func resourcePreset(resource string) *ResourcePreset {
	for i := range resourcePresets {
		if resourcePresets[i].Resource == resource {
			return &resourcePresets[i]
		}
	}
	return nil
}

func IsResourcePreset(resource string) bool {
	return resourcePreset(resource) != nil
}

type ResourceRoute struct {
	Resource string
	Host     string
	Target   *Node
	matchers []string
}

func (r ResourceRoute) Tag() string {
	if r.Resource == ChatGPTResource {
		return "rt-chatgpt" // первый пилот KN-1811 использует этот тег
	}
	sum := sha256.Sum256([]byte(r.Resource))
	return fmt.Sprintf("rt-resource-%x", sum[:12])
}

func (r ResourceRoute) Matchers() []string {
	if len(r.matchers) > 0 {
		return slices.Clone(r.matchers)
	}
	if preset := resourcePreset(r.Resource); preset != nil {
		return slices.Clone(preset.matchers)
	}
	if _, ok := ResourceCategory(r.Resource); ok {
		return nil
	}
	return []string{"domain:" + r.Resource}
}

// DiscordVoiceTag follows ResolveResourceRoutesWith order: an explicit domain
// precedes the category. Only one outbound can match a domainless UDP packet.
func DiscordVoiceTag(routes []ResourceRoute) string {
	for _, r := range routes {
		if r.Host == "" {
			continue
		}
		switch r.Resource {
		case DiscordCategory, "discord.com", "discord.gg":
			return r.Tag()
		}
	}
	return ""
}

func (r ResourceRoute) Outbound(mark int) any {
	if r.Target == nil {
		return map[string]string{"tag": r.Tag(), "protocol": "blackhole"}
	}
	out := r.Target.Outbound(mark)
	out.Tag = r.Tag()
	return out
}

func ResolveResourceRoutes(bindings map[string]string, targets map[string]Node) []ResourceRoute {
	return ResolveResourceRoutesWith(bindings, targets, nil)
}

func ResolveResourceRoutesWith(
	bindings map[string]string,
	targets map[string]Node,
	expand func(category string) []string,
) []ResourceRoute {
	if bindings == nil {
		return nil
	}
	routes := make([]ResourceRoute, 0, len(bindings))
	for resource, host := range bindings {
		route := ResourceRoute{Resource: resource, Host: host}
		if target, ok := targets[host]; ok {
			route.Target = &target
		}
		if expand != nil {
			if preset := resourcePreset(resource); preset != nil && preset.Category != "" {
				route.matchers = expand(preset.Category)
			} else if cat, ok := ResourceCategory(resource); ok {
				route.matchers = expand(cat)
			}
		}
		routes = append(routes, route)
	}
	slices.SortFunc(routes, func(a, b ResourceRoute) int {
		// Поддомены раньше родительских доменов, явный домен раньше пресета.
		if n := cmp.Compare(strings.Count(b.Resource, "."), strings.Count(a.Resource, ".")); n != 0 {
			return n
		}
		return strings.Compare(a.Resource, b.Resource)
	})
	return routes
}
