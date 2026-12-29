package stream

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

// EventType mirrors agentshim.EventType so package stream remains dependency-free.
type EventType string

const (
	EventTextDelta  EventType = "text_delta"
	EventText       EventType = "text"
	EventResult     EventType = "result"
	EventThinking   EventType = "thinking"
	EventToolStart  EventType = "tool_start"
	EventToolUpdate EventType = "tool_update"
	EventToolEnd    EventType = "tool_end"
	EventSession    EventType = "session"
	EventUsage      EventType = "usage"
	EventLog        EventType = "log"
	EventError      EventType = "error"
)

// ToolEvent represents a normalized tool call lifecycle event.
type ToolEvent struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Input  string `json:"input,omitempty"`
	Output string `json:"output,omitempty"`
	Status string `json:"status"`
}

// Usage captures normalized token and cost telemetry.
type Usage struct {
	InputTokens     int     `json:"inputTokens,omitempty"`
	OutputTokens    int     `json:"outputTokens,omitempty"`
	CacheReadTokens int     `json:"cacheReadTokens,omitempty"`
	TotalTokens     int     `json:"totalTokens,omitempty"`
	CostUSD         float64 `json:"costUsd,omitempty"`
}

// Event is a normalized streaming event parsed from CLI stdout/stderr output.
type Event struct {
	Type      EventType  `json:"type"`
	Engine    string     `json:"engine,omitempty"`
	Timestamp time.Time  `json:"timestamp"`
	Key       string     `json:"key,omitempty"`
	Text      string     `json:"text,omitempty"`
	SessionID string     `json:"sessionId,omitempty"`
	Tool      *ToolEvent `json:"tool,omitempty"`
	Usage     *Usage     `json:"usage,omitempty"`
	Error     string     `json:"error,omitempty"`
}

// Parser normalizes heterogeneous agent CLI NDJSON and plain-text lines into unified Events.
type Parser struct {
	engineHint    string
	activeMessage string
	sequence      int
	hasText       bool
	activeTools   map[string]string // toolID -> name
	toolStates    map[string]string // toolID -> status
	sessionOnce   sync.Once
}

// NewParser creates a stateless-output Parser configured with an optional engineHint.
func NewParser(engineHint string) *Parser {
	return &Parser{
		engineHint:    engineHint,
		activeMessage: "message",
		activeTools:   make(map[string]string),
		toolStates:    make(map[string]string),
	}
}

// Bounded truncates s to maxRunes while retaining both head and tail context.
func Bounded(s string, maxRunes int) string {
	if maxRunes <= 0 {
		maxRunes = 16000
	}
	if len(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	head := maxRunes / 4
	tail := maxRunes - head
	return string(r[:head]) + "\n\n... (truncated, keeping head and tail) ...\n\n" + string(r[len(r)-tail:])
}

// IsIgnorableRuntimeLogLine reports noisy runtime stderr chatter (macOS Electron/codesign) that should be dropped.
func IsIgnorableRuntimeLogLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return true
	}
	if strings.Contains(trimmed, "SecCodeCheckValidity") {
		return true
	}
	if strings.HasPrefix(trimmed, "[") && strings.Contains(trimmed, ":electron/") {
		return true
	}
	return false
}

