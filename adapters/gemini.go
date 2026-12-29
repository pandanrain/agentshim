package adapters

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/pandanrain/agentshim"
)

// GeminiAdapter invokes Google's Gemini CLI (`gemini`).
type GeminiAdapter struct{}

func (GeminiAdapter) ID() string          { return "gemini" }
func (GeminiAdapter) Aliases() []string   { return []string{"gemini-cli"} }
func (GeminiAdapter) Name() string        { return "Gemini CLI" }
func (GeminiAdapter) MaxConcurrency() int { return 0 }

func (GeminiAdapter) LookPath() (string, error) {
	home, _ := os.UserHomeDir()
	candidates := []string{
		"/opt/homebrew/bin/gemini",
		"/usr/local/bin/gemini",
		"/usr/bin/gemini",
	}
	if home != "" {
		candidates = append([]string{
			filepath.Join(home, ".local", "bin", "gemini"),
			filepath.Join(home, ".npm-global", "bin", "gemini"),
		}, candidates...)
	}
	return lookBinary("GEMINI_BIN", "gemini", candidates)
}

func (a GeminiAdapter) Probe(ctx context.Context) agentshim.ProbeResult {
	bin, err := a.LookPath()
	if err != nil {
		return agentshim.ProbeResult{Engine: a.ID(), Name: a.Name(), Available: false, Reason: err.Error()}
	}
	models := defaultGeminiModels()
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

// BuildGeminiArgs constructs headless flags for Google Gemini CLI (`gemini`).
func BuildGeminiArgs(req agentshim.RunRequest) []string {
	prompt := req.Prompt
	readOnly := req.ApprovalMode != agentshim.ApprovalModeFullAuto &&
		req.ApprovalMode != agentshim.ApprovalModeWorkspaceWrite &&
		req.ApprovalMode != agentshim.ApprovalModeAsk
	if readOnly {
		prompt = "[READ-ONLY MODE] Do NOT modify any files or run destructive commands. Only inspect and answer.\n\n" + prompt
	}
	args := []string{"-p", prompt, "--output-format", "stream-json"}
	if req.ApprovalMode == agentshim.ApprovalModeFullAuto {
		args = append(args, "--yolo")
	}
	if m := strings.TrimSpace(req.Model); m != "" {
		args = append(args, "-m", m)
	}
	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		args = append(args, "--resume", sid)
	}
	return append(args, req.ExtraArgs...)
}

func (a GeminiAdapter) BuildCommand(_ context.Context, req agentshim.RunRequest) (*agentshim.BuiltCommand, error) {
	bin, err := a.LookPath()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, BuildGeminiArgs(req)...)
	return &agentshim.BuiltCommand{Cmd: cmd}, nil
}
