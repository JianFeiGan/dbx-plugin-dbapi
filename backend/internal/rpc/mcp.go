package rpc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	mcpToolListApis        = "list_apis"
	mcpToolGetAPIDetail    = "get_api_detail"
	mcpToolListGroups      = "list_groups"
	mcpToolListDatasources = "list_datasources"
	mcpToolExecuteSQL      = "execute_sql"
	mcpToolCallAPI         = "call_api"
)

type mcpToolSpec struct {
	Name        string
	Description string
	Schema      map[string]any
}

func mcpToolSpecs() []mcpToolSpec {
	return []mcpToolSpec{
		{
			Name: mcpToolListApis,
			Description: "列出或搜索 DBAPI 大数据平台的接口（只读）。返回 id、name、path、状态、分组、数据源与更新时间；" +
				"keyword 可按 name/path/note 过滤，groupId 可限定分组。默认 50 条，最多 500 条，用 offset 翻页。",
			Schema: mcpSchema(map[string]any{
				"keyword": mcpStringProp("可选，接口关键字。"),
				"field":   mcpEnumStringProp("关键字匹配字段，默认 name。", []string{"name", "path", "note"}),
				"groupId": mcpStringProp("可选，分组 ID，来自 list_groups。"),
				"limit":   mcpIntProp("返回条数，默认 50，最大 500。", 1, 500),
				"offset":  mcpIntProp("跳过条数，默认 0。", 0, 100000),
			}),
		},
		{
			Name: mcpToolGetAPIDetail,
			Description: "查看单个 DBAPI 接口的完整定义（只读）：接口路径、数据源、SQL 模板（sqlList）、参数 JSON、" +
				"事务/并行/缓存配置。apiId 与 name/path 三选一；AI 问「某接口的 SQL 是什么」时优先用 name。",
			Schema: mcpSchema(map[string]any{
				"apiId": mcpStringProp("接口 ID，来自 list_apis。"),
				"name":  mcpStringProp("接口名称，如 queryDemoActionMetricsListData。"),
				"path":  mcpStringProp("接口路径，如 demo/v1/queryDemoActionMetricsListData。"),
			}),
		},
		{
			Name:        mcpToolListGroups,
			Description: "列出 DBAPI 接口分组（只读），返回 id 与 name，供 list_apis 的 groupId 使用。",
			Schema:      mcpSchema(nil),
		},
		{
			Name:        mcpToolListDatasources,
			Description: "列出 DBAPI 数据源（只读）：id、名称、类型、驱动、连接账号。不返回密码。",
			Schema:      mcpSchema(nil),
		},
		{
			Name: mcpToolExecuteSQL,
			Description: "在 DBAPI 指定数据源上试执行 SQL（只读闸门：仅单条 SELECT/SHOW/DESC/EXPLAIN/WITH）。" +
				"${var} 文本占位符会先用 params 在本地渲染，再对渲染后的实际执行文本做只读校验；#{var} 作为绑定参数保留。" +
				"params 必须是 JSON 对象文本，且必须覆盖 SQL 中所有 ${var}。" +
				"用于核对接口 SQL 的结果或验证新 SQL。",
			Schema: mcpSchema(map[string]any{
				"datasourceId": mcpStringProp("数据源 ID，来自 list_datasources 或 get_api_detail。"),
				"sql":          mcpStringProp("SQL 文本，可使用 ${var} / #{var} 占位符。"),
				"params":       mcpStringProp(`占位符取值，JSON 对象文本，如 {"pageSize":10,"start":0}；默认 {}。`),
			}, "datasourceId", "sql"),
		},
		{
			Name: mcpToolCallAPI,
			Description: "通过 DBAPI 调用侧网关调用一个数据接口（只读数据查询）。先按连接配置的 appid/secret 生成 token，再 POST /api/{path}。" +
				"body 是接口业务参数对象（如 selectFields/whereCondition）；返回接口的 data 字段。",
			Schema: mcpSchema(map[string]any{
				"path":   mcpStringProp("接口路径，如 demo/v1/queryDemoActionMetricsListData。"),
				"body":   mcpObjectProp("接口业务参数对象，来自 get_api_detail 的 params/jsonParam。"),
				"appid":  mcpStringProp("可选，调用侧 appid；不传用连接配置。"),
				"secret": mcpStringProp("可选，调用侧 secret；不传用连接配置。"),
			}, "path"),
		},
	}
}

