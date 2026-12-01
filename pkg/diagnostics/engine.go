package diagnostics

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode"

	"github.com/sensi012/skipper/pkg/opmem"
)

func validateDiagArg(label, val string) error {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return fmt.Errorf("%s is required", label)
	}
	if strings.HasPrefix(trimmed, "-") {
		return fmt.Errorf("invalid %s %q: must not start with '-'", label, val)
	}
	for _, r := range trimmed {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return fmt.Errorf("invalid %s %q: must not contain whitespace or control characters", label, val)
		}
	}
	return nil
}

// IncidentSeverity ranks diagnostic findings
type IncidentSeverity string

const (
	SeverityInfo     IncidentSeverity = "INFO"
	SeverityWarning  IncidentSeverity = "WARNING"
	SeverityCritical IncidentSeverity = "CRITICAL"
)

// DiagnosticFinding represents a deterministic or AI-grounded root-cause determination
type DiagnosticFinding struct {
	DetectorName   string           `json:"detectorName"`
	Severity       IncidentSeverity `json:"severity"`
	WorkloadName   string           `json:"workloadName"`
	RootCause      string           `json:"rootCause"`
	Evidence       []string         `json:"evidence"`
	SuggestedFix   string           `json:"suggestedFix"`
	RemediationCmd string           `json:"remediationCmd,omitempty"`
	Confidence     float64          `json:"confidence"` // 0.0 - 1.0
	Timestamp      time.Time        `json:"timestamp"`
}

// Detector interface implemented by all deterministic rule evaluators
type Detector interface {
	Name() string
	Evaluate(ctx context.Context, namespace, workload string, tailLogs string) (*DiagnosticFinding, error)
}

// DeterministicMatrix manages the rule-based diagnostic suite
type DeterministicMatrix struct {
	detectors []Detector
	ledger    *opmem.OperationalMemoryLedger
}

// NewDeterministicMatrix constructs the matrix with 8 critical Kubernetes detectors
func NewDeterministicMatrix(ledger *opmem.OperationalMemoryLedger) *DeterministicMatrix {
	return &DeterministicMatrix{
		ledger: ledger,
		detectors: []Detector{
			&OOMKilledDetector{},
			&CrashLoopDetector{},
			&ImagePullDetector{},
			&ReadinessProbeDetector{},
			&PendingPodDetector{},
			&NetworkDropDetector{},
			&IngressRoutingDetector{},
			&DNSResolutionDetector{},
		},
	}
}

// Diagnose executes all detectors and returns active incident findings
func (m *DeterministicMatrix) Diagnose(ctx context.Context, namespace, workload string, tailLogs string) ([]DiagnosticFinding, error) {
	var findings []DiagnosticFinding

	for _, d := range m.detectors {
		finding, err := d.Evaluate(ctx, namespace, workload, tailLogs)
		if err == nil && finding != nil {
			findings = append(findings, *finding)

			// Record symptom into operational memory
			if m.ledger != nil {
				_ = m.ledger.RecordTelemetryEvent(&opmem.CausalEvent{
					Timestamp:   time.Now(),
					Type:        "SYSTEM_SIGNAL",
					Source:      d.Name(),
					Description: fmt.Sprintf("[%s] %s on %s: %s", finding.Severity, finding.DetectorName, workload, finding.RootCause),
					Severity:    string(finding.Severity),
				})
			}
		}
	}

	return findings, nil
}

// 1. OOMKilled Detector (Exit code 137 or cgroup memory pressure)
type OOMKilledDetector struct{}

func (d *OOMKilledDetector) Name() string { return "OOMKilledDetector" }
func (d *OOMKilledDetector) Evaluate(ctx context.Context, ns, workload, logs string) (*DiagnosticFinding, error) {
	if strings.Contains(logs, "exit code 137") || strings.Contains(logs, "Out of memory") || strings.Contains(logs, "OOMKilled") {
		return &DiagnosticFinding{
			DetectorName:   d.Name(),
			Severity:       SeverityCritical,
			WorkloadName:   workload,
			RootCause:      "Container terminated by Linux Kernel OOM (Out Of Memory) Killer. Memory limit breached.",
			Evidence:       []string{"Process exited with code 137", "Kernel OOM event detected in container cgroup"},
			SuggestedFix:   "Increase memory limits in skipper.yaml: 'runtime.resources.memory.limit: 1Gi'",
			RemediationCmd: "skipper rightsize",
			Confidence:     1.0,
			Timestamp:      time.Now(),
		}, nil
	}
	return nil, nil
}

