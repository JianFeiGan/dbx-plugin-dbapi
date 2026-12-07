package rpc

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jianfeigan/dbx-plugin-dbapi/internal/dbapi"
)

const pluginID = "io.github.jianfeigan.dbapi"

// Error 是 RPC 层的统一错误。
type Error struct {
	Code    int
	Kind    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// Request 合并 DBX 生命周期请求与插件方法参数。
type Request struct {
	ConnectionID string `json:"connectionId"`
	Connection   struct {
		ID                string         `json:"id"`
		Name              string         `json:"name"`
		Host              string         `json:"host"`
		Port              int            `json:"port"`
		Username          string         `json:"username"`
		Password          string         `json:"password"`
		ExternalConfig    map[string]any `json:"external_config"`
		Secrets           map[string]any `json:"secrets"`
		ConnectionSecrets map[string]any `json:"connection_secrets"`
	} `json:"connection"`
	Runtime struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	} `json:"runtime"`
	Secrets map[string]any `json:"secrets"`

	Keyword    string `json:"keyword"`
	Field      string `json:"field"`
	GroupID    string `json:"groupId"`
	APIID      string `json:"apiId"`
	Name       string `json:"name"`
	Path       string `json:"path"`
	Datasource string `json:"datasourceId"`
	SQL        string `json:"sql"`
	Params     string `json:"params"`
	Body       any    `json:"body"`
	AppID      string `json:"appid"`
	AppSecret  string `json:"secret"`
	Limit      int    `json:"limit"`
	Offset     int    `json:"offset"`

	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Lifecycle json.RawMessage `json:"lifecycle"`
}

// session 保存单个 DBX 连接的 sidecar 状态：管理台客户端 + 调用侧 appid/secret。
type session struct {
	client    *dbapi.Client
	appID     string
	appSecret string
}

// Service 管理每个 DBX 连接对应的 DBAPI 会话。
type Service struct {
	mu       sync.Mutex
	sessions map[string]*session
}

func NewService() *Service {
	return &Service{sessions: map[string]*session{}}
}

func (s *Service) Handle(ctx context.Context, method string, raw json.RawMessage) (any, *Error) {
	var request Request
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, invalidParams("invalid request parameters")
		}
	}
	if strings.TrimSpace(request.ConnectionID) == "" {
		request.ConnectionID = strings.TrimSpace(request.Connection.ID)
	}

	switch method {
	case "mcp/tools":
		return mcpToolsResult(), nil
	case "mcp/call":
		return s.mcpCall(ctx, request)
	case "connection/test":
		return s.testConnection(ctx, request)
	case "connection/connect":
		return s.connect(ctx, request)
	case "connection/disconnect":
		return s.disconnect(request)
	case "dbapi/ping":
		return map[string]any{"ok": true, "plugin": pluginID, "language": "go", "connectionId": request.ConnectionID}, nil
	case "dbapi/apis":
		return s.apis(ctx, request)
	case "dbapi/apiDetail":
		return s.apiDetail(ctx, request)
	case "dbapi/groups":
		return s.groups(ctx, request)
	case "dbapi/datasources":
		return s.datasources(ctx, request)
	case "dbapi/executeSql":
		return s.executeSql(ctx, request)
	case "dbapi/callApi":
		return s.callApi(ctx, request)
	case "dbapi/callToken":
		return s.callToken(ctx, request)
	default:
		return nil, &Error{Code: -32601, Kind: "method_not_found", Message: "method_not_found: " + method}
	}
}

func (s *Service) testConnection(ctx context.Context, request Request) (any, *Error) {
	client, buildErr := buildClient(request)
	if buildErr != nil {
		return nil, buildErr
	}
	defer client.CloseIdleConnections()
	version, versionErr := client.GetVersion(ctx)
	if versionErr != nil {
		return nil, mapError(versionErr)
	}
	return map[string]any{
		"success":  true,
		"message":  "已连接 DBAPI 管理台",
		"baseURL":  client.BaseURL(),
		"version":  version,
		"username": connectionUsername(request),
	}, nil
}

func (s *Service) connect(ctx context.Context, request Request) (any, *Error) {
	connectionID := strings.TrimSpace(request.ConnectionID)
	if connectionID == "" {
		if onlyID, _ := s.onlySession(); onlyID != "" {
			connectionID = onlyID
		} else {
			return nil, invalidParams("missing connection id; reopen the connection from DBX")
		}
	}
	client, err := s.resolveClient(connectionID, request)
	if err != nil {
		return nil, err
	}
	if loginErr := client.EnsureSession(ctx); loginErr != nil {
		return nil, mapError(loginErr)
	}
	return map[string]any{
		"success":      true,
		"connectionId": connectionID,
		"message":      "已连接 DBAPI 管理台",
		"baseURL":      client.BaseURL(),
	}, nil
}

