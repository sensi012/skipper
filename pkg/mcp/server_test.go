package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/sensi012/skipper/pkg/diagnostics"
	"github.com/sensi012/skipper/pkg/opmem"
	"github.com/sensi012/skipper/pkg/runtime"
)

const validSkipperYAML = `name: payments-api
team: checkout
image: ghcr.io/acme/payments:1.0.0
endpoints:
  - name: http
    port: 8080
runtime:
  replicas:
    min: 2
    max: 4
  resources:
    cpu:
      request: 100m
      limit: 500m
    memory:
      request: 128Mi
      limit: 512Mi
security:
  runAsNonRoot: true
  readOnlyRootFilesystem: true
`

func writeTempSpec(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "skipper.yaml")
	if err := os.WriteFile(p, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write temp spec: %v", err)
	}
	return p
}

func extractText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if res == nil || len(res.Content) == 0 {
		t.Fatal("expected non-empty tool result content")
	}
	tc, ok := res.Content[0].(mcp.TextContent)
	if !ok {
		t.Fatalf("expected mcp.TextContent, got %T", res.Content[0])
	}
	return tc.Text
}

func TestMCPServerCreationAndToolRegistry(t *testing.T) {
	srv := NewMCPServer()
	if srv == nil || srv.srv == nil {
		t.Fatalf("expected non-nil MCP server")
	}

	expectedTools := []string{
		"skipper_doctor",
		"skipper_init",
		"skipper_policy_check",
		"skipper_manifest",
		"skipper_diagnose",
		"skipper_rightsize",
		"skipper_rollback",
		"skipper_investigate_incident",
		"skipper_sbom",
		"skipper_drift_check",
	}

	tools := srv.srv.ListTools()
	if len(tools) != len(expectedTools) {
		t.Fatalf("expected %d registered tools, got %d", len(expectedTools), len(tools))
	}
	for _, name := range expectedTools {
		if srv.srv.GetTool(name) == nil {
			t.Errorf("expected tool %q to be registered", name)
		}
	}
}

func TestMCPHandleDoctor(t *testing.T) {
	req := mcp.CallToolRequest{}
	res, err := handleDoctor(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error from handleDoctor: %v", err)
	}
	if res.IsError {
		t.Fatalf("expected non-error doctor result")
	}
	text := extractText(t, res)
	if !strings.Contains(text, "checks:") {
		t.Fatalf("expected YAML report with checks, got:\n%s", text)
	}
}

func TestMCPHandleInit(t *testing.T) {
	req := mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name: "skipper_init",
			Arguments: map[string]interface{}{
				"name": "demo-svc",
				"port": 9090,
			},
		},
	}
	res, err := handleInit(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error from handleInit: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %s", extractText(t, res))
	}
	text := extractText(t, res)
	if !strings.Contains(text, "name: demo-svc") || !strings.Contains(text, "port: 9090") {
		t.Fatalf("expected generated spec with name and port, got:\n%s", text)
	}
}

func TestMCPHandlePolicyCheck(t *testing.T) {
	t.Run("valid spec passes policies", func(t *testing.T) {
		cfgPath := writeTempSpec(t, validSkipperYAML)
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_policy_check",
				Arguments: map[string]interface{}{"configPath": cfgPath},
			},
		}
		res, err := handlePolicyCheck(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.IsError {
			t.Fatalf("expected non-error result, got: %s", extractText(t, res))
		}
		text := strings.TrimSpace(extractText(t, res))
		if text != "[]" {
			t.Fatalf("expected no violations ([]), got: %s", text)
		}
	})

	t.Run("non-compliant spec reports violations", func(t *testing.T) {
		cfgPath := writeTempSpec(t, "name: bad-app\n")
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_policy_check",
				Arguments: map[string]interface{}{"configPath": cfgPath},
			},
		}
		res, err := handlePolicyCheck(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.IsError {
			t.Fatalf("expected non-error result with violations list")
		}
		text := extractText(t, res)
		if !strings.Contains(text, "rulename:") || !strings.Contains(text, "require-team-ownership") {
			t.Fatalf("expected policy violations in output, got:\n%s", text)
		}
	})

	t.Run("missing file returns tool error", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_policy_check",
				Arguments: map[string]interface{}{"configPath": filepath.Join(t.TempDir(), "missing.yaml")},
			},
		}
		res, err := handlePolicyCheck(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if !res.IsError || !strings.Contains(extractText(t, res), "unable to read") {
			t.Fatalf("expected unable to read error, got: %+v", res)
		}
	})

	t.Run("invalid YAML returns tool error", func(t *testing.T) {
		cfgPath := writeTempSpec(t, "name: [unclosed\n")
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_policy_check",
				Arguments: map[string]interface{}{"configPath": cfgPath},
			},
		}
		res, err := handlePolicyCheck(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if !res.IsError || !strings.Contains(extractText(t, res), "invalid YAML format") {
			t.Fatalf("expected invalid YAML error, got: %+v", res)
		}
	})
}

