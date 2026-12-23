package router

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// заглушка
type vpnRunner struct {
	running bool
	failSet bool
}

func (v *vpnRunner) Run(cmd string) (string, error) {
	switch {
	case strings.Contains(cmd, "xkeen -start"):
		if v.failSet {
			return "boom", errors.New("exit status 1")
		}
		v.running = true
		return "", nil
	case strings.Contains(cmd, "xkeen -stop"):
		v.running = false
		return "", nil
	case strings.Contains(cmd, "xkeen_rule"), strings.Contains(cmd, "pidof xray"):
		if v.running {
			return "yes\n", nil
		}
		return "no\n", nil
	}
	return "", errors.New("unexpected: " + cmd)
}

func init() { vpnPoll = 0 }

func TestApplyVPN(t *testing.T) {
	r := &vpnRunner{running: true}
	if on, err := ApplyVPN(r, Keenetic{}, false); err != nil || on {
		t.Fatalf("выключение: on=%v err=%v", on, err)
	}
	if on, err := ApplyVPN(r, Keenetic{}, true); err != nil || !on {
		t.Fatalf("включение: on=%v err=%v", on, err)
	}
}

func TestApplyVPNFails(t *testing.T) {
	r := &vpnRunner{running: false, failSet: true}
	if _, err := ApplyVPN(r, Keenetic{}, true); !errors.Is(err, ErrServiceFailed) {
		t.Fatalf("ожидал ErrServiceFailed, получил %v", err)
	}
}

func TestYesNoRejectsGarbage(t *testing.T) {
	r := &vpnRunner{}
	if _, err := yesNo(r, "что-то непонятное"); err == nil {
		t.Fatal("ожидал ошибку на неизвестной команде")
	}
}

// заглушка для проверки состояния
type healthRunner struct {
	vpnOn  bool
	probed bool
}

func (h *healthRunner) Run(cmd string) (string, error) {
	switch {
	case strings.Contains(cmd, "rt-probe"):
		h.probed = true
		return "yes\n", nil
	case strings.Contains(cmd, "xkeen_rule"):
		if h.vpnOn {
			return "yes\n", nil
		}
		return "no\n", nil
	case strings.Contains(cmd, "ping"), strings.Contains(cmd, "pidof xray"):
		return "yes\n", nil
	}
	return "", errors.New("unexpected: " + cmd)
}

func TestCheckHealthProbe(t *testing.T) {
	r := &healthRunner{vpnOn: true}
	h, err := CheckHealth(r, Keenetic{}, true)
	if err != nil || !r.probed || !h.VPSKnown || !h.VPS {
		t.Fatalf("канал при включённом vpn: %+v probed=%v err=%v", h, r.probed, err)
	}

	r = &healthRunner{vpnOn: false}
	if h, err = CheckHealth(r, Keenetic{}, true); err != nil || r.probed || h.VPSKnown {
		t.Fatalf("при выключенном vpn канал не проверяется: %+v probed=%v err=%v", h, r.probed, err)
	}

	r = &healthRunner{vpnOn: true}
	if h, err = CheckHealth(r, Keenetic{}, false); err != nil || r.probed {
		t.Fatalf("ручной режим без проверки канала: %+v probed=%v err=%v", h, r.probed, err)
	}
}

// заглушка для openwrt vpn
type openwrtVPNRunner struct {
	nftOn       bool
	dnsnatOn    bool
	serversFile string
	dnsUp       bool
	calls       []string
}

