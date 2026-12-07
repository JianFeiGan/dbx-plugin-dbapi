package dbapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Kind 是 DBAPI 客户端错误的分类，RPC 层据此保留可读的错误前缀。
type Kind string

const (
	KindInvalidConfig Kind = "invalid_config"
	KindAuth          Kind = "auth"
	KindForbidden     Kind = "forbidden"
	KindNotFound      Kind = "not_found"
	KindAPI           Kind = "api"
	KindNetwork       Kind = "network"
)

// APIError 携带 DBAPI 返回的状态码与错误描述。
type APIError struct {
	Kind    Kind
	Message string
	Status  int
}

func (e *APIError) Error() string { return e.Message }

func IsKind(err error, kind Kind) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.Kind == kind
}

// redactTransportError 去掉传输错误里的 URL 查询串（/token/generate 的 secret 在 query 中），
// 避免凭证随错误信息进入 MCP 响应或日志。
func redactTransportError(err error) string {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		target := urlErr.URL
		if parsed, parseErr := url.Parse(target); parseErr == nil {
			parsed.RawQuery = ""
			parsed.Fragment = ""
			target = parsed.String()
		}
		return fmt.Sprintf("%s %s: %v", urlErr.Op, target, urlErr.Err)
	}
	return err.Error()
}

func apiError(kind Kind, format string, args ...any) *APIError {
	return &APIError{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// Config 是连接 DBAPI 管理台的全部参数。
type Config struct {
	BaseURL            string
	Username           string
	Password           string
	Timeout            time.Duration
	InsecureSkipVerify bool
}

// Client 是 DBAPI 管理台客户端：会话 token 缓存在内存，401 或空响应自动重登一次。
type Client struct {
	cfg      Config
	http     *http.Client
	base     string // 形如 https://dbapi.example.com
	mu       sync.Mutex
	token    string
	loginMu  sync.Mutex
	username string
}

const maxBodyBytes = 32 << 20

func NewClient(cfg Config) (*Client, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		return nil, apiError(KindInvalidConfig, "base_url is required")
	}
	parsed, err := url.Parse(base)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, apiError(KindInvalidConfig, "base_url must be an absolute http(s) URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, apiError(KindInvalidConfig, "base_url must use http or https")
	}
	cfg.Username = strings.TrimSpace(cfg.Username)
	if cfg.Username == "" {
		return nil, apiError(KindInvalidConfig, "缺少用户名：DBAPI 管理台账号")
	}
	if cfg.Password == "" {
		return nil, apiError(KindInvalidConfig, "缺少密码：DBAPI 管理台账号")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: cfg.InsecureSkipVerify} //nolint:gosec // 连接配置显式允许内网自签证书
	return &Client{
		cfg:  cfg,
		base: base,
		http: &http.Client{Transport: transport, Timeout: cfg.Timeout},
	}, nil
}

func (c *Client) BaseURL() string { return c.base }

// CloseIdleConnections 释放连接池；连接断开或重建时调用。
func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

// ---------- 登录与会话 ----------

// loginState 是 /user/login 的响应：success 时 msg 即管理台 token。
type loginState struct {
	Success bool   `json:"success"`
	Msg     string `json:"msg"`
	State   any    `json:"state"`
}

func (c *Client) login(ctx context.Context) error {
	form := url.Values{}
	form.Set("username", c.cfg.Username)
	form.Set("password", c.cfg.Password)
	data, status, err := c.send(ctx, http.MethodPost, c.base+"/user/login", form.Encode(), "")
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return apiError(KindAuth, "DBAPI 登录失败（HTTP %d）：%s", status, responseDetail(data))
	}
	var state loginState
	if err := json.Unmarshal(data, &state); err != nil {
		return apiError(KindAuth, "DBAPI 登录响应无法解析（HTTP %d）", status)
	}
	if !state.Success {
		return apiError(KindAuth, "DBAPI 登录失败：%s", firstNonEmpty(state.Msg, detailText(state.State)))
	}
	c.mu.Lock()
	c.token = state.Msg
	c.mu.Unlock()
	return nil
}

// EnsureSession 保证内存中已有管理台 token。
func (c *Client) EnsureSession(ctx context.Context) error {
	c.mu.Lock()
	token := c.token
	c.mu.Unlock()
	if token != "" {
		return nil
	}
	c.loginMu.Lock()
	defer c.loginMu.Unlock()
	c.mu.Lock()
	token = c.token
	c.mu.Unlock()
	if token != "" {
		return nil
	}
	return c.login(ctx)
}

func (c *Client) currentToken() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

