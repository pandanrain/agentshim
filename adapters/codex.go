package adapters

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pandanrain/agentshim"
)

// CodexAdapter invokes OpenAI's Codex CLI (`codex exec --json`).
type CodexAdapter struct{}

func (CodexAdapter) ID() string          { return "codex" }
func (CodexAdapter) Aliases() []string   { return []string{"cdx"} }
func (CodexAdapter) Name() string        { return "Codex" }
func (CodexAdapter) MaxConcurrency() int { return 0 }

var (
	codexSystemBinPaths = []string{"/opt/homebrew/bin/codex", "/usr/local/bin/codex"}
	codexSystemAppDirs  = []string{"/Applications"}
)

type codexCandidate struct {
	path     string
	ver      [3]int
	pre      string
	hasVer   bool
	priority int
}

func (CodexAdapter) LookPath() (string, error) {
	if explicit := strings.TrimSpace(os.Getenv("CODEX_BIN")); explicit != "" {
		if p, err := exec.LookPath(explicit); err == nil {
			return p, nil
		}
	}

	home, _ := os.UserHomeDir()
	candidates := collectCodexCandidates(home)
	if len(candidates) == 0 {
		return "", fmt.Errorf("codex binary not found in PATH or standard locations")
	}

	best := candidates[0]
	for _, cand := range candidates[1:] {
		if isBetterCodexCandidate(cand, best) {
			best = cand
		}
	}
	return best.path, nil
}

func collectCodexCandidates(home string) []codexCandidate {
	var rawPaths []string
	if p, err := exec.LookPath("codex"); err == nil {
		rawPaths = append(rawPaths, p)
	}
	if home != "" {
		rawPaths = append(rawPaths, filepath.Join(home, ".local", "bin", "codex"))
	}
	rawPaths = append(rawPaths, lookCodexDaemonReleases(home)...)
	rawPaths = append(rawPaths, codexSystemBinPaths...)
	if runtime.GOOS == "darwin" {
		appDirs := append([]string(nil), codexSystemAppDirs...)
		if home != "" {
			appDirs = append(appDirs, filepath.Join(home, "Applications"))
		}
		for _, dir := range appDirs {
			if strings.TrimSpace(dir) == "" {
				continue
			}
			rawPaths = append(rawPaths,
				filepath.Join(dir, "ChatGPT.app", "Contents", "Resources", "codex-cli", "CodexCLI.app", "Contents", "MacOS", "codex"),
				filepath.Join(dir, "ChatGPT.app", "Contents", "Resources", "codex-cli", "bin", "codex"),
				filepath.Join(dir, "ChatGPT.app", "Contents", "Resources", "codex"),
				filepath.Join(dir, "Codex.app", "Contents", "Resources", "codex-cli", "CodexCLI.app", "Contents", "MacOS", "codex"),
				filepath.Join(dir, "Codex.app", "Contents", "Resources", "codex-cli", "bin", "codex"),
				filepath.Join(dir, "Codex.app", "Contents", "Resources", "codex"),
			)
		}
	}

	seen := make(map[string]bool, len(rawPaths))
	var validPaths []string
	for _, candidate := range rawPaths {
		if strings.TrimSpace(candidate) == "" {
			continue
		}
		resolved, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		dedupKey := filepath.Clean(resolved)
		if realPath, err := filepath.EvalSymlinks(resolved); err == nil && realPath != "" {
			dedupKey = filepath.Clean(realPath)
		}
		if seen[dedupKey] {
			continue
		}
		seen[dedupKey] = true
		validPaths = append(validPaths, resolved)
	}
	if len(validPaths) == 0 {
		return nil
	}

	results := make([]codexCandidate, len(validPaths))
	if len(validPaths) == 1 {
		ver, pre, ok := codexBinaryVersion(validPaths[0])
		results[0] = codexCandidate{
			path:     validPaths[0],
			ver:      ver,
			pre:      pre,
			hasVer:   ok,
			priority: 0,
		}
		return results
	}

	var wg sync.WaitGroup
	for i, p := range validPaths {
		wg.Add(1)
		go func(idx int, binPath string) {
			defer wg.Done()
			ver, pre, ok := codexBinaryVersion(binPath)
			results[idx] = codexCandidate{
				path:     binPath,
				ver:      ver,
				pre:      pre,
				hasVer:   ok,
				priority: idx,
			}
		}(i, p)
	}
	wg.Wait()
	return results
}

func isBetterCodexCandidate(a, b codexCandidate) bool {
	if a.hasVer && !b.hasVer {
		return true
	}
	if !a.hasVer && b.hasVer {
		return false
	}
	if a.hasVer && b.hasVer {
		if cmp := compareCodexSemver(a.ver, a.pre, b.ver, b.pre); cmp != 0 {
			return cmp > 0
		}
	}
	return a.priority < b.priority
}

