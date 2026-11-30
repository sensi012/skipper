package transpile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFindComposeFileOrderAndErrors(t *testing.T) {
	t.Run("priority order", func(t *testing.T) {
		dir := t.TempDir()
		for _, name := range []string{"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("services:\n  a:\n    image: alpine\n"), 0644); err != nil {
				t.Fatal(err)
			}
		}

		// Expect compose.yaml first
		got, err := FindComposeFile(dir)
		if err != nil || filepath.Base(got) != "compose.yaml" {
			t.Fatalf("expected compose.yaml, got %q (err=%v)", got, err)
		}

		// Remove compose.yaml -> expect compose.yml
		_ = os.Remove(filepath.Join(dir, "compose.yaml"))
		got, err = FindComposeFile(dir)
		if err != nil || filepath.Base(got) != "compose.yml" {
			t.Fatalf("expected compose.yml, got %q (err=%v)", got, err)
		}

		// Remove compose.yml -> expect docker-compose.yaml
		_ = os.Remove(filepath.Join(dir, "compose.yml"))
		got, err = FindComposeFile(dir)
		if err != nil || filepath.Base(got) != "docker-compose.yaml" {
			t.Fatalf("expected docker-compose.yaml, got %q (err=%v)", got, err)
		}

		// Remove docker-compose.yaml -> expect docker-compose.yml
		_ = os.Remove(filepath.Join(dir, "docker-compose.yaml"))
		got, err = FindComposeFile(dir)
		if err != nil || filepath.Base(got) != "docker-compose.yml" {
			t.Fatalf("expected docker-compose.yml, got %q (err=%v)", got, err)
		}
	})

	t.Run("missing error lists all four candidates", func(t *testing.T) {
		dir := t.TempDir()
		_, err := FindComposeFile(dir)
		if err == nil {
			t.Fatal("expected error when no compose file exists")
		}
		for _, cand := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
			if !strings.Contains(err.Error(), cand) {
				t.Errorf("error %q missing candidate %q", err.Error(), cand)
			}
		}
	})
}

func TestLoadComposeProjectThreeTierFixture(t *testing.T) {
	t.Setenv("REGISTRY", "")
	t.Setenv("TAG", "")
	t.Setenv("FEATURE_FLAG", "")
	// Ensure empty OS env doesn't shadow .env; actually unset them cleanly
	origReg, hasReg := os.LookupEnv("REGISTRY")
	_ = os.Unsetenv("REGISTRY")
	t.Cleanup(func() {
		if hasReg {
			_ = os.Setenv("REGISTRY", origReg)
		}
	})
	origTag, hasTag := os.LookupEnv("TAG")
	_ = os.Unsetenv("TAG")
	t.Cleanup(func() {
		if hasTag {
			_ = os.Setenv("TAG", origTag)
		}
	})
	origFF, hasFF := os.LookupEnv("FEATURE_FLAG")
	_ = os.Unsetenv("FEATURE_FLAG")
	t.Cleanup(func() {
		if hasFF {
			_ = os.Setenv("FEATURE_FLAG", origFF)
		}
	})

	fixturePath := filepath.Join("testdata", "three-tier", "docker-compose.yml")
	proj, err := LoadComposeProject(fixturePath)
	if err != nil {
		t.Fatalf("LoadComposeProject failed: %v", err)
	}

	if proj.Name != "three-tier" {
		t.Errorf("expected project name 'three-tier', got %q", proj.Name)
	}
	if len(proj.Services) != 3 {
		t.Fatalf("expected 3 services, got %d", len(proj.Services))
	}

	// Verify topological order: db -> backend -> frontend
	order := []string{proj.Services[0].Name, proj.Services[1].Name, proj.Services[2].Name}
	if order[0] != "db" || order[1] != "backend" || order[2] != "frontend" {
		t.Fatalf("expected topological order [db backend frontend], got %v", order)
	}

	dbSvc := proj.Services[0]
	if dbSvc.HasBuild || dbSvc.Image != "postgres:16" {
		t.Errorf("unexpected db service: %+v", dbSvc)
	}
	if len(dbSvc.Spec.Dependencies.Storage) != 1 || dbSvc.Spec.Dependencies.Storage[0].MountPath != "/var/lib/postgresql/data" {
		t.Errorf("expected long-syntax volume mount /var/lib/postgresql/data, got %+v", dbSvc.Spec.Dependencies.Storage)
	}

	backendSvc := proj.Services[1]
	wantBackendCtx := filepath.Join("testdata", "three-tier", "backend")
	if !backendSvc.HasBuild || backendSvc.Context != wantBackendCtx {
		t.Errorf("expected backend context %q, got %q", wantBackendCtx, backendSvc.Context)
	}
	if backendSvc.Dockerfile != "Dockerfile.api" || backendSvc.Target != "prod" {
		t.Errorf("expected dockerfile=Dockerfile.api target=prod, got %q %q", backendSvc.Dockerfile, backendSvc.Target)
	}
	if backendSvc.Image != "local/shop-api:1.2.3" {
		t.Errorf("expected interpolated image 'local/shop-api:1.2.3', got %q", backendSvc.Image)
	}
	if backendSvc.Args["BUILD_ENV"] != "production" || backendSvc.Args["TAG"] != "1.2.3" {
		t.Errorf("unexpected backend build args: %+v", backendSvc.Args)
	}
	if _, exists := backendSvc.Args["UNSET_ARG"]; exists {
		t.Errorf("expected unset arg UNSET_ARG to be omitted, got %+v", backendSvc.Args)
	}
	if len(backendSvc.Spec.Endpoints) != 1 || backendSvc.Spec.Endpoints[0].Port != 8080 || !backendSvc.Spec.Endpoints[0].Public {
		t.Errorf("expected backend endpoint port 8080 public, got %+v", backendSvc.Spec.Endpoints)
	}
	if len(backendSvc.Spec.Env) != 2 {
		t.Errorf("expected 2 env vars (LOG_LEVEL and FEATURE_FLAG from .env), got %+v", backendSvc.Spec.Env)
	}

	frontendSvc := proj.Services[2]
	wantFrontendCtx := filepath.Join("testdata", "three-tier", "frontend")
	if !frontendSvc.HasBuild || frontendSvc.Context != wantFrontendCtx {
		t.Errorf("expected frontend context %q, got %q", wantFrontendCtx, frontendSvc.Context)
	}
	if len(frontendSvc.Spec.Endpoints) != 1 || frontendSvc.Spec.Endpoints[0].Port != 80 || !frontendSvc.Spec.Endpoints[0].Public {
		t.Errorf("expected long-syntax port 80 public, got %+v", frontendSvc.Spec.Endpoints)
	}
}