func (o *openwrtVPNRunner) Run(cmd string) (string, error) {
	o.calls = append(o.calls, cmd)
	switch {
	case strings.Contains(cmd, "uci set dhcp.@dnsmasq[0].serversfile="):
		o.serversFile = openwrtServersPath
		o.nftOn = true
		o.dnsnatOn = true
		return "", nil
	case strings.Contains(cmd, "uci -q delete dhcp.@dnsmasq[0].serversfile"):
		o.serversFile = ""
		return "", nil
	case cmd == openwrtFlushNFT:
		o.nftOn = false
		o.dnsnatOn = false
		return "", nil
	case cmd == "/etc/init.d/dnsmasq restart":
		return "", nil
	case strings.Contains(cmd, "pidof dnsmasq"):
		if o.dnsUp {
			return "yes\n", nil
		}
		return "no\n", nil
	case strings.Contains(cmd, "nft list table ip xray"):
		if o.nftOn && o.serversFile == openwrtServersPath {
			return "yes\n", nil
		}
		return "no\n", nil
	}
	return "", errors.New("unexpected: " + cmd)
}

func TestApplyVPNOpenWrt(t *testing.T) {
	r := &openwrtVPNRunner{nftOn: true, dnsnatOn: true, serversFile: openwrtServersPath, dnsUp: true}

	on, err := ApplyVPN(r, OpenWrt{}, false)
	if err != nil || on {
		t.Fatalf("выключение: on=%v err=%v", on, err)
	}
	if r.serversFile != "" || r.nftOn || r.dnsnatOn {
		t.Fatalf("ожидал сброс serversfile и nft, получил %+v", r)
	}
	joined := strings.Join(r.calls, "\n")
	if !strings.Contains(joined, "/etc/init.d/dnsmasq restart") || !strings.Contains(joined, "pidof dnsmasq") {
		t.Fatalf("не было перезапуска dnsmasq:\n%s", joined)
	}

	on, err = ApplyVPN(r, OpenWrt{}, true)
	if err != nil || !on {
		t.Fatalf("включение: on=%v err=%v", on, err)
	}
	if r.serversFile != openwrtServersPath || !r.nftOn || !r.dnsnatOn {
		t.Fatalf("ожидал восстановление serversfile и nft, получил %+v", r)
	}

	// рассинхрон: nft есть, а serversfile отсутствует
	rMismatch := &openwrtVPNRunner{nftOn: true, dnsnatOn: true, serversFile: "", dnsUp: true}
	if state, err := (OpenWrt{}).VPNState(rMismatch); err != nil || state {
		t.Fatalf("при отсутствии serversfile vpn должен считаться выключенным: state=%v err=%v", state, err)
	}

	// ошибка при падении dnsmasq
	rDown := &openwrtVPNRunner{nftOn: true, dnsnatOn: true, serversFile: openwrtServersPath, dnsUp: false}
	if _, err := ApplyVPN(rDown, OpenWrt{}, false); !errors.Is(err, ErrServiceFailed) {
		t.Fatalf("ожидал ErrServiceFailed при падении dnsmasq, получил %v", err)
	}
}

func TestOpenWrtFlushNFT(t *testing.T) {
	// Intercept every invocation locally, including read-back after a successful flush.
	const stub = `
nft() {
    case "$*" in
        'list tables')
            [ "$mode" = unreadable ] && return 1
            [ "$mode" = absent ] && return 0
            printf 'table ip xray\ntable ip dnsnat\n'
            ;;
        'flush table ip xray') [ "$mode" != failedXray ] ;;
        'flush table ip dnsnat') [ "$mode" != failedDNS ] ;;
        'list table ip xray') if [ "$mode" = residual ]; then echo tproxy; fi ;;
        'list table ip dnsnat') if [ "$mode" = redirect ]; then echo redirect; fi ;;
        *) return 1 ;;
    esac
}
`
	for _, mode := range []string{"normal", "absent", "unreadable", "failedXray", "failedDNS", "residual", "redirect"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command("sh", "-c", stub+openwrtFlushNFT)
			cmd.Env = []string{"mode=" + mode, "PATH=/usr/bin:/bin"}
			err := cmd.Run()
			if (err == nil) != (mode == "normal" || mode == "absent") {
				t.Fatalf("unexpected flush result: %v", err)
			}
		})
	}
}
