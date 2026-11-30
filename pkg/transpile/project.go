package transpile

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/sensi012/skipper/pkg/config"
	"gopkg.in/yaml.v3"
)

// ComposeResourcePlan represents a named Compose volume or network resolved for lifecycle reporting.
type ComposeResourcePlan struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	External bool   `json:"external,omitempty"`
}

// ComposeProject represents a full multi-service Docker Compose workspace.
type ComposeProject struct {
	Name     string
	Dir      string
	File     string
	Files    []string
	Services []ProjectService
	Volumes  []ComposeResourcePlan
	Networks []ComposeResourcePlan
}

// ProjectService represents an individual service loaded from a Compose file.
type ProjectService struct {
	Name       string
	Image      string
	HasBuild   bool
	Context    string
	Dockerfile string
	Args       map[string]string
	Target     string
	DependsOn  []string
	Remote     bool
	Spec       *config.AppSpec
}

var composeCandidates = []string{
	"compose.yaml",
	"compose.yml",
	"docker-compose.yaml",
	"docker-compose.yml",
}

var composeOverrideOrder = []string{
	"compose.override.yaml",
	"compose.override.yml",
	"docker-compose.override.yaml",
	"docker-compose.override.yml",
}

var dockerComposeOverrideOrder = []string{
	"docker-compose.override.yaml",
	"docker-compose.override.yml",
	"compose.override.yaml",
	"compose.override.yml",
}

// FindComposeFiles locates Docker Compose file(s) in dir following Docker Compose conventions:
//  1. If COMPOSE_FILE is set, splits on COMPOSE_PATH_SEPARATOR (default os.PathListSeparator).
//  2. Otherwise finds the primary Compose file and appends a matching override file if present.
func FindComposeFiles(dir string) ([]string, error) {
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}
	if envFiles := strings.TrimSpace(os.Getenv("COMPOSE_FILE")); envFiles != "" {
		sep := os.Getenv("COMPOSE_PATH_SEPARATOR")
		if sep == "" {
			sep = string(os.PathListSeparator)
		}
		var resolved []string
		for _, part := range strings.Split(envFiles, sep) {
			p := strings.TrimSpace(part)
			if p == "" {
				continue
			}
			candidate := p
			if !filepath.IsAbs(p) && dir != "." {
				if _, err := os.Stat(candidate); err != nil {
					candidate = filepath.Join(dir, p)
				}
			}
			info, err := os.Stat(candidate)
			if err != nil || info.IsDir() {
				return nil, fmt.Errorf("COMPOSE_FILE entry %q not found", p)
			}
			resolved = append(resolved, candidate)
		}
		if len(resolved) > 0 {
			return resolved, nil
		}
	}

	var primary string
	var primaryName string
	for _, name := range composeCandidates {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			primary = candidate
			primaryName = name
			break
		}
	}
	if primary == "" {
		return nil, fmt.Errorf("no compose file found in %q (checked %s)", dir, strings.Join(composeCandidates, ", "))
	}

	files := []string{primary}
	overrides := composeOverrideOrder
	if strings.HasPrefix(primaryName, "docker-compose.") {
		overrides = dockerComposeOverrideOrder
	}
	for _, ov := range overrides {
		candidate := filepath.Join(dir, ov)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			files = append(files, candidate)
			break
		}
	}
	return files, nil
}

// FindComposeFile locates the primary standard Docker Compose file in dir in priority order.
func FindComposeFile(dir string) (string, error) {
	files, err := FindComposeFiles(dir)
	if err != nil {
		return "", err
	}
	return files[0], nil
}

// LoadComposeProject parses a single Compose file, loads .env variables, interpolates fields,
// resolves build contexts, and orders services topologically by depends_on.
func LoadComposeProject(path string) (*ComposeProject, error) {
	return LoadComposeProjects([]string{path})
}

