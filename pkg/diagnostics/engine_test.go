package diagnostics

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sensi012/skipper/pkg/opmem"
)

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	fmt.Fprint(os.Stdout, os.Getenv("HELPER_STDOUT"))
	if os.Getenv("HELPER_EXIT_CODE") == "1" {
		os.Exit(1)
	}
	os.Exit(0)
}

func fakeDiagExec(stdout string, exitCode int) func(context.Context, string, ...string) *exec.Cmd {
	return func(ctx context.Context, name string, args ...string) *exec.Cmd {
		cs := append([]string{"-test.run=TestHelperProcess", "--", name}, args...)
		cmd := exec.CommandContext(ctx, os.Args[0], cs...)
		cmd.Env = append(os.Environ(),
			"GO_WANT_HELPER_PROCESS=1",
			"HELPER_STDOUT="+stdout,
			fmt.Sprintf("HELPER_EXIT_CODE=%d", exitCode),
		)
		return cmd
	}
}

func TestDetectors(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name         string
		detector     Detector
		triggerLogs  string
		cleanLogs    string
		expectedName string
	}{
		{"OOMKilled", &OOMKilledDetector{}, "fatal error: exit code 137 triggered", "all normal", "OOMKilledDetector"},
		{"CrashLoop", &CrashLoopDetector{}, "panic: runtime error: invalid memory address", "all normal", "CrashLoopDetector"},
		{"ImagePull", &ImagePullDetector{}, "Failed to pull image: ErrImagePull", "all normal", "ImagePullDetector"},
		{"ReadinessProbe", &ReadinessProbeDetector{}, "Readiness probe failed: HTTP 500", "all normal", "ReadinessProbeDetector"},
		{"PendingPod", &PendingPodDetector{}, "0/1 nodes are available: Insufficient cpu", "all normal", "PendingPodDetector"},
		{"NetworkDrop", &NetworkDropDetector{}, "NetworkPolicy dropped cross-cluster packet", "all normal", "NetworkDropDetector"},
		{"IngressRouting", &IngressRoutingDetector{}, "503 Service Temporarily Unavailable", "all normal", "IngressRoutingDetector"},
		{"DNSResolution", &DNSResolutionDetector{}, "dial tcp: lookup auth.internal: server misbehaving", "all normal", "DNSResolutionDetector"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.detector.Name() != tc.expectedName {
				t.Fatalf("expected name %s, got %s", tc.expectedName, tc.detector.Name())
			}

			// Test trigger
			finding, err := tc.detector.Evaluate(ctx, "default", "test-pod", tc.triggerLogs)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if finding == nil {
				t.Fatalf("expected finding for trigger logs")
			}

			// Test clean
			cleanFinding, err := tc.detector.Evaluate(ctx, "default", "test-pod", tc.cleanLogs)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cleanFinding != nil {
				t.Fatalf("expected no finding for clean logs")
			}
		})
	}
}

func TestDeterministicMatrix(t *testing.T) {
	tempDir := t.TempDir()
	ledger, err := opmem.NewOperationalMemoryLedger(tempDir)
	if err != nil {
		t.Fatalf("failed to create ledger: %v", err)
	}

	matrix := NewDeterministicMatrix(ledger)
	logs := `
		panic: nil pointer dereference
		exit code 137
	`
	findings, err := matrix.Diagnose(context.Background(), "default", "cart-service", logs)
	if err != nil {
		t.Fatalf("unexpected diagnose error: %v", err)
	}

	if len(findings) < 2 {
		t.Fatalf("expected at least 2 findings, got %d", len(findings))
	}

	events, err := ledger.QueryTimeline("cart-service", 1*time.Hour)
	if err != nil {
		t.Fatalf("failed to query timeline: %v", err)
	}
	if len(events) < 2 {
		t.Fatalf("expected events in ledger, got %d", len(events))
	}
}

