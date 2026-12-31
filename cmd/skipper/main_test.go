package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sensi012/skipper/pkg/build"
	"github.com/sensi012/skipper/pkg/config"
	"github.com/sensi012/skipper/pkg/diagnostics"
	"github.com/sensi012/skipper/pkg/doctor"
	"github.com/sensi012/skipper/pkg/governance"
	"github.com/sensi012/skipper/pkg/local"
	"github.com/sensi012/skipper/pkg/opmem"
	"github.com/sensi012/skipper/pkg/runtime"
)

func resetGlobals(t *testing.T) {
	t.Helper()
	origRuntime := targetRuntime
	origNamespace := namespace
	origConfig := appConfigFile
	origFormat := outputFormat
	targetRuntime = "docker"
	namespace = "default"
	appConfigFile = ""
	outputFormat = "text"
	t.Cleanup(func() {
		targetRuntime = origRuntime
		namespace = origNamespace
		appConfigFile = origConfig
		outputFormat = origFormat
	})
}

func chdirTemp(t *testing.T) string {
	t.Helper()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatalf("failed to get cwd: %v", err)
	}
	tmpDir := t.TempDir()
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatalf("failed to chdir to %s: %v", tmpDir, err)
	}
	t.Cleanup(func() {
		_ = os.Chdir(origDir)
	})
	return tmpDir
}

func executeCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := newRootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

const sampleCompliantSpec = `version: v1alpha1
name: demo-service
team: platform
environment: production
type: service
image: ghcr.io/acme/demo-service:1.2.3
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
      limit: 256Mi
endpoints:
  - name: http
    port: 8080
    protocol: TCP
    public: true
health:
  readiness:
    path: /ready
    port: 8080
  liveness:
    path: /healthz
    port: 8080
security:
  runAsNonRoot: true
  readOnlyRootFilesystem: true
`

const sampleNonCompliantSpec = `version: v1alpha1
name: risky-app
environment: production
type: service
image: nginx:latest
endpoints:
  - name: http
    port: 80
`

func TestRootCmdFlagsAndSilence(t *testing.T) {
	resetGlobals(t)

	root := newRootCmd()
	if !root.SilenceUsage {
		t.Error("expected rootCmd.SilenceUsage to be true")
	}
	if !root.SilenceErrors {
		t.Error("expected rootCmd.SilenceErrors to be true")
	}

	// --version
	out, _, err := executeCLI(t, "--version")
	if err != nil {
		t.Fatalf("--version returned error: %v", err)
	}
	if !strings.Contains(out, version) {
		t.Errorf("expected version output to contain %q, got %q", version, out)
	}

	// --help
	out, _, err = executeCLI(t, "--help")
	if err != nil {
		t.Fatalf("--help returned error: %v", err)
	}
	for _, want := range []string{"--runtime", "--namespace", "--config", "--format", "doctor", "explain", "manifest", "policy-check", "secret", "import"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected --help output to contain %q", want)
		}
	}

	// Persistent flag parsing
	resetGlobals(t)
	_, _, err = executeCLI(t, "--runtime", "kubernetes", "--namespace", "staging", "--config", "custom.yaml", "--format", "json", "explain")
	if err != nil {
		t.Fatalf("persistent flags with explain failed: %v", err)
	}
	if targetRuntime != "kubernetes" {
		t.Errorf("expected targetRuntime=kubernetes, got %q", targetRuntime)
	}
	if namespace != "staging" {
		t.Errorf("expected namespace=staging, got %q", namespace)
	}
	if appConfigFile != "custom.yaml" {
		t.Errorf("expected appConfigFile=custom.yaml, got %q", appConfigFile)
	}
	if outputFormat != "json" {
		t.Errorf("expected outputFormat=json, got %q", outputFormat)
	}

	// Runtime error does not dump usage or duplicate Error: via cobra
	resetGlobals(t)
	chdirTemp(t)
	stdout, stderr, err := executeCLI(t, "manifest")
	if err == nil {
		t.Fatal("expected error when skipper.yaml is missing")
	}
	if strings.Contains(stdout, "Usage:") || strings.Contains(stderr, "Usage:") {
		t.Errorf("expected SilenceUsage to suppress usage on runtime error, got stdout=%q stderr=%q", stdout, stderr)
	}
	if strings.Contains(stderr, "Error:") {
		t.Errorf("expected SilenceErrors to suppress Cobra Error: output, got stderr=%q", stderr)
	}
}

func TestShortFlagShadowingFixes(t *testing.T) {
	resetGlobals(t)

	root := newRootCmd()

	// Verify port-forward does NOT define a local -n / --namespace flag
	pfCmd, _, err := root.Find([]string{"port-forward"})
	if err != nil {
		t.Fatalf("failed to find port-forward command: %v", err)
	}
	if pfCmd.LocalFlags().Lookup("namespace") != nil {
		t.Error("expected port-forward not to declare a duplicate local --namespace flag")
	}
	if pfCmd.LocalFlags().ShorthandLookup("n") != nil {
		t.Error("expected port-forward not to declare a duplicate local -n shorthand")
	}

	// Verify init --name has no -n shorthand collision with global -n/--namespace
	initCmd, _, err := root.Find([]string{"init"})
	if err != nil {
		t.Fatalf("failed to find init command: %v", err)
	}
	nameFlag := initCmd.LocalFlags().Lookup("name")
	if nameFlag == nil {
		t.Fatal("expected init command to have --name flag")
	}
	if nameFlag.Shorthand != "" {
		t.Errorf("expected init --name flag to have no shorthand, got %q", nameFlag.Shorthand)
	}
	if initCmd.LocalFlags().ShorthandLookup("n") != nil {
		t.Error("expected init command not to shadow global -n shorthand")
	}

	// Both help outputs should render cleanly
	out, _, err := executeCLI(t, "init", "--help")
	if err != nil {
		t.Fatalf("init --help failed: %v", err)
	}
	if strings.Contains(out, "-n, --name ") {
		t.Errorf("init --help still shows -n, --name collision: %s", out)
	}
	if !strings.Contains(out, "--name string") {
		t.Errorf("expected init --help to show --name string flag: %s", out)
	}

	out, _, err = executeCLI(t, "port-forward", "--help")
	if err != nil {
		t.Fatalf("port-forward --help failed: %v", err)
	}
	if !strings.Contains(out, "-n, --namespace") {
		t.Errorf("expected port-forward --help to inherit global -n, --namespace flag")
	}

	out, _, err = executeCLI(t, "logs", "--help")
	if err != nil {
		t.Fatalf("logs --help failed (must not panic on -f shorthand collision): %v", err)
	}
	if !strings.Contains(out, "--follow") {
		t.Errorf("expected logs --help to show --follow flag")
	}
}

func TestLoadSpec(t *testing.T) {
	t.Run("explicit config path", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		customPath := filepath.Join(dir, "custom-spec.yaml")
		if err := os.WriteFile(customPath, []byte(sampleCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}
		appConfigFile = customPath

		spec, err := loadSpec()
		if err != nil {
			t.Fatalf("loadSpec failed: %v", err)
		}
		if spec.Name != "demo-service" {
			t.Errorf("expected spec.Name=demo-service, got %q", spec.Name)
		}
	})

	t.Run("auto-discovers skipper.yaml", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}

		spec, err := loadSpec()
		if err != nil {
			t.Fatalf("loadSpec failed: %v", err)
		}
		if spec.Name != "demo-service" {
			t.Errorf("expected spec.Name=demo-service, got %q", spec.Name)
		}
	})

	t.Run("falls back to app.yaml", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(sampleNonCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}

		spec, err := loadSpec()
		if err != nil {
			t.Fatalf("loadSpec failed: %v", err)
		}
		if spec.Name != "risky-app" {
			t.Errorf("expected spec.Name=risky-app, got %q", spec.Name)
		}
	})

	t.Run("prefers skipper.yaml over app.yaml", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(sampleNonCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}

		spec, err := loadSpec()
		if err != nil {
			t.Fatalf("loadSpec failed: %v", err)
		}
		if spec.Name != "demo-service" {
			t.Errorf("expected skipper.yaml to win (demo-service), got %q", spec.Name)
		}
	})

	t.Run("missing file returns error", func(t *testing.T) {
		resetGlobals(t)
		chdirTemp(t)

		_, err := loadSpec()
		if err == nil {
			t.Fatal("expected error when no config file exists")
		}
		if !strings.Contains(err.Error(), "unable to read") {
			t.Errorf("unexpected error message: %v", err)
		}
	})

	t.Run("invalid YAML returns error", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte("name: [unclosed\n\tinvalid: :"), 0644); err != nil {
			t.Fatal(err)
		}

		_, err := loadSpec()
		if err == nil {
			t.Fatal("expected error for invalid YAML")
		}
		if !strings.Contains(err.Error(), "invalid") {
			t.Errorf("unexpected error message: %v", err)
		}
	})
}

func TestGetRuntimeAdapter(t *testing.T) {
	resetGlobals(t)

	targetRuntime = "docker"
	adapter := getRuntimeAdapter()
	if adapter.Name() != "docker" {
		t.Errorf("expected docker adapter, got %q", adapter.Name())
	}

	targetRuntime = "kubernetes"
	namespace = "prod"
	adapter = getRuntimeAdapter()
	if adapter.Name() != "kubernetes" {
		t.Errorf("expected kubernetes adapter, got %q", adapter.Name())
	}

	targetRuntime = ""
	adapter = getRuntimeAdapter()
	if adapter.Name() != "docker" {
		t.Errorf("expected default docker adapter, got %q", adapter.Name())
	}
}

func TestRenderDoctorReport(t *testing.T) {
	passingReport := &doctor.DoctorReport{
		Timestamp: time.Now(),
		Passed:    true,
		Checks: []doctor.DiagnosticCheck{
			{Name: "Docker Daemon", Status: doctor.StatusPass, Message: "Running"},
			{Name: "Kind CLI", Status: doctor.StatusWarn, Message: "Optional", Remediation: "Install kind"},
		},
	}

	failingReport := &doctor.DoctorReport{
		Timestamp: time.Now(),
		Passed:    false,
		Checks: []doctor.DiagnosticCheck{
			{Name: "Docker Daemon", Status: doctor.StatusFail, Message: "Not running", Remediation: "Start Docker Desktop"},
			{Name: "Port 8080", Status: doctor.StatusWarn, Message: "In use"},
		},
	}

	t.Run("text mode passed", func(t *testing.T) {
		var buf bytes.Buffer
		err := renderDoctorReport(&buf, passingReport, "text")
		if err != nil {
			t.Fatalf("expected nil error for passing report, got %v", err)
		}
		out := buf.String()
		if !strings.Contains(out, "[✓]") || !strings.Contains(out, "[!]") || !strings.Contains(out, "All critical prerequisites satisfied!") {
			t.Errorf("unexpected text output: %s", out)
		}
	})

	t.Run("text mode failed", func(t *testing.T) {
		var buf bytes.Buffer
		err := renderDoctorReport(&buf, failingReport, "text")
		if err == nil {
			t.Fatal("expected non-nil error for failing report in text mode")
		}
		out := buf.String()
		if !strings.Contains(out, "[✗]") || !strings.Contains(out, "-> Fix: Start Docker Desktop") {
			t.Errorf("unexpected text output: %s", out)
		}
	})

	t.Run("json mode passed", func(t *testing.T) {
		var buf bytes.Buffer
		err := renderDoctorReport(&buf, passingReport, "json")
		if err != nil {
			t.Fatalf("expected nil error for passing report in json mode, got %v", err)
		}
		var decoded doctor.DoctorReport
		if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
			t.Fatalf("stdout is not valid JSON: %v\noutput: %s", err, buf.String())
		}
		if !decoded.Passed || len(decoded.Checks) != 2 {
			t.Errorf("unexpected decoded report: %+v", decoded)
		}
	})

	t.Run("json mode failed returns error without corrupting JSON stdout", func(t *testing.T) {
		var buf bytes.Buffer
		err := renderDoctorReport(&buf, failingReport, "json")
		if err == nil {
			t.Fatal("expected non-nil error for failing report in json mode")
		}
		var decoded doctor.DoctorReport
		if jsonErr := json.Unmarshal(buf.Bytes(), &decoded); jsonErr != nil {
			t.Fatalf("JSON stdout was corrupted on failure: %v\noutput: %s", jsonErr, buf.String())
		}
		if decoded.Passed {
			t.Error("expected decoded report.Passed to be false")
		}
	})
}

func TestDoctorCmdExecution(t *testing.T) {
	resetGlobals(t)
	origRunDoctor := runDoctor
	t.Cleanup(func() { runDoctor = origRunDoctor })

	runDoctor = func(ctx context.Context) *doctor.DoctorReport {
		return &doctor.DoctorReport{
			Timestamp: time.Now(),
			Passed:    true,
			Checks: []doctor.DiagnosticCheck{
				{Name: "Docker Engine Daemon", Status: doctor.StatusPass, Message: "Running"},
			},
		}
	}

	out, _, err := executeCLI(t, "doctor", "--format", "json")
	if err != nil {
		t.Fatalf("doctor --format json returned unexpected error: %v", err)
	}
	var decoded doctor.DoctorReport
	if jsonErr := json.Unmarshal([]byte(out), &decoded); jsonErr != nil {
		t.Fatalf("doctor --format json produced invalid JSON: %v\noutput: %s", jsonErr, out)
	}
	if !decoded.Passed {
		t.Error("expected decoded.Passed == true")
	}

	resetGlobals(t)
	textOut, _, textErr := executeCLI(t, "doctor")
	if textErr != nil {
		t.Fatalf("doctor text mode returned unexpected error: %v", textErr)
	}
	if !strings.Contains(textOut, "Running Skipper environment health audit") {
		t.Errorf("unexpected doctor text output: %s", textOut)
	}
}