// LoadComposeProjects parses and merges one or more Compose files in order (matching
// `docker compose -f f1 -f f2 ...`), loads .env relative to the first file, interpolates
// fields, resolves build contexts, and orders services topologically by depends_on.
func LoadComposeProjects(paths []string) (*ComposeProject, error) {
	cleaned := make([]string, 0, len(paths))
	for _, p := range paths {
		t := strings.TrimSpace(p)
		if t != "" {
			cleaned = append(cleaned, t)
		}
	}
	if len(cleaned) == 0 {
		return nil, fmt.Errorf("at least one compose file path is required")
	}

	merged := ComposeFile{
		Services: make(map[string]ComposeService),
		Volumes:  make(map[string]interface{}),
		Networks: make(map[string]interface{}),
	}

	for _, path := range cleaned {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("unable to read compose file %q: %w", path, err)
		}
		var next ComposeFile
		if err := yaml.Unmarshal(data, &next); err != nil {
			return nil, fmt.Errorf("failed to parse compose file %q: %w", path, err)
		}
		mergeComposeFile(&merged, next)
	}
	if len(merged.Services) == 0 {
		return nil, fmt.Errorf("no services defined in compose file %q", strings.Join(cleaned, ", "))
	}

	compose := merged
	projectDir := filepath.Dir(cleaned[0])
	dotEnv := loadDotEnv(filepath.Join(projectDir, ".env"))
	lookup := func(key string) (string, bool) {
		if val, ok := os.LookupEnv(key); ok {
			return val, true
		}
		if val, ok := dotEnv[key]; ok {
			return val, true
		}
		return "", false
	}

	rawName := strings.TrimSpace(compose.Name)
	if rawName == "" {
		if envName, ok := lookup("COMPOSE_PROJECT_NAME"); ok {
			rawName = strings.TrimSpace(envName)
		}
	}
	if rawName == "" {
		if absDir, err := filepath.Abs(projectDir); err == nil {
			rawName = filepath.Base(absDir)
		} else {
			rawName = filepath.Base(projectDir)
		}
	}
	projectName := SanitizeName(rawName)

	svcMap := make(map[string]ProjectService, len(compose.Services))
	for name, svc := range compose.Services {
		if strings.TrimSpace(name) == "" || strings.HasPrefix(strings.TrimSpace(name), "-") || strings.ContainsAny(name, " \t\r\n/\\") {
			return nil, fmt.Errorf("invalid compose service name %q", name)
		}
		image := interpolateVars(svc.Image, lookup)
		hasBuild, rawCtx, dockerfile, target, args := parseBuildConfig(svc.Build, lookup, true)

		var resolvedCtx string
		var remote bool
		var buildCfg config.BuildConfig

		if hasBuild {
			if isRemoteContext(rawCtx) {
				remote = true
				resolvedCtx = rawCtx
			} else {
				if strings.TrimSpace(rawCtx) == "" {
					rawCtx = "."
				}
				if filepath.IsAbs(rawCtx) {
					resolvedCtx = filepath.Clean(rawCtx)
				} else {
					resolvedCtx = filepath.Join(projectDir, rawCtx)
				}
			}
			buildCfg = config.BuildConfig{
				Context:    resolvedCtx,
				Dockerfile: dockerfile,
				Args:       args,
				Target:     target,
			}
		}

		deps := parseDependsOn(svc.DependsOn)
		spec := serviceToSpec(name, svc, buildCfg, image, lookup)

		svcMap[name] = ProjectService{
			Name:       name,
			Image:      image,
			HasBuild:   hasBuild,
			Context:    resolvedCtx,
			Dockerfile: dockerfile,
			Args:       args,
			Target:     target,
			DependsOn:  deps,
			Remote:     remote,
			Spec:       spec,
		}
	}

	ordered := sortServices(svcMap)
	volumes := parseComposeResourcePlans(compose.Volumes, projectName, lookup)
	networks := parseComposeResourcePlans(compose.Networks, projectName, lookup)
	if len(networks) == 0 {
		networks = []ComposeResourcePlan{{
			Key:  "default",
			Name: fmt.Sprintf("%s_default", projectName),
		}}
	}

	return &ComposeProject{
		Name:     projectName,
		Dir:      projectDir,
		File:     strings.Join(cleaned, ", "),
		Files:    cleaned,
		Services: ordered,
		Volumes:  volumes,
		Networks: networks,
	}, nil
}

func mergeComposeFile(dst *ComposeFile, src ComposeFile) {
	if strings.TrimSpace(src.Name) != "" {
		dst.Name = strings.TrimSpace(src.Name)
	}
	if strings.TrimSpace(src.Version) != "" {
		dst.Version = strings.TrimSpace(src.Version)
	}
	if dst.Services == nil {
		dst.Services = make(map[string]ComposeService)
	}
	for name, svc := range src.Services {
		if existing, ok := dst.Services[name]; ok {
			dst.Services[name] = mergeComposeService(existing, svc)
		} else {
			dst.Services[name] = svc
		}
	}
	dst.Volumes = mergeTopLevelResourceMap(dst.Volumes, src.Volumes)
	dst.Networks = mergeTopLevelResourceMap(dst.Networks, src.Networks)
}

