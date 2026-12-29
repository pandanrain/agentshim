package agentshim

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/pandanrain/agentshim/stream"
)

const (
	defaultMaxCollectedLogs     = 200
	defaultMaxCollectedThinking = 100
	defaultMaxCollectedTextLen  = 2 << 20 // 2 MiB
)

// BlockedEnvKeys lists loader/interpreter injection environment variables blocked from
// untrusted/override env maps by default.
var BlockedEnvKeys = map[string]bool{
	"LD_PRELOAD":            true,
	"LD_LIBRARY_PATH":       true,
	"DYLD_INSERT_LIBRARIES": true,
	"DYLD_LIBRARY_PATH":     true,
	"DYLD_FRAMEWORK_PATH":   true,
	"PATH":                  true,
	"IFS":                   true,
	"BASH_ENV":              true,
	"ENV":                   true,
	"NODE_OPTIONS":          true,
	"PYTHONSTARTUP":         true,
	"PYTHONPATH":            true,
	"RUBYOPT":               true,
	"PERL5OPT":              true,
	"GIT_SSH_COMMAND":       true,
}

// IsBlockedEnvKey reports whether an env key is dangerous for child process injection.
func IsBlockedEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if upper == "" {
		return true
	}
	if BlockedEnvKeys[upper] {
		return true
	}
	return strings.HasPrefix(upper, "BASH_FUNC_")
}

// FilterEnv returns a copy of baseEnv with entries matching stripPrefixes removed (case-insensitive on key prefix).
func FilterEnv(baseEnv []string, stripPrefixes []string) []string {
	if len(baseEnv) == 0 {
		baseEnv = os.Environ()
	}
	upperPrefixes := make([]string, 0, len(stripPrefixes))
	for _, p := range stripPrefixes {
		if clean := strings.ToUpper(strings.TrimSpace(p)); clean != "" {
			upperPrefixes = append(upperPrefixes, clean)
		}
	}
	out := make([]string, 0, len(baseEnv))
	for _, entry := range baseEnv {
		key, _, _ := strings.Cut(entry, "=")
		upperKey := strings.ToUpper(key)
		stripped := false
		for _, p := range upperPrefixes {
			// Support matching either "PREFIX_" or "EXACT_KEY="
			if strings.HasSuffix(p, "=") {
				if upperKey+"=" == p {
					stripped = true
					break
				}
			} else if strings.HasPrefix(upperKey, p) {
				stripped = true
				break
			}
		}
		if !stripped {
			out = append(out, entry)
		}
	}
	return out
}

// Option configures a Runner instance.
type Option func(*Runner)

// WithMaxConcurrency caps the total number of concurrent agent child processes managed by this Runner.
func WithMaxConcurrency(n int) Option {
	return func(r *Runner) {
		if n > 0 {
			r.globalSem = make(chan struct{}, n)
		}
	}
}

// WithDefaultIdleTimeout sets the default idle output timeout applied when RunRequest.IdleTimeout <= 0.
func WithDefaultIdleTimeout(d time.Duration) Option {
	return func(r *Runner) {
		r.defaultIdleTimeout = d
	}
}

// WithDefaultMaxDuration sets a default total execution deadline applied when RunRequest.MaxDuration <= 0.
func WithDefaultMaxDuration(d time.Duration) Option {
	return func(r *Runner) {
		r.defaultMaxDuration = d
	}
}

// WithStripEnvPrefixes strips matching environment variable prefixes (e.g. "CHARTRUN_DB_" or "API_KEY=")
// from both Run and EnvAwareProber Probe subprocesses.
func WithStripEnvPrefixes(prefixes ...string) Option {
	return func(r *Runner) {
		for _, p := range prefixes {
			if clean := strings.TrimSpace(p); clean != "" {
				r.stripEnvPrefixes = append(r.stripEnvPrefixes, clean)
			}
		}
	}
}

// WithCommandHook attaches a host hook invoked right before cmd.Start().
func WithCommandHook(hook CommandHook) Option {
	return func(r *Runner) {
		if hook != nil {
			r.commandHooks = append(r.commandHooks, hook)
		}
	}
}