func TestExplainCmd(t *testing.T) {
	expectedCommands := []string{
		"skipper sbom",
		"skipper sign",
		"skipper debug <workload> --ephemeral",
		"skipper observe",
		"skipper gitops export",
		"skipper context",
		"skipper secret sync",
	}
	expectedMCPTools := []string{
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

	t.Run("default markdown output", func(t *testing.T) {
		resetGlobals(t)
		out, _, err := executeCLI(t, "explain")
		if err != nil {
			t.Fatalf("explain failed: %v", err)
		}
		if !strings.Contains(out, "# Skipper AI Agent Operational Specification") {
			t.Errorf("expected markdown header, got: %s", out)
		}
		for _, want := range expectedCommands {
			if !strings.Contains(out, want) {
				t.Errorf("markdown explain missing command %q", want)
			}
		}
		for _, tool := range expectedMCPTools {
			if !strings.Contains(out, tool) {
				t.Errorf("markdown explain missing MCP tool %q", tool)
			}
		}
	})

	t.Run("json output is valid structured JSON", func(t *testing.T) {
		resetGlobals(t)
		out, _, err := executeCLI(t, "explain", "--format", "json")
		if err != nil {
			t.Fatalf("explain --format json failed: %v", err)
		}
		var parsed explainSpec
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("explain --format json returned invalid JSON: %v\noutput: %s", err, out)
		}
		if parsed.Title == "" || len(parsed.Playbook) < 14 || len(parsed.RemediationLoop) == 0 {
			t.Errorf("expected populated explainSpec, got: %+v", parsed)
		}
		if len(parsed.MCPTools) != 10 {
			t.Errorf("expected 10 MCP tools in explainSpec, got %d: %v", len(parsed.MCPTools), parsed.MCPTools)
		}
		for _, want := range expectedCommands {
			if !strings.Contains(out, want) {
				t.Errorf("JSON explain missing command %q", want)
			}
		}
		for _, tool := range expectedMCPTools {
			if !strings.Contains(out, tool) {
				t.Errorf("JSON explain missing MCP tool %q", tool)
			}
		}
	})

	t.Run("schema works from temp directory via go:embed", func(t *testing.T) {
		resetGlobals(t)
		chdirTemp(t)

		out, _, err := executeCLI(t, "explain", "--schema")
		if err != nil {
			t.Fatalf("explain --schema failed outside repo root: %v", err)
		}
		var schemaMap map[string]interface{}
		if err := json.Unmarshal([]byte(out), &schemaMap); err != nil {
			t.Fatalf("explain --schema returned invalid JSON: %v", err)
		}
		if schemaMap["title"] != "SkipperIntentSpecification" {
			t.Errorf("unexpected schema title: %v", schemaMap["title"])
		}
	})
}

func TestSecretCmd(t *testing.T) {
	resetGlobals(t)
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	// Invalid format
	_, _, err := executeCLI(t, "secret", "set", "INVALID_NO_EQUALS")
	if err == nil || !strings.Contains(err.Error(), "expected format KEY=VALUE") {
		t.Fatalf("expected KEY=VALUE format error, got: %v", err)
	}

	// Set secret
	out, _, err := executeCLI(t, "secret", "set", "DB_PASS=s3cr3t=val")
	if err != nil {
		t.Fatalf("secret set failed: %v", err)
	}
	if !strings.Contains(out, "DB_PASS") {
		t.Errorf("unexpected secret set output: %s", out)
	}

	// Get secret
	out, _, err = executeCLI(t, "secret", "get", "DB_PASS")
	if err != nil {
		t.Fatalf("secret get failed: %v", err)
	}
	if strings.TrimSpace(out) != "DB_PASS=s3cr3t=val" {
		t.Errorf("expected DB_PASS=s3cr3t=val, got %q", out)
	}

	// Get missing secret
	_, _, err = executeCLI(t, "secret", "get", "DOES_NOT_EXIST")
	if err == nil {
		t.Fatal("expected error for missing secret")
	}

	// Export Kubernetes Secret manifest with custom namespace
	out, _, err = executeCLI(t, "secret", "export", "-n", "my-ns")
	if err != nil {
		t.Fatalf("secret export failed: %v", err)
	}
	if !strings.Contains(out, "kind: Secret") || !strings.Contains(out, "namespace: my-ns") {
		t.Errorf("unexpected secret export manifest:\n%s", out)
	}
}

func TestManifestCmd(t *testing.T) {
	resetGlobals(t)
	dir := chdirTemp(t)
	if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644); err != nil {
		t.Fatal(err)
	}

	// Stdout mode
	out, _, err := executeCLI(t, "manifest")
	if err != nil {
		t.Fatalf("manifest failed: %v", err)
	}
	if !strings.Contains(out, "kind: Deployment") || !strings.Contains(out, "name: demo-service") {
		t.Errorf("unexpected manifest output:\n%s", out)
	}

	// Output to file
	outFile := filepath.Join(dir, "out.yaml")
	out, _, err = executeCLI(t, "manifest", "-o", outFile)
	if err != nil {
		t.Fatalf("manifest -o failed: %v", err)
	}
	if !strings.Contains(out, outFile) {
		t.Errorf("expected confirmation mentioning %s, got %s", outFile, out)
	}
	written, err := os.ReadFile(outFile)
	if err != nil {
		t.Fatalf("failed to read generated manifest file: %v", err)
	}
	if !strings.Contains(string(written), "kind: Deployment") {
		t.Errorf("written manifest missing Deployment:\n%s", string(written))
	}
}

func TestPolicyCheckCmd(t *testing.T) {
	t.Run("compliant text and json", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}

		out, _, err := executeCLI(t, "policy-check")
		if err != nil {
			t.Fatalf("policy-check failed: %v", err)
		}
		if !strings.Contains(out, "POLICY AUDIT PASSED") {
			t.Errorf("expected POLICY AUDIT PASSED, got:\n%s", out)
		}

		resetGlobals(t)
		out, _, err = executeCLI(t, "policy-check", "--format", "json")
		if err != nil {
			t.Fatalf("policy-check --format json failed: %v", err)
		}
		var violations []governance.PolicyViolation
		if err := json.Unmarshal([]byte(out), &violations); err != nil {
			t.Fatalf("invalid JSON output: %v\noutput: %s", err, out)
		}
		if len(violations) != 0 {
			t.Errorf("expected 0 violations, got %d", len(violations))
		}
	})

	t.Run("non-compliant text and json", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleNonCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}

		out, _, err := executeCLI(t, "policy-check")
		if err != nil {
			t.Fatalf("policy-check failed: %v", err)
		}
		if !strings.Contains(out, "POLICY AUDIT FINDINGS") {
			t.Errorf("expected POLICY AUDIT FINDINGS, got:\n%s", out)
		}

		resetGlobals(t)
		out, _, err = executeCLI(t, "policy-check", "--format", "json")
		if err != nil {
			t.Fatalf("policy-check --format json failed: %v", err)
		}
		var violations []governance.PolicyViolation
		if err := json.Unmarshal([]byte(out), &violations); err != nil {
			t.Fatalf("invalid JSON output: %v\noutput: %s", err, out)
		}
		if len(violations) == 0 {
			t.Error("expected at least 1 policy violation for non-compliant spec")
		}
	})
}

func TestImportComposeCmd(t *testing.T) {
	t.Run("rejects more than 1 arg", func(t *testing.T) {
		resetGlobals(t)
		chdirTemp(t)
		_, _, err := executeCLI(t, "import", "compose", "a.yaml", "b.yaml")
		if err == nil {
			t.Fatal("expected error when passing 2 args to import compose")
		}
	})

	t.Run("errors when compose file missing", func(t *testing.T) {
		resetGlobals(t)
		chdirTemp(t)
		_, _, err := executeCLI(t, "import", "compose")
		if err == nil || !strings.Contains(err.Error(), "unable to read compose file") {
			t.Fatalf("expected unable to read compose file error, got: %v", err)
		}
	})

	t.Run("transpiles explicit compose file", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		composeContent := `services:
  web:
    image: nginx:1.25
    ports:
      - "8080:80"
`
		composePath := filepath.Join(dir, "my-compose.yaml")
		if err := os.WriteFile(composePath, []byte(composeContent), 0644); err != nil {
			t.Fatal(err)
		}

		out, _, err := executeCLI(t, "import", "compose", composePath)
		if err != nil {
			t.Fatalf("import compose failed: %v", err)
		}
		if !strings.Contains(out, "Successfully transpiled") {
			t.Errorf("unexpected output: %s", out)
		}
		if _, err := os.Stat(filepath.Join(dir, "skipper.yaml")); err != nil {
			t.Fatalf("expected skipper.yaml to be generated: %v", err)
		}
	})

	t.Run("falls back to compose.yaml", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		composeContent := `services:
  api:
    image: golang:1.22
    ports:
      - "3000:3000"
`
		if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte(composeContent), 0644); err != nil {
			t.Fatal(err)
		}

		out, _, err := executeCLI(t, "import", "compose")
		if err != nil {
			t.Fatalf("import compose fallback failed: %v", err)
		}
		if !strings.Contains(out, "compose.yaml") {
			t.Errorf("expected output to mention compose.yaml, got: %s", out)
		}
	})

	t.Run("finds docker-compose.yml, supports --service, and prints multi-service note", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		composeContent := `services:
  db:
    image: postgres:16
  backend:
    build: ./backend
    ports:
      - "8080:8080"
  frontend:
    build: ./frontend
    ports:
      - "3000:80"
`
		if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(composeContent), 0644); err != nil {
			t.Fatal(err)
		}

		out, _, err := executeCLI(t, "import", "compose")
		if err != nil {
			t.Fatalf("import compose failed: %v", err)
		}
		if !strings.Contains(out, "docker-compose.yml") || !strings.Contains(out, "Service: backend") {
			t.Errorf("expected docker-compose.yml and deterministic buildable service backend, got:\n%s", out)
		}
		if !strings.Contains(out, "Compose file has 3 services") || !strings.Contains(out, "--service") {
			t.Errorf("expected multi-service note in output, got:\n%s", out)
		}

		// Explicit --service picks frontend
		out, _, err = executeCLI(t, "import", "compose", "--service", "frontend")
		if err != nil {
			t.Fatalf("import compose --service frontend failed: %v", err)
		}
		if !strings.Contains(out, "Service: frontend") {
			t.Errorf("expected Service: frontend, got:\n%s", out)
		}
		if strings.Contains(out, "Compose file has") {
			t.Errorf("did not expect multi-service note when --service is explicitly set, got:\n%s", out)
		}
	})
}

func TestSBOMCmd(t *testing.T) {
	resetGlobals(t)
	dir := chdirTemp(t)
	goMod := "module example.com/demo\n\ngo 1.25.0\n\nrequire gopkg.in/yaml.v3 v3.0.1\n"
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0644); err != nil {
		t.Fatal(err)
	}

	// Default CycloneDX to stdout
	out, _, err := executeCLI(t, "sbom", "--target", dir, "--sbom-format", "cyclonedx")
	if err != nil {
		t.Fatalf("sbom cyclonedx failed: %v", err)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("sbom stdout is not valid JSON: %v\n%s", err, out)
	}

	// SPDX + --format json + --output
	resetGlobals(t)
	outFile := filepath.Join(dir, "spdx.json")
	out, _, err = executeCLI(t, "sbom", "--target", dir, "--sbom-format", "spdx", "--output", outFile, "--format", "json")
	if err != nil {
		t.Fatalf("sbom spdx json failed: %v", err)
	}
	if !strings.Contains(out, `"spdx-json"`) {
		t.Errorf("expected spdx-json in output: %s", out)
	}
	if _, err := os.Stat(outFile); err != nil {
		t.Fatalf("expected SBOM written to %s: %v", outFile, err)
	}

	// Invalid format
	resetGlobals(t)
	_, _, err = executeCLI(t, "sbom", "--sbom-format", "unknown")
	if err == nil {
		t.Fatal("expected error for unsupported sbom-format")
	}
}

func TestSignCmd(t *testing.T) {
	resetGlobals(t)
	chdirTemp(t)

	// Missing image returns error
	_, _, err := executeCLI(t, "sign", "--dry-run")
	if err == nil {
		t.Fatal("expected error when no image is provided")
	}

	// Keyless dry-run sign
	out, _, err := executeCLI(t, "sign", "--image", "ghcr.io/acme/app:v1", "--dry-run")
	if err != nil {
		t.Fatalf("sign --dry-run failed: %v", err)
	}
	if !strings.Contains(out, "cosign sign") || !strings.Contains(out, "ghcr.io/acme/app:v1") {
		t.Errorf("unexpected sign output: %s", out)
	}

	// Keyed verify dry-run in JSON mode
	resetGlobals(t)
	out, _, err = executeCLI(t, "sign", "--image", "ghcr.io/acme/app:v1", "--key", "cosign.pub", "--verify", "--dry-run", "--format", "json")
	if err != nil {
		t.Fatalf("sign --verify --dry-run failed: %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("sign --format json invalid JSON: %v\n%s", err, out)
	}
	if parsed["image"] != "ghcr.io/acme/app:v1" {
		t.Errorf("unexpected parsed sign result: %+v", parsed)
	}
}

func TestDebugEphemeralCmd(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	// Docker ephemeral dry-run
	resetGlobals(t)
	out, _, err := executeCLI(t, "debug", "api-svc", "--ephemeral", "--dry-run", "--debug-image", "busybox:latest")
	if err != nil {
		t.Fatalf("debug --ephemeral --dry-run failed: %v", err)
	}
	if !strings.Contains(out, "DRY-RUN") || !strings.Contains(out, "busybox:latest") {
		t.Errorf("unexpected ephemeral debug output:\n%s", out)
	}

	// Kubernetes ephemeral dry-run in JSON mode
	resetGlobals(t)
	out, _, err = executeCLI(t, "--runtime", "kubernetes", "-n", "prod", "--format", "json", "debug", "api-svc", "--ephemeral", "--copy-pod", "--share-processes", "--dry-run")
	if err != nil {
		t.Fatalf("kubernetes debug --ephemeral --dry-run failed: %v", err)
	}
	var res map[string]interface{}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("debug --ephemeral --format json invalid JSON: %v\n%s", err, out)
	}
	if res["runtime"] != "kubernetes" || res["dryRun"] != true {
		t.Errorf("unexpected ephemeral result: %+v", res)
	}
}

