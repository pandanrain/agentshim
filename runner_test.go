package agentshim_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pandanrain/agentshim"
)

type mockAdapter struct {
	id             string
	maxConcurrency int
	script         string
}

func (m *mockAdapter) ID() string          { return m.id }
func (m *mockAdapter) Aliases() []string   { return []string{m.id + "-alias"} }
func (m *mockAdapter) Name() string        { return "Mock " + m.id }
func (m *mockAdapter) MaxConcurrency() int { return m.maxConcurrency }

func (m *mockAdapter) Probe(_ context.Context) agentshim.ProbeResult {
	return agentshim.ProbeResult{Engine: m.id, Name: m.Name(), Available: true, BinaryPath: "/bin/sh"}
}

func (m *mockAdapter) BuildCommand(_ context.Context, req agentshim.RunRequest) (*agentshim.BuiltCommand, error) {
	cmd := exec.Command("sh", "-c", m.script, "mock", string(req.ApprovalMode), req.Prompt)
	return &agentshim.BuiltCommand{Cmd: cmd}, nil
}

func TestRunnerStreamAndCollectAndEnvSanitization(t *testing.T) {
	t.Setenv("CHARTRUN_DB_PASSWORD", "super-secret-value")

	adapter := &mockAdapter{
		id: "mock",
		script: `
echo '{"type":"system","subtype":"init","session_id":"sess-42"}'
echo '{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"tool-1","name":"sql_query","input":"SELECT 1"}}}'
echo '{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"tool-1","content":"rows=1"}]}}'
echo "{\"type\":\"text\",\"text\":\"mode=$1 secret=${CHARTRUN_DB_PASSWORD:-redacted}\"}"
echo '{"type":"result","result":"mode='"$1"' secret='"${CHARTRUN_DB_PASSWORD:-redacted}"'","total_cost_usd":0.01,"usage":{"input_tokens":10,"output_tokens":5}}'
`,
	}

	r := agentshim.New(
		[]agentshim.Adapter{adapter},
		agentshim.WithStripEnvPrefixes("CHARTRUN_DB_"),
	)

	// Alias resolution + default ApprovalModeReadOnly
	res, err := r.RunCollect(context.Background(), agentshim.RunRequest{
		Engine: "mock-alias",
		Prompt: "diagnose",
	})
	if err != nil {
		t.Fatalf("RunCollect failed: %v", err)
	}
	if res.Engine != "mock" {
		t.Fatalf("Engine = %q, want mock", res.Engine)
	}
	if res.SessionID != "sess-42" {
		t.Fatalf("SessionID = %q, want sess-42", res.SessionID)
	}
	if !strings.Contains(res.Text, "mode=read-only") {
		t.Fatalf("expected default ApprovalModeReadOnly, got %q", res.Text)
	}
	if strings.Contains(res.Text, "super-secret-value") || !strings.Contains(res.Text, "secret=redacted") {
		t.Fatalf("sensitive env var leaked into child process: %q", res.Text)
	}
	if len(res.Tools) != 1 || res.Tools[0].Status != "completed" || res.Tools[0].Name != "sql_query" {
		t.Fatalf("unexpected tools: %+v", res.Tools)
	}
	if res.Usage == nil || res.Usage.TotalTokens != 15 {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}
}

func TestRunnerIdleTimeoutKillsProcessGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "bg.pid")
	adapter := &mockAdapter{
		id: "hang",
		script: `
sleep 30 &
echo $! > "` + pidFile + `"
echo '{"type":"text","text":"starting..."}'
sleep 30
`,
	}
	r := agentshim.New([]agentshim.Adapter{adapter})
	_, err := r.RunCollect(context.Background(), agentshim.RunRequest{
		Engine:      "hang",
		Prompt:      "hang test",
		IdleTimeout: 120 * time.Millisecond,
	})
	if !errors.Is(err, agentshim.ErrIdleTimeout) {
		t.Fatalf("expected ErrIdleTimeout, got %v", err)
	}

	raw, readErr := os.ReadFile(pidFile)
	if readErr == nil {
		if pid, convErr := strconv.Atoi(strings.TrimSpace(string(raw))); convErr == nil && pid > 0 {
			deadline := time.Now().Add(500 * time.Millisecond)
			for time.Now().Before(deadline) {
				if err := syscall.Kill(pid, 0); err != nil {
					return
				}
				time.Sleep(25 * time.Millisecond)
			}
			t.Fatalf("background child process %d still alive after idle timeout cleanup", pid)
		}
	}
}

