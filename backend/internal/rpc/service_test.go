package rpc

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jianfeigan/dbx-plugin-dbapi/internal/dbapi"
)

func connectedService(t *testing.T) (*Service, *rpcFake) {
	t.Helper()
	fake := newRPCFake()
	t.Cleanup(fake.Close)
	service := NewService()
	if _, err := service.Handle(context.Background(), "connection/connect", connectParams(fake, nil)); err != nil {
		t.Fatalf("connect: %+v", err)
	}
	return service, fake
}

func TestListApisPaging(t *testing.T) {
	service, _ := connectedService(t)
	result, rpcErr := service.Handle(context.Background(), "dbapi/apis", json.RawMessage(
		`{"connectionId":"conn-1","limit":1,"offset":1}`,
	))
	if rpcErr != nil {
		t.Fatalf("apis: %+v", rpcErr)
	}
	payload := result.(map[string]any)
	if payload["total"] != 2 || payload["limit"] != 1 {
		t.Fatalf("payload = %+v", payload)
	}
	rows := payload["apis"].([]dbapi.APIRow)
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestApiDetailResolvesByName(t *testing.T) {
	service, _ := connectedService(t)
	result, rpcErr := service.Handle(context.Background(), "dbapi/apiDetail", json.RawMessage(
		`{"connectionId":"conn-1","name":"queryDemoActionMetricsListData"}`,
	))
	if rpcErr != nil {
		t.Fatalf("apiDetail: %+v", rpcErr)
	}
	detail := result.(map[string]any)["detail"].(dbapi.APIDetail)
	if len(detail.SQLList) != 1 {
		t.Fatalf("detail = %+v", detail)
	}
}

func TestApiDetailNotFound(t *testing.T) {
	service, _ := connectedService(t)
	_, rpcErr := service.Handle(context.Background(), "dbapi/apiDetail", json.RawMessage(
		`{"connectionId":"conn-1","name":"not-exists"}`,
	))
	if rpcErr == nil || !strings.Contains(rpcErr.Message, "not_found") {
		t.Fatalf("expected not_found, got %+v", rpcErr)
	}
}

func TestExecuteSqlRejectsWrites(t *testing.T) {
	service, fake := connectedService(t)
	_, rpcErr := service.Handle(context.Background(), "dbapi/executeSql", json.RawMessage(
		`{"connectionId":"conn-1","datasourceId":"ds-1","sql":"delete from t"}`,
	))
	if rpcErr == nil || !strings.Contains(rpcErr.Message, "只读校验") {
		t.Fatalf("expected readonly rejection, got %+v", rpcErr)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if _, hit := fake.forms["/apiConfig/sql/execute"]; hit {
		t.Fatal("write SQL must not reach DBAPI")
	}
}

func TestExecuteSqlAllowsTemplatedSelect(t *testing.T) {
	service, fake := connectedService(t)
	result, rpcErr := service.Handle(context.Background(), "dbapi/executeSql", json.RawMessage(
		`{"connectionId":"conn-1","datasourceId":"ds-1","sql":"SELECT ${selectFields} FROM t WHERE x = #{updateFields} LIMIT ${start},#{pageSize}","params":"{\"selectFields\":\"id\",\"start\":0,\"pageSize\":10}"}`,
	))
	if rpcErr != nil {
		t.Fatalf("executeSql: %+v", rpcErr)
	}
	if result.(map[string]any)["rowCount"] != 1 {
		t.Fatalf("result = %+v", result)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	form := fake.forms["/apiConfig/sql/execute"]
	if form.Get("datasourceId") != "ds-1" || form.Get("params") != `{"selectFields":"id","start":0,"pageSize":10}` {
		t.Fatalf("form = %v", form)
	}
	// 实际执行的必须是本地渲染后的 SQL（${} 已内联），#{ } 绑定参数保留给 DBAPI。
	if got := form.Get("sql"); got != "SELECT id FROM t WHERE x = #{updateFields} LIMIT 0,#{pageSize}" {
		t.Fatalf("executed sql = %q", got)
	}
}

func TestCallApiUsesConnectionCredentials(t *testing.T) {
	service, fake := connectedService(t)
	result, rpcErr := service.Handle(context.Background(), "dbapi/callApi", json.RawMessage(
		`{"connectionId":"conn-1","path":"demo/v1/queryDemoActionMetricsListData","body":{"selectFields":"id","pageSize":2}}`,
	))
	if rpcErr != nil {
		t.Fatalf("callApi: %+v", rpcErr)
	}
	if result.(map[string]any)["data"] == nil {
		t.Fatalf("data missing: %+v", result)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if got := fake.bodies["/api/demo/v1/queryDemoActionMetricsListData"]; got != `{"pageSize":2,"selectFields":"id"}` {
		t.Fatalf("body = %s", got)
	}
}

func TestCallApiWithoutCredentialsFails(t *testing.T) {
	service, _ := connectedService(t)
	_, rpcErr := service.Handle(context.Background(), "dbapi/callApi", json.RawMessage(
		`{"connectionId":"conn-1","path":"demo/v1/queryDemoActionMetricsListData","appid":"","secret":""}`,
	))
	if rpcErr != nil {
		t.Fatalf("expected connection-level credentials to be used, got %+v", rpcErr)
	}
}

func TestMcpToolsAndDispatch(t *testing.T) {
	service, _ := connectedService(t)
	toolsResult, rpcErr := service.Handle(context.Background(), "mcp/tools", nil)
	if rpcErr != nil {
		t.Fatalf("mcp/tools: %+v", rpcErr)
	}
	tools := toolsResult.(map[string]any)["tools"].([]map[string]any)
	if len(tools) != 6 {
		t.Fatalf("tools = %d", len(tools))
	}

	result, rpcErr := service.Handle(context.Background(), "mcp/call", json.RawMessage(
		`{"connectionId":"conn-1","tool":"list_groups","arguments":{}}`,
	))
	if rpcErr != nil {
		t.Fatalf("mcp/call: %+v", rpcErr)
	}
	content := result.(map[string]any)["content"].([]map[string]any)
	if !strings.Contains(content[0]["text"].(string), "platform") {
		t.Fatalf("text = %v", content[0]["text"])
	}

	unknown, _ := service.Handle(context.Background(), "mcp/call", json.RawMessage(
		`{"connectionId":"conn-1","tool":"drop_table","arguments":{}}`,
	))
	if unknown.(map[string]any)["isError"] != true {
		t.Fatal("unknown tool should be an error result")
	}
}
