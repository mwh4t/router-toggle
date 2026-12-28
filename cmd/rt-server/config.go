package main

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"router-toggle/internal/auth"
	"router-toggle/internal/router"
)

// файл с правами 600 вне репозитория
type Config struct {
	Listen      string `json:"listen"`
	DBPath      string `json:"db_path"`
	ServerKey   string `json:"server_key"` // hex
	AdminCode   string `json:"admin_code"`
	GeositePath string `json:"geosite_path"`

	TemplatesDir    string                    `json:"templates_dir"`     // эталоны маршрутизации
	ManifestPath    string                    `json:"manifest_path"`     // манифест маршрутизации
	DNSSyncBin      string                    `json:"dns_sync_bin"`      // сборщик эталонов из манифеста
	HostsMark       string                    `json:"hosts_mark"`        // хосты панели для роутеров
	RouterHosts     []string                  `json:"router_hosts"`      // обычные ноды без метки
	ResourceHosts   []string                  `json:"resource_hosts"`    // дополнительные хосты только для привязок
	ManualOnlyHosts []string                  `json:"manual_only_hosts"` // исключены из автоматического выбора
	NodeWeights     map[string]float64        `json:"node_weights,omitempty"`
	RouterEndpoints map[string]RouterEndpoint `json:"router_endpoints"`
	Enrollment      *enrollmentConfig         `json:"enrollment,omitempty"`

	TelegramToken  string `json:"telegram_token"`
	TelegramChatID string `json:"telegram_chat_id"`
	TelegramThread string `json:"telegram_thread_id"`
	BackupThread   string `json:"backup_thread_id"` // для rt-backup
}

// RouterEndpoint replaces the dial address while retaining the subscription's
// node tag and REALITY server name.
type RouterEndpoint struct {
	Host      string `json:"host"`
	Port      int    `json:"port"`
	RouterIDs []int  `json:"router_ids,omitempty"`
}

func LoadConfig(path string) (*Config, []byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, nil, fmt.Errorf("конфигурация %s: %w", path, err)
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8080"
	}
	if c.GeositePath == "" {
		c.GeositePath = "/etc/router-toggle/dlc.dat"
	}
	if c.TemplatesDir == "" {
		c.TemplatesDir = "/etc/router-toggle/templates"
	}
	if c.ManifestPath == "" {
		c.ManifestPath = "/etc/router-toggle/router-dns-manifest.json"
	}
	if c.DNSSyncBin == "" {
		c.DNSSyncBin = "/usr/local/bin/rt-dns-sync"
	}
	if c.HostsMark == "" {
		c.HostsMark = "· Роутер"
	}
	if c.DBPath == "" {
		c.DBPath = "/etc/router-toggle/router-toggle.db"
	}
	for _, field := range []struct {
		name  string
		hosts []string
	}{
		{"router_hosts", c.RouterHosts},
		{"resource_hosts", c.ResourceHosts},
		{"manual_only_hosts", c.ManualOnlyHosts},
	} {
		for i, host := range field.hosts {
			host = strings.ToLower(strings.TrimSpace(host))
			if !router.ValidDomain(host) {
				return nil, nil, fmt.Errorf("%s: некорректный адрес %q", field.name, host)
			}
			field.hosts[i] = host
		}
	}
	for host, w := range c.NodeWeights {
		if host != strings.ToLower(host) || !router.ValidDomain(host) || w <= 0 || w > 10 {
			return nil, nil, fmt.Errorf("node_weights: некорректный вес для %q", host)
		}
	}
	for source, endpoint := range c.RouterEndpoints {
		if source != strings.ToLower(source) || !router.ValidDomain(source) || !router.ValidDomain(endpoint.Host) ||
			endpoint.Port < 1 || endpoint.Port > 65535 {
			return nil, nil, fmt.Errorf("router_endpoints: некорректный адрес или порт для %q", source)
		}
		for _, routerID := range endpoint.RouterIDs {
			if routerID < 1 {
				return nil, nil, fmt.Errorf("router_endpoints: некорректный ID роутера для %q", source)
			}
		}
	}
	key, err := hex.DecodeString(c.ServerKey)
	if err != nil || len(key) < 32 {
		return nil, nil, fmt.Errorf("server_key: нужен hex из 32 байт, сгенерировать: openssl rand -hex 32")
	}
	if n := len(auth.Normalize(c.AdminCode)); n < 16 {
		return nil, nil, fmt.Errorf("admin_code слишком слабый: значимых символов %d, нужно от 16 (A-Z без I и O, цифры 2-9)", n)
	}
	return &c, key, nil
}

// по одному замку на роутер
type routerLocks struct {
	mu    sync.Mutex
	locks map[int]chan struct{}
}

const lockWait = 30 * time.Second

func newRouterLocks() *routerLocks {
	return &routerLocks{locks: map[int]chan struct{}{}}
}

func (l *routerLocks) acquire(routerID int) bool {
	l.mu.Lock()
	ch, ok := l.locks[routerID]
	if !ok {
		ch = make(chan struct{}, 1)
		l.locks[routerID] = ch
	}
	l.mu.Unlock()

	select {
	case ch <- struct{}{}:
		return true
	case <-time.After(lockWait):
		return false
	}
}

func (l *routerLocks) release(routerID int) {
	l.mu.Lock()
	ch := l.locks[routerID]
	l.mu.Unlock()
	if ch != nil {
		select {
		case <-ch:
		default:
		}
	}
}

type cooldown struct {
	mu    sync.Mutex
	every time.Duration
	last  map[int]time.Time
}

func newCooldown(every time.Duration) *cooldown {
	return &cooldown{every: every, last: map[int]time.Time{}}
}

func (c *cooldown) allow(routerID int) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.last[routerID]
	return !ok || time.Since(at) >= c.every
}

func (c *cooldown) mark(routerID int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last[routerID] = time.Now()
}
