# Skipper Repository Working Rules

## Engineering Invariants
- **Zero Vendor Lock-In:** Every abstraction compiles to standard OCI images and standard Kubernetes manifests (`kubectl`, `helm`, ArgoCD, Flux compatible).
- **Deterministic Diagnostics First:** Evaluate hard deterministic signals (exit codes, cgroup OOM, TCP/K8s conditions) before probabilistic reasoning.
- **Strict CLI Output Hygiene:** With `--format json`, write only valid JSON to `stdout` and route progress/banners to `stderr`. Never panic on bad user input or unreachable daemons.
- **Runtime & Inspect Error Honesty:** Diagnostic and status commands must validate target existence on the active `--runtime` (`docker` vs `kubernetes`) and fail non-zero when a target is missing or the daemon is unreachable—never swallow errors into `"0 anomalies"` / `"healthy"`. Inspect Docker `.State` and `.State.Health` directly before log regexes.
- **Lifecycle Flag & Mode Symmetry:** Workspace modes (`--compose` repeatable slice + override auto-merge, `--discover` depth `1..2` with depth-`0` leaf fallback, and zero-config depth-`0` single-service) must behave consistently across `build`, `up`, `down`, `status`, `logs`, and `diagnose`.
- **Kubernetes Production Defaults:** Keep `readOnlyRootFilesystem: true` paired with a writable `/tmp` `emptyDir: {}`, normalize memory/CPU units bidirectionally (`m`/`mb`/`g` <-> `Mi`/`Gi`), and fall back to `tcpSocket` probes when `spec.Health` HTTP paths are unset.

## Git, CI & Release Guardrails
- **Protected `main` (`Protect main` ruleset):** Never push directly to `main`. Always branch from `origin/main`, open a PR, wait for `CI` (`Format, Vet, Race Tests, Lint & Vulncheck`) to pass, squash-merge (`gh pr merge <num> --squash --delete-branch --admin`), and sync `main` (`git pull --ff-only origin main`).
- **Immutable Release Tags (`Protect release tags` ruleset):** `refs/tags/v*` cannot be deleted or force-updated once pushed. Always merge the version-bump PR to `main` and verify `HEAD == origin/main` before creating/pushing a `v*` tag.
- **Formatting Parity with CI:** CI runs the Go version in `go.mod` (`1.25.5`). Before pushing Go edits, run `gofmt -l` with `GOTOOLCHAIN=go1.25.5`, then unset `GOTOOLCHAIN` before running local `go test` so local tests use the installed toolchain cache.
- **Windows Shell & Line Endings:** On Windows PowerShell 5.1, chain commands with `;` and check `$LASTEXITCODE` (never `&&`). Keep LF (`\n`) line endings on all `*.sh` scripts.

## License & Packaging Metadata Parity
- Skipper is licensed under **Apache-2.0** (`LICENSE`). Keep `license` / `License` set to `Apache-2.0` across `Formula/skipper.rb`, `packaging/scoop/skipper.json`, and `packaging/winget/sensi012.skipper.yaml`.
- On every release, keep version strings in sync across `cmd/skipper/main.go`, `pkg/security/sbom.go`, `.github/workflows/release.yaml`, `.github/ISSUE_TEMPLATE/bug_report.yml`, and update Homebrew/Scoop/Winget URLs + real SHA256 hashes from `checksums.txt` (lowercase hex for Homebrew/Scoop, uppercase hex for Winget).
