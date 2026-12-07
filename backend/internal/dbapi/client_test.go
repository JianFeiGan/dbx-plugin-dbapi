package dbapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeDBAPI struct {
	server *httptest.Server

	mu        sync.Mutex
	logins    int
	lastAuth  string
	forms     map[string]url.Values
	valid     bool
	loginFail bool
}

func newFakeDBAPI(t *testing.T) *fakeDBAPI {
	t.Helper()
	fake := &fakeDBAPI{forms: map[string]url.Values{}}
	mux := http.NewServeMux()

	writeJSON := func(w http.ResponseWriter, payload any) {
		w.Header().Set("Content-Type", "application/json;charset=utf-8")
		_ = json.NewEncoder(w).Encode(payload)
	}

	mux.HandleFunc("/user/login", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		fake.mu.Lock()
		fake.logins++
		fake.forms["/user/login"] = r.PostForm
		fail := fake.loginFail
		if !fail {
			fake.valid = true
		}
		fake.mu.Unlock()
		if fail || r.PostForm.Get("username") != "tester" || r.PostForm.Get("password") != "secret" {
			writeJSON(w, map[string]any{"success": false, "msg": "username or password error"})
			return
		}
		writeJSON(w, map[string]any{"success": true, "msg": "token-1"})
	})

	guard := func(h func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			token := r.Header.Get("Authorization")
			fake.mu.Lock()
			fake.lastAuth = token
			valid := fake.valid && token == "token-1"
			fake.mu.Unlock()
			if !valid {
				// DBAPI 的失效语义：200 + 空 body。
				w.WriteHeader(http.StatusOK)
				return
			}
			_ = r.ParseForm()
			fake.mu.Lock()
			fake.forms[r.URL.Path] = r.PostForm
			fake.mu.Unlock()
			h(w, r)
		}
	}

	mux.HandleFunc("/system/version", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, "3.2.0")
	}))
	mux.HandleFunc("/apiConfig/getAll", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []any{map[string]any{
			"id": "5wSWiGGC", "name": "queryActionMetricsListData", "note": "eBay 看板",
			"path": "demo/v1/queryDemoActionMetricsListData", "datasourceId": "ds-probe",
			"status": 1, "previlege": 0, "groupId": "i1T7nvTm", "params": "[]",
			"contentType": "application/json",
		}})
	}))
	mux.HandleFunc("/apiConfig/search", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []any{map[string]any{"id": "abc", "name": "queryMonthlyStatementTotal"}})
	}))
	mux.HandleFunc("/apiConfig/detail/", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"id": "5wSWiGGC", "name": "queryActionMetricsListData",
			"path": "demo/v1/queryDemoActionMetricsListData", "datasourceId": "ds-probe",
			"params": "[]", "contentType": "application/json",
			"sqlList": []any{map[string]any{"id": 1, "sqlText": "SELECT ${selectFields} FROM t LIMIT #{start},#{pageSize}"}},
		})
	}))
	mux.HandleFunc("/group/getAll/", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []any{map[string]any{"id": "i1T7nvTm", "name": "platform"}})
	}))
	mux.HandleFunc("/datasource/getAll", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []any{map[string]any{
			"id": "ds-probe", "name": "clickhouse_demo", "type": "clickhouse",
			"driver": "ru.yandex.clickhouse.ClickHouseDriver", "password": "MUAjdm5NTHY=",
		}})
	}))
	mux.HandleFunc("/apiConfig/sql/execute", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"success": true, "data": []any{map[string]any{"cnt": 3}}})
	}))
	mux.HandleFunc("/apiConfig/parseParam", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"success": true, "data": []any{
			map[string]any{"value": "selectFields"}, map[string]any{"value": "pageSize"},
		}})
	}))

	mux.HandleFunc("/token/generate", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("secret") != "app-secret" {
			writeJSON(w, map[string]any{"success": false, "msg": "appid or secret error"})
			return
		}
		writeJSON(w, map[string]any{"appId": "app-1", "token": "call-token", "expireAt": 1796030061480})
	})
	mux.HandleFunc("/api/demo/v1/queryTest", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "call-token" {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]any{"success": false, "msg": "Token Invalid!"})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		fake.mu.Lock()
		fake.forms["/api/demo/v1/queryTest"] = url.Values{"body": {string(mustJSON(body))}}
		fake.mu.Unlock()
		writeJSON(w, map[string]any{"success": true, "data": []any{map[string]any{"n": 1}}})
	})

	fake.server = httptest.NewServer(mux)
	t.Cleanup(fake.server.Close)
	return fake
}

func mustJSON(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}