// 2. CrashLoopBackOff Detector (Exit code 1, 2, 139 Segmentation Fault)
type CrashLoopDetector struct{}

func (d *CrashLoopDetector) Name() string { return "CrashLoopDetector" }
func (d *CrashLoopDetector) Evaluate(ctx context.Context, ns, workload, logs string) (*DiagnosticFinding, error) {
	if strings.Contains(logs, "CrashLoopBackOff") || strings.Contains(logs, "panic:") || strings.Contains(logs, "SIGSEGV") || strings.Contains(strings.ToLower(logs), "[nodemon] app crashed") {
		return &DiagnosticFinding{
			DetectorName:   d.Name(),
			Severity:       SeverityCritical,
			WorkloadName:   workload,
			RootCause:      "Application process panicking or aborting immediately upon startup.",
			Evidence:       []string{"CrashLoopBackOff condition active", "Fatal runtime exception or unhandled panic detected in stderr"},
			SuggestedFix:   "Inspect application startup environment variables or run 'skipper debug' to inspect missing config files",
			RemediationCmd: fmt.Sprintf("skipper debug %s", workload),
			Confidence:     0.95,
			Timestamp:      time.Now(),
		}, nil
	}
	return nil, nil
}

// 3. ImagePullBackOff / ErrImagePull Detector
type ImagePullDetector struct{}

func (d *ImagePullDetector) Name() string { return "ImagePullDetector" }
func (d *ImagePullDetector) Evaluate(ctx context.Context, ns, workload, logs string) (*DiagnosticFinding, error) {
	if strings.Contains(logs, "ImagePullBackOff") || strings.Contains(logs, "ErrImagePull") || strings.Contains(logs, "manifest unknown") {
		return &DiagnosticFinding{
			DetectorName:   d.Name(),
			Severity:       SeverityCritical,
			WorkloadName:   workload,
			RootCause:      "Container registry returned 404/Not Found or image tag does not exist.",
			Evidence:       []string{"ErrImagePull reported by kubelet", "Registry authentication or image tag mismatch"},
			SuggestedFix:   "Run 'skipper build' to generate image locally or verify registry pull credentials",
			RemediationCmd: "skipper build",
			Confidence:     1.0,
			Timestamp:      time.Now(),
		}, nil
	}
	return nil, nil
}

// 4. ReadinessProbe Failure Detector
type ReadinessProbeDetector struct{}

func (d *ReadinessProbeDetector) Name() string { return "ReadinessProbeDetector" }
func (d *ReadinessProbeDetector) Evaluate(ctx context.Context, ns, workload, logs string) (*DiagnosticFinding, error) {
	if strings.Contains(logs, "Readiness probe failed") || strings.Contains(logs, "connection refused") {
		return &DiagnosticFinding{
			DetectorName:   d.Name(),
			Severity:       SeverityWarning,
			WorkloadName:   workload,
			RootCause:      "HTTP readiness probe endpoint failing or port unreachable.",
			Evidence:       []string{"Kubelet reported readiness probe HTTP 500 or connection refused"},
			SuggestedFix:   "Verify health.readiness.path and port configuration in skipper.yaml matches HTTP server listener",
			RemediationCmd: fmt.Sprintf("skipper logs %s", workload),
			Confidence:     0.90,
			Timestamp:      time.Now(),
		}, nil
	}
	return nil, nil
}

// 5. Pending Pod Detector (Resource Starvation or Node Taints)
type PendingPodDetector struct{}

func (d *PendingPodDetector) Name() string { return "PendingPodDetector" }
func (d *PendingPodDetector) Evaluate(ctx context.Context, ns, workload, logs string) (*DiagnosticFinding, error) {
	if strings.Contains(logs, "Insufficient cpu") || strings.Contains(logs, "Insufficient memory") || strings.Contains(logs, "0/1 nodes are available") {
		return &DiagnosticFinding{
			DetectorName:   d.Name(),
			Severity:       SeverityCritical,
			WorkloadName:   workload,
			RootCause:      "Pod cannot be scheduled due to cluster resource starvation (CPU/Memory limits exceed cluster capacity).",
			Evidence:       []string{"Kubernetes scheduler event: Insufficient compute resources"},
			SuggestedFix:   "Scale cluster node pool or lower requested resource allocations in skipper.yaml",
			RemediationCmd: "skipper rightsize",
			Confidence:     1.0,
			Timestamp:      time.Now(),
		}, nil
	}
	return nil, nil
}