func (s *Service) resolveClient(connectionID string, request Request) (*dbapi.Client, *Error) {
	s.mu.Lock()
	existing := s.sessions[connectionID]
	s.mu.Unlock()
	if existing != nil {
		return existing.client, nil
	}
	client, buildErr := buildClient(request)
	if buildErr != nil {
		return nil, buildErr
	}
	appID, appSecret := callCredentials(request)
	s.mu.Lock()
	if current := s.sessions[connectionID]; current != nil {
		s.mu.Unlock()
		client.CloseIdleConnections()
		return current.client, nil
	}
	s.sessions[connectionID] = &session{client: client, appID: appID, appSecret: appSecret}
	s.mu.Unlock()
	return client, nil
}

func (s *Service) disconnect(request Request) (any, *Error) {
	s.mu.Lock()
	current := s.sessions[request.ConnectionID]
	delete(s.sessions, request.ConnectionID)
	s.mu.Unlock()
	if current != nil {
		current.client.CloseIdleConnections()
	}
	return map[string]any{"success": true}, nil
}

// ---------- 元数据 ----------

func (s *Service) apis(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	keyword := strings.TrimSpace(request.Keyword)
	groupID := strings.TrimSpace(request.GroupID)
	var rows []dbapi.APIRow
	var listErr error
	if keyword == "" && groupID == "" {
		rows, listErr = client.ListApis(ctx)
	} else {
		field := strings.TrimSpace(request.Field)
		if field == "" {
			field = "name"
		}
		rows, listErr = client.SearchApis(ctx, keyword, field, groupID)
	}
	if listErr != nil {
		return nil, mapError(listErr)
	}
	total := len(rows)
	limit := clampLimit(request.Limit, 50, 500)
	offset := request.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return map[string]any{
		"total":  total,
		"limit":  limit,
		"offset": offset,
		"apis":   rows[offset:end],
	}, nil
}

func (s *Service) apiDetail(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	apiID := strings.TrimSpace(request.APIID)
	if apiID == "" {
		resolved, resolveErr := resolveAPIID(ctx, client, request)
		if resolveErr != nil {
			return nil, resolveErr
		}
		apiID = resolved
	}
	detail, detailErr := client.GetAPIDetail(ctx, apiID)
	if detailErr != nil {
		return nil, mapError(detailErr)
	}
	return map[string]any{"detail": detail}, nil
}

// resolveAPIID 按 name 或 path 反查接口 id：AI 通常只知道接口名。
func resolveAPIID(ctx context.Context, client *dbapi.Client, request Request) (string, *Error) {
	name := strings.TrimSpace(request.Name)
	path := strings.TrimSpace(request.Path)
	if name == "" && path == "" {
		return "", invalidParams("apiId、name 或 path 至少提供一个")
	}
	rows, err := client.ListApis(ctx)
	if err != nil {
		return "", mapError(err)
	}
	for _, row := range rows {
		if name != "" && strings.EqualFold(row.Name, name) {
			return row.ID, nil
		}
		if path != "" && strings.EqualFold(strings.TrimPrefix(row.Path, "/"), strings.TrimPrefix(path, "/")) {
			return row.ID, nil
		}
	}
	return "", &Error{Code: -32004, Kind: "not_found", Message: "not_found: 未找到接口 " + firstNonEmpty(name, path)}
}

func (s *Service) groups(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	groups, listErr := client.ListGroups(ctx)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return map[string]any{"groups": groups, "total": len(groups)}, nil
}

func (s *Service) datasources(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	items, listErr := client.ListDatasources(ctx)
	if listErr != nil {
		return nil, mapError(listErr)
	}
	return map[string]any{"datasources": items, "total": len(items)}, nil
}

// ---------- 试执行与试调用 ----------

