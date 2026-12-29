package adapters

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// lookBinary resolves an executable path from an override env var, PATH, or candidate paths.
func lookBinary(envVar, binName string, candidates []string) (string, error) {
	if envVar != "" {
		if explicit := strings.TrimSpace(os.Getenv(envVar)); explicit != "" {
			if p, err := exec.LookPath(explicit); err == nil {
				return p, nil
			}
			if info, err := os.Stat(explicit); err == nil && !info.IsDir() {
				return explicit, nil
			}
		}
	}
	if p, err := exec.LookPath(binName); err == nil {
		return p, nil
	}
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if p, err := exec.LookPath(cand); err == nil {
			return p, nil
		}
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, nil
		}
	}
	return "", fmt.Errorf("%s CLI not found in PATH", binName)
}

func probeVersion(ctx context.Context, bin string, args ...string) string {
	if bin == "" {
		return ""
	}
	runCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, bin, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func stripEnvKey(env []string, key string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env))
	for _, item := range env {
		if !strings.HasPrefix(item, prefix) {
			out = append(out, item)
		}
	}
	return out
}

func cleanStringSlice(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		clean := strings.TrimSpace(raw)
		if clean == "" {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}
