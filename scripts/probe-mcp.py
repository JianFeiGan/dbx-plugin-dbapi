"""Drive the packaged DBAPI sidecar's MCP bridge over JSON Lines with a fake DBAPI console.

Checks:
  - mcp/tools lists six read-only tools;
  - console login + /system/version for connection/test;
  - list_apis paging, keyword search and group filter;
  - get_api_detail resolves by name and returns sqlList;
  - list_groups / list_datasources (password never leaves the sidecar);
  - execute_sql is gated to read-only SQL and forwards datasource/params;
  - call_api exchanges appid/secret for a token and posts the body;
  - unknown tools and write SQL are rejected without reaching DBAPI.

Usage:
  python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-dbapi
"""

import argparse
import json
import subprocess
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

LOGIN_CALLS = 0
FORMS = {}
BODIES = {}
AUTH_HEADERS = []
TOKEN_QUERIES = []
VALID_TOKEN = "token-1"


class FakeDBAPI(BaseHTTPRequestHandler):
    def log_message(self, *args):  # silence
        pass

    def _send(self, payload, code=200):
        body = json.dumps(payload, ensure_ascii=False).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json;charset=utf-8")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def _form(self):
        length = int(self.headers.get("Content-Length", 0))
        raw = self.rfile.read(length).decode("utf-8", "replace")
        return {key: values[0] for key, values in parse_qs(raw).items()}

    def _authorized(self):
        token = self.headers.get("Authorization") or ""
        AUTH_HEADERS.append(token)
        if token != VALID_TOKEN:
            # DBAPI 的失效语义：200 + 空 body。
            self.send_response(200)
            self.send_header("Content-Length", "0")
            self.end_headers()
            return False
        return True

    def do_GET(self):
        global TOKEN_QUERIES
        path = self.path.split("?")[0]
        if path == "/token/generate":
            query = {key: values[0] for key, values in parse_qs(urlparse(self.path).query).items()}
            TOKEN_QUERIES.append(query)
            if query.get("secret") != "app-secret":
                self._send({"success": False, "msg": "appid or secret error"})
                return
            self._send({"appId": query.get("appid"), "token": "call-token", "expireAt": 1796030061480})
            return
        self._send({"detail": "not found"}, 404)

    def do_POST(self):
        global LOGIN_CALLS
        path = self.path.split("?")[0]
        form = self._form()

        if path == "/user/login":
            LOGIN_CALLS += 1
            FORMS[path] = form
            if form.get("username") != "tester" or form.get("password") != "secret":
                self._send({"success": False, "msg": "username or password error"})
                return
            self._send({"success": True, "msg": VALID_TOKEN})
            return

        if path.startswith("/api/"):
            # 调用侧网关：Authorization 直接是 token，不走管理台会话。
            if (self.headers.get("Authorization") or "") != "call-token":
                self._send({"success": False, "msg": "Token Invalid!"}, 401)
                return
            BODIES[path] = form
            self._send({"success": True, "data": {"list": [{"id": 1}]}, "state": {"code": 2000000}})
            return

        if not self._authorized():
            return
        FORMS[path] = form

        if path == "/system/version":
            self._send("3.2.0")
            return
        if path == "/apiConfig/getAll":
            self._send([
                {"id": "id-1", "name": "queryDemoActionMetricsListData",
                 "path": "demo/v1/queryDemoActionMetricsListData", "datasourceId": "ds-1",
                 "groupId": "g-1", "status": 1, "params": "[]", "note": "eBay 看板",
                 "updateTime": "2026-11-30 12:00:11"},
                {"id": "id-2", "name": "queryMonthlyStatementTotal",
                 "path": "demo/v1/queryMonthlyStatementTotal", "datasourceId": "ds-1",
                 "groupId": "g-1", "status": 1, "params": "[]"},
            ])
            return
        if path == "/apiConfig/search":
            self._send([{"id": "id-2", "name": "queryMonthlyStatementTotal"}])
            return
        if path.startswith("/apiConfig/detail/"):
            self._send({
                "id": "id-1", "name": "queryDemoActionMetricsListData",
                "path": "demo/v1/queryDemoActionMetricsListData", "datasourceId": "ds-1",
                "params": "[{\"name\":\"selectFields\",\"type\":\"String\"}]",
                "contentType": "application/json",
                "sqlList": [{"id": 1, "sqlText": "SELECT ${selectFields} FROM t LIMIT #{start},#{pageSize}"}],
            })
            return
        if path == "/group/getAll/":
            self._send([{"id": "g-1", "name": "platform"}])
            return
        if path == "/datasource/getAll":
            self._send([{"id": "ds-1", "name": "clickhouse_demo", "type": "clickhouse",
                         "driver": "ru.yandex.clickhouse.ClickHouseDriver",
                         "password": "should-not-leak"}])
            return
        if path == "/apiConfig/sql/execute":
            self._send({"success": True, "data": [{"cnt": 1}]})
            return
        self._send({"detail": "not found"}, 404)


