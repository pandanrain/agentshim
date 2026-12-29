package adapters

import (
	"context"
	"os"
	"os/exec"
	"strings"

	"github.com/pandanrain/agentshim"
)

// CodeBuddyAdapter invokes Tencent's CodeBuddy CLI (`codebuddy`).
type CodeBuddyAdapter struct{}

func (CodeBuddyAdapter) ID() string          { return "codebuddy" }
func (CodeBuddyAdapter) Aliases() []string   { return []string{"cb", "cbc"} }
func (CodeBuddyAdapter) Name() string        { return "CodeBuddy" }
func (CodeBuddyAdapter) MaxConcurrency() int { return 0 }

func (CodeBuddyAdapter) LookPath() (string, error) {
	return lookBinary("CODEBUDDY_BIN", "codebuddy", []string{
		"/opt/homebrew/bin/codebuddy",
		"/usr/local/bin/codebuddy",
		"/usr/bin/codebuddy",
	})
}

func (a CodeBuddyAdapter) Probe(ctx context.Context) agentshim.ProbeResult {
	bin, err := a.LookPath()
	if err != nil {
		return agentshim.ProbeResult{Engine: a.ID(), Name: a.Name(), Available: false, Reason: err.Error()}
	}
	models, defaultModel := probeCodeBuddyModels(ctx, bin)
	return agentshim.ProbeResult{
		Engine:       a.ID(),
		Name:         a.Name(),
		Available:    true,
		BinaryPath:   bin,
		Version:      probeVersion(ctx, bin, "--version"),
		DefaultModel: defaultModel,
		Models:       models,
	}
}

// BuildCodeBuddyArgs constructs headless flags for CodeBuddy CLI.
func BuildCodeBuddyArgs(req agentshim.RunRequest) []string {
	var args []string
	switch req.ApprovalMode {
	case agentshim.ApprovalModeFullAuto, agentshim.ApprovalModeWorkspaceWrite:
		args = append(args, "-y", "--permission-mode", "bypassPermissions", "--subagent-permission-mode", "bypassPermissions", "--tools", "default")
	default:
		args = append(args, "--permission-mode", "plan")
	}
	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		args = append(args, "-r", sid)
	}
	args = append(args, "-p", req.Prompt, "--output-format", "stream-json")
	if m := strings.TrimSpace(req.Model); m != "" {
		args = append(args, "--model", m)
	}
	return append(args, req.ExtraArgs...)
}

func (a CodeBuddyAdapter) BuildCommand(_ context.Context, req agentshim.RunRequest) (*agentshim.BuiltCommand, error) {
	bin, err := a.LookPath()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, BuildCodeBuddyArgs(req)...)
	cmd.Env = append(stripEnvKey(os.Environ(), "CODEBUDDY_IS_SANDBOX"), "CODEBUDDY_IS_SANDBOX=1")
	return &agentshim.BuiltCommand{Cmd: cmd}, nil
}
