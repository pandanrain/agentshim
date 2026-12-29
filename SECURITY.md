# Security Policy

## Subprocess & Plugin Security Model

Because `agentshim` spawns local OS subprocesses on behalf of host applications, it enforces several guardrails by default:

- **Process-Group Isolation**: Child processes run in their own process group (`Setpgid: true` on Unix) so cancellation, idle timeouts, and max-duration limits terminate the entire process tree (`SIGTERM` -> `SIGKILL`).
- **Environment Variable Stripping**: Host applications can strip sensitive secret prefixes via `agentshim.WithStripEnvPrefixes(...)` before spawning any CLI process.
- **Declarative Plugin Validation**: External `engine.yaml` manifests are checked for path-escape attempts and reject dangerous environment variable overrides (`LD_PRELOAD`, `LD_LIBRARY_PATH`, `DYLD_*`, `PATH`, `IFS`, etc.).
- **Read-Only Default**: Requests without an explicit approval mode default to `ApprovalModeReadOnly`.

## Reporting a Vulnerability

If you discover a security vulnerability (such as command injection, path traversal in plugin loading, or env-stripping bypass), please **do not** open a public issue. Instead, report it privately via the repository's GitHub Security Advisories tab.

Please include reproduction steps, affected versions, and impact. We will acknowledge receipt promptly and coordinate a fix before public disclosure.