func TestRunnerConcurrencyCap(t *testing.T) {
	var active atomic.Int32
	var peak atomic.Int32

	type trackedAdapter struct {
		mockAdapter
	}
	_ = trackedAdapter{}

	adapter := &mockAdapter{
		id:             "capped",
		maxConcurrency: 1,
		script:         `sleep 0.05; echo '{"type":"result","result":"ok"}'`,
	}
	r := agentshim.New([]agentshim.Adapter{adapter}, agentshim.WithCommandHook(func(_ context.Context, _ agentshim.RunRequest, _ *exec.Cmd) (func(), error) {
		cur := active.Add(1)
		for {
			prev := peak.Load()
			if cur <= prev || peak.CompareAndSwap(prev, cur) {
				break
			}
		}
		return func() { active.Add(-1) }, nil
	}))

	errCh := make(chan error, 3)
	for i := 0; i < 3; i++ {
		go func() {
			_, err := r.RunCollect(context.Background(), agentshim.RunRequest{Engine: "capped", Prompt: "hi"})
			errCh <- err
		}()
	}
	for i := 0; i < 3; i++ {
		if err := <-errCh; err != nil {
			t.Fatalf("concurrent run failed: %v", err)
		}
	}
	if peak.Load() != 1 {
		t.Fatalf("peak concurrency = %d, want 1", peak.Load())
	}
}

func TestRunnerUnsupportedEngineAndEmptyPrompt(t *testing.T) {
	r := agentshim.New(nil)
	if _, err := r.Run(context.Background(), agentshim.RunRequest{Engine: "x", Prompt: "   "}); !errors.Is(err, agentshim.ErrEmptyPrompt) {
		t.Fatalf("expected ErrEmptyPrompt, got %v", err)
	}
	if _, err := r.Run(context.Background(), agentshim.RunRequest{Engine: "missing", Prompt: "hi"}); !errors.Is(err, agentshim.ErrUnsupportedEngine) {
		t.Fatalf("expected ErrUnsupportedEngine, got %v", err)
	}
	if _, err := r.Probe(context.Background(), "missing"); !errors.Is(err, agentshim.ErrUnsupportedEngine) {
		t.Fatalf("expected ErrUnsupportedEngine on Probe, got %v", err)
	}
}

func TestRunnerFailClosedApprovalModeAndBlockedEnv(t *testing.T) {
	adapter := &mockAdapter{
		id:     "envcheck",
		script: `echo "{\"type\":\"result\",\"result\":\"ld=${LD_PRELOAD:-clean} py=${PYTHONSTARTUP:-clean} ok=${SAFE_VAR:-none}\"}"`,
	}
	r := agentshim.New([]agentshim.Adapter{adapter})

	if _, err := r.Run(context.Background(), agentshim.RunRequest{
		Engine:       "envcheck",
		Prompt:       "hi",
		ApprovalMode: "invalid-mode",
	}); !errors.Is(err, agentshim.ErrInvalidApprovalMode) {
		t.Fatalf("expected ErrInvalidApprovalMode, got %v", err)
	}

	res, err := r.RunCollect(context.Background(), agentshim.RunRequest{
		Engine:       "envcheck",
		Prompt:       "hi",
		ApprovalMode: "read_only",
		Env: map[string]string{
			"LD_PRELOAD":    "/tmp/evil.so",
			"PYTHONSTARTUP": "/tmp/evil.py",
			"SAFE_VAR":      "yes",
		},
	})
	if err != nil {
		t.Fatalf("RunCollect failed: %v", err)
	}
	if res.Text != "ld=clean py=clean ok=yes" {
		t.Fatalf("unexpected env filtering result: %q", res.Text)
	}
}