func TestContextGroundedEngineAndInputValidation(t *testing.T) {
	ledger, err := opmem.NewOperationalMemoryLedger(t.TempDir())
	if err != nil {
		t.Fatalf("failed to create ledger: %v", err)
	}
	_ = ledger.RecordTelemetryEvent(&opmem.CausalEvent{
		Timestamp:   time.Now().UTC(),
		Type:        "MUTATION",
		Source:      "deploy",
		Description: "Rolled out v2.1",
		Severity:    "INFO",
	})

	eng := NewContextGroundedEngine(ledger)
	eng.execCommand = fakeDiagExec("OOMKilled: exit code 137\n", 0)

	findings, err := eng.RunDiagnostics(context.Background(), "", "orders-api")
	if err != nil {
		t.Fatalf("RunDiagnostics failed: %v", err)
	}
	if len(findings) != 1 || findings[0].DetectorName != "OOMKilledDetector" {
		t.Fatalf("expected OOMKilled finding, got %+v", findings)
	}
	lastEvidence := findings[0].Evidence[len(findings[0].Evidence)-1]
	if !strings.Contains(lastEvidence, "Preceded by mutation") {
		t.Errorf("expected timeline-grounded evidence, got %v", findings[0].Evidence)
	}

	// Nil ledger / nil matrix does not panic
	nilEng := &ContextGroundedEngine{
		execCommand: fakeDiagExec("ImagePullBackOff\n", 0),
	}
	if _, err := nilEng.RunDiagnostics(context.Background(), "prod", "orders-api"); err != nil {
		t.Fatalf("RunDiagnostics with nil ledger/matrix failed: %v", err)
	}

	// Flag injection & empty workload validation
	if _, err := eng.RunDiagnostics(context.Background(), "default", ""); err == nil {
		t.Errorf("expected error for empty workload")
	}
	for _, bad := range []string{"--kubeconfig=/etc/passwd", "-n", "bad name", "bad\nname"} {
		if _, err := eng.RunDiagnostics(context.Background(), "default", bad); err == nil {
			t.Errorf("RunDiagnostics should reject unsafe workload %q", bad)
		}
		if _, err := eng.RunDiagnostics(context.Background(), bad, "orders-api"); err == nil {
			t.Errorf("RunDiagnostics should reject unsafe namespace %q", bad)
		}
	}
}