def call(proc, message):
    proc.stdin.write(json.dumps(message) + "\n")
    proc.stdin.flush()
    line = proc.stdout.readline().strip()
    return json.loads(line) if line else {}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--exe", required=True)
    args = parser.parse_args()

    server = ThreadingHTTPServer(("127.0.0.1", 0), FakeDBAPI)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    port = server.server_address[1]
    base_url = f"http://127.0.0.1:{port}"

    proc = subprocess.Popen(
        [args.exe],
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        encoding="utf-8",
        errors="replace",
    )

    lifecycle = {
        "connection": {
            "id": "conn-1",
            "name": "DBAPI",
            "username": "tester",
            "password": "secret",
            "external_config": {"base_url": base_url, "app_id": "app-1"},
            "secrets": {"app_secret": "app-secret"},
        },
        "runtime": {"host": "127.0.0.1", "port": port},
    }

    checks = []
    request_id = [0]

    def rpc(method, params):
        request_id[0] += 1
        return call(proc, {"jsonrpc": "2.0", "id": request_id[0], "method": method, "params": params})

    def mcp_call(tool, arguments, life=lifecycle):
        return rpc("mcp/call", {"tool": tool, "arguments": arguments, "lifecycle": life})

    def text_of(response):
        return response.get("result", {}).get("content", [{}])[0].get("text", "")

    def is_error(response):
        return response.get("result", {}).get("isError") is True

    try:
        init = rpc("plugin/initialize", {"host": {"protocolVersions": [1]}})
        checks.append(("initialize", "result" in init))

        connection_test = rpc("connection/test", lifecycle)
        result = connection_test.get("result", {})
        checks.append(
            (
                "connection/test logs in and reads version",
                result.get("success") is True
                and result.get("version") == "3.2.0"
                and result.get("username") == "tester",
            )
        )

        connect = rpc("connection/connect", lifecycle)
        checks.append(("connection/connect succeeds", connect.get("result", {}).get("success") is True))

        tools = rpc("mcp/tools", {})
        tool_list = tools.get("result", {}).get("tools", [])
        names = {tool.get("name") for tool in tool_list}
        write_names = {
            tool.get("name")
            for tool in tool_list
            if tool.get("annotations", {}).get("readOnlyHint") is not True
        }
        checks.append(("6 tools listed", len(tool_list) == 6))
        checks.append(
            (
                "all expected tools present",
                {"list_apis", "get_api_detail", "list_groups",
                 "list_datasources", "execute_sql", "call_api"} <= names,
            )
        )
        checks.append(("all tools read-only", write_names == set()))
        checks.append(
            (
                "all tools declare connectionId",
                all("connectionId" in tool.get("inputSchema", {}).get("properties", {}) for tool in tool_list),
            )
        )

        apis = mcp_call("list_apis", {})
        checks.append(
            (
                "list_apis returns total and rows",
                not is_error(apis)
                and '"total":2' in text_of(apis)
                and "queryDemoActionMetricsListData" in text_of(apis),
            )
        )

        paged = mcp_call("list_apis", {"limit": 1, "offset": 1})
        checks.append(
            (
                "list_apis supports paging",
                not is_error(paged) and '"offset":1' in text_of(paged),
            )
        )
        checks.append(("list_apis does not hit search without keyword", "/apiConfig/search" not in FORMS))

        search = mcp_call("list_apis", {"keyword": "Monthly", "field": "name", "groupId": "g-1"})
        checks.append(
            (
                "list_apis forwards search filters",
                not is_error(search)
                and FORMS.get("/apiConfig/search", {}).get("keyword") == "Monthly"
                and FORMS.get("/apiConfig/search", {}).get("field") == "name"
                and FORMS.get("/apiConfig/search", {}).get("groupId") == "g-1",
            )
        )

        detail = mcp_call("get_api_detail", {"name": "queryDemoActionMetricsListData"})
        checks.append(
            (
                "get_api_detail resolves by name and returns SQL",
                not is_error(detail)
                and "SELECT ${selectFields} FROM t" in text_of(detail)
                and "queryDemoActionMetricsListData" in text_of(detail),
            )
        )
        missing = mcp_call("get_api_detail", {"name": "not-exists"})
        checks.append(("unknown API name is an error", is_error(missing)))

        groups = mcp_call("list_groups", {})
        checks.append(("list_groups returns groups", not is_error(groups) and "platform" in text_of(groups)))

        datasources = mcp_call("list_datasources", {})
        checks.append(
            (
                "list_datasources hides passwords",
                not is_error(datasources)
                and "clickhouse_demo" in text_of(datasources)
                and "should-not-leak" not in text_of(datasources),
            )
        )

        before_exec = FORMS.get("/apiConfig/sql/execute")
        write_sql = mcp_call("execute_sql", {"datasourceId": "ds-1", "sql": "delete from t"})
        checks.append(("write SQL rejected", is_error(write_sql) and "只读校验" in text_of(write_sql)))
        checks.append(("write SQL never reaches DBAPI", FORMS.get("/apiConfig/sql/execute") == before_exec))

        templated = mcp_call(
            "execute_sql",
            {
                "datasourceId": "ds-1",
                "sql": "SELECT ${selectFields} FROM t WHERE x = #{updateFields} LIMIT ${start},#{pageSize}",
                "params": json.dumps({"selectFields": "id", "start": 0, "pageSize": 10}),
            },
        )
        checks.append(("templated SELECT accepted", not is_error(templated) and '"rowCount":1' in text_of(templated)))
        exec_form = FORMS.get("/apiConfig/sql/execute", {})
        checks.append(
            (
                "execute_sql renders ${} locally and keeps #{} bindings",
                exec_form.get("datasourceId") == "ds-1"
                and exec_form.get("params") == json.dumps({"selectFields": "id", "start": 0, "pageSize": 10})
                and exec_form.get("sql") == "SELECT id FROM t WHERE x = #{updateFields} LIMIT 0,#{pageSize}",
            )
        )

        before_rejected = FORMS.get("/apiConfig/sql/execute")
        injected = mcp_call(
            "execute_sql",
            {
                "datasourceId": "ds-1",
                "sql": "select * from t where a = '${v}'",
                "params": json.dumps({"v": "1'; drop table t; --"}),
            },
        )
        checks.append(
            ("template param injection rejected", is_error(injected) and "只读校验" in text_of(injected))
        )
        hash_sql = mcp_call("execute_sql", {"datasourceId": "ds-1", "sql": "select 1 # ; drop table t"})
        checks.append(("hash comment cannot hide writes", is_error(hash_sql)))
        into_sql = mcp_call("execute_sql", {"datasourceId": "ds-1", "sql": "select * into t2 from t"})
        checks.append(("select into rejected", is_error(into_sql)))
        checks.append(
            ("rejected templates never reach DBAPI", FORMS.get("/apiConfig/sql/execute") == before_rejected)
        )

        called = mcp_call(
            "call_api",
            {"path": "demo/v1/queryDemoActionMetricsListData", "body": {"selectFields": "id", "pageSize": 2}},
        )
        checks.append(("call_api succeeds", not is_error(called) and '"data"' in text_of(called)))
        checks.append(
            (
                "call_api exchanges appid/secret for a token",
                TOKEN_QUERIES
                and TOKEN_QUERIES[-1].get("appid") == "app-1"
                and TOKEN_QUERIES[-1].get("secret") == "app-secret",
            )
        )

        unknown = mcp_call("drop_table", {})
        checks.append(("unknown tool is an error", is_error(unknown)))

        login_before = LOGIN_CALLS
        rpc("connection/connect", lifecycle)
        checks.append(("session is reused across calls", LOGIN_CALLS == login_before))
    finally:
        proc.stdin.close()
        proc.wait(timeout=5)
        server.shutdown()

    failed = [name for name, ok in checks if not ok]
    for name, ok in checks:
        print(("PASS " if ok else "FAIL ") + name)
    print("PROBE " + ("PASS" if not failed else "FAIL"))
    if failed:
        raise SystemExit(1)


if __name__ == "__main__":
    main()