func TestObserveCmd(t *testing.T) {
	t.Run("otel-manifest text and json", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}

		out, _, err := executeCLI(t, "observe", "--otel-manifest")
		if err != nil {
			t.Fatalf("observe --otel-manifest failed: %v", err)
		}
		if !strings.Contains(out, "OTEL_EXPORTER_OTLP_ENDPOINT") || !strings.Contains(out, "kind: ServiceMonitor") {
			t.Errorf("unexpected otel-manifest output:\n%s", out)
		}

		resetGlobals(t)
		out, _, err = executeCLI(t, "observe", "--otel-manifest", "--format", "json")
		if err != nil {
			t.Fatalf("observe --otel-manifest --format json failed: %v", err)
		}
		var parsed map[string]interface{}
		if err := json.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, out)
		}
	})

	t.Run("prometheus health gate healthy and degraded", func(t *testing.T) {
		healthyVal := "0.001"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"value":[1700000000,"` + healthyVal + `"]}]}}`))
		}))
		defer srv.Close()

		resetGlobals(t)
		out, _, err := executeCLI(t, "observe", "demo-service", "--prometheus-url", srv.URL, "--format", "json")
		if err != nil {
			t.Fatalf("observe healthy failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, `"healthy": true`) {
			t.Errorf("expected healthy: true, got:\n%s", out)
		}

		// Trigger violation (value 0.50 exceeds max-error-rate 0.01)
		healthyVal = "0.50"
		resetGlobals(t)
		out, _, err = executeCLI(t, "observe", "demo-service", "--prometheus-url", srv.URL, "--max-error-rate", "0.01", "--format", "json")
		if err == nil {
			t.Fatal("expected error when health gate is violated")
		}
		var parsed map[string]interface{}
		if jsonErr := json.Unmarshal([]byte(out), &parsed); jsonErr != nil {
			t.Fatalf("expected valid JSON even on health gate failure: %v\n%s", jsonErr, out)
		}
	})
}

func TestGitOpsExportCmd(t *testing.T) {
	resetGlobals(t)
	dir := chdirTemp(t)
	if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644); err != nil {
		t.Fatal(err)
	}

	// ArgoCD export to temp dir
	argoDir := filepath.Join(dir, "gitops-argo")
	out, _, err := executeCLI(t, "gitops", "export", "--engine", "argocd", "--repo", "https://github.com/acme/infra.git", "--branch", "main", "--env", "prod", "--output", argoDir)
	if err != nil {
		t.Fatalf("gitops export argocd failed: %v", err)
	}
	if !strings.Contains(out, "argocd") {
		t.Errorf("unexpected argocd export output:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(argoDir, "argocd", "application.yaml")); err != nil {
		t.Fatalf("expected argocd/application.yaml to exist: %v", err)
	}

	// Flux export in JSON mode
	resetGlobals(t)
	fluxDir := filepath.Join(dir, "gitops-flux")
	out, _, err = executeCLI(t, "gitops", "export", "--engine", "flux", "--env", "staging", "--output", fluxDir, "--format", "json")
	if err != nil {
		t.Fatalf("gitops export flux failed: %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("gitops export --format json invalid JSON: %v\n%s", err, out)
	}
	if parsed["engine"] != "flux" {
		t.Errorf("expected engine=flux, got %+v", parsed["engine"])
	}
}

func TestContextCmd(t *testing.T) {
	resetGlobals(t)
	dir := chdirTemp(t)

	// Help renders all subcommands
	out, _, err := executeCLI(t, "context", "--help")
	if err != nil {
		t.Fatalf("context --help failed: %v", err)
	}
	for _, sub := range []string{"list", "current", "use", "drift"} {
		if !strings.Contains(out, sub) {
			t.Errorf("expected context --help to list %q", sub)
		}
	}

	// `context use` requires 1 arg
	_, _, err = executeCLI(t, "context", "use")
	if err == nil {
		t.Fatal("expected error when context use has no arg")
	}

	// File-based drift detection (text and json)
	desired := filepath.Join(dir, "desired.yaml")
	live := filepath.Join(dir, "live.yaml")
	_ = os.WriteFile(desired, []byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: api\nspec:\n  replicas: 3\n  template:\n    spec:\n      containers:\n        - name: api\n          image: nginx:1.25\n"), 0644)
	_ = os.WriteFile(live, []byte("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: api\nspec:\n  replicas: 1\n  template:\n    spec:\n      containers:\n        - name: api\n          image: nginx:1.24\n"), 0644)

	out, _, err = executeCLI(t, "context", "drift", "--desired", desired, "--live", live)
	if err != nil {
		t.Fatalf("context drift failed: %v", err)
	}
	if !strings.Contains(out, "DRIFT DETECTED") {
		t.Errorf("expected DRIFT DETECTED, got:\n%s", out)
	}

	resetGlobals(t)
	out, _, err = executeCLI(t, "context", "drift", "--desired", desired, "--live", live, "--format", "json")
	if err != nil {
		t.Fatalf("context drift --format json failed: %v", err)
	}
	if !strings.Contains(out, `"hasDrift": true`) {
		t.Errorf("expected hasDrift: true in JSON:\n%s", out)
	}

	// Missing --live when --desired is specified
	resetGlobals(t)
	_, _, err = executeCLI(t, "context", "drift", "--desired", desired)
	if err == nil {
		t.Fatal("expected error when --live is missing")
	}
}

func TestSecretSyncCmd(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	// ExternalSecret manifest generation (Vault)
	resetGlobals(t)
	out, _, err := executeCLI(t, "secret", "sync", "--provider", "vault", "--vault-addr", "https://vault.example.com", "--vault-path", "apps/demo", "--external-secret")
	if err != nil {
		t.Fatalf("secret sync --external-secret failed: %v", err)
	}
	if !strings.Contains(out, "kind: SecretStore") || !strings.Contains(out, "kind: ExternalSecret") {
		t.Errorf("unexpected ExternalSecret manifest:\n%s", out)
	}

	// ExternalSecret JSON mode (AWS)
	resetGlobals(t)
	out, _, err = executeCLI(t, "secret", "sync", "--provider", "aws", "--aws-region", "us-west-2", "--external-secret", "--format", "json")
	if err != nil {
		t.Fatalf("secret sync aws json failed: %v", err)
	}
	if !strings.Contains(out, `"provider": "aws"`) {
		t.Errorf("unexpected AWS JSON output:\n%s", out)
	}

	// Push and Pull against mock Vault KV v2 HTTP server
	vaultData := map[string]interface{}{}
	vaultSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			var body struct {
				Data map[string]interface{} `json:"data"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			vaultData = body.Data
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"data":{"version":1}}`))
			return
		}
		if r.Method == http.MethodGet {
			resp := map[string]interface{}{"data": map[string]interface{}{"data": vaultData}}
			_ = json.NewEncoder(w).Encode(resp)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer vaultSrv.Close()

	// Seed local secret and push
	resetGlobals(t)
	_, _, err = executeCLI(t, "secret", "set", "API_KEY=top-secret-123")
	if err != nil {
		t.Fatalf("secret set failed: %v", err)
	}
	out, _, err = executeCLI(t, "secret", "sync", "--direction", "push", "--vault-addr", vaultSrv.URL, "--vault-token", "test-tok", "--vault-path", "demo/app")
	if err != nil {
		t.Fatalf("secret sync push failed: %v", err)
	}
	if !strings.Contains(out, "Pushed 1 secret") {
		t.Errorf("unexpected push output: %s", out)
	}

	// Pull back into fresh home dir
	freshHome := t.TempDir()
	t.Setenv("USERPROFILE", freshHome)
	t.Setenv("HOME", freshHome)
	resetGlobals(t)
	out, _, err = executeCLI(t, "secret", "sync", "--direction", "pull", "--vault-addr", vaultSrv.URL, "--vault-token", "test-tok", "--vault-path", "demo/app", "--format", "json")
	if err != nil {
		t.Fatalf("secret sync pull failed: %v", err)
	}
	if !strings.Contains(out, `"status": "SYNCED"`) {
		t.Errorf("unexpected pull JSON output: %s", out)
	}
	got, _, err := executeCLI(t, "secret", "get", "API_KEY")
	if err != nil || strings.TrimSpace(got) != "API_KEY=top-secret-123" {
		t.Fatalf("expected pulled secret API_KEY=top-secret-123, got %q (err=%v)", got, err)
	}

	// Invalid direction
	resetGlobals(t)
	_, _, err = executeCLI(t, "secret", "sync", "--direction", "bogus")
	if err == nil {
		t.Fatal("expected error for invalid sync direction")
	}
}

func TestRollbackCmd(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	// Missing workload without skipper.yaml
	resetGlobals(t)
	chdirTemp(t)
	_, _, err := executeCLI(t, "rollback", "--dry-run")
	if err == nil {
		t.Fatal("expected error when workload name is missing")
	}

	// Dry-run text mode
	resetGlobals(t)
	out, _, err := executeCLI(t, "rollback", "payments-api", "-n", "prod", "--revision", "5", "--context", "prod-east", "--reason", "canary error spike", "--dry-run")
	if err != nil {
		t.Fatalf("rollback --dry-run failed: %v", err)
	}
	if !strings.Contains(out, "kubectl --context prod-east rollout undo deployment/payments-api -n prod --to-revision=5") {
		t.Errorf("unexpected rollback output:\n%s", out)
	}

	// Dry-run JSON mode
	resetGlobals(t)
	out, _, err = executeCLI(t, "rollback", "payments-api", "--dry-run", "--format", "json")
	if err != nil {
		t.Fatalf("rollback --dry-run --format json failed: %v", err)
	}
	var res map[string]interface{}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("invalid JSON from rollback: %v\n%s", err, out)
	}
	if res["status"] != "dry-run" || res["workload"] != "payments-api" {
		t.Errorf("unexpected rollback JSON: %+v", res)
	}
}

func TestRightsizeCmd(t *testing.T) {
	resetGlobals(t)
	dir := chdirTemp(t)
	if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644); err != nil {
		t.Fatal(err)
	}

	// Baseline text mode
	out, _, err := executeCLI(t, "rightsize")
	if err != nil {
		t.Fatalf("rightsize failed: %v", err)
	}
	if !strings.Contains(out, "Source: baseline") || !strings.Contains(out, "demo-service") {
		t.Errorf("unexpected baseline rightsize output:\n%s", out)
	}

	// Live Prometheus JSON mode
	promSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		q := r.URL.Query().Get("query")
		if strings.Contains(q, "cpu") {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"value":[1700000000,"0.08"]}]}}`))
		} else {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"value":[1700000000,"67108864"]}]}}`))
		}
	}))
	defer promSrv.Close()

	resetGlobals(t)
	out, _, err = executeCLI(t, "rightsize", "--prometheus-url", promSrv.URL, "--format", "json")
	if err != nil {
		t.Fatalf("rightsize --prometheus-url failed: %v", err)
	}
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("invalid JSON from rightsize: %v\n%s", err, out)
	}
	if parsed["dataSource"] != "prometheus" {
		t.Errorf("expected dataSource=prometheus, got %+v", parsed)
	}
}

func withFakeBuilder(t *testing.T, fn func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error) {
	t.Helper()
	orig := newCNBBuilder
	newCNBBuilder = func() *build.CNBBuilder {
		return build.NewCNBBuilderWithRunner(fn)
	}
	t.Cleanup(func() {
		newCNBBuilder = orig
	})
}

func setupThreeTierDir(t *testing.T) string {
	t.Helper()
	dir := chdirTemp(t)
	_ = os.MkdirAll(filepath.Join(dir, "frontend"), 0755)
	_ = os.MkdirAll(filepath.Join(dir, "backend"), 0755)
	_ = os.WriteFile(filepath.Join(dir, "frontend", "Dockerfile"), []byte("FROM nginx:alpine\n"), 0644)
	_ = os.WriteFile(filepath.Join(dir, "backend", "go.mod"), []byte("module example.com/backend\n\ngo 1.25\n"), 0644)

	composeYAML := `services:
  db:
    image: postgres:16-alpine
  backend:
    build: ./backend
    depends_on:
      - db
  frontend:
    build: ./frontend
    depends_on:
      - backend