// sessionExpired 清空缓存 token；下一次请求触发重登。
func (c *Client) sessionExpired() {
	c.mu.Lock()
	c.token = ""
	c.mu.Unlock()
}

// request 执行一次带会话的管理台请求并按 JSON 解码。
func (c *Client) request(ctx context.Context, path string, form url.Values, out any) error {
	data, err := c.requestRaw(ctx, path, form)
	if err != nil {
		return err
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return apiError(KindAPI, "DBAPI 响应无法解析：%v", err)
		}
	}
	return nil
}

// requestRaw 执行一次带会话的管理台请求；会话失效（401、200+空 body、鉴权文案）时重登一次并重试。
func (c *Client) requestRaw(ctx context.Context, path string, form url.Values) ([]byte, error) {
	if err := c.EnsureSession(ctx); err != nil {
		return nil, err
	}
	target := c.base + path
	data, status, err := c.send(ctx, http.MethodPost, target, form.Encode(), c.currentToken())
	if err != nil {
		return nil, err
	}
	if sessionLost(status, data) {
		c.sessionExpired()
		if loginErr := c.login(ctx); loginErr != nil {
			return nil, loginErr
		}
		data, status, err = c.send(ctx, http.MethodPost, target, form.Encode(), c.currentToken())
		if err != nil {
			return nil, err
		}
	}
	if sessionLost(status, data) {
		return nil, apiError(KindAuth, "DBAPI 会话已失效，重登后仍被拒绝，请检查账号权限")
	}
	if status < 200 || status >= 300 {
		return nil, errorFromResponse(status, data)
	}
	return data, nil
}

// sessionLost 判定会话失效。DBAPI 的特殊语义：
//   - 无 Authorization 头 → 401 + {"msg":"无token，请重新登录"}；
//   - 带失效 token → 200 + 空 body（空 body 是鉴权失败的表现，正常业务不会返回空）。
func sessionLost(status int, data []byte) bool {
	if status == http.StatusUnauthorized {
		return true
	}
	if status != http.StatusOK {
		return false
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return true
	}
	var payload struct {
		Msg string `json:"msg"`
	}
	if json.Unmarshal(trimmed, &payload) == nil && strings.Contains(payload.Msg, "重新登录") {
		return true
	}
	return false
}

// send 发起表单 POST；token 直接头携带（DBAPI 管理台不用 Bearer 前缀）。
func (c *Client) send(ctx context.Context, method, target, formBody string, token string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, method, target, strings.NewReader(formBody))
	if err != nil {
		return nil, 0, apiError(KindInvalidConfig, "请求地址无效：%v", err)
	}
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if token != "" {
		req.Header.Set("Authorization", token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, apiError(KindNetwork, "无法连接 DBAPI：%v", redactTransportError(err))
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, resp.StatusCode, apiError(KindNetwork, "读取 DBAPI 响应失败：%v", err)
	}
	return data, resp.StatusCode, nil
}

// GetVersion 取管理台版本（连接测试用轻量端点）。该端点返回裸文本（3.2.0），不是 JSON。
func (c *Client) GetVersion(ctx context.Context) (string, error) {
	data, err := c.requestRaw(ctx, "/system/version", url.Values{})
	if err != nil {
		return "", err
	}
	var asString string
	if json.Unmarshal(data, &asString) == nil {
		return asString, nil
	}
	return strings.TrimSpace(string(data)), nil
}

// ---------- 元数据查询 ----------

// APIRow 是 /apiConfig/getAll 与 search 返回的单条接口摘要。
// 674 个接口场景下只保留列表需要的字段；params 是 JSON 字符串，详情接口才有完整值。
type APIRow struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Note        string `json:"note"`
	Path        string `json:"path"`
	Datasource  string `json:"datasourceId"`
	Status      int    `json:"status"`
	Previlege   int    `json:"previlege"`
	GroupID     string `json:"groupId"`
	Params      string `json:"params"`
	ContentType string `json:"contentType"`
	CreateTime  string `json:"createTime"`
	UpdateTime  string `json:"updateTime"`
}

// SQLItem 是接口详情中的单条 SQL（主查询或 count 查询）。
type SQLItem struct {
	ID                    int    `json:"id"`
	SQLText               string `json:"sqlText"`
	TransformPlugin       any    `json:"transformPlugin"`
	TransformPluginParams any    `json:"transformPluginParams"`
}

