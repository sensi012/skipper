package security

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSBOMFormat(t *testing.T) {
	tests := []struct {
		in      string
		want    SBOMFormat
		wantErr bool
	}{
		{"", FormatCycloneDX, false},
		{"cyclonedx", FormatCycloneDX, false},
		{"cyclonedx-json", FormatCycloneDX, false},
		{"CycloneDX", FormatCycloneDX, false},
		{"spdx", FormatSPDX, false},
		{"spdx-json", FormatSPDX, false},
		{"SPDX", FormatSPDX, false},
		{"xml", "", true},
	}

	for _, tc := range tests {
		got, err := ParseSBOMFormat(tc.in)
		if (err != nil) != tc.wantErr {
			t.Fatalf("ParseSBOMFormat(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
		}
		if got != tc.want {
			t.Fatalf("ParseSBOMFormat(%q)=%q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSBOMGenerator_NativeFallbackDirectory(t *testing.T) {
	dir := t.TempDir()

	goMod := `module example.com/orders

go 1.22

require github.com/spf13/cobra v1.8.0

require (
	gopkg.in/yaml.v3 v3.0.1 // indirect
	github.com/fsnotify/fsnotify v1.7.0
)
`
	pkgJSON := `{
  "name": "web-ui",
  "dependencies": {
    "react": "^18.2.0"
  },
  "devDependencies": {
    "vitest": "~1.6.0"
  }
}`
	reqTxt := `# comment
flask==3.0.2
requests>=2.31.0
-r extra.txt
gunicorn
`
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goMod), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(pkgJSON), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "requirements.txt"), []byte(reqTxt), 0644); err != nil {
		t.Fatal(err)
	}

	gen := &SBOMGenerator{
		runCmd: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return nil, errors.New("tool not installed")
		},
	}

	t.Run("CycloneDX 1.5 with file output", func(t *testing.T) {
		outFile := filepath.Join(t.TempDir(), "nested", "sbom.cdx.json")
		report, err := gen.Generate(context.Background(), SBOMOptions{
			Target:     dir,
			Format:     FormatCycloneDX,
			OutputPath: outFile,
		})
		if err != nil {
			t.Fatalf("Generate failed: %v", err)
		}
		if report.Tool != "skipper-native" || report.Format != FormatCycloneDX {
			t.Fatalf("unexpected report header: %+v", report)
		}
		// 3 go + 2 npm + 3 pypi = 8 components
		if report.ComponentCount != 8 {
			t.Fatalf("expected 8 components, got %d", report.ComponentCount)
		}
		if !json.Valid(report.Document) {
			t.Fatalf("generated document is not valid JSON")
		}

		var doc struct {
			BOMFormat   string `json:"bomFormat"`
			SpecVersion string `json:"specVersion"`
			Components  []struct {
				Name    string `json:"name"`
				Version string `json:"version"`
				PURL    string `json:"purl"`
			} `json:"components"`
		}
		if err := json.Unmarshal(report.Document, &doc); err != nil {
			t.Fatalf("unmarshal CycloneDX: %v", err)
		}
		if doc.BOMFormat != "CycloneDX" || doc.SpecVersion != "1.5" || len(doc.Components) != 8 {
			t.Fatalf("unexpected CycloneDX structure: format=%s spec=%s len=%d", doc.BOMFormat, doc.SpecVersion, len(doc.Components))
		}

		written, err := os.ReadFile(outFile)
		if err != nil || string(written) != string(report.Document) {
			t.Fatalf("expected SBOM written to %s, err=%v", outFile, err)
		}
	})

	t.Run("SPDX 2.3", func(t *testing.T) {
		report, err := gen.Generate(context.Background(), SBOMOptions{
			Target: dir,
			Format: "spdx",
		})
		if err != nil {
			t.Fatalf("Generate SPDX failed: %v", err)
		}
		if report.Format != FormatSPDX || report.ComponentCount != 8 {
			t.Fatalf("unexpected SPDX report: format=%s count=%d", report.Format, report.ComponentCount)
		}
		var doc struct {
			SPDXVersion string `json:"spdxVersion"`
			DataLicense string `json:"dataLicense"`
			Packages    []struct {
				SPDXID      string `json:"SPDXID"`
				Name        string `json:"name"`
				VersionInfo string `json:"versionInfo"`
			} `json:"packages"`
		}
		if err := json.Unmarshal(report.Document, &doc); err != nil {
			t.Fatalf("unmarshal SPDX: %v", err)
		}
		if doc.SPDXVersion != "SPDX-2.3" || doc.DataLicense != "CC0-1.0" || len(doc.Packages) != 8 {
			t.Fatalf("unexpected SPDX doc: %+v", doc)
		}
	})
}