func mcpToolDefinitions() []map[string]any {
	specs := mcpToolSpecs()
	definitions := make([]map[string]any, 0, len(specs))
	for _, spec := range specs {
		definitions = append(definitions, map[string]any{
			"name":        spec.Name,
			"description": spec.Description,
			"inputSchema": spec.Schema,
			"annotations": map[string]any{"readOnlyHint": true},
		})
	}
	return definitions
}

var mcpToolNames = func() map[string]struct{} {
	names := map[string]struct{}{}
	for _, spec := range mcpToolSpecs() {
		names[spec.Name] = struct{}{}
	}
	return names
}()

func mcpToolsResult() map[string]any {
	return map[string]any{"tools": mcpToolDefinitions()}
}

// mcpCall 是 MCP 桥接入口；只做白名单分发，不把 tool 当作任意 RPC 方法名透传。
func (s *Service) mcpCall(ctx context.Context, request Request) (any, *Error) {
	tool := strings.TrimSpace(request.Tool)
	if _, known := mcpToolNames[tool]; !known {
		return mcpErrorResult(fmt.Sprintf("未知的 MCP 工具: %s", tool)), nil
	}

	var args Request
	if len(bytes.TrimSpace(request.Arguments)) > 0 {
		if err := json.Unmarshal(request.Arguments, &args); err != nil {
			return mcpErrorResult("参数格式错误: " + err.Error()), nil
		}
	}

	if lifecycle := bytes.TrimSpace(request.Lifecycle); len(lifecycle) > 0 && string(lifecycle) != "null" {
		var connection Request
		if err := json.Unmarshal(lifecycle, &connection); err != nil {
			return mcpErrorResult("连接生命周期参数格式错误: " + err.Error()), nil
		}
		connection.ConnectionID = firstNonEmpty(connection.ConnectionID, connection.Connection.ID, args.ConnectionID)
		if _, connectErr := s.connect(ctx, connection); connectErr != nil {
			return mcpErrorResult(connectErr.Message), nil
		}
		if args.ConnectionID == "" {
			args.ConnectionID = connection.ConnectionID
		}
	}
	if args.ConnectionID == "" {
		if onlyID, _ := s.onlySession(); onlyID != "" {
			args.ConnectionID = onlyID
		}
	}
	if args.ConnectionID == "" {
		return mcpErrorResult("缺少 DBAPI 连接：请先在 DBX 中打开该连接，再调用本工具"), nil
	}

	switch tool {
	case mcpToolListApis:
		return mcpDispatchResult(s.apis(ctx, args))
	case mcpToolGetAPIDetail:
		return mcpDispatchResult(s.apiDetail(ctx, args))
	case mcpToolListGroups:
		return mcpDispatchResult(s.groups(ctx, args))
	case mcpToolListDatasources:
		return mcpDispatchResult(s.datasources(ctx, args))
	case mcpToolExecuteSQL:
		return mcpDispatchResult(s.executeSql(ctx, args))
	case mcpToolCallAPI:
		return mcpDispatchResult(s.callApi(ctx, args))
	default:
		return mcpErrorResult(fmt.Sprintf("未实现的 MCP 工具: %s", tool)), nil
	}
}

func mcpDispatchResult(result any, rpcErr *Error) (any, *Error) {
	if rpcErr != nil {
		return mcpErrorResult(rpcErr.Message), nil
	}
	return mcpTextResult(result), nil
}

func mcpTextResult(value any) map[string]any {
	text := "{}"
	if value != nil {
		if data, err := json.Marshal(value); err == nil {
			text = string(data)
		}
	}
	return map[string]any{"content": []map[string]any{{"type": "text", "text": text}}}
}

func mcpErrorResult(message string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": message}},
		"isError": true,
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// ---------- Schema 辅助 ----------

func mcpSchema(properties map[string]any, required ...string) map[string]any {
	props := map[string]any{
		"connectionId": mcpStringProp("DBX 连接 ID，由宿主自动注入；调用方无需填写。"),
	}
	for key, value := range properties {
		props[key] = value
	}
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

func mcpStringProp(description string) map[string]any {
	return map[string]any{"type": "string", "description": description}
}

func mcpIntProp(description string, minimum, maximum int) map[string]any {
	return map[string]any{
		"type":        "integer",
		"description": description,
		"minimum":     minimum,
		"maximum":     maximum,
	}
}

func mcpEnumStringProp(description string, values []string) map[string]any {
	items := make([]any, 0, len(values))
	for _, value := range values {
		items = append(items, value)
	}
	return map[string]any{
		"type":        "string",
		"description": description,
		"enum":        items,
	}
}

func mcpObjectProp(description string) map[string]any {
	return map[string]any{"type": "object", "description": description, "additionalProperties": true}
}