func TestMCPHandleManifest(t *testing.T) {
	t.Run("valid spec synthesizes manifests", func(t *testing.T) {
		cfgPath := writeTempSpec(t, validSkipperYAML)
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "skipper_manifest",
				Arguments: map[string]interface{}{
					"configPath": cfgPath,
					"namespace":  "prod",
				},
			},
		}
		res, err := handleManifest(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected tool error: %s", extractText(t, res))
		}
		text := extractText(t, res)
		if !strings.Contains(text, "kind: Deployment") || !strings.Contains(text, "namespace: prod") {
			t.Fatalf("expected Deployment in prod namespace, got:\n%s", text)
		}
	})

	t.Run("missing file returns tool error", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_manifest",
				Arguments: map[string]interface{}{"configPath": filepath.Join(t.TempDir(), "nope.yaml")},
			},
		}
		res, err := handleManifest(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected tool error for missing config")
		}
	})
}

func TestMCPHandleDiagnose(t *testing.T) {
	t.Run("detects OOMKilled", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "skipper_diagnose",
				Arguments: map[string]interface{}{
					"workload": "cart-service",
					"logs":     "Out of memory: Killed process 42 exit code 137",
				},
			},
		}
		res, err := handleDiagnose(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error from handleDiagnose: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected tool error: %s", extractText(t, res))
		}
		text := extractText(t, res)
		if !strings.Contains(strings.ToLower(text), "oom") {
			t.Fatalf("expected OOM finding, got:\n%s", text)
		}
	})

	t.Run("missing workload returns tool error", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_diagnose",
				Arguments: map[string]interface{}{"logs": "crash"},
			},
		}
		res, err := handleDiagnose(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if !res.IsError || !strings.Contains(extractText(t, res), "invalid workload parameter") {
			t.Fatalf("expected invalid workload parameter error, got: %+v", res)
		}
	})

	t.Run("live diagnosis with logs omitted detects ContainerHealthDetector", func(t *testing.T) {
		origEngine := newMCPDiagEngine
		t.Cleanup(func() { newMCPDiagEngine = origEngine })
		newMCPDiagEngine = func(ledger *opmem.OperationalMemoryLedger) *diagnostics.ContextGroundedEngine {
			eng := diagnostics.NewContextGroundedEngine(ledger)
			eng.SetExecCommand(mockMCPExecCommand)
			return eng
		}

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_diagnose",
				Arguments: map[string]interface{}{"workload": "unhealthy-api"},
			},
		}
		res, err := handleDiagnose(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected tool error: %s", extractText(t, res))
		}
		text := extractText(t, res)
		if !strings.Contains(text, "ContainerHealthDetector") {
			t.Fatalf("expected ContainerHealthDetector finding, got:\n%s", text)
		}
	})

	t.Run("live diagnosis with empty workload diagnoses Compose stack", func(t *testing.T) {
		origEngine := newMCPDiagEngine
		origRunner := newMCPComposeRunner
		t.Cleanup(func() {
			newMCPDiagEngine = origEngine
			newMCPComposeRunner = origRunner
		})
		newMCPDiagEngine = func(ledger *opmem.OperationalMemoryLedger) *diagnostics.ContextGroundedEngine {
			eng := diagnostics.NewContextGroundedEngine(ledger)
			eng.SetExecCommand(mockMCPExecCommand)
			return eng
		}
		newMCPComposeRunner = func() *runtime.ComposeRunner {
			return runtime.NewComposeRunnerWithExec(mockMCPExecCommand)
		}

		dir := t.TempDir()
		composeYAML := "services:\n  api:\n    image: nginx:1.25\n  db:\n    image: postgres:16\n"
		composePath := filepath.Join(dir, "docker-compose.yml")
		if err := os.WriteFile(composePath, []byte(composeYAML), 0644); err != nil {
			t.Fatal(err)
		}

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "skipper_diagnose",
				Arguments: map[string]interface{}{
					"workdir": dir,
				},
			},
		}
		res, err := handleDiagnose(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected tool error: %s", extractText(t, res))
		}
		text := extractText(t, res)
		if !strings.Contains(text, "ContainerHealthDetector") || !strings.Contains(text, "OOMKilledDetector") {
			t.Fatalf("expected findings for both Compose containers, got:\n%s", text)
		}
	})

	t.Run("missing container returns tool error", func(t *testing.T) {
		origEngine := newMCPDiagEngine
		t.Cleanup(func() { newMCPDiagEngine = origEngine })
		newMCPDiagEngine = func(ledger *opmem.OperationalMemoryLedger) *diagnostics.ContextGroundedEngine {
			eng := diagnostics.NewContextGroundedEngine(ledger)
			eng.SetExecCommand(mockMCPExecCommand)
			return eng
		}

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_diagnose",
				Arguments: map[string]interface{}{"workload": "missing-container"},
			},
		}
		res, err := handleDiagnose(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if !res.IsError || !strings.Contains(extractText(t, res), "not found") {
			t.Fatalf("expected container not found error, got: %+v", res)
		}
	})
}