func mergeComposeService(base, override ComposeService) ComposeService {
	out := base
	if strings.TrimSpace(override.Image) != "" {
		out.Image = override.Image
	}
	if strings.TrimSpace(override.Restart) != "" {
		out.Restart = override.Restart
	}
	if override.Build != nil {
		out.Build = mergeComposeBuild(base.Build, override.Build)
	}
	if len(override.Ports) > 0 {
		out.Ports = mergeUniqueAnySlice(base.Ports, override.Ports)
	}
	if len(override.Volumes) > 0 {
		out.Volumes = mergeUniqueAnySlice(base.Volumes, override.Volumes)
	}
	if override.Environment != nil {
		out.Environment = mergeComposeEnv(base.Environment, override.Environment)
	}
	if override.DependsOn != nil {
		out.DependsOn = mergeComposeDependsOn(base.DependsOn, override.DependsOn)
	}
	if override.Deploy != nil {
		out.Deploy = mergeComposeDeploy(base.Deploy, override.Deploy)
	}
	return out
}

func toStringKeyMap(raw interface{}) map[string]interface{} {
	switch m := raw.(type) {
	case map[string]interface{}:
		cp := make(map[string]interface{}, len(m))
		for k, v := range m {
			cp[k] = v
		}
		return cp
	case map[interface{}]interface{}:
		cp := make(map[string]interface{}, len(m))
		for k, v := range m {
			cp[fmt.Sprintf("%v", k)] = v
		}
		return cp
	default:
		return nil
	}
}

func mergeTopLevelResourceMap(base, override map[string]interface{}) map[string]interface{} {
	if len(base) == 0 && len(override) == 0 {
		return base
	}
	out := make(map[string]interface{}, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		if existing, ok := out[k]; ok {
			baseMap := toStringKeyMap(existing)
			overMap := toStringKeyMap(v)
			if baseMap != nil && overMap != nil {
				for mk, mv := range overMap {
					baseMap[mk] = mv
				}
				out[k] = baseMap
				continue
			}
			if v == nil {
				continue
			}
		}
		out[k] = v
	}
	return out
}

func normalizeBuildMap(raw interface{}) map[string]interface{} {
	if raw == nil {
		return nil
	}
	if s, ok := raw.(string); ok {
		return map[string]interface{}{"context": s}
	}
	return toStringKeyMap(raw)
}

func mergeComposeBuild(base, override interface{}) interface{} {
	if base == nil {
		return override
	}
	bm := normalizeBuildMap(base)
	om := normalizeBuildMap(override)
	if bm == nil || om == nil {
		return override
	}
	for k, v := range om {
		if k == "args" {
			bm["args"] = mergeComposeEnv(bm["args"], v)
			continue
		}
		bm[k] = v
	}
	return bm
}

func mergeUniqueAnySlice(base, override []interface{}) []interface{} {
	seen := make(map[string]bool, len(base)+len(override))
	out := make([]interface{}, 0, len(base)+len(override))
	add := func(items []interface{}) {
		for _, item := range items {
			key := fmt.Sprintf("%v", item)
			if !seen[key] {
				seen[key] = true
				out = append(out, item)
			}
		}
	}
	add(base)
	add(override)
	return out
}

func envToMap(raw interface{}) map[string]interface{} {
	out := make(map[string]interface{})
	switch e := raw.(type) {
	case map[string]interface{}:
		for k, v := range e {
			out[k] = v
		}
	case map[interface{}]interface{}:
		for k, v := range e {
			out[fmt.Sprintf("%v", k)] = v
		}
	case []interface{}:
		for _, item := range e {
			s, ok := item.(string)
			if !ok {
				continue
			}
			if idx := strings.IndexByte(s, '='); idx >= 0 {
				out[strings.TrimSpace(s[:idx])] = s[idx+1:]
			} else if strings.TrimSpace(s) != "" {
				out[strings.TrimSpace(s)] = nil
			}
		}
	}
	return out
}

func mergeComposeEnv(base, override interface{}) interface{} {
	merged := envToMap(base)
	for k, v := range envToMap(override) {
		merged[k] = v
	}
	return merged
}

func mergeComposeDependsOn(base, override interface{}) interface{} {
	seen := make(map[string]bool)
	for _, d := range parseDependsOn(base) {
		seen[d] = true
	}
	for _, d := range parseDependsOn(override) {
		seen[d] = true
	}
	names := make([]string, 0, len(seen))
	for k := range seen {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]interface{}, 0, len(names))
	for _, n := range names {
		out = append(out, n)
	}
	return out
}

