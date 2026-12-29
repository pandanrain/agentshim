<div align="center">

# agentshim

**A unified, stateless Go execution shim and CLI for invoking local Coding Agent CLIs (`claude`, `codex`, `gemini`, `antigravity`, `codebuddy`, `deepseek`) and declarative external engine plugins (`engine.yaml`).**

[![CI](https://github.com/pandanrain/agentshim/actions/workflows/ci.yml/badge.svg)](https://github.com/pandanrain/agentshim/actions/workflows/ci.yml)
[![Release](https://img.shields.io/badge/Release-v0.1.0-34d399.svg)](https://github.com/pandanrain/agentshim/releases/tag/v0.1.0)
[![License: Apache-2.0](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)
[![Go](https://img.shields.io/badge/Go-1.25%20Stateless%20Shim-00ADD8.svg)](go.mod)

**English** | [简体中文](README.zh-CN.md)

[Demo Preview](#demo-preview) · [Why agentshim](#why-agentshim) · [Supported Engines](#supported-engines) · [Go Library Quick Start](#go-library-quick-start) · [CLI Usage](#cli-usage) · [Plugins (`engine.yaml`)](#declarative-external-plugins-engineyaml)

</div>

---

`agentshim` is **not** an LLM framework—it holds no API keys, runs no prompt loop, and adds no agent orchestration opinions. Like `containerd-shim` for containers, it sits directly above local coding CLIs to handle **engine/model/effort discovery**, **process-group lifecycle safety**, **permission scoping**, and **normalized streaming events**.

Licensed under **Apache-2.0**.

## Demo Preview

> Live capture of `agentshim probe`, normalized NDJSON event streaming across `codex` and `antigravity`, and declarative `engine.yaml` plugins:

<p align="center">
  <img src="assets/agentshim-demo.gif" alt="agentshim live demo — probe, normalized NDJSON streaming, and engine.yaml plugins" width="820" />
</p>

<p align="center">
  <strong>Full 1080p Promo Videos with Voiceover &amp; Covers:</strong>
  <a href="https://github.com/pandanrain/agentshim/releases/download/v0.1.0/agentshim-promo-en-16x9.mp4">▶ 16:9 English (1080p)</a> ·
  <a href="https://github.com/pandanrain/agentshim/releases/download/v0.1.0/agentshim-promo-en-9x16.mp4">📱 9:16 English</a> ·
  <a href="https://github.com/pandanrain/agentshim/releases/download/v0.1.0/cover-en-16x9.png">🖼️ 16:9 Cover</a> ·
  <a href="https://github.com/pandanrain/agentshim/releases/download/v0.1.0/agentshim-promo-zh-16x9.mp4">🇨🇳 中文版 (1080p)</a>
</p>

## Why agentshim?

- **Engine, Model & Effort Probing**: Discovers installed CLI binaries, versions, real available models, and supported reasoning effort levels (from live CLI subcommands or local CLI caches).
- **Normalized NDJSON Stream Parser**: Converts heterogeneous engine stdout JSONL/text streams into a single typed `Event` model (`text_delta`, `text`, `thinking`, `tool_start`, `tool_update`, `tool_end`, `session`, `usage`, `log`, `error`, `done`).
- **Production Process Safety**: Dedicated OS process groups (`Setpgid: true` on Unix), `SIGTERM` -> `SIGKILL` escalation on cancellation or idle timeout, wall-clock max durations, bounded 10 MiB line scanners, env-prefix stripping, and concurrency caps.
- **Read-Only First**: First-class `read-only`, `workspace-write`, `full-auto`, and `ask` approval modes mapped accurately to each engine's native flags.
- **Declarative Plugin Protocol**: Load custom CLI agents from `<dir>/<id>/engine.yaml` (`probe` / `run` JSON-over-stdio) with path-escape validation and blocked dangerous env vars (`LD_PRELOAD`, `DYLD_*`, `PATH`, etc.).

## Supported Engines

| Engine ID | CLI Binary | Model & Effort Discovery | Session Resume | Approval Modes |
| --- | --- | --- | --- | --- |
| `claude` | `claude` | Built-in catalog (`Sonnet 4.6`, `Opus 4.6`, `Haiku 4.5`) | Yes | `read-only`, `workspace-write`, `full-auto`, `ask` |
| `codex` | `codex` | `$CODEX_HOME/models_cache.json` + `config.toml` (`-c model_reasoning_effort`) | Yes | `read-only`, `workspace-write`, `full-auto`, `ask` |
| `gemini` | `gemini` | Built-in catalog (`Gemini 2.5 Pro`, `Gemini 2.5 Flash`) | Yes | `read-only`, `workspace-write`, `full-auto`, `ask` |
| `antigravity` | `agy` | Live `agy models` (auto-groups `-(low\|medium\|high\|xhigh\|max)` efforts) | Yes | `read-only`, `workspace-write`, `full-auto`, `ask` |
| `codebuddy` | `codebuddy` | `~/.codebuddy/local_storage/*.info` with `codebuddy --help` fallback | Yes | `read-only`, `workspace-write`, `full-auto`, `ask` |
| `deepseek` | `dsh` | Live `dsh --profile headless --dump-config` | Yes | `read-only`, `workspace-write`, `full-auto`, `ask` |

## Go Library Quick Start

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

## Streaming Events

```go
events, err := r.Run(ctx, agentshim.RunRequest{
	Engine:       "codex",
	Model:        "gpt-5.4",
	Effort:       "high",
	Prompt:       "Inspect schema drift in ./pipelines",
	WorkDir:      "./workspace",
	ApprovalMode: agentshim.ApprovalModeReadOnly,
	SessionID:    previousSessionID, // optional multi-turn resume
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

## Probing Engines, Models & Efforts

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

## CLI Usage

```bash
make build
./bin/agentshim probe --json
./bin/agentshim run --engine claude --mode read-only --prompt "Explain runner.go"
./bin/agentshim run --engine codex --model gpt-5.4 --effort high --json --prompt "Audit SQL queries"
```

## Declarative External Plugins (`engine.yaml`)

Place `<plugins-dir>/<id>/engine.yaml` on disk and load it with `adapters.LoadPluginAdapters(dir, adapters.BuiltinReservedIDs()...)`:

```yaml
id: my-agent
name: My Custom Agent
command: ./run.sh
probe_args: ["--probe"]
run_args: ["--run"]
```

## Architecture

```text
agentshim/
├── runner.go          # Stateless Runner: concurrency semaphore, timeouts, event dispatch
├── types.go           # RunRequest, Event, ToolEvent, ProbeResult, ModelOption, Adapter
├── process_unix.go    # Process-group isolation (Setpgid) and SIGTERM -> SIGKILL escalation
├── process_windows.go # Windows process termination helpers
├── stream/            # Dependency-free NDJSON / JSONL -> normalized Event parser
├── adapters/          # Built-in CLI adapters, live model/effort probers, engine.yaml loader
└── cmd/agentshim/     # Thin standalone CLI (`probe`, `run`)
```

## Contributing & Security

- Contributions welcome — see [CONTRIBUTING.md](CONTRIBUTING.md).
- Subprocess security model & vulnerability reporting — see [SECURITY.md](SECURITY.md).
- Licensed under the [Apache License 2.0](LICENSE).
