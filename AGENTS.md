# AGENTS.md — Komari Agent Stable 工作规则

本仓库维护 Komari Stable 的监控探针、安装/接管脚本与自更新供应链（仅监控，无远程控制）。

## 按需查阅

- 基线差异与参数说明：`UPSTREAM.md`、`readme.md`；CI 门禁：`.github/REQUIRED_CHECKS.md`。
- 先沿任务定位 `protocol/v2/`、`server/`、`update/` 或安装脚本，不先递归扫描全仓库。

## 核心红线

- **v2 协议冻结**：已有方法与字段不得改名/删除；新增字段保持可选，旧 Server/Agent 须向后兼容；`capability` 如实上报。
- **永久仅监控**：不得恢复远程命令、交互终端或文件管理实现；旧远控方法仅作明确拒绝。
- **安装与自更新安全**：安装、接管与自更新须校验下载文件校验和后原子替换；接管官方 Agent 时原样保留 systemd 参数、endpoint 与 token，禁止将真实凭据写入日志或测试。
- **不可变发布**：禁止 force push 或覆盖既有 tag / Release 资产。

## 分级验证

- **纯文档改动**：运行 `git diff --check`（改 workflow 时补跑 `python3 .github/scripts/check-workflow-pins.py`）。
- **Go 代码改动**：运行 `go test ./... -count=1 -skip 'TestICMPPing|TestTCPPing|TestHTTPPing'` 与 `go vet ./...`（涉及公网 Ping 测试按需单独验证）。
- **安装 / 更新 / 发布脚本改动**：补跑 `.github/scripts/` 与 `.github/tests/` 对应检查脚本；涉及 Windows 路径时验证 Windows 构建。
- **重型门禁**：`govulncheck`、CodeQL、`gitleaks`、跨平台供应链与隔离环境安装测试交由 GitHub Actions 门禁执行。

## 合并与发布

- 变更经 PR 合入 `stable` 并通过 `.github/REQUIRED_CHECKS.md`；行为变更同步更新 `UPSTREAM.md` 与 `readme.md`。
- 正式版与 Snapshot 通道保持分离；仓库发布与线上主机安装/升级分别按明确授权执行。
