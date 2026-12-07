package rpc

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
)

type rpcFake struct {
	*httptest.Server

	mu     sync.Mutex
	valid  bool
	forms  map[string]url.Values
	bodies map[string]string
}

func newRPCFake() *rpcFake {
	fake := &rpcFake{forms: map[string]url.Values{}, bodies: map[string]string{}}
	mux := http.NewServeMux()

	writeJSON := func(w http.ResponseWriter, payload any) {
		w.Header().Set("Content-Type", "application/json;charset=utf-8")
		_ = json.NewEncoder(w).Encode(payload)
	}

	mux.HandleFunc("/user/login", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		fake.mu.Lock()
		fake.forms["/user/login"] = r.PostForm
		ok := r.PostForm.Get("username") == "tester" && r.PostForm.Get("password") == "secret"
		if ok {
			fake.valid = true
		}
		fake.mu.Unlock()
		if !ok {
			writeJSON(w, map[string]any{"success": false, "msg": "username or password error"})
			return
		}
		writeJSON(w, map[string]any{"success": true, "msg": "token-1"})
	})

	guard := func(h func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			fake.mu.Lock()
			valid := fake.valid && r.Header.Get("Authorization") == "token-1"
			fake.mu.Unlock()
			if !valid {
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
		writeJSON(w, []any{
			map[string]any{"id": "id-1", "name": "queryDemoActionMetricsListData", "path": "demo/v1/queryDemoActionMetricsListData", "datasourceId": "ds-1", "groupId": "g-1", "status": 1, "params": "[]"},
			map[string]any{"id": "id-2", "name": "queryMonthlyStatementTotal", "path": "demo/v1/queryMonthlyStatementTotal", "datasourceId": "ds-1", "groupId": "g-1", "status": 1, "params": "[]"},
		})
	}))
	mux.HandleFunc("/apiConfig/search", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []any{map[string]any{"id": "id-1", "name": "queryDemoActionMetricsListData"}})
	}))
	mux.HandleFunc("/apiConfig/detail/", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"id": "id-1", "name": "queryDemoActionMetricsListData", "datasourceId": "ds-1",
			"sqlList": []any{map[string]any{"id": 1, "sqlText": "SELECT ${selectFields} FROM t LIMIT #{start},#{pageSize}"}},
		})
	}))
	mux.HandleFunc("/group/getAll/", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []any{map[string]any{"id": "g-1", "name": "platform"}})
	}))
	mux.HandleFunc("/datasource/getAll", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, []any{map[string]any{"id": "ds-1", "name": "clickhouse_demo", "type": "clickhouse", "password": "MUAjdm5NTHY="}})
	}))
	mux.HandleFunc("/apiConfig/sql/execute", guard(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"success": true, "data": []any{map[string]any{"cnt": 1}}})
	}))
	mux.HandleFunc("/token/generate", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("secret") != "app-secret" {
			writeJSON(w, map[string]any{"success": false, "msg": "appid or secret error"})
			return
		}
		writeJSON(w, map[string]any{"appId": "app-1", "token": "call-token", "expireAt": 1796030061480})
	})
	mux.HandleFunc("/api/demo/v1/queryDemoActionMetricsListData", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "call-token" {
			w.WriteHeader(http.StatusUnauthorized)
			writeJSON(w, map[string]any{"success": false, "msg": "Token Invalid!"})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		fake.mu.Lock()
		encoded, _ := json.Marshal(body)
		fake.bodies[r.URL.Path] = string(encoded)
		fake.mu.Unlock()
		writeJSON(w, map[string]any{"success": true, "data": map[string]any{"list": []any{map[string]any{"id": 1}}}, "state": map[string]any{"code": 2000000}})
	})

	fake.Server = httptest.NewServer(mux)
	return fake
}

func (f *rpcFake) hostPort() (string, int) {
	u, _ := url.Parse(f.URL)
	return u.Hostname(), mustAtoi(u.Port())
}

func mustAtoi(value string) int {
	parsed := 0
	for _, c := range value {
		parsed = parsed*10 + int(c-'0')
	}
	return parsed
}

func connectParams(fake *rpcFake, mutate func(payload map[string]any)) json.RawMessage {
	host, port := fake.hostPort()
	payload := map[string]any{
		"connectionId": "conn-1",
		"connection": map[string]any{
			"id":       "conn-1",
			"name":     "DBAPI",
			"host":     host,
			"port":     port,
			"username": "tester",
			"password": "secret",
			"external_config": map[string]any{
				"scheme":               "http",
				"auth_mode":            "session",
				"timeout_secs":         5,
				"app_id":               "app-1",
				"insecure_skip_verify": false,
			},
			"secrets": map[string]any{"app_secret": "app-secret"},
		},
		"runtime": map[string]any{"host": host, "port": port},
	}
	if mutate != nil {
		mutate(payload)
	}
	encoded, _ := json.Marshal(payload)
	return encoded
}