// Consume parses a single stdout/stderr line and forwards 0..N normalized Events to emit.
func (p *Parser) Consume(line string, now time.Time, emit func(Event)) {
	if emit == nil {
		return
	}
	var e map[string]any
	if json.Unmarshal([]byte(line), &e) != nil || e == nil {
		p.emitLog(line, now, emit)
		return
	}

	p.captureSessionID(e, now, emit)

	if strVal(e, "event") == "step_update" {
		p.consumeAntigravityStep(e, now, emit)
		return
	}
	if strVal(e, "event") == "result" {
		p.consumeAntigravityResult(e, now, emit)
		return
	}

	typ := strVal(e, "type")
	if typ == "stream_event" {
		e = objVal(e["event"])
		typ = strVal(e, "type")
	}

	switch typ {
	case "message_start":
		msgObj := objVal(e["message"])
		p.emitUsage(objVal(msgObj["usage"]), 0, now, emit)
		p.activeMessage = strVal(msgObj, "id")
		if p.activeMessage == "" {
			p.sequence++
			p.activeMessage = fmt.Sprintf("message:%d", p.sequence)
		}

	case "content_block_start":
		b := objVal(e["content_block"])
		key := p.activeMessage + ":" + strVal(e, "index")
		switch strVal(b, "type") {
		case "text":
			p.emitText(key, strVal(b, "text"), false, now, emit)
		case "tool_use":
			p.emitTool(strVal(b, "id"), strVal(b, "name"), b["input"], nil, "running", now, emit)
		}

	case "content_block_delta":
		d := objVal(e["delta"])
		if strVal(d, "type") == "text_delta" {
			p.emitText(p.activeMessage+":"+strVal(e, "index"), strVal(d, "text"), true, now, emit)
		} else if strVal(d, "type") == "thinking_delta" {
			if thk := strVal(d, "thinking"); thk != "" {
				emit(Event{Type: EventThinking, Engine: p.engineHint, Timestamp: now, Text: thk})
			}
		}

	case "assistant", "user":
		msg := objVal(e["message"])
		key := strVal(msg, "id")
		if key == "" {
			key = p.activeMessage
		}
		blocks, _ := msg["content"].([]any)
		for i, b := range blocks {
			c := objVal(b)
			switch strVal(c, "type") {
			case "text":
				if typ == "assistant" {
					p.emitText(fmt.Sprintf("%s:%d", key, i), strVal(c, "text"), false, now, emit)
				}
			case "thinking":
				if thk := strVal(c, "thinking"); thk != "" {
					emit(Event{Type: EventThinking, Engine: p.engineHint, Timestamp: now, Text: thk})
				}
			case "tool_use":
				p.emitTool(strVal(c, "id"), strVal(c, "name"), c["input"], nil, "running", now, emit)
			case "tool_result":
				state := "completed"
				if c["is_error"] == true {
					state = "failed"
				}
				p.emitTool(strVal(c, "tool_use_id"), "", nil, c["content"], state, now, emit)
			}
		}

	case "function_call":
		p.emitTool(strVal(e, "callId", "id"), strVal(e, "name"), e["arguments"], nil, "running", now, emit)

	case "function_call_result":
		state := "completed"
		if strVal(e, "status") == "failed" || strVal(e, "status") == "error" || e["is_error"] == true {
			state = "failed"
		}
		output := e["output"]
		if m := objVal(output); m != nil && m["text"] != nil {
			output = m["text"]
		}
		p.emitTool(strVal(e, "callId", "id"), strVal(e, "name"), nil, output, state, now, emit)

	case "reasoning":
		rawContent, _ := e["rawContent"].([]any)
		for _, rc := range rawContent {
			if rcMap, ok := rc.(map[string]any); ok {
				if txt, ok := rcMap["text"].(string); ok && txt != "" {
					emit(Event{Type: EventThinking, Engine: p.engineHint, Timestamp: now, Text: txt})
				}
			}
		}
		if prov := objVal(e["providerData"]); prov != nil {
			if rStr := strVal(prov, "reasoning"); rStr != "" {
				emit(Event{Type: EventThinking, Engine: p.engineHint, Timestamp: now, Text: rStr})
			}
		}

	case "message":
		if strVal(e, "role") == "assistant" {
			if txt, ok := e["content"].(string); ok && txt != "" {
				key := strVal(e, "id")
				if key == "" {
					key = "message"
				}
				isDelta := e["delta"] == true
				p.emitText(key, txt, isDelta, now, emit)
				break
			}
			blocks, _ := e["content"].([]any)
			for i, b := range blocks {
				c := objVal(b)
				if strVal(c, "type") == "output_text" || strVal(c, "type") == "text" {
					p.emitText(fmt.Sprintf("%s:%d", strVal(e, "id"), i), strVal(c, "text"), false, now, emit)
				}
			}
		}

	case "tool_use":
		p.emitTool(strVal(e, "id", "tool_call_id"), strVal(e, "name"), e["input"], nil, "running", now, emit)

	case "tool_result":
		state := "completed"
		if e["is_error"] == true || strVal(e, "status") == "error" || strVal(e, "status") == "failed" {
			state = "failed"
		}
		output := firstNonNil(e["error"], e["output"], e["result"], e["content"])
		id := strVal(e, "tool_use_id", "tool_call_id", "callId", "id")
		p.emitTool(id, strVal(e, "name"), nil, output, state, now, emit)

	case "tool_call":
		p.emitTool(strVal(e, "callId", "id"), strVal(e, "tool", "name"), e["input"], nil, "running", now, emit)

	case "thinking":
		if txt := strVal(e, "text"); txt != "" {
			emit(Event{Type: EventThinking, Engine: p.engineHint, Timestamp: now, Text: txt})
		}

	case "text":
		if txt := strVal(e, "text"); txt != "" {
			p.sequence++
			p.emitText(fmt.Sprintf("text:%d", p.sequence), txt, false, now, emit)
		}

	case "final":
		if reason := objVal(e["reason"]); strVal(reason, "kind") == "error" {
			errVal := reason["error"]
			if errVal == nil {
				errVal = "agent harness execution failed"
			}
			p.emitError(errVal, now, emit)
		} else if txt := strVal(e, "text"); txt != "" {
			emit(Event{Type: EventResult, Engine: p.engineHint, Timestamp: now, Text: txt})
		}

	case "result":
		p.emitUsage(objVal(e["usage"]), floatVal(e, "total_cost_usd", "cost_usd", "costUsd"), now, emit)
		if e["is_error"] == true {
			p.emitError(e["result"], now, emit)
		} else if txt := strVal(e, "result"); txt != "" {
			emit(Event{Type: EventResult, Engine: p.engineHint, Timestamp: now, Text: txt})
		}

	case "item.started", "item.updated", "item.completed":
		item := objVal(e["item"])
		id := strVal(item, "id")
		switch strVal(item, "type") {
		case "agent_message":
			p.emitText("codex:"+id, strVal(item, "text"), false, now, emit)
		case "command_execution", "mcp_tool_call", "file_change", "web_search":
			state := "running"
			if typ == "item.completed" {
				state = "completed"
			}
			if strVal(item, "status") == "failed" || (item["exit_code"] != nil && item["exit_code"] != float64(0)) {
				state = "failed"
			}
			name := strVal(item, "tool", "type")
			input := firstNonNil(item["command"], item["arguments"], item["changes"], item["query"])
			output := firstNonNil(item["aggregated_output"], item["result"])
			if item["error"] != nil {
				output = item["error"]
				state = "failed"
			}
			p.emitTool("codex:"+id, name, input, output, state, now, emit)
		case "reasoning", "todo_list":
			// Non-prose internal events.
		default:
			if msg := strVal(item, "text", "message"); msg != "" {
				p.emitLog(msg, now, emit)
			}
		}

	case "error", "turn.failed":
		errObj := firstNonNil(e["error"], e["message"])
		p.emitError(errObj, now, emit)

	case "message_delta", "turn.completed", "turn-metrics":
		p.emitUsage(objVal(e["usage"]), floatVal(e, "total_cost_usd", "cost_usd", "costUsd"), now, emit)
		if metrics := objVal(e["metrics"]); metrics != nil {
			p.emitUsage(metrics, floatVal(metrics, "total_cost_usd", "cost_usd", "costUsd"), now, emit)
		}

	case "system", "init", "session", "status", "message_stop", "content_block_stop",
		"thread.started", "turn.started", "ai-title", "summary", "file-history-snapshot",
		"session_meta", "session-meta":
		// Lifecycle metadata without user-facing prose.

	default:
		if strings.HasPrefix(strings.TrimSpace(line), "{") {
			if msg := strVal(e, "message", "text", "description"); msg != "" {
				p.emitLog(msg, now, emit)
			}
		} else {
			p.emitLog(line, now, emit)
		}
	}
}

