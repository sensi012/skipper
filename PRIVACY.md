# Privacy Policy

**Effective Date:** December 2, 2026

Skipper (`skipper` CLI and `skipper mcp` Model Context Protocol server) is open-source software distributed under the [Apache 2.0 License](LICENSE).

## Zero Telemetry & Zero Data Collection

- **No analytics or phone-home:** Skipper runs 100% locally on your machine. It does **not** collect usage analytics, telemetry, crash reports, or personal data, and it never sends data to any Skipper-operated server.
- **No account or cloud backend required:** All core CLI and MCP operations execute locally against your own files, Docker daemon, and Kubernetes contexts.

## Local State

- Operational memory events (such as rollout/rollback timelines) are stored locally on your machine (for example under `~/.skipper/ledger.jsonl`).
- Any local secret store files created by `skipper secret` remain strictly on your local filesystem.

## External Connections (User-Initiated Only)

Skipper only initiates network connections when you (or your configured local AI agent calling `skipper mcp`) explicitly invoke an operation targeting your own infrastructure or configured endpoints, such as:

- Your local Docker daemon or Docker Compose stack
- Your configured Kubernetes cluster (`kubectl` / `kind`)
- A user-supplied Prometheus endpoint in `skipper rightsize`
- Container registries when building, scanning, or generating SBOMs for images
- User-configured HashiCorp Vault, AWS, or GCP endpoints in the CLI-only `skipper secret sync` command

## MCP Server Credentials

- `skipper mcp` communicates strictly over local `stdio` (JSON-RPC 2.0) with your AI coding client.
- `skipper mcp` reads **zero** credentials from environment variables (`VAULT_TOKEN` is only read lazily at runtime by the CLI-only `skipper secret sync` subcommand).

## Security & Contact

- To report a security vulnerability, please follow [SECURITY.md](SECURITY.md).
- For questions about this policy, open an issue at <https://github.com/sensi012/skipper/issues>.
