#!/bin/sh
set -eu
umask 077

API_BASE=${MEGAFORT_RT_API:-https://rt.morningwalkhomefortea.org}
INSTALL_URL=${MEGAFORT_INSTALL_URL:-https://megafort.org/r}
ENROLL_OK_MARKER=/tmp/megafort-enroll.ok
ROLLBACK_PIDFILE=/tmp/megafort-rollback.pid

fail() { printf '%s\n' "$*" >&2; exit 1; }
step() { printf '\n[%s] %s\n' "$1" "$2"; }

WIFI_NEW_SSID=''
WIFI_NEW_KEY=''

is_router_env() {
    if [ -r /etc/openwrt_release ] && command -v uci >/dev/null 2>&1; then
        return 0
    fi
    if [ -x /opt/etc/init.d/S05xkeen ] && [ -x /opt/bin/opkg ]; then
        return 0
    fi
    if [ -x /opt/bin/opkg ]; then
        return 0
    fi
    return 1
}

read_tty() {
    _var=$1
    _prompt=$2
    printf '%s' "$_prompt" >&2
    if [ -r /dev/tty ]; then
        IFS= read -r "$_var" < /dev/tty || eval "$_var=''"
    else
        IFS= read -r "$_var" || eval "$_var=''"
    fi
}

probe_tcp() {
    _ip=$1
    _port=$2
    if command -v nc >/dev/null 2>&1; then
        nc -z -w 1 "$_ip" "$_port" >/dev/null 2>&1 && return 0
    elif command -v python3 >/dev/null 2>&1; then
        python3 -c "import socket,sys; s=socket.socket(); s.settimeout(0.8); sys.exit(s.connect_ex((sys.argv[1], int(sys.argv[2]))))" "$_ip" "$_port" 2>/dev/null && return 0
    fi
    return 1
}

run_from_pc() {
    token=$(printf '%s' "${1:-}" | tr '[:lower:]' '[:upper:]' | tr -cd 'A-Z0-9-')
    [ -n "$token" ] || fail 'укажи код подключения (например XXXXX-XXXXX)'
    command -v ssh >/dev/null 2>&1 || fail 'не найден ssh · установи OpenSSH и повтори'

    gw=''
    case $(uname -s 2>/dev/null || true) in
        Darwin)
            gw=$(route -n get default 2>/dev/null | awk '/gateway:/{print $2; exit}' || true)
            ;;
        *)
            gw=$(ip -4 route show default 2>/dev/null | awk '{print $3; exit}' || true)
            ;;
    esac

    candidates=''
    for ip in "$gw" 192.168.1.1 192.168.2.1 192.168.3.1 192.168.0.1 192.168.31.1 192.168.8.1 192.168.10.1; do
        case $ip in ''|*[!0-9.]*) continue ;; esac
        case " $candidates " in
            *" $ip "*) ;;
            *) candidates="$candidates $ip" ;;
        esac
    done

    found_ip=''
    found_port=''
    printf 'ищу роутер в локальной сети...\n'
    for ip in $candidates; do
        if probe_tcp "$ip" 22; then
            found_ip=$ip
            found_port=22
            break
        fi
        if probe_tcp "$ip" 222; then
            found_ip=$ip
            found_port=222
            break
        fi
    done

    if [ -n "$found_ip" ]; then
        printf 'найден роутер: %s (порт %s)\n' "$found_ip" "$found_port"
        read_tty answer "нажми Enter для подключения или введи другой IP (например 192.168.2.1 или 192.168.1.1:222): "
    else
        printf 'роутер с открытым SSH не найден автоматически\n'
        read_tty answer "введи IP роутера (например 192.168.2.1 или 192.168.1.1:222): "
    fi

    target_ip=$found_ip
    target_port=$found_port
    if [ -n "${answer:-}" ]; then
        clean=$(printf '%s' "$answer" | tr -d ' \t\r\n')
        case $clean in
            *:*)
                target_ip=${clean%:*}
                target_port=${clean##*:}
                ;;
            *)
                target_ip=$clean
                [ -n "$target_port" ] || target_port=22
                ;;
        esac
    fi

    [ -n "$target_ip" ] || fail 'не указан IP-адрес роутера'
    case $target_ip in *[!0-9.]*) fail 'некорректный IP-адрес роутера' ;; esac
    port_arg "${target_port:-22}" || fail 'некорректный SSH-порт роутера'

    printf 'подключаюсь к root@%s (порт %s) · если спросит пароль роутера, введи его:\n' "$target_ip" "$target_port"
    remote_cmd="if wget -qO /tmp/mf.sh '$INSTALL_URL' 2>/dev/null || curl -fsSL '$INSTALL_URL' -o /tmp/mf.sh; then [ -s /tmp/mf.sh ] && sh /tmp/mf.sh '$token' || { echo 'ошибка: установщик скачался пустым' >&2; exit 1; }; else echo 'не удалось скачать установщик с роутера · проверь интернет на роутере' >&2; exit 1; fi"
    ssh -t -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 -p "$target_port" "root@$target_ip" "$remote_cmd"
}

detect_platform() {
    if [ -r /etc/openwrt_release ] && command -v uci >/dev/null 2>&1; then
        platform=openwrt
        directory=/etc/megafort-router
        service=/etc/init.d/megafort-tunnel
        authorized=/etc/dropbear/authorized_keys
        dropbear_dir=/etc/dropbear
        local_port=22
    elif [ -x /opt/etc/init.d/S05xkeen ] && [ -x /opt/bin/opkg ]; then
        PATH=/opt/bin:/opt/sbin:$PATH
        platform=keenetic
        directory=/opt/etc/megafort-router
        service=/opt/etc/init.d/S22megafort-tunnel
        authorized=/opt/root/.ssh/authorized_keys
        dropbear_dir=/opt/etc/dropbear
        local_port=222
    elif [ -x /opt/bin/opkg ]; then
        fail 'обнаружен Entware на Keenetic, но не установлен XKeen · установи XKeen и запусти команду ещё раз'
    else
        printf '%s\n' \
            'ошибка: эта команда запускается на роутере, а не на компьютере' \
            '' \
            'сначала подключись к роутеру по SSH:' \
            '  OpenWrt:  ssh root@192.168.1.1' \
            '  Keenetic: ssh -p 222 root@192.168.1.1' \
            '' \
            'и уже внутри роутера вставь эту команду ещё раз' >&2
        exit 1
    fi
    [ "$(id -u)" = 0 ] || fail 'запусти от root через локальный SSH на роутере'
}

pkg_mgr() {
    if command -v apk >/dev/null 2>&1; then
        printf 'apk\n'
    elif command -v opkg >/dev/null 2>&1; then
        printf 'opkg\n'
    else
        return 1
    fi
}

backup_once() {
    if [ -e "$1" ]; then
        if [ ! -e "$1.megafort.bak" ] && [ ! -e "$1.megafort.new" ]; then
            cp "$1" "$1.megafort.bak"
        fi
    elif [ ! -e "$1.megafort.bak" ]; then
        : > "$1.megafort.new"
    fi
}

restore_if_backup() {
    if [ -e "$1.megafort.bak" ]; then
        mv -f "$1.megafort.bak" "$1"
    elif [ -e "$1.megafort.new" ]; then
        rm -f "$1" "$1.megafort.new"
    fi
}