func TestMCPHandleRightsize(t *testing.T) {
	t.Run("valid spec returns rightsizing recommendation", func(t *testing.T) {
		cfgPath := writeTempSpec(t, validSkipperYAML)
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_rightsize",
				Arguments: map[string]interface{}{"configPath": cfgPath},
			},
		}
		res, err := handleRightsize(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected tool error: %s", extractText(t, res))
		}
		text := extractText(t, res)
		if !strings.Contains(text, "payments-api") {
			t.Fatalf("expected workload name in rightsize report, got:\n%s", text)
		}
	})

	t.Run("missing file returns tool error", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_rightsize",
				Arguments: map[string]interface{}{"configPath": filepath.Join(t.TempDir(), "absent.yaml")},
			},
		}
		res, err := handleRightsize(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected tool error for missing config")
		}
	})
}

func TestMCPJSONRPCDispatch(t *testing.T) {
	srv := NewMCPServer()
	ctx := context.Background()

	t.Run("tools/list returns all 6 tools", func(t *testing.T) {
		req := json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
		resp := srv.srv.HandleMessage(ctx, req)
		raw, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		for _, toolName := range []string{"skipper_doctor", "skipper_init", "skipper_policy_check", "skipper_manifest", "skipper_diagnose", "skipper_rightsize"} {
			if !strings.Contains(string(raw), toolName) {
				t.Errorf("tools/list missing %q in %s", toolName, string(raw))
			}
		}
	})

	t.Run("tools/call dispatches skipper_diagnose", func(t *testing.T) {
		req := json.RawMessage(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"skipper_diagnose","arguments":{"workload":"api","logs":"CrashLoopBackOff Back-off restarting failed container"}}}`)
		resp := srv.srv.HandleMessage(ctx, req)
		raw, err := json.Marshal(resp)
		if err != nil {
			t.Fatalf("marshal response: %v", err)
		}
		if !strings.Contains(string(raw), "CrashLoop") && !strings.Contains(strings.ToLower(string(raw)), "crash") {
			t.Fatalf("expected crashloop diagnostic in JSON-RPC response, got: %s", string(raw))
		}
	})

	t.Run("tools/call unknown tool returns JSON-RPC error", func(t *testing.T) {
		req := json.RawMessage(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"nonexistent_tool","arguments":{}}}`)
		resp := srv.srv.HandleMessage(ctx, req)
		if _, isErr := resp.(mcp.JSONRPCError); !isErr {
			t.Fatalf("expected JSONRPCError for unknown tool, got %T: %+v", resp, resp)
		}
	})

	t.Run("malformed JSON returns parse error", func(t *testing.T) {
		req := json.RawMessage(`{invalid json`)
		resp := srv.srv.HandleMessage(ctx, req)
		rpcErr, isErr := resp.(mcp.JSONRPCError)
		if !isErr || rpcErr.Error.Code != mcp.PARSE_ERROR {
			t.Fatalf("expected PARSE_ERROR, got %T: %+v", resp, resp)
		}
	})
}