func TestContextGroundedEngine_DockerRuntime(t *testing.T) {
	ctx := context.Background()

	t.Run("detects unhealthy container with IPv4/IPv6 hint", func(t *testing.T) {
		inspectJSON := `[{"Name":"/whistech-platform-frontend-1","State":{"Status":"running","Running":true,"ExitCode":0,"Health":{"Status":"unhealthy","FailingStreak":4,"Log":[{"ExitCode":1,"Output":"wget: can't connect to remote host: Connection refused\n"}]}}}]`
		eng := NewContextGroundedEngine(nil)
		eng.Runtime = "docker"
		eng.SetExecCommand(func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if len(args) > 0 && args[0] == "inspect" {
				return fakeDiagExec(inspectJSON, 0)(ctx, name, args...)
			}
			return fakeDiagExec("nginx started on port 80\n", 0)(ctx, name, args...)
		})

		findings, err := eng.RunDiagnostics(ctx, "default", "whistech-platform-frontend-1")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(findings) == 0 {
			t.Fatalf("expected unhealthy finding, got 0 findings")
		}
		f := findings[0]
		if f.DetectorName != "ContainerHealthDetector" || f.Severity != SeverityCritical {
			t.Fatalf("expected CRITICAL ContainerHealthDetector, got %+v", f)
		}
		joinedEv := strings.Join(f.Evidence, "\n")
		if !strings.Contains(joinedEv, "failing streak: 4") || !strings.Contains(joinedEv, "Connection refused") {
			t.Errorf("expected failing streak and probe output in evidence, got: %v", f.Evidence)
		}
		if !strings.Contains(f.SuggestedFix, "IPv4") || !strings.Contains(f.SuggestedFix, "IPv6") {
			t.Errorf("expected IPv4/IPv6 binding hint in SuggestedFix, got: %s", f.SuggestedFix)
		}
	})

	t.Run("errors on nonexistent container", func(t *testing.T) {
		eng := NewContextGroundedEngine(nil)
		eng.Runtime = "docker"
		eng.SetExecCommand(fakeDiagExec("Error: No such object: frontend\n", 1))

		_, err := eng.RunDiagnostics(ctx, "default", "frontend")
		if err == nil {
			t.Fatal("expected error for nonexistent container, got nil")
		}
		if !strings.Contains(err.Error(), "not found") {
			t.Errorf("expected 'not found' error, got: %v", err)
		}
	})

	t.Run("detects OOMKilled, exited, and created containers", func(t *testing.T) {
		cases := []struct {
			name         string
			inspectJSON  string
			wantDetector string
		}{
			{
				name:         "oomkilled",
				inspectJSON:  `[{"State":{"Status":"exited","Running":false,"OOMKilled":true,"ExitCode":137}}]`,
				wantDetector: "OOMKilledDetector",
			},
			{
				name:         "exited nonzero",
				inspectJSON:  `[{"State":{"Status":"exited","Running":false,"ExitCode":1,"Error":"boom"}}]`,
				wantDetector: "CrashLoopDetector",
			},
			{
				name:         "created blocked dependency",
				inspectJSON:  `[{"State":{"Status":"created","Running":false,"ExitCode":0}}]`,
				wantDetector: "DependencyBlockedDetector",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				eng := NewContextGroundedEngine(nil)
				eng.Runtime = "docker"
				eng.SetExecCommand(func(ctx context.Context, name string, args ...string) *exec.Cmd {
					if len(args) > 0 && args[0] == "inspect" {
						return fakeDiagExec(tc.inspectJSON, 0)(ctx, name, args...)
					}
					return fakeDiagExec("fatal startup error\n", 0)(ctx, name, args...)
				})
				findings, err := eng.RunDiagnostics(ctx, "default", "svc-1")
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				if len(findings) == 0 || findings[0].DetectorName != tc.wantDetector {
					t.Fatalf("expected %s, got %+v", tc.wantDetector, findings)
				}
			})
		}
	})
}

func TestExtractAppCrashLines(t *testing.T) {
	longErr := "Error: " + strings.Repeat("x", 300)
	logs := strings.Join([]string{
		"normal startup line",
		"  [nodemon] app crashed - waiting for file changes before starting...  ",
		"  [nodemon] app crashed - waiting for file changes before starting...  ",
		"TypeError: Cannot read properties of undefined",
		"Error: Cannot find module 'express'",
		"Traceback (most recent call last):",
		longErr,
		"FATAL: extra line beyond cap of 5",
	}, "\n")

	lines := ExtractAppCrashLines(logs)
	if len(lines) != 5 {
		t.Fatalf("expected 5 capped deduplicated lines, got %d: %v", len(lines), lines)
	}
	if lines[0] != "[nodemon] app crashed - waiting for file changes before starting..." {
		t.Errorf("unexpected first line: %q", lines[0])
	}
	if len(lines[4]) != 240 || !strings.HasSuffix(lines[4], "...") {
		t.Errorf("expected 240-char truncated line with '...', got len=%d: %q", len(lines[4]), lines[4])
	}
	if got := ExtractAppCrashLines("   \n\t\n"); len(got) != 0 {
		t.Errorf("expected empty slice for blank logs, got %v", got)
	}
}