// WithPauseIdleGuard sets an optional callback that suspends idle-timeout countdown while returning true
// (e.g., while waiting on an external approval prompt).
func WithPauseIdleGuard(fn func(taskID string) bool) Option {
	return func(r *Runner) {
		r.pauseIdleGuard = fn
	}
}

// WithCollectLimits configures upper bounds for RunCollect in-memory aggregation.
func WithCollectLimits(maxLogs, maxThinking, maxTextBytes int) Option {
	return func(r *Runner) {
		if maxLogs > 0 {
			r.maxCollectedLogs = maxLogs
		}
		if maxThinking > 0 {
			r.maxCollectedThinking = maxThinking
		}
		if maxTextBytes > 0 {
			r.maxCollectedTextLen = maxTextBytes
		}
	}
}

// Runner manages engine adapters, concurrency limits, and headless child process execution.
type Runner struct {
	mu                   sync.RWMutex
	adapters             map[string]Adapter
	aliases              map[string]string
	engineSems           map[string]chan struct{}
	globalSem            chan struct{}
	defaultIdleTimeout   time.Duration
	defaultMaxDuration   time.Duration
	stripEnvPrefixes     []string
	commandHooks         []CommandHook
	pauseIdleGuard       func(taskID string) bool
	maxCollectedLogs     int
	maxCollectedThinking int
	maxCollectedTextLen  int
}