`
	_ = os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(composeYAML), 0644)
	return dir
}

func TestBuildCmdMultiServiceModes(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	t.Run("compose auto mode builds buildable services and skips prebuilt image", func(t *testing.T) {
		resetGlobals(t)
		setupThreeTierDir(t)

		var builtTags []string
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			if name == "pack" {
				return errors.New("no pack")
			}
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-t" {
					builtTags = append(builtTags, args[i+1])
				}
			}
			return nil
		})

		out, _, err := executeCLI(t, "build")
		if err != nil {
			t.Fatalf("build in compose auto mode failed: %v\n%s", err, out)
		}
		if len(builtTags) != 2 {
			t.Fatalf("expected 2 docker builds (backend, frontend), got %v", builtTags)
		}
		if !strings.Contains(out, "db") || !strings.Contains(out, "skipped") {
			t.Errorf("expected summary table with skipped db service, got:\n%s", out)
		}
		if !strings.Contains(out, "backend") || !strings.Contains(out, "frontend") {
			t.Errorf("expected backend and frontend in summary, got:\n%s", out)
		}
	})

	t.Run("--service filter and unknown service error", func(t *testing.T) {
		resetGlobals(t)
		setupThreeTierDir(t)

		var builtTags []string
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			if name == "pack" {
				return errors.New("no pack")
			}
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-t" {
					builtTags = append(builtTags, args[i+1])
				}
			}
			return nil
		})

		out, _, err := executeCLI(t, "build", "--service", "backend", "--tag", "custom-api:v2")
		if err != nil {
			t.Fatalf("build --service backend --tag failed: %v\n%s", err, out)
		}
		if len(builtTags) != 1 || builtTags[0] != "custom-api:v2" {
			t.Fatalf("expected single build tagged custom-api:v2, got %v", builtTags)
		}

		// Unknown service lists available services
		resetGlobals(t)
		_, _, err = executeCLI(t, "build", "--service", "nonexistent")
		if err == nil || !strings.Contains(err.Error(), "unknown service") || !strings.Contains(err.Error(), "backend") {
			t.Fatalf("expected unknown service error listing available services, got: %v", err)
		}
	})

	t.Run("discover mode without compose or skipper.yaml", func(t *testing.T) {
		resetGlobals(t)
		dir := setupThreeTierDir(t)
		_ = os.Remove(filepath.Join(dir, "docker-compose.yml"))

		var builtTags []string
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			if name == "pack" {
				return errors.New("no pack")
			}
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-t" {
					builtTags = append(builtTags, args[i+1])
				}
			}
			return nil
		})

		out, _, err := executeCLI(t, "build")
		if err != nil {
			t.Fatalf("discover mode build failed: %v\n%s", err, out)
		}
		if len(builtTags) != 2 {
			t.Fatalf("expected 2 discovered builds, got %v", builtTags)
		}
		if !strings.Contains(out, "Discovered 2 service(s)") {
			t.Errorf("expected discovery header in output, got:\n%s", out)
		}

		// Empty dir returns clear guidance error
		resetGlobals(t)
		chdirTemp(t)
		_, _, err = executeCLI(t, "build")
		if err == nil || !strings.Contains(err.Error(), "nothing to build") {
			t.Fatalf("expected nothing to build error, got: %v", err)
		}
	})

	t.Run("--tag with multiple targets and --save in compose mode return errors", func(t *testing.T) {
		resetGlobals(t)
		setupThreeTierDir(t)
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			return nil
		})

		_, _, err := executeCLI(t, "build", "--tag", "one-tag:latest")
		if err == nil || !strings.Contains(err.Error(), "--tag can only be used when building a single service") {
			t.Fatalf("expected --tag multi-target error, got: %v", err)
		}

		resetGlobals(t)
		_, _, err = executeCLI(t, "build", "--save")
		if err == nil || !strings.Contains(err.Error(), "--save is not supported") {
			t.Fatalf("expected --save unsupported error, got: %v", err)
		}
	})

	t.Run("json output parses cleanly", func(t *testing.T) {
		resetGlobals(t)
		setupThreeTierDir(t)
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			if name == "pack" {
				return errors.New("no pack")
			}
			return nil
		})

		out, _, err := executeCLI(t, "build", "--format", "json")
		if err != nil {
			t.Fatalf("build --format json failed: %v\n%s", err, out)
		}
		var payload struct {
			Project string                     `json:"project"`
			Mode    string                     `json:"mode"`
			Results []build.ServiceBuildResult `json:"results"`
		}
		if err := json.Unmarshal([]byte(out), &payload); err != nil {
			t.Fatalf("build --format json returned invalid JSON: %v\noutput:\n%s", err, out)
		}
		if payload.Mode != "compose" || len(payload.Results) != 3 {
			t.Errorf("unexpected JSON payload: %+v", payload)
		}
	})

	t.Run("failing service returns non-zero error while building others", func(t *testing.T) {
		resetGlobals(t)
		setupThreeTierDir(t)
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			if name == "pack" {
				return errors.New("no pack")
			}
			if strings.Contains(strings.Join(args, " "), "backend") {
				return errors.New("compile failed")
			}
			return nil
		})

		out, _, err := executeCLI(t, "build")
		if err == nil || !strings.Contains(err.Error(), "1 of 3 services failed to build") {
			t.Fatalf("expected '1 of 3 services failed to build' error, got: %v", err)
		}
		if !strings.Contains(out, "frontend") || !strings.Contains(out, "built") {
			t.Errorf("expected frontend to still build after backend failure, got:\n%s", out)
		}
	})

	t.Run("single-service skipper.yaml behavior unchanged and rejects --service", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		_ = os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM alpine\n"), 0644)
		_ = os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644)

		var builtTag string
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			if name == "pack" {
				return errors.New("no pack")
			}
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-t" {
					builtTag = args[i+1]
				}
			}
			return nil
		})

		out, _, err := executeCLI(t, "build")
		if err != nil {
			t.Fatalf("single-service build failed: %v\n%s", err, out)
		}
		if builtTag != "ghcr.io/acme/demo-service:1.2.3" {
			t.Errorf("expected single-service tag ghcr.io/acme/demo-service:1.2.3, got %q", builtTag)
		}

		resetGlobals(t)
		_, _, err = executeCLI(t, "build", "--service", "web")
		if err == nil || !strings.Contains(err.Error(), "--service requires compose or discover mode") {
			t.Fatalf("expected --service requires compose or discover mode error, got: %v", err)
		}
	})
}

type stubRuntimeEngine struct {
	name        string
	initErr     error
	deployErr   error
	deployFn    func(ctx context.Context, spec *config.AppSpec) (*runtime.WorkloadStatus, error)
	statusErr   error
	statusState string
	stopErr     error
	logsErr     error
	debugCode   int
	debugErr    error
	logText     string
	lastTarget  string
	stopped     []string
}

func (s *stubRuntimeEngine) Name() string {
	if s.name == "" {
		return "stub-docker"
	}
	return s.name
}

func (s *stubRuntimeEngine) Initialize(ctx context.Context) error {
	return s.initErr
}

func (s *stubRuntimeEngine) Deploy(ctx context.Context, spec *config.AppSpec) (*runtime.WorkloadStatus, error) {
	if s.deployFn != nil {
		return s.deployFn(ctx, spec)
	}
	if s.deployErr != nil {
		return nil, s.deployErr
	}
	return &runtime.WorkloadStatus{
		Name:      spec.Name,
		Target:    s.Name(),
		State:     "Running",
		Replicas:  1,
		Available: 1,
		CreatedAt: time.Now(),
	}, nil
}

func (s *stubRuntimeEngine) Status(ctx context.Context, workloadName string) (*runtime.WorkloadStatus, error) {
	if s.statusErr != nil {
		return nil, s.statusErr
	}
	state := s.statusState
	if state == "" {
		state = "Running"
	}
	return &runtime.WorkloadStatus{
		Name:      workloadName,
		Target:    s.Name(),
		State:     state,
		Replicas:  2,
		Available: 2,
		CreatedAt: time.Now(),
	}, nil
}

func (s *stubRuntimeEngine) Stop(ctx context.Context, workloadName string) error {
	s.stopped = append(s.stopped, workloadName)
	return s.stopErr
}

func (s *stubRuntimeEngine) Logs(ctx context.Context, workloadName string, opts runtime.LogOptions, out io.Writer) error {
	s.lastTarget = workloadName
	if s.logsErr != nil {
		return s.logsErr
	}
	_, _ = io.WriteString(out, s.logText)
	return nil
}

func (s *stubRuntimeEngine) Debug(ctx context.Context, opts runtime.DebugOptions, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	_, _ = io.WriteString(stdout, "debug-attached\n")
	return s.debugCode, s.debugErr
}

func withStubRuntime(t *testing.T, eng runtime.RuntimeEngine) {
	t.Helper()
	orig := runtimeAdapterFactory
	runtimeAdapterFactory = func() runtime.RuntimeEngine { return eng }
	t.Cleanup(func() { runtimeAdapterFactory = orig })
}

func TestRuntimeLifecycleCmds(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	stub := &stubRuntimeEngine{name: "docker", logText: "line1\nline2\n"}
	withStubRuntime(t, stub)

	t.Run("missing workload errors for status, logs, down, debug", func(t *testing.T) {
		for _, sub := range []string{"status", "logs", "down", "debug"} {
			resetGlobals(t)
			chdirTemp(t)
			_, _, err := executeCLI(t, sub)
			if err == nil || !strings.Contains(err.Error(), "workload name required") {
				t.Fatalf("expected workload name required for %q, got: %v", sub, err)
			}
		}
	})

	t.Run("up, status, logs, down, debug text and strict JSON", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}

		// up text + json
		out, _, err := executeCLI(t, "up", "-i", "demo-service:v2")
		if err != nil || !strings.Contains(out, "deployed successfully") {
			t.Fatalf("up text failed: err=%v out=%s", err, out)
		}
		resetGlobals(t)
		out, _, err = executeCLI(t, "up", "--format", "json")
		if err != nil {
			t.Fatalf("up --format json failed: %v", err)
		}
		var upStatus runtime.WorkloadStatus
		if err := json.Unmarshal([]byte(out), &upStatus); err != nil || upStatus.Name != "demo-service" {
			t.Fatalf("up --format json invalid JSON: err=%v out=%s", err, out)
		}

		// status text + json
		resetGlobals(t)
		out, _, err = executeCLI(t, "status")
		if err != nil || !strings.Contains(out, "Workload: demo-service") {
			t.Fatalf("status text failed: err=%v out=%s", err, out)
		}
		resetGlobals(t)
		out, _, err = executeCLI(t, "status", "demo-service", "--format", "json")
		if err != nil {
			t.Fatalf("status --format json failed: %v", err)
		}
		var st runtime.WorkloadStatus
		if err := json.Unmarshal([]byte(out), &st); err != nil || st.Replicas != 2 {
			t.Fatalf("status --format json invalid JSON: err=%v out=%s", err, out)
		}

		// logs
		resetGlobals(t)
		out, _, err = executeCLI(t, "logs", "--tail", "10")
		if err != nil || !strings.Contains(out, "line1") {
			t.Fatalf("logs failed: err=%v out=%s", err, out)
		}

		// down text + json
		resetGlobals(t)
		out, _, err = executeCLI(t, "down")
		if err != nil || !strings.Contains(out, "stopped on target") {
			t.Fatalf("down text failed: err=%v out=%s", err, out)
		}
		resetGlobals(t)
		out, _, err = executeCLI(t, "down", "demo-service", "--format", "json")
		if err != nil {
			t.Fatalf("down --format json failed: %v", err)
		}
		var downRes map[string]string
		if err := json.Unmarshal([]byte(out), &downRes); err != nil || downRes["status"] != "STOPPED" {
			t.Fatalf("down --format json invalid JSON: err=%v out=%s", err, out)
		}

		// debug (non-ephemeral)
		resetGlobals(t)
		out, _, err = executeCLI(t, "debug", "demo-service")
		if err != nil || !strings.Contains(out, "Debug session preserved") {
			t.Fatalf("debug failed: err=%v out=%s", err, out)
		}
	})

	t.Run("deploy policy block and compliant JSON", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleNonCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}
		_, _, err := executeCLI(t, "deploy")
		if err == nil || !strings.Contains(err.Error(), "halted by platform governance policy") {
			t.Fatalf("expected governance block on deploy, got: %v", err)
		}
	})
}

func TestScanInitDiagnoseTimeTravelCmds(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	t.Run("init text, json, and already-exists error", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/initdemo\n\ngo 1.25\n"), 0644)

		out, _, err := executeCLI(t, "init", "--name", "init-svc", "--team", "core", "--port", "9000", "--format", "json")
		if err != nil {
			t.Fatalf("init --format json failed: %v", err)
		}
		var initPayload map[string]interface{}
		if err := json.Unmarshal([]byte(out), &initPayload); err != nil {
			t.Fatalf("init --format json invalid JSON: %v\n%s", err, out)
		}

		// Second run fails because skipper.yaml already exists
		resetGlobals(t)
		_, _, err = executeCLI(t, "init")
		if err == nil || !strings.Contains(err.Error(), "already exists") {
			t.Fatalf("expected already exists error on duplicate init, got: %v", err)
		}
	})

	t.Run("scan missing image error and text/json output", func(t *testing.T) {
		resetGlobals(t)
		chdirTemp(t)
		_, _, err := executeCLI(t, "scan")
		if err == nil || !strings.Contains(err.Error(), "image name required") {
			t.Fatalf("expected image name required error, got: %v", err)
		}

		resetGlobals(t)
		out, _, err := executeCLI(t, "scan", "nginx:1.25", "--format", "json")
		if err != nil {
			t.Fatalf("scan --format json failed: %v", err)
		}
		var scanRes map[string]interface{}
		if err := json.Unmarshal([]byte(out), &scanRes); err != nil {
			t.Fatalf("scan --format json invalid JSON: %v\n%s", err, out)
		}
	})

	t.Run("diagnose missing workload and strict JSON hygiene", func(t *testing.T) {
		resetGlobals(t)
		chdirTemp(t)
		_, _, err := executeCLI(t, "diagnose")
		if err == nil || !strings.Contains(err.Error(), "workload name required") {
			t.Fatalf("expected workload name required error, got: %v", err)
		}

		origDiag := newContextGroundedEngine
		newContextGroundedEngine = func(ledger *opmem.OperationalMemoryLedger) *diagnostics.ContextGroundedEngine {
			eng := diagnostics.NewContextGroundedEngine(ledger)
			eng.SetExecCommand(func(ctx context.Context, name string, args ...string) *exec.Cmd {
				stdout := `[{"Name":"/demo-app","State":{"Status":"running","Running":true}}]`
				if len(args) > 0 && args[0] == "logs" {
					stdout = "server started\n"
				}
				cs := append([]string{"-test.run=TestComposeHelperProcess", "--", name}, args...)
				cmd := exec.CommandContext(ctx, os.Args[0], cs...)
				cmd.Env = append(os.Environ(),
					"GO_WANT_COMPOSE_HELPER=1",
					"COMPOSE_HELPER_STDOUT="+stdout,
					"COMPOSE_HELPER_EXIT=0",
				)
				return cmd
			})
			return eng
		}
		t.Cleanup(func() { newContextGroundedEngine = origDiag })

		resetGlobals(t)
		out, _, err := executeCLI(t, "diagnose", "demo-app", "--format", "json")
		if err != nil {
			t.Fatalf("diagnose --format json failed: %v", err)
		}
		var findings []diagnostics.DiagnosticFinding
		if err := json.Unmarshal([]byte(out), &findings); err != nil {
			t.Fatalf("diagnose --format json corrupted stdout (must be pure JSON array): %v\noutput:\n%s", err, out)
		}
	})

	t.Run("time-travel text and json with recorded events", func(t *testing.T) {
		resetGlobals(t)
		chdirTemp(t)

		// Seed an event in opmem
		if ledger, err := opmem.NewOperationalMemoryLedger(""); err == nil {
			_ = ledger.RecordTelemetryEvent(&opmem.CausalEvent{
				Timestamp:   time.Now(),
				Type:        "MUTATION",
				Source:      "test",
				Description: "Deployed demo-app",
				Severity:    "INFO",
			})
		}

		out, _, err := executeCLI(t, "time-travel", "demo-app", "--window", "1h")
		if err != nil || !strings.Contains(out, "Deployed demo-app") {
			t.Fatalf("time-travel text failed: err=%v out=%s", err, out)
		}

		resetGlobals(t)
		out, _, err = executeCLI(t, "time-travel", "demo-app", "--window", "invalid-duration", "--format", "json")
		if err != nil {
			t.Fatalf("time-travel --format json failed: %v", err)
		}
		var events []opmem.CausalEvent
		if err := json.Unmarshal([]byte(out), &events); err != nil || len(events) == 0 {
			t.Fatalf("time-travel --format json invalid JSON: err=%v out=%s", err, out)
		}
	})
}

func TestJSONHygieneAndEnvContracts(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	t.Run("manifest, import compose, build --save, and secret JSON hygiene", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}

		// manifest --format json
		out, _, err := executeCLI(t, "manifest", "--format", "json")
		if err != nil {
			t.Fatalf("manifest --format json failed: %v", err)
		}
		var mf map[string]interface{}
		if err := json.Unmarshal([]byte(out), &mf); err != nil {
			t.Fatalf("manifest --format json invalid JSON: %v\n%s", err, out)
		}

		// single-service build --save --format json
		_ = os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM alpine\n"), 0644)
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			if name == "pack" {
				return errors.New("no pack")
			}
			_, _ = io.WriteString(stdout, "docker build progress line\n")
			return nil
		})
		resetGlobals(t)
		out, _, err = executeCLI(t, "build", "-t", "demo-service:v9.9.9", "--save", "--format", "json")
		if err != nil {
			t.Fatalf("build --save --format json failed: %v", err)
		}
		var buildJSON map[string]interface{}
		if err := json.Unmarshal([]byte(out), &buildJSON); err != nil || buildJSON["image"] != "demo-service:v9.9.9" {
			t.Fatalf("build --save --format json corrupted stdout: err=%v\nout=%s", err, out)
		}

		// secret set/get/export --format json and empty key rejection
		resetGlobals(t)
		_, _, err = executeCLI(t, "secret", "set", "=emptykey")
		if err == nil {
			t.Fatal("expected error for empty secret key '=emptykey'")
		}
		out, _, err = executeCLI(t, "secret", "set", "TOKEN_K=val123", "--format", "json")
		if err != nil || json.Unmarshal([]byte(out), &map[string]interface{}{}) != nil {
			t.Fatalf("secret set --format json failed: err=%v out=%s", err, out)
		}
		resetGlobals(t)
		out, _, err = executeCLI(t, "secret", "get", "TOKEN_K", "--format", "json")
		if err != nil || json.Unmarshal([]byte(out), &map[string]interface{}{}) != nil {
			t.Fatalf("secret get --format json failed: err=%v out=%s", err, out)
		}
		resetGlobals(t)
		out, _, err = executeCLI(t, "secret", "export", "--format", "json")
		if err != nil || json.Unmarshal([]byte(out), &map[string]interface{}{}) != nil {
			t.Fatalf("secret export --format json failed: err=%v out=%s", err, out)
		}

		// import compose --format json
		composePath := filepath.Join(dir, "docker-compose.yaml")
		_ = os.WriteFile(composePath, []byte("services:\n  api:\n    image: nginx:alpine\n    ports:\n      - \"8080:80\"\n"), 0644)
		resetGlobals(t)
		out, _, err = executeCLI(t, "import", "compose", composePath, "--format", "json")
		if err != nil || json.Unmarshal([]byte(out), &map[string]interface{}{}) != nil {
			t.Fatalf("import compose --format json failed: err=%v out=%s", err, out)
		}
	})

	t.Run("VAULT_ADDR and VAULT_TOKEN environment variable fallback in secret sync", func(t *testing.T) {
		var gotToken string
		vaultSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotToken = r.Header.Get("X-Vault-Token")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"data":{"ENV_SECRET":"from-vault"}}}`))
		}))
		defer vaultSrv.Close()

		t.Setenv("VAULT_ADDR", vaultSrv.URL)
		t.Setenv("VAULT_TOKEN", "env-fallback-token")

		resetGlobals(t)
		out, _, err := executeCLI(t, "secret", "sync", "--direction", "pull", "--vault-path", "apps/demo", "--format", "json")
		if err != nil {
			t.Fatalf("secret sync pull with VAULT_ADDR/VAULT_TOKEN env fallback failed: %v", err)
		}
		if gotToken != "env-fallback-token" {
			t.Errorf("expected X-Vault-Token=env-fallback-token from env, got %q", gotToken)
		}
		if json.Unmarshal([]byte(out), &map[string]interface{}{}) != nil {
			t.Fatalf("invalid JSON from secret sync pull: %s", out)
		}
	})

	t.Run("secret sync --help does not leak VAULT_TOKEN from environment", func(t *testing.T) {
		const secretSentinel = "super-secret-do-not-leak"
		t.Setenv("VAULT_TOKEN", secretSentinel)
		t.Setenv("VAULT_ADDR", "https://vault.example.internal:8200")

		resetGlobals(t)
		out, errOut, err := executeCLI(t, "secret", "sync", "--help")
		if err != nil {
			t.Fatalf("secret sync --help failed: %v", err)
		}
		if strings.Contains(out, secretSentinel) || strings.Contains(errOut, secretSentinel) {
			t.Fatalf("secret sync --help leaked VAULT_TOKEN in output:\nstdout:\n%s\nstderr:\n%s", out, errOut)
		}
	})

	t.Run("invalid flags, unknown subcommands, and port-forward arg contracts", func(t *testing.T) {
		resetGlobals(t)
		if _, _, err := executeCLI(t, "--nonexistent-flag"); err == nil {
			t.Fatal("expected error for unknown root flag")
		}
		resetGlobals(t)
		if _, _, err := executeCLI(t, "nonexistent-command"); err == nil {
			t.Fatal("expected error for unknown subcommand")
		}
		resetGlobals(t)
		if _, _, err := executeCLI(t, "port-forward", "only-one-arg"); err == nil {
			t.Fatal("expected error for port-forward with 1 arg")
		}
		resetGlobals(t)
		if _, _, err := executeCLI(t, "port-forward", "svc", "invalid-port"); err == nil {
			t.Fatal("expected error for port-forward with invalid port format")
		}
	})
}

func TestComposeHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_COMPOSE_HELPER") != "1" {
		return
	}
	if s := os.Getenv("COMPOSE_HELPER_STDOUT"); s != "" {
		_, _ = fmt.Fprint(os.Stdout, s)
	}
	if s := os.Getenv("COMPOSE_HELPER_STDERR"); s != "" {
		_, _ = fmt.Fprint(os.Stderr, s)
	}
	code, _ := strconv.Atoi(os.Getenv("COMPOSE_HELPER_EXIT"))
	os.Exit(code)
}

type composeExecStub struct {
	stdout   string
	stderr   string
	exitCode int
}

func withFakeComposeRunner(t *testing.T, handler func(name string, args []string) composeExecStub, calls *[][]string) {
	t.Helper()
	orig := newComposeRunner
	newComposeRunner = func() *runtime.ComposeRunner {
		return runtime.NewComposeRunnerWithExec(func(ctx context.Context, name string, args ...string) *exec.Cmd {
			if calls != nil {
				*calls = append(*calls, append([]string{name}, args...))
			}
			res := handler(name, args)
			cs := []string{"-test.run=TestComposeHelperProcess", "--", name}
			cs = append(cs, args...)
			cmd := exec.CommandContext(ctx, os.Args[0], cs...)
			cmd.Env = append(os.Environ(),
				"GO_WANT_COMPOSE_HELPER=1",
				"COMPOSE_HELPER_STDOUT="+res.stdout,
				"COMPOSE_HELPER_STDERR="+res.stderr,
				fmt.Sprintf("COMPOSE_HELPER_EXIT=%d", res.exitCode),
			)
			return cmd
		})
	}
	t.Cleanup(func() { newComposeRunner = orig })
}

func TestComposeLifecycleCmds(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	samplePSNDJSON := `{"Name":"proj-db-1","Service":"db","Image":"postgres:16-alpine","State":"running","Status":"Up 10 seconds","Publishers":[{"PublishedPort":5432,"TargetPort":5432,"Protocol":"tcp"}]}
{"Name":"proj-backend-1","Service":"backend","Image":"proj-backend:latest","State":"running","Status":"Up 8 seconds","Publishers":[{"PublishedPort":8080,"TargetPort":8080,"Protocol":"tcp"}]}
`

	t.Run("help flags render without short-flag collision", func(t *testing.T) {
		for _, args := range [][]string{{"up", "--help"}, {"down", "--help"}, {"status", "--help"}} {
			resetGlobals(t)
			out, _, err := executeCLI(t, args...)
			if err != nil {
				t.Fatalf("%v failed: %v", args, err)
			}
			if !strings.Contains(out, "--compose") {
				t.Errorf("%v missing --compose flag:\n%s", args, out)
			}
		}
	})

	t.Run("auto-compose up, status, and down (text and strict JSON)", func(t *testing.T) {
		resetGlobals(t)
		setupThreeTierDir(t)

		var builtTags []string
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			if name == "pack" {
				return errors.New("no pack")
			}
			for i := 0; i < len(args)-1; i++ {
				if args[i] == "-t" {
					builtTags = append(builtTags, args[i+1])
				}
			}
			return nil
		})

		var calls [][]string
		withFakeComposeRunner(t, func(name string, args []string) composeExecStub {
			joined := strings.Join(args, " ")
			if strings.Contains(joined, " ps ") {
				return composeExecStub{stdout: samplePSNDJSON}
			}
			return composeExecStub{stdout: "compose progress line\n", stderr: "compose stderr info\n"}
		}, &calls)

		// Auto-compose `up --build` text mode (synthesizes Dockerfile for backend via Skipper builder)
		out, _, err := executeCLI(t, "up", "--build")
		if err != nil {
			t.Fatalf("auto-compose up failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "No skipper.yaml found; using docker-compose.yml") || !strings.Contains(out, "SERVICE") || !strings.Contains(out, "backend") {
			t.Errorf("unexpected compose up text output:\n%s", out)
		}
		if len(builtTags) != 2 {
			t.Errorf("expected Skipper builder to build 2 services when backend lacks Dockerfile, got %v", builtTags)
		}
		if len(calls) < 2 || !strings.Contains(strings.Join(calls[0], " "), "compose -f docker-compose.yml up -d") || strings.Contains(strings.Join(calls[0], " "), "--build") {
			t.Errorf("expected compose up without --build after Skipper builder step, got: %v", calls)
		}

		// Auto-compose `up --format json` strict JSON hygiene
		calls = nil
		resetGlobals(t)
		out, stderr, err := executeCLI(t, "up", "--format", "json")
		if err != nil {
			t.Fatalf("auto-compose up --format json failed: %v\nstderr=%s", err, stderr)
		}
		var upJSON struct {
			Mode     string                         `json:"mode"`
			Project  string                         `json:"project"`
			File     string                         `json:"file"`
			Services []runtime.ComposeServiceStatus `json:"services"`
		}
		if err := json.Unmarshal([]byte(out), &upJSON); err != nil {
			t.Fatalf("up --format json corrupted stdout: %v\nout:\n%s", err, out)
		}
		if upJSON.Mode != "compose" || upJSON.File != "docker-compose.yml" || len(upJSON.Services) != 2 {
			t.Errorf("unexpected compose up JSON payload: %+v", upJSON)
		}

		// Auto-compose `status` text & JSON
		resetGlobals(t)
		out, _, err = executeCLI(t, "status")
		if err != nil || !strings.Contains(out, "SERVICE") || !strings.Contains(out, "5432->5432/tcp") {
			t.Fatalf("auto-compose status text failed: err=%v out=\n%s", err, out)
		}
		resetGlobals(t)
		out, _, err = executeCLI(t, "status", "--format", "json")
		if err != nil {
			t.Fatalf("auto-compose status --format json failed: %v", err)
		}
		var statusJSON struct {
			Mode     string                         `json:"mode"`
			Services []runtime.ComposeServiceStatus `json:"services"`
		}
		if err := json.Unmarshal([]byte(out), &statusJSON); err != nil || statusJSON.Mode != "compose" || len(statusJSON.Services) != 2 {
			t.Fatalf("status --format json invalid: err=%v out=%s", err, out)
		}

		// Auto-compose `down -v` text & JSON
		calls = nil
		resetGlobals(t)
		out, _, err = executeCLI(t, "down", "-v")
		if err != nil || !strings.Contains(out, "named volumes removed") {
			t.Fatalf("auto-compose down -v text failed: err=%v out=\n%s", err, out)
		}
		if len(calls) != 1 || !strings.Contains(strings.Join(calls[0], " "), "down -v --remove-orphans") {
			t.Errorf("expected docker compose down -v --remove-orphans, got %v", calls)
		}

		resetGlobals(t)
		out, _, err = executeCLI(t, "down", "--volumes", "--format", "json")
		if err != nil {
			t.Fatalf("auto-compose down --format json failed: %v", err)
		}
		var downJSON struct {
			Mode           string `json:"mode"`
			Status         string `json:"status"`
			VolumesRemoved bool   `json:"volumesRemoved"`
		}
		if err := json.Unmarshal([]byte(out), &downJSON); err != nil || downJSON.Mode != "compose" || downJSON.Status != "STOPPED" || !downJSON.VolumesRemoved {
			t.Fatalf("down --format json invalid: err=%v out=%s", err, out)
		}

		// Verify opmem recorded MUTATION events
		if ledger, err := opmem.NewOperationalMemoryLedger(""); err == nil {
			events, err := ledger.QueryTimeline("", 10*time.Minute)
			if err != nil || len(events) < 2 {
				t.Errorf("expected opmem MUTATION events from compose up/down, got %d (err=%v)", len(events), err)
			}
		}
	})

	t.Run("explicit --compose, --service filtering, unknown service, and empty status", func(t *testing.T) {
		resetGlobals(t)
		dir := setupThreeTierDir(t)
		// Even with skipper.yaml present, explicit --compose selects compose mode
		_ = os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644)

		var calls [][]string
		withFakeComposeRunner(t, func(name string, args []string) composeExecStub {
			return composeExecStub{stdout: ""}
		}, &calls)

		out, _, err := executeCLI(t, "up", "--compose", "docker-compose.yml", "--service", "backend")
		if err != nil {
			t.Fatalf("explicit --compose up --service failed: %v\n%s", err, out)
		}
		if len(calls) < 1 || !strings.HasSuffix(strings.Join(calls[0], " "), "up -d backend") {
			t.Errorf("expected filtered backend service in compose up, got: %v", calls)
		}

		// Unknown service returns clear error listing available services
		resetGlobals(t)
		_, _, err = executeCLI(t, "status", "--compose", "docker-compose.yml", "--service", "ghost")
		if err == nil || !strings.Contains(err.Error(), "unknown service") || !strings.Contains(err.Error(), "backend") {
			t.Fatalf("expected unknown service error, got: %v", err)
		}

		// Empty status returns non-nil JSON array []
		resetGlobals(t)
		out, _, err = executeCLI(t, "status", "--compose", "docker-compose.yml", "--format", "json")
		if err != nil {
			t.Fatalf("empty compose status --format json failed: %v", err)
		}
		if !strings.Contains(out, `"services": []`) {
			t.Errorf("expected non-nil empty services array in JSON:\n%s", out)
		}
	})

	t.Run("-r kubernetes with --compose fails cleanly and single-service mode stays intact", func(t *testing.T) {
		resetGlobals(t)
		dir := setupThreeTierDir(t)
		_ = os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644)

		for _, sub := range []string{"up", "down", "status"} {
			resetGlobals(t)
			_, _, err := executeCLI(t, "-r", "kubernetes", sub, "--compose", "docker-compose.yml")
			if err == nil || !strings.Contains(err.Error(), "--compose is only supported with the docker runtime") {
				t.Fatalf("expected docker-only error for -r kubernetes %s --compose, got: %v", sub, err)
			}
		}

		// Single-service mode with skipper.yaml rejects --service
		for _, sub := range []string{"up", "status"} {
			resetGlobals(t)
			_, _, err := executeCLI(t, sub, "--service", "backend")
			if err == nil || !strings.Contains(err.Error(), "--service requires compose or discover mode") {
				t.Fatalf("expected --service requires compose or discover mode for %s with skipper.yaml, got: %v", sub, err)
			}
		}

		// Single-service mode still delegates to runtime adapter unchanged
		stub := &stubRuntimeEngine{name: "docker"}
		withStubRuntime(t, stub)
		resetGlobals(t)
		out, _, err := executeCLI(t, "status")
		if err != nil || !strings.Contains(out, "Workload: demo-service") {
			t.Fatalf("expected single-service status when skipper.yaml exists, got err=%v out=%s", err, out)
		}

		// Positional workload arg on down/status uses single-service mode even without skipper.yaml
		_ = os.Remove(filepath.Join(dir, "skipper.yaml"))
		resetGlobals(t)
		out, _, err = executeCLI(t, "down", "explicit-svc")
		if err != nil || !strings.Contains(out, "Workload 'explicit-svc' stopped") {
			t.Fatalf("expected single-service down when positional arg given, got err=%v out=%s", err, out)
		}
	})
}