// APIDetail 是 /apiConfig/detail/{id} 的响应（在 APIRow 基础上补全 sqlList 与插件参数）。
type APIDetail struct {
	APIRow
	SQLList           []SQLItem `json:"sqlList"`
	CachePlugin       any       `json:"cachePlugin"`
	CachePluginParams any       `json:"cachePluginParams"`
	OpenTrans         int       `json:"openTrans"`
	ParallelExec      int       `json:"parallelExec"`
	JSONParam         string    `json:"jsonParam"`
	AlarmPlugin       any       `json:"alarmPlugin"`
	AlarmPluginParam  any       `json:"alarmPluginParam"`
}

// Group 是 /group/getAll/ 的分组。
type Group struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// DatasourceMeta 是 /datasource/getAll 的数据源。密码字段只作存在性展示，不回传。
type DatasourceMeta struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Note       string `json:"note"`
	Type       string `json:"type"`
	Driver     string `json:"driver"`
	Username   string `json:"username"`
	CreateTime string `json:"createTime"`
}

// ListApis 返回全部 API 摘要（管理台「API」页同源数据）。
func (c *Client) ListApis(ctx context.Context) ([]APIRow, error) {
	var rows []APIRow
	if err := c.request(ctx, "/apiConfig/getAll", url.Values{}, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// SearchApis 按 keyword（field=name/path/note）与 groupId 过滤。
// 服务端未命中时返回空数组；本地再做大小写不敏感包含匹配兜底。
func (c *Client) SearchApis(ctx context.Context, keyword, field, groupID string) ([]APIRow, error) {
	form := url.Values{}
	form.Set("keyword", keyword)
	form.Set("field", field)
	form.Set("groupId", groupID)
	var rows []APIRow
	if err := c.request(ctx, "/apiConfig/search", form, &rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// GetAPIDetail 返回单个接口的完整详情（含 SQL 列表）。
func (c *Client) GetAPIDetail(ctx context.Context, apiID string) (APIDetail, error) {
	var detail APIDetail
	if err := c.request(ctx, "/apiConfig/detail/"+url.PathEscape(apiID), url.Values{}, &detail); err != nil {
		return APIDetail{}, err
	}
	return detail, nil
}

// ListGroups 返回全部分组。
func (c *Client) ListGroups(ctx context.Context) ([]Group, error) {
	var groups []Group
	if err := c.request(ctx, "/group/getAll/", url.Values{}, &groups); err != nil {
		return nil, err
	}
	return groups, nil
}

// ListDatasources 返回数据源元数据；密码永不回传。
func (c *Client) ListDatasources(ctx context.Context) ([]DatasourceMeta, error) {
	var raw []struct {
		DatasourceMeta
		Password string `json:"password"`
	}
	if err := c.request(ctx, "/datasource/getAll", url.Values{}, &raw); err != nil {
		return nil, err
	}
	out := make([]DatasourceMeta, 0, len(raw))
	for _, item := range raw {
		out = append(out, item.DatasourceMeta)
	}
	return out, nil
}

// ---------- SQL 试执行与参数解析 ----------

// ExecuteSQL 在指定数据源上试执行 SQL（管理台同款 /apiConfig/sql/execute）。
// paramsJSON 传对象字面量，含 SQL 内 ${var}/#{var} 的取值。
func (c *Client) ExecuteSQL(ctx context.Context, datasourceID, sqlText, paramsJSON string) ([]map[string]any, error) {
	form := url.Values{}
	form.Set("sql", sqlText)
	form.Set("datasourceId", datasourceID)
	form.Set("params", paramsJSON)
	var payload struct {
		Success bool             `json:"success"`
		Msg     any              `json:"msg"`
		Data    []map[string]any `json:"data"`
	}
	if err := c.request(ctx, "/apiConfig/sql/execute", form, &payload); err != nil {
		return nil, err
	}
	if !payload.Success {
		return nil, apiError(KindAPI, "DBAPI 执行失败：%s", firstNonEmpty(detailText(payload.Msg), "未知错误"))
	}
	return payload.Data, nil
}

// ParseParam 提取 SQL 中的参数名（#{} 与 ${}），返回接口参数下拉候选。
func (c *Client) ParseParam(ctx context.Context, sqlText string) ([]string, error) {
	form := url.Values{}
	form.Set("sql", sqlText)
	var payload struct {
		Success bool `json:"success"`
		Data    []struct {
			Value string `json:"value"`
		} `json:"data"`
	}
	if err := c.request(ctx, "/apiConfig/parseParam", form, &payload); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		if item.Value != "" {
			names = append(names, item.Value)
		}
	}
	return names, nil
}

// ---------- 调用侧（数据网关） ----------

// CallToken 通过 appid/secret 换调用侧 token（GET /token/generate）。
func (c *Client) CallToken(ctx context.Context, appID, secret string) (token string, expireAt int64, err error) {
	if strings.TrimSpace(appID) == "" || strings.TrimSpace(secret) == "" {
		return "", 0, apiError(KindInvalidConfig, "appid 与 secret 必填")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/token/generate", nil)
	if err != nil {
		return "", 0, apiError(KindInvalidConfig, "请求地址无效：%v", err)
	}
	query := req.URL.Query()
	query.Set("appid", appID)
	query.Set("secret", secret)
	req.URL.RawQuery = query.Encode()
	resp, err := c.http.Do(req)
	if err != nil {
		return "", 0, apiError(KindNetwork, "无法连接 DBAPI：%v", redactTransportError(err))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", 0, errorFromResponse(resp.StatusCode, data)
	}
	var payload struct {
		AppID    string `json:"appId"`
		Token    string `json:"token"`
		ExpireAt int64  `json:"expireAt"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return "", 0, apiError(KindAPI, "token/generate 响应无法解析：%v", err)
	}
	if payload.Token == "" {
		return "", 0, apiError(KindAuth, "生成调用 token 失败：%s", responseDetail(data))
	}
	return payload.Token, payload.ExpireAt, nil
}

// CallAPI 用调用侧 token 直接调用一个数据接口。
// bodyJSON 是业务参数对象（selectFields/whereCondition 等由具体接口定义）。
func (c *Client) CallAPI(ctx context.Context, token, path string, bodyJSON string) (any, error) {
	if strings.TrimSpace(token) == "" {
		return nil, apiError(KindInvalidConfig, "调用 token 不能为空：先用 appid/secret 生成")
	}
	target := c.base + "/api/" + strings.TrimPrefix(strings.TrimSpace(path), "/")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader(bodyJSON))
	if err != nil {
		return nil, apiError(KindInvalidConfig, "请求地址无效：%v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", token)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, apiError(KindNetwork, "无法连接 DBAPI：%v", redactTransportError(err))
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, errorFromResponse(resp.StatusCode, data)
	}
	var payload struct {
		Success bool `json:"success"`
		Data    any  `json:"data"`
		Msg     any  `json:"msg"`
		State   any  `json:"state"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, apiError(KindAPI, "接口响应无法解析：%v", err)
	}
	if !payload.Success {
		return nil, apiError(KindAPI, "DBAPI 接口调用失败：%s", firstNonEmpty(detailText(payload.Msg), detailText(payload.State)))
	}
	return payload.Data, nil
}

// ---------- 错误与辅助 ----------

func errorFromResponse(status int, data []byte) error {
	detail := responseDetail(data)
	if detail == "" {
		detail = http.StatusText(status)
	}
	switch status {
	case http.StatusUnauthorized:
		return &APIError{Kind: KindAuth, Message: "DBAPI 认证失败：" + detail, Status: status}
	case http.StatusForbidden:
		return &APIError{Kind: KindForbidden, Message: "DBAPI 拒绝访问：" + detail, Status: status}
	case http.StatusNotFound:
		return &APIError{Kind: KindNotFound, Message: "DBAPI 资源不存在：" + detail, Status: status}
	default:
		return &APIError{Kind: KindAPI, Message: fmt.Sprintf("DBAPI 返回 HTTP %d：%s", status, detail), Status: status}
	}
}

// responseDetail 兼容字符串、{msg}、{detail} 与 {state:{message}}。
func responseDetail(data []byte) string {
	var asString string
	if err := json.Unmarshal(data, &asString); err == nil {
		return truncate(strings.TrimSpace(asString), 500)
	}
	var payload struct {
		Msg    any    `json:"msg"`
		Detail string `json:"detail"`
		State  any    `json:"state"`
	}
	if err := json.Unmarshal(data, &payload); err == nil {
		if text := detailText(payload.Msg); text != "" {
			return truncate(text, 500)
		}
		if payload.Detail != "" {
			return truncate(payload.Detail, 500)
		}
		if text := detailText(payload.State); text != "" {
			return truncate(text, 500)
		}
	}
	return truncate(strings.TrimSpace(string(data)), 500)
}

// detailText 提取嵌套结构里的 message 字段或原始字符串。
func detailText(value any) string {
	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(typed)
	case map[string]any:
		if message, ok := typed["message"].(string); ok {
			return strings.TrimSpace(message)
		}
	}
	if encoded, err := json.Marshal(value); err == nil {
		return strings.TrimSpace(string(encoded))
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func truncate(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "…"
}
