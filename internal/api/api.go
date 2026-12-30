package api

import (
	"time"

	"router-toggle/internal/nodes"
)

const (
	Version       = "1"
	VersionHeader = "X-Client-Version"
)

// закрытый список операций
const (
	OpUDPProxy = "udp_proxy"
	OpVPN      = "vpn" // до перезагрузки роутера
)

type StatusRequest struct {
	Code     string `json:"code,omitempty"`
	RouterID int    `json:"router_id,omitempty"`
}

type ApplyRequest struct {
	Code     string `json:"code,omitempty"`
	RouterID int    `json:"router_id,omitempty"`
	Op       string `json:"op"`
	Value    bool   `json:"value"`
}

type AddRouterRequest struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
	Firmware    string `json:"firmware"`
	TunnelPort  int    `json:"tunnel_port"`
	SSHUser     string `json:"ssh_user"`
	AuthType    string `json:"auth_type"`
	AuthSecret  string `json:"auth_secret"`
}

type RouterCodeResponse struct {
	AccessCode string `json:"access_code"`
}

type RenameRequest struct {
	Code        string `json:"code"`
	RouterID    int    `json:"router_id"`
	DisplayName string `json:"display_name"`
}

type AddRouterResponse struct {
	Router     RouterInfo `json:"router"`
	AccessCode string     `json:"access_code"`
}

type DomainEntry struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
}

type DomainsResponse struct {
	Router  RouterInfo    `json:"router"`
	Entries []DomainEntry `json:"entries"`
}

type DomainSearchRequest struct {
	Code     string   `json:"code,omitempty"`
	RouterID int      `json:"router_id,omitempty"`
	Query    string   `json:"query"`
	Label    string   `json:"label,omitempty"`
	Domains  []string `json:"domains,omitempty"`
}

type DomainMatch struct {
	Name string `json:"name"`
	Size int    `json:"size"`
}

type DomainSearchResponse struct {
	Matches    []DomainMatch `json:"matches"`
	Domain     string        `json:"domain,omitempty"` // запрос похож на домен
	ExactLabel bool          `json:"exact_label,omitempty"`
}

type DomainChangeRequest struct {
	Code     string   `json:"code,omitempty"`
	RouterID int      `json:"router_id,omitempty"`
	Kind     string   `json:"kind"`
	Name     string   `json:"name"`
	Names    []string `json:"names,omitempty"`
}

type ResourceRoutesRequest struct {
	ActionRequest
	Resource string  `json:"resource,omitempty"`
	Host     *string `json:"host,omitempty"` // отсутствует при чтении, "" при сбросе
}

type ResourceHost struct {
	Host string `json:"host"`
	Name string `json:"name"`
}

type ResourceBinding struct {
	Resource string `json:"resource"`
	Host     string `json:"host"`
	Status   string `json:"status"`
}

type ResourceRoutesResponse struct {
	Hosts    []ResourceHost         `json:"hosts"`
	Bindings []ResourceBinding      `json:"bindings"`
	Presets  []nodes.ResourcePreset `json:"presets"`
	Status   string                 `json:"status,omitempty"`
}

type ActionRequest struct {
	Code     string `json:"code,omitempty"`
	RouterID int    `json:"router_id,omitempty"`
}

// ok, fail, off или skip
type Check struct {
	Name  string `json:"name"`
	State string `json:"state"`
	Hint  string `json:"hint,omitempty"`
}

type HealthResponse struct {
	Router RouterInfo `json:"router"`
	Checks []Check    `json:"checks"`
}

type RouterInfo struct {
	ID           int    `json:"id"`
	Name         string `json:"name"`
	Firmware     string `json:"firmware"`
	DisplayName  string `json:"display_name,omitempty"` // только админу
	TunnelPort   int    `json:"tunnel_port,omitempty"`  // только админу
	SelfEnrolled bool   `json:"self_enrolled,omitempty"`

	Owner     string  `json:"owner,omitempty"`
	Access    []int64 `json:"access,omitempty"`
	SubHash   string  `json:"sub_hash,omitempty"` // сверка без самой ссылки
	Primary   string  `json:"primary,omitempty"`
	Preferred string  `json:"preferred,omitempty"`
}