// 6. Network Drop Detector (NetworkPolicy ingress/egress blocks)
type NetworkDropDetector struct{}

func (d *NetworkDropDetector) Name() string { return "NetworkDropDetector" }
func (d *NetworkDropDetector) Evaluate(ctx context.Context, ns, workload, logs string) (*DiagnosticFinding, error) {
	if strings.Contains(logs, "NetworkPolicy dropped") || strings.Contains(logs, "Connection timed out") {
		return &DiagnosticFinding{
			DetectorName:   d.Name(),
			Severity:       SeverityWarning,
			WorkloadName:   workload,
			RootCause:      "Network egress/ingress packets dropped by active NetworkPolicy isolation rules.",
			Evidence:       []string{"Connection timeout across inter-service call"},
			SuggestedFix:   "Declare required dependent service in skipper.yaml 'dependencies.services' to synthesize allow rules",
			RemediationCmd: "skipper manifest",
			Confidence:     0.85,
			Timestamp:      time.Now(),
		}, nil
	}
	return nil, nil
}

// 7. Ingress Routing Failure Detector
type IngressRoutingDetector struct{}

func (d *IngressRoutingDetector) Name() string { return "IngressRoutingDetector" }
func (d *IngressRoutingDetector) Evaluate(ctx context.Context, ns, workload, logs string) (*DiagnosticFinding, error) {
	if strings.Contains(logs, "503 Service Temporarily Unavailable") || strings.Contains(logs, "no endpoints available") {
		return &DiagnosticFinding{
			DetectorName:   d.Name(),
			Severity:       SeverityWarning,
			WorkloadName:   workload,
			RootCause:      "Ingress controller has no healthy backend Service endpoints available to route traffic.",
			Evidence:       []string{"HTTP 503 from ingress controller", "0 endpoints registered for backend Service"},
			SuggestedFix:   "Ensure pod readiness probe passes so pod is added to Service endpoints slice",
			RemediationCmd: fmt.Sprintf("skipper status %s", workload),
			Confidence:     0.90,
			Timestamp:      time.Now(),
		}, nil
	}
	return nil, nil
}

// 8. DNS Resolution Failure Detector
type DNSResolutionDetector struct{}

func (d *DNSResolutionDetector) Name() string { return "DNSResolutionDetector" }
func (d *DNSResolutionDetector) Evaluate(ctx context.Context, ns, workload, logs string) (*DiagnosticFinding, error) {
	if strings.Contains(logs, "dial tcp: lookup") || strings.Contains(logs, "server misbehaving") {
		return &DiagnosticFinding{
			DetectorName:   d.Name(),
			Severity:       SeverityWarning,
			WorkloadName:   workload,
			RootCause:      "Cluster CoreDNS resolution failed for hostname.",
			Evidence:       []string{"Lookup failure inside application socket layer"},
			SuggestedFix:   "Verify CoreDNS health and verify service names use standard '<service>.<namespace>.svc.cluster.local' conventions",
			RemediationCmd: "skipper local status",
			Confidence:     0.90,
			Timestamp:      time.Now(),
		}, nil
	}
	return nil, nil
}

// ContextGroundedEngine combines deterministic findings with operational memory RAG for AI-grade diagnosis
type ContextGroundedEngine struct {
	Matrix      *DeterministicMatrix
	Ledger      *opmem.OperationalMemoryLedger
	Runtime     string
	execCommand func(ctx context.Context, name string, arg ...string) *exec.Cmd
}

// NewContextGroundedEngine constructs the unified diagnostic reasoning engine
func NewContextGroundedEngine(ledger *opmem.OperationalMemoryLedger) *ContextGroundedEngine {
	return &ContextGroundedEngine{
		Matrix:      NewDeterministicMatrix(ledger),
		Ledger:      ledger,
		execCommand: exec.CommandContext,
	}
}

// SetExecCommand overrides the command factory used to inspect containers/deployments (primarily for tests).
func (e *ContextGroundedEngine) SetExecCommand(fn func(ctx context.Context, name string, arg ...string) *exec.Cmd) {
	if fn == nil {
		fn = exec.CommandContext
	}
	e.execCommand = fn
}

func (e *ContextGroundedEngine) command(ctx context.Context, name string, arg ...string) *exec.Cmd {
	if e.execCommand != nil {
		return e.execCommand(ctx, name, arg...)
	}
	return exec.CommandContext(ctx, name, arg...)
}