read_model() {
    raw=''
    if [ "$platform" = openwrt ]; then
        if [ -r /tmp/sysinfo/model ]; then
            IFS= read -r raw < /tmp/sysinfo/model || true
        fi
        [ -n "$raw" ] || raw='OpenWrt'
    else
        raw='Keenetic'
    fi
    printf '%s' "$raw" | tr -cd 'A-Za-z0-9 ._+-' | cut -c1-48
}

is_base_configured() {
    if [ "$platform" = openwrt ]; then
        grep -qs 'tag: all-in' /etc/xray/config.yaml 2>/dev/null &&
            grep -Eq 'table (ip )?xray' /etc/rc.local 2>/dev/null &&
            [ -x /etc/init.d/xray ]
    else
        [ -s /opt/etc/xray/configs/04_outbounds.json ] &&
            [ -s /opt/etc/xray/configs/05_routing.json ]
    fi
}

openssh_bin() {
    if [ "$platform" = openwrt ] && [ -x /usr/libexec/ssh-openssh ]; then
        printf '/usr/libexec/ssh-openssh\n'
        return 0
    fi
    cand=$(command -v ssh 2>/dev/null || true)
    if [ -n "$cand" ] && "$cand" -V 2>&1 | grep -qi 'OpenSSH'; then
        printf '%s\n' "$cand"
        return 0
    fi
    return 1
}

openssh_keygen_bin() {
    if [ "$platform" = openwrt ] && [ -x /usr/libexec/ssh-keygen-openssh ]; then
        printf '/usr/libexec/ssh-keygen-openssh\n'
        return 0
    fi
    cand=$(command -v ssh-keygen 2>/dev/null || true)
    if [ -n "$cand" ]; then
        real=$(readlink -f "$cand" 2>/dev/null || printf '%s' "$cand")
        case "$real" in
            *dropbear*) return 1 ;;
            *) printf '%s\n' "$cand"; return 0 ;;
        esac
    fi
    return 1
}

check_base() {
    if [ "$platform" = openwrt ]; then
        [ ! -x /etc/init.d/revssh ] || fail 'роутер уже подключён к Megafort · открой его в боте'
        is_base_configured ||
            fail 'нужен Xray Megafort · на чистом OpenWrt сначала запусти sh megafort-router.sh install'
    else
        [ ! -x /opt/etc/init.d/S22revssh ] || fail 'роутер уже подключён к Megafort · открой его в боте'
        is_base_configured ||
            fail 'нужны файлы маршрутизации Megafort для XKeen'
    fi
    openssh_bin >/dev/null 2>&1 &&
        openssh_keygen_bin >/dev/null 2>&1 &&
        command -v dropbearkey >/dev/null 2>&1 ||
        fail 'нужны OpenSSH client, openssh-keygen и Dropbear'
}

ensure_tools() {
    if [ "$platform" = openwrt ]; then
        need=''
        openssh_bin >/dev/null 2>&1 || need="$need openssh-client"
        openssh_keygen_bin >/dev/null 2>&1 || need="$need openssh-keygen"
        command -v curl >/dev/null 2>&1 || need="$need curl ca-bundle"
        if [ -n "$need" ]; then
            mgr=$(pkg_mgr) || fail 'не найден менеджер пакетов apk или opkg'
            if [ "$mgr" = apk ]; then
                apk update >/dev/null 2>&1 || apk update
                # shellcheck disable=SC2086
                apk add $need
            else
                opkg update >/dev/null 2>&1 || opkg update
                # shellcheck disable=SC2086
                opkg install $need
            fi
        fi
    else
        need=''
        openssh_bin >/dev/null 2>&1 || need="$need openssh-client"
        openssh_keygen_bin >/dev/null 2>&1 || need="$need openssh-keygen"
        command -v curl >/dev/null 2>&1 || need="$need curl"
        if [ -n "$need" ]; then
            /opt/bin/opkg update >/dev/null 2>&1 || /opt/bin/opkg update
            # shellcheck disable=SC2086
            /opt/bin/opkg install $need
        fi
    fi
    command -v curl >/dev/null 2>&1 || fail 'не удалось установить curl для связи с сервером'
}

wan_ip_class() {
    wan_ip=''
    if [ "$platform" = openwrt ] && command -v ubus >/dev/null 2>&1; then
        wan_ip=$(ubus call network.interface.wan status 2>/dev/null | sed -n 's/.*"address"[[:space:]]*:[[:space:]]*"\([0-9.]*\)".*/\1/p' | head -n1 || true)
    fi
    if [ -z "$wan_ip" ] && command -v ip >/dev/null 2>&1; then
        wan_ip=$(ip -4 route get 1.1.1.1 2>/dev/null | sed -n 's/.*src \([0-9.]*\).*/\1/p' | head -n1 || true)
    fi
    case $wan_ip in
        100.6[4-9].*|100.[7-9][0-9].*|100.1[0-1][0-9].*|100.12[0-7].*) printf 'cgnat\n' ;;
        10.*|192.168.*|172.1[6-9].*|172.2[0-9].*|172.3[0-1].*) printf 'private\n' ;;
        *.*.*.*) printf 'public\n' ;;
        *) printf 'unknown\n' ;;
    esac
}

detect_conflicts() {
    found=''
    for name in podkop passwall passwall2 v2raya mihomo sing-box revssh; do
        if [ -x "/etc/init.d/$name" ] || [ -x "/opt/etc/init.d/S22$name" ] || [ -x "/opt/etc/init.d/S99$name" ]; then
            found="${found:+$found,}$name"
        fi
    done
    printf '%s\n' "${found:-none}"
}

preflight() {
    printf 'platform=%s\n' "$platform"
    wan_cls=$(wan_ip_class)
    conflicts=$(detect_conflicts)
    if [ "$platform" = openwrt ]; then
        model=$(read_model)
        rel=$(sed -n "s/^DISTRIB_DESCRIPTION='\\(.*\\)'$/\\1/p" /etc/openwrt_release 2>/dev/null | head -n1 || true)
        mgr=$(pkg_mgr || printf 'none')
        avail=$(df -Pk /overlay 2>/dev/null | awk 'NR==2{print $4}' || true)
        overlay_ok=unknown
        case $avail in
            ''|*[!0-9]*) ;;
            *)
                if [ "$avail" -ge 18432 ]; then
                    overlay_ok=yes
                else
                    overlay_ok=low
                fi
                ;;
        esac
        lan_ip=$(uci -q get network.lan.ipaddr 2>/dev/null | awk '{print $1}' | cut -d/ -f1 || true)
        lan_cidr=$(ip -4 route show dev br-lan proto kernel scope link 2>/dev/null | awk '{print $1}' | head -n1 || true)
        if [ -z "$lan_cidr" ] && [ -n "$lan_ip" ]; then
            lan_cidr="${lan_ip%.*}.0/24"
        fi
        nft_ok=no; command -v nft >/dev/null 2>&1 && nft_ok=yes
        xray_ok=no; command -v xray >/dev/null 2>&1 && xray_ok=yes
        ssh_ok=no
        openssh_bin >/dev/null 2>&1 && openssh_keygen_bin >/dev/null 2>&1 && command -v dropbearkey >/dev/null 2>&1 && ssh_ok=yes
        xray_cfg=no; is_base_configured && xray_cfg=yes
        legacy=no; [ -x /etc/init.d/revssh ] && legacy=yes
        [ -n "$model" ] && printf 'model=%s\n' "$model"
        [ -n "$rel" ] && printf 'release=%s\n' "$rel"
        printf 'pkg_mgr=%s\noverlay_kb=%s\noverlay_ok=%s\nlan_cidr=%s\nwan_ip_class=%s\nnft=%s\nxray=%s\nxray_ready=%s\nssh_tools=%s\nlegacy_tunnel=%s\nconflicts=%s\n' \
            "$mgr" "${avail:-unknown}" "$overlay_ok" "${lan_cidr:-unknown}" "$wan_cls" "$nft_ok" "$xray_ok" "$xray_cfg" "$ssh_ok" "$legacy" "$conflicts"
    else
        routing_ok=no; is_base_configured && routing_ok=yes
        ssh_ok=no
        openssh_bin >/dev/null 2>&1 && openssh_keygen_bin >/dev/null 2>&1 && command -v dropbearkey >/dev/null 2>&1 && ssh_ok=yes
        legacy=no; [ -x /opt/etc/init.d/S22revssh ] && legacy=yes
        entware_kb=$(df -Pk /opt 2>/dev/null | awk 'NR==2{print $4}' || true)
        geosite_ok=no; [ -s /opt/etc/xray/dat/geosite_v2fly.dat ] && geosite_ok=yes
        printf 'xkeen=yes\nrouting_files=%s\ngeosite_dat=%s\nssh_tools=%s\nlegacy_tunnel=%s\nwan_ip_class=%s\nentware_free_kb=%s\nconflicts=%s\n' \
            "$routing_ok" "$geosite_ok" "$ssh_ok" "$legacy" "$wan_cls" "${entware_kb:-unknown}" "$conflicts"
    fi
}

