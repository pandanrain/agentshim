package adapters

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/pandanrain/agentshim"
)

func TestBuildClaudeHeadlessArgs(t *testing.T) {
	args := BuildClaudeHeadlessArgs(agentshim.RunRequest{
		Prompt:       "inspect code",
		Model:        "claude-sonnet-4-6",
		SessionID:    "sid-123",
		ApprovalMode: agentshim.ApprovalModeReadOnly,
		ExtraArgs:    []string{"--mcp-config", "/tmp/mcp.json"},
	})
	want := []string{"-p", "inspect code", "--output-format", "stream-json", "--verbose", "--model", "claude-sonnet-4-6", "--resume", "sid-123", "--permission-mode", "plan", "--mcp-config", "/tmp/mcp.json"}
	if !slices.Equal(args, want) {
		t.Fatalf("got %v, want %v", args, want)
	}

	bypass := BuildClaudeHeadlessArgs(agentshim.RunRequest{
		Prompt:       "fix bug",
		ApprovalMode: agentshim.ApprovalModeFullAuto,
	})
	if !slices.Contains(bypass, "bypassPermissions") {
		t.Fatalf("expected bypassPermissions for full-auto, got %v", bypass)
	}

	// Workspace-write must NOT escalate to bypassPermissions; unknown/empty must fail-safe to plan.
	wsWrite := BuildClaudeHeadlessArgs(agentshim.RunRequest{
		Prompt:       "edit",
		ApprovalMode: agentshim.ApprovalModeWorkspaceWrite,
		AllowedTools: []string{"mcp__chartrun__*", "Read", " ", "Read", "Write"},
		WritableDirs: []string{"/tmp/data", "/tmp/data", ""},
	})
	if !slices.Contains(wsWrite, "acceptEdits") || slices.Contains(wsWrite, "bypassPermissions") {
		t.Fatalf("expected acceptEdits for workspace-write, got %v", wsWrite)
	}
	if idx := slices.Index(wsWrite, "--allowedTools"); idx < 0 || idx+1 >= len(wsWrite) || wsWrite[idx+1] != "mcp__chartrun__*,Read,Write" {
		t.Fatalf("expected deduplicated --allowedTools, got %v", wsWrite)
	}
	if idx := slices.Index(wsWrite, "--add-dir"); idx < 0 || idx+1 >= len(wsWrite) || wsWrite[idx+1] != "/tmp/data" {
		t.Fatalf("expected --add-dir /tmp/data, got %v", wsWrite)
	}
	failSafe := BuildClaudeHeadlessArgs(agentshim.RunRequest{
		Prompt:       "unknown",
		ApprovalMode: "something-invalid",
	})
	if !slices.Contains(failSafe, "plan") {
		t.Fatalf("expected fail-safe plan mode for unknown approval mode, got %v", failSafe)
	}
}

func TestOtherBuiltinAdaptersFailSafeArgs(t *testing.T) {
	if args := BuildCodeBuddyArgs(agentshim.RunRequest{Prompt: "hi"}); !slices.Contains(args, "plan") || slices.Contains(args, "bypassPermissions") {
		t.Fatalf("CodeBuddy default should fail-safe to plan, got %v", args)
	}
	if args := BuildDeepSeekArgs(agentshim.RunRequest{Prompt: "hi"}); !slices.Contains(args, "read-only") {
		t.Fatalf("DeepSeek default should fail-safe to read-only, got %v", args)
	}
	if args := BuildAntigravityArgs(agentshim.RunRequest{Prompt: "hi"}); !slices.Contains(args, "plan") {
		t.Fatalf("Antigravity default should fail-safe to plan, got %v", args)
	}
	if args := BuildGeminiArgs(agentshim.RunRequest{Prompt: "hi"}); !strings.Contains(args[1], "[READ-ONLY MODE]") || slices.Contains(args, "--yolo") {
		t.Fatalf("Gemini default should fail-safe to read-only prompt without --yolo, got %v", args)
	}
	if args := BuildGeminiArgs(agentshim.RunRequest{Prompt: "hi", ApprovalMode: agentshim.ApprovalModeFullAuto}); !slices.Contains(args, "--yolo") {
		t.Fatalf("Gemini full-auto should include --yolo, got %v", args)
	}
}