func TestDiagnostics_AppCrashAndConnectionRefused127(t *testing.T) {
	ctx := context.Background()

	t.Run("unhealthy running container with nodemon crash suppresses IPv4/IPv6 hint", func(t *testing.T) {
		inspectJSON := `[{"Name":"/app-api-1","State":{"Status":"running","Running":true,"ExitCode":0,"Health":{"Status":"unhealthy","FailingStreak":3,"Log":[{"ExitCode":1,"Output":"wget: can't connect to remote host (127.0.0.1): Connection refused\n"}]}}}]`
		crashLogs := "[nodemon] starting `node server.js`\nError: Cannot find module 'express'\nTypeError: bad config\nReferenceError: x is not defined\nSyntaxError: bad token\n[nodemon] app crashed - waiting for file changes before starting...\n"

		eng := NewContextGroundedEngine(nil)
		eng.Runtime = "docker"
		eng.SetExecCommand(func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if len(args) > 0 && args[0] == "inspect" {
				return fakeDiagExec(inspectJSON, 0)(ctx, name, args...)
			}
			return fakeDiagExec(crashLogs, 0)(ctx, name, args...)
		})

		findings, err := eng.RunDiagnostics(ctx, "default", "app-api-1")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(findings) == 0 {
			t.Fatal("expected findings, got 0")
		}
		f := findings[0]
		if !strings.Contains(f.RootCause, "Application crashed inside a running container") {
			t.Errorf("unexpected rootCause: %s", f.RootCause)
		}
		if strings.Contains(f.SuggestedFix, "IPv6") || strings.Contains(f.SuggestedFix, "IPv4") {
			t.Errorf("did not expect IPv4/IPv6 hint when app crashed, got: %s", f.SuggestedFix)
		}
		crashEvidenceCount := 0
		for _, ev := range f.Evidence {
			if strings.HasPrefix(ev, "Application crash in logs: ") {
				crashEvidenceCount++
			}
		}
		if crashEvidenceCount != 3 {
			t.Errorf("expected 3 capped crash evidence lines, got %d (%v)", crashEvidenceCount, f.Evidence)
		}
	})

	t.Run("connection refused on 127.0.0.1 skips IPv4/IPv6 hint", func(t *testing.T) {
		inspectJSON := `[{"Name":"/app-api-1","State":{"Status":"running","Running":true,"ExitCode":0,"Health":{"Status":"unhealthy","FailingStreak":2,"Log":[{"ExitCode":1,"Output":"connect to 127.0.0.1:8080: Connection refused\n"}]}}}]`
		eng := NewContextGroundedEngine(nil)
		eng.Runtime = "docker"
		eng.SetExecCommand(func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if len(args) > 0 && args[0] == "inspect" {
				return fakeDiagExec(inspectJSON, 0)(ctx, name, args...)
			}
			return fakeDiagExec("listening on port 3000\n", 0)(ctx, name, args...)
		})

		findings, err := eng.RunDiagnostics(ctx, "default", "app-api-1")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(findings) == 0 {
			t.Fatal("expected finding, got 0")
		}
		f := findings[0]
		if !strings.Contains(f.SuggestedFix, "127.0.0.1") || strings.Contains(f.SuggestedFix, "IPv6") {
			t.Errorf("expected 127.0.0.1-specific fix without IPv6 hint, got: %s", f.SuggestedFix)
		}
	})

	t.Run("CrashLoopDetector matches nodemon app crashed", func(t *testing.T) {
		d := &CrashLoopDetector{}
		f, err := d.Evaluate(ctx, "default", "api", "[nodemon] app crashed - waiting for file changes")
		if err != nil || f == nil {
			t.Fatalf("expected CrashLoopDetector finding for nodemon crash, got finding=%v err=%v", f, err)
		}
	})

	t.Run("RunDiagnostics does not self-echo SYSTEM_SIGNAL events as mutations", func(t *testing.T) {
		ledger, err := opmem.NewOperationalMemoryLedger(t.TempDir())
		if err != nil {
			t.Fatalf("failed to create ledger: %v", err)
		}
		_ = ledger.RecordTelemetryEvent(&opmem.CausalEvent{
			Timestamp:   time.Now().UTC(),
			Type:        "SYSTEM_SIGNAL",
			Source:      "ContainerHealthDetector",
			Description: "Prior signal on api-1",
			Severity:    "CRITICAL",
		})

		inspectJSON := `[{"Name":"/api-1","State":{"Status":"exited","Running":false,"ExitCode":1}}]`
		eng := NewContextGroundedEngine(ledger)
		eng.Runtime = "docker"
		eng.SetExecCommand(func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if len(args) > 0 && args[0] == "inspect" {
				return fakeDiagExec(inspectJSON, 0)(ctx, name, args...)
			}
			return fakeDiagExec("exit 1\n", 0)(ctx, name, args...)
		})

		findings, err := eng.RunDiagnostics(ctx, "default", "api-1")
		if err != nil {
			t.Fatalf("RunDiagnostics failed: %v", err)
		}
		if len(findings) == 0 {
			t.Fatal("expected finding")
		}
		for _, ev := range findings[0].Evidence {
			if strings.Contains(ev, "Preceded by mutation") {
				t.Errorf("unexpected self-echoed mutation evidence: %s", ev)
			}
		}
	})
}

