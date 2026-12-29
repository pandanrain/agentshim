package adapters

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/pandanrain/agentshim"
)

// AntigravityAdapter invokes the Antigravity CLI (`agy`).
type AntigravityAdapter struct{}

func (AntigravityAdapter) ID() string          { return "antigravity" }
func (AntigravityAdapter) Aliases() []string   { return []string{"agy"} }
func (AntigravityAdapter) Name() string        { return "Antigravity" }
func (AntigravityAdapter) MaxConcurrency() int { return 0 }

func (AntigravityAdapter) LookPath() (string, error) {
	home, _ := os.UserHomeDir()
	var candidates []string
	if home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".local", "bin", "agy"),
			filepath.Join(home, ".gemini", "bin", "agy"),
		)
	}
	candidates = append(candidates, "/usr/local/bin/agy", "/opt/homebrew/bin/agy")
	if bin, err := lookBinary("ANTIGRAVITY_BIN", "agy", candidates); err == nil {
		return bin, nil
	}
	if path, err := exec.LookPath("antigravity"); err == nil {
		if resolved, rErr := filepath.EvalSymlinks(path); rErr == nil &&
			!strings.Contains(path, ".app/Contents/") && !strings.Contains(resolved, ".app/Contents/") {
			return path, nil
		}
	}
	return "", os.ErrNotExist
}

func (a AntigravityAdapter) Probe(ctx context.Context) agentshim.ProbeResult {
	bin, err := a.LookPath()
	if err != nil {
		return agentshim.ProbeResult{Engine: a.ID(), Name: a.Name(), Available: false, Reason: "Antigravity CLI (agy) not found"}
	}
	models, defaultModel := probeAntigravityModels(ctx, bin)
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

// BuildAntigravityArgs constructs headless flags for Antigravity CLI (`agy`).
func BuildAntigravityArgs(req agentshim.RunRequest) []string {
	args := []string{}
	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		args = append(args, "--conversation", sid)
	}
	args = append(args, "-p", req.Prompt, "--output-format", "stream-json")
	switch req.ApprovalMode {
	case agentshim.ApprovalModeFullAuto, agentshim.ApprovalModeWorkspaceWrite:
		args = append(args, "--dangerously-skip-permissions")
	default:
		args = append(args, "--mode", "plan", "--dangerously-skip-permissions")
	}
	if m := strings.TrimSpace(req.Model); m != "" {
		args = append(args, "--model", m)
	}
	if eff := strings.TrimSpace(req.Effort); eff != "" {
		args = append(args, "--effort", eff)
	}
	return append(args, req.ExtraArgs...)
}

func (a AntigravityAdapter) BuildCommand(_ context.Context, req agentshim.RunRequest) (*agentshim.BuiltCommand, error) {
	bin, err := a.LookPath()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, BuildAntigravityArgs(req)...)
	return &agentshim.BuiltCommand{Cmd: cmd}, nil
}