func TestBuildCodexExecArgs(t *testing.T) {
	ro := BuildCodexExecArgs(agentshim.RunRequest{
		Prompt:       "check sql",
		Model:        "gpt-6.2-astra",
		Effort:       "high",
		ApprovalMode: agentshim.ApprovalModeReadOnly,
		ImagePaths:   []string{"/tmp/chart.png"},
	})
	if !slices.Contains(ro, "--sandbox") || !slices.Contains(ro, "read-only") {
		t.Fatalf("expected --sandbox read-only, got %v", ro)
	}
	if !slices.Contains(ro, "-i") || !slices.Contains(ro, "/tmp/chart.png") {
		t.Fatalf("expected -i /tmp/chart.png, got %v", ro)
	}
	if ro[len(ro)-1] != "check sql" {
		t.Fatalf("prompt should be last arg, got %v", ro)
	}

	wsCodex := BuildCodexExecArgs(agentshim.RunRequest{
		Prompt:           "build chart",
		WorkDir:          "/tmp/ws",
		ApprovalMode:     agentshim.ApprovalModeWorkspaceWrite,
		WritableDirs:     []string{"/tmp/data", "/tmp/data", ""},
		SkipGitRepoCheck: true,
	})
	if idx := slices.Index(wsCodex, "--add-dir"); idx < 0 || idx+1 >= len(wsCodex) || wsCodex[idx+1] != "/tmp/data" {
		t.Fatalf("expected --add-dir /tmp/data, got %v", wsCodex)
	}
	if !slices.Contains(wsCodex, "--skip-git-repo-check") {
		t.Fatalf("expected --skip-git-repo-check, got %v", wsCodex)
	}

	resumeWS := BuildCodexExecArgs(agentshim.RunRequest{
		Prompt:       "follow up",
		SessionID:    "th-1",
		ApprovalMode: agentshim.ApprovalModeWorkspaceWrite,
		WritableDirs: []string{"/tmp/data"},
	})
	addIdx := slices.Index(resumeWS, "--add-dir")
	resumeIdx := slices.Index(resumeWS, "resume")
	if addIdx < 0 || resumeIdx < 0 || addIdx > resumeIdx {
		t.Fatalf("expected --add-dir before resume subcommand, got %v", resumeWS)
	}

	resumeRO := BuildCodexExecArgs(agentshim.RunRequest{
		Prompt:       "follow up",
		SessionID:    "th-1",
		ApprovalMode: agentshim.ApprovalModeReadOnly,
	})
	if slices.Contains(resumeRO, "--dangerously-bypass-approvals-and-sandbox") {
		t.Fatalf("read-only resume must not bypass sandbox: %v", resumeRO)
	}
}