func (p *Parser) captureSessionID(e map[string]any, now time.Time, emit func(Event)) {
	emitSession := func(eng, sid string) {
		if sid == "" {
			return
		}
		if eng == "" {
			eng = p.engineHint
		}
		p.sessionOnce.Do(func() {
			emit(Event{
				Type:      EventSession,
				Engine:    eng,
				Timestamp: now,
				SessionID: sid,
			})
		})
	}

	if convID := strVal(e, "conversation_id"); convID != "" {
		emitSession("antigravity", convID)
		return
	}
	typ := strVal(e, "type")
	switch typ {
	case "session_meta":
		if payload := objVal(e["payload"]); payload != nil {
			emitSession("codex", strVal(payload, "session_id", "id"))
		}
	case "thread.started":
		emitSession("codex", strVal(e, "thread_id"))
	case "init":
		emitSession(p.engineHint, strVal(e, "session_id", "sessionId"))
	case "system":
		if strVal(e, "subtype") == "init" {
			eng := p.engineHint
			if eng == "" {
				eng = "claude"
			}
			emitSession(eng, strVal(e, "session_id", "uuid"))
		}
	case "session-meta":
		emitSession("codebuddy", strVal(e, "sessionId", "session_id"))
	case "session", "final":
		if sid := strVal(e, "sessionId", "session_id"); sid != "" {
			if strings.HasPrefix(sid, "session-") {
				emitSession("deepseek", sid)
			} else if typ == "session" {
				emitSession(p.engineHint, sid)
			}
		}
	}
}