func TestDryRunPlansAcrossLifecycleCommands(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	t.Run("compose down --dry-run and -v --dry-run inspect volumes without executing", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		composeYAML := `name: billing
services:
  db:
    image: postgres:16-alpine
    volumes:
      - db_data:/var/lib/postgresql/data
  api:
    image: acme/api:1.0
volumes:
  db_data:
  ext_cache:
    external: true
networks:
  backend:
`
		if err := os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(composeYAML), 0644); err != nil {
			t.Fatal(err)
		}

		var calls [][]string
		withFakeComposeRunner(t, func(name string, args []string) composeExecStub {
			return composeExecStub{exitCode: 0}
		}, &calls)

		// Without -v: named volumes preserved
		out, _, err := executeCLI(t, "down", "--dry-run")
		if err != nil {
			t.Fatalf("down --dry-run failed: %v\n%s", err, out)
		}
		if len(calls) != 0 {
			t.Fatalf("expected 0 compose exec calls in --dry-run, got %v", calls)
		}
		for _, want := range []string{"[DRY RUN]", "billing_db_data", "Volumes preserved:", "billing_backend", "No resources were stopped or deleted (--dry-run)."} {
			if !strings.Contains(out, want) {
				t.Errorf("down --dry-run text missing %q:\n%s", want, out)
			}
		}

		// With -v --format json: db_data under volumesToDelete, ext_cache preserved
		resetGlobals(t)
		out, _, err = executeCLI(t, "down", "-v", "--dry-run", "--format", "json")
		if err != nil {
			t.Fatalf("down -v --dry-run --format json failed: %v\n%s", err, out)
		}
		if len(calls) != 0 {
			t.Fatalf("expected 0 compose exec calls, got %v", calls)
		}
		var downPlan struct {
			DryRun           bool     `json:"dryRun"`
			Status           string   `json:"status"`
			VolumesRemoved   bool     `json:"volumesRemoved"`
			ServicesToStop   []string `json:"servicesToStop"`
			NetworksToRemove []string `json:"networksToRemove"`
			VolumesToDelete  []string `json:"volumesToDelete"`
			VolumesPreserved []string `json:"volumesPreserved"`
			Command          []string `json:"command"`
		}
		if err := json.Unmarshal([]byte(out), &downPlan); err != nil {
			t.Fatalf("invalid JSON from down -v --dry-run: %v\n%s", err, out)
		}
		if !downPlan.DryRun || downPlan.Status != "DRY_RUN" || !downPlan.VolumesRemoved {
			t.Fatalf("unexpected downPlan header: %+v", downPlan)
		}
		if len(downPlan.VolumesToDelete) != 1 || downPlan.VolumesToDelete[0] != "billing_db_data" {
			t.Errorf("expected volumesToDelete=[billing_db_data], got %v", downPlan.VolumesToDelete)
		}
		if len(downPlan.VolumesPreserved) != 1 || downPlan.VolumesPreserved[0] != "ext_cache" {
			t.Errorf("expected external volume preserved, got %v", downPlan.VolumesPreserved)
		}
		if len(downPlan.ServicesToStop) != 2 || len(downPlan.NetworksToRemove) != 1 {
			t.Errorf("unexpected services/networks in downPlan: %+v", downPlan)
		}

		// Compose up --dry-run
		resetGlobals(t)
		out, _, err = executeCLI(t, "up", "--build", "--dry-run", "--format", "json")
		if err != nil || len(calls) != 0 {
			t.Fatalf("compose up --dry-run failed or executed command: err=%v calls=%v\nout=%s", err, calls, out)
		}
		if !strings.Contains(out, `"dryRun": true`) || !strings.Contains(out, `"status": "DRY_RUN"`) {
			t.Errorf("unexpected compose up --dry-run JSON:\n%s", out)
		}

		// Verify zero opmem mutations recorded
		if ledger, err := opmem.NewOperationalMemoryLedger(""); err == nil {
			events, err := ledger.QueryTimeline("", 10*time.Minute)
			if err == nil && len(events) != 0 {
				t.Errorf("expected zero opmem events during --dry-run, got %d: %+v", len(events), events)
			}
		}
	})

	t.Run("single-service up, down, and deploy --dry-run across docker and kubernetes", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}

		stub := &stubRuntimeEngine{
			name:      "docker",
			initErr:   errors.New("must not initialize daemon during dry-run"),
			deployErr: errors.New("must not deploy during dry-run"),
			stopErr:   errors.New("must not stop during dry-run"),
		}
		withStubRuntime(t, stub)

		// Single-service Docker up --dry-run (text + json)
		out, _, err := executeCLI(t, "up", "-i", "demo-service:preview", "--dry-run")
		if err != nil || !strings.Contains(out, "[DRY RUN]") || !strings.Contains(out, "demo-service") {
			t.Fatalf("single docker up --dry-run failed: err=%v out=%s", err, out)
		}
		resetGlobals(t)
		out, _, err = executeCLI(t, "up", "--dry-run", "--format", "json")
		if err != nil || !strings.Contains(out, `"runtime": "docker"`) || !strings.Contains(out, `"dryRun": true`) {
			t.Fatalf("single docker up --dry-run json failed: err=%v out=%s", err, out)
		}

		// Single-service Kubernetes up --dry-run
		resetGlobals(t)
		out, _, err = executeCLI(t, "-r", "kubernetes", "-n", "prod", "up", "--dry-run", "--format", "json")
		if err != nil || !strings.Contains(out, `"runtime": "kubernetes"`) || !strings.Contains(out, "Deployment/demo-service") {
			t.Fatalf("k8s up --dry-run failed: err=%v out=%s", err, out)
		}

		// Single-service Docker & Kubernetes down --dry-run
		resetGlobals(t)
		out, _, err = executeCLI(t, "down", "--dry-run")
		if err != nil || !strings.Contains(out, "skipper-demo-service-net") || !strings.Contains(out, "No resources were stopped or deleted") {
			t.Fatalf("single docker down --dry-run failed: err=%v out=%s", err, out)
		}
		resetGlobals(t)
		out, _, err = executeCLI(t, "-r", "kubernetes", "-n", "staging", "down", "--dry-run", "--format", "json")
		if err != nil || !strings.Contains(out, `"resourcesToStop"`) || !strings.Contains(out, "Deployment/demo-service") {
			t.Fatalf("k8s down --dry-run json failed: err=%v out=%s", err, out)
		}

		// deploy --dry-run runs policy check and skips rollout
		resetGlobals(t)
		out, _, err = executeCLI(t, "deploy", "--strategy", "blue-green", "--dry-run", "--format", "json")
		if err != nil || !strings.Contains(out, `"phase": "DryRun"`) || !strings.Contains(out, `"policyPassed": true`) {
			t.Fatalf("deploy --dry-run compliant failed: err=%v out=%s", err, out)
		}

		// Non-compliant spec is still blocked on deploy --dry-run
		resetGlobals(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleNonCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}
		_, _, err = executeCLI(t, "deploy", "--dry-run")
		if err == nil || !strings.Contains(err.Error(), "halted by platform governance policy") {
			t.Fatalf("expected governance block on deploy --dry-run, got: %v", err)
		}
	})

	t.Run("build --dry-run does not execute docker build or mutate skipper.yaml", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		specPath := filepath.Join(dir, "skipper.yaml")
		if err := os.WriteFile(specPath, []byte(sampleCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module example.com/dry\n\ngo 1.25\n"), 0644); err != nil {
			t.Fatal(err)
		}

		dockerBuildCalled := false
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			if name == "pack" {
				return errors.New("no pack")
			}
			dockerBuildCalled = true
			return errors.New("should not execute docker build")
		})

		out, _, err := executeCLI(t, "build", "-t", "demo-service:dry", "--save", "--dry-run", "--format", "json")
		if err != nil {
			t.Fatalf("single build --dry-run failed: %v\n%s", err, out)
		}
		if dockerBuildCalled {
			t.Fatal("docker build must not be called in --dry-run")
		}
		if !strings.Contains(out, `"dryRun": true`) || !strings.Contains(out, `"saved": false`) {
			t.Errorf("unexpected build --dry-run JSON:\n%s", out)
		}
		rawSpec, _ := os.ReadFile(specPath)
		if strings.Contains(string(rawSpec), "demo-service:dry") {
			t.Error("build --save --dry-run must not overwrite skipper.yaml")
		}

		// Compose build --dry-run
		resetGlobals(t)
		setupThreeTierDir(t)
		out, _, err = executeCLI(t, "build", "--dry-run")
		if err != nil || dockerBuildCalled {
			t.Fatalf("compose build --dry-run failed or executed build: err=%v out=%s", err, out)
		}
		if !strings.Contains(out, "[DRY RUN]") || !strings.Contains(out, "planned") || !strings.Contains(out, "skipped") {
			t.Errorf("unexpected compose build --dry-run text:\n%s", out)
		}
	})

	t.Run("local init and destroy --dry-run do not invoke kind", func(t *testing.T) {
		origKind := newKindManager
		newKindManager = func() *local.KindManager {
			t.Fatal("newKindManager must not be called in local --dry-run")
			return nil
		}
		t.Cleanup(func() { newKindManager = origKind })

		resetGlobals(t)
		out, _, err := executeCLI(t, "local", "init", "--name", "preview-dev", "--dry-run", "--format", "json")
		if err != nil || !strings.Contains(out, `"dryRun": true`) || !strings.Contains(out, "preview-dev") {
			t.Fatalf("local init --dry-run failed: err=%v out=%s", err, out)
		}

		resetGlobals(t)
		out, _, err = executeCLI(t, "local", "destroy", "--name", "preview-dev", "--dry-run")
		if err != nil || !strings.Contains(out, "cluster/preview-dev") || !strings.Contains(out, "No cluster was deleted") {
			t.Fatalf("local destroy --dry-run failed: err=%v out=%s", err, out)
		}
	})
}

func withFakeDiagEngine(t *testing.T, handler func(name string, args []string) composeExecStub) {
	t.Helper()
	orig := newContextGroundedEngine
	newContextGroundedEngine = func(ledger *opmem.OperationalMemoryLedger) *diagnostics.ContextGroundedEngine {
		eng := diagnostics.NewContextGroundedEngine(ledger)
		eng.SetExecCommand(func(ctx context.Context, name string, args ...string) *exec.Cmd {
			res := handler(name, args)
			cs := append([]string{"-test.run=TestComposeHelperProcess", "--", name}, args...)
			cmd := exec.CommandContext(ctx, os.Args[0], cs...)
			cmd.Env = append(os.Environ(),
				"GO_WANT_COMPOSE_HELPER=1",
				"COMPOSE_HELPER_STDOUT="+res.stdout,
				"COMPOSE_HELPER_STDERR="+res.stderr,
				fmt.Sprintf("COMPOSE_HELPER_EXIT=%d", res.exitCode),
			)
			return cmd
		})
		return eng
	}
	t.Cleanup(func() { newContextGroundedEngine = orig })
}