rollback_openwrt() {
    /etc/init.d/xray stop >/dev/null 2>&1 || true
    nft delete table ip xray 2>/dev/null || true
    nft delete table ip dnsnat 2>/dev/null || true
    ip rule del fwmark 1 lookup 100 2>/dev/null || true
    ip route flush table 100 2>/dev/null || true
    restore_if_backup /etc/init.d/xray
    restore_if_backup /etc/xray/config.yaml
    restore_if_backup /etc/rc.local
    restore_if_backup /etc/dnsmasq.servers
    if [ ! -s /etc/dnsmasq.servers ]; then
        uci -q delete dhcp.@dnsmasq[0].serversfile || true
        uci commit dhcp >/dev/null 2>&1 || true
    fi
    /etc/init.d/dnsmasq restart >/dev/null 2>&1 || true
    if [ -x /etc/init.d/xray ] && [ -f /etc/xray/config.yaml ]; then
        /etc/init.d/xray restart >/dev/null 2>&1 || true
    fi
}

kill_rollback_timer() {
    if [ -s "$ROLLBACK_PIDFILE" ]; then
        old_pid=$(cat "$ROLLBACK_PIDFILE" 2>/dev/null || true)
        [ -n "$old_pid" ] && kill "$old_pid" 2>/dev/null || true
        rm -f "$ROLLBACK_PIDFILE"
    fi
}

arm_rollback_timer() {
    [ "$platform" = openwrt ] || return 0
    kill_rollback_timer
    rm -f "$ENROLL_OK_MARKER"
    mkdir -m 700 -p "$directory"
    save_self "$directory/setup.sh"
    (
        trap '' HUP
        sleep 600
        if [ ! -f "$ENROLL_OK_MARKER" ]; then
            logger -t megafort-setup "enrollment timed out after 10m, rolling back openwrt changes" 2>/dev/null || true
            /bin/sh "$directory/setup.sh" rollback-auto >/dev/null 2>&1 || true
        fi
    ) </dev/null >/dev/null 2>&1 &
    printf '%s\n' "$!" > "$ROLLBACK_PIDFILE"
}

disarm_rollback_timer() {
    : > "$ENROLL_OK_MARKER"
    kill_rollback_timer
}

save_self() {
    dst=$1
    if [ -r "$0" ] && [ -f "$0" ]; then
        src_real=$(readlink -f "$0" 2>/dev/null || printf '%s' "$0")
        dst_real=$(readlink -f "$dst" 2>/dev/null || printf '%s' "$dst")
        if [ "$src_real" != "$dst_real" ]; then
            cp "$0" "$dst"
            chmod 700 "$dst"
        fi
    elif command -v curl >/dev/null 2>&1; then
        curl -fsSL "$INSTALL_URL" -o "$dst" && chmod 700 "$dst"
    else
        wget -qO "$dst" "$INSTALL_URL" && chmod 700 "$dst"
    fi
}

install_openwrt() (
    umask 022
    [ "$platform" = openwrt ] || fail 'автоустановка OpenWrt запущена не на OpenWrt'
    [ ! -x /etc/init.d/revssh ] || fail 'роутер уже подключён к Megafort · открой его в боте'
    command -v nft >/dev/null 2>&1 || fail 'нужен OpenWrt 22.03+ с nftables'
    mgr=$(pkg_mgr) || fail 'не найден менеджер пакетов apk или opkg'
    if ! command -v xray >/dev/null 2>&1; then
        avail=$(df -Pk /overlay 2>/dev/null | awk 'NR==2{print $4}' || true)
        case $avail in
            ''|*[!0-9]*) ;;
            *) [ "$avail" -ge 18432 ] || fail "мало места в /overlay (${avail}K < 18432K)" ;;
        esac
    fi
    lan_ip=$(uci -q get network.lan.ipaddr 2>/dev/null | awk '{print $1}' | cut -d/ -f1 || true)
    [ -n "$lan_ip" ] || lan_ip='192.168.1.1'
    lan_cidr=$(ip -4 route show dev br-lan proto kernel scope link 2>/dev/null | awk '{print $1}' | head -n1 || true)
    [ -n "$lan_cidr" ] || lan_cidr="${lan_ip%.*}.0/24"

    if [ "$mgr" = apk ]; then
        apk update
        apk add xray-core kmod-nft-tproxy openssh-client openssh-keygen curl ca-bundle
        ip rule show >/dev/null 2>&1 || apk add ip-full
        cron_cmd='0 6 * * 0 apk update && apk add --upgrade xray-core && /etc/init.d/xray restart'
    else
        opkg update
        opkg install xray-core kmod-nft-tproxy openssh-client openssh-keygen curl ca-bundle
        ip rule show >/dev/null 2>&1 || opkg install ip-full
        cron_cmd='0 6 * * 0 opkg update && opkg upgrade xray-core && /etc/init.d/xray restart'
    fi

    trap 'rc=$?; [ "$rc" -eq 0 ] || rollback_openwrt' EXIT

    backup_once /etc/init.d/xray
    cat > /etc/init.d/xray <<'XRAY'
#!/bin/sh /etc/rc.common

START=99
USE_PROCD=1

PROG="/usr/bin/xray"
CONFIG="/etc/xray/config.yaml"
ASSETS="/usr/share/xray"

