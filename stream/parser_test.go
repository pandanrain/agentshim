package stream

import (
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestBoundedRetainsHeadAndTail(t *testing.T) {
	head := "START_MARKER_"
	tail := "_END_MARKER"
	input := head + strings.Repeat("A", 18000) + tail
	got := Bounded(input, 16000)
	if !strings.Contains(got, head) {
		t.Fatalf("missing head marker in bounded output")
	}
	if !strings.Contains(got, tail) {
		t.Fatalf("missing tail marker in bounded output")
	}
	if !strings.Contains(got, "... (truncated, keeping head and tail) ...") {
		t.Fatalf("missing ellipsis marker")
	}
}

func TestParserClaudeAndUsage(t *testing.T) {
	p := NewParser("claude")
	now := time.Now()
	var events []Event
	emit := func(ev Event) { events = append(events, ev) }

	p.Consume(`{"type":"system","subtype":"init","session_id":"sess-claude-1"}`, now, emit)
	p.Consume(`{"type":"stream_event","event":{"type":"message_start","message":{"id":"msg-1","usage":{"input_tokens":100}}}}`, now, emit)
	p.Consume(`{"type":"stream_event","event":{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"t1","name":"Read","input":{"path":"a.go"}}}}`, now, emit)
	p.Consume(`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`, now, emit)
	p.Consume(`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"Hello "}}}`, now, emit)
	p.Consume(`{"type":"stream_event","event":{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"World"}}}`, now, emit)
	p.Consume(`{"type":"result","result":"Hello World","total_cost_usd":0.0425,"usage":{"input_tokens":1200,"output_tokens":450,"cache_read_input_tokens":800}}`, now, emit)

	var gotSession, gotResult string
	var toolStarts, toolEnds, deltas int
	var gotUsage *Usage
	for _, ev := range events {
		switch ev.Type {
		case EventSession:
			gotSession = ev.SessionID
		case EventToolStart:
			toolStarts++
		case EventToolEnd:
			toolEnds++
		case EventTextDelta:
			deltas++
		case EventResult:
			gotResult = ev.Text
		case EventUsage:
			gotUsage = ev.Usage
		}
	}
	if gotSession != "sess-claude-1" {
		t.Fatalf("session = %q, want sess-claude-1", gotSession)
	}
	if toolStarts != 1 || toolEnds != 1 {
		t.Fatalf("tool events = (%d start, %d end), want (1, 1)", toolStarts, toolEnds)
	}
	if deltas != 2 || gotResult != "Hello World" {
		t.Fatalf("deltas=%d result=%q", deltas, gotResult)
	}
	if gotUsage == nil || gotUsage.TotalTokens != 2450 || gotUsage.CostUSD < 0.042 {
		t.Fatalf("unexpected usage: %+v", gotUsage)
	}
}

func TestParserCodexAndAntigravityAndIgnorableLogs(t *testing.T) {
	now := time.Now()

	pCodex := NewParser("codex")
	var codexEvents []Event
	pCodex.Consume(`{"type":"thread.started","thread_id":"th-99"}`, now, func(ev Event) { codexEvents = append(codexEvents, ev) })
	pCodex.Consume(`{"type":"item.completed","item":{"id":"cmd1","type":"command_execution","command":"ls","exit_code":1,"error":"perm denied"}}`, now, func(ev Event) { codexEvents = append(codexEvents, ev) })
	pCodex.Consume(`{"type":"turn.completed","usage":{"input_tokens":300,"cached_input_tokens":100,"output_tokens":50}}`, now, func(ev Event) { codexEvents = append(codexEvents, ev) })

	if len(codexEvents) != 3 {
		t.Fatalf("expected 3 codex events, got %d: %+v", len(codexEvents), codexEvents)
	}
	if codexEvents[0].Type != EventSession || codexEvents[0].SessionID != "th-99" {
		t.Fatalf("unexpected codex session event: %+v", codexEvents[0])
	}
	if codexEvents[1].Type != EventToolEnd || codexEvents[1].Tool == nil || codexEvents[1].Tool.Status != "failed" {
		t.Fatalf("unexpected codex tool event: %+v", codexEvents[1])
	}
	if codexEvents[2].Type != EventUsage || codexEvents[2].Usage.TotalTokens != 450 {
		t.Fatalf("unexpected codex usage: %+v", codexEvents[2])
	}

	pAgy := NewParser("antigravity")
	var agyEvents []Event
	pAgy.Consume(`[1229/120000.123456:WARNING:electron/foo] noisy chatter`, now, func(ev Event) { agyEvents = append(agyEvents, ev) })
	pAgy.Consume(`{"event":"result","result":{"status":"SUCCESS","response":"","denied_actions":[{"action":"command"}]}}`, now, func(ev Event) { agyEvents = append(agyEvents, ev) })
	if len(agyEvents) != 1 || agyEvents[0].Type != EventError {
		t.Fatalf("expected single error event after dropping electron chatter, got %+v", agyEvents)
	}

	// Gemini CLI stream-json: init + string-content delta messages
	pGemini := NewParser("gemini")
	var gemEvents []Event
	pGemini.Consume(`{"type":"init","session_id":"gem-sess-1"}`, now, func(ev Event) { gemEvents = append(gemEvents, ev) })
	pGemini.Consume(`{"type":"message","role":"assistant","content":"Hello ","delta":true}`, now, func(ev Event) { gemEvents = append(gemEvents, ev) })
	pGemini.Consume(`{"type":"message","role":"assistant","content":"Gemini","delta":true}`, now, func(ev Event) { gemEvents = append(gemEvents, ev) })
	if len(gemEvents) != 3 || gemEvents[0].SessionID != "gem-sess-1" || gemEvents[1].Type != EventTextDelta || gemEvents[2].Text != "Gemini" {
		t.Fatalf("unexpected gemini events: %+v", gemEvents)
	}
}

func TestReadLinesIdleTimeoutAndGuard(t *testing.T) {
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()

	var paused atomic.Bool
	paused.Store(true)
	go func() {
		_, _ = pw.Write([]byte("line-1\n"))
		time.Sleep(150 * time.Millisecond)
		paused.Store(false)
	}()

	var seen []string
	start := time.Now()
	err := ReadLines(pr, 70*time.Millisecond, paused.Load, func(line string, _ time.Time) {
		seen = append(seen, line)
	})
	if !errors.Is(err, ErrIdleTimeout) {
		t.Fatalf("expected ErrIdleTimeout, got %v", err)
	}
	if len(seen) != 1 || seen[0] != "line-1" {
		t.Fatalf("seen = %+v", seen)
	}
	if time.Since(start) < 150*time.Millisecond {
		t.Fatalf("timed out before pause guard released: %v", time.Since(start))
	}
}
