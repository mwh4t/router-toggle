package router

import (
	"fmt"
	"strings"
)

const (
	openwrtManualUninstallCmd  = "wget -qO /tmp/mf.sh https://megafort.org/r && sh /tmp/mf.sh uninstall --restore"
	keeneticManualUninstallCmd = "curl -fsSL https://megafort.org/r -o /tmp/mf.sh && sh /tmp/mf.sh uninstall --restore"
)

// ManualUninstallCmd returns a single-line cleanup command for offline routers.
func ManualUninstallCmd(firmware string) string {
	if firmware == FirmwareKeenetic {
		return keeneticManualUninstallCmd
	}
	return openwrtManualUninstallCmd
}

// Uninstall removes Megafort rules, configs, cron, and tunnel service from an online router.
func Uninstall(r Runner, firmware string) error {
	var script string
	switch firmware {
	case FirmwareOpenWrt:
		script = openwrtUninstallScript
	case FirmwareKeenetic:
		script = keeneticUninstallScript
	default:
		return fmt.Errorf("%w: неизвестная прошивка %s", ErrUnknownFormat, firmware)
	}
	out, err := r.Run(script)
	if err != nil {
		return fmt.Errorf("uninstall %s: %w (%s)", firmware, err, strings.TrimSpace(out))
	}
	if !strings.Contains(out, "UNINSTALL_OK") {
		return fmt.Errorf("uninstall %s: неожиданный ответ (%s)", firmware, strings.TrimSpace(out))
	}
	return nil
}

const openwrtUninstallScript = `set -e
(uci -q delete dhcp.@dnsmasq[0].serversfile || true) >/dev/null 2>&1
uci commit dhcp >/dev/null 2>&1 || true
/etc/init.d/dnsmasq restart >/dev/null 2>&1 || true
(nft delete table ip xray 2>/dev/null || nft flush table xray 2>/dev/null || true)
(nft delete table ip dnsnat 2>/dev/null || nft flush table dnsnat 2>/dev/null || true)
ip rule del fwmark 1 lookup 100 2>/dev/null || true
ip route flush table 100 2>/dev/null || true
if [ -f /etc/rc.local ]; then
    tmp_rc=$(mktemp /tmp/mf-rc.XXXXXX)
    awk '
        /megafort|dnsmasq\.servers|serversfile|\/etc\/xray|dnsnat|table (ip )?xray|tproxy to :1083|fwmark 1|lookup 100|table 100|local 0\.0\.0\.0\/0 dev lo/ { next }
        { print }
    ' /etc/rc.local > "$tmp_rc"
    if ! grep -Eq '^[[:space:]]*exit[[:space:]]+0([[:space:]]|$)' "$tmp_rc"; then
        printf '\nexit 0\n' >> "$tmp_rc"
    fi
    sh -n "$tmp_rc"
    cat "$tmp_rc" > /etc/rc.local
    chmod 755 /etc/rc.local
    rm -f "$tmp_rc"
fi
rm -f /usr/bin/megafort-watchdog.sh
if [ -f /etc/crontabs/root ]; then
    grep -Ev 'megafort-watchdog\.sh|xray-core' /etc/crontabs/root > /etc/crontabs/root.tmp 2>/dev/null || true
    mv -f /etc/crontabs/root.tmp /etc/crontabs/root
    /etc/init.d/cron restart >/dev/null 2>&1 || true
fi
if [ -x /etc/init.d/xray ]; then
    /etc/init.d/xray stop >/dev/null 2>&1 || true
    /etc/init.d/xray disable >/dev/null 2>&1 || true
fi
rm -rf /etc/xray /etc/dnsmasq.servers
if [ -f /etc/dropbear/authorized_keys ]; then
    tmp_ak=$(mktemp /tmp/mf-ak.XXXXXX)
    grep -v 'megafort-managed-router' /etc/dropbear/authorized_keys > "$tmp_ak" 2>/dev/null || true
    cat "$tmp_ak" > /etc/dropbear/authorized_keys
    chmod 600 /etc/dropbear/authorized_keys
    rm -f "$tmp_ak"
fi
(
    sleep 2
    for svc in /etc/init.d/megafort-tunnel /etc/init.d/revssh; do
        if [ -x "$svc" ]; then
            "$svc" stop >/dev/null 2>&1 || true
            "$svc" disable >/dev/null 2>&1 || true
        fi
        rm -f "$svc"
    done
    killall autossh 2>/dev/null || true
    rm -rf /etc/megafort-router
) >/dev/null 2>&1 &
echo UNINSTALL_OK`

const keeneticUninstallScript = `set -e
if command -v xkeen >/dev/null 2>&1; then
    xkeen -stop >/dev/null 2>&1 || true
fi
chmod -x /opt/etc/init.d/S05xkeen 2>/dev/null || true
if [ -f /opt/root/.ssh/authorized_keys ]; then
    tmp_ak=$(mktemp /tmp/mf-ak.XXXXXX)
    grep -v 'megafort-managed-router' /opt/root/.ssh/authorized_keys > "$tmp_ak" 2>/dev/null || true
    cat "$tmp_ak" > /opt/root/.ssh/authorized_keys
    chmod 600 /opt/root/.ssh/authorized_keys
    rm -f "$tmp_ak"
fi
(
    sleep 2
    for svc in /opt/etc/init.d/S22megafort-tunnel /opt/etc/init.d/S22revssh /opt/etc/init.d/S99revssh; do
        if [ -x "$svc" ]; then
            "$svc" stop >/dev/null 2>&1 || true
        fi
        rm -f "$svc"
    done
    killall autossh 2>/dev/null || true
    rm -rf /opt/etc/megafort-router
) >/dev/null 2>&1 &
echo UNINSTALL_OK`