type dockerHealthLogEntry struct {
	ExitCode int    `json:"ExitCode"`
	Output   string `json:"Output"`
}

type dockerHealthState struct {
	Status        string                 `json:"Status"`
	FailingStreak int                    `json:"FailingStreak"`
	Log           []dockerHealthLogEntry `json:"Log"`
}

type dockerContainerState struct {
	Status     string             `json:"Status"`
	Running    bool               `json:"Running"`
	Paused     bool               `json:"Paused"`
	Restarting bool               `json:"Restarting"`
	OOMKilled  bool               `json:"OOMKilled"`
	Dead       bool               `json:"Dead"`
	ExitCode   int                `json:"ExitCode"`
	Error      string             `json:"Error"`
	Health     *dockerHealthState `json:"Health"`
}

type dockerInspectEntry struct {
	Name  string               `json:"Name"`
	State dockerContainerState `json:"State"`
}

func trimEvidenceText(s string, maxLen int) string {
	cleaned := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", " | "))
	if maxLen > 0 && len(cleaned) > maxLen {
		return cleaned[:maxLen-3] + "..."
	}
	return cleaned
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		t := strings.TrimSpace(lines[i])
		if t != "" {
			return t
		}
	}
	return ""
}

func (e *ContextGroundedEngine) recordFindingEvent(workload string, f DiagnosticFinding) {
	if e.Ledger == nil {
		return
	}
	_ = e.Ledger.RecordTelemetryEvent(&opmem.CausalEvent{
		Timestamp:   time.Now(),
		Type:        "SYSTEM_SIGNAL",
		Source:      f.DetectorName,
		Description: fmt.Sprintf("[%s] %s on %s: %s", f.Severity, f.DetectorName, workload, f.RootCause),
		Severity:    string(f.Severity),
	})
}

var appCrashIndicators = []string{
	"[nodemon] app crashed",
	"error:",
	"typeerror:",
	"referenceerror:",
	"syntaxerror:",
	"cannot find module",
	"module_not_found",
	"eaddrinuse",
	"traceback (most recent call last):",
	"modulenotfounderror:",
	"panic:",
	"fatal:",
}

// ExtractAppCrashLines scans container logs for watched-process and startup crash indicators,
// returning up to 5 deduplicated, trimmed lines (max 240 characters each).
func ExtractAppCrashLines(logs string) []string {
	if strings.TrimSpace(logs) == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(logs, "\r\n", "\n"), "\n")
	seen := make(map[string]struct{}, 5)
	out := make([]string, 0, 5)
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		matched := false
		for _, ind := range appCrashIndicators {
			if strings.Contains(lower, ind) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		if len(trimmed) > 240 {
			trimmed = trimmed[:237] + "..."
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
		if len(out) >= 5 {
			break
		}
	}
	return out
}