func (p *Parser) consumeAntigravityStep(e map[string]any, now time.Time, emit func(Event)) {
	u := objVal(e["step_update"])
	key := strVal(u, "step_id", "id", "step_index")
	if key == "" {
		key = "response"
	}
	switch strVal(u, "step_type") {
	case "agent_response":
		if delta, ok := u["text_delta"].(string); ok {
			p.emitText("agy:"+key, delta, true, now, emit)
		} else {
			p.emitText("agy:"+key, strVal(u, "text", "response"), false, now, emit)
		}
	case "tool":
		info := objVal(u["tool_info"])
		id := strVal(u, "step_id", "id", "step_index")
		if id == "" {
			id = strVal(info, "id", "tool_call_id")
		}
		name := strVal(info, "name")
		if name == "" {
			name = strVal(u, "tool_name")
		}
		state := "running"
		switch strVal(u, "state") {
		case "DONE", "COMPLETED":
			state = "completed"
		case "ERROR", "FAILED":
			state = "failed"
		}
		p.emitTool(id, name, info["parameters"], info["output"], state, now, emit)
	default:
		if msg := strVal(u, "message", "text", "description", "thought"); msg != "" {
			p.emitLog(msg, now, emit)
		}
	}
}

func (p *Parser) consumeAntigravityResult(e map[string]any, now time.Time, emit func(Event)) {
	res := objVal(e["result"])
	p.emitUsage(objVal(res["usage"]), floatVal(res, "total_cost_usd", "cost_usd", "costUsd"), now, emit)
	if resp := strVal(res, "response"); resp != "" {
		emit(Event{Type: EventResult, Engine: p.engineHint, Timestamp: now, Text: resp})
		return
	}
	if denied, ok := res["denied_actions"].([]any); ok && len(denied) > 0 && !p.hasText {
		emit(Event{
			Type:      EventError,
			Engine:    p.engineHint,
			Timestamp: now,
			Error:     "headless tool permission denied; no analysis output produced",
		})
		return
	}
	if errText := strVal(res, "error"); errText != "" && !p.hasText {
		emit(Event{
			Type:      EventError,
			Engine:    p.engineHint,
			Timestamp: now,
			Error:     Bounded(errText, 16000),
		})
	}
}

func (p *Parser) emitText(key, text string, delta bool, now time.Time, emit func(Event)) {
	if text == "" {
		return
	}
	p.hasText = true
	evType := EventText
	if delta {
		evType = EventTextDelta
	}
	emit(Event{
		Type:      evType,
		Engine:    p.engineHint,
		Timestamp: now,
		Key:       key,
		Text:      text,
	})
}

