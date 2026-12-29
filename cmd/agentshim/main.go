package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pandanrain/agentshim"
	"github.com/pandanrain/agentshim/adapters"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	sub := strings.ToLower(strings.TrimSpace(os.Args[1]))
	switch sub {
	case "probe", "list":
		runProbe(os.Args[2:])
	case "run":
		runExec(os.Args[2:])
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", sub)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `agentshim - Unified headless CLI agent runner

Usage:
  agentshim probe [--engine <id>] [--plugins <dir>] [--json]
  agentshim run --engine <id> --prompt <text> [options]

Options for run:
  --engine <id>       Engine ID or alias (claude, codex, gemini, antigravity, codebuddy, deepseek, or plugin ID)
  --prompt <text>     Prompt text to execute (pass "-" to read from stdin)
  --model <name>      Optional model override
  --effort <level>    Optional reasoning effort (low/medium/high/xhigh)
  --mode <mode>       Permission mode: read-only (default), workspace-write, full-auto, ask
  --workdir <path>        Working directory (default: current directory)
  --session <id>          Optional native session ID to resume
  --allow-tools <list>    Comma-separated tool allowlist (e.g. "mcp__chartrun__*,Read,Write")
  --add-dirs <list>       Comma-separated extra writable directories outside workdir
  --skip-git-repo-check   Allow running in non-git workspaces (e.g. Codex)
  --timeout <dur>         Idle output timeout duration (default: 5m)
  --max-duration <d>      Total wall-clock timeout duration (default: 0, unlimited)
  --plugins <dir>         Optional directory containing <id>/engine.yaml plugins
  --json                  Emit normalized JSONL events instead of formatted text`)
}

func newRunner(pluginsDir string) *agentshim.Runner {
	all := adapters.Builtin()
	if strings.TrimSpace(pluginsDir) != "" {
		plugins, _ := adapters.LoadPluginAdapters(pluginsDir, adapters.BuiltinReservedIDs()...)
		all = append(all, plugins...)
	}
	return agentshim.New(all)
}

func runProbe(args []string) {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	engine := fs.String("engine", "", "Probe a single engine ID")
	pluginsDir := fs.String("plugins", "", "External engine plugin directory")
	asJSON := fs.Bool("json", false, "Output JSON")
	_ = fs.Parse(args)

	r := newRunner(*pluginsDir)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	var results []agentshim.ProbeResult
	if strings.TrimSpace(*engine) != "" {
		res, err := r.Probe(ctx, *engine)
		results = []agentshim.ProbeResult{res}
		if err != nil && !*asJSON {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
	} else {
		results = r.ProbeAll(ctx)
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(results)
		return
	}
	for _, res := range results {
		status := "unavailable"
		if res.Available {
			status = "available"
		}
		extra := res.Version
		if !res.Available {
			extra = res.Reason
		}
		fmt.Printf("%-14s %-12s %-28s %s\n", res.Engine, status, res.BinaryPath, extra)
	}
}

func runExec(args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	engine := fs.String("engine", "", "Engine ID")
	prompt := fs.String("prompt", "", "Prompt text")
	model := fs.String("model", "", "Model override")
	effort := fs.String("effort", "", "Reasoning effort")
	mode := fs.String("mode", string(agentshim.ApprovalModeReadOnly), "Approval mode")
	workdir := fs.String("workdir", ".", "Working directory")
	session := fs.String("session", "", "Session ID to resume")
	allowTools := fs.String("allow-tools", "", "Comma-separated tool allowlist")
	addDirs := fs.String("add-dirs", "", "Comma-separated extra writable directories")
	skipGit := fs.Bool("skip-git-repo-check", false, "Allow running in non-git workspaces")
	timeout := fs.Duration("timeout", 5*time.Minute, "Idle timeout")
	maxDuration := fs.Duration("max-duration", 0, "Total execution timeout")
	pluginsDir := fs.String("plugins", "", "External engine plugin directory")
	asJSON := fs.Bool("json", false, "Emit JSONL events")
	_ = fs.Parse(args)

	promptText := *prompt
	if promptText == "-" {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4<<20))
		if err != nil {
			fmt.Fprintf(os.Stderr, "read prompt from stdin: %v\n", err)
			os.Exit(1)
		}
		promptText = string(raw)
	}

	if strings.TrimSpace(*engine) == "" || strings.TrimSpace(promptText) == "" {
		fmt.Fprintln(os.Stderr, "--engine and --prompt are required")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	r := newRunner(*pluginsDir)
	req := agentshim.RunRequest{
		Engine:           *engine,
		Model:            *model,
		Effort:           *effort,
		Prompt:           promptText,
		WorkDir:          *workdir,
		SessionID:        *session,
		ApprovalMode:     agentshim.ApprovalMode(*mode),
		AllowedTools:     splitCSV(*allowTools),
		WritableDirs:     splitCSV(*addDirs),
		SkipGitRepoCheck: *skipGit,
		IdleTimeout:      *timeout,
		MaxDuration:      *maxDuration,
	}

	if *asJSON {
		events, err := r.Run(ctx, req)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			os.Exit(1)
		}
		enc := json.NewEncoder(os.Stdout)
		exitCode := 0
		for ev := range events {
			_ = enc.Encode(ev)
			if ev.Type == agentshim.EventError {
				exitCode = 1
			}
		}
		os.Exit(exitCode)
	}

	res, err := r.RunCollect(ctx, req)
	if res.Text != "" {
		fmt.Println(res.Text)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if clean := strings.TrimSpace(p); clean != "" {
			out = append(out, clean)
		}
	}
	return out
}