func TestRunnerEarlyConsumerCancelReleasesSlotAndKillsProcessGroup(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "orphan.pid")
	adapter := &mockAdapter{
		id:             "spam",
		maxConcurrency: 1,
		script: `
if [ "$2" = "second" ]; then
  echo '{"type":"result","result":"recovered"}'
  exit 0
fi
sleep 30 &
echo $! > "` + pidFile + `"
i=0
while [ $i -lt 500 ]; do
  echo "noisy-log-$i"
  i=$((i+1))
done
sleep 30
`,
	}
	r := agentshim.New([]agentshim.Adapter{adapter}, agentshim.WithMaxConcurrency(1))
	ctx, cancel := context.WithCancel(context.Background())
	events, err := r.Run(ctx, agentshim.RunRequest{Engine: "spam", Prompt: "run"})
	if err != nil {
		t.Fatalf("Run failed: %v", err)
	}
	// Read only 1 event then abandon channel and cancel context.
	<-events
	cancel()

	// Next run on the EXACT SAME maxConcurrency=1 engine & global slot must succeed promptly (slot was not leaked!).
	ctx2, cancel2 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel2()
	res, err := r.RunCollect(ctx2, agentshim.RunRequest{Engine: "spam", Prompt: "second"})
	if err != nil || res.Text != "recovered" {
		t.Fatalf("second run failed (possible slot leak): res=%+v err=%v", res, err)
	}

	if raw, err := os.ReadFile(pidFile); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
			deadline := time.Now().Add(1 * time.Second)
			for time.Now().Before(deadline) {
				if err := syscall.Kill(pid, 0); err != nil {
					return
				}
				time.Sleep(25 * time.Millisecond)
			}
			t.Fatalf("grandchild process %d leaked after ctx cancel", pid)
		}
	}
}

func TestRunnerMaxDurationExitCodeAndBoundedLogs(t *testing.T) {
	// 1. MaxDuration triggers even while process keeps emitting output
	tickerAdapter := &mockAdapter{
		id: "chatty",
		script: `
while true; do
  echo "still alive"
  sleep 0.03
done
`,
	}
	r := agentshim.New([]agentshim.Adapter{tickerAdapter})
	_, err := r.RunCollect(context.Background(), agentshim.RunRequest{
		Engine:      "chatty",
		Prompt:      "loop",
		IdleTimeout: 5 * time.Second,
		MaxDuration: 120 * time.Millisecond,
	})
	if !errors.Is(err, agentshim.ErrMaxDuration) {
		t.Fatalf("expected ErrMaxDuration, got %v", err)
	}

	// 2. Real non-zero exit code + bounded log collection
	exitAdapter := &mockAdapter{
		id: "exiter",
		script: `
i=0
while [ $i -lt 50 ]; do
  echo "log-line-$i"
  i=$((i+1))
done
exit 42
`,
	}
	r2 := agentshim.New([]agentshim.Adapter{exitAdapter}, agentshim.WithCollectLimits(10, 5, 1024))
	res, err := r2.RunCollect(context.Background(), agentshim.RunRequest{Engine: "exiter", Prompt: "fail"})
	if err == nil {
		t.Fatal("expected error for exit 42")
	}
	if res.ExitCode != 42 {
		t.Fatalf("ExitCode = %d, want 42", res.ExitCode)
	}
	if len(res.Logs) != 10 || res.Logs[len(res.Logs)-1] != "log-line-49" {
		t.Fatalf("expected latest 10 bounded logs ending with log-line-49, got len=%d last=%q", len(res.Logs), res.Logs[len(res.Logs)-1])
	}
}
