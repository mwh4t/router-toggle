package main

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	"router-toggle/internal/api"
	"router-toggle/internal/nodes"
	"router-toggle/internal/router"
	"router-toggle/internal/store"
)

// Ограничение размера меню и количества правил на одном роутере.
const maxResourceRoutes = 20

func resourceKey(input string) string {
	// www может быть отдельным доменом с отдельной привязкой.
	name := strings.ToLower(strings.TrimSpace(input))
	name = strings.TrimPrefix(strings.TrimPrefix(name, "https://"), "http://")
	if i := strings.IndexAny(name, "/?#"); i >= 0 {
		name = name[:i]
	}
	return strings.TrimSuffix(name, ".")
}

func subscriptionNodes(raw nodes.Set, mark string, routerHosts, resourceHosts []string) (nodes.Set, map[string]nodes.Node) {
	ordinary := raw
	ordinary.Nodes = nil
	var additional []nodes.Node
	for _, node := range raw.Nodes {
		if contains(routerHosts, node.Address) || contains(resourceHosts, node.Address) {
			additional = append(additional, node)
		} else {
			ordinary.Nodes = append(ordinary.Nodes, node)
		}
	}
	set := ordinary.Only(mark)
	candidates := append(append([]nodes.Node(nil), set.Nodes...), additional...)
	targets := make(map[string]nodes.Node)
	ambiguous := make(map[string]bool)
	for _, node := range candidates {
		if !router.ValidDomain(node.Address) || ambiguous[node.Address] {
			continue
		}
		if first, ok := targets[node.Address]; ok {
			left, right := first.Outbound(0), node.Outbound(0)
			right.Tag = left.Tag
			if nodes.Compact(left) != nodes.Compact(right) {
				delete(targets, node.Address)
				ambiguous[node.Address] = true
			}
			continue
		}
		targets[node.Address] = node
	}
	// Ноды без метки дополняют список, сохраняя порядок обычных нод.
	for _, node := range additional {
		if target, ok := targets[node.Address]; ok && target.Tag == node.Tag && contains(routerHosts, node.Address) {
			set.Nodes = append(set.Nodes, node)
		}
	}
	// Профили для телефона могут использовать адрес выбранной ноды через ретранслятор.
	// Они не должны менять тег, уже установленный на роутере.
	originalTags := set.Tags()
	nodes.AssignTags(set.Nodes)
	for i, node := range set.Nodes {
		if target, ok := targets[node.Address]; ok && target.Tag == originalTags[i] {
			targets[node.Address] = node
		}
	}
	return set, targets
}

func applyRouterEndpoints(routerID int, set nodes.Set, targets map[string]nodes.Node, endpoints map[string]RouterEndpoint) {
	addressFor := func(node nodes.Node) nodes.Node {
		endpoint, ok := endpoints[node.Address]
		if ok && (len(endpoint.RouterIDs) == 0 || slices.Contains(endpoint.RouterIDs, routerID)) {
			node.Address, node.Port = endpoint.Host, endpoint.Port
		}
		return node
	}
	for i, node := range set.Nodes {
		set.Nodes[i] = addressFor(node)
	}
	for host, node := range targets {
		targets[host] = addressFor(node)
	}
}

func (s *server) subscription(rc store.Router, link string) (nodes.Set, map[string]nodes.Node, error) {
	raw, err := nodes.Fetch(link, device(rc))
	if err != nil {
		return raw, nil, err
	}
	set, targets := subscriptionNodes(raw, s.cfg.HostsMark, s.cfg.RouterHosts, s.cfg.ResourceHosts)
	if len(set.Nodes) == 0 {
		return set, nil, nodes.ErrNoNodes
	}
	for i := range set.Nodes {
		set.Nodes[i].ManualOnly = slices.Contains(s.cfg.ManualOnlyHosts, set.Nodes[i].Address)
		if w, ok := s.cfg.NodeWeights[set.Nodes[i].Address]; ok {
			set.Nodes[i].Weight = w
		}
	}
	applyRouterEndpoints(rc.ID, set, targets, s.cfg.RouterEndpoints)
	set.Primary, set.Preferred = rc.Primary, rc.Preferred
	set.ResourceRoutes = nodes.ResolveResourceRoutesWith(rc.ResourceRoutes, targets, s.geo.ExpandXray)
	return set, targets, nil
}

func resourceResponse(set nodes.Set, targets map[string]nodes.Node, hash string) api.ResourceRoutesResponse {
	res := api.ResourceRoutesResponse{Presets: nodes.ResourcePresets()}
	for host, node := range targets {
		res.Hosts = append(res.Hosts, api.ResourceHost{Host: host, Name: node.Name})
	}
	sort.Slice(res.Hosts, func(i, j int) bool { return res.Hosts[i].Host < res.Hosts[j].Host })
	applied := hash != "" && hash == set.Hash()
	for _, route := range set.ResourceRoutes {
		if route.Host == "" {
			continue
		}
		status := "pending"
		if applied {
			status = "applied"
			if route.Target == nil {
				status = "unavailable"
			}
		}
		res.Bindings = append(res.Bindings, api.ResourceBinding{
			Resource: route.Resource, Host: route.Host, Status: status,
		})
	}
	return res
}