func (s *Service) executeSql(ctx context.Context, request Request) (any, *Error) {
	client, err := s.session(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	datasourceID := strings.TrimSpace(request.Datasource)
	if datasourceID == "" {
		return nil, invalidParams("datasourceId is required")
	}
	sqlText := strings.TrimSpace(request.SQL)
	if sqlText == "" {
		return nil, invalidParams("sql is required")
	}
	params := strings.TrimSpace(request.Params)
	if params == "" {
		params = "{}"
	}
	var paramsObject map[string]json.RawMessage
	if err := json.Unmarshal([]byte(params), &paramsObject); err != nil || paramsObject == nil {
		return nil, invalidParams("params must be a JSON object")
	}
	// 先按 ${} 语义本地渲染，再校验渲染后的实际执行文本，最后执行渲染结果。
	renderedSQL, checkErr := checkReadonlySQL(sqlText, params)
	if checkErr != nil {
		return nil, checkErr
	}
	rows, execErr := client.ExecuteSQL(ctx, datasourceID, renderedSQL, params)
	if execErr != nil {
		return nil, mapError(execErr)
	}
	return map[string]any{"rows": rows, "rowCount": len(rows)}, nil
}

func (s *Service) callToken(ctx context.Context, request Request) (any, *Error) {
	current, err := s.sessionState(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	client := current.client
	appID, secret := callCredentialsWithSession(request, current)
	token, expireAt, tokenErr := client.CallToken(ctx, appID, secret)
	if tokenErr != nil {
		return nil, mapError(tokenErr)
	}
	return map[string]any{"token": token, "expireAt": expireAt}, nil
}

func (s *Service) callApi(ctx context.Context, request Request) (any, *Error) {
	current, err := s.sessionState(request.ConnectionID)
	if err != nil {
		return nil, err
	}
	client := current.client
	path := strings.TrimSpace(request.Path)
	if path == "" {
		return nil, invalidParams("path is required（接口路径，如 demo/v1/queryXxx）")
	}
	appID, secret := callCredentialsWithSession(request, current)
	if appID == "" || secret == "" {
		return nil, &Error{Code: -32602, Kind: "invalid_params", Message: "invalid_params: 未配置 appid/secret；请在连接配置中填写调用凭证，或在参数里传入 appid/secret"}
	}
	token, _, tokenErr := client.CallToken(ctx, appID, secret)
	if tokenErr != nil {
		return nil, mapError(tokenErr)
	}
	body, marshalErr := normalizeBody(request.Body)
	if marshalErr != nil {
		return nil, marshalErr
	}
	data, callErr := client.CallAPI(ctx, token, path, body)
	if callErr != nil {
		return nil, mapError(callErr)
	}
	return map[string]any{"data": data}, nil
}

// ---------- 会话与配置 ----------

func (s *Service) sessionState(connectionID string) (*session, *Error) {
	if strings.TrimSpace(connectionID) == "" {
		if _, current := s.onlySession(); current != nil {
			return current, nil
		}
		return nil, &Error{Code: -32000, Kind: "not_connected", Message: "not_connected: 无法确定连接（未建立或多连接并存），请从 DBX 重新打开该连接"}
	}
	s.mu.Lock()
	current := s.sessions[connectionID]
	s.mu.Unlock()
	if current == nil {
		return nil, &Error{Code: -32000, Kind: "not_connected", Message: "not_connected: 连接尚未建立，请重新打开该 DBAPI 连接"}
	}
	return current, nil
}

func (s *Service) session(connectionID string) (*dbapi.Client, *Error) {
	current, err := s.sessionState(connectionID)
	if err != nil {
		return nil, err
	}
	return current.client, nil
}

func (s *Service) onlySession() (string, *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sessions) != 1 {
		return "", nil
	}
	for id, current := range s.sessions {
		return id, current
	}
	return "", nil
}

func buildClient(request Request) (*dbapi.Client, *Error) {
	baseURL, err := resolveEndpoint(request)
	if err != nil {
		return nil, err
	}
	client, clientErr := dbapi.NewClient(dbapi.Config{
		BaseURL:            baseURL,
		Username:           connectionUsername(request),
		Password:           connectionPassword(request),
		Timeout:            time.Duration(configInt(request.Connection.ExternalConfig, "timeout_secs", 30)) * time.Second,
		InsecureSkipVerify: configBool(request.Connection.ExternalConfig, "insecure_skip_verify", false),
	})
	if clientErr != nil {
		return nil, mapError(clientErr)
	}
	return client, nil
}

// resolveEndpoint 优先使用 base_url；缺失时回退到 DBX 连接的主机与端口。
func resolveEndpoint(request Request) (string, *Error) {
	baseURL := strings.TrimSpace(configString(request.Connection.ExternalConfig, "base_url", ""))
	if baseURL != "" {
		if !strings.Contains(baseURL, "://") {
			baseURL = "https://" + baseURL
		}
		return baseURL, nil
	}
	host := strings.TrimSpace(request.Runtime.Host)
	if host == "" {
		host = strings.TrimSpace(request.Connection.Host)
	}
	if host == "" {
		return "", nil
	}
	scheme := strings.ToLower(configString(request.Connection.ExternalConfig, "scheme", "https"))
	if scheme != "http" && scheme != "https" {
		return "", invalidParams("scheme must be http or https")
	}
	port := request.Runtime.Port
	if port == 0 {
		port = request.Connection.Port
	}
	if port <= 0 {
		if scheme == "https" {
			port = 443
		} else {
			port = 80
		}
	}
	return scheme + "://" + host + ":" + strconv.Itoa(port), nil
}

func connectionUsername(request Request) string {
	if value := stringValue(request.Connection.Username); value != "" {
		return value
	}
	if value := configString(request.Connection.ExternalConfig, "username", ""); value != "" {
		return value
	}
	return secretValue(request, "username")
}

func connectionPassword(request Request) string {
	if value := stringValue(request.Connection.Password); value != "" {
		return value
	}
	if value := secretValue(request, "password"); value != "" {
		return value
	}
	return configString(request.Connection.ExternalConfig, "password", "")
}

// callCredentialsWithSession 取调用侧 appid/secret：参数优先，其次连接建立时缓存的凭证。
func callCredentialsWithSession(request Request, current *session) (string, string) {
	appID := strings.TrimSpace(request.AppID)
	secret := strings.TrimSpace(request.AppSecret)
	if appID == "" {
		appID = current.appID
	}
	if secret == "" {
		secret = current.appSecret
	}
	return appID, secret
}

// callCredentials 从连接配置取调用侧 appid/secret（connect 时缓存用）。
func callCredentials(request Request) (string, string) {
	appID := strings.TrimSpace(request.AppID)
	secret := strings.TrimSpace(request.AppSecret)
	if appID == "" {
		appID = configString(request.Connection.ExternalConfig, "app_id", "")
	}
	if appID == "" {
		appID = secretValue(request, "app_id")
	}
	if secret == "" {
		secret = secretValue(request, "app_secret")
	}
	return appID, secret
}

// normalizeBody 把 MCP 传入的 body（对象或 JSON 字符串）统一成 JSON 文本。
func normalizeBody(body any) (string, *Error) {
	switch typed := body.(type) {
	case nil:
		return "{}", nil
	case string:
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			return "{}", nil
		}
		if !json.Valid([]byte(trimmed)) {
			return "", invalidParams("body 不是合法 JSON")
		}
		return trimmed, nil
	default:
		encoded, err := json.Marshal(typed)
		if err != nil {
			return "", invalidParams("body 无法序列化：" + err.Error())
		}
		return string(encoded), nil
	}
}