func TestCLIDogfoodRegressions(t *testing.T) {
	t.Run("BUG-1 and BUG-2: diagnose detects unhealthy container, supports --fail-on-findings, and errors on missing container", func(t *testing.T) {
		resetGlobals(t)
		chdirTemp(t)

		unhealthyInspect := `[{"Name":"/whistech-platform-frontend-1","State":{"Status":"running","Running":true,"ExitCode":0,"Health":{"Status":"unhealthy","FailingStreak":4,"Log":[{"ExitCode":1,"Output":"wget: can't connect to remote host: Connection refused\n"}]}}}]`
		withFakeDiagEngine(t, func(name string, args []string) composeExecStub {
			if len(args) >= 2 && args[0] == "inspect" && args[1] == "whistech-platform-frontend-1" {
				return composeExecStub{stdout: unhealthyInspect, exitCode: 0}
			}
			if len(args) >= 2 && args[0] == "inspect" {
				return composeExecStub{stderr: "Error: No such object: " + args[1] + "\n", exitCode: 1}
			}
			return composeExecStub{stdout: "nginx running\n", exitCode: 0}
		})

		// Unhealthy container in JSON mode
		out, _, err := executeCLI(t, "diagnose", "whistech-platform-frontend-1", "--format", "json")
		if err != nil {
			t.Fatalf("diagnose unhealthy failed: %v", err)
		}
		var findings []diagnostics.DiagnosticFinding
		if err := json.Unmarshal([]byte(out), &findings); err != nil {
			t.Fatalf("invalid JSON: %v\n%s", err, out)
		}
		if len(findings) == 0 || findings[0].DetectorName != "ContainerHealthDetector" {
			t.Fatalf("expected ContainerHealthDetector finding, got %+v", findings)
		}

		// --fail-on-findings returns non-zero while still emitting pure JSON
		resetGlobals(t)
		out, _, err = executeCLI(t, "diagnose", "whistech-platform-frontend-1", "--format", "json", "--fail-on-findings")
		if err == nil {
			t.Fatal("expected non-zero error with --fail-on-findings")
		}
		if err := json.Unmarshal([]byte(out), &findings); err != nil || len(findings) == 0 {
			t.Fatalf("expected valid JSON findings even with --fail-on-findings, got err=%v out=%s", err, out)
		}

		// Non-existent container returns error (never "0 ANOMALIES DETECTED")
		resetGlobals(t)
		out, _, err = executeCLI(t, "diagnose", "does-not-exist")
		if err == nil || !strings.Contains(err.Error(), "not found") {
			t.Fatalf("expected not found error, got err=%v out=%s", err, out)
		}
		if strings.Contains(out, "0 ANOMALIES DETECTED") {
			t.Errorf("must not print healthy message on missing container:\n%s", out)
		}
	})

	t.Run("BUG-3: build and build --discover succeed at depth 0 inside standalone service dir", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		_ = os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM node:20-alpine\nEXPOSE 3000\n"), 0644)
		_ = os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"name":"api"}`), 0644)

		out, _, err := executeCLI(t, "build", "--dry-run")
		if err != nil {
			t.Fatalf("depth-0 build --dry-run failed: %v\nout=%s", err, out)
		}
		if !strings.Contains(out, "Strategy: dockerfile") {
			t.Errorf("expected dockerfile strategy in depth-0 build output:\n%s", out)
		}

		resetGlobals(t)
		out, _, err = executeCLI(t, "build", "--discover", "--dry-run")
		if err != nil {
			t.Fatalf("depth-0 build --discover --dry-run failed: %v\nout=%s", err, out)
		}
		if !strings.Contains(out, "dockerfile") || !strings.Contains(out, "skipper up --discover") {
			t.Errorf("unexpected depth-0 discover output:\n%s", out)
		}
	})

	t.Run("BUG-4, BUG-5, BUG-6: multi-file --compose, override auto-merge, compose logs/diagnose, and up failure details", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		baseYAML := `name: whistech-platform
services:
  db:
    image: postgres:16.3-alpine3.20
  frontend:
    build: ./services/frontend
  nginx:
    image: nginx:1.27.0-alpine3.19
networks:
  backend:
`
		overrideYAML := `services:
  db:
    ports:
      - "5432:5432"
  frontend:
    ports:
      - "5173:5173"
`
		_ = os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte(baseYAML), 0644)
		_ = os.WriteFile(filepath.Join(dir, "docker-compose.override.yml"), []byte(overrideYAML), 0644)

		// Repeatable --compose merges base + override without dropping base
		out, _, err := executeCLI(t, "up", "--compose", "docker-compose.yml", "--compose", "docker-compose.override.yml", "--dry-run")
		if err != nil {
			t.Fatalf("multi-file compose up --dry-run failed: %v", err)
		}
		for _, want := range []string{"nginx", "postgres:16.3-alpine3.20", "whistech-platform_backend", "-f docker-compose.yml -f docker-compose.override.yml"} {
			if !strings.Contains(out, want) {
				t.Errorf("expected %q in multi-file compose dry-run output:\n%s", want, out)
			}
		}

		// Auto-detect merges base + override automatically
		resetGlobals(t)
		out, _, err = executeCLI(t, "up", "--dry-run")
		if err != nil {
			t.Fatalf("auto-detected compose up --dry-run failed: %v", err)
		}
		if !strings.Contains(out, "-f docker-compose.yml -f docker-compose.override.yml") {
			t.Errorf("expected auto-merged override file in command:\n%s", out)
		}

		// Compose logs resolves service name
		var calls [][]string
		psJSON := `[{"Name":"whistech-platform-frontend-1","Service":"frontend","Image":"whistech-platform-frontend","State":"running","Status":"Up 2 minutes (unhealthy)","Health":"unhealthy"}]`
		unhealthyInspect := `[{"Name":"/whistech-platform-frontend-1","State":{"Status":"running","Running":true,"ExitCode":0,"Health":{"Status":"unhealthy","FailingStreak":3,"Log":[{"ExitCode":1,"Output":"wget: can't connect to remote host: Connection refused\n"}]}}}]`
		withFakeComposeRunner(t, func(name string, args []string) composeExecStub {
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, " logs "):
				return composeExecStub{stdout: "frontend log line\n", exitCode: 0}
			case strings.Contains(joined, " ps "):
				return composeExecStub{stdout: psJSON, exitCode: 0}
			case len(args) > 0 && args[0] == "inspect":
				return composeExecStub{stdout: unhealthyInspect, exitCode: 0}
			case strings.Contains(joined, " up "):
				return composeExecStub{stderr: "dependency failed to start: container whistech-platform-frontend-1 is unhealthy\n", exitCode: 1}
			default:
				return composeExecStub{exitCode: 0}
			}
		}, &calls)

		resetGlobals(t)
		out, _, err = executeCLI(t, "logs", "--compose", "docker-compose.yml", "frontend", "--tail", "10")
		if err != nil || !strings.Contains(out, "frontend log line") {
			t.Fatalf("compose logs failed: err=%v out=%s", err, out)
		}

		// Compose diagnose resolves service name -> container name
		withFakeDiagEngine(t, func(name string, args []string) composeExecStub {
			if len(args) >= 2 && args[0] == "inspect" && args[1] == "whistech-platform-frontend-1" {
				return composeExecStub{stdout: unhealthyInspect, exitCode: 0}
			}
			return composeExecStub{stdout: "nginx running\n", exitCode: 0}
		})
		resetGlobals(t)
		out, _, err = executeCLI(t, "diagnose", "--compose", "docker-compose.yml", "frontend", "--format", "json")
		if err != nil || !strings.Contains(out, "ContainerHealthDetector") {
			t.Fatalf("compose diagnose failed: err=%v out=%s", err, out)
		}

		// BUG-6: failed compose up prints healthcheck failure summary to stderr
		resetGlobals(t)
		_, stderr, err := executeCLI(t, "up", "--compose", "docker-compose.yml")
		if err == nil {
			t.Fatal("expected compose up failure")
		}
		if !strings.Contains(stderr, "Startup failure details") || !strings.Contains(stderr, "Connection refused") {
			t.Errorf("expected startup failure details on stderr, got:\n%s", stderr)
		}
	})

	t.Run("BUG-7: up --discover --dry-run and down --discover --dry-run work symmetrically", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		_ = os.MkdirAll(filepath.Join(dir, "services", "api"), 0755)
		_ = os.MkdirAll(filepath.Join(dir, "services", "frontend"), 0755)
		_ = os.WriteFile(filepath.Join(dir, "services", "api", "Dockerfile"), []byte("FROM node:20-alpine\nEXPOSE 8080\n"), 0644)
		_ = os.WriteFile(filepath.Join(dir, "services", "frontend", "Dockerfile"), []byte("FROM nginx:alpine\nEXPOSE 8080\n"), 0644)

		out, _, err := executeCLI(t, "up", "--discover", "--dry-run")
		if err != nil {
			t.Fatalf("up --discover --dry-run failed: %v\nout=%s", err, out)
		}
		if !strings.Contains(out, "services-api") || !strings.Contains(out, "services-frontend") || !strings.Contains(out, "8080->8080") || !strings.Contains(out, "8081->8080") {
			t.Errorf("expected both discovered services with non-colliding host ports:\n%s", out)
		}

		resetGlobals(t)
		out, _, err = executeCLI(t, "down", "--discover", "--dry-run")
		if err != nil {
			t.Fatalf("down --discover --dry-run failed: %v\nout=%s", err, out)
		}
		if !strings.Contains(out, "services-api") || !strings.Contains(out, "services-frontend") {
			t.Errorf("expected both discovered services in down --discover --dry-run:\n%s", out)
		}
	})
}

func TestMCPConfigSkillAndNoCacheCLI(t *testing.T) {
	t.Run("mcp config prints valid OpenCode and Claude snippets and merges --write cleanly", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)

		out, _, err := executeCLI(t, "mcp", "config", "--client", "opencode")
		if err != nil {
			t.Fatalf("mcp config opencode failed: %v", err)
		}
		if !strings.Contains(out, `"type": "local"`) || !strings.Contains(out, `"https://opencode.ai/config.json"`) {
			t.Errorf("unexpected opencode config output:\n%s", out)
		}

		resetGlobals(t)
		out, _, err = executeCLI(t, "mcp", "config", "--client", "claude")
		if err != nil {
			t.Fatalf("mcp config claude failed: %v", err)
		}
		if !strings.Contains(out, `"mcpServers"`) || !strings.Contains(out, `"args"`) {
			t.Errorf("unexpected claude config output:\n%s", out)
		}

		// Pre-populate opencode.json with another MCP server and extra setting, then merge --write
		existing := `{
  "theme": "tokyonight",
  "mcp": {
    "context7": {
      "type": "local",
      "command": ["npx", "-y", "@upstash/context7-mcp"],
      "enabled": true
    }
  }
}`
		cfgPath := filepath.Join(dir, "opencode.json")
		if err := os.WriteFile(cfgPath, []byte(existing), 0644); err != nil {
			t.Fatal(err)
		}

		resetGlobals(t)
		out, _, err = executeCLI(t, "mcp", "config", "--client", "opencode", "--write")
		if err != nil {
			t.Fatalf("mcp config --write failed: %v\nout=%s", err, out)
		}
		mergedBytes, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		var merged map[string]interface{}
		if err := json.Unmarshal(mergedBytes, &merged); err != nil {
			t.Fatalf("merged opencode.json invalid JSON: %v\n%s", err, string(mergedBytes))
		}
		if merged["theme"] != "tokyonight" {
			t.Errorf("expected existing 'theme' preserved, got %v", merged["theme"])
		}
		mcpMap, ok := merged["mcp"].(map[string]interface{})
		if !ok || mcpMap["context7"] == nil || mcpMap["skipper"] == nil {
			t.Errorf("expected both 'context7' and 'skipper' preserved in mcp map, got %+v", merged["mcp"])
		}
	})

	t.Run("mcp config supports vscode, antigravity, windsurf, and codex default --write paths", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		tmpHome := t.TempDir()
		t.Setenv("USERPROFILE", tmpHome)
		t.Setenv("HOME", tmpHome)

		// 1. VS Code: print + merge into .vscode/mcp.json under "servers"
		out, _, err := executeCLI(t, "mcp", "config", "--client", "vscode")
		if err != nil {
			t.Fatalf("mcp config vscode failed: %v", err)
		}
		if !strings.Contains(out, `"servers"`) || !strings.Contains(out, `"type": "stdio"`) {
			t.Errorf("unexpected vscode config output:\n%s", out)
		}
		vsPath := filepath.Join(dir, ".vscode", "mcp.json")
		if err := os.MkdirAll(filepath.Dir(vsPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vsPath, []byte(`{"servers":{"other":{"type":"stdio","command":"npx"}}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		resetGlobals(t)
		if _, _, err := executeCLI(t, "mcp", "config", "--client", "vscode", "--write"); err != nil {
			t.Fatalf("mcp config vscode --write failed: %v", err)
		}
		vsRaw, err := os.ReadFile(vsPath)
		if err != nil {
			t.Fatal(err)
		}
		var vsJSON map[string]interface{}
		if err := json.Unmarshal(vsRaw, &vsJSON); err != nil {
			t.Fatalf("invalid vscode mcp.json: %v", err)
		}
		servers, ok := vsJSON["servers"].(map[string]interface{})
		if !ok || servers["other"] == nil || servers["skipper"] == nil {
			t.Errorf("expected both 'other' and 'skipper' in vscode servers: %+v", vsJSON["servers"])
		}

		// 2. Antigravity: default path ~/.gemini/config/mcp_config.json
		resetGlobals(t)
		if _, _, err := executeCLI(t, "mcp", "config", "--client", "antigravity", "--write"); err != nil {
			t.Fatalf("mcp config antigravity --write failed: %v", err)
		}
		agyPath := filepath.Join(tmpHome, ".gemini", "config", "mcp_config.json")
		agyRaw, err := os.ReadFile(agyPath)
		if err != nil {
			t.Fatalf("expected antigravity config at %s: %v", agyPath, err)
		}
		var agyJSON map[string]interface{}
		if err := json.Unmarshal(agyRaw, &agyJSON); err != nil {
			t.Fatalf("invalid antigravity mcp_config.json: %v", err)
		}
		if agyServers, ok := agyJSON["mcpServers"].(map[string]interface{}); !ok || agyServers["skipper"] == nil {
			t.Errorf("expected mcpServers.skipper in antigravity config: %+v", agyJSON)
		}

		// 3. Windsurf: default path ~/.codeium/windsurf/mcp_config.json
		resetGlobals(t)
		if _, _, err := executeCLI(t, "mcp", "config", "--client", "windsurf", "--write"); err != nil {
			t.Fatalf("mcp config windsurf --write failed: %v", err)
		}
		wsPath := filepath.Join(tmpHome, ".codeium", "windsurf", "mcp_config.json")
		if _, err := os.Stat(wsPath); err != nil {
			t.Fatalf("expected windsurf config at %s: %v", wsPath, err)
		}

		// 4. Codex: print + TOML append + idempotent update
		resetGlobals(t)
		out, _, err = executeCLI(t, "mcp", "config", "--client", "codex")
		if err != nil {
			t.Fatalf("mcp config codex failed: %v", err)
		}
		if !strings.Contains(out, `[mcp_servers.skipper]`) || !strings.Contains(out, `args = ["mcp"]`) {
			t.Errorf("unexpected codex config output:\n%s", out)
		}
		codexPath := filepath.Join(tmpHome, ".codex", "config.toml")
		if err := os.MkdirAll(filepath.Dir(codexPath), 0o755); err != nil {
			t.Fatal(err)
		}
		existingToml := "model = \"gpt-5\"\n\n[mcp_servers.other]\ncommand = \"other-mcp\"\n"
		if err := os.WriteFile(codexPath, []byte(existingToml), 0o644); err != nil {
			t.Fatal(err)
		}
		resetGlobals(t)
		if _, _, err := executeCLI(t, "mcp", "config", "--client", "codex", "--write"); err != nil {
			t.Fatalf("mcp config codex --write append failed: %v", err)
		}
		resetGlobals(t)
		if _, _, err := executeCLI(t, "mcp", "config", "--client", "codex", "--write", "--binary", `C:\tools\skipper.exe`); err != nil {
			t.Fatalf("mcp config codex --write update failed: %v", err)
		}
		codexRaw, err := os.ReadFile(codexPath)
		if err != nil {
			t.Fatal(err)
		}
		codexStr := string(codexRaw)
		if strings.Count(codexStr, "[mcp_servers.skipper]") != 1 {
			t.Errorf("expected exactly 1 [mcp_servers.skipper] section, got:\n%s", codexStr)
		}
		if !strings.Contains(codexStr, "[mcp_servers.other]") || !strings.Contains(codexStr, `C:\\tools\\skipper.exe`) {
			t.Errorf("expected preserved [mcp_servers.other] and updated binary path, got:\n%s", codexStr)
		}
	})

	t.Run("mcp skill prints embedded SKILL.md and writes --out", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)

		out, _, err := executeCLI(t, "mcp", "skill")
		if err != nil {
			t.Fatalf("mcp skill failed: %v", err)
		}
		if !strings.HasPrefix(out, "---") || !strings.Contains(out, "name: skipper") {
			t.Errorf("unexpected mcp skill output:\n%s", out)
		}

		skillOut := filepath.Join(dir, ".agents", "skills", "skipper", "SKILL.md")
		resetGlobals(t)
		_, _, err = executeCLI(t, "mcp", "skill", "--out", skillOut)
		if err != nil {
			t.Fatalf("mcp skill --out failed: %v", err)
		}
		written, err := os.ReadFile(skillOut)
		if err != nil || !strings.Contains(string(written), "name: skipper") {
			t.Fatalf("expected skill written to %s, err=%v", skillOut, err)
		}
	})

	t.Run("build --no-cache and up --build --no-cache --dry-run", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		_ = os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM node:22-alpine\n"), 0644)

		out, _, err := executeCLI(t, "build", "--no-cache", "--dry-run")
		if err != nil {
			t.Fatalf("build --no-cache --dry-run failed: %v\nout=%s", err, out)
		}
		if !strings.Contains(out, "--no-cache") {
			t.Errorf("expected --no-cache in build --dry-run command:\n%s", out)
		}

		resetGlobals(t)
		_ = os.Remove(filepath.Join(dir, "Dockerfile"))
		_ = os.WriteFile(filepath.Join(dir, "docker-compose.yml"), []byte("services:\n  api:\n    build: ./services/api\n"), 0644)

		out, _, err = executeCLI(t, "up", "--build", "--no-cache", "--dry-run")
		if err != nil {
			t.Fatalf("up --build --no-cache --dry-run failed: %v\nout=%s", err, out)
		}
		if !strings.Contains(out, "build --no-cache") || !strings.Contains(out, "--force-recreate") {
			t.Errorf("expected build --no-cache and --force-recreate in up --dry-run:\n%s", out)
		}
	})
}