// New constructs a Runner initialized with the provided engine adapters and options.
func New(adapters []Adapter, opts ...Option) *Runner {
	r := &Runner{
		adapters:             make(map[string]Adapter),
		aliases:              make(map[string]string),
		engineSems:           make(map[string]chan struct{}),
		maxCollectedLogs:     defaultMaxCollectedLogs,
		maxCollectedThinking: defaultMaxCollectedThinking,
		maxCollectedTextLen:  defaultMaxCollectedTextLen,
	}
	for _, a := range adapters {
		if a != nil {
			r.Register(a)
		}
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	return r
}

// Register adds or replaces an Adapter in the Runner registry.
func (r *Runner) Register(adapter Adapter) {
	if adapter == nil {
		return
	}
	id := strings.ToLower(strings.TrimSpace(adapter.ID()))
	if id == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	r.adapters[id] = adapter
	r.aliases[id] = id
	for _, alias := range adapter.Aliases() {
		norm := strings.ToLower(strings.TrimSpace(alias))
		if norm != "" {
			r.aliases[norm] = id
		}
	}
	if maxConc := adapter.MaxConcurrency(); maxConc > 0 {
		r.engineSems[id] = make(chan struct{}, maxConc)
	} else {
		delete(r.engineSems, id)
	}
}

// Resolve finds the Adapter matching engine name or alias.
func (r *Runner) Resolve(engine string) (Adapter, bool) {
	norm := strings.ToLower(strings.TrimSpace(engine))
	if norm == "" {
		return nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()

	if canonical, ok := r.aliases[norm]; ok {
		a, exists := r.adapters[canonical]
		return a, exists
	}
	a, exists := r.adapters[norm]
	return a, exists
}

// EngineIDs returns sorted canonical IDs of all registered adapters.
func (r *Runner) EngineIDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := make([]string, 0, len(r.adapters))
	for id := range r.adapters {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Probe checks availability and metadata for a single engine.
func (r *Runner) Probe(ctx context.Context, engine string) (ProbeResult, error) {
	adapter, ok := r.Resolve(engine)
	if !ok {
		return ProbeResult{Engine: engine, Available: false, Reason: fmt.Sprintf("%v: %s", ErrUnsupportedEngine, engine)}, fmt.Errorf("%w: %s", ErrUnsupportedEngine, engine)
	}
	var res ProbeResult
	if ep, ok := adapter.(EnvAwareProber); ok {
		res = ep.ProbeWithEnv(ctx, r.stripEnvPrefixes)
	} else {
		res = adapter.Probe(ctx)
	}
	if res.Engine == "" {
		res.Engine = adapter.ID()
	}
	if res.Name == "" {
		res.Name = adapter.Name()
	}
	return res, nil
}

// ProbeAll concurrently probes all registered engines and returns results sorted by engine ID.
func (r *Runner) ProbeAll(ctx context.Context) []ProbeResult {
	ids := r.EngineIDs()
	results := make([]ProbeResult, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(idx int, engID string) {
			defer wg.Done()
			res, err := r.Probe(ctx, engID)
			if err != nil && res.Reason == "" {
				res.Reason = err.Error()
			}
			results[idx] = res
		}(i, id)
	}
	wg.Wait()
	return results
}

// Run launches the target agent CLI asynchronously and streams normalized Events until completion.
// Callers MUST cancel ctx if they stop reading from the returned channel early so resources are released promptly.
func (r *Runner) Run(ctx context.Context, req RunRequest) (<-chan Event, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return nil, ErrEmptyPrompt
	}
	adapter, ok := r.Resolve(req.Engine)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedEngine, req.Engine)
	}
	canonicalEngine := adapter.ID()
	req.Engine = canonicalEngine

	// Fail-closed ApprovalMode validation: empty defaults to read-only; unknown values are rejected.
	if strings.TrimSpace(string(req.ApprovalMode)) == "" {
		req.ApprovalMode = ApprovalModeReadOnly
	} else if mode := NormalizeApprovalMode(string(req.ApprovalMode)); mode != "" {
		req.ApprovalMode = mode
	} else {
		return nil, fmt.Errorf("%w: %q", ErrInvalidApprovalMode, req.ApprovalMode)
	}

	maxDur := req.MaxDuration
	if maxDur <= 0 {
		maxDur = r.defaultMaxDuration
	}
	runCtx := ctx
	var cancelMaxDur context.CancelFunc
	if maxDur > 0 {
		runCtx, cancelMaxDur = context.WithTimeout(ctx, maxDur)
	}

	releaseSem, err := r.acquireSlots(runCtx, canonicalEngine)
	if err != nil {
		if cancelMaxDur != nil {
			cancelMaxDur()
		}
		if maxDur > 0 && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
			return nil, fmt.Errorf("%w (%s)", ErrMaxDuration, maxDur)
		}
		return nil, err
	}

	built, err := adapter.BuildCommand(runCtx, req)
	if err != nil || built == nil || built.Cmd == nil {
		releaseSem()
		if cancelMaxDur != nil {
			cancelMaxDur()
		}
		if err == nil {
			err = fmt.Errorf("adapter %q returned nil command", canonicalEngine)
		}
		return nil, err
	}

	cmd := built.Cmd
	var cleanups []func()
	if built.Cleanup != nil {
		cleanups = append(cleanups, built.Cleanup)
	}
	runCleanup := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
		if cancelMaxDur != nil {
			cancelMaxDur()
		}
	}

	if req.WorkDir != "" {
		cmd.Dir = req.WorkDir
	}
	cmd.Env = r.buildChildEnv(cmd.Env, req)

	for _, hook := range r.commandHooks {
		hookCleanup, hErr := hook(runCtx, req, cmd)
		if hookCleanup != nil {
			cleanups = append(cleanups, hookCleanup)
		}
		if hErr != nil {
			runCleanup()
			releaseSem()
			return nil, hErr
		}
	}

	setupProcessGroup(cmd)
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		runCleanup()
		releaseSem()
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	cmd.Stderr = cmd.Stdout

	if err := cmd.Start(); err != nil {
		runCleanup()
		releaseSem()
		return nil, fmt.Errorf("start agent process (%s): %w", canonicalEngine, err)
	}

	pgid := getProcessGroupID(cmd)
	idleTimeout := req.IdleTimeout
	if idleTimeout <= 0 {
		idleTimeout = r.defaultIdleTimeout
	}

	var pauseGuard func() bool
	if r.pauseIdleGuard != nil {
		taskID := req.TaskID
		pauseGuard = func() bool { return r.pauseIdleGuard(taskID) }
	}

	events := make(chan Event, 64)
	go func() {
		defer close(events)
		defer releaseSem()
		defer runCleanup()

		// Terminate child process group when runCtx is cancelled or exceeds MaxDuration.
		watchDone := make(chan struct{})
		go func() {
			select {
			case <-runCtx.Done():
				terminateProcessGroup(cmd, pgid)
			case <-watchDone:
			}
		}()

		var parser StreamParser
		if pf, ok := adapter.(ParserFactory); ok {
			parser = pf.NewParser(canonicalEngine)
		}
		var streamErr string
		sendEvent := func(ev Event) {
			if ev.Engine == "" {
				ev.Engine = canonicalEngine
			}
			if ev.Type == EventError && ev.Error != "" {
				streamErr = ev.Error
			}
			select {
			case events <- ev:
			case <-runCtx.Done():
				// Never block indefinitely if caller cancelled and stopped draining events.
			}
		}

		var readErr error
		if parser != nil {
			readErr = stream.ReadLines(stdoutPipe, idleTimeout, pauseGuard, func(line string, now time.Time) {
				parser.ConsumeLine(line, now, sendEvent)
			})
		} else {
			p := stream.NewParser(canonicalEngine)
			readErr = stream.ReadLines(stdoutPipe, idleTimeout, pauseGuard, func(line string, now time.Time) {
				p.Consume(line, now, func(sev stream.Event) {
					sendEvent(fromStreamEvent(sev))
				})
			})
		}

		close(watchDone)

		terminateFirst := readErr != nil || runCtx.Err() != nil
		waitErr := waitProcessWithTimeout(cmd, pgid, terminateFirst)
		exitCode := extractExitCode(waitErr)

		if maxDur > 0 && ctx.Err() == nil && errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			waitErr = fmt.Errorf("%w (%s)", ErrMaxDuration, maxDur)
			if exitCode == 0 {
				exitCode = 1
			}
		} else if runCtx.Err() != nil {
			waitErr = runCtx.Err()
			if exitCode == 0 {
				exitCode = 1
			}
		} else if readErr != nil {
			if errors.Is(readErr, stream.ErrIdleTimeout) {
				waitErr = fmt.Errorf("%w: %v", ErrIdleTimeout, readErr)
			} else {
				waitErr = fmt.Errorf("read agent output: %w", readErr)
			}
			if exitCode == 0 {
				exitCode = 1
			}
		}
		if streamErr != "" && (waitErr == nil || isGenericExitError(waitErr)) {
			waitErr = errors.New(streamErr)
			if exitCode == 0 {
				exitCode = 1
			}
		}

		now := time.Now()
		if waitErr != nil && (streamErr == "" || waitErr.Error() != streamErr) {
			trySendTerminal(events, Event{
				Type:      EventError,
				Engine:    canonicalEngine,
				Timestamp: now,
				ExitCode:  exitCode,
				Error:     waitErr.Error(),
				Err:       waitErr,
			}, runCtx.Done())
		}
		trySendTerminal(events, Event{
			Type:      EventDone,
			Engine:    canonicalEngine,
			Timestamp: now,
			ExitCode:  exitCode,
		}, runCtx.Done())
	}()

	return events, nil
}