func TestMCPHandleRollback(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	t.Run("successful rollback records operational memory and returns JSON", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "skipper_rollback",
				Arguments: map[string]interface{}{
					"workload":  "checkout-api",
					"revision":  "rev-41",
					"reason":    "p95 latency spike",
					"namespace": "prod",
				},
			},
		}
		res, err := handleRollback(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected tool error: %s", extractText(t, res))
		}
		var out RollbackResult
		if err := json.Unmarshal([]byte(extractText(t, res)), &out); err != nil {
			t.Fatalf("invalid JSON response: %v", err)
		}
		if out.Workload != "checkout-api" || out.TargetRevision != "rev-41" || out.Status != "dry-run" || !out.RecordedInMem || len(out.Command) == 0 {
			t.Fatalf("unexpected rollback result: %+v", out)
		}
	})

	t.Run("defaults revision and reason when omitted", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_rollback",
				Arguments: map[string]interface{}{"workload": "orders-api"},
			},
		}
		res, err := handleRollback(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		var out RollbackResult
		if err := json.Unmarshal([]byte(extractText(t, res)), &out); err != nil {
			t.Fatalf("invalid JSON response: %v", err)
		}
		if out.TargetRevision != "previous" || out.Namespace != "default" {
			t.Fatalf("unexpected defaults: %+v", out)
		}
	})

	t.Run("missing workload returns tool error", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_rollback",
				Arguments: map[string]interface{}{"revision": "rev-1"},
			},
		}
		res, err := handleRollback(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if !res.IsError || !strings.Contains(extractText(t, res), "invalid workload parameter") {
			t.Fatalf("expected workload validation error, got: %+v", res)
		}
	})
}

func TestMCPHandleInvestigateIncident(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	// Seed an operational memory event via rollback so timeline correlation has real data
	_, _ = handleRollback(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Name:      "skipper_rollback",
			Arguments: map[string]interface{}{"workload": "billing-svc", "revision": "v1.4.2", "reason": "canary failed"},
		},
	})

	t.Run("correlates OOM logs with operational memory timeline", func(t *testing.T) {
		ledgerBefore, err := opmem.NewOperationalMemoryLedger("")
		if err != nil {
			t.Fatalf("open ledger before: %v", err)
		}
		eventsBefore, err := ledgerBefore.QueryTimeline("billing-svc", 60*60*1e9)
		if err != nil {
			t.Fatalf("query timeline before: %v", err)
		}

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "skipper_investigate_incident",
				Arguments: map[string]interface{}{
					"workload":      "billing-svc",
					"logs":          "Out of memory: Killed process 99 exit code 137",
					"namespace":     "prod",
					"windowMinutes": 30,
				},
			},
		}
		res, err := handleInvestigateIncident(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected tool error: %s", extractText(t, res))
		}
		var report IncidentReport
		if err := json.Unmarshal([]byte(extractText(t, res)), &report); err != nil {
			t.Fatalf("invalid JSON response: %v", err)
		}
		if report.Workload != "billing-svc" || report.Severity != "CRITICAL" {
			t.Fatalf("expected CRITICAL incident for billing-svc, got: %+v", report)
		}
		if len(report.Findings) == 0 || len(report.Timeline) == 0 || len(report.RemediationSteps) == 0 {
			t.Fatalf("expected non-empty findings, timeline, and remediationSteps, got: %+v", report)
		}

		ledgerAfter, err := opmem.NewOperationalMemoryLedger("")
		if err != nil {
			t.Fatalf("open ledger after: %v", err)
		}
		eventsAfter, err := ledgerAfter.QueryTimeline("billing-svc", 60*60*1e9)
		if err != nil {
			t.Fatalf("query timeline after: %v", err)
		}
		if len(eventsAfter) != len(eventsBefore) {
			t.Fatalf("expected skipper_investigate_incident to be strictly read-only (events before=%d, after=%d)", len(eventsBefore), len(eventsAfter))
		}
	})

	t.Run("healthy logs produce INFO incident report", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "skipper_investigate_incident",
				Arguments: map[string]interface{}{
					"workload": "healthy-svc",
					"logs":     "GET /healthz 200 OK",
				},
			},
		}
		res, err := handleInvestigateIncident(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		var report IncidentReport
		if err := json.Unmarshal([]byte(extractText(t, res)), &report); err != nil {
			t.Fatalf("invalid JSON response: %v", err)
		}
		if report.Severity != "INFO" || len(report.Findings) != 0 {
			t.Fatalf("expected INFO with 0 findings, got: %+v", report)
		}
	})

	t.Run("investigates live Docker container when logs are omitted", func(t *testing.T) {
		origEngine := newMCPDiagEngine
		t.Cleanup(func() { newMCPDiagEngine = origEngine })
		newMCPDiagEngine = func(ledger *opmem.OperationalMemoryLedger) *diagnostics.ContextGroundedEngine {
			eng := diagnostics.NewContextGroundedEngine(ledger)
			eng.SetExecCommand(mockMCPExecCommand)
			return eng
		}

		// Seed a rollback mutation for unhealthy-api
		_, _ = handleRollback(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_rollback",
				Arguments: map[string]interface{}{"workload": "unhealthy-api", "revision": "v2.0.1", "reason": "probe failing"},
			},
		})

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "skipper_investigate_incident",
				Arguments: map[string]interface{}{
					"workload":      "unhealthy-api",
					"runtime":       "docker",
					"windowMinutes": 30,
				},
			},
		}
		res, err := handleInvestigateIncident(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected tool error: %s", extractText(t, res))
		}
		var report IncidentReport
		if err := json.Unmarshal([]byte(extractText(t, res)), &report); err != nil {
			t.Fatalf("invalid JSON response: %v", err)
		}
		if report.Workload != "unhealthy-api" || report.Severity != "CRITICAL" {
			t.Fatalf("expected CRITICAL incident for unhealthy-api, got: %+v", report)
		}
		if len(report.Findings) == 0 || report.Findings[0].DetectorName != "ContainerHealthDetector" {
			t.Fatalf("expected ContainerHealthDetector finding, got: %+v", report.Findings)
		}
		for _, ev := range report.Timeline {
			if ev.Type == "SYSTEM_SIGNAL" {
				t.Fatalf("expected SYSTEM_SIGNAL echoes filtered from timeline, got: %+v", report.Timeline)
			}
		}
	})

	t.Run("missing workload with logs returns tool error", func(t *testing.T) {
		res, _ := handleInvestigateIncident(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Arguments: map[string]interface{}{"logs": "err"}},
		})
		if !res.IsError {
			t.Fatal("expected error for missing workload")
		}
	})
}

