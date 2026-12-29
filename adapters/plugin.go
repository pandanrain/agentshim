package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/pandanrain/agentshim"
)

var validPluginIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)

const (
	defaultPluginProbeTimeout = 8 * time.Second
	maxPluginProbeTimeout     = 30 * time.Second
	maxPluginProbeStdoutBytes = 1 << 20
	maxPluginProbeStderrBytes = 64 << 10
)

// PluginManifest represents <pluginsDir>/<id>/engine.yaml.
type PluginManifest struct {
	ID               string                  `yaml:"id"`
	Name             string                  `yaml:"name"`
	Description      string                  `yaml:"description,omitempty"`
	Command          []string                `yaml:"command"`
	DefaultModel     string                  `yaml:"default_model,omitempty"`
	Models           []agentshim.ModelOption `yaml:"models,omitempty"`
	MaxConcurrency   int                     `yaml:"max_concurrency,omitempty"`
	ProbeTimeoutSec  int                     `yaml:"probe_timeout_sec,omitempty"`
	SupportsResume   bool                    `yaml:"supports_resume,omitempty"`
	SupportsReadOnly bool                    `yaml:"supports_read_only,omitempty"`
	Env              map[string]string       `yaml:"env,omitempty"`

	Dir string `yaml:"-"`
}

// PluginIssue describes a validation issue found while scanning plugin manifests.
type PluginIssue struct {
	DirName  string `json:"dirName"`
	EngineID string `json:"engineId,omitempty"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

// PluginRunPayload is passed on stdin as JSON when invoking `<command...> run`.
type PluginRunPayload struct {
	Action       string   `json:"action"`
	TaskID       string   `json:"task_id,omitempty"`
	SessionID    string   `json:"session_id,omitempty"`
	Prompt       string   `json:"prompt"`
	WorkDir      string   `json:"work_dir,omitempty"`
	RepoPath     string   `json:"repo_path,omitempty"`
	Model        string   `json:"model,omitempty"`
	Effort       string   `json:"effort,omitempty"`
	ReadOnly     bool     `json:"read_only,omitempty"`
	AllowedTools []string `json:"allowed_tools,omitempty"`
	WritableDirs []string `json:"writable_dirs,omitempty"`
}

// PluginAdapter wraps a declarative external engine plugin directory into an agentshim.Adapter.
type PluginAdapter struct {
	Manifest PluginManifest
}

func (p *PluginAdapter) ID() string          { return p.Manifest.ID }
func (p *PluginAdapter) Aliases() []string   { return nil }
func (p *PluginAdapter) Name() string        { return p.Manifest.Name }
func (p *PluginAdapter) MaxConcurrency() int { return p.Manifest.MaxConcurrency }

func (p *PluginAdapter) Probe(ctx context.Context) agentshim.ProbeResult {
	return p.ProbeWithEnv(ctx, nil)
}

// ProbeWithEnv implements agentshim.EnvAwareProber so host secrets configured via
// Runner's WithStripEnvPrefixes are stripped before launching plugin probe subprocesses.
func (p *PluginAdapter) ProbeWithEnv(ctx context.Context, stripEnvPrefixes []string) agentshim.ProbeResult {
	timeout := time.Duration(p.Manifest.ProbeTimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = defaultPluginProbeTimeout
	}
	if timeout > maxPluginProbeTimeout {
		timeout = maxPluginProbeTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	exe, args, err := resolvePluginCommand(p.Manifest, "probe")
	if err != nil {
		return agentshim.ProbeResult{Engine: p.ID(), Name: p.Name(), Available: false, Reason: err.Error()}
	}

	payload, _ := json.Marshal(map[string]any{
		"action":    "probe",
		"engine_id": p.Manifest.ID,
	})
	cmd := exec.CommandContext(runCtx, exe, args...)
	cmd.Dir = p.Manifest.Dir
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Env = buildPluginEnv(p.Manifest, "probe", stripEnvPrefixes)
	cmd.WaitDelay = 2 * time.Second

	var stdout, stderr limitedBuffer
	stdout.limit = maxPluginProbeStdoutBytes
	stderr.limit = maxPluginProbeStderrBytes
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		reason := strings.TrimSpace(stderr.String())
		if reason == "" {
			reason = err.Error()
		}
		return agentshim.ProbeResult{Engine: p.ID(), Name: p.Name(), Available: false, Reason: reason}
	}

	raw := bytes.TrimSpace(stdout.Bytes())
	if len(raw) == 0 {
		return agentshim.ProbeResult{
			Engine:       p.ID(),
			Name:         p.Name(),
			Available:    true,
			BinaryPath:   exe,
			DefaultModel: p.Manifest.DefaultModel,
			Models:       p.Manifest.Models,
		}
	}

	var parsed struct {
		Available bool                    `json:"available"`
		Account   string                  `json:"account,omitempty"`
		Model     string                  `json:"model,omitempty"`
		Models    []agentshim.ModelOption `json:"models,omitempty"`
		Metadata  map[string]string       `json:"metadata,omitempty"`
		Reason    string                  `json:"reason,omitempty"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return agentshim.ProbeResult{
			Engine:    p.ID(),
			Name:      p.Name(),
			Available: false,
			Reason:    fmt.Sprintf("invalid probe JSON: %v", err),
		}
	}
	models := parsed.Models
	if len(models) == 0 {
		models = p.Manifest.Models
	}
	defModel := strings.TrimSpace(parsed.Model)
	if defModel == "" {
		defModel = p.Manifest.DefaultModel
	}
	return agentshim.ProbeResult{
		Engine:       p.ID(),
		Name:         p.Name(),
		Available:    parsed.Available,
		BinaryPath:   exe,
		Account:      parsed.Account,
		DefaultModel: defModel,
		Models:       models,
		Metadata:     parsed.Metadata,
		Reason:       parsed.Reason,
	}
}