func trySendTerminal(ch chan<- Event, ev Event, done <-chan struct{}) {
	// Prefer delivering terminal events even when ctx is cancelled if buffer has room;
	// fall back to non-blocking skip if consumer abandoned the channel.
	select {
	case ch <- ev:
		return
	default:
	}
	select {
	case ch <- ev:
	case <-done:
	}
}

// RunCollect executes an agent run synchronously and aggregates events into RunResult.
func (r *Runner) RunCollect(ctx context.Context, req RunRequest) (RunResult, error) {
	started := time.Now()
	events, err := r.Run(ctx, req)
	if err != nil {
		return RunResult{Engine: req.Engine, Duration: time.Since(started), ExitCode: 1}, err
	}

	res := RunResult{}
	textMap := make(map[string]string)
	var textOrder []string
	toolMap := make(map[string]int)
	var resultText string
	var errMsg string
	var errVal error
	totalTextLen := 0

	for ev := range events {
		if ev.Engine != "" {
			res.Engine = ev.Engine
		}
		switch ev.Type {
		case EventSession:
			if ev.SessionID != "" {
				res.SessionID = ev.SessionID
			}
		case EventTextDelta:
			key := ev.Key
			if _, exists := textMap[key]; !exists {
				textOrder = append(textOrder, key)
			}
			if totalTextLen < r.maxCollectedTextLen {
				remain := r.maxCollectedTextLen - totalTextLen
				chunk := ev.Text
				if len(chunk) > remain {
					chunk = chunk[:remain]
				}
				textMap[key] += chunk
				totalTextLen += len(chunk)
			}
		case EventText:
			key := ev.Key
			prevLen := len(textMap[key])
			if _, exists := textMap[key]; !exists {
				textOrder = append(textOrder, key)
			}
			chunk := ev.Text
			if totalTextLen-prevLen+len(chunk) > r.maxCollectedTextLen {
				remain := r.maxCollectedTextLen - (totalTextLen - prevLen)
				if remain < 0 {
					remain = 0
				}
				if len(chunk) > remain {
					chunk = chunk[:remain]
				}
			}
			totalTextLen = totalTextLen - prevLen + len(chunk)
			textMap[key] = chunk
		case EventResult:
			resultText = ev.Text
			if len(resultText) > r.maxCollectedTextLen {
				resultText = resultText[:r.maxCollectedTextLen]
			}
		case EventThinking:
			if ev.Text != "" {
				res.Thinking = appendBounded(res.Thinking, ev.Text, r.maxCollectedThinking)
			}
		case EventLog:
			if ev.Text != "" {
				res.Logs = appendBounded(res.Logs, ev.Text, r.maxCollectedLogs)
			}
		case EventToolStart, EventToolUpdate, EventToolEnd:
			if ev.Tool != nil {
				if idx, exists := toolMap[ev.Tool.ID]; exists {
					cur := &res.Tools[idx]
					if ev.Tool.Name != "" {
						cur.Name = ev.Tool.Name
					}
					if ev.Tool.Input != "" {
						cur.Input = ev.Tool.Input
					}
					if ev.Tool.Output != "" {
						cur.Output = ev.Tool.Output
					}
					if ev.Tool.Status != "" {
						cur.Status = ev.Tool.Status
					}
				} else {
					toolMap[ev.Tool.ID] = len(res.Tools)
					res.Tools = append(res.Tools, *ev.Tool)
				}
			}
		case EventUsage:
			if ev.Usage != nil {
				if res.Usage == nil {
					u := *ev.Usage
					res.Usage = &u
				} else {
					mergeCollectedUsage(res.Usage, ev.Usage)
				}
			}
		case EventError:
			if ev.Err != nil {
				errVal = ev.Err
			}
			if ev.Error != "" {
				errMsg = ev.Error
			}
			if ev.ExitCode != 0 {
				res.ExitCode = ev.ExitCode
			}
		case EventDone:
			if ev.ExitCode != 0 {
				res.ExitCode = ev.ExitCode
			}
		}
	}

	var blocks []string
	for _, k := range textOrder {
		if t := textMap[k]; t != "" {
			blocks = append(blocks, t)
		}
	}
	joined := strings.Join(blocks, "\n\n")
	res.Text = mergeFinalResultText(joined, blocks, resultText)
	if res.Engine == "" {
		res.Engine = req.Engine
	}
	res.Duration = time.Since(started)
	if errVal != nil {
		if res.ExitCode == 0 {
			res.ExitCode = 1
		}
		return res, errVal
	}
	if errMsg != "" {
		if res.ExitCode == 0 {
			res.ExitCode = 1
		}
		return res, errors.New(errMsg)
	}
	return res, nil
}