start_service() {
    procd_open_instance xray
    procd_set_param command "$PROG" -c "$CONFIG"
    procd_set_param respawn "${respawn_threshold:-3600}" "${respawn_timeout:-5}" "${respawn_retry:-0}"
    procd_set_param env XRAY_LOCATION_ASSET="$ASSETS"
    procd_set_param limits core="unlimited"
    procd_set_param limits nofile="1000000 1000000"
    procd_set_param stdout 1
    procd_set_param stderr 1
    procd_set_param pidfile /var/run/xray.pid
    procd_set_param term_timeout 60
    procd_close_instance
}
XRAY
    chmod 755 /etc/init.d/xray
    /etc/init.d/xray enable

    mkdir -p /etc/xray
    if [ ! -f /etc/xray/config.yaml ] || ! grep -qs 'tag: all-in' /etc/xray/config.yaml; then
        backup_once /etc/xray/config.yaml
        cat > /etc/xray/config.yaml <<CFG
inbounds:
  - listen: ${lan_ip}
    tag: all-in
    port: 1083
    protocol: dokodemo-door
    settings:
      network: tcp,udp
      followRedirect: true
    streamSettings:
      sockopt:
        tproxy: tproxy
    sniffing:
      enabled: true
      metadataOnly: false
      destOverride:
        - fakedns
  - listen: 127.0.0.1
    tag: dns-in
    port: 5353
    protocol: dokodemo-door
    settings:
      address: ${lan_ip}
      network: tcp,udp
routing:
  domainStrategy: AsIs
  domainMatcher: hybrid
  rules:
    - {"type":"field","ruleTag":"block-quic","inboundTag":["all-in"],"network":"udp","port":"443","outboundTag":"block"}
    - type: field
      inboundTag:
        - dns-in
      port: 5353
      outboundTag: dns-out
    - type: field
      inboundTag:
        - all-in
      outboundTag: proxy
outbounds:
  - protocol: dns
    tag: dns-out
    streamSettings:
      sockopt:
        mark: 2
  - protocol: freedom
    tag: proxy
    streamSettings:
      sockopt:
        mark: 2
  - {"tag":"block","protocol":"blackhole"}
dns:
  servers:
    - fakedns
    - address: fakedns
      skipFallback: true
  queryStrategy: UseIPv4
fakedns:
  ipPool: 198.18.0.0/15
  poolSize: 65535
CFG
        chmod 644 /etc/xray/config.yaml
    fi
    XRAY_LOCATION_ASSET=/usr/share/xray /usr/bin/xray run -test -c /etc/xray/config.yaml || {
        rollback_openwrt
        fail 'конфигурация xray не прошла проверку · изменения откачены'
    }

    if [ ! -f /etc/rc.local ] || ! grep -qs 'tproxy to :1083' /etc/rc.local; then
        backup_once /etc/rc.local
        cat > /etc/rc.local <<RC
nft delete table ip xray 2>/dev/null
nft delete table ip dnsnat 2>/dev/null
nft 'add table ip xray'
nft 'add set ip xray proxy_ip { type ipv4_addr; flags interval; }'
nft 'add chain ip xray prerouting { type filter hook prerouting priority mangle; }'
nft 'add rule ip xray prerouting ip saddr ${lan_cidr} ip daddr 198.18.0.0/15 ip protocol { tcp, udp } tproxy to :1083 meta mark set 1'
nft 'add rule ip xray prerouting ip saddr ${lan_cidr} ip daddr { 91.105.192.0/23, 91.108.4.0/22, 91.108.8.0/21, 91.108.16.0/21, 91.108.56.0/22, 95.161.64.0/20, 149.154.160.0/20, 185.76.151.0/24 } ip protocol { tcp, udp } tproxy to :1083 meta mark set 1'
nft 'add rule ip xray prerouting ip saddr ${lan_cidr} tcp dport { 1400, 5222, 9339, 596-599, 2053-2096 } tproxy to :1083 meta mark set 1'
nft 'add rule ip xray prerouting ip saddr ${lan_cidr} udp dport { 1400, 3478, 46420, 19200-19400, 50000-50030, 596-599 } tproxy to :1083 meta mark set 1'

nft 'add table ip dnsnat'
nft 'add chain ip dnsnat prerouting { type nat hook prerouting priority dstnat; }'
nft 'add rule ip dnsnat prerouting ip saddr ${lan_cidr} udp dport 53 redirect'
nft 'add rule ip dnsnat prerouting ip saddr ${lan_cidr} tcp dport 53 redirect'
nft 'add chain ip dnsnat forward { type filter hook forward priority -10; policy accept; }'
nft 'add rule ip dnsnat forward ip saddr ${lan_cidr} tcp dport 853 reject with tcp reset'
nft 'add rule ip dnsnat forward ip saddr ${lan_cidr} udp dport 853 reject'
nft 'add rule ip dnsnat forward ip saddr ${lan_cidr} ip daddr { 1.1.1.1, 1.0.0.1, 8.8.8.8, 8.8.4.4, 9.9.9.9, 149.112.112.112, 94.140.14.14, 94.140.15.15 } tcp dport 443 reject with tcp reset'
nft 'add rule ip dnsnat forward ip saddr ${lan_cidr} ip daddr { 1.1.1.1, 1.0.0.1, 8.8.8.8, 8.8.4.4, 9.9.9.9, 149.112.112.112, 94.140.14.14, 94.140.15.15 } udp dport 443 reject'

ip rule del fwmark 1 lookup 100 2>/dev/null
ip rule add fwmark 1 lookup 100
ip route flush table 100 2>/dev/null
ip route replace local 0.0.0.0/0 dev lo table 100

sysctl -w net.ipv6.conf.all.disable_ipv6=1
sysctl -w net.ipv6.conf.default.disable_ipv6=1

if [ -s /etc/dnsmasq.servers ] && [ "\$(uci -q get dhcp.@dnsmasq[0].serversfile 2>/dev/null)" != "/etc/dnsmasq.servers" ]; then
    uci set dhcp.@dnsmasq[0].serversfile='/etc/dnsmasq.servers'
    uci commit dhcp
    /etc/init.d/dnsmasq restart
fi

