# AGENTS.md — 仓库维护基线配置

本文件由维护 bot（GitHub巡查）按 `github-repo-maintainer` skill 的基线扫描写入（2026-12-17），每轮巡检直接复用；配置变化时同步更新。

## 巡检配置

- 插件 id：`io.github.jianfeigan.dbapi`
- 监听清单（repos）：`JianFeiGan/dbx-plugin-{zentao,archery,dbapi,dss,loghub}`
- 公开推送 remote（public_remote）：`origin`（推送前 `git remote -v` 核对）
- 版本号引用点（version_files）：
  - `package.json` → `version`
  - `manifest.json` → `version`
  - `backend/main.go` → `Version: "0.1.2"`（以及插件 ID）
  - `README.md` → 「版本：`0.1.2`」
  - `.dbx-store.json` → `releaseNotes`（以 `0.1.2:` 开头）
- 验证命令（checks）：
  - `cd backend && go vet ./... && go test ./...`
  - `node scripts/check-version.mjs`
  - 真实二进制冒烟：先 `cd backend && go build -o bin/dbx-plugin-dbapi .`，再 `python3 scripts/probe-mcp.py --exe backend/bin/dbx-plugin-dbapi`
- 下游（downstream）：
  - `type: dbx-store`
  - `repo: t8y2/dbx-store`
  - `fork: JianFeiGan/dbx-store`
  - `maintainer: t8y2`
  - `registration_file: automation/plugin-sources.json`（本仓库已登记，`autoUpdate: true`）
  - `guide: CONTRIBUTING.md`
  - `metadata_path: .dbx-store.json`（元数据按 release tag 读取；允许字段仅 `name description icon tags permissions source homepage license releaseNotes localizations`）
  - `candidate_path: candidates/io.github.jianfeigan.dbapi.json`

## 授权边界

- 可：修缺陷并发 patch、开/更新下游候选 PR。
- 需所有者确认：合并外部 PR、删 release、移 tag、force-push、重切已发版本。
- 对外部 PR 只发评审评论，不直接合并。

## 发布流程

1. 工作区干净，checks 全绿，version_files 中版本一致。
2. 缺陷升 patch；同步更新 version_files 与 `.dbx-store.json` 的 `releaseNotes`（写清 issue 号与一句改动）。
3. commit → `git tag vX.Y.Z` → 推送到 `origin`。
4. `gh release create vX.Y.Z --notes "..."`，等 `Release DBX plugin` workflow 成功；失败读完整日志按根因修。
5. 产物核验：下载目标包，sha256/size 与 `release-candidates.json` 一致；包内 manifest 的 id/version/publisher 与候选一致；二进制 `vcs.revision` 等于 tag 指向的 commit，`vcs.modified=false`。
6. 下游已登记 autoUpdate：等自动化 PR 出现，核对 candidate 的 sha256/size；门禁红原文 `awaiting ... signing` 属预期，等维护者签名，不手改下游生成文件。

## 基线快照（2026-12-17）

- open issues / open PRs：0 / 0
- 最近 release：`v0.1.2`（workflow run 47992752672 success）
- 商店已上架版本：0.1.2
- 下游在途 PR：无