func newTestClient(t *testing.T, fake *fakeDBAPI) *Client {
	t.Helper()
	client, err := NewClient(Config{
		BaseURL:  fake.server.URL,
		Username: "tester",
		Password: "secret",
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	return client
}

func TestLoginAndListApis(t *testing.T) {
	fake := newFakeDBAPI(t)
	client := newTestClient(t, fake)
	rows, err := client.ListApis(context.Background())
	if err != nil {
		t.Fatalf("ListApis: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != "5wSWiGGC" || rows[0].Path == "" {
		t.Fatalf("rows = %+v", rows)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.logins != 1 {
		t.Fatalf("logins = %d, want 1", fake.logins)
	}
	if form := fake.forms["/user/login"]; form.Get("username") != "tester" {
		t.Fatalf("login form = %v", form)
	}
}

func TestLoginFailureSurfacesMessage(t *testing.T) {
	fake := newFakeDBAPI(t)
	fake.loginFail = true
	client := newTestClient(t, fake)
	_, err := client.ListApis(context.Background())
	if err == nil || !strings.Contains(err.Error(), "username or password error") {
		t.Fatalf("expected login error, got %v", err)
	}
}

func TestSessionLostReloginsOnce(t *testing.T) {
	fake := newFakeDBAPI(t)
	client := newTestClient(t, fake)
	if err := client.EnsureSession(context.Background()); err != nil {
		t.Fatalf("EnsureSession: %v", err)
	}
	// 模拟服务端让 token 失效：存量 token 仍为 token-1，fake 校验会失败返回空 body。
	fake.mu.Lock()
	fake.valid = false
	fake.mu.Unlock()
	// 重登会重新把 valid 置 true，因此第二次请求成功。
	rows, err := client.ListApis(context.Background())
	if err != nil {
		t.Fatalf("ListApis with relogin: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.logins != 2 {
		t.Fatalf("logins = %d, want 2", fake.logins)
	}
}

func TestGetAPIDetailAndSearch(t *testing.T) {
	fake := newFakeDBAPI(t)
	client := newTestClient(t, fake)
	detail, err := client.GetAPIDetail(context.Background(), "5wSWiGGC")
	if err != nil {
		t.Fatalf("GetAPIDetail: %v", err)
	}
	if len(detail.SQLList) != 1 || !strings.Contains(detail.SQLList[0].SQLText, "selectFields") {
		t.Fatalf("detail = %+v", detail)
	}
	rows, err := client.SearchApis(context.Background(), "KanBan", "name", "g1")
	if err != nil {
		t.Fatalf("SearchApis: %v", err)
	}
	if len(rows) != 1 || rows[0].Name != "queryMonthlyStatementTotal" {
		t.Fatalf("search = %+v", rows)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	form := fake.forms["/apiConfig/search"]
	if form.Get("keyword") != "KanBan" || form.Get("field") != "name" || form.Get("groupId") != "g1" {
		t.Fatalf("search form = %v", form)
	}
}

func TestDatasourcesNeverExposePassword(t *testing.T) {
	fake := newFakeDBAPI(t)
	client := newTestClient(t, fake)
	items, err := client.ListDatasources(context.Background())
	if err != nil {
		t.Fatalf("ListDatasources: %v", err)
	}
	encoded, _ := json.Marshal(items)
	if strings.Contains(string(encoded), "password") {
		t.Fatalf("password leaked: %s", encoded)
	}
}

func TestExecuteSQLAndParseParam(t *testing.T) {
	fake := newFakeDBAPI(t)
	client := newTestClient(t, fake)
	rows, err := client.ExecuteSQL(context.Background(), "ds-probe", "select count(1) as cnt from t", `{"pageSize":2}`)
	if err != nil {
		t.Fatalf("ExecuteSQL: %v", err)
	}
	if len(rows) != 1 || rows[0]["cnt"] != float64(3) {
		t.Fatalf("rows = %+v", rows)
	}
	names, err := client.ParseParam(context.Background(), "select ${selectFields} limit #{pageSize}")
	if err != nil {
		t.Fatalf("ParseParam: %v", err)
	}
	if len(names) != 2 || names[0] != "selectFields" {
		t.Fatalf("names = %+v", names)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	form := fake.forms["/apiConfig/sql/execute"]
	if form.Get("datasourceId") != "ds-probe" || form.Get("params") != `{"pageSize":2}` {
		t.Fatalf("execute form = %v", form)
	}
}

func TestCallTokenAndCallAPI(t *testing.T) {
	fake := newFakeDBAPI(t)
	client := newTestClient(t, fake)
	token, expireAt, err := client.CallToken(context.Background(), "app-1", "app-secret")
	if err != nil {
		t.Fatalf("CallToken: %v", err)
	}
	if token != "call-token" || expireAt == 0 {
		t.Fatalf("token = %q expireAt = %d", token, expireAt)
	}
	data, err := client.CallAPI(context.Background(), token, "/demo/v1/queryTest", `{"a":1}`)
	if err != nil {
		t.Fatalf("CallAPI: %v", err)
	}
	if data == nil {
		t.Fatal("expected data")
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if got := fake.forms["/api/demo/v1/queryTest"].Get("body"); got != `{"a":1}` {
		t.Fatalf("body = %s", got)
	}
}

func TestNewClientValidation(t *testing.T) {
	if _, err := NewClient(Config{}); err == nil {
		t.Fatal("expected base_url error")
	}
	if _, err := NewClient(Config{BaseURL: "https://x", Password: "p"}); err == nil {
		t.Fatal("expected username error")
	}
}

func TestCallTokenRedactsSecretFromTransportErrors(t *testing.T) {
	client, err := NewClient(Config{
		BaseURL:  "http://127.0.0.1:1",
		Username: "tester",
		Password: "secret",
		Timeout:  2 * time.Second,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, _, callErr := client.CallToken(context.Background(), "app-1", "super-secret-value")
	if callErr == nil {
		t.Fatal("want transport error")
	}
	message := callErr.Error()
	if strings.Contains(message, "super-secret-value") || strings.Contains(message, "secret=") {
		t.Fatalf("transport error leaks secret: %s", message)
	}
}