exit 0
RC
        chmod 755 /etc/rc.local
    fi
    sh -n /etc/rc.local

    rt_sec=$(uci show network | sed -n "s/^network\.\([^.=]*\)\.table='100'$/\1/p" | head -n1 || true)
    if [ -z "$rt_sec" ]; then rt_sec=$(uci add network route); fi
    uci set network."$rt_sec".interface='loopback'
    uci set network."$rt_sec".type='local'
    uci set network."$rt_sec".target='0.0.0.0/0'
    uci set network."$rt_sec".table='100'

    rl_sec=$(uci show network | sed -n "s/^network\.\([^.=]*\)\.lookup='100'$/\1/p" | head -n1 || true)
    if [ -z "$rl_sec" ]; then rl_sec=$(uci add network rule); fi
    uci set network."$rl_sec".lookup='100'
    uci set network."$rl_sec".mark='1'

    if uci -q get network.wan6 >/dev/null 2>&1; then
        uci set network.wan6.disabled='1'
    fi
    uci commit network
    ifdown wan6 2>/dev/null || true

    if ! uci show firewall | grep -q "name='Allow-TPROXY-Xray'"; then
        fw_sec=$(uci add firewall rule)
        uci set firewall."$fw_sec".name='Allow-TPROXY-Xray'
        uci set firewall."$fw_sec".target='ACCEPT'
        uci set firewall."$fw_sec".src='*'
        uci set firewall."$fw_sec".mark='0x1'
        uci set firewall."$fw_sec".family='ipv4'
    fi
    uci set firewall.@defaults[0].flow_offloading='1'
    uci set firewall.@defaults[0].flow_offloading_hw='0'
    uci commit firewall
    /etc/init.d/firewall restart

    backup_once /etc/dnsmasq.servers
    [ -f /etc/dnsmasq.servers ] || : > /etc/dnsmasq.servers
    chmod 644 /etc/dnsmasq.servers
    uci set dhcp.@dnsmasq[0].rebind_protection='0'
    uci set dhcp.@dnsmasq[0].rebind_localhost='1'
    uci set dhcp.@dnsmasq[0].serversfile='/etc/dnsmasq.servers'
    cur_dns_if=$(uci -q get dhcp.@dnsmasq[0].interface || true)
    case " $cur_dns_if " in
        *" lan "*) ;;
        *) uci add_list dhcp.@dnsmasq[0].interface='lan' ;;
    esac
    cur_dns_addr=$(uci -q get dhcp.@dnsmasq[0].address || true)
    for dom in "/_dns.resolver.arpa/" "/use-application-dns.net/" "/mask.icloud.com/" "/mask-h2.icloud.com/"; do
        case " $cur_dns_addr " in
            *" $dom "*) ;;
            *) uci add_list dhcp.@dnsmasq[0].address="$dom" ;;
        esac
    done
    if uci -q get dhcp.lan >/dev/null 2>&1; then
        uci set dhcp.lan.ra='disabled'
        uci set dhcp.lan.dhcpv6='disabled'
        uci set dhcp.lan.ndp='disabled'
    fi
    uci commit dhcp
    /etc/init.d/odhcpd restart >/dev/null 2>&1 || true
    dnsmasq --test -C /dev/null --servers-file=/etc/dnsmasq.servers >/dev/null 2>&1

    cur_tz=$(uci -q get system.@system[0].timezone || true)
    if [ -z "$cur_tz" ] || [ "$cur_tz" = "UTC" ] || [ "$cur_tz" = "GMT0" ]; then
        uci set system.@system[0].zonename='Europe/Moscow'
        uci set system.@system[0].timezone='MSK-3'
        uci commit system
        /etc/init.d/system reload >/dev/null 2>&1 || true
    fi

    for line in \
        "net.netfilter.nf_conntrack_tcp_timeout_established=3600" \
        "net.netfilter.nf_conntrack_udp_timeout=30" \
        "net.netfilter.nf_conntrack_udp_timeout_stream=60" \
        "net.netfilter.nf_conntrack_generic_timeout=120"
    do
        key=${line%%=*}
        if ! grep -q "^${key}=" /etc/sysctl.conf 2>/dev/null; then
            printf '%s\n' "$line" >> /etc/sysctl.conf
        fi
    done
    sysctl -p /etc/sysctl.conf >/dev/null 2>&1 || true

    cat > /usr/bin/megafort-watchdog.sh <<'WD'
#!/bin/sh
# megafort openwrt watchdog: restarts dead xray/dnsmasq/tunnel without rebooting
pidof xray >/dev/null 2>&1 || { logger -t megafort-watchdog "restarting xray"; /etc/init.d/xray restart >/dev/null 2>&1 || true; }
pidof dnsmasq >/dev/null 2>&1 || { logger -t megafort-watchdog "restarting dnsmasq"; /etc/init.d/dnsmasq restart >/dev/null 2>&1 || true; }
if [ -x /etc/init.d/revssh ]; then
    pidof autossh >/dev/null 2>&1 || { logger -t megafort-watchdog "restarting revssh"; /etc/init.d/revssh restart >/dev/null 2>&1 || true; }
elif [ -x /etc/init.d/megafort-tunnel ]; then
    /etc/init.d/megafort-tunnel running >/dev/null 2>&1 || { logger -t megafort-watchdog "restarting megafort-tunnel"; /etc/init.d/megafort-tunnel restart >/dev/null 2>&1 || true; }
fi
WD
    chmod 755 /usr/bin/megafort-watchdog.sh
    sh -n /usr/bin/megafort-watchdog.sh

    mkdir -p /etc/crontabs
    touch /etc/crontabs/root
    if ! grep -Fq "$cron_cmd" /etc/crontabs/root; then
        printf '%s\n' "$cron_cmd" >> /etc/crontabs/root
    fi
    if ! grep -Fq '/usr/bin/megafort-watchdog.sh' /etc/crontabs/root; then
        printf '%s\n' '*/5 * * * * /usr/bin/megafort-watchdog.sh' >> /etc/crontabs/root
    fi
    /etc/init.d/cron enable
    /etc/init.d/cron restart

    sh /etc/rc.local
    /etc/init.d/dnsmasq enable
    /etc/init.d/dnsmasq restart
    /etc/init.d/xray restart || fail 'xray не запустился · изменения откачены'
    sleep 2

    pidof xray >/dev/null || fail 'xray не запустился после установки · изменения откачены'
    pidof dnsmasq >/dev/null || fail 'dnsmasq не запустился после установки · изменения откачены'
    trap - EXIT
    printf 'xray=running\ndnsmasq=running\nnft=%s/%s\noverlay=%s\n' \
        "$(nft list table ip xray | grep -c tproxy)" \
        "$(nft list table ip dnsnat | grep -c redirect)" \
        "$(df -Ph /overlay | awk 'NR==2{print $4"/"$2}')"
)

install_keenetic() (
    umask 022
    [ "$platform" = keenetic ] || fail 'install_keenetic только для Keenetic с Entware'
    [ ! -x /opt/etc/init.d/S22revssh ] || fail 'роутер уже подключён к Megafort · открой его в боте'
    need_pkgs=''
    command -v ssh >/dev/null 2>&1 || need_pkgs="$need_pkgs openssh-client"
    command -v ssh-keygen >/dev/null 2>&1 || need_pkgs="$need_pkgs openssh-keygen"
    command -v curl >/dev/null 2>&1 || need_pkgs="$need_pkgs curl"
    if [ -n "$need_pkgs" ]; then
        /opt/bin/opkg update
        # shellcheck disable=SC2086
        /opt/bin/opkg install $need_pkgs
    fi
    command -v dropbearkey >/dev/null 2>&1 || fail 'нужен Dropbear в Entware'
    [ -s /opt/etc/xray/dat/geosite_v2fly.dat ] || printf '%s\n' 'подсказка: перед финальной проверкой обнови базы XKeen командой xkeen -ug (нужен geosite_v2fly.dat)'

    mkdir -p /opt/etc/xray/configs /opt/etc/xkeen /opt/etc/init.d
    usb_init=/opt/etc/init.d/S01megafort-usb-read-size
    if [ ! -e "$usb_init" ]; then
        backup_once "$usb_init"
        cat > "$usb_init" <<'USB'
#!/bin/sh
for f in /sys/block/sd*/queue/max_sectors_kb; do
    [ -w "$f" ] && echo 64 > "$f" 2>/dev/null || true
done
USB
        chmod 755 "$usb_init"
        "$usb_init" >/dev/null 2>&1 || true
    fi

    port_lst=/opt/etc/xkeen/port_proxying.lst
    if [ ! -f "$port_lst" ]; then
        backup_once "$port_lst"
        printf '80,443' > "$port_lst"
        chmod 644 "$port_lst"
    fi

    outbounds=/opt/etc/xray/configs/04_outbounds.json
    routing=/opt/etc/xray/configs/05_routing.json
    if [ ! -s "$outbounds" ]; then
        backup_once "$outbounds"
        cat > "$outbounds" <<'OUT'
{
  "outbounds": [
    {
      "tag": "vless-reality",
      "protocol": "freedom"
    },
    {
      "tag": "direct",
      "protocol": "freedom"
    },
    {
      "tag": "block",
      "protocol": "blackhole",
      "settings": {
        "response": {
          "type": "http"
        }
      }
    }
  ]
}
OUT
        chmod 644 "$outbounds"
    fi
    if [ ! -s "$routing" ]; then
        backup_once "$routing"
        cat > "$routing" <<'ROUTE'
{
  "routing": {
    "domainStrategy": "AsIs",
    "rules": [
      {
        "outboundTag": "direct",
        "ip": [
          "geoip:private",
          "100.64.0.0/10"
        ],
        "type": "field"
      },
      {
        "outboundTag": "vless-reality",
        "domain": [
          "domain:telegram.org"
        ],
        "type": "field"
      },
      {
        "outboundTag": "vless-reality",
        "network": "tcp",
        "port": "80,443",
        "type": "field"
      },
      {
        "outboundTag": "vless-reality",
        "network": "udp",
        "port": "443",
        "type": "field"
      }
    ]
  }
}
ROUTE
        chmod 644 "$routing"
    fi
    if command -v xray >/dev/null 2>&1; then
        XRAY_LOCATION_ASSET=/opt/etc/xray/dat xray run -test -confdir /opt/etc/xray/configs || {
            restore_if_backup "$outbounds"
            restore_if_backup "$routing"
            restore_if_backup "$port_lst"
            restore_if_backup "$usb_init"
            fail 'конфигурация xkeen не прошла проверку · изменения откачены'
        }
    fi
    printf 'xkeen=prepared\nrouting_files=yes\nssh_tools=yes\n'
)

