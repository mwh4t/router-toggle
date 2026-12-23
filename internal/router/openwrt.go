package router

import (
	"fmt"
	"regexp"
	"strings"
)

type OpenWrt struct{}

const (
	openwrtRCLocalPath    = "/etc/rc.local"
	openwrtXrayConfigPath = "/etc/xray/config.yaml"
	openwrtUDPRange       = "27000-27100"
	gamingDNSStart        = "# router-toggle gaming domains"
	gamingDNSEnd          = "# end router-toggle gaming domains"
)

var openwrtGamingDomains = []string{"faceit.com", "faceit-cdn.net", "fce.gg", "faceittracker.net"}

var openwrtUDPLineRe = regexp.MustCompile(
	`(?s)(nft 'add rule ip xray prerouting ip saddr \S+ udp dport \{)([^}]*)(\} tproxy to :1083 meta mark set 1')`,
)

func (OpenWrt) Firmware() string   { return FirmwareOpenWrt }
func (OpenWrt) SupportedOps() []Op { return []Op{OpUDPProxy} }

func (OpenWrt) ReadState(r Runner, op Op) (bool, error) {
	if op != OpUDPProxy {
		return false, ErrUnsupportedOp
	}
	content, err := readFile(r, openwrtRCLocalPath)
	if err != nil {
		return false, err
	}
	ports, err := openwrtPorts(content)
	if err != nil {
		return false, err
	}
	return contains(ports, openwrtUDPRange), nil
}

func (OpenWrt) Plan(r Runner, op Op, value bool) (*Plan, error) {
	if op != OpUDPProxy {
		return nil, ErrUnsupportedOp
	}
	content, err := readFile(r, openwrtRCLocalPath)
	if err != nil {
		return nil, err
	}
	updated, err := openwrtSetPort(content, openwrtUDPRange, value)
	if err != nil {
		return nil, err
	}
	servers, err := readFile(r, openwrtServersPath)
	if err != nil {
		return nil, err
	}
	updatedServers, err := openwrtWithGamingDNS(servers, value)
	if err != nil {
		return nil, err
	}

	plan := &Plan{Op: op, Value: value}
	if updated != content {
		plan.Changes = append(plan.Changes, FileChange{
			Path:    openwrtRCLocalPath,
			Before:  content,
			Content: updated,
			Validate: func(c string) error {
				ports, err := openwrtPorts(c)
				if err != nil {
					return err
				}
				if contains(ports, openwrtUDPRange) != value {
					return fmt.Errorf("диапазон %s не в ожидаемом состоянии", openwrtUDPRange)
				}
				return nil
			},
			// rc.local исполняется
			RemoteCheck: "sh -n %s",
		})
	}
	if !sameText(updatedServers, servers) {
		plan.Changes = append(plan.Changes, FileChange{
			Path:    openwrtServersPath,
			Before:  servers,
			Content: updatedServers,
			Validate: func(c string) error {
				head, _ := splitSection(c)
				_, on, err := splitGamingDNS(head)
				if err != nil {
					return err
				}
				if on != value {
					return fmt.Errorf("домены gaming в %s не в ожидаемом состоянии", openwrtServersPath)
				}
				return nil
			},
		})
	}
	return plan, nil
}

const (
	openwrtNFTOn = "nft list table ip xray 2>/dev/null | grep -q tproxy"
	openwrtDNSOn = `[ "$(uci -q get dhcp.@dnsmasq[0].serversfile)" = "` + openwrtServersPath + `" ]`
	openwrtVPNOn = openwrtNFTOn + " && " + openwrtDNSOn
)

func (OpenWrt) Restart(r Runner) error {
	// при включённом vpn перечитываем nft и dnsmasq
	out, err := r.Run("if " + openwrtVPNOn + "; then nft flush table xray && sh " + shq(openwrtRCLocalPath) +
		" && /etc/init.d/dnsmasq restart && sleep 1 && pidof dnsmasq >/dev/null; fi")
	if err != nil {
		return fmt.Errorf("не смог применить nft flush + rc.local + dnsmasq: %w (%s)", err, strings.TrimSpace(out))
	}
	return nil
}

func (OpenWrt) VPNState(r Runner) (bool, error) {
	return yesNo(r, openwrtVPNOn+" && echo yes || echo no")
}

// VPNState also returns false when only the DNS setting is absent. Confirm
// that neither table still intercepts traffic before reporting a successful stop.
// Previously removed tables are fine, a failed nft read or flush is not.
const openwrtFlushNFT = `
tables=$(nft list tables) || exit 1
for table in xray dnsnat; do
    if printf '%s\n' "$tables" | grep -Fxq "table ip $table"; then
        nft flush table ip "$table" || exit 1
        rules=$(nft list table ip "$table") || exit 1
        if printf '%s\n' "$rules" | grep -Eq 'tproxy|redirect|reject'; then exit 1; fi
    fi
done
`

