# DBAPI 查询插件验证证据

## v0.1.0 首个版本（2026-11-30）

新插件 `dbx-plugin-dbapi-mcp`（插件 ID `io.github.jianfeigan.dbapi`，连接类型 `dbapi-mcp`），不修改 archery / loghub 两个既有插件。

能力：

- 工作台三页签：接口列表（关键字/分组检索 + 详情）、试执行 SQL、试调用接口；
- 6 个只读 MCP 工具：`list_apis`、`get_api_detail`（支持按 name/path 解析）、`list_groups`、`list_datasources`、`execute_sql`、`call_api`；
- `execute_sql` 只读闸门：单条 SELECT/SHOW/DESC/EXPLAIN/WITH；先替换 DBAPI 的 `${var}` / `#{var}` 占位符再校验，避免变量名误判；
- 数据源接口的 `password` 字段在 sidecar 边界剔除；管理台与调用侧凭证只存 sidecar 内存。

契约实测（`https://dbapi.example.com`，版本 3.2.0）：

| 用途 | 端点 | 结果 |
| --- | --- | --- |
| 登录 | `POST /user/login` | `msg` 即 token |
| 鉴权 | `Authorization: <token>` | 失效为 401 或 200+空 body |
| 接口列表 | `POST /apiConfig/getAll` | 674 个接口 |
| 接口详情 | `POST /apiConfig/detail/{id}` | `sqlList[].sqlText` / `params` / `jsonParam` |
| SQL 试执行 | `POST /apiConfig/sql/execute` | `{success,data}` |
| 调用 token | `GET /token/generate?appid=&secret=` | `{token,expireAt}` |
| 接口调用 | `POST /api/{path}` | `{success,data,state}` |

验证结果：

```text
$ (backend) go vet ./...                  PASS
$ (backend) go test ./...                 ok dbapi / ok rpc（8 + 9 项）
$ node scripts/check-version.mjs          version check ok: 0.1.0
$ python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-dbapi      PROBE PASS（22 项）
$ python3 scripts/probe-mcp.py --exe <包内 sidecar>                    PROBE PASS
$ UI mock 桥（本地 http.server + chrome-devtools）
  接口列表 2 行、分组/数据源下拉值正确；详情加载 SQL；试执行 SQL 返回 1 行；
  「带入详情接口」后试调用成功、响应 JSON 正常渲染。
```

真实环境联调（sidecar 直连测试环境，管理台账号 + 调用侧 app 凭证）：

```text
connection/test   success=true version=3.2.0 username=<管理台账号>
list_apis         keyword=queryDemoActionMetrics → 命中 queryDemoActionMetricsSumData
get_api_detail    name=queryDemoActionMetricsSumData → 2154 字节详情（含 SQL 模板）
execute_sql       select count(1) from demo_db.demo_table → cnt=0
call_api          demo/v1/queryMonthlyStatementTotal → 分页数据
list_datasources  23 个数据源，响应不含 password
```

产物：5,687,111 字节，sha256 `0f1478e6fdc8cea4e71ec402bd4803d1784c883b75e124c19d272ff986f1ece7`。已安装到本机 DBX（activation sequence 1，`previousVersion` 为空，包内 checksums 全部通过）。

未验证：私有接口（`previlege=0`）需要 app 授权到对应分组，测试仅验证了 调用侧 app 已授权组内的接口；管理台「新建/修改接口」等写操作未实现，也未验证。

## 2026-11-30 可用性回归

```text
$ (backend) go vet ./...                  VET_OK
$ (backend) go test ./...                 ok dbapi / ok rpc
$ python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-dbapi           PROBE PASS（22 项）
$ python3 scripts/probe-mcp.py --exe <已安装 0.1.0 包内 sidecar>             PROBE PASS（22 项）
$ 已安装包 checksums.json                 5/5 PASS
$ activation                               sequence 2，packageSha256 0f1478e6…（与 dist 产物一致）
```

DBX 宿主端到端未执行，原因不在插件：

- DBX 进程启动于 2026-11-27 15:06，插件 2026-11-30 16:30 才激活；新插件未被运行中的 DBX 加载，连接类型与 6 个 MCP 工具尚不存在。
- DBX 中尚无 DBAPI 连接，无法从宿主侧发起 connection/test 与工作台操作。

待用户操作后补测：重启 DBX → 新建「DBAPI 查询 (MCP)」连接 → 工作台三页签与测试连接 → 重连 dbx MCP 后验证 6 个工具。

## 2026-11-30 新 app 真实环境回归

DBX 已创建连接 `DBAPI`（`io.github.jianfeigan.dbapi`，app 为 `demo_app`，管理台账号 `demo-user`）。使用已安装 0.1.0 包内 sidecar 直连测试环境回归：

```text
connection/test    PASS  version=3.2.0
mcp/tools          PASS  6 个只读工具
list_datasources   PASS  23 个（不含 password）
execute_sql        PASS  select count(1) from demo_db.demo_table → cnt=0
list_apis          PASS  命中 queryMonthlyStatementTotal（groupId=101）
get_api_detail     PASS  返回 SQL 模板、参数与 jsonParam 示例
call_api           PASS  demo/v1/queryMonthlyStatementTotal 返回分页数据
```

两轮失败均定位在 DBAPI 侧数据条件，不是插件缺陷：

- 首轮 `call_api` 返回 401「Token Invalid!」：`GET /token/generate` 正常签发 token，同一 token 请求其他路径返回「Api not exists」而非鉴权失败；管理台查询 `demo_app` 已授权分组为 `[]`，即 app 未授权任何分组。用户授权全部分组后网关放行。
- 次轮返回 500「could not found value : monthId」：接口要求业务参数，按详情 `jsonParam` 传入 `start/pageSize/monthId/supplierId` 后成功返回数据。

DBX 宿主回归（`/mcp` 重连后，经连接 `DBAPI` 调用）：

```text
list_groups        PASS  total=28
list_apis          PASS  total=1（queryMonthlyStatementTotal）
get_api_detail     PASS  SQL 模板 + jsonParam
list_datasources   PASS  total=23（不含 password）
execute_sql        PASS  rowCount=1
call_api           PASS  返回 list/page 分页数据
```

结论：插件在 DBX 宿主侧端到端可用。