read_keys() {
    mkdir -m 700 -p "$directory"
    chmod 700 "$directory"
    keygen=$(openssh_keygen_bin) || fail 'нужен openssh-keygen (установлена только заглушка Dropbear)'
    if [ ! -f "$directory/tunnel" ] || ! grep -qs 'BEGIN OPENSSH PRIVATE KEY' "$directory/tunnel" 2>/dev/null; then
        rm -f "$directory/tunnel" "$directory/tunnel.pub"
        "$keygen" -q -t ed25519 -N '' -C megafort-tunnel -f "$directory/tunnel"
    fi
    chmod 600 "$directory/tunnel"
    grep -qs 'BEGIN OPENSSH PRIVATE KEY' "$directory/tunnel" 2>/dev/null ||
        fail 'приватный ключ туннеля создан не в формате OpenSSH'
    tunnel_pub=$("$keygen" -y -f "$directory/tunnel" | awk '$1 == "ssh-ed25519" {print $2}')
    host_pub=''
    for kind in ed25519 ecdsa rsa; do
        file="$dropbear_dir/dropbear_$kind""_host_key"
        if [ -s "$file" ]; then
            host_pub=$(dropbearkey -y -f "$file" | awk '$1 == "ssh-ed25519" || $1 == "ecdsa-sha2-nistp256" || $1 == "ssh-rsa" {print $1, $2; exit}')
            [ -z "$host_pub" ] || break
        fi
    done
    [ -n "$tunnel_pub" ] && [ -n "$host_pub" ] ||
        fail 'не удалось прочитать открытый ключ локального Dropbear'
}

prepare() {
    check_base
    read_keys
    printf 'MF1 %s %s\n' "$tunnel_pub" "$host_pub"
}

port_arg() {
    case $1 in ''|*[!0-9]*) return 1;; esac
    [ "${#1}" -le 5 ] && [ "$1" -ge 1 ] && [ "$1" -le 65535 ]
}

key_arg() {
    case $1 in ''|*[!A-Za-z0-9+/=]*) return 1;; esac
    [ "${#1}" -eq 68 ]
}

set_access() {
    mkdir -m 700 -p "$(dirname "$authorized")"
    [ ! -L "$authorized" ] || fail 'файл ключей SSH не должен быть ссылкой'
    tmp=$(mktemp "$authorized.megafort.XXXXXX")
    if [ -f "$authorized" ]; then
        awk '$NF != "megafort-managed-router"' "$authorized" > "$tmp"
    fi
    if [ "$#" -gt 0 ]; then
        printf 'no-port-forwarding,no-agent-forwarding,no-pty ssh-ed25519 %s megafort-managed-router\n' "$1" >> "$tmp"
    fi
    mv -f "$tmp" "$authorized"
}

tunnel() {
    {
        IFS= read -r host
        IFS= read -r remote_ssh
        IFS= read -r user
        IFS= read -r forward
    } < "$directory/connection"
    chmod 700 "$directory" 2>/dev/null || true
    chmod 600 "$directory/tunnel" 2>/dev/null || true
    ssh_cmd=$(openssh_bin) || ssh_cmd=ssh
    exec "$ssh_cmd" -F /dev/null -NT -i "$directory/tunnel" -p "$remote_ssh" \
        -o "UserKnownHostsFile=$directory/known_hosts" -o GlobalKnownHostsFile=/dev/null \
        -o StrictHostKeyChecking=yes -o IdentitiesOnly=yes -o BatchMode=yes \
        -o ConnectTimeout=12 -o ServerAliveInterval=20 -o ServerAliveCountMax=3 \
        -o ExitOnForwardFailure=yes \
        -R "127.0.0.1:$forward:127.0.0.1:$local_port" "$user@$host"
}

diagnose_tunnel() {
    [ -r "$directory/connection" ] || return 0
    {
        IFS= read -r d_host
        IFS= read -r d_ssh
        IFS= read -r d_user
        IFS= read -r d_fwd
    } < "$directory/connection"
    diag_out=$(mktemp /tmp/mf-diag.XXXXXX 2>/dev/null || printf '/tmp/mf-diag.log')
    ssh_cmd=$(openssh_bin) || ssh_cmd=ssh
    "$ssh_cmd" -v -F /dev/null -NT -i "$directory/tunnel" -p "$d_ssh" \
        -o "UserKnownHostsFile=$directory/known_hosts" -o GlobalKnownHostsFile=/dev/null \
        -o StrictHostKeyChecking=yes -o IdentitiesOnly=yes -o BatchMode=yes \
        -o ConnectTimeout=6 -o ExitOnForwardFailure=yes \
        -R "127.0.0.1:$d_fwd:127.0.0.1:$local_port" "$d_user@$d_host" >"$diag_out" 2>&1 &
    dpid=$!
    i=0
    while [ "$i" -lt 8 ] && kill -0 "$dpid" 2>/dev/null; do
        sleep 1
        i=$((i + 1))
    done
    kill "$dpid" 2>/dev/null || true
    wait "$dpid" 2>/dev/null || true
    printf '\n--- диагностика туннеля ---\n' >&2
    tail -n 15 "$diag_out" >&2 || true
    printf '---------------------------\n' >&2
    rm -f "$diag_out"
}