func (s *server) handleResourceRoutes(w http.ResponseWriter, r *http.Request) {
	var req api.ResourceRoutesRequest
	if !s.decode(w, r, &req) {
		return
	}
	a, ok := s.resolve(w, r, req.Code)
	if !ok {
		return
	}
	rc, ok := s.pick(w, a, req.RouterID)
	if !ok {
		return
	}
	if req.Host != nil {
		if !s.locks.acquire(rc.ID) {
			writeError(w, http.StatusConflict, api.ErrRouterBusy, nil)
			return
		}
		defer s.locks.release(rc.ID)
		var err error
		if rc, err = s.st.Router(rc.ID); err != nil {
			writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
			return
		}
		rawResource := strings.ToLower(strings.TrimSpace(req.Resource))
		if rawResource == "discord" {
			rawResource = nodes.DiscordCategory
		}
		if cat, isCat := nodes.ResourceCategory(rawResource); isCat {
			if !router.ValidCategory(cat) || !s.geo.Has(cat) {
				writeError(w, http.StatusBadRequest, api.ErrDomainInvalid, nil)
				return
			}
			if rc.Firmware == router.FirmwareOpenWrt && !a.admin {
				if domains, _ := s.geo.Expand(cat); len(domains) > openwrtCategoryLimit {
					writeError(w, http.StatusBadRequest, api.ErrCategoryTooBig, nil)
					return
				}
			}
			req.Resource = nodes.ResourceCategoryPrefix + cat
		} else {
			req.Resource = resourceKey(req.Resource)
			if !nodes.IsResourcePreset(req.Resource) && !router.ValidDomain(req.Resource) {
				writeError(w, http.StatusBadRequest, api.ErrDomainInvalid, nil)
				return
			}
		}
	}

	set, targets, err := s.subscription(rc, rc.SubURL)
	if err != nil {
		writeError(w, http.StatusBadGateway, api.ErrSubInvalid, nil)
		return
	}
	if req.Host == nil {
		writeJSON(w, http.StatusOK, resourceResponse(set, targets, rc.NodesHash))
		return
	}
	host := strings.ToLower(strings.TrimSpace(*req.Host))
	if _, ok := targets[host]; host != "" && !ok {
		writeError(w, http.StatusBadRequest, api.ErrResourceHost, nil)
		return
	}
	next := maps.Clone(rc.ResourceRoutes)
	if next == nil {
		next = make(map[string]string)
	}
	if host != "" || req.Resource == nodes.ChatGPTResource {
		next[req.Resource] = host
	} else {
		delete(next, req.Resource)
	}
	active := 0
	for _, target := range next {
		if target != "" {
			active++
		}
	}
	if active > maxResourceRoutes {
		writeJSON(w, http.StatusBadRequest, api.ErrorResponse{
			Code: api.ErrResourceHost, Message: fmt.Sprintf("Можно настроить до %d привязок на роутер.", maxResourceRoutes),
		})
		return
	}
	if !maps.Equal(next, rc.ResourceRoutes) || rc.ResourceRoutes == nil {
		if err := s.st.SetResourceRoutes(rc.ID, next); err != nil {
			writeError(w, http.StatusInternalServerError, api.ErrInternal, err)
			return
		}
	}
	set.ResourceRoutes = nodes.ResolveResourceRoutesWith(next, targets, s.geo.ExpandXray)
	hash, err := s.applyResourceRoutes(rc, a, set, req.Resource, host)
	res := resourceResponse(set, targets, hash)
	res.Status = "applied"
	if err != nil {
		res.Status = "pending"
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *server) applyResourceRoutes(rc store.Router, a actor, set nodes.Set, resource, host string) (string, error) {
	client, ctrl, err := s.connect(rc)
	if err == nil {
		defer client.Close()
		_, err = router.ApplyNodes(client, ctrl, set, false)
	}
	if err == nil {
		hash := set.Hash()
		if err = s.st.SetNodesHash(rc.ID, hash); err == nil {
			s.st.Log(rc.ID, actorName(a), "resource_route", host != "", "ok", resource+" "+host)
			return hash, nil
		}
	}
	code := errorCode(err)
	_ = s.st.SetNodesHash(rc.ID, "")
	s.st.Log(rc.ID, actorName(a), "resource_route", host != "", code, resource+" "+host+": "+err.Error())
	if errors.Is(err, router.ErrRollbackFailed) {
		s.tg.Send(fmt.Sprintf("%d:resource_route", rc.ID),
			fmt.Sprintf("🔴 %s · %s\nПривязка %s\n\n%v", code, rc.Name, resource, err))
	}
	return "", err
}