type DeleteRouterRequest struct {
	Code      string `json:"code"`
	RouterID  int    `json:"router_id,omitempty"`
	Port      int    `json:"port,omitempty"`
	Owner     string `json:"owner,omitempty"`
	Uninstall bool   `json:"uninstall,omitempty"`
}

type DeleteRouterResponse struct {
	OK          bool   `json:"ok"`
	RouterID    int    `json:"router_id"`
	RevokedPort int    `json:"revoked_port"`
	Uninstalled bool   `json:"uninstalled"`
	Warning     string `json:"warning,omitempty"`
	ManualCmd   string `json:"manual_cmd,omitempty"`
}

// пустая primary возвращает выбор по замеру, иначе нода становится приоритетной
type PrimaryRequest struct {
	Code     string `json:"code"`
	RouterID int    `json:"router_id"`
	Primary  string `json:"primary"`
}

type OwnerRequest struct {
	Code     string  `json:"code"`
	RouterID int     `json:"router_id"`
	Owner    string  `json:"owner"`
	Access   []int64 `json:"access"`
}

type OpState struct {
	Op     string    `json:"op"`
	Value  bool      `json:"value"`
	ReadAt time.Time `json:"read_at"`
	Stale  bool      `json:"stale"`
}

type StateResponse struct {
	Router RouterInfo `json:"router"`
	Ops    []OpState  `json:"ops"`
}

type LogRequest struct {
	Code  string `json:"code"`
	Limit int    `json:"limit,omitempty"`
}

type LogEntry struct {
	TS       string `json:"ts"`
	RouterID int    `json:"router_id"`
	Actor    string `json:"actor"`
	Op       string `json:"op"`
	Value    bool   `json:"value"`
	Result   string `json:"result"`
	Detail   string `json:"detail,omitempty"`
}

type LogResponse struct {
	Entries []LogEntry `json:"entries"`
}

type RoutersResponse struct {
	Routers []RouterInfo `json:"routers"`
}

// эталоны маршрутизации
type TemplateInfo struct {
	Name      string    `json:"name"`
	Firmware  string    `json:"firmware"`
	Size      int       `json:"size"`
	Lines     int       `json:"lines"`
	UpdatedAt time.Time `json:"updated_at"`
}

type TemplatesResponse struct {
	Templates []TemplateInfo `json:"templates"`
	Manifest  *TemplateInfo  `json:"manifest,omitempty"`
	Summary   string         `json:"summary,omitempty"`
}

type ManifestResponse struct {
	Name      string    `json:"name"`
	Content   string    `json:"content"`
	UpdatedAt time.Time `json:"updated_at"`
}

type TemplateUploadRequest struct {
	Code    string `json:"code"`
	Name    string `json:"name"`
	Content string `json:"content"`
}

type TemplateApplyRequest struct {
	Code     string `json:"code"`
	RouterID int    `json:"router_id,omitempty"`
	DryRun   bool   `json:"dry_run"`
}

// same, changes, applied, offline, busy, no_template или error
type TemplateResult struct {
	Router  RouterInfo `json:"router"`
	Status  string     `json:"status"`
	Added   int        `json:"added,omitempty"`
	Removed int        `json:"removed,omitempty"`
	Message string     `json:"message,omitempty"`
}

type TemplateApplyResponse struct {
	Results []TemplateResult `json:"results,omitempty"`
	Started bool             `json:"started,omitempty"`
}

// подписка роутера
type SubRequest struct {
	Code     string `json:"code"`
	RouterID int    `json:"router_id"`
	URL      string `json:"url"`
}

type SyncRequest struct {
	Code     string `json:"code"`
	RouterID int    `json:"router_id,omitempty"`
	DryRun   bool   `json:"dry_run"`
	Measure  bool   `json:"measure,omitempty"`
}