func TestLoadComposeProjectPrecedenceInterpolationAndEdgeCases(t *testing.T) {
	t.Run("project name precedence and sanitization", func(t *testing.T) {
		dir := t.TempDir()
		composePath := filepath.Join(dir, "docker-compose.yml")

		// 1. compose name: wins over COMPOSE_PROJECT_NAME and dir
		t.Setenv("COMPOSE_PROJECT_NAME", "EnvProj")
		_ = os.WriteFile(composePath, []byte("name: My.Awesome_App!\nservices:\n  a:\n    image: alpine\n"), 0644)
		proj, err := LoadComposeProject(composePath)
		if err != nil {
			t.Fatal(err)
		}
		if proj.Name != "myawesome_app" {
			t.Errorf("expected sanitized name 'myawesome_app', got %q", proj.Name)
		}

		// 2. COMPOSE_PROJECT_NAME wins over dir when name: omitted
		_ = os.WriteFile(composePath, []byte("services:\n  a:\n    image: alpine\n"), 0644)
		proj, err = LoadComposeProject(composePath)
		if err != nil {
			t.Fatal(err)
		}
		if proj.Name != "envproj" {
			t.Errorf("expected 'envproj', got %q", proj.Name)
		}
	})

	t.Run("interpolation rules and OS env over .env", func(t *testing.T) {
		dir := t.TempDir()
		_ = os.WriteFile(filepath.Join(dir, ".env"), []byte("TAG=from-dotenv\nEMPTY=\n"), 0644)
		t.Setenv("TAG", "from-os")

		composeYAML := `
services:
  app:
    image: repo/app:${TAG:-fallback}
    build:
      context: ${CTX_DIR:-.}
      target: ${EMPTY-dash-only}
      args:
        LITERAL_DOLLAR: "$$100"
        PLAIN: "$TAG"
        EMPTY_COLON: "${EMPTY:-was-empty}"
        NIL_ARG:
`
		composePath := filepath.Join(dir, "compose.yml")
		_ = os.WriteFile(composePath, []byte(composeYAML), 0644)

		proj, err := LoadComposeProject(composePath)
		if err != nil {
			t.Fatal(err)
		}
		svc := proj.Services[0]
		if svc.Image != "repo/app:from-os" {
			t.Errorf("expected OS env override 'repo/app:from-os', got %q", svc.Image)
		}
		if svc.Context != dir {
			t.Errorf("expected default build context %q, got %q", dir, svc.Context)
		}
		if svc.Target != "" {
			t.Errorf("expected ${EMPTY-dash-only} when EMPTY='' to resolve to '', got %q", svc.Target)
		}
		if svc.Args["LITERAL_DOLLAR"] != "$100" {
			t.Errorf("expected $$100 -> $100, got %q", svc.Args["LITERAL_DOLLAR"])
		}
		if svc.Args["PLAIN"] != "from-os" {
			t.Errorf("expected $TAG -> from-os, got %q", svc.Args["PLAIN"])
		}
		if svc.Args["EMPTY_COLON"] != "was-empty" {
			t.Errorf("expected ${EMPTY:-was-empty} -> was-empty, got %q", svc.Args["EMPTY_COLON"])
		}
	})

	t.Run("dependency cycle and unknown depends_on fall back to alphabetical", func(t *testing.T) {
		dir := t.TempDir()
		composeYAML := `
services:
  zeta:
    image: alpine
    depends_on: [alpha]
  alpha:
    image: alpine
    depends_on: [zeta]
`
		p := filepath.Join(dir, "compose.yaml")
		_ = os.WriteFile(p, []byte(composeYAML), 0644)
		proj, err := LoadComposeProject(p)
		if err != nil {
			t.Fatalf("unexpected error on cycle: %v", err)
		}
		if proj.Services[0].Name != "alpha" || proj.Services[1].Name != "zeta" {
			t.Errorf("expected alphabetical fallback [alpha zeta], got [%s %s]", proj.Services[0].Name, proj.Services[1].Name)
		}

		// Unknown dependency
		composeYAML = `
services:
  beta:
    image: alpine
    depends_on: [missing]
  alpha:
    image: alpine
`
		_ = os.WriteFile(p, []byte(composeYAML), 0644)
		proj, err = LoadComposeProject(p)
		if err != nil {
			t.Fatalf("unexpected error on unknown dep: %v", err)
		}
		if proj.Services[0].Name != "alpha" || proj.Services[1].Name != "beta" {
			t.Errorf("expected alphabetical fallback [alpha beta], got [%s %s]", proj.Services[0].Name, proj.Services[1].Name)
		}
	})

	t.Run("remote context flagged", func(t *testing.T) {
		dir := t.TempDir()
		composeYAML := `
services:
  https_svc:
    build: https://github.com/org/repo.git#main
  git_svc:
    build:
      context: git@github.com:org/repo.git
`
		p := filepath.Join(dir, "compose.yaml")
		_ = os.WriteFile(p, []byte(composeYAML), 0644)
		proj, err := LoadComposeProject(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, svc := range proj.Services {
			if !svc.Remote {
				t.Errorf("expected service %s to be marked Remote=true (context=%q)", svc.Name, svc.Context)
			}
		}
	})

	t.Run("extracts volumes and networks with default, custom, and external names", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("CUSTOM_VOL", "shared_pg")
		composeYAML := `
name: shop
services:
  db:
    image: postgres:16
volumes:
  pgdata:
  custom_data:
    name: ${CUSTOM_VOL}
  legacy_ext:
    external: true
networks:
  backend:
  shared:
    external: true
    name: corp_shared
`
		p := filepath.Join(dir, "compose.yaml")
		_ = os.WriteFile(p, []byte(composeYAML), 0644)
		proj, err := LoadComposeProject(p)
		if err != nil {
			t.Fatal(err)
		}
		if len(proj.Volumes) != 3 {
			t.Fatalf("expected 3 volumes, got %+v", proj.Volumes)
		}
		if proj.Volumes[0].Key != "custom_data" || proj.Volumes[0].Name != "shared_pg" || proj.Volumes[0].External {
			t.Errorf("unexpected custom volume: %+v", proj.Volumes[0])
		}
		if proj.Volumes[1].Key != "legacy_ext" || proj.Volumes[1].Name != "legacy_ext" || !proj.Volumes[1].External {
			t.Errorf("unexpected external volume: %+v", proj.Volumes[1])
		}
		if proj.Volumes[2].Key != "pgdata" || proj.Volumes[2].Name != "shop_pgdata" || proj.Volumes[2].External {
			t.Errorf("unexpected default volume: %+v", proj.Volumes[2])
		}
		if len(proj.Networks) != 2 || proj.Networks[0].Name != "shop_backend" || proj.Networks[1].Name != "corp_shared" || !proj.Networks[1].External {
			t.Errorf("unexpected networks: %+v", proj.Networks)
		}
	})
}