func TestSBOMGenerator_NativeFallbackOCIImage(t *testing.T) {
	gen := &SBOMGenerator{
		runCmd: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return nil, errors.New("not installed")
		},
	}

	report, err := gen.Generate(context.Background(), SBOMOptions{
		Target: "ghcr.io/acme/payments:v2.1.0",
		Format: FormatCycloneDX,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if report.ComponentCount != 1 || report.Tool != "skipper-native" {
		t.Fatalf("unexpected OCI report: %+v", report)
	}
	if !strings.Contains(string(report.Document), "pkg:oci/ghcr.io/acme/payments@v2.1.0") {
		t.Fatalf("expected OCI PURL in SBOM, got:\n%s", string(report.Document))
	}

	// Digest reference
	name, ver := parseImageRef("ghcr.io/acme/app@sha256:abcdef")
	if name != "ghcr.io/acme/app" || ver != "sha256:abcdef" {
		t.Fatalf("unexpected digest parse: %s %s", name, ver)
	}
	// Bare image without tag
	name, ver = parseImageRef("alpine")
	if name != "alpine" || ver != "latest" {
		t.Fatalf("unexpected bare image parse: %s %s", name, ver)
	}
}

func TestSBOMGenerator_ExternalTools(t *testing.T) {
	t.Run("syft preferred when available", func(t *testing.T) {
		syftOut := `{"bomFormat":"CycloneDX","specVersion":"1.5","components":[{"name":"a"},{"name":"b"}]}`
		gen := &SBOMGenerator{
			runCmd: func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if name == "syft" && args[0] == "version" {
					return []byte("syft 1.0.0"), nil
				}
				if name == "syft" {
					return []byte(syftOut), nil
				}
				return nil, errors.New("unexpected")
			},
		}

		report, err := gen.Generate(context.Background(), SBOMOptions{Target: "alpine:3.19", Format: FormatCycloneDX})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if report.Tool != "syft" || report.ComponentCount != 2 {
			t.Fatalf("expected syft with 2 components, got %+v", report)
		}
	})

	t.Run("docker sbom used when syft absent", func(t *testing.T) {
		spdxOut := `{"spdxVersion":"SPDX-2.3","packages":[{"name":"busybox"}]}`
		gen := &SBOMGenerator{
			runCmd: func(ctx context.Context, name string, args ...string) ([]byte, error) {
				if name == "syft" {
					return nil, errors.New("syft not found")
				}
				if name == "docker" && len(args) >= 2 && args[1] == "--version" {
					return []byte("0.6.0"), nil
				}
				return []byte(spdxOut), nil
			},
		}

		report, err := gen.Generate(context.Background(), SBOMOptions{Target: "alpine:3.19", Format: FormatSPDX})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if report.Tool != "docker-sbom" || report.ComponentCount != 1 {
			t.Fatalf("expected docker-sbom with 1 package, got %+v", report)
		}
	})

	t.Run("canceled context and invalid format return errors", func(t *testing.T) {
		gen := NewSBOMGenerator()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := gen.Generate(ctx, SBOMOptions{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if _, err := gen.Generate(context.Background(), SBOMOptions{Format: "invalid"}); err == nil {
			t.Fatal("expected error for invalid format")
		}
		if _, err := gen.Generate(context.Background(), SBOMOptions{Target: "--output=/etc/passwd"}); err == nil {
			t.Fatal("expected error for flag-injection target starting with '-'")
		}
		if _, err := gen.Generate(context.Background(), SBOMOptions{Target: "app\n--bad"}); err == nil {
			t.Fatal("expected error for target with control chars")
		}
		if _, err := gen.Generate(context.Background(), SBOMOptions{Target: ".", OutputPath: "bad\x00path.json"}); err == nil {
			t.Fatal("expected error for OutputPath with null byte")
		}
	})
}

func TestSBOMGenerator_PyprojectToml(t *testing.T) {
	noToolsGen := &SBOMGenerator{
		runCmd: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return nil, errors.New("tool not installed")
		},
	}

	t.Run("PEP 621 inline dependencies", func(t *testing.T) {
		dir := t.TempDir()
		pyproject := `[project]
name = "inline-svc"
version = "0.1.0"
dependencies = ["fastapi>=0.110.0", "uvicorn[standard]==0.27.1", "requests"] # inline comment
`
		if err := os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte(pyproject), 0644); err != nil {
			t.Fatal(err)
		}

		report, err := noToolsGen.Generate(context.Background(), SBOMOptions{
			Target: dir,
			Format: FormatCycloneDX,
		})
		if err != nil {
			t.Fatalf("Generate failed: %v", err)
		}
		if report.Tool != "skipper-native" || report.ComponentCount != 3 {
			t.Fatalf("expected 3 components via skipper-native, got tool=%s count=%d", report.Tool, report.ComponentCount)
		}
		docStr := string(report.Document)
		for _, wantPURL := range []string{
			"pkg:pypi/fastapi@0.110.0",
			"pkg:pypi/uvicorn@0.27.1",
			"pkg:pypi/requests@unknown",
		} {
			if !strings.Contains(docStr, wantPURL) {
				t.Errorf("expected PURL %q in SBOM:\n%s", wantPURL, docStr)
			}
		}
	})

	t.Run("PEP 621 multiline dependencies with comments, extras, and all operators", func(t *testing.T) {
		dir := t.TempDir()
		pyproject := `[project]
name = "orders-api"
requires-python = ">=3.12"
dynamic = ["version"]
dependencies = [
    "flask==3.0.2", # exact pin
    "httpx>=0.27.0,<1.0",
    "urllib3<=2.2.1",
    'pydantic~=2.6.0',
    "click!=8.1.0",
    "attrs>23.1.0",
    "typing-extensions<5.0",
    'gunicorn[gthread,gevent]>=21.2.0; python_version >= "3.10"',
    # "ignored-commented-pkg==9.9.9",
    "boto3", # trailing comment with ] bracket
]

[build-system]
requires = ["setuptools>=68"]
`
		comps, err := parsePyprojectToml(filepath.Join(dir, "pyproject.toml"))
		if err == nil {
			t.Fatal("expected error for missing pyproject.toml")
		}
		if err := os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte(pyproject), 0644); err != nil {
			t.Fatal(err)
		}

		comps, err = parsePyprojectToml(filepath.Join(dir, "pyproject.toml"))
		if err != nil {
			t.Fatalf("parsePyprojectToml failed: %v", err)
		}

		got := make(map[string]SBOMComponent, len(comps))
		for _, c := range comps {
			if c.Ecosystem != "pypi" || c.Type != "library" {
				t.Fatalf("unexpected ecosystem/type on %+v", c)
			}
			got[c.Name] = c
		}

		if _, exists := got["ignored-commented-pkg"]; exists {
			t.Fatalf("commented dependency should not be parsed: %+v", got["ignored-commented-pkg"])
		}
		if _, exists := got["setuptools"]; exists {
			t.Fatalf("build-system requires should not be parsed as project dependency")
		}
		if _, exists := got["version"]; exists {
			t.Fatalf("project.dynamic should not be parsed as dependency")
		}

		want := map[string]string{
			"flask":             "3.0.2",
			"httpx":             "0.27.0",
			"urllib3":           "2.2.1",
			"pydantic":          "2.6.0",
			"click":             "8.1.0",
			"attrs":             "23.1.0",
			"typing-extensions": "5.0",
			"gunicorn":          "21.2.0",
			"boto3":             "unknown",
		}
		if len(got) != len(want) {
			t.Fatalf("expected %d components, got %d: %+v", len(want), len(got), got)
		}
		for name, wantVer := range want {
			c, ok := got[name]
			if !ok {
				t.Fatalf("missing component %q in %+v", name, got)
			}
			wantPURL := "pkg:pypi/" + name + "@" + wantVer
			if c.Version != wantVer || c.PURL != wantPURL {
				t.Errorf("component %q = (ver=%q, purl=%q), want (ver=%q, purl=%q)", name, c.Version, c.PURL, wantVer, wantPURL)
			}
		}
	})

	t.Run("Poetry dependencies ignore python and parse string/table specs", func(t *testing.T) {
		dir := t.TempDir()
		pyproject := `[tool.poetry]
name = "poetry-svc"
version = "0.1.0"

[tool.poetry.dependencies]
python = "^3.12"
fastapi = "^0.110.0"
pydantic = "~2.6.1"
uvicorn = {extras = ["standard"], version = "^0.27.1"}
httpx = ">=0.25.0, <0.28.0"
requests = "*"
local-pkg = {path = "../local-pkg"}
`
		if err := os.WriteFile(filepath.Join(dir, "pyproject.toml"), []byte(pyproject), 0644); err != nil {
			t.Fatal(err)
		}

		report, err := noToolsGen.Generate(context.Background(), SBOMOptions{
			Target: dir,
			Format: FormatCycloneDX,
		})
		if err != nil {
			t.Fatalf("Generate failed: %v", err)
		}
		if report.ComponentCount != 6 {
			t.Fatalf("expected 6 Poetry components (excluding python), got %d", report.ComponentCount)
		}
		docStr := string(report.Document)
		if strings.Contains(docStr, "pkg:pypi/python@") {
			t.Fatalf("python runtime constraint must be ignored:\n%s", docStr)
		}
		for _, wantPURL := range []string{
			"pkg:pypi/fastapi@0.110.0",
			"pkg:pypi/pydantic@2.6.1",
			"pkg:pypi/uvicorn@0.27.1",
			"pkg:pypi/httpx@0.25.0",
			"pkg:pypi/requests@unknown",
			"pkg:pypi/local-pkg@unknown",
		} {
			if !strings.Contains(docStr, wantPURL) {
				t.Errorf("expected PURL %q in Poetry SBOM:\n%s", wantPURL, docStr)
			}
		}
	})
}
