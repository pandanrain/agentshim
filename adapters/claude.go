package adapters

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/pandanrain/agentshim"
)

// ClaudeAdapter invokes Anthropic's Claude Code CLI (`claude`) in headless stream-json mode.
type ClaudeAdapter struct{}

func (ClaudeAdapter) ID() string          { return "claude" }
func (ClaudeAdapter) Aliases() []string   { return []string{"claude-code", "claudecode", "cc"} }
func (ClaudeAdapter) Name() string        { return "Claude Code" }
func (ClaudeAdapter) MaxConcurrency() int { return 0 }

func (ClaudeAdapter) LookPath() (string, error) {
	home, _ := os.UserHomeDir()
	candidates := []string{
		"/opt/homebrew/bin/claude",
		"/usr/local/bin/claude",
		"/usr/bin/claude",
	}
	if home != "" {
		candidates = append([]string{
			filepath.Join(home, ".claude", "local", "claude"),
			filepath.Join(home, ".local", "bin", "claude"),
			filepath.Join(home, ".npm-global", "bin", "claude"),
		}, candidates...)
	}
	return lookBinary("CLAUDE_BIN", "claude", candidates)
}

func (a ClaudeAdapter) Probe(ctx context.Context) agentshim.ProbeResult {
	bin, err := a.LookPath()
	if err != nil {
		return agentshim.ProbeResult{Engine: a.ID(), Name: a.Name(), Available: false, Reason: err.Error()}
	}
	models := defaultClaudeModels()
	return agentshim.ProbeResult{
		Engine:       a.ID(),
		Name:         a.Name(),
		Available:    true,
		BinaryPath:   bin,
		Version:      probeVersion(ctx, bin, "--version"),
		DefaultModel: models[0].Value,
		Models:       models,
	}
}

// BuildHeadlessArgs constructs official headless flags for Claude Code CLI.
func BuildClaudeHeadlessArgs(req agentshim.RunRequest) []string {
	args := []string{"-p", req.Prompt, "--output-format", "stream-json", "--verbose"}
	if m := strings.TrimSpace(req.Model); m != "" {
		args = append(args, "--model", m)
	}
	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		args = append(args, "--resume", sid)
	}
	switch req.ApprovalMode {
	case agentshim.ApprovalModeFullAuto:
		args = append(args, "--permission-mode", "bypassPermissions")
	case agentshim.ApprovalModeWorkspaceWrite:
		args = append(args, "--permission-mode", "acceptEdits")
	case agentshim.ApprovalModeAsk:
		args = append(args, "--permission-mode", "default")
	default:
		// Fail-safe to read-only plan mode.
		args = append(args, "--permission-mode", "plan")
	}
	if tools := cleanStringSlice(req.AllowedTools); len(tools) > 0 {
		args = append(args, "--allowedTools", strings.Join(tools, ","))
	}
	for _, dir := range cleanStringSlice(req.WritableDirs) {
		args = append(args, "--add-dir", dir)
	}
	args = append(args, req.ExtraArgs...)
	return args
}

func (a ClaudeAdapter) BuildCommand(_ context.Context, req agentshim.RunRequest) (*agentshim.BuiltCommand, error) {
	bin, err := a.LookPath()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, BuildClaudeHeadlessArgs(req)...)
	return &agentshim.BuiltCommand{Cmd: cmd}, nil
}