// same, changes, applied, offline, busy, no_sub, sub_error или error
type SyncResult struct {
	Router  RouterInfo `json:"router"`
	Status  string     `json:"status"`
	Sub     string     `json:"sub,omitempty"`
	Nodes   []string   `json:"nodes,omitempty"`
	Added   []string   `json:"added,omitempty"`
	Removed []string   `json:"removed,omitempty"`
	First   bool       `json:"first,omitempty"`
	Message string     `json:"message,omitempty"`

	Primary   string             `json:"primary,omitempty"`
	Preferred string             `json:"preferred,omitempty"`
	Tags      []string           `json:"tags,omitempty"` // в том же порядке, что nodes
	Switched   bool               `json:"switched,omitempty"`
	Speeds     map[string]float64 `json:"speeds,omitempty"`
	MeasuredAt time.Time          `json:"measured_at,omitempty"`
}

type SyncResponse struct {
	Results []SyncResult `json:"results,omitempty"`
	Started bool         `json:"started,omitempty"`
}

type ErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

const (
	// коды ошибок
	ErrBadCode         = "E-01"
	ErrTooManyAttempts = "E-02"
	ErrClientOutdated  = "E-03"
	ErrRouterOffline   = "E-10"
	ErrUnknownFormat   = "E-11"
	ErrApplyRolledBack = "E-12"
	ErrRollbackFailed  = "E-13"
	ErrRouterBusy      = "E-14"
	ErrRebootCooldown  = "E-15"
	ErrServiceFailed   = "E-16"
	ErrRouterExists    = "E-17"
	ErrRouterRefused   = "E-18"
	ErrCategoryTooBig  = "E-19"
	ErrDomainExists    = "E-21"
	ErrDomainInvalid   = "E-22"
	ErrTemplateInvalid = "E-23"
	ErrSubInvalid      = "E-24"
	ErrResourceHost    = "E-25"
	ErrInternal        = "E-20"
)

var messages = map[string]string{
	ErrBadCode:         "Код не подошёл. Проверьте, что ввели его целиком.",
	ErrTooManyAttempts: "Слишком много попыток, подождите минуту.",
	ErrClientOutdated:  "Версия приложения устарела, скачайте новую.",
	ErrRouterOffline:   "Роутер не отвечает. Проверьте, что он включён и подключён к интернету.",
	ErrUnknownFormat:   "Конфигурация роутера отличается от ожидаемой, ничего не изменено.",
	ErrApplyRolledBack: "Не получилось применить настройку. Всё вернул как было. Администратор уведомлён.",
	ErrRollbackFailed:  "Роутер в неопределённом состоянии. Администратор уже уведомлён, свяжитесь с ним.",
	ErrRouterBusy:      "Роутер сейчас занят, попробуйте через минуту.",
	ErrRebootCooldown:  "Роутер недавно перезагружался, подождите несколько минут.",
	ErrServiceFailed:   "Не удалось переключить VPN. Администратор уведомлён.",
	ErrRouterExists:    "Роутер с таким портом туннеля уже заведён.",
	ErrRouterRefused:   "Не удалось подключиться к роутеру: проверьте порт, пользователя и пароль.",
	ErrCategoryTooBig:  "Слишком большая категория для этого роутера, обратитесь к администратору.",
	ErrDomainExists:    "Этот ресурс уже проксируется.",
	ErrDomainInvalid:   "Не нашёл такой ресурс и не похоже на адрес сайта.",
	ErrTemplateInvalid: "Эталон не прошёл проверку.",
	ErrSubInvalid:      "Подписка не подошла.",
	ErrResourceHost:    "Этот сервер сейчас недоступен в подписке роутера.",
	ErrInternal:        "Внутренняя ошибка. Администратор уведомлён.",
}

func Message(code string) string {
	if m, ok := messages[code]; ok {
		return m
	}
	return messages[ErrInternal]
}

func NewError(code string) ErrorResponse {
	return ErrorResponse{Code: code, Message: Message(code)}
}
