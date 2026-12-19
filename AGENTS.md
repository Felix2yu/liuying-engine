# AGENTS.md（liuying-engine）

跨仓库契约以 `Felix2yu/.github` 为准，尤其是 `docs/makefile.md`、`docs/build-script.md`。

## 项目概览

liuying-engine 是视频 / 图文内容抓取与下载引擎（CLI）：支持 B 站、抖音、小红书、X 等站点，
按画质 / 编码选择流并由 ffmpeg 合并。Go 1.27 纯 CLI（无 HTTP 服务），运行期依赖 `ffmpeg`。

## 目录

- `main.go`、`engine_cli.go`、`report.go`、`version.go`：命令入口与输出报告
- `site/`：各站点适配（`bilibili`、`douyin`、`xiaohongshu`、`x`、`ssr`）
- `auth/`：凭据存储（含环境变量 `env` profile）
- `fetch/`、`engine/`、`api/`、`c/`、`util/`：抓取、下载管线与公共工具
- `smoke/`：冒烟测试工具

## 命令

```bash
make build   # 构建二进制
make test    # 运行测试
make lint    # vet / 静态检查
make fmt     # gofmt
make clean
```

## 配置约定

- 无 HTTP 接口，不适用 `/healthz` 与 HTTP 错误信封；命令行错误走 stderr 与退出码。
- 凭据来自文件 profile 或环境变量 `env` profile：B 站使用 `SESSDATA` / `BILI_JCT` /
  `DEDE_USER_ID`，X 使用 `X_AUTH_TOKEN` / `X_CT0`，小红书使用 `XHS_WEB_SESSION` / `XHS_A1`；
  这组变量与 bili-history 现有约定对齐，属有意共享，不要单方面改名。
- 冒烟测试读取 `SMOKE_*` 环境变量（如 `SMOKE_BILIBILI_URL`），默认不联网执行。

## 改动后自查

1. `gofmt -l .` 无输出
2. `go vet ./...`
3. `go test ./...`
4. 涉及站点解析时注意不破坏已有导出字段与 CLI 参数

## 不要做

- 不要为统一而重命名与 bili-history 共享的 Cookie 环境变量。
- 不要把网络或 ffmpeg 原始错误包装成误导性的成功输出。
- 不要提交真实 Cookie / 令牌到仓库或测试夹具。