install_service() {
    if [ "$platform" = openwrt ]; then
        cat > "$service" <<'SERVICE'
#!/bin/sh /etc/rc.common
START=95
USE_PROCD=1
start_service() {
    procd_open_instance
    procd_set_param command /bin/sh /etc/megafort-router/setup.sh tunnel
    procd_set_param respawn 3600 10 0
    procd_set_param stderr 1
    procd_close_instance
}
SERVICE
        chmod 755 "$service"
        "$service" enable
        "$service" restart
    else
        cat > "$service" <<'SERVICE'
#!/bin/sh
directory=/opt/etc/megafort-router
pidfile=$directory/supervisor.pid
case "${1:-start}" in
    start)
        if [ -s "$pidfile" ] && kill -0 "$(cat "$pidfile")" 2>/dev/null; then exit 0; fi
        if [ -f "$directory/tunnel.log" ]; then
            tail -n 200 "$directory/tunnel.log" > "$directory/tunnel.log.tmp" 2>/dev/null && mv -f "$directory/tunnel.log.tmp" "$directory/tunnel.log" || true
        fi
        /bin/sh "$directory/setup.sh" supervise </dev/null >>"$directory/tunnel.log" 2>&1 &
        printf '%s\n' "$!" > "$pidfile"
        ;;
    stop)
        if [ -s "$pidfile" ]; then
            pid=$(cat "$pidfile")
            kill "$pid" 2>/dev/null || true
            i=0
            while [ "$i" -lt 6 ] && kill -0 "$pid" 2>/dev/null; do
                sleep 1
                i=$((i + 1))
            done
            mv -f "$pidfile" "$directory/supervisor.stopped"
        fi
        ;;
    restart) "$0" stop; "$0" start ;;
esac
SERVICE
        chmod 755 "$service"
        "$service" restart
    fi
}

connect() {
    [ "$#" -eq 6 ] || fail 'вставь команду подключения целиком'
    check_base
    case $1 in ''|-*|*[!a-zA-Z0-9.-]*) fail 'неверный адрес';; esac
    port_arg "$2" && port_arg "$4" || fail 'неверный порт'
    case $3 in
        megafort-|*[!a-z0-9-]*) fail 'неверный SSH-пользователь';;
        megafort-*) ;;
        *) fail 'неверный SSH-пользователь';;
    esac
    key_arg "$5" && key_arg "$6" || fail 'неверный формат открытых ключей'
    [ -f "$directory/tunnel" ] || fail 'сначала создай запрос на этом роутере'
    set_access "$6"
    printf '%s\n' "$1" "$2" "$3" "$4" > "$directory/connection"
    printf '[%s]:%s ssh-ed25519 %s\n' "$1" "$2" "$5" > "$directory/known_hosts"
    save_self "$directory/setup.sh"
    install_service
}

kv_get() {
    printf '%s\n' "$1" | sed -n "s/^$2=//p" | head -n1
}

prompt_wifi_openwrt() {
    [ "$platform" = openwrt ] || return 0
    [ -t 0 ] || return 0
    uci show wireless 2>/dev/null | grep -q '=wifi-iface' || return 0

    cur_ssids=''
    for iface in $(uci show wireless 2>/dev/null | sed -n "s/^wireless\.\([^.=]*\)=wifi-iface$/\1/p"); do
        mode=$(uci -q get wireless."$iface".mode || true)
        if [ -z "$mode" ] || [ "$mode" = "ap" ]; then
            s=$(uci -q get wireless."$iface".ssid || true)
            if [ -n "$s" ]; then
                case ",$cur_ssids," in
                    *",$s,"*) ;;
                    *) cur_ssids="${cur_ssids:+$cur_ssids, }$s" ;;
                esac
            fi
        fi
    done
    [ -n "$cur_ssids" ] && printf '\nтекущий Wi-Fi: %s\n' "$cur_ssids"
    read_tty yn "переименовать Wi-Fi и задать пароль (одно имя для 2.4 и 5 ГГц)? [y/N]: "
    case ${yn:-n} in
        y|Y|yes|YES|д|Д|да|ДА) ;;
        *) return 0 ;;
    esac

    while :; do
        read_tty w_ssid "новое имя сети Wi-Fi (1-32 символа, пусто чтобы пропустить): "
        [ -n "$w_ssid" ] || return 0
        if [ "${#w_ssid}" -le 32 ]; then
            break
        fi
        printf 'имя сети слишком длинное (максимум 32 символа)\n' >&2
    done

    while :; do
        read_tty w_key "пароль Wi-Fi (от 8 до 63 символов): "
        if [ "${#w_key}" -ge 8 ] && [ "${#w_key}" -le 63 ]; then
            break
        fi
        printf 'пароль должен быть от 8 до 63 символов\n' >&2
    done

    WIFI_NEW_SSID=$w_ssid
    WIFI_NEW_KEY=$w_key
    printf 'ок, Wi-Fi «%s» применится в самом конце после завершения настройки (сейчас связь не прервётся · к роутеру можно подключаться как по Wi-Fi, так и по кабелю/патчкорду)\n' "$WIFI_NEW_SSID"
}

apply_wifi_openwrt() {
    [ "$platform" = openwrt ] || return 0
    [ -n "$WIFI_NEW_SSID" ] && [ -n "$WIFI_NEW_KEY" ] || return 0

    for dev in $(uci show wireless 2>/dev/null | sed -n "s/^wireless\.\([^.=]*\)=wifi-device$/\1/p"); do
        uci set wireless."$dev".disabled='0'
    done
    for iface in $(uci show wireless 2>/dev/null | sed -n "s/^wireless\.\([^.=]*\)=wifi-iface$/\1/p"); do
        mode=$(uci -q get wireless."$iface".mode || true)
        if [ -z "$mode" ] || [ "$mode" = "ap" ]; then
            uci set wireless."$iface".ssid="$WIFI_NEW_SSID"
            uci set wireless."$iface".encryption='psk2'
            uci set wireless."$iface".key="$WIFI_NEW_KEY"
            uci set wireless."$iface".disabled='0'
        fi
    done
    uci commit wireless
    printf '\n📶 обновляю Wi-Fi на «%s» (2.4 и 5 ГГц) через 3 сек · если сидишь по Wi-Fi, переподключи устройства к новой сети с заданным паролем (по кабелю/патчкорду связь сохранится)\n' "$WIFI_NEW_SSID"
    (sleep 3; wifi reload) </dev/null >/dev/null 2>&1 &
}

