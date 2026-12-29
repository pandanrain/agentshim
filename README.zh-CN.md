<div align="center">

# agentshim

**统一、无状态的 Go 执行垫片与 CLI，用于调用本机 AI 编程 CLI（`claude`、`codex`、`gemini`、`antigravity`、`codebuddy`、`deepseek`）及声明式外部引擎插件（`engine.yaml`）。**

[![CI](https://github.com/pandanrain/agentshim/actions/workflows/ci.yml/badge.svg)](https://github.com/pandanrain/agentshim/actions/workflows/ci.yml)
[![Release](https://img.shields.io/badge/Release-v0.1.0-34d399.svg)](https://github.com/pandanrain/agentshim/releases/tag/v0.1.0)
[![License: Apache-2.0](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.25%20Stateless%20Shim-00ADD8.svg)](go.mod)

[English](README.md) | **简体中文**

[效果演示](#效果演示) · [核心特性](#为什么选择-agentshim) · [支持引擎](#支持的引擎) · [Go 库快速接入](#go-库快速上手) · [CLI 用法](#cli-用法) · [声明式插件 (`engine.yaml`)](#声明式外部插件-engineyaml)

</div>

---

`agentshim` **不是** 又一个 LLM 框架——它不保存任何 API Key，不跑提示词循环，也不绑定上层编排意见。就像容器领域的 `containerd-shim`，它直接架设在本地编码 CLI 之上，专注解决 **引擎/模型/推理强度探测**、**进程组生命周期安全**、**权限边界隔离** 与 **标准化流式事件输出**。

基于 **Apache-2.0** 协议开源。

## 效果演示

> 实机录制 `agentshim probe` 探测、`codex` 与 `antigravity` 跨引擎统一 NDJSON 流式事件，以及 `engine.yaml` 声明式插件接入：

<p align="center">
  <img src="assets/agentshim-demo.gif" alt="agentshim 实机演示 — 引擎探测、统一 NDJSON 事件流与 engine.yaml 插件" width="820" />
</p>

<p align="center">
  <strong>完整 1080p 有声宣传片与高清封面：</strong>
  <a href="https://github.com/pandanrain/agentshim/releases/download/v0.1.0/agentshim-promo-zh-16x9.mp4">▶ 16:9 中文横屏 (1080p)</a> ·
  <a href="https://github.com/pandanrain/agentshim/releases/download/v0.1.0/agentshim-promo-zh-9x16.mp4">📱 9:16 中文竖屏</a> ·
  <a href="https://github.com/pandanrain/agentshim/releases/download/v0.1.0/cover-zh-16x9.png">🖼️ 16:9 中文封面</a> ·
  <a href="https://github.com/pandanrain/agentshim/releases/download/v0.1.0/agentshim-promo-en-16x9.mp4">🌐 English Edition (1080p)</a>
</p>

## 为什么选择 agentshim？

- **引擎、模型与推理强度自动探测**：自动发现本机已安装的 CLI 可执行文件、版本、真实可用模型以及支持的推理强度档位（实时读取子命令或本地缓存）。
- **标准化 NDJSON 流式事件解析**：将各家异构的 stdout JSONL/文本输出统一归一化为强类型 `Event` 模型（`text_delta`、`text`、`thinking`、`tool_start`、`tool_update`、`tool_end`、`session`、`usage`、`log`、`error`、`done`）。
- **生产级进程安全**：独立操作系统进程组隔离（Unix `Setpgid: true`），取消或空闲超时触发 `SIGTERM` -> `SIGKILL` 级联清理，支持总墙钟耗时上限、10 MiB 有界行扫描器、环境变量前缀剥离与并发槽位控制。
- **默认只读安全门控**：一等公民支持 `read-only`、`workspace-write`、`full-auto` 与 `ask` 审批模式，精准映射至各引擎原生安全参数。
- **声明式插件协议**：通过 `<dir>/<id>/engine.yaml`（`probe` / `run` JSON-over-stdio）即插即用扩展自定义 CLI Agent，内置路径逃逸校验并封禁高危环境变量（`LD_PRELOAD`、`DYLD_*`、`PATH` 等）。

## 支持的引擎

| Engine ID | CLI 可执行文件 | 模型与推理强度探测 | 会话恢复 | 审批模式 |
| --- | --- | --- | --- | --- |
| `claude` | `claude` | 内置目录（`Sonnet 4.6`、`Opus 4.6`、`Haiku 4.5`） | 支持 | `read-only`、`workspace-write`、`full-auto`、`ask` |
| `codex` | `codex` | `$CODEX_HOME/models_cache.json` + `config.toml`（`-c model_reasoning_effort`） | 支持 | `read-only`、`workspace-write`、`full-auto`、`ask` |
| `gemini` | `gemini` | 内置目录（`Gemini 2.5 Pro`、`Gemini 2.5 Flash`） | 支持 | `read-only`、`workspace-write`、`full-auto`、`ask` |
| `antigravity` | `agy` | 实时 `agy models`（自动按 `-(low\|medium\|high\|xhigh\|max)` 归组） | 支持 | `read-only`、`workspace-write`、`full-auto`、`ask` |
| `codebuddy` | `codebuddy` | `~/.codebuddy/local_storage/*.info`（带 `codebuddy --help` 回退） | 支持 | `read-only`、`workspace-write`、`full-auto`、`ask` |
| `deepseek` | `dsh` | 实时 `dsh --profile headless --dump-config` | 支持 | `read-only`、`workspace-write`、`full-auto`、`ask` |

## Go 库快速上手

```go
package main

import (
	"context"
	"fmt"
	"time"

	"github.com/pandanrain/agentshim"
	"github.com/pandanrain/agentshim/adapters"
)

func main() {
	r := agentshim.New(
		adapters.Builtin(),
		agentshim.WithMaxConcurrency(2),
		agentshim.WithDefaultIdleTimeout(3*time.Minute),
		agentshim.WithStripEnvPrefixes("MYAPP_"),
	)
	res, err := r.RunCollect(context.Background(), agentshim.RunRequest{
		Engine:       "claude",
		Prompt:       "Summarize why the latest pipeline failed in 3 bullet points.",
		WorkDir:      ".",
		ApprovalMode: agentshim.ApprovalModeReadOnly,
		IdleTimeout:  60 * time.Second,
	})
	if err != nil {
		panic(err)
	}
	fmt.Println(res.Text)
}
```

## 流式事件消费

```go
events, err := r.Run(ctx, agentshim.RunRequest{
	Engine:       "codex",
	Model:        "gpt-5.4",
	Effort:       "high",
	Prompt:       "Inspect schema drift in ./pipelines",
	WorkDir:      "./workspace",
	ApprovalMode: agentshim.ApprovalModeReadOnly,
	SessionID:    previousSessionID, // 可选：多轮会话续跑
})
if err != nil {
	panic(err)
}
for ev := range events {
	switch ev.Type {
	case agentshim.EventSession:
		fmt.Printf("[session] %s\n", ev.SessionID)
	case agentshim.EventTextDelta, agentshim.EventText:
		fmt.Print(ev.Text)
	case agentshim.EventToolStart, agentshim.EventToolEnd:
		fmt.Printf("\n[tool:%s %s]\n", ev.Tool.Name, ev.Tool.Status)
	case agentshim.EventError:
		fmt.Printf("\n[error] %s\n", ev.Error)
	case agentshim.EventDone:
		fmt.Printf("\n[done] exit=%d\n", ev.ExitCode)
	}
}
```

## 探测引擎、模型与推理强度

```go
for _, p := range r.ProbeAll(ctx) {
	if !p.Available {
		continue
	}
	fmt.Printf("%s (%s) default=%s models=%d\n", p.Engine, p.Version, p.DefaultModel, len(p.Models))
	for _, m := range p.Models {
		fmt.Printf("  - %s (%s) efforts=%v\n", m.Label, m.Value, m.Efforts)
	}
}
```

## CLI 用法

```bash
make build
./bin/agentshim probe --json
./bin/agentshim run --engine claude --mode read-only --prompt "Explain runner.go"
./bin/agentshim run --engine codex --model gpt-5.4 --effort high --json --prompt "Audit SQL queries"
```

## 声明式外部插件 (`engine.yaml`)

在磁盘目录中放入 `<plugins-dir>/<id>/engine.yaml`，并通过 `adapters.LoadPluginAdapters(dir, adapters.BuiltinReservedIDs()...)` 加载：

```yaml
id: my-agent
name: My Custom Agent
command: ./run.sh
probe_args: ["--probe"]
run_args: ["--run"]
```

## 架构概览

```text
agentshim/
├── runner.go          # 无状态 Runner：并发信号量、超时控制与事件分发
├── types.go           # RunRequest、Event、ToolEvent、ProbeResult、ModelOption、Adapter
├── process_unix.go    # 进程组隔离（Setpgid）与 SIGTERM -> SIGKILL 级联回收
├── process_windows.go # Windows 子进程终止辅助实现
├── stream/            # 零依赖 NDJSON / JSONL -> 标准化 Event 解析器
├── adapters/          # 内置 CLI 适配器、实时模型/强度探测与 engine.yaml 插件加载器
└── cmd/agentshim/     # 精简独立 CLI（probe、run）
```

## 参与贡献与安全模型

- 欢迎贡献代码 — 请参阅 [CONTRIBUTING.md](CONTRIBUTING.md)。
- 子进程安全模型与漏洞披露方式 — 请参阅 [SECURITY.md](SECURITY.md)。
- 基于 [Apache License 2.0](LICENSE) 开源。