func (a CodexAdapter) Probe(ctx context.Context) agentshim.ProbeResult {
	bin, err := a.LookPath()
	if err != nil {
		return agentshim.ProbeResult{Engine: a.ID(), Name: a.Name(), Available: false, Reason: err.Error()}
	}
	models, defaultModel := probeCodexModelsFromDisk()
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

// BuildCodexExecArgs builds CLI arguments for `codex exec` or `codex exec resume`.
func BuildCodexExecArgs(req agentshim.RunRequest) []string {
	var imgFlags []string
	for _, p := range req.ImagePaths {
		if clean := strings.TrimSpace(p); clean != "" {
			imgFlags = append(imgFlags, "-i", clean)
		}
	}
	appendModelFlags := func(args []string) []string {
		if m := strings.TrimSpace(req.Model); m != "" {
			args = append(args, "-m", m)
		}
		if eff := strings.TrimSpace(req.Effort); eff != "" {
			args = append(args, "-c", fmt.Sprintf("model_reasoning_effort=%q", eff))
		}
		return args
	}

	readOnly := req.ApprovalMode != agentshim.ApprovalModeFullAuto &&
		req.ApprovalMode != agentshim.ApprovalModeWorkspaceWrite &&
		req.ApprovalMode != agentshim.ApprovalModeAsk
	fullAuto := req.ApprovalMode == agentshim.ApprovalModeFullAuto

	var addDirFlags []string
	if !fullAuto {
		for _, dir := range cleanStringSlice(req.WritableDirs) {
			addDirFlags = append(addDirFlags, "--add-dir", dir)
		}
	}

	if sid := strings.TrimSpace(req.SessionID); sid != "" {
		var args []string
		switch {
		case fullAuto:
			args = []string{"exec", "resume", sid, "--json"}
		case !readOnly:
			args = append([]string{"exec", "--sandbox", "workspace-write"}, addDirFlags...)
			args = append(args, "resume", sid, "--json")
		default:
			args = append([]string{"exec", "--sandbox", "read-only"}, addDirFlags...)
			args = append(args, "resume", sid, "--json")
		}
		args = appendModelFlags(args)
		args = append(args, imgFlags...)
		if fullAuto {
			args = append(args, "--dangerously-bypass-approvals-and-sandbox")
		}
		args = append(args, "--skip-git-repo-check")
		args = append(args, req.ExtraArgs...)
		return append(args, req.Prompt)
	}

	args := appendModelFlags([]string{"exec", "--json"})
	switch {
	case fullAuto:
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	case !readOnly:
		args = append(args, "--sandbox", "workspace-write")
		args = append(args, addDirFlags...)
	default:
		args = append(args, "--sandbox", "read-only")
		args = append(args, addDirFlags...)
	}
	if req.SkipGitRepoCheck || req.WorkDir == "" {
		args = append(args, "--skip-git-repo-check")
	}
	args = append(args, imgFlags...)
	args = append(args, req.ExtraArgs...)
	return append(args, req.Prompt)
}

func (a CodexAdapter) BuildCommand(_ context.Context, req agentshim.RunRequest) (*agentshim.BuiltCommand, error) {
	bin, err := a.LookPath()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin, BuildCodexExecArgs(req)...)
	return &agentshim.BuiltCommand{Cmd: cmd}, nil
}

func lookCodexDaemonReleases(home string) []string {
	if home == "" {
		return nil
	}
	releasesDir := filepath.Join(home, ".codex", "packages", "app-server-daemon", "releases")
	entries, err := os.ReadDir(releasesDir)
	if err != nil {
		return nil
	}
	binName := "codex"
	if runtime.GOOS == "windows" {
		binName = "codex.exe"
	}
	type releaseCandidate struct {
		path string
		ver  [3]int
		pre  string
	}
	var found []releaseCandidate
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		candidate := filepath.Join(releasesDir, entry.Name(), "bin", binName)
		resolved, err := exec.LookPath(candidate)
		if err != nil {
			continue
		}
		ver, pre, _ := parseCodexSemver(entry.Name())
		found = append(found, releaseCandidate{path: resolved, ver: ver, pre: pre})
	}
	sort.SliceStable(found, func(i, j int) bool {
		return compareCodexSemver(found[i].ver, found[i].pre, found[j].ver, found[j].pre) > 0
	})
	out := make([]string, 0, len(found))
	for _, item := range found {
		out = append(out, item.path)
	}
	return out
}

func codexBinaryVersion(binPath string) ([3]int, string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binPath, "--version")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return [3]int{}, "", false
	}
	return parseCodexSemver(string(out))
}

func parseCodexSemver(raw string) ([3]int, string, bool) {
	for _, field := range strings.Fields(raw) {
		token := strings.TrimPrefix(strings.TrimSpace(field), "v")
		core, suffix, hasPre := strings.Cut(token, "-")
		parts := strings.Split(core, ".")
		if len(parts) != 3 {
			continue
		}
		var nums [3]int
		valid := true
		for i, p := range parts {
			n, err := strconv.Atoi(p)
			if err != nil || n < 0 {
				valid = false
				break
			}
			nums[i] = n
		}
		if valid {
			pre := ""
			if hasPre {
				lower := strings.ToLower(suffix)
				if strings.Contains(lower, "alpha") || strings.Contains(lower, "beta") || strings.Contains(lower, "rc") {
					pre = lower
				}
			}
			return nums, pre, true
		}
	}
	return [3]int{}, "", false
}

func compareCodexSemver(a [3]int, aPre string, b [3]int, bPre string) int {
	for i := 0; i < 3; i++ {
		if a[i] != b[i] {
			if a[i] > b[i] {
				return 1
			}
			return -1
		}
	}
	if aPre == bPre {
		return 0
	}
	if aPre == "" {
		return 1
	}
	if bPre == "" {
		return -1
	}
	aParts := strings.Split(aPre, ".")
	bParts := strings.Split(bPre, ".")
	maxLen := len(aParts)
	if len(bParts) > maxLen {
		maxLen = len(bParts)
	}
	for i := 0; i < maxLen; i++ {
		if i >= len(aParts) {
			return -1
		}
		if i >= len(bParts) {
			return 1
		}
		aNum, aErr := strconv.Atoi(aParts[i])
		bNum, bErr := strconv.Atoi(bParts[i])
		if aErr == nil && bErr == nil {
			if aNum != bNum {
				if aNum > bNum {
					return 1
				}
				return -1
			}
			continue
		}
		if aParts[i] != bParts[i] {
			if aParts[i] > bParts[i] {
				return 1
			}
			return -1
		}
	}
	return 0
}