func TestMCPHandleSBOM(t *testing.T) {
	t.Run("generates CycloneDX SBOM for temp Go module", func(t *testing.T) {
		dir := t.TempDir()
		goMod := "module example.com/demo\n\ngo 1.25.0\n\nrequire gopkg.in/yaml.v3 v3.0.1\n"
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0644); err != nil {
			t.Fatal(err)
		}
		outFile := filepath.Join(dir, "sbom.json")

		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "skipper_sbom",
				Arguments: map[string]interface{}{
					"target":     dir,
					"format":     "cyclonedx",
					"outputPath": outFile,
				},
			},
		}
		res, err := handleSBOM(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected tool error: %s", extractText(t, res))
		}
		var out SBOMToolResult
		if err := json.Unmarshal([]byte(extractText(t, res)), &out); err != nil {
			t.Fatalf("invalid JSON response: %v", err)
		}
		if out.ComponentCount == 0 || len(out.Document) == 0 {
			t.Fatalf("expected non-empty SBOM components and document, got: %+v", out)
		}
		if _, err := os.Stat(outFile); err != nil {
			t.Fatalf("expected SBOM file written to %s: %v", outFile, err)
		}
	})

	t.Run("invalid format returns tool error", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_sbom",
				Arguments: map[string]interface{}{"format": "xml-invalid"},
			},
		}
		res, err := handleSBOM(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if !res.IsError || !strings.Contains(extractText(t, res), "invalid SBOM format") {
			t.Fatalf("expected invalid format error, got: %+v", res)
		}
	})
}

func TestMCPHandleDriftCheck(t *testing.T) {
	desired := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
spec:
  replicas: 3
  template:
    spec:
      containers:
        - name: web
          image: nginx:1.25
`
	liveDrifted := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
spec:
  replicas: 1
  template:
    spec:
      containers:
        - name: web
          image: nginx:1.24
`

	t.Run("detects drift between desired and live YAML", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name: "skipper_drift_check",
				Arguments: map[string]interface{}{
					"desiredYaml": desired,
					"liveYaml":    liveDrifted,
				},
			},
		}
		res, err := handleDriftCheck(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.IsError {
			t.Fatalf("unexpected tool error: %s", extractText(t, res))
		}
		text := extractText(t, res)
		if !strings.Contains(text, `"hasDrift": true`) {
			t.Fatalf("expected hasDrift: true, got:\n%s", text)
		}
	})

	t.Run("missing configPath for live cluster drift returns tool error", func(t *testing.T) {
		req := mcp.CallToolRequest{
			Params: mcp.CallToolParams{
				Name:      "skipper_drift_check",
				Arguments: map[string]interface{}{"configPath": filepath.Join(t.TempDir(), "missing.yaml")},
			},
		}
		res, err := handleDriftCheck(context.Background(), req)
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if !res.IsError {
			t.Fatal("expected tool error for missing configPath")
		}
	})
}

