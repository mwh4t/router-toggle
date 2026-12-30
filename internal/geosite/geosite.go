package geosite

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
)

const URL = "https://github.com/v2fly/domain-list-community/releases/latest/download/dlc.dat"

// типы записей в dlc.dat
const (
	TypePlain  = 0
	TypeRegex  = 1
	TypeDomain = 2
	TypeFull   = 3
)

type Rule struct {
	Type  int
	Value string
}

type Match struct {
	Name string `json:"name"`
	Size int    `json:"size"`
}

type Index struct {
	mu   sync.RWMutex
	sets map[string][]Rule
}

func NewIndex() *Index { return &Index{sets: map[string][]Rule{}} }

// скачивает во временный файл, старый остаётся при ошибке
func Download(path string) error {
	client := &http.Client{Timeout: 2 * time.Minute}
	resp, err := client.Get(URL)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("dlc.dat: %s", resp.Status)
	}

	tmp := path + ".new"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if _, err := parse(mustRead(tmp)); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("скачанный dlc.dat битый: %w", err)
	}
	return os.Rename(tmp, path)
}

func mustRead(path string) []byte {
	data, _ := os.ReadFile(path)
	return data
}

func (x *Index) Load(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	sets, err := parse(data)
	if err != nil {
		return err
	}
	x.mu.Lock()
	x.sets = sets
	x.mu.Unlock()
	return nil
}

func (x *Index) Loaded() bool {
	x.mu.RLock()
	defer x.mu.RUnlock()
	return len(x.sets) > 0
}

func (x *Index) Has(name string) bool {
	x.mu.RLock()
	defer x.mu.RUnlock()
	_, ok := x.sets[strings.ToLower(name)]
	return ok && !Hidden(name)
}

// домены для dnsmasq, keyword и regexp он не умеет
func (x *Index) Expand(name string) (domains []string, skipped int) {
	x.mu.RLock()
	defer x.mu.RUnlock()
	seen := map[string]bool{}
	for _, r := range x.sets[strings.ToLower(name)] {
		if r.Type != TypeDomain && r.Type != TypeFull {
			skipped++
			continue
		}
		if !seen[r.Value] {
			seen[r.Value] = true
			domains = append(domains, r.Value)
		}
	}
	sort.Strings(domains)
	return domains, skipped
}

