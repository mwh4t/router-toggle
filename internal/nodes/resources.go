package nodes

import (
	"cmp"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
)

const (
	ChatGPTResource = "chatgpt"
	ClaudeResource  = "claude"
	GeminiResource  = "gemini"
)

type ResourcePreset struct {
	Resource string `json:"resource"`
	Name     string `json:"name"`
	matchers []string
}

var resourcePresets = []ResourcePreset{
	{
		Resource: ChatGPTResource,
		Name:     "ChatGPT / OpenAI",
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
		Name:     "Gemini / Google",
		matchers: []string{
			"domain:gemini.google.com",
			"domain:aistudio.google.com",
			"domain:generativelanguage.googleapis.com",
			"domain:ai.google.dev",
		},
	},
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
}

func (r ResourceRoute) Tag() string {
	if r.Resource == ChatGPTResource {
		return "rt-chatgpt" // первый пилот KN-1811 использует этот тег
	}
	sum := sha256.Sum256([]byte(r.Resource))
	return fmt.Sprintf("rt-resource-%x", sum[:12])
}

func (r ResourceRoute) Matchers() []string {
	if preset := resourcePreset(r.Resource); preset != nil {
		return slices.Clone(preset.matchers)
	}
	return []string{"domain:" + r.Resource}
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
	if bindings == nil {
		return nil
	}
	routes := make([]ResourceRoute, 0, len(bindings))
	for resource, host := range bindings {
		route := ResourceRoute{Resource: resource, Host: host}
		if target, ok := targets[host]; ok {
			route.Target = &target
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