func TestMilestone2DRegressions(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("USERPROFILE", tmpHome)
	t.Setenv("HOME", tmpHome)

	t.Run("compose up --build and --no-cache synthesize missing Dockerfiles and fail fast on build error", func(t *testing.T) {
		resetGlobals(t)
		dir := setupThreeTierDir(t)
		projName := filepath.Base(dir)

		var builderCmds [][]string
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			if name == "pack" {
				return errors.New("no pack")
			}
			builderCmds = append(builderCmds, append([]string{name}, args...))
			return nil
		})

		var composeCalls [][]string
		withFakeComposeRunner(t, func(name string, args []string) composeExecStub {
			return composeExecStub{stdout: ""}
		}, &composeCalls)

		// up --no-cache with missing backend/Dockerfile uses Skipper builder with --no-cache, skips runner.Build, and passes --force-recreate
		out, _, err := executeCLI(t, "up", "--no-cache")
		if err != nil {
			t.Fatalf("up --no-cache failed: %v\n%s", err, out)
		}
		if len(builderCmds) != 2 {
			t.Fatalf("expected 2 builder invocations, got %v", builderCmds)
		}
		for _, bc := range builderCmds {
			joined := strings.Join(bc, " ")
			if !strings.Contains(joined, "--no-cache") {
				t.Errorf("expected --no-cache in builder command: %s", joined)
			}
		}
		if !strings.Contains(strings.Join(builderCmds[0], " "), projName+"-backend:latest") && !strings.Contains(strings.Join(builderCmds[1], " "), projName+"-backend:latest") {
			t.Errorf("expected default image tag %s-backend:latest in builder commands: %v", projName, builderCmds)
		}
		for _, cc := range composeCalls {
			joined := strings.Join(cc, " ")
			if strings.Contains(joined, " build") {
				t.Errorf("did not expect docker compose build call when Skipper builder ran: %v", cc)
			}
		}
		if len(composeCalls) == 0 || !strings.Contains(strings.Join(composeCalls[0], " "), "up -d --force-recreate") || strings.Contains(strings.Join(composeCalls[0], " "), "--build") {
			t.Errorf("expected compose up -d --force-recreate without --build, got: %v", composeCalls)
		}

		// Failing build fails fast before runner.Up is called
		resetGlobals(t)
		composeCalls = nil
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			if name == "pack" {
				return errors.New("no pack")
			}
			return errors.New("build boom")
		})
		_, _, err = executeCLI(t, "up", "--build")
		if err == nil || !strings.Contains(err.Error(), "build failed for compose service") {
			t.Fatalf("expected compose build failure, got: %v", err)
		}
		if len(composeCalls) != 0 {
			t.Errorf("expected 0 compose calls when builder fails, got: %v", composeCalls)
		}

		// When all buildable services have Dockerfiles on disk, preserve standard runner.Build / compose up --build flow
		resetGlobals(t)
		_ = os.WriteFile(filepath.Join(dir, "backend", "Dockerfile"), []byte("FROM golang:1.25-alpine\n"), 0644)
		builderCalled := false
		withFakeBuilder(t, func(ctx context.Context, stdin io.Reader, stdout, stderr io.Writer, name string, args ...string) error {
			builderCalled = true
			return nil
		})
		composeCalls = nil
		out, _, err = executeCLI(t, "up", "--build")
		if err != nil {
			t.Fatalf("standard compose up --build failed: %v\n%s", err, out)
		}
		if builderCalled {
			t.Error("expected Skipper builder NOT to run when all Dockerfiles exist on disk")
		}
		if len(composeCalls) == 0 || !strings.Contains(strings.Join(composeCalls[0], " "), "up -d --build") {
			t.Errorf("expected standard docker compose up -d --build, got: %v", composeCalls)
		}
	})

	t.Run("zero-config depth-0 symmetry for logs and diagnose in Dockerfile dir", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		expectedName := filepath.Base(dir)
		_ = os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM nginx:alpine\nEXPOSE 80\n"), 0644)

		stub := &stubRuntimeEngine{name: "docker", logText: "depth0-log-line\n"}
		withStubRuntime(t, stub)

		out, _, err := executeCLI(t, "logs", "--tail", "5")
		if err != nil {
			t.Fatalf("depth-0 logs failed: %v\n%s", err, out)
		}
		if !strings.Contains(out, "depth0-log-line") || stub.lastTarget != expectedName {
			t.Errorf("expected logs for %q with depth0-log-line, got target=%q out=%q", expectedName, stub.lastTarget, out)
		}

		// diagnose resolves depth-0 workload name
		var inspectedTarget string
		withFakeDiagEngine(t, func(name string, args []string) composeExecStub {
			if len(args) >= 2 && args[0] == "inspect" {
				inspectedTarget = args[1]
				return composeExecStub{stdout: `[{"Name":"/` + expectedName + `","State":{"Status":"running","Running":true}}]`, exitCode: 0}
			}
			return composeExecStub{stdout: "ok\n", exitCode: 0}
		})
		resetGlobals(t)
		out, _, err = executeCLI(t, "diagnose", "--format", "json")
		if err != nil {
			t.Fatalf("depth-0 diagnose failed: %v\n%s", err, out)
		}
		if inspectedTarget != expectedName {
			t.Errorf("expected diagnose to inspect %q, got %q", expectedName, inspectedTarget)
		}

		// kubernetes runtime still requires workload name when no skipper.yaml exists
		resetGlobals(t)
		_, _, err = executeCLI(t, "-r", "kubernetes", "logs")
		if err == nil || !strings.Contains(err.Error(), "workload name required") {
			t.Fatalf("expected workload name required for kubernetes logs without config, got: %v", err)
		}
	})

	t.Run("secret sync rejects push/pull for non-vault providers with explicit guidance", func(t *testing.T) {
		for _, tc := range []struct {
			provider  string
			direction string
		}{
			{"aws", "push"},
			{"aws", "pull"},
			{"gcp", "push"},
			{"gcp", "pull"},
		} {
			resetGlobals(t)
			_, _, err := executeCLI(t, "secret", "sync", "--provider", tc.provider, "--direction", tc.direction)
			want := fmt.Sprintf("--direction %s is only supported with --provider vault (use --external-secret / --direction manifest for %s)", tc.direction, tc.provider)
			if err == nil || err.Error() != want {
				t.Fatalf("expected %q for %s/%s, got: %v", want, tc.provider, tc.direction, err)
			}
		}
	})

	t.Run("runDiscoverUp cleans up started containers and created network on subsequent Deploy failure", func(t *testing.T) {
		resetGlobals(t)
		dir := chdirTemp(t)
		_ = os.MkdirAll(filepath.Join(dir, "api"), 0755)
		_ = os.MkdirAll(filepath.Join(dir, "web"), 0755)
		_ = os.WriteFile(filepath.Join(dir, "api", "Dockerfile"), []byte("FROM alpine\nEXPOSE 8080\n"), 0644)
		_ = os.WriteFile(filepath.Join(dir, "web", "Dockerfile"), []byte("FROM nginx:alpine\nEXPOSE 80\n"), 0644)

		var netCmds [][]string
		origExec := discoverExecCommand
		discoverExecCommand = func(ctx context.Context, name string, args ...string) *exec.Cmd {
			netCmds = append(netCmds, append([]string{name}, args...))
			cs := append([]string{"-test.run=TestComposeHelperProcess", "--", name}, args...)
			cmd := exec.CommandContext(ctx, os.Args[0], cs...)
			cmd.Env = append(os.Environ(), "GO_WANT_COMPOSE_HELPER=1", "COMPOSE_HELPER_EXIT=0")
			return cmd
		}
		t.Cleanup(func() { discoverExecCommand = origExec })

		projName := filepath.Base(dir)
		deployCount := 0
		stub := &stubRuntimeEngine{
			name: "docker",
			deployFn: func(ctx context.Context, spec *config.AppSpec) (*runtime.WorkloadStatus, error) {
				deployCount++
				if deployCount == 2 {
					return nil, errors.New("port already allocated")
				}
				return &runtime.WorkloadStatus{
					Name:      spec.Name,
					Target:    "docker",
					State:     "Running",
					Replicas:  1,
					Available: 1,
				}, nil
			},
		}
		withStubRuntime(t, stub)

		_, _, err := executeCLI(t, "up", "--discover")
		if err == nil || !strings.Contains(err.Error(), "port already allocated") {
			t.Fatalf("expected second service deploy failure, got: %v", err)
		}
		expectedFirst := projName + "-api"
		if len(stub.stopped) != 1 || stub.stopped[0] != expectedFirst {
			t.Errorf("expected Stop(%q) cleanup on failure, got stopped=%v", expectedFirst, stub.stopped)
		}
		expectedNet := runtime.DockerNetworkName(projName)
		foundRM := false
		for _, c := range netCmds {
			if strings.Join(c, " ") == "docker network rm "+expectedNet {
				foundRM = true
			}
		}
		if !foundRM {
			t.Errorf("expected docker network rm %s on failure, got network cmds: %v", expectedNet, netCmds)
		}
	})

	t.Run("kubernetes deploy wires RollbackFunc when unstubbed and preserves stubbed deploy auto-rollback", func(t *testing.T) {
		resetGlobals(t)
		stub := &stubRuntimeEngine{name: "kubernetes", statusState: "Degraded"}

		targetRuntime = "docker"
		if ctrl := buildDeployController(stub, nil); ctrl.RollbackFunc != nil {
			t.Error("expected RollbackFunc to be nil for docker runtime")
		}

		targetRuntime = "kubernetes"
		runtimeAdapterFactory = nil
		if ctrl := buildDeployController(stub, nil); ctrl.RollbackFunc == nil {
			t.Error("expected RollbackFunc to be wired for kubernetes runtime when runtimeAdapterFactory is nil")
		}

		dir := chdirTemp(t)
		if err := os.WriteFile(filepath.Join(dir, "skipper.yaml"), []byte(sampleCompliantSpec), 0644); err != nil {
			t.Fatal(err)
		}
		withStubRuntime(t, stub)
		resetGlobals(t)
		out, _, err := executeCLI(t, "-r", "kubernetes", "-n", "prod", "deploy", "--format", "json")
		if err != nil {
			t.Fatalf("stubbed kubernetes deploy failed: %v\nout=%s", err, out)
		}
		if !strings.Contains(out, `"Phase": "RolledBack"`) {
			t.Errorf("expected RolledBack phase from stubbed deploy, got:\n%s", out)
		}
	})
}