func (p *PluginAdapter) BuildCommand(_ context.Context, req agentshim.RunRequest) (*agentshim.BuiltCommand, error) {
	exe, args, err := resolvePluginCommand(p.Manifest, "run")
	if err != nil {
		return nil, err
	}
	sessionID := req.SessionID
	if !p.Manifest.SupportsResume {
		sessionID = ""
	}
	readOnly := req.ApprovalMode != agentshim.ApprovalModeFullAuto &&
		req.ApprovalMode != agentshim.ApprovalModeWorkspaceWrite &&
		req.ApprovalMode != agentshim.ApprovalModeAsk
	payload := PluginRunPayload{
		Action:       "run",
		TaskID:       req.TaskID,
		SessionID:    sessionID,
		Prompt:       req.Prompt,
		WorkDir:      req.WorkDir,
		RepoPath:     req.WorkDir,
		Model:        req.Model,
		Effort:       req.Effort,
		ReadOnly:     readOnly,
		AllowedTools: cleanStringSlice(req.AllowedTools),
		WritableDirs: cleanStringSlice(req.WritableDirs),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	readOnlyFlag := "0"
	if readOnly {
		readOnlyFlag = "1"
	}
	cmd := exec.Command(exe, append(args, req.ExtraArgs...)...)
	cmd.Dir = p.Manifest.Dir
	cmd.Stdin = bytes.NewReader(body)
	cmd.Env = buildPluginEnv(p.Manifest, "run", nil,
		"AGENTRUNNER_ENGINE_TASK_ID="+req.TaskID,
		"AGENTRUNNER_ENGINE_SESSION_ID="+sessionID,
		"AGENTRUNNER_ENGINE_WORK_DIR="+req.WorkDir,
		"AGENTRUNNER_ENGINE_REPO_PATH="+req.WorkDir,
		"AGENTRUNNER_ENGINE_MODEL="+req.Model,
		"AGENTRUNNER_ENGINE_EFFORT="+req.Effort,
		"AGENTRUNNER_ENGINE_READ_ONLY="+readOnlyFlag,
	)
	return &agentshim.BuiltCommand{Cmd: cmd}, nil
}

// LoadPluginAdapters discovers valid <pluginsDir>/*/engine.yaml plugins.
// Any ID in reservedIDs (case-insensitive) is skipped with a reserved_id issue.
func LoadPluginAdapters(pluginsDir string, reservedIDs ...string) ([]agentshim.Adapter, []PluginIssue) {
	entries, err := os.ReadDir(pluginsDir)
	if err != nil {
		return nil, nil
	}
	reserved := make(map[string]bool, len(reservedIDs))
	for _, r := range reservedIDs {
		if norm := strings.ToLower(strings.TrimSpace(r)); norm != "" {
			reserved[norm] = true
		}
	}

	var out []agentshim.Adapter
	var issues []PluginIssue
	seen := make(map[string]bool)

	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		dirName := entry.Name()
		dir := filepath.Join(pluginsDir, dirName)
		raw, err := os.ReadFile(filepath.Join(dir, "engine.yaml"))
		if err != nil {
			issues = append(issues, PluginIssue{DirName: dirName, Code: "missing_manifest", Message: err.Error()})
			continue
		}
		var mf PluginManifest
		if err := yaml.Unmarshal(raw, &mf); err != nil {
			issues = append(issues, PluginIssue{DirName: dirName, Code: "invalid_yaml", Message: err.Error()})
			continue
		}
		mf.ID = strings.ToLower(strings.TrimSpace(mf.ID))
		if mf.ID == "" {
			mf.ID = strings.ToLower(strings.TrimSpace(dirName))
		}
		if !validPluginIDRe.MatchString(mf.ID) {
			issues = append(issues, PluginIssue{DirName: dirName, EngineID: mf.ID, Code: "invalid_id", Message: fmt.Sprintf("invalid plugin id %q", mf.ID)})
			continue
		}
		if reserved[mf.ID] {
			issues = append(issues, PluginIssue{DirName: dirName, EngineID: mf.ID, Code: "reserved_id", Message: fmt.Sprintf("plugin id %q conflicts with built-in engine", mf.ID)})
			continue
		}
		if seen[mf.ID] {
			issues = append(issues, PluginIssue{DirName: dirName, EngineID: mf.ID, Code: "duplicate_id", Message: fmt.Sprintf("duplicate plugin id %q", mf.ID)})
			continue
		}
		if len(mf.Command) == 0 || strings.TrimSpace(mf.Command[0]) == "" {
			issues = append(issues, PluginIssue{DirName: dirName, EngineID: mf.ID, Code: "empty_command", Message: "command must not be empty"})
			continue
		}
		if strings.TrimSpace(mf.Name) == "" {
			mf.Name = mf.ID
		}
		mf.Dir = dir
		if _, _, err := resolvePluginCommand(mf); err != nil {
			issues = append(issues, PluginIssue{DirName: dirName, EngineID: mf.ID, Code: "invalid_command", Message: err.Error()})
			continue
		}
		seen[mf.ID] = true
		out = append(out, &PluginAdapter{Manifest: mf})
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID() < out[j].ID() })
	sort.Slice(issues, func(i, j int) bool { return issues[i].DirName < issues[j].DirName })
	return out, issues
}