func TestMCPToolSchemasAndGuardrails(t *testing.T) {
	srv := NewMCPServer()
	tools := srv.srv.ListTools()
	if len(tools) != 10 {
		t.Fatalf("expected 10 tools, got %d", len(tools))
	}

	for name, st := range tools {
		if st.Tool.InputSchema.Type != "object" {
			t.Errorf("tool %s expected InputSchema.Type='object', got %q", name, st.Tool.InputSchema.Type)
		}
		if strings.TrimSpace(st.Tool.Description) == "" {
			t.Errorf("tool %s has empty description", name)
		}
	}

	t.Run("panic recovery returns structured tool error instead of crashing", func(t *testing.T) {
		wrapped := wrapToolHandler("test_panic", func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			panic("simulated nil dereference")
		})
		res, err := wrapped(context.Background(), mcp.CallToolRequest{})
		if err != nil {
			t.Fatalf("expected nil error on recovered panic, got %v", err)
		}
		if res == nil || !res.IsError || !strings.Contains(extractText(t, res), "internal error in test_panic") {
			t.Fatalf("expected recovered tool error, got %+v", res)
		}
	})

	t.Run("cancelled context returns structured tool error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		wrapped := wrapToolHandler("test_cancel", handleDoctor)
		res, err := wrapped(ctx, mcp.CallToolRequest{})
		if err != nil {
			t.Fatalf("unexpected protocol error: %v", err)
		}
		if res == nil || !res.IsError || !strings.Contains(extractText(t, res), "aborted") {
			t.Fatalf("expected cancelled tool error, got %+v", res)
		}
	})

	t.Run("init rejects flag injection and out-of-range port", func(t *testing.T) {
		res, _ := handleInit(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Arguments: map[string]interface{}{"name": "--malicious"}},
		})
		if !res.IsError {
			t.Error("expected error for flag-injected workload name")
		}

		res, _ = handleInit(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Arguments: map[string]interface{}{"name": "valid-app", "port": 70000}},
		})
		if !res.IsError {
			t.Error("expected error for port > 65535")
		}
	})

	t.Run("rollback rejects flag injection", func(t *testing.T) {
		res, _ := handleRollback(context.Background(), mcp.CallToolRequest{
			Params: mcp.CallToolParams{Arguments: map[string]interface{}{"workload": "--help"}},
		})
		if !res.IsError {
			t.Error("expected error for flag-injected workload in rollback")
		}
	})
}

