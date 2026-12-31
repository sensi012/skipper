---
name: skipper
description: Cloud-native developer workflow and deterministic diagnostics for Docker, Docker Compose, and Kubernetes using the Skipper CLI and MCP server. Use when building, running, inspecting, diagnosing, rightsizing, or troubleshooting containerized workloads.
---

# Skipper Workflow & Diagnostics Skill

Use Skipper for deterministic container/Kubernetes lifecycle operations, preflight checks, and root-cause diagnostics across OpenCode, Claude Code, Cursor, Windsurf, and Antigravity.

## 1. Preflight Environment Check

Always verify daemon and CLI readiness before running builds or deployments:

```bash
skipper doctor --format json
```

## 2. Dry-Run Before Mutating

Preview build, startup, and teardown plans before mutating containers, volumes, or cluster state:

```bash
skipper build --dry-run
skipper up --dry-run
skipper down -v --dry-run
```

## 3. Cache-Busting Rebuilds

When modifying a `Dockerfile`, base image, build arguments, or multi-stage targets, force a clean rebuild so stale layers are not reused:

```bash
skipper up --build --no-cache
```

## 4. Deterministic Diagnostics

Prefer deterministic runtime state and healthcheck inspection before guessing from logs:

```bash
skipper diagnose --format json
skipper diagnose --compose docker-compose.yml
```

## 5. When to Call the 10 Skipper MCP Tools

- `skipper_doctor`: Audit Docker daemon, `kubectl`, `kind`, and port availability before lifecycle operations.
- `skipper_init`: Inspect a project directory and generate a production-hardened `skipper.yaml`.
- `skipper_policy_check`: Validate `skipper.yaml` against security and organizational policies.
- `skipper_manifest`: Synthesize hardened Kubernetes manifests (Deployments, Services, NetworkPolicies, PDBs) from `skipper.yaml`.
- `skipper_diagnose`: Run deterministic diagnostics on a workload or Compose stack. Omit `logs` for live Docker/Compose/Kubernetes inspection (supports `runtime`, `namespace`, `composeFiles`, `workdir`), or pass `logs` for offline 8-detector regex analysis.
- `skipper_investigate_incident`: Correlate operational memory timeline events with deterministic diagnostics into an `IncidentReport`. Omit `logs` for live inspection, or pass `logs` for offline log correlation.
- `skipper_rightsize`: Compare `skipper.yaml` resource requests/limits against P95 utilization (`kubectl top` or Prometheus) to identify cost savings.
- `skipper_rollback`: Preview (`dryRun: true` by default) or execute a Kubernetes `kubectl rollout undo` and record the mutation in operational memory.
- `skipper_sbom`: Generate a CycloneDX 1.5 or SPDX 2.3 SBOM for a local project directory or OCI image.
- `skipper_drift_check`: Detect configuration drift between desired and live Kubernetes manifests or against a live cluster context.

## 6. Live Cluster & Build Lessons

- **Numeric Non-Root UIDs for Kubernetes:** Ensure images deployed to Kubernetes with `runAsNonRoot: true` use numeric `USER` UIDs (Skipper's synthesized builds emit `65532:65532` / `10001:10001`) so the kubelet does not reject symbolic user names with `CreateContainerConfigError`.
- **Kubernetes Pod-State Diagnostics:** `skipper diagnose -r kubernetes` inspects pod/container waiting and terminated states in addition to logs, catching `ImagePullBackOff` and `CreateContainerConfigError` even before containers produce log output.
- **Dockerfile Synthesis in Compose Mode:** `skipper up --build` in Compose mode works seamlessly even for services without an on-disk `Dockerfile` by invoking Skipper's Dockerfile synthesizer.