func (o OpenWrt) SetVPN(r Runner, on bool) error {
	if on {
		cmd := "uci set dhcp.@dnsmasq[0].serversfile=" + shq(openwrtServersPath) +
			" && uci commit dhcp && (nft flush table xray 2>/dev/null || true) && sh " + shq(openwrtRCLocalPath)
		if out, err := r.Run(cmd); err != nil {
			return fmt.Errorf("включение vpn: %w (%s)", err, strings.TrimSpace(out))
		}
		return o.RestartDNS(r)
	}
	cmd := "uci -q show dhcp.@dnsmasq[0] >/dev/null || exit 1; " +
		"if uci -q get dhcp.@dnsmasq[0].serversfile >/dev/null; then " +
		"uci -q delete dhcp.@dnsmasq[0].serversfile && uci commit dhcp || exit 1; fi"
	if out, err := r.Run(cmd); err != nil {
		return fmt.Errorf("выключение dnsmasq serversfile: %w (%s)", err, strings.TrimSpace(out))
	}
	if err := o.RestartDNS(r); err != nil {
		return err
	}
	if _, err := r.Run(openwrtFlushNFT); err != nil {
		return fmt.Errorf("сброс nft: %w", err)
	}
	return nil
}

func (OpenWrt) ProxyRunning(r Runner) (bool, error) {
	return yesNo(r, "pidof xray >/dev/null && echo yes || echo no")
}

// подмена входов по тегу
func (OpenWrt) VPNProbe(r Runner) (bool, error) {
	return yesNo(r, probeScript("XRAY_LOCATION_ASSET=/usr/share/xray ", []string{openwrtXrayConfigPath},
		probeConfig([]string{probeInbound("all-in"), openwrtProbeDNS()}, "", "")))
}

// замена dns-in
func openwrtProbeDNS() string {
	return fmt.Sprintf(`{"tag":"dns-in","listen":"127.0.0.1","port":%d,"protocol":"dokodemo-door",`+
		`"settings":{"address":"1.1.1.1","port":53,"network":"udp"}}`, probePort+1)
}

func (OpenWrt) Reboot(r Runner) error {
	_, err := r.Run("(sleep 2; reboot) >/dev/null 2>&1 &")
	return err
}

func openwrtPorts(content string) ([]string, error) {
	m := openwrtUDPLineRe.FindStringSubmatch(content)
	if m == nil {
		return nil, fmt.Errorf("%w: не нашёл правило udp dport в %s",
			ErrUnknownFormat, openwrtRCLocalPath)
	}
	return splitAndTrim(m[2]), nil
}

func openwrtSetPort(content, value string, enable bool) (string, error) {
	loc := openwrtUDPLineRe.FindStringSubmatchIndex(content)
	if loc == nil {
		return "", fmt.Errorf("%w: не нашёл правило udp dport в %s",
			ErrUnknownFormat, openwrtRCLocalPath)
	}
	prefix := content[loc[2]:loc[3]]
	portsRaw := content[loc[4]:loc[5]]
	suffix := content[loc[6]:loc[7]]

	ports := toggleInList(splitAndTrim(portsRaw), value, enable)
	// пустой список в nft
	if len(ports) == 0 {
		return "", fmt.Errorf("%w: после изменения список dport оказался пустым", ErrUnknownFormat)
	}

	replacement := prefix + " " + strings.Join(ports, ", ") + " " + suffix
	return content[:loc[0]] + replacement + content[loc[1]:], nil
}

func splitGamingDNS(lines []string) (base []string, enabled bool, err error) {
	inBlock := false
	seen := false
	for _, line := range lines {
		switch strings.TrimSpace(line) {
		case gamingDNSStart:
			if inBlock || seen {
				return nil, false, fmt.Errorf("%w: повреждена секция игровых доменов", ErrUnknownFormat)
			}
			inBlock = true
			seen = true
			enabled = true
		case gamingDNSEnd:
			if !inBlock {
				return nil, false, fmt.Errorf("%w: повреждена секция игровых доменов", ErrUnknownFormat)
			}
			inBlock = false
		default:
			if !inBlock {
				base = append(base, line)
				continue
			}
			m := serverLineRe.FindStringSubmatch(strings.TrimSpace(line))
			if m == nil || !ValidDomain(m[1]) {
				return nil, false, fmt.Errorf("%w: неверная строка в секции игровых доменов", ErrUnknownFormat)
			}
		}
	}
	if inBlock {
		return nil, false, fmt.Errorf("%w: незакрытая секция игровых доменов", ErrUnknownFormat)
	}
	return base, enabled, nil
}

func openwrtGamingDNS(head []string, enabled bool) []string {
	if !enabled {
		return head
	}
	target := serversTarget(head)
	result := append(append([]string{}, head...), gamingDNSStart)
	for _, name := range openwrtGamingDomains {
		result = append(result, "server=/"+name+"/"+target)
	}
	return append(result, gamingDNSEnd)
}

func openwrtWithGamingDNS(text string, enabled bool) (string, error) {
	head, user := splitSection(text)
	base, _, err := splitGamingDNS(head)
	if err != nil {
		return "", err
	}
	lines := openwrtGamingDNS(base, enabled)
	if user != nil {
		lines = append(append(lines, userSection), user...)
	}
	return strings.Join(lines, "\n") + "\n", nil
}