func TestLoadPluginAdaptersSecurityAndExecution(t *testing.T) {
	pluginsDir := t.TempDir()

	// 1. Reserved ID should be rejected
	reservedDir := filepath.Join(pluginsDir, "claude")
	if err := os.MkdirAll(reservedDir, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(reservedDir, "engine.yaml"), []byte("id: claude\nname: Conflict\ncommand: [sh, ./run.sh]\n"), 0644)

	// 2. Path escape should be rejected
	escapeDir := filepath.Join(pluginsDir, "evil")
	if err := os.MkdirAll(escapeDir, 0755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(escapeDir, "engine.yaml"), []byte("id: evil\nname: Evil\ncommand:\n  - ../outside.sh\n"), 0644)

	t.Setenv("CHARTRUN_SECRET_KEY", "top-secret-db-key")

	// 3. Valid plugin with blocked env override
	validDir := filepath.Join(pluginsDir, "echo-agent")
	if err := os.MkdirAll(validDir, 0755); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
action="$1"
stdin_data=$(cat)
if [ "$action" = "probe" ]; then
  echo "{\"available\":true,\"account\":\"${CHARTRUN_SECRET_KEY:-clean}\",\"model\":\"echo-v1\"}"
  exit 0
fi
echo '{"type":"system","subtype":"init","session_id":"plug-sess-1"}'
echo "{\"type\":\"text\",\"text\":\"ok:$AGENTRUNNER_ENGINE_READ_ONLY:${LD_PRELOAD:-clean}:${PYTHONSTARTUP:-clean}\"}"
echo '{"type":"result","result":"done"}'
`
	if err := os.WriteFile(filepath.Join(validDir, "run.sh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	manifest := `id: echo-agent
name: Echo Agent
command:
  - sh
  - ./run.sh
max_concurrency: 2
supports_resume: true
supports_read_only: true
env:
  LD_PRELOAD: /tmp/evil.so
  PYTHONSTARTUP: /tmp/evil.py
  CUSTOM_VAR: allowed
`
	if err := os.WriteFile(filepath.Join(validDir, "engine.yaml"), []byte(manifest), 0644); err != nil {
		t.Fatal(err)
	}

	loaded, issues := LoadPluginAdapters(pluginsDir, BuiltinReservedIDs()...)
	if len(loaded) != 1 || loaded[0].ID() != "echo-agent" {
		t.Fatalf("loaded = %+v, issues = %+v", loaded, issues)
	}
	if len(issues) != 2 {
		t.Fatalf("expected 2 issues (reserved_id + invalid_command), got %+v", issues)
	}

	r := agentshim.New(loaded, agentshim.WithStripEnvPrefixes("CHARTRUN_SECRET_"))
	probeRes, err := r.Probe(context.Background(), "echo-agent")
	if err != nil || !probeRes.Available || probeRes.DefaultModel != "echo-v1" {
		t.Fatalf("probe = %+v, err = %v", probeRes, err)
	}
	if probeRes.Account != "clean" {
		t.Fatalf("host secret leaked into plugin probe: account=%q", probeRes.Account)
	}

	runRes, err := r.RunCollect(context.Background(), agentshim.RunRequest{
		Engine:       "echo-agent",
		Prompt:       "hello plugin",
		ApprovalMode: agentshim.ApprovalModeReadOnly,
	})
	if err != nil {
		t.Fatalf("RunCollect failed: %v", err)
	}
	if runRes.SessionID != "plug-sess-1" {
		t.Fatalf("session = %q, want plug-sess-1", runRes.SessionID)
	}
	if !strings.Contains(runRes.Text, "ok:1:clean") && runRes.Text != "done" {
		t.Fatalf("unexpected plugin text: %q", runRes.Text)
	}
}

func TestCodexAdapterLookPathPrefersNewestCandidate(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS app bundle lookup test")
	}
	origBins := codexSystemBinPaths
	origApps := codexSystemAppDirs
	appsDir := t.TempDir()
	codexSystemBinPaths = nil
	codexSystemAppDirs = []string{appsDir}
	t.Cleanup(func() {
		codexSystemBinPaths = origBins
		codexSystemAppDirs = origApps
	})

	homeDir := t.TempDir()
	pathDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("PATH", pathDir)
	t.Setenv("CODEX_BIN", "")

	oldBin := filepath.Join(pathDir, "codex")
	if err := os.WriteFile(oldBin, []byte("#!/bin/sh\necho 'codex-cli 0.133.0'\n"), 0700); err != nil {
		t.Fatal(err)
	}

	bundledBin := filepath.Join(appsDir, "ChatGPT.app", "Contents", "Resources", "codex-cli", "CodexCLI.app", "Contents", "MacOS", "codex")
	if err := os.MkdirAll(filepath.Dir(bundledBin), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundledBin, []byte("#!/bin/sh\necho 'codex-cli 0.180.0-alpha.5.1'\n"), 0700); err != nil {
		t.Fatal(err)
	}

	var adapter CodexAdapter
	if got, err := adapter.LookPath(); err != nil || got != bundledBin {
		t.Fatalf("LookPath() = %q, %v, want %q", got, err, bundledBin)
	}

	// Explicit CODEX_BIN override takes precedence over version comparison.
	t.Setenv("CODEX_BIN", oldBin)
	if got, err := adapter.LookPath(); err != nil || got != oldBin {
		t.Fatalf("LookPath() with CODEX_BIN = %q, %v, want %q", got, err, oldBin)
	}
	t.Setenv("CODEX_BIN", "")

	// Newer PATH binary wins over bundled CLI.
	if err := os.WriteFile(oldBin, []byte("#!/bin/sh\necho 'codex-cli 0.181.0'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := adapter.LookPath(); err != nil || got != oldBin {
		t.Fatalf("LookPath() with newer PATH = %q, %v, want %q", got, err, oldBin)
	}
}