func TestContextGroundedEngine_KubernetesRuntime(t *testing.T) {
	ctx := context.Background()

	k8sExec := func(depOut string, depExit int, podsOut string, podsExit int, logsOut string, logsExit int) func(context.Context, string, ...string) *exec.Cmd {
		return func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if len(args) >= 2 && args[0] == "get" && args[1] == "deployment" {
				return fakeDiagExec(depOut, depExit)(ctx, name, args...)
			}
			if len(args) >= 2 && args[0] == "get" && args[1] == "pods" {
				return fakeDiagExec(podsOut, podsExit)(ctx, name, args...)
			}
			if len(args) >= 1 && args[0] == "logs" {
				return fakeDiagExec(logsOut, logsExit)(ctx, name, args...)
			}
			return fakeDiagExec("", 1)(ctx, name, args...)
		}
	}

	t.Run("missing deployment or unreachable cluster fails honestly", func(t *testing.T) {
		eng := NewContextGroundedEngine(nil)
		eng.Runtime = "kubernetes"
		eng.SetExecCommand(k8sExec(
			"Error from server (NotFound): deployments.apps \"ghost-svc\" not found\n", 1,
			"", 1,
			"", 1,
		))

		_, err := eng.RunDiagnostics(ctx, "prod", "ghost-svc")
		if err == nil {
			t.Fatal("expected error for missing deployment, got nil")
		}
		if !strings.Contains(err.Error(), "not found or unreachable") {
			t.Errorf("expected 'not found or unreachable' error, got: %v", err)
		}
	})

	t.Run("CreateContainerConfigError succeeds when kubectl logs fails and records ledger event", func(t *testing.T) {
		ledger, err := opmem.NewOperationalMemoryLedger(t.TempDir())
		if err != nil {
			t.Fatalf("failed to create ledger: %v", err)
		}
		podsJSON := `{
			"items": [{
				"metadata": {"name": "web-7f8b-abc"},
				"status": {
					"phase": "Pending",
					"conditions": [{"type": "PodScheduled", "status": "True"}],
					"containerStatuses": [{
						"name": "web",
						"ready": false,
						"state": {
							"waiting": {
								"reason": "CreateContainerConfigError",
								"message": "secret \"db-creds\" not found"
							}
						}
					}]
				}
			}]
		}`
		eng := NewContextGroundedEngine(ledger)
		eng.Runtime = "kubernetes"
		eng.SetExecCommand(k8sExec(
			"deployment.apps/web\n", 0,
			podsJSON, 0,
			"Error from server (BadRequest): container \"web\" in pod \"web-7f8b-abc\" is waiting to start: CreateContainerConfigError\n", 1,
		))

		findings, err := eng.RunDiagnostics(ctx, "staging", "web")
		if err != nil {
			t.Fatalf("expected diagnostics to succeed on CreateContainerConfigError without logs, got: %v", err)
		}
		if len(findings) != 1 || findings[0].DetectorName != "CreateContainerConfigDetector" {
			t.Fatalf("expected CreateContainerConfigDetector finding, got %+v", findings)
		}
		f := findings[0]
		if f.Severity != SeverityCritical || f.RemediationCmd == "" || f.SuggestedFix == "" {
			t.Errorf("incomplete finding fields: %+v", f)
		}
		if !strings.Contains(strings.Join(f.Evidence, "\n"), "db-creds") {
			t.Errorf("expected secret name in evidence, got: %v", f.Evidence)
		}
		events, err := ledger.QueryTimeline("web", time.Hour)
		if err != nil || len(events) == 0 {
			t.Fatalf("expected recorded ledger event for CreateContainerConfigDetector, got len=%d err=%v", len(events), err)
		}
	})

	t.Run("ImagePullBackOff returns ImagePullDetector when logs unavailable", func(t *testing.T) {
		podsJSON := `{
			"items": [{
				"metadata": {"name": "api-123"},
				"status": {
					"phase": "Pending",
					"containerStatuses": [{
						"name": "api",
						"ready": false,
						"state": {
							"waiting": {
								"reason": "ImagePullBackOff",
								"message": "Back-off pulling image \"ghcr.io/acme/api:missing\""
							}
						}
					}]
				}
			}]
		}`
		eng := NewContextGroundedEngine(nil)
		eng.Runtime = "kubernetes"
		eng.SetExecCommand(k8sExec(
			"deployment.apps/api\n", 0,
			podsJSON, 0,
			"container \"api\" is waiting to start: trying and failing to pull image\n", 1,
		))

		findings, err := eng.RunDiagnostics(ctx, "default", "api")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(findings) != 1 || findings[0].DetectorName != "ImagePullDetector" {
			t.Fatalf("expected ImagePullDetector finding, got %+v", findings)
		}
		if !strings.Contains(strings.Join(findings[0].Evidence, "\n"), "ImagePullBackOff") {
			t.Errorf("expected ImagePullBackOff in evidence, got %v", findings[0].Evidence)
		}
	})

	t.Run("OOMKilled pod status deduplicates against logs", func(t *testing.T) {
		podsJSON := `{
			"items": [{
				"metadata": {"name": "worker-999"},
				"status": {
					"phase": "Running",
					"containerStatuses": [{
						"name": "worker",
						"ready": false,
						"restartCount": 3,
						"state": {
							"waiting": {
								"reason": "CrashLoopBackOff",
								"message": "back-off 40s restarting failed container"
							}
						},
						"lastState": {
							"terminated": {
								"exitCode": 137,
								"reason": "OOMKilled"
							}
						}
					}]
				}
			}]
		}`
		eng := NewContextGroundedEngine(nil)
		eng.Runtime = "kubernetes"
		eng.SetExecCommand(k8sExec(
			"deployment.apps/worker\n", 0,
			podsJSON, 0,
			"killed with exit code 137\n", 0,
		))

		findings, err := eng.RunDiagnostics(ctx, "default", "worker")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		oomCount := 0
		for _, f := range findings {
			if f.DetectorName == "OOMKilledDetector" {
				oomCount++
			}
		}
		if oomCount != 1 {
			t.Fatalf("expected exactly 1 OOMKilledDetector finding (no duplicate from logs), got %d: %+v", oomCount, findings)
		}
	})

	t.Run("Pending pod with PodScheduled=False returns PendingPodDetector", func(t *testing.T) {
		podsJSON := `{
			"items": [{
				"metadata": {"name": "batch-001"},
				"status": {
					"phase": "Pending",
					"conditions": [{
						"type": "PodScheduled",
						"status": "False",
						"reason": "Unschedulable",
						"message": "0/3 nodes are available: 3 Insufficient cpu."
					}]
				}
			}]
		}`
		eng := NewContextGroundedEngine(nil)
		eng.Runtime = "kubernetes"
		eng.SetExecCommand(k8sExec(
			"deployment.apps/batch\n", 0,
			podsJSON, 0,
			"", 1,
		))

		findings, err := eng.RunDiagnostics(ctx, "default", "batch")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(findings) != 1 || findings[0].DetectorName != "PendingPodDetector" {
			t.Fatalf("expected PendingPodDetector finding, got %+v", findings)
		}
	})
}
