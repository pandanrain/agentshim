# Contributing to agentshim

Thanks for your interest in contributing to `agentshim`!

## Development Setup

- Go `1.25+`
- Run formatting, static analysis, and race-detector tests before opening a PR:

```bash
make fmt
make test
make build
```

## Adding a Built-in CLI Adapter

1. Add a new adapter file in `adapters/<engine>.go` implementing `agentshim.Adapter`:
   - `ID() string` / `Name() string` / `Aliases() []string`
   - `Probe(ctx context.Context) agentshim.ProbeResult` (binary lookup, version, model & effort discovery)
   - `BuildCommand(ctx context.Context, req agentshim.RunRequest) (*agentshim.BuiltCommand, error)`
2. Keep `ApprovalModeReadOnly` as the safe default when `req.ApprovalMode` is empty or unrecognized.
3. Add unit tests for:
   - CLI flag construction across approval modes, model, effort, and session resume (`adapters/adapters_test.go`).
   - Model/effort output parsing using realistic static fixtures (`adapters/models_test.go`), without requiring network access or live CLI login during `go test`.
4. Register the adapter in `adapters/builtin.go` and update the engine table in `README.md`.

## Pull Request Guidelines

- Keep `stream/` dependency-free (standard library only).
- Never rely on live external CLI credentials or network calls in unit tests.
- Ensure `gofmt -l .` returns empty and `go test -race ./...` passes cleanly.