enroll() {
    raw_token=${1:-}
    token=$(printf '%s' "$raw_token" | tr '[:lower:]' '[:upper:]' | tr -cd 'A-Z0-9-')
    [ -n "$token" ] || fail 'укажи код подключения из бота Telegram'

    model=$(read_model)
    step '1/5' "обнаружен $platform ($model)"

    if [ "$platform" = openwrt ]; then
        [ ! -x /etc/init.d/revssh ] || fail 'роутер уже подключён к Megafort · открой его в боте'
        conflicts=$(detect_conflicts)
        [ "$conflicts" = "none" ] || fail "обнаружены конфликтующие сервисы ($conflicts) · останови и удали их перед установкой Megafort, иначе маршрутизация сломается"
        prompt_wifi_openwrt
    else
        [ ! -x /opt/etc/init.d/S22revssh ] || fail 'роутер уже подключён к Megafort · открой его в боте'
    fi

    kill_rollback_timer
    armed_rollback=0
    if is_base_configured; then
        step '2/5' 'Xray уже настроен, проверяю утилиты...'
        ensure_tools
    else
        step '2/5' 'устанавливаю Xray и настраиваю роутер (1-2 мин)...'
        if [ "$platform" = openwrt ]; then
            arm_rollback_timer
            armed_rollback=1
            install_openwrt
        else
            install_keenetic
        fi
    fi

    step '3/5' 'регистрирую роутер в Megafort...'
    check_base
    read_keys
    claim_body=$(printf '{"token":"%s","firmware":"%s","model":"%s","tunnel_key":"ssh-ed25519 %s","host_key":"%s"}' \
        "$token" "$platform" "$model" "$tunnel_pub" "$host_pub")
    claim_resp=$(curl -sS --max-time 25 \
        -H 'Content-Type: application/json' \
        -H 'Accept: text/plain' \
        -d "$claim_body" \
        "$API_BASE/v1/enrollment/claim") || fail 'не удалось связаться с сервером Megafort · проверь интернет на роутере'

    if [ "$(kv_get "$claim_resp" ok)" != "1" ]; then
        err_msg=$(kv_get "$claim_resp" message)
        err_code=$(kv_get "$claim_resp" error)
        fail "${err_msg:-ошибка регистрации (${err_code:-unknown})}"
    fi

    r_host=$(kv_get "$claim_resp" host)
    r_ssh_port=$(kv_get "$claim_resp" ssh_port)
    r_user=$(kv_get "$claim_resp" user)
    r_port=$(kv_get "$claim_resp" port)
    r_host_key=$(kv_get "$claim_resp" host_key)
    r_mgmt_key=$(kv_get "$claim_resp" management_key)

    step '4/5' 'поднимаю защищённый туннель...'
    connect "$r_host" "$r_ssh_port" "$r_user" "$r_port" "$r_host_key" "$r_mgmt_key"

    step '5/5' 'проверяю связь и загружаю серверы (до 1 мин)...'
    sleep 4
    complete_body=$(printf '{"token":"%s"}' "$token")
    attempt=1
    done_name=''
    last_err=''
    while [ "$attempt" -le 8 ]; do
        comp_resp=$(curl -sS --max-time 120 \
            -H 'Content-Type: application/json' \
            -H 'Accept: text/plain' \
            -d "$complete_body" \
            "$API_BASE/v1/enrollment/complete" 2>/dev/null || true)
        if [ "$(kv_get "$comp_resp" ok)" = "1" ]; then
            done_name=$(kv_get "$comp_resp" name)
            break
        fi
        err_code=$(kv_get "$comp_resp" error)
        err_msg=$(kv_get "$comp_resp" message)
        last_err="${err_msg:-$err_code}"
        case "$err_code" in
            pairing_offline|pairing_busy|'')
                sleep 5
                attempt=$((attempt + 1))
                ;;
            *)
                fail "${err_msg:-ошибка настройки ($err_code)}"
                ;;
        esac
    done

    if [ -z "$done_name" ]; then
        diagnose_tunnel
        fail "${last_err:-роутер не успел выйти на связь · попробуй запустить команду ещё раз или напиши в поддержку}"
    fi

    disarm_rollback_timer
    apply_wifi_openwrt

    printf '\n✅ готово! роутер «%s» подключён к Megafort\n' "$done_name"
    printf 'открой «🏠 мои роутеры» в Telegram или кабинете и проверь сайты с устройства, подключённого к роутеру по Wi-Fi или кабелю (патчкорду)\n'
}

uninstall_router() {
    restore_flag=${1:-}
    if [ -x "$service" ]; then "$service" stop || true; fi
    if [ "$platform" = openwrt ] && [ -x "$service" ]; then "$service" disable || true; fi
    rm -f "$service" "$directory/tunnel.disabled"
    if [ "$platform" = openwrt ]; then
        rm -f /usr/bin/megafort-watchdog.sh
        if [ -f /etc/crontabs/root ]; then
            grep -Ev 'megafort-watchdog\.sh|xray-core' /etc/crontabs/root > /etc/crontabs/root.tmp 2>/dev/null || true
            mv -f /etc/crontabs/root.tmp /etc/crontabs/root
            /etc/init.d/cron restart >/dev/null 2>&1 || true
        fi
    fi
    if [ -f "$authorized" ]; then set_access; fi
    rm -rf "$directory"
    if [ "$restore_flag" = "--restore" ]; then
        if [ "$platform" = openwrt ]; then
            rollback_openwrt
        else
            restore_if_backup /opt/etc/xray/configs/04_outbounds.json
            restore_if_backup /opt/etc/xray/configs/05_routing.json
            restore_if_backup /opt/etc/xkeen/port_proxying.lst
            restore_if_backup /opt/etc/init.d/S01megafort-usb-read-size
        fi
        printf '%s\n' 'туннель и файлы Megafort удалены · прежние конфиги восстановлены'
    else
        printf '%s\n' 'туннель и служебные файлы Megafort удалены'
    fi
}

cmd=${1:-}
if ! is_router_env; then
    case "$cmd" in
        [A-Za-z0-9][A-Za-z0-9][A-Za-z0-9][A-Za-z0-9][A-Za-z0-9]-[A-Za-z0-9][A-Za-z0-9][A-Za-z0-9][A-Za-z0-9][A-Za-z0-9])
            run_from_pc "$cmd"
            exit $?
            ;;
        enroll)
            shift
            run_from_pc "${1:-}"
            exit $?
            ;;
    esac
fi
detect_platform

case "$cmd" in
    enroll) shift; enroll "${1:-}" ;;
    preflight) preflight ;;
    install)
        if [ "$platform" = openwrt ]; then
            install_openwrt
        else
            install_keenetic
        fi
        printf '%s\n' 'установка завершена'
        ;;
    prepare) prepare ;;
    connect)
        shift
        connect "$@"
        printf '%s\n' 'туннель запускается · вернись в Telegram и нажми «проверить подключение»'
        ;;
    tunnel) tunnel ;;
    supervise)
        trap '' HUP
        child=''
        trap '[ -z "$child" ] || kill "$child" 2>/dev/null; exit 0' INT TERM
        while :; do
            /bin/sh "$0" tunnel &
            child=$!
            wait "$child" || true
            child=''
            sleep 10 &
            child=$!
            wait "$child" || true
            child=''
        done
        ;;
    disconnect)
        if [ -x "$service" ]; then "$service" stop; fi
        if [ "$platform" = openwrt ] && [ -x "$service" ]; then "$service" disable; fi
        if [ -x "$service" ]; then mv -f "$service" "$directory/tunnel.disabled"; fi
        if [ -f "$authorized" ]; then set_access; fi
        printf '%s\n' 'туннель отключён, настройки VPN на роутере сохранены'
        ;;
    uninstall) shift; uninstall_router "${1:-}" ;;
    rollback-auto)
        if [ "$platform" = openwrt ] && [ ! -f "$ENROLL_OK_MARKER" ]; then
            uninstall_router --restore >/dev/null 2>&1 || true
        fi
        ;;
    [A-Za-z0-9][A-Za-z0-9][A-Za-z0-9][A-Za-z0-9][A-Za-z0-9]-[A-Za-z0-9][A-Za-z0-9][A-Za-z0-9][A-Za-z0-9][A-Za-z0-9])
        enroll "$cmd"
        ;;
    *)
        fail 'используй код из бота (sh /tmp/mf.sh XXXXX-XXXXX) или preflight, install, prepare, connect, disconnect, uninstall'
        ;;
esac