func mergeComposeDeploy(base, override *ComposeDeploy) *ComposeDeploy {
	if base == nil {
		return override
	}
	if override == nil {
		return base
	}
	cp := *base
	if override.Replicas > 0 {
		cp.Replicas = override.Replicas
	}
	if override.Resources != nil {
		var res ComposeResources
		if base.Resources != nil {
			res = *base.Resources
		}
		if override.Resources.Limits != nil {
			var lim ComposeResourceLimit
			if res.Limits != nil {
				lim = *res.Limits
			}
			if strings.TrimSpace(override.Resources.Limits.Cpus) != "" {
				lim.Cpus = override.Resources.Limits.Cpus
			}
			if strings.TrimSpace(override.Resources.Limits.Memory) != "" {
				lim.Memory = override.Resources.Limits.Memory
			}
			res.Limits = &lim
		}
		if override.Resources.Reservations != nil {
			var rsv ComposeResourceLimit
			if res.Reservations != nil {
				rsv = *res.Reservations
			}
			if strings.TrimSpace(override.Resources.Reservations.Cpus) != "" {
				rsv.Cpus = override.Resources.Reservations.Cpus
			}
			if strings.TrimSpace(override.Resources.Reservations.Memory) != "" {
				rsv.Memory = override.Resources.Reservations.Memory
			}
			res.Reservations = &rsv
		}
		cp.Resources = &res
	}
	return &cp
}