func appendBounded(slice []string, item string, limit int) []string {
	if limit <= 0 {
		return append(slice, item)
	}
	if len(slice) < limit {
		return append(slice, item)
	}
	// Keep the latest entries (ring-style drop oldest).
	copy(slice, slice[1:])
	slice[len(slice)-1] = item
	return slice
}

func mergeFinalResultText(joined string, blocks []string, resultText string) string {
	if resultText == "" {
		return joined
	}
	if len(blocks) == 0 || len(blocks) == 1 {
		return resultText
	}
	if strings.TrimSpace(joined) == strings.TrimSpace(resultText) {
		return joined
	}
	if strings.Contains(joined, resultText) {
		return joined
	}
	if strings.HasPrefix(resultText, blocks[len(blocks)-1]) {
		blocks[len(blocks)-1] = resultText
		return strings.Join(blocks, "\n\n")
	}
	return joined + "\n\n" + resultText
}

func mergeCollectedUsage(dst, src *Usage) {
	if src.InputTokens > dst.InputTokens {
		dst.InputTokens = src.InputTokens
	}
	if src.OutputTokens > dst.OutputTokens {
		dst.OutputTokens = src.OutputTokens
	}
	if src.CacheReadTokens > dst.CacheReadTokens {
		dst.CacheReadTokens = src.CacheReadTokens
	}
	if src.TotalTokens > dst.TotalTokens {
		dst.TotalTokens = src.TotalTokens
	}
	if dst.TotalTokens == 0 {
		dst.TotalTokens = dst.InputTokens + dst.OutputTokens + dst.CacheReadTokens
	}
	if src.CostUSD > dst.CostUSD {
		dst.CostUSD = src.CostUSD
	}
}