func evaluateDockerContainerState(workload string, state dockerContainerState, tailLogs string) []DiagnosticFinding {
	var findings []DiagnosticFinding
	now := time.Now()

	// 1. Docker healthcheck status (unhealthy or failing starting probe)
	if state.Health != nil {
		hStatus := strings.ToLower(strings.TrimSpace(state.Health.Status))
		if hStatus == "unhealthy" || (hStatus == "starting" && state.Health.FailingStreak > 0) {
			severity := SeverityCritical
			confidence := 1.0
			if hStatus == "starting" {
				severity = SeverityWarning
				confidence = 0.90
			}

			evidence := []string{
				fmt.Sprintf("Docker health status: %s (failing streak: %d)", hStatus, state.Health.FailingStreak),
			}
			var lastOut string
			if len(state.Health.Log) > 0 {
				last := state.Health.Log[len(state.Health.Log)-1]
				lastOut = trimEvidenceText(last.Output, 300)
				if lastOut != "" {
					evidence = append(evidence, fmt.Sprintf("Last healthcheck exit code %d: %s", last.ExitCode, lastOut))
				} else {
					evidence = append(evidence, fmt.Sprintf("Last healthcheck exited with code %d", last.ExitCode))
				}
			}

			rootCause := fmt.Sprintf("Docker container healthcheck is %s (failing streak: %d).", hStatus, state.Health.FailingStreak)
			suggestedFix := "Inspect the container's HEALTHCHECK command, exposed port, and application readiness endpoint."
			if state.Running {
				if crashLines := ExtractAppCrashLines(tailLogs); len(crashLines) > 0 {
					rootCause = "Application crashed inside a running container (e.g. a file watcher like nodemon kept the container alive), preventing the healthcheck port from binding."
					limit := len(crashLines)
					if limit > 3 {
						limit = 3
					}
					for _, line := range crashLines[:limit] {
						evidence = append(evidence, "Application crash in logs: "+line)
					}
					suggestedFix = "Fix the application startup crash shown in container logs (e.g., missing dependency or runtime config) and rebuild/restart the service."
				} else if strings.Contains(strings.ToLower(lastOut), "connection refused") {
					rootCause = "Container healthcheck probe is failing with 'Connection refused' while the container process is running."
					if strings.Contains(lastOut, "127.0.0.1") {
						suggestedFix = "Container is running but port refused connections on 127.0.0.1 — verify the server is listening on the expected port and has finished starting."
					} else {
						suggestedFix = "Verify the healthcheck port matches the listener port, and check IPv4 (127.0.0.1 / 0.0.0.0) vs IPv6 (localhost -> ::1) binding (e.g., BusyBox wget to localhost may hit ::1 when nginx listens only on IPv4)."
					}
				}
			}

			findings = append(findings, DiagnosticFinding{
				DetectorName:   "ContainerHealthDetector",
				Severity:       severity,
				WorkloadName:   workload,
				RootCause:      rootCause,
				Evidence:       evidence,
				SuggestedFix:   suggestedFix,
				RemediationCmd: fmt.Sprintf("skipper logs %s", workload),
				Confidence:     confidence,
				Timestamp:      now,
			})
		}
	}

	// 2. Container lifecycle state (OOMKilled, exited non-zero, restarting, dead, or created/blocked)
	status := strings.ToLower(strings.TrimSpace(state.Status))
	switch {
	case state.OOMKilled || state.ExitCode == 137:
		findings = append(findings, DiagnosticFinding{
			DetectorName:   "OOMKilledDetector",
			Severity:       SeverityCritical,
			WorkloadName:   workload,
			RootCause:      "Container terminated by Linux Kernel OOM (Out Of Memory) Killer. Memory limit breached.",
			Evidence:       []string{fmt.Sprintf("Docker state: status=%s, oomKilled=%v, exitCode=%d", status, state.OOMKilled, state.ExitCode)},
			SuggestedFix:   "Increase memory limits in skipper.yaml or docker-compose.yml (e.g. '512Mi' -> '1Gi')",
			RemediationCmd: "skipper rightsize",
			Confidence:     1.0,
			Timestamp:      now,
		})
	case state.Restarting || ((status == "exited" || status == "dead") && state.ExitCode != 0):
		evidence := []string{
			fmt.Sprintf("Docker state: status=%s, exitCode=%d", status, state.ExitCode),
		}
		if strings.TrimSpace(state.Error) != "" {
			evidence = append(evidence, fmt.Sprintf("Docker error: %s", strings.TrimSpace(state.Error)))
		}
		if lastLine := trimEvidenceText(lastNonEmptyLine(tailLogs), 200); lastLine != "" {
			evidence = append(evidence, fmt.Sprintf("Last log line: %s", lastLine))
		}
		findings = append(findings, DiagnosticFinding{
			DetectorName:   "CrashLoopDetector",
			Severity:       SeverityCritical,
			WorkloadName:   workload,
			RootCause:      fmt.Sprintf("Container is %s (exit code %d).", status, state.ExitCode),
			Evidence:       evidence,
			SuggestedFix:   "Inspect container logs and startup configuration or run 'skipper debug' to troubleshoot",
			RemediationCmd: fmt.Sprintf("skipper logs %s", workload),
			Confidence:     0.95,
			Timestamp:      now,
		})
	case status == "created":
		findings = append(findings, DiagnosticFinding{
			DetectorName:   "DependencyBlockedDetector",
			Severity:       SeverityWarning,
			WorkloadName:   workload,
			RootCause:      "Container was created but never started (typically waiting on an unhealthy or failed depends_on dependency).",
			Evidence:       []string{"Docker state: created (not started)"},
			SuggestedFix:   "Check dependent services with 'skipper status' or 'skipper diagnose' and fix unhealthy upstream dependencies first",
			RemediationCmd: "skipper status",
			Confidence:     0.95,
			Timestamp:      now,
		})
	}

	return findings
}

