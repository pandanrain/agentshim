package agentshim

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"time"
)

var (
	// ErrIdleTimeout indicates the child process emitted no output within IdleTimeout.
	ErrIdleTimeout = errors.New("agent process idle timeout")
	// ErrMaxDuration indicates the child process exceeded the total RunRequest.MaxDuration budget.
	ErrMaxDuration = errors.New("agent process max duration exceeded")
	// ErrUnsupportedEngine indicates no adapter or plugin matched the requested engine ID.
	ErrUnsupportedEngine = errors.New("unsupported agent engine")
	// ErrInvalidApprovalMode indicates RunRequest.ApprovalMode is non-empty and unrecognized.
	ErrInvalidApprovalMode = errors.New("invalid approval mode")
	// ErrEmptyPrompt indicates Run was called with an empty prompt.
	ErrEmptyPrompt = errors.New("prompt must not be empty")
)

// ApprovalMode defines the execution permission boundary requested for an agent run.
type ApprovalMode string

const (
	ApprovalModeReadOnly       ApprovalMode = "read-only"
	ApprovalModeWorkspaceWrite ApprovalMode = "workspace-write"
	ApprovalModeFullAuto       ApprovalMode = "full-auto"
	ApprovalModeAsk            ApprovalMode = "ask"
)

// NormalizeApprovalMode maps aliases to a canonical ApprovalMode, returning empty when unknown.
func NormalizeApprovalMode(raw string) ApprovalMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "read-only", "read_only", "readonly", "plan":
		return ApprovalModeReadOnly
	case "workspace-write", "workspace_write":
		return ApprovalModeWorkspaceWrite
	case "auto", "full-auto", "full_auto", "bypass":
		return ApprovalModeFullAuto
	case "ask", "confirm":
		return ApprovalModeAsk
	default:
		return ""
	}
}

// ModelOption describes an available model and optional reasoning effort levels.
type ModelOption struct {
	Label         string   `json:"label" yaml:"label"`
	Value         string   `json:"value" yaml:"value"`
	Description   string   `json:"description,omitempty" yaml:"desc,omitempty"`
	Efforts       []string `json:"efforts,omitempty" yaml:"efforts,omitempty"`
	DefaultEffort string   `json:"defaultEffort,omitempty" yaml:"default_effort,omitempty"`
	EffortMode    string   `json:"effortMode,omitempty" yaml:"effort_mode,omitempty"`
}

// ProbeResult describes local availability and metadata of an engine.
type ProbeResult struct {
	Engine       string            `json:"engine"`
	Name         string            `json:"name,omitempty"`
	Available    bool              `json:"available"`
	BinaryPath   string            `json:"binaryPath,omitempty"`
	Version      string            `json:"version,omitempty"`
	Account      string            `json:"account,omitempty"`
	DefaultModel string            `json:"defaultModel,omitempty"`
	Models       []ModelOption     `json:"models,omitempty"`
	Metadata     map[string]string `json:"metadata,omitempty"`
	Reason       string            `json:"reason,omitempty"`
}

// RunRequest configures a single headless CLI agent invocation.
type RunRequest struct {
	TaskID           string            `json:"task_id,omitempty"`
	Engine           string            `json:"engine"`
	Model            string            `json:"model,omitempty"`
	Effort           string            `json:"effort,omitempty"`
	Prompt           string            `json:"prompt"`
	WorkDir          string            `json:"work_dir,omitempty"`
	SessionID        string            `json:"session_id,omitempty"`
	ApprovalMode     ApprovalMode      `json:"approval_mode,omitempty"`
	AllowedTools     []string          `json:"allowed_tools,omitempty"`
	WritableDirs     []string          `json:"writable_dirs,omitempty"`
	ImagePaths       []string          `json:"image_paths,omitempty"`
	ExtraArgs        []string          `json:"extra_args,omitempty"`
	Env              map[string]string `json:"env,omitempty"`
	StripEnvPrefixes []string          `json:"strip_env_prefixes,omitempty"`
	IdleTimeout      time.Duration     `json:"idle_timeout,omitempty"`
	MaxDuration      time.Duration     `json:"max_duration,omitempty"`
	SkipGitRepoCheck bool              `json:"skip_git_repo_check,omitempty"`
}

// EventType identifies the kind of normalized streaming event.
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
	EventDone       EventType = "done"
)

// ToolEvent represents a normalized tool call lifecycle update.
type ToolEvent struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Input  string `json:"input,omitempty"`
	Output string `json:"output,omitempty"`
	Status string `json:"status"` // running | completed | failed
}

// Usage captures normalized token and cost telemetry emitted by an engine.
type Usage struct {
	InputTokens     int     `json:"inputTokens,omitempty"`
	OutputTokens    int     `json:"outputTokens,omitempty"`
	CacheReadTokens int     `json:"cacheReadTokens,omitempty"`
	TotalTokens     int     `json:"totalTokens,omitempty"`
	CostUSD         float64 `json:"costUsd,omitempty"`
}

// Event is a single normalized event emitted during a headless agent run.
type Event struct {
	Type      EventType  `json:"type"`
	Engine    string     `json:"engine,omitempty"`
	Timestamp time.Time  `json:"timestamp"`
	Key       string     `json:"key,omitempty"`
	Text      string     `json:"text,omitempty"`
	SessionID string     `json:"sessionId,omitempty"`
	Tool      *ToolEvent `json:"tool,omitempty"`
	Usage     *Usage     `json:"usage,omitempty"`
	ExitCode  int        `json:"exitCode,omitempty"`
	Error     string     `json:"error,omitempty"`
	Err       error      `json:"-"`
}

// RunResult holds the aggregated outcome returned by Runner.RunCollect.
type RunResult struct {
	Engine    string        `json:"engine"`
	SessionID string        `json:"sessionId,omitempty"`
	Text      string        `json:"text"`
	Thinking  []string      `json:"thinking,omitempty"`
	Tools     []ToolEvent   `json:"tools,omitempty"`
	Logs      []string      `json:"logs,omitempty"`
	Usage     *Usage        `json:"usage,omitempty"`
	Duration  time.Duration `json:"duration"`
	ExitCode  int           `json:"exitCode"`
}

// BuiltCommand describes an executable child command constructed by an Adapter.
// Adapters should build commands with exec.Command (not exec.CommandContext) so Runner
// owns graceful process-group termination (SIGTERM -> SIGKILL).
type BuiltCommand struct {
	Cmd     *exec.Cmd
	Cleanup func()
}

// Adapter encapsulates binary discovery, probing, and command construction for a single CLI engine.
type Adapter interface {
	ID() string
	Aliases() []string
	Name() string
	MaxConcurrency() int
	Probe(ctx context.Context) ProbeResult
	BuildCommand(ctx context.Context, req RunRequest) (*BuiltCommand, error)
}

// EnvAwareProber is an optional interface implemented by adapters (such as external plugins)
// that spawn subprocesses during Probe and should honor Runner's StripEnvPrefixes.
type EnvAwareProber interface {
	ProbeWithEnv(ctx context.Context, stripEnvPrefixes []string) ProbeResult
}

// StreamParser parses raw stdout/stderr lines from an engine into normalized Events.
type StreamParser interface {
	ConsumeLine(line string, now time.Time, emit func(Event))
}

// ParserFactory allows an Adapter to provide a custom StreamParser instead of the default NDJSON parser.
type ParserFactory interface {
	NewParser(engine string) StreamParser
}

// CommandHook allows host applications to inspect or customize an exec.Cmd right before launch.
type CommandHook func(ctx context.Context, req RunRequest, cmd *exec.Cmd) (cleanup func(), err error)