func TestMCPBloatTruncation(t *testing.T) {
	bigText := strings.Repeat("A", MaxToolOutputBytes+4096)
	wrapped := wrapToolHandler("test_bloat", func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText(bigText), nil
	})
	res, err := wrapped(context.Background(), mcp.CallToolRequest{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := extractText(t, res)
	if len(out) != MaxToolOutputBytes {
		t.Fatalf("expected output bounded to %d bytes, got %d", MaxToolOutputBytes, len(out))
	}
	if !strings.Contains(out, "[truncated: output exceeded") {
		t.Fatalf("expected truncation notice at end of output")
	}

	// Also verify oversized logs input bounding
	hugeLogs := strings.Repeat("x", maxInputLogBytes+1024) + "\nOut of memory: Killed process 1 exit code 137"
	diagRes, err := handleDiagnose(context.Background(), mcp.CallToolRequest{
		Params: mcp.CallToolParams{
			Arguments: map[string]interface{}{
				"workload": "oom-app",
				"logs":     hugeLogs,
			},
		},
	})
	if err != nil || diagRes.IsError {
		t.Fatalf("expected huge logs diagnosis to succeed: err=%v res=%+v", err, diagRes)
	}
	if !strings.Contains(strings.ToLower(extractText(t, diagRes)), "oom") {
		t.Fatalf("expected OOM finding preserved in bounded tail logs")
	}
}

func TestMCPStdioFramingAndEOF(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	cfgPath := writeTempSpec(t, validSkipperYAML)
	cfgJSON, _ := json.Marshal(cfgPath)

	requests := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"qa-test","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
		fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"skipper_policy_check","arguments":{"configPath":%s}}}`, string(cfgJSON)),
		fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"skipper_manifest","arguments":{"configPath":%s,"namespace":"prod"}}}`, string(cfgJSON)),
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"skipper_diagnose","arguments":{"workload":"api","logs":"Out of memory: Killed process 9 exit code 137"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"skipper_rollback","arguments":{"workload":"api","dryRun":true}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"skipper_investigate_incident","arguments":{"workload":"api","logs":"CrashLoopBackOff"}}}`,
	}

	stdin := strings.NewReader(strings.Join(requests, "\n") + "\n")
	var stdout, stderr bytes.Buffer

	srv := NewMCPServer()
	if err := srv.ServeIO(context.Background(), stdin, &stdout, &stderr); err != nil {
		t.Fatalf("ServeIO returned unexpected error on EOF: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 7 { // 7 request IDs (notification produces no response)
		t.Fatalf("expected 7 JSON-RPC response lines on stdout, got %d:\n%s", len(lines), stdout.String())
	}

	for i, line := range lines {
		var envelope map[string]interface{}
		if err := json.Unmarshal([]byte(line), &envelope); err != nil {
			t.Fatalf("stdout line %d is not valid JSON-RPC (stdout pollution detected!): %v\nLine: %s", i+1, err, line)
		}
		if envelope["jsonrpc"] != "2.0" {
			t.Errorf("stdout line %d missing jsonrpc=2.0: %s", i+1, line)
		}
	}
}

func TestMCPConcurrentToolCalls(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	cfgPath := writeTempSpec(t, validSkipperYAML)
	cfgJSON, _ := json.Marshal(cfgPath)

	srv := NewMCPServer()
	ctx := context.Background()

	const workers = 60
	var wg sync.WaitGroup
	errCh := make(chan error, workers)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			var payload string
			switch id % 6 {
			case 0:
				payload = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"skipper_policy_check","arguments":{"configPath":%s}}}`, id, string(cfgJSON))
			case 1:
				payload = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"skipper_manifest","arguments":{"configPath":%s,"namespace":"prod"}}}`, id, string(cfgJSON))
			case 2:
				payload = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"skipper_diagnose","arguments":{"workload":"svc-%d","logs":"CrashLoopBackOff"}}}`, id, id)
			case 3:
				payload = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"skipper_rollback","arguments":{"workload":"svc-%d","dryRun":true}}}`, id, id%5)
			case 4:
				payload = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"skipper_investigate_incident","arguments":{"workload":"svc-%d","logs":"Out of memory: Killed process"}}}`, id, id%5)
			case 5:
				payload = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"skipper_rightsize","arguments":{"configPath":%s}}}`, id, string(cfgJSON))
			}

			resp := srv.srv.HandleMessage(ctx, json.RawMessage(payload))
			raw, err := json.Marshal(resp)
			if err != nil {
				errCh <- fmt.Errorf("worker %d marshal failed: %w", id, err)
				return
			}
			if strings.Contains(string(raw), `"isError":true`) {
				errCh <- fmt.Errorf("worker %d got unexpected tool error: %s", id, string(raw))
			}
		}(i)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Error(err)
	}
}

func TestEmbeddedSkillParity(t *testing.T) {
	diskBytes, err := os.ReadFile(filepath.Join("..", "..", "docs", "skills", "skipper", "SKILL.md"))
	if err != nil {
		t.Fatalf("failed to read docs/skills/skipper/SKILL.md: %v", err)
	}
	if EmbeddedSkillMarkdown == "" {
		t.Fatal("EmbeddedSkillMarkdown must not be empty")
	}
	if EmbeddedSkillMarkdown != string(diskBytes) {
		t.Fatalf("EmbeddedSkillMarkdown does not match docs/skills/skipper/SKILL.md byte-for-byte")
	}
}

func TestMCPToolAnnotationsCompleteAndExplicit(t *testing.T) {
	type expectedHints struct {
		readOnly    bool
		destructive bool
		idempotent  bool
		openWorld   bool
	}
	expected := map[string]expectedHints{
		"skipper_doctor":               {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"skipper_init":                 {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"skipper_policy_check":         {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"skipper_manifest":             {readOnly: true, destructive: false, idempotent: true, openWorld: false},
		"skipper_diagnose":             {readOnly: true, destructive: false, idempotent: true, openWorld: true},
		"skipper_rightsize":            {readOnly: true, destructive: false, idempotent: true, openWorld: true},
		"skipper_rollback":             {readOnly: false, destructive: true, idempotent: false, openWorld: true},
		"skipper_investigate_incident": {readOnly: true, destructive: false, idempotent: true, openWorld: true},
		"skipper_sbom":                 {readOnly: false, destructive: false, idempotent: true, openWorld: true},
		"skipper_drift_check":          {readOnly: true, destructive: false, idempotent: true, openWorld: true},
	}

	requests := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"annot-test","version":"1.0"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`,
	}
	stdin := strings.NewReader(strings.Join(requests, "\n") + "\n")
	var stdout, stderr bytes.Buffer

	srv := NewMCPServerWithVersion("0.1.1-test")
	if err := srv.ServeIO(context.Background(), stdin, &stdout, &stderr); err != nil {
		t.Fatalf("ServeIO failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 JSON-RPC responses, got %d:\n%s", len(lines), stdout.String())
	}

	var listResp struct {
		Result struct {
			Tools []struct {
				Name        string                 `json:"name"`
				Annotations map[string]interface{} `json:"annotations"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &listResp); err != nil {
		t.Fatalf("failed to unmarshal tools/list response: %v", err)
	}
	if len(listResp.Result.Tools) != len(expected) {
		t.Fatalf("expected %d tools, got %d", len(expected), len(listResp.Result.Tools))
	}

	seen := make(map[string]bool, len(expected))
	for _, tool := range listResp.Result.Tools {
		seen[tool.Name] = true
		exp, ok := expected[tool.Name]
		if !ok {
			t.Errorf("unexpected tool in tools/list: %q", tool.Name)
			continue
		}
		if tool.Annotations == nil {
			t.Errorf("tool %q missing annotations object", tool.Name)
			continue
		}
		title, ok := tool.Annotations["title"].(string)
		if !ok || strings.TrimSpace(title) == "" {
			t.Errorf("tool %q missing non-empty annotations.title: %#v", tool.Name, tool.Annotations["title"])
		}

		assertBoolHint := func(key string, want bool) {
			raw, exists := tool.Annotations[key]
			if !exists {
				t.Errorf("tool %q missing explicit annotations.%s", tool.Name, key)
				return
			}
			got, isBool := raw.(bool)
			if !isBool {
				t.Errorf("tool %q annotations.%s is %T, want bool", tool.Name, key, raw)
				return
			}
			if got != want {
				t.Errorf("tool %q annotations.%s = %v, want %v", tool.Name, key, got, want)
			}
		}

		assertBoolHint("readOnlyHint", exp.readOnly)
		assertBoolHint("destructiveHint", exp.destructive)
		assertBoolHint("idempotentHint", exp.idempotent)
		assertBoolHint("openWorldHint", exp.openWorld)
	}
	for name := range expected {
		if !seen[name] {
			t.Errorf("expected tool %q missing from tools/list", name)
		}
	}
}

func mockMCPExecCommand(ctx context.Context, name string, arg ...string) *exec.Cmd {
	cs := []string{"-test.run=TestMCPHelperProcess", "--", name}
	cs = append(cs, arg...)
	cmd := exec.CommandContext(ctx, os.Args[0], cs...)
	cmd.Env = append(os.Environ(), "GO_WANT_MCP_HELPER=1")
	return cmd
}

func TestMCPHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_MCP_HELPER") != "1" {
		return
	}
	args := os.Args
	sep := -1
	for i, a := range args {
		if a == "--" {
			sep = i
			break
		}
	}
	if sep == -1 || sep+1 >= len(args) {
		os.Exit(2)
	}
	cmdArgs := args[sep+1:] // [binary, subcommand...]
	if len(cmdArgs) < 2 || cmdArgs[0] != "docker" {
		os.Exit(2)
	}

	// Handle `docker compose ... ps -a --format json`
	if cmdArgs[1] == "compose" {
		for _, a := range cmdArgs {
			if a == "ps" {
				fmt.Fprintln(os.Stdout, `{"Name":"demo-api-1","Service":"api","Image":"nginx:1.25","State":"running","Health":"unhealthy"}`)
				fmt.Fprintln(os.Stdout, `{"Name":"demo-db-1","Service":"db","Image":"postgres:16","State":"exited","Health":""}`)
				os.Exit(0)
			}
		}
		os.Exit(0)
	}

	// Handle `docker inspect <container>`
	if cmdArgs[1] == "inspect" && len(cmdArgs) >= 3 {
		target := cmdArgs[2]
		switch target {
		case "missing-container":
			fmt.Fprintf(os.Stderr, "Error: No such container: %s\n", target)
			os.Exit(1)
		case "unhealthy-api", "demo-api-1":
			fmt.Fprintf(os.Stdout, `[{"Name":"/%s","State":{"Status":"running","Running":true,"ExitCode":0,"Health":{"Status":"unhealthy","FailingStreak":3,"Log":[{"ExitCode":1,"Output":"wget: can't connect to remote host: Connection refused"}]}}}]`, target)
			os.Exit(0)
		case "demo-db-1":
			fmt.Fprintf(os.Stdout, `[{"Name":"/%s","State":{"Status":"exited","Running":false,"OOMKilled":true,"ExitCode":137}}]`, target)
			os.Exit(0)
		}
	}

	// Handle `docker logs ...`
	if cmdArgs[1] == "logs" {
		os.Exit(0)
	}

	os.Exit(1)
}