// RunDiagnostics executes the full deterministic + contextual analysis
func (e *ContextGroundedEngine) RunDiagnostics(ctx context.Context, ns, workload string) ([]DiagnosticFinding, error) {
	if err := validateDiagArg("workload name", workload); err != nil {
		return nil, err
	}
	if strings.TrimSpace(ns) == "" {
		ns = "default"
	}
	if err := validateDiagArg("namespace", ns); err != nil {
		return nil, err
	}

	runtimeMode := strings.ToLower(strings.TrimSpace(e.Runtime))
	if runtimeMode == "" {
		runtimeMode = "kubernetes"
	}

	// Query recent operational mutations BEFORE recording new SYSTEM_SIGNAL events
	// so diagnostic findings do not echo themselves as causal mutations.
	var timeline []opmem.CausalEvent
	if e.Ledger != nil {
		if rawTimeline, qErr := e.Ledger.QueryTimeline(workload, 1*time.Hour); qErr == nil {
			for _, ev := range rawTimeline {
				if strings.EqualFold(ev.Type, "MUTATION") {
					timeline = append(timeline, ev)
				}
			}
		}
	}

	var tailLogs string
	var stateFindings []DiagnosticFinding

	if runtimeMode == "docker" {
		inspectCmd := e.command(ctx, "docker", "inspect", workload)
		inspectOut, err := inspectCmd.CombinedOutput()
		if err != nil {
			detail := strings.TrimSpace(string(inspectOut))
			lower := strings.ToLower(detail)
			if strings.Contains(lower, "no such object") || strings.Contains(lower, "no such container") {
				return nil, fmt.Errorf("container %q not found", workload)
			}
			if detail != "" {
				return nil, fmt.Errorf("failed to inspect docker container %q: %w (%s)", workload, err, detail)
			}
			return nil, fmt.Errorf("failed to inspect docker container %q: %w", workload, err)
		}

		var entries []dockerInspectEntry
		if err := json.Unmarshal(inspectOut, &entries); err != nil || len(entries) == 0 {
			return nil, fmt.Errorf("container %q not found or returned invalid inspect payload", workload)
		}
		state := entries[0].State

		if !strings.EqualFold(strings.TrimSpace(state.Status), "created") {
			logCmd := e.command(ctx, "docker", "logs", "--tail", "100", workload)
			if out, err := logCmd.CombinedOutput(); err == nil {
				tailLogs = string(out)
			}
		}

		stateFindings = evaluateDockerContainerState(workload, state, tailLogs)
		for _, f := range stateFindings {
			e.recordFindingEvent(workload, f)
		}
	} else {
		// Kubernetes runtime: fail fast if deployment does not exist or cluster is unreachable
		cmd := e.command(ctx, "kubectl", "logs", fmt.Sprintf("deployment/%s", workload), "-n", ns, "--tail=100")
		out, err := cmd.CombinedOutput()
		if err != nil {
			detail := strings.TrimSpace(string(out))
			if detail != "" {
				return nil, fmt.Errorf("kubernetes workload %q in namespace %q not found or unreachable: %w (%s)", workload, ns, err, detail)
			}
			return nil, fmt.Errorf("kubernetes workload %q in namespace %q not found or unreachable: %w", workload, ns, err)
		}
		tailLogs = string(out)
	}

	// 3. Evaluate deterministic log matrix and merge without duplicating state detectors
	matrix := e.Matrix
	if matrix == nil {
		matrix = NewDeterministicMatrix(e.Ledger)
	}
	logFindings, err := matrix.Diagnose(ctx, ns, workload, tailLogs)
	if err != nil {
		return nil, err
	}

	findings := make([]DiagnosticFinding, 0, len(stateFindings)+len(logFindings))
	seenDetectors := make(map[string]bool, len(stateFindings))
	for _, f := range stateFindings {
		findings = append(findings, f)
		seenDetectors[f.DetectorName] = true
	}
	for _, f := range logFindings {
		if seenDetectors[f.DetectorName] {
			continue
		}
		findings = append(findings, f)
		seenDetectors[f.DetectorName] = true
	}

	// 4. Ground findings with timeline causal context
	if len(timeline) > 0 && len(findings) > 0 {
		for i := range findings {
			lastEvent := timeline[len(timeline)-1]
			findings[i].Evidence = append(findings[i].Evidence,
				fmt.Sprintf("Preceded by mutation at %s: %s", lastEvent.Timestamp.Format("15:04:05"), lastEvent.Description))
		}
	}

	return findings, nil
}
