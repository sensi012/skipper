# Contributing Guidelines

Thank you for your interest in contributing to the Skipper project!

## Code of Conduct & Governance

- Participation in this project is governed by our [Code of Conduct](CODE_OF_CONDUCT.md).
- Project ownership, decision-making, and the path to becoming a maintainer are documented in [GOVERNANCE.md](GOVERNANCE.md).

## Where to Ask Questions

- **Usage questions, ideas, and design feedback:** Open a thread in [GitHub Discussions](https://github.com/sensi012/skipper/discussions).
- **Bugs, feature requests, and documentation gaps:** Use our [Issue Forms](https://github.com/sensi012/skipper/issues/new/choose).
- **Security vulnerabilities:** Do **not** open a public issue. Follow [`SECURITY.md`](SECURITY.md) to submit a private report via GitHub Private Vulnerability Reporting.

## Issue-First Workflow & Triage Labels

- **Start with an Issue or Discussion first** for new features, schema/CLI changes, or architectural proposals (RFCs in [`docs/rfcs/`](docs/rfcs/)).
- **Jump straight into a PR** for typo fixes, documentation clarifications, small bug fixes, or any open [`good first issue`](https://github.com/sensi012/skipper/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22) / [`help wanted`](https://github.com/sensi012/skipper/issues?q=is%3Aissue+is%3Aopen+label%3A%22help+wanted%22) issue (comment on the issue to let others know you are working on it).

### Issue Label Workflow

| Label | Meaning |
| :--- | :--- |
| `bug` | Confirmed or reported unexpected behavior, crash, or regression |
| `enhancement` | New feature, command, runtime capability, or improvement |
| `documentation` | Missing, unclear, or outdated README/docs content |
| `question` | Usage or design question (typically handled in Discussions) |
| `blocked` | Waiting on an external dependency, upstream bug, or design decision |
| `needs-triage` | Newly filed issue awaiting maintainer review |
| `good first issue` | Scoped, well-defined starter task for first-time contributors |
| `help wanted` | Open task welcoming community pull requests |

## Branch Naming & Commit Style

- Branch from up-to-date `main` using descriptive prefixes:
  - `feat/<short-topic>` for new features
  - `fix/<short-topic>` for bug fixes
  - `docs/<short-topic>` for documentation updates
  - `chore/<short-topic>` for CI, tooling, or maintenance
- Use **Conventional Commits** for commit messages and PR titles (for example, `feat(cli): ...`, `fix(runtime): ...`, `docs(contributing): ...`, `chore(ci): ...`).

## Development Setup

1. **Prerequisites**:
   - Go 1.25+
   - Docker Engine or Docker Desktop
   - `kubectl` and `kind` (optional for local Kubernetes testing)
   - `golangci-lint` v2 (optional for running CI lint locally)

2. **Clone and Build**:
   ```bash
   git clone https://github.com/sensi012/skipper.git
   cd skipper
   go build -o bin/skipper ./cmd/skipper
   ```

3. **Running Checks (matches CI)**:
   ```bash
   gofmt -l .
   go vet ./...
   go test -race -count=1 ./...
   golangci-lint run
   go run golang.org/x/vuln/cmd/govulncheck@latest ./...
   ```

   For real-world Docker, Docker Compose, and `kind` end-to-end verification, see [Real-World Integration Testing](docs/realworld-testing.md).

## Testing Conventions

- Write **table-driven Go unit tests** next to the package you modify (`*_test.go`).
- Keep unit tests **offline and deterministic** by mocking `execCommand` or runtime adapters rather than requiring a live Docker daemon or Kubernetes cluster in `go test ./...`.
- Verify zero panics on malformed user input and maintain strict `stdout`/`stderr` separation when `--format json` is passed (valid JSON only on `stdout`).

## Pull Request Guidelines

- Fill out [`.github/PULL_REQUEST_TEMPLATE.md`](.github/PULL_REQUEST_TEMPLATE.md) and link the related issue (`Closes #<id>`) when applicable.
- Ensure `gofmt`, `go vet`, `-race` tests, and `golangci-lint` (see [`.golangci.yml`](.golangci.yml)) pass before opening a PR.
- Update [`README.md`](README.md) or [`docs/cli-reference.md`](docs/cli-reference.md) whenever CLI commands, flags, or `skipper.yaml` fields change.
- Maintain convention over configuration: keep `skipper.yaml` declarative and minimal.
- When adding diagnostic detectors, adhere to the `Detector` interface in [`pkg/diagnostics/engine.go`](pkg/diagnostics/engine.go).
