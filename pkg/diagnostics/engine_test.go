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
