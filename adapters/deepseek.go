package adapters

import (
	"context"
	"os/exec"
	"strings"

	"github.com/pandanrain/agentshim"
)

// DeepSeekAdapter invokes DeepSeek Harness CLI (`dsh`).
type DeepSeekAdapter struct{}

func (DeepSeekAdapter) ID() string          { return "deepseek" }
func (DeepSeekAdapter) Aliases() []string   { return []string{"ds", "dsh"} }
func (DeepSeekAdapter) Name() string        { return "DeepSeek Harness" }
func (DeepSeekAdapter) MaxConcurrency() int { return 0 }

func (DeepSeekAdapter) LookPath() (string, error) {
	return lookBinary("DSH_BIN", "dsh", []string{
		"/usr/local/bin/dsh",
		"/opt/homebrew/bin/dsh",
		"/Applications/DeepSeek Harness.app/Contents/Resources/runtime/cli/bin/dsh",
	})
}

func (a DeepSeekAdapter) Probe(ctx context.Context) agentshim.ProbeResult {
	bin, err := a.LookPath()
	if err != nil {
		return agentshim.ProbeResult{Engine: a.ID(), Name: a.Name(), Available: false, Reason: err.Error()}
	}
	models, defaultModel := probeDeepSeekModels(ctx, bin)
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

// BuildDeepSeekArgs constructs headless flags for DeepSeek Harness CLI (`dsh`).
func BuildDeepSeekArgs(req agentshim.RunRequest) []string {
	args := []string{"-p", req.Prompt, "--output-format", "stream-json"}
	if m := strings.TrimSpace(req.Model); m != "" {
		args = append(args, "--model", m)
	}
	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		args = append(args, "--resume", sid)
	}
	switch req.ApprovalMode {
	case agentshim.ApprovalModeFullAuto:
		args = append(args, "--permission-mode", "danger-full-access")
	case agentshim.ApprovalModeWorkspaceWrite, agentshim.ApprovalModeAsk:
		args = append(args, "--permission-mode", "workspace-write")
	default:
		args = append(args, "--permission-mode", "read-only")
	}
	return append(args, req.ExtraArgs...)
}

func (a DeepSeekAdapter) BuildCommand(_ context.Context, req agentshim.RunRequest) (*agentshim.BuiltCommand, error) {
	bin, err := a.LookPath()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, BuildDeepSeekArgs(req)...)
	return &agentshim.BuiltCommand{Cmd: cmd}, nil
}