func resolvePluginCommand(mf PluginManifest, extraArgs ...string) (string, []string, error) {
	if len(mf.Command) == 0 || strings.TrimSpace(mf.Command[0]) == "" {
		return "", nil, fmt.Errorf("plugin %q has empty command", mf.ID)
	}
	baseAbs, err := filepath.EvalSymlinks(mf.Dir)
	if err != nil {
		baseAbs, err = filepath.Abs(mf.Dir)
		if err != nil {
			return "", nil, err
		}
	}
	exe, err := resolvePluginPathArg(baseAbs, mf.Command[0])
	if err != nil {
		return "", nil, fmt.Errorf("plugin %q: %w", mf.ID, err)
	}
	args := make([]string, 0, len(mf.Command)-1+len(extraArgs))
	for _, rawArg := range mf.Command[1:] {
		resolvedArg, err := resolvePluginPathArg(baseAbs, rawArg)
		if err != nil {
			return "", nil, fmt.Errorf("plugin %q: %w", mf.ID, err)
		}
		args = append(args, resolvedArg)
	}
	args = append(args, extraArgs...)
	return exe, args, nil
}

func resolvePluginPathArg(baseAbs, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "./") && !strings.HasPrefix(trimmed, "../") {
		return trimmed, nil
	}
	resolved := filepath.Clean(filepath.Join(baseAbs, trimmed))
	targetAbs, err := filepath.EvalSymlinks(resolved)
	if err != nil {
		targetAbs = resolved
	}
	rel, err := filepath.Rel(baseAbs, targetAbs)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return "", fmt.Errorf("path %q escapes plugin directory", raw)
	}
	return targetAbs, nil
}

func buildPluginEnv(mf PluginManifest, action string, stripEnvPrefixes []string, extra ...string) []string {
	env := agentshim.FilterEnv(os.Environ(), stripEnvPrefixes)
	for k, v := range mf.Env {
		key := strings.TrimSpace(k)
		if agentshim.IsBlockedEnvKey(key) {
			continue
		}
		env = append(env, key+"="+v)
	}
	env = append(env,
		"AGENTRUNNER_ENGINE_ID="+mf.ID,
		"AGENTRUNNER_ENGINE_ACTION="+action,
		"AGENTRUNNER_ENGINE_DIR="+mf.Dir,
	)
	return append(env, extra...)
}

type limitedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (w *limitedBuffer) Write(p []byte) (int, error) {
	if w.limit > 0 && w.buf.Len() < w.limit {
		remain := w.limit - w.buf.Len()
		if len(p) > remain {
			w.buf.Write(p[:remain])
		} else {
			w.buf.Write(p)
		}
	}
	return len(p), nil
}

func (w *limitedBuffer) String() string { return w.buf.String() }
func (w *limitedBuffer) Bytes() []byte  { return w.buf.Bytes() }