// полные правила для xray-core (domain/full/keyword/regexp)
func (x *Index) ExpandXray(name string) []string {
	x.mu.RLock()
	defer x.mu.RUnlock()
	prefixes := map[int]string{
		TypePlain:  "keyword:",
		TypeRegex:  "regexp:",
		TypeDomain: "domain:",
		TypeFull:   "full:",
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range x.sets[strings.ToLower(name)] {
		prefix, ok := prefixes[r.Type]
		if !ok || r.Value == "" {
			continue
		}
		entry := prefix + r.Value
		if !seen[entry] {
			seen[entry] = true
			out = append(out, entry)
		}
	}
	sort.Strings(out)
	return out
}

var searchAliases = map[string]string{
	"chatgpt":    "openai",
	"gpt":        "openai",
	"claude":     "anthropic",
	"gemini":     "google-gemini",
	"deepmind":   "google-gemini",
	"tg":         "telegram",
	"ig":         "instagram",
	"yt":         "youtube",
	"fb":         "facebook",
	"wa":         "whatsapp",
	"gh":         "github",
	"psn":        "playstation",
	"grok":       "xai",
	"minecraft":  "mojang",
	"valorant":   "riot",
	"genshin":    "hoyoverse",
	"brawlstars": "supercell",

	"тикток":      "tiktok",
	"тиктока":     "tiktok",
	"ютуб":        "youtube",
	"ютьюб":       "youtube",
	"ютубчик":     "youtube",
	"инстаграм":   "instagram",
	"инстаграмм":  "instagram",
	"инста":       "instagram",
	"инст":        "instagram",
	"дискорд":     "discord",
	"дс":          "discord",
	"спотифай":    "spotify",
	"спотик":      "spotify",
	"нетфликс":    "netflix",
	"твич":        "twitch",
	"твитч":       "twitch",
	"стим":        "steam",
	"роблокс":     "roblox",
	"реддит":      "reddit",
	"редит":       "reddit",
	"твиттер":     "twitter",
	"твитер":      "twitter",
	"фейсбук":     "facebook",
	"фб":          "facebook",
	"ватсап":      "whatsapp",
	"ватсапп":     "whatsapp",
	"вотсап":      "whatsapp",
	"вотсапп":     "whatsapp",
	"вацап":       "whatsapp",
	"пинтерест":   "pinterest",
	"чатгпт":      "openai",
	"гпт":         "openai",
	"опенаи":      "openai",
	"опенэйай":    "openai",
	"клод":        "anthropic",
	"клауд":       "anthropic",
	"антропик":    "anthropic",
	"джемини":     "google-gemini",
	"гемини":      "google-gemini",
	"гуглджемини": "google-gemini",
	"дипмайнд":    "google-gemini",
	"гугл":        "google",
	"гитхаб":      "github",
	"гитлаб":      "gitlab",
	"ноушен":      "notion",
	"ноушн":       "notion",
	"фигма":       "figma",
	"канва":       "canva",
	"зум":         "zoom",
	"линкедин":    "linkedin",
	"линкидин":    "linkedin",
	"амазон":      "amazon",
	"майкрософт":  "microsoft",
	"эпикгеймс":   "epicgames",
	"эпик":        "epicgames",
	"рокстар":     "rockstar",
	"плейстейшн":  "playstation",
	"псн":         "playstation",
	"иксбокс":     "xbox",
	"хбокс":       "xbox",
	"нинтендо":    "nintendo",
	"суперселл":   "supercell",
	"бравлстарс":  "supercell",
	"бравл":       "supercell",
	"перплексити": "perplexity",
	"саундклауд":  "soundcloud",
	"патреон":     "patreon",
	"википедия":   "wikimedia",
	"вики":        "wikimedia",
	"вайбер":      "viber",
	"адоб":        "adobe",
	"фотошоп":     "adobe",
	"близзард":    "blizzard",
	"юбисофт":     "ubisoft",
	"райот":       "riot",
	"валорант":    "riot",
	"грок":        "xai",
	"дуолинго":    "duolingo",
	"порнхаб":     "pornhub",
	"девиантарт":  "deviantart",
	"фейсит":      "faceit",
	"слак":        "slack",
	"трелло":      "trello",
	"сигнал":      "signal",
	"курсор":      "cursor",
	"майнкрафт":   "mojang",
	"геншин":      "hoyoverse",
	"хойоверс":    "hoyoverse",
	"михойо":      "mihoyo",
	"айклауд":     "icloud",
	"дропбокс":    "dropbox",
	"вандрайв":    "onedrive",
	"бинанс":      "binance",
	"байбит":      "bybit",
	"букинг":      "booking",
	"убер":        "uber",
	"ибей":        "ebay",
	"икеа":        "ikea",
	"найк":        "nike",
	"адидас":      "adidas",
	"нвидиа":      "nvidia",
	"сони":        "sony",
	"самсунг":     "samsung",
	"пейпал":      "paypal",
	"докер":       "docker",
	"дизер":       "deezer",
	"тайдал":      "tidal",
	"квора":       "quora",
	"медиум":      "medium",
	"вимео":       "vimeo",
	"рутрекер":    "rutracker",
	"телеграм":    "telegram",
	"телеграмм":   "telegram",
	"телега":      "telegram",
	"тг":          "telegram",
}

var (
	aliasStripRe = regexp.MustCompile(`[\s\-_]+`)
	nonSlugRe    = regexp.MustCompile(`[^a-z0-9-]+`)
	nonCompactRe = regexp.MustCompile(`[^a-z0-9]+`)
)

func normalizeAliasKey(q string) string {
	s := strings.ToLower(strings.TrimSpace(q))
	s = strings.ReplaceAll(s, "ё", "е")
	return aliasStripRe.ReplaceAllString(s, "")
}

func slugifyLabel(label string) (slug, compact string) {
	s := strings.ToLower(strings.TrimSpace(label))
	s = strings.ReplaceAll(s, "ё", "е")
	s = strings.ReplaceAll(s, " ", "-")
	s = strings.ReplaceAll(s, "_", "-")
	slug = strings.Trim(nonSlugRe.ReplaceAllString(s, ""), "-")
	compact = nonCompactRe.ReplaceAllString(s, "")
	return slug, compact
}

// точное совпадение первым, потом вхождения
func (x *Index) Search(query string, limit int) []Match {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil
	}
	x.mu.RLock()
	defer x.mu.RUnlock()

	var exact, prefix, contains []Match
	alias := searchAliases[q]
	if alias == "" {
		alias = searchAliases[normalizeAliasKey(q)]
	}
	if alias != "" && !Hidden(alias) {
		if rules, ok := x.sets[alias]; ok {
			exact = append(exact, Match{Name: alias, Size: len(rules)})
		}
	}
	for name, rules := range x.sets {
		if Hidden(name) || name == alias {
			continue
		}
		m := Match{Name: name, Size: len(rules)}
		switch {
		case name == q:
			exact = append(exact, m)
		case strings.HasPrefix(name, q):
			prefix = append(prefix, m)
		case strings.Contains(name, q):
			contains = append(contains, m)
		}
	}
	byName := func(s []Match) {
		sort.Slice(s, func(i, j int) bool { return s[i].Name < s[j].Name })
	}
	byName(prefix)
	byName(contains)

	domainQ := cleanDomainQuery(q)
	var out []Match
	seen := make(map[string]struct{})
	addUnique := func(items []Match) {
		for _, m := range items {
			if _, ok := seen[m.Name]; !ok {
				seen[m.Name] = struct{}{}
				out = append(out, m)
			}
		}
	}

	addUnique(exact)
	if strings.Contains(domainQ, ".") {
		addUnique(x.byDomain(domainQ))
	}
	addUnique(prefix)
	addUnique(contains)
	if len(out) == 0 {
		addUnique(x.byDomain(domainQ))
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

func cleanDomainQuery(q string) string {
	q = strings.TrimPrefix(q, "https://")
	q = strings.TrimPrefix(q, "http://")
	if i := strings.IndexAny(q, "/?#"); i >= 0 {
		q = q[:i]
	}
	q = strings.TrimPrefix(q, "www.")
	return strings.TrimSuffix(q, ".")
}

// wikipedia -> wikimedia, epicgames.com / store.epicgames.com -> epicgames
func (x *Index) byDomain(q string) []Match {
	if q == "" {
		return nil
	}
	var out []Match
	for name, rules := range x.sets {
		if Hidden(name) {
			continue
		}
		for _, r := range rules {
			if r.Type != TypeDomain && r.Type != TypeFull {
				continue
			}
			if r.Value == q || strings.HasPrefix(r.Value, q+".") || strings.HasSuffix(r.Value, "."+q) ||
				(r.Type == TypeDomain && strings.HasSuffix(q, "."+r.Value)) {
				out = append(out, Match{Name: name, Size: len(rules)})
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Size < out[j].Size })
	return out
}

func rulesCoverDomain(rules []Rule, domain string) bool {
	for _, r := range rules {
		if r.Type == TypeFull && r.Value == domain {
			return true
		}
		if r.Type == TypeDomain && (r.Value == domain || strings.HasSuffix(domain, "."+r.Value)) {
			return true
		}
	}
	return false
}

// сопоставление ответа ИИ с категориями v2fly
func (x *Index) MatchAI(label string, domains []string, limit int) ([]Match, bool) {
	if limit <= 0 {
		return nil, false
	}
	seen := make(map[string]struct{}, len(domains))
	cleanDomains := make([]string, 0, len(domains))
	for _, raw := range domains {
		d := cleanDomainQuery(strings.ToLower(strings.TrimSpace(raw)))
		if d == "" {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		cleanDomains = append(cleanDomains, d)
	}
	if len(cleanDomains) == 0 {
		return nil, false
	}

	slug, compact := slugifyLabel(label)
	aliasKey := normalizeAliasKey(label)
	aliasTarget := searchAliases[strings.ToLower(strings.TrimSpace(label))]
	if aliasTarget == "" {
		aliasTarget = searchAliases[aliasKey]
	}

	exactNames := map[string]struct{}{}
	for _, cand := range []string{slug, compact, aliasTarget} {
		if cand != "" {
			exactNames[cand] = struct{}{}
		}
	}

	type candidate struct {
		match Match
		hits  int
		exact bool
	}

	x.mu.RLock()
	var cands []candidate
	for name, rules := range x.sets {
		if Hidden(name) || name == "telegram" {
			continue
		}
		hits := 0
		for _, d := range cleanDomains {
			if rulesCoverDomain(rules, d) {
				hits++
			}
		}
		if hits == 0 {
			continue
		}
		_, isExact := exactNames[name]
		cands = append(cands, candidate{
			match: Match{Name: name, Size: len(rules)},
			hits:  hits,
			exact: isExact,
		})
	}
	x.mu.RUnlock()

	if len(cands) == 0 {
		return nil, false
	}

	sort.Slice(cands, func(i, j int) bool {
		if cands[i].exact != cands[j].exact {
			return cands[i].exact
		}
		if cands[i].hits != cands[j].hits {
			return cands[i].hits > cands[j].hits
		}
		if cands[i].match.Size != cands[j].match.Size {
			return cands[i].match.Size < cands[j].match.Size
		}
		return cands[i].match.Name < cands[j].match.Name
	})

	best := cands[0]
	if best.exact {
		return []Match{best.match}, true
	}

	out := make([]Match, 0, limit)
	for _, c := range cands {
		if len(out) > 0 {
			if c.match.Size >= 200 && c.match.Size > best.match.Size*4 && c.hits <= best.hits {
				continue
			}
			if best.hits >= 2 && c.hits == 1 {
				continue
			}
		}
		out = append(out, c.match)
		if len(out) >= limit {
			break
		}
	}
	return out, false
}

// сборные списки людям не показываем
func Hidden(name string) bool {
	n := strings.ToLower(name)
	if strings.Contains(n, "!") || strings.Contains(n, "@") {
		return true
	}
	for _, p := range []string{"category-", "geolocation-", "tld-"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	switch n {
	case "cn", "private", "ads", "win-spy", "win-update", "win-extra":
		return true
	}
	return false
}

// GeoSiteList{GeoSite entry=1}, GeoSite{code=1, Domain domain=2}, Domain{type=1, value=2}
func parse(data []byte) (map[string][]Rule, error) {
	sets := map[string][]Rule{}
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		data = data[n:]
		if num != 1 || typ != protowire.BytesType {
			if n = protowire.ConsumeFieldValue(num, typ, data); n < 0 {
				return nil, protowire.ParseError(n)
			}
			data = data[n:]
			continue
		}
		site, n := protowire.ConsumeBytes(data)
		if n < 0 {
			return nil, protowire.ParseError(n)
		}
		data = data[n:]

		code, rules, err := parseSite(site)
		if err != nil {
			return nil, err
		}
		sets[strings.ToLower(code)] = rules
	}
	if len(sets) == 0 {
		return nil, errors.New("пустой файл")
	}
	return sets, nil
}

func parseSite(data []byte) (string, []Rule, error) {
	var code string
	var rules []Rule
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return "", nil, protowire.ParseError(n)
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, n := protowire.ConsumeString(data)
			if n < 0 {
				return "", nil, protowire.ParseError(n)
			}
			code, data = v, data[n:]
		case num == 2 && typ == protowire.BytesType:
			v, n := protowire.ConsumeBytes(data)
			if n < 0 {
				return "", nil, protowire.ParseError(n)
			}
			r, err := parseRule(v)
			if err != nil {
				return "", nil, err
			}
			rules, data = append(rules, r), data[n:]
		default:
			if n = protowire.ConsumeFieldValue(num, typ, data); n < 0 {
				return "", nil, protowire.ParseError(n)
			}
			data = data[n:]
		}
	}
	return code, rules, nil
}

func parseRule(data []byte) (Rule, error) {
	var r Rule
	for len(data) > 0 {
		num, typ, n := protowire.ConsumeTag(data)
		if n < 0 {
			return r, protowire.ParseError(n)
		}
		data = data[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			v, n := protowire.ConsumeVarint(data)
			if n < 0 {
				return r, protowire.ParseError(n)
			}
			r.Type, data = int(v), data[n:]
		case num == 2 && typ == protowire.BytesType:
			v, n := protowire.ConsumeString(data)
			if n < 0 {
				return r, protowire.ParseError(n)
			}
			r.Value, data = v, data[n:]
		default:
			if n = protowire.ConsumeFieldValue(num, typ, data); n < 0 {
				return r, protowire.ParseError(n)
			}
			data = data[n:]
		}
	}
	return r, nil
}