func clampLimit(value, fallback, max int) int {
	if value <= 0 {
		return fallback
	}
	if value > max {
		return max
	}
	return value
}

// secretValue 依次查连接级与请求级的 secrets 映射。
func secretValue(request Request, keys ...string) string {
	for _, secrets := range []map[string]any{
		request.Connection.Secrets,
		request.Connection.ConnectionSecrets,
		request.Secrets,
	} {
		for _, key := range keys {
			if value := stringValue(secrets[key]); value != "" {
				return value
			}
		}
	}
	return ""
}

func configString(config map[string]any, key, fallback string) string {
	if config == nil {
		return fallback
	}
	if value := stringValue(config[key]); value != "" {
		return value
	}
	return fallback
}

func configInt(config map[string]any, key string, fallback int) int {
	if config == nil {
		return fallback
	}
	switch value := config[key].(type) {
	case float64:
		return int(value)
	case int:
		return value
	case json.Number:
		if parsed, err := value.Int64(); err == nil {
			return int(parsed)
		}
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(value)); err == nil {
			return parsed
		}
	}
	return fallback
}

func configBool(config map[string]any, key string, fallback bool) bool {
	if config == nil {
		return fallback
	}
	switch value := config[key].(type) {
	case bool:
		return value
	case string:
		parsed, err := strconv.ParseBool(value)
		if err == nil {
			return parsed
		}
	case float64:
		return value != 0
	}
	return fallback
}

func stringValue(value any) string {
	switch typed := value.(type) {
	case string:
		return strings.TrimSpace(typed)
	case json.Number:
		return typed.String()
	case float64:
		return strconv.FormatFloat(typed, 'f', -1, 64)
	}
	return ""
}

func mapError(err error) *Error {
	var apiErr *dbapi.APIError
	if errors.As(err, &apiErr) {
		code := -32000
		if apiErr.Kind == dbapi.KindInvalidConfig {
			code = -32602
		}
		return &Error{Code: code, Kind: string(apiErr.Kind), Message: string(apiErr.Kind) + ": " + apiErr.Message}
	}
	if err == nil {
		return nil
	}
	return &Error{Code: -32000, Kind: "internal", Message: "internal: " + err.Error()}
}

func invalidParams(message string) *Error {
	return &Error{Code: -32602, Kind: "invalid_params", Message: "invalid_params: " + message}
}