func parseComposeResourcePlans(raw map[string]interface{}, projectName string, lookup func(string) (string, bool)) []ComposeResourcePlan {
	if len(raw) == 0 {
		return nil
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	plans := make([]ComposeResourcePlan, 0, len(keys))
	for _, key := range keys {
		entry := raw[key]
		plan := ComposeResourcePlan{
			Key:  key,
			Name: fmt.Sprintf("%s_%s", projectName, key),
		}

		var fields map[string]interface{}
		switch m := entry.(type) {
		case map[string]interface{}:
			fields = m
		case map[interface{}]interface{}:
			fields = make(map[string]interface{}, len(m))
			for mk, mv := range m {
				fields[fmt.Sprintf("%v", mk)] = mv
			}
		}

		var extName string
		if fields != nil {
			switch ext := fields["external"].(type) {
			case bool:
				plan.External = ext
			case map[string]interface{}:
				plan.External = true
				if n, ok := ext["name"].(string); ok {
					extName = strings.TrimSpace(interpolateVars(n, lookup))
				}
			case map[interface{}]interface{}:
				plan.External = true
				if n, ok := ext["name"].(string); ok {
					extName = strings.TrimSpace(interpolateVars(n, lookup))
				}
			}

			if n, ok := fields["name"].(string); ok {
				if resolved := strings.TrimSpace(interpolateVars(n, lookup)); resolved != "" {
					plan.Name = resolved
				}
			} else if plan.External {
				if extName != "" {
					plan.Name = extName
				} else {
					plan.Name = key
				}
			}
		}

		plans = append(plans, plan)
	}
	return plans
}

// SanitizeName normalizes a project or service name to lowercase [a-z0-9_-],
// stripping leading/trailing '-' or '_' and falling back to "app" if empty.
func SanitizeName(raw string) string {
	lower := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	out := strings.Trim(b.String(), "-_")
	if out == "" {
		return "app"
	}
	return out
}

func isRemoteContext(ctx string) bool {
	trimmed := strings.TrimSpace(ctx)
	return strings.Contains(trimmed, "://") || strings.HasPrefix(trimmed, "git@")
}

func parseDependsOn(raw interface{}) []string {
	if raw == nil {
		return nil
	}
	seen := make(map[string]struct{})
	switch d := raw.(type) {
	case []interface{}:
		for _, item := range d {
			if s, ok := item.(string); ok {
				s = strings.TrimSpace(s)
				if s != "" {
					seen[s] = struct{}{}
				}
			}
		}
	case map[string]interface{}:
		for k := range d {
			k = strings.TrimSpace(k)
			if k != "" {
				seen[k] = struct{}{}
			}
		}
	case map[interface{}]interface{}:
		for k := range d {
			key := strings.TrimSpace(fmt.Sprintf("%v", k))
			if key != "" {
				seen[key] = struct{}{}
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	deps := make([]string, 0, len(seen))
	for k := range seen {
		deps = append(deps, k)
	}
	sort.Strings(deps)
	return deps
}

// sortServices orders services topologically so dependencies precede dependents,
// breaking ties alphabetically. Falls back to alphabetical order on unknown
// dependencies or dependency cycles.
func sortServices(svcMap map[string]ProjectService) []ProjectService {
	allNames := make([]string, 0, len(svcMap))
	for name := range svcMap {
		allNames = append(allNames, name)
	}
	sort.Strings(allNames)

	alphabetical := func() []ProjectService {
		res := make([]ProjectService, 0, len(allNames))
		for _, n := range allNames {
			res = append(res, svcMap[n])
		}
		return res
	}

	inDegree := make(map[string]int, len(svcMap))
	dependents := make(map[string][]string, len(svcMap))
	for _, n := range allNames {
		inDegree[n] = 0
	}

	for _, name := range allNames {
		svc := svcMap[name]
		for _, dep := range svc.DependsOn {
			if _, ok := svcMap[dep]; !ok {
				return alphabetical()
			}
			if dep == name {
				return alphabetical()
			}
			dependents[dep] = append(dependents[dep], name)
			inDegree[name]++
		}
	}

	var ready []string
	for _, n := range allNames {
		if inDegree[n] == 0 {
			ready = append(ready, n)
		}
	}
	sort.Strings(ready)

	ordered := make([]ProjectService, 0, len(allNames))
	for len(ready) > 0 {
		curr := ready[0]
		ready = ready[1:]
		ordered = append(ordered, svcMap[curr])

		for _, next := range dependents[curr] {
			inDegree[next]--
			if inDegree[next] == 0 {
				ready = append(ready, next)
			}
		}
		sort.Strings(ready)
	}

	if len(ordered) != len(allNames) {
		return alphabetical()
	}
	return ordered
}

func loadDotEnv(path string) map[string]string {
	vars := make(map[string]string)
	data, err := os.ReadFile(path)
	if err != nil {
		return vars
	}

	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.Index(line, "=")
		if idx == -1 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		if key == "" {
			continue
		}
		val := strings.TrimSpace(line[idx+1:])
		if len(val) >= 2 {
			if (val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'') {
				val = val[1 : len(val)-1]
			}
		}
		vars[key] = val
	}
	return vars
}

func interpolateVars(input string, lookup func(string) (string, bool)) string {
	if !strings.Contains(input, "$") {
		return input
	}
	if lookup == nil {
		lookup = os.LookupEnv
	}

	var b strings.Builder
	for i := 0; i < len(input); {
		if input[i] != '$' {
			b.WriteByte(input[i])
			i++
			continue
		}
		if i+1 >= len(input) {
			b.WriteByte('$')
			break
		}
		next := input[i+1]
		if next == '$' {
			b.WriteByte('$')
			i += 2
			continue
		}
		if next == '{' {
			end := findClosingBrace(input, i+2)
			if end == -1 {
				b.WriteByte('$')
				i++
				continue
			}
			expr := input[i+2 : end]
			b.WriteString(evalBraceExpr(expr, lookup))
			i = end + 1
			continue
		}
		if isVarStart(next) {
			j := i + 2
			for j < len(input) && isVarCont(input[j]) {
				j++
			}
			varName := input[i+1 : j]
			if val, ok := lookup(varName); ok {
				b.WriteString(val)
			}
			i = j
			continue
		}
		b.WriteByte('$')
		i++
	}
	return b.String()
}

func findClosingBrace(s string, start int) int {
	depth := 1
	for i := start; i < len(s); i++ {
		if s[i] == '$' && i+1 < len(s) && s[i+1] == '{' {
			depth++
			i++
			continue
		}
		if s[i] == '}' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func evalBraceExpr(expr string, lookup func(string) (string, bool)) string {
	if idx := strings.Index(expr, ":-"); idx != -1 {
		name := expr[:idx]
		defVal := expr[idx+2:]
		if val, ok := lookup(name); ok && val != "" {
			return val
		}
		return interpolateVars(defVal, lookup)
	}
	if idx := strings.Index(expr, "-"); idx != -1 {
		name := expr[:idx]
		defVal := expr[idx+1:]
		if val, ok := lookup(name); ok {
			return val
		}
		return interpolateVars(defVal, lookup)
	}
	if val, ok := lookup(expr); ok {
		return val
	}
	return ""
}

func isVarStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isVarCont(c byte) bool {
	return isVarStart(c) || (c >= '0' && c <= '9')
}