func TestTranspileComposeDeterministicSelection(t *testing.T) {
	composeYAML := `
services:
  redis:
    image: redis:7
  zeta:
    build: ./zeta
  alpha:
    build: ./alpha
`
	tr := NewTranspiler()
	for i := 0; i < 10; i++ {
		spec, err := tr.TranspileCompose([]byte(composeYAML), "")
		if err != nil {
			t.Fatal(err)
		}
		if spec.Name != "alpha" {
			t.Fatalf("expected deterministic buildable selection 'alpha', got %q on run %d", spec.Name, i)
		}
	}

	// No build fields -> first alphabetically
	noBuildYAML := `
services:
  redis:
    image: redis:7
  api:
    image: myapi:1
`
	spec, err := tr.TranspileCompose([]byte(noBuildYAML), "")
	if err != nil {
		t.Fatal(err)
	}
	if spec.Name != "api" {
		t.Fatalf("expected deterministic fallback 'api', got %q", spec.Name)
	}
}

func TestFindComposeFilesAndMultiFileMerge(t *testing.T) {
	dir := t.TempDir()
	baseYAML := `
name: whistech-platform
services:
  db:
    image: postgres:16.3-alpine3.20
  api:
    build:
      context: ./services/api
      target: production
    environment:
      NODE_ENV: production
      PORT: "3000"
    depends_on:
      - db
  frontend:
    build: ./services/frontend
  nginx:
    image: nginx:1.27.0-alpine3.19
    depends_on:
      frontend:
        condition: service_healthy
networks:
  internal:
`
	overrideYAML := `
services:
  db:
    ports:
      - "5432:5432"
  api:
    build:
      target: development
    environment:
      NODE_ENV: development
      DEBUG: "true"
  frontend:
    ports:
      - "5173:5173"
`
	basePath := filepath.Join(dir, "docker-compose.yml")
	overPath := filepath.Join(dir, "docker-compose.override.yml")
	_ = os.WriteFile(basePath, []byte(baseYAML), 0644)
	_ = os.WriteFile(overPath, []byte(overrideYAML), 0644)

	files, err := FindComposeFiles(dir)
	if err != nil {
		t.Fatalf("FindComposeFiles failed: %v", err)
	}
	if len(files) != 2 || filepath.Base(files[0]) != "docker-compose.yml" || filepath.Base(files[1]) != "docker-compose.override.yml" {
		t.Fatalf("expected [docker-compose.yml docker-compose.override.yml], got %v", files)
	}

	proj, err := LoadComposeProjects(files)
	if err != nil {
		t.Fatalf("LoadComposeProjects failed: %v", err)
	}
	if len(proj.Files) != 2 || proj.Name != "whistech-platform" {
		t.Fatalf("unexpected project metadata: name=%q files=%v", proj.Name, proj.Files)
	}
	if len(proj.Services) != 4 {
		t.Fatalf("expected all 4 services (db, api, frontend, nginx), got %d", len(proj.Services))
	}

	byName := make(map[string]ProjectService, len(proj.Services))
	for _, s := range proj.Services {
		byName[s.Name] = s
	}
	if byName["db"].Image != "postgres:16.3-alpine3.20" {
		t.Errorf("expected db image preserved from base, got %q", byName["db"].Image)
	}
	if byName["nginx"].Image != "nginx:1.27.0-alpine3.19" {
		t.Errorf("expected nginx service preserved from base, got %+v", byName["nginx"])
	}
	if byName["api"].Target != "development" || !strings.HasSuffix(filepath.ToSlash(byName["api"].Context), "services/api") {
		t.Errorf("expected merged api build (context=services/api, target=development), got ctx=%q target=%q", byName["api"].Context, byName["api"].Target)
	}
	if len(proj.Networks) != 1 || proj.Networks[0].Name != "whistech-platform_internal" {
		t.Errorf("expected custom network preserved from base, got %+v", proj.Networks)
	}
}
