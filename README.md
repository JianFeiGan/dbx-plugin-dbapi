# DBAPI 查询 · DBX 插件

在 DBX 内连接 [DBAPI](https://github.com/freakchick/DBApi) 大数据平台管理台，搜索接口、查看接口 SQL 与参数，试执行只读 SQL、试调用数据接口，并通过只读 MCP 工具供外部 AI 使用。

- 插件 ID：`io.github.jianfeigan.dbapi`
- 连接类型：`dbapi-mcp`
- 版本：`0.1.2`
- 形态：Go sidecar + 单文件静态工作台
- 许可证：Apache-2.0

## 功能

| 能力 | 说明 |
| --- | --- |
| 连接 | 管理台账号登录（`POST /user/login`，响应 `msg` 即 token）；会话失效自动重登一次 |
| 接口列表 | 按关键字（名称 / 路径 / 备注）与分组搜索；674 个接口场景默认取 200 条，MCP 侧支持 offset 翻页 |
| 接口详情 | SQL 模板（`sqlList`，可多条）、参数定义（`params`）、默认请求体（`jsonParam`）、数据源、上线状态；支持一键复制 |
| 试执行 SQL | 指定数据源执行单条只读 SQL，支持 DBAPI 占位符 `${var}` / `#{var}`；结果按行展示 JSON |
| 试调用接口 | 用连接配置的 appid/secret 换调用 token，再 `POST /api/{path}`；请求体与响应 JSON 直接展示 |
| 安全 | 管理端与调用端均只读使用；MCP 六工具全部 `access: read`；数据源列表不返回密码 |

## 工作台

三个页签：

1. **接口列表**：左侧可按关键字/分组检索，表格列出名称、路径、分组、上线状态与更新时间；点击行在右侧加载 SQL 与参数。
2. **试执行 SQL**：选择数据源、粘贴 SQL 与参数 JSON 执行；只放行 `SELECT / SHOW / DESC / EXPLAIN / WITH`。
3. **试调用接口**：输入接口路径与请求体；「带入详情接口」可从刚查看的接口填充路径与默认请求体。

## MCP 工具

| 工具 | 作用 | DBAPI 端点 | 访问 |
| --- | --- | --- | --- |
| `list_apis` | 列出/搜索接口；支持 keyword、field、groupId、limit、offset | `POST /apiConfig/getAll`、`/apiConfig/search` | 只读 |
| `get_api_detail` | 按 apiId / name / path 查看接口详情（含 SQL） | `POST /apiConfig/detail/{id}` | 只读 |
| `list_groups` | 接口分组 | `POST /group/getAll/` | 只读 |
| `list_datasources` | 数据源元数据（不含密码） | `POST /datasource/getAll` | 只读 |
| `execute_sql` | 只读 SQL 试执行 | `POST /apiConfig/sql/execute` | 只读 |
| `call_api` | 通过调用侧网关调用数据接口 | `GET /token/generate` + `POST /api/{path}` | 只读 |

`get_api_detail` 支持按名称解析：AI 只知道 `queryDemoActionMetricsSumData` 时无需先查 ID。

`execute_sql` 的只读闸门：只允许单条 `SELECT/SHOW/DESC/EXPLAIN/WITH`，拒绝 DML/DDL、多语句、`SELECT … INTO` 与 `FOR UPDATE` 等。`${var}` 文本占位符会先用 params 在本地渲染，再对**渲染后的实际执行文本**做校验（params 必须覆盖全部 `${var}`，且必须是 JSON 对象）；`#{var}` 作为绑定参数保留，`#` 不作为注释处理，避免方言差异被利用。真正的边界仍是 DBAPI 数据源账号权限。

## 实测契约（测试环境，2026-11-30）

管理台 `https://dbapi.example.com`（版本 3.2.0，standalone）：

| 用途 | 请求 | 关键返回 |
| --- | --- | --- |
| 登录 | `POST /user/login`，form `username` / `password` | `{success, msg}`，`msg` 即 token |
| 会话鉴权 | 请求头 `Authorization: <token>`（无 Bearer 前缀） | 失效时 `401`（无 token）或 `200` + 空 body |
| 接口列表 | `POST /apiConfig/getAll` | 数组，674 个接口 |
| 接口搜索 | `POST /apiConfig/search`，form `keyword` / `field` / `groupId` | 数组 |
| 接口详情 | `POST /apiConfig/detail/{id}` | 含 `sqlList[].sqlText`、`params`、`jsonParam`、`datasourceId` |
| 分组 | `POST /group/getAll/` | `[{id,name}]` |
| 数据源 | `POST /datasource/getAll` | 含 `password` 字段，插件已剔除 |
| SQL 试执行 | `POST /apiConfig/sql/execute`，form `sql` / `datasourceId` / `params` | `{success, data:[...]}` |
| 参数解析 | `POST /apiConfig/parseParam`，form `sql` | `{data:[{value}]}` |
| 管理台版本 | `POST /system/version` | 裸文本 `3.2.0` |
| 调用 token | `GET /token/generate?appid=&secret=` | `{token, expireAt, appId}` |
| 数据接口调用 | `POST /api/{path}`，头 `Authorization: <token>` | `{success, data, state}` |

> 接口权限：私有接口（`previlege=0`）需要 app 被授权到对应分组；公共接口（`previlege=1`）可直接调用。调用侧 app 需要被授权后才能访问对应分组的接口。

## 连接配置

| 字段 | 说明 |
| --- | --- |
| DBAPI 管理台地址 | 填写你的 DBAPI 管理台地址（插件会归一化到站点根） |
| 用户名 / 密码 | 管理台账号；密码只在 sidecar 进程内存中使用，不落盘 |
| 调用 appid / secret | 可选；用于工作台「试调用接口」与 MCP `call_api` |
| 请求超时 | 默认 30 秒 |
| 跳过 TLS 证书校验 | 仅内网自签证书场景开启 |

## 构建与验证

```bash
cd backend
go vet ./...
go test ./...
cd ..
node scripts/check-version.mjs
python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-dbapi

# 打包（需要 Go 在 PATH）
npx --yes @dbx-app/plugin-cli@0.1.9 package .
```

`scripts/probe-mcp.py` 使用 fake DBAPI 覆盖 26 项检查：6 个只读工具、登录与版本解析、列表分页/搜索、按名解析详情、密码不外泄、写 SQL 拦截、模板 SQL 参数透传、调用侧 token 与 body 透传、未知工具拒绝、会话复用。

### 打包产物

发布由 GitHub Release 触发（`.github/workflows/plugin-release.yml` 调用官方 reusable workflow），自动为 5 个平台构建未签名 `.dbxp` 与 `artifact.json`，见 [Releases](https://github.com/JianFeiGan/dbx-plugin-dbapi/releases)。

安装：DBX 插件中心 → 设置 → 允许未签名开发包 → 从文件安装对应 `.dbxp`。

### 真实联调

已用测试环境实测（2026-11-30，管理台账号 + 调用侧 app 凭证）：

- `connection/test`：登录成功，`/system/version` 返回 `3.2.0`
- `list_apis`：按名称检索到 `queryDemoActionMetricsSumData`
- `get_api_detail`：按名称解析并返回 2.1 KB 详情（SQL 模板 + 参数）
- `execute_sql`：`select count(1) from demo_db.demo_table` 返回 `cnt=0`
- `call_api`：`demo/v1/queryMonthlyStatementTotal` 返回分页数据
- `list_datasources`：23 个数据源，响应不含 `password`