func (r *Runner) acquireSlots(ctx context.Context, engine string) (func(), error) {
	var releaseGlobal func()
	if r.globalSem != nil {
		select {
		case r.globalSem <- struct{}{}:
			releaseGlobal = func() { <-r.globalSem }
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	r.mu.RLock()
	engSem := r.engineSems[engine]
	r.mu.RUnlock()

	var releaseEngine func()
	if engSem != nil {
		select {
		case engSem <- struct{}{}:
			releaseEngine = func() { <-engSem }
		case <-ctx.Done():
			if releaseGlobal != nil {
				releaseGlobal()
			}
			return nil, ctx.Err()
		}
	}

	return func() {
		if releaseEngine != nil {
			releaseEngine()
		}
		if releaseGlobal != nil {
			releaseGlobal()
		}
	}, nil
}

func (r *Runner) buildChildEnv(baseEnv []string, req RunRequest) []string {
	prefixes := append([]string{}, r.stripEnvPrefixes...)
	prefixes = append(prefixes, req.StripEnvPrefixes...)
	env := FilterEnv(baseEnv, prefixes)

	for k, v := range req.Env {
		key := strings.TrimSpace(k)
		if IsBlockedEnvKey(key) {
			continue
		}
		env = setEnvVar(env, key, v)
	}
	return env
}

func setEnvVar(env []string, key, value string) []string {
	prefix := key + "="
	for i := range env {
		if strings.HasPrefix(env[i], prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func isGenericExitError(err error) bool {
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	return errors.As(err, &exitErr) && strings.HasPrefix(strings.TrimSpace(err.Error()), "exit status ")
}

func extractExitCode(err error) int {
	if err == nil {
		return 0
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if code := exitErr.ExitCode(); code >= 0 {
			return code
		}
	}
	return 1
}

func fromStreamEvent(sev stream.Event) Event {
	ev := Event{
		Type:      EventType(sev.Type),
		Engine:    sev.Engine,
		Timestamp: sev.Timestamp,
		Key:       sev.Key,
		Text:      sev.Text,
		SessionID: sev.SessionID,
		Error:     sev.Error,
	}
	if sev.Tool != nil {
		ev.Tool = &ToolEvent{
			ID:     sev.Tool.ID,
			Name:   sev.Tool.Name,
			Input:  sev.Tool.Input,
			Output: sev.Tool.Output,
			Status: sev.Tool.Status,
		}
	}
	if sev.Usage != nil {
		ev.Usage = &Usage{
			InputTokens:     sev.Usage.InputTokens,
			OutputTokens:    sev.Usage.OutputTokens,
			CacheReadTokens: sev.Usage.CacheReadTokens,
			TotalTokens:     sev.Usage.TotalTokens,
			CostUSD:         sev.Usage.CostUSD,
		}
	}
	return ev
}