func (p *Parser) emitLog(text string, now time.Time, emit func(Event)) {
	if IsIgnorableRuntimeLogLine(text) {
		return
	}
	emit(Event{
		Type:      EventLog,
		Engine:    p.engineHint,
		Timestamp: now,
		Text:      Bounded(text, 16000),
	})
}

func (p *Parser) emitError(raw any, now time.Time, emit func(Event)) {
	text := strVal(objVal(raw), "message")
	if text == "" {
		text = displayValue(raw)
	}
	if text == "" {
		text = "agent execution failed"
	}
	boundedErr := Bounded(text, 16000)
	p.emitLog(boundedErr, now, emit)
	emit(Event{
		Type:      EventError,
		Engine:    p.engineHint,
		Timestamp: now,
		Error:     boundedErr,
	})
}

func (p *Parser) emitUsage(u map[string]any, costUSD float64, now time.Time, emit func(Event)) {
	if u == nil && costUSD <= 0 {
		return
	}
	inTok := intVal(u, "input_tokens", "inputTokens", "prompt_tokens", "promptTokens")
	outTok := intVal(u, "output_tokens", "outputTokens", "completion_tokens", "completionTokens")
	cacheTok := intVal(u, "cache_read_input_tokens", "cached_input_tokens", "cacheReadTokens", "cachedTokens")
	totTok := intVal(u, "total_tokens", "totalTokens")
	if costUSD <= 0 && u != nil {
		costUSD = floatVal(u, "cost_usd", "costUsd", "total_cost_usd")
	}
	if inTok == 0 && outTok == 0 && cacheTok == 0 && totTok == 0 && costUSD <= 0 {
		return
	}
	if totTok == 0 {
		totTok = inTok + outTok + cacheTok
	}
	emit(Event{
		Type:      EventUsage,
		Engine:    p.engineHint,
		Timestamp: now,
		Usage: &Usage{
			InputTokens:     inTok,
			OutputTokens:    outTok,
			CacheReadTokens: cacheTok,
			TotalTokens:     totTok,
			CostUSD:         costUSD,
		},
	})
}

func (p *Parser) emitTool(id, name string, input, output any, status string, now time.Time, emit func(Event)) {
	if id == "" {
		candidate := ""
		count := 0
		for k, st := range p.toolStates {
			if st == "running" && (name == "" || p.activeTools[k] == name) {
				candidate = k
				count++
			}
		}
		if count == 1 {
			id = candidate
		} else {
			p.sequence++
			id = fmt.Sprintf("anonymous:%d", p.sequence)
		}
	}

	prevState, existed := p.toolStates[id]
	if existed && prevState != "running" && status == "running" {
		return
	}
	if name == "" {
		name = p.activeTools[id]
	}
	if name == "" {
		name = "tool"
	}
	p.activeTools[id] = name
	p.toolStates[id] = status

	te := &ToolEvent{
		ID:     id,
		Name:   name,
		Status: status,
	}
	if input != nil {
		te.Input = Bounded(displayValue(input), 16000)
	}
	if output != nil {
		te.Output = Bounded(displayValue(output), 16000)
	}

	evType := EventToolStart
	if status != "running" {
		evType = EventToolEnd
	} else if existed {
		evType = EventToolUpdate
	}

	emit(Event{
		Type:      evType,
		Engine:    p.engineHint,
		Timestamp: now,
		Tool:      te,
	})
}

func objVal(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func strVal(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch x := v.(type) {
			case string:
				if x != "" {
					return x
				}
			case float64:
				return fmt.Sprint(x)
			case int:
				return fmt.Sprint(x)
			}
		}
	}
	return ""
}

func intVal(m map[string]any, keys ...string) int {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			switch x := v.(type) {
			case float64:
				if x > 0 {
					return int(x)
				}
			case int:
				if x > 0 {
					return x
				}
			}
		}
	}
	return 0
}

func floatVal(m map[string]any, keys ...string) float64 {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if x, ok := v.(float64); ok && x > 0 {
				return x
			}
		}
	}
	return 0
}

func displayValue(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func firstNonNil(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}
