package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sensi012/skipper/pkg/build"
	"github.com/sensi012/skipper/pkg/config"
	"github.com/sensi012/skipper/pkg/opmem"
	"github.com/sensi012/skipper/pkg/runtime"
	"github.com/sensi012/skipper/pkg/transpile"
	"github.com/spf13/cobra"
)

var discoverExecCommand = exec.CommandContext

func cleanStringSlice(in []string) []string {
	var out []string
	for _, s := range in {
		if t := strings.TrimSpace(s); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func formatComposeFilesDisplay(files []string) string {
	return strings.Join(files, " + ")
}

func defaultPortForRuntime(rt build.LanguageRuntime) int {
	switch rt {
	case build.RuntimeNodeJS:
		return 3000
	case build.RuntimePython:
		return 8000
	default:
		return 8080
	}
}

func inferZeroConfigSpec(ctx context.Context, dir, nameOverride, imageOverride string, hostPort int, noCache bool) (*config.AppSpec, error) {
	if strings.TrimSpace(dir) == "" {
		dir = "."
	}
	builder := newCNBBuilder()
	det, err := builder.Detect(ctx, dir)
	if err != nil {
		return nil, err
	}
	if det.Runtime == build.RuntimeUnknown {
		return nil, fmt.Errorf("no Dockerfile or supported stack marker found in %q", dir)
	}

	name := strings.TrimSpace(nameOverride)
	if name == "" {
		if abs, absErr := filepath.Abs(dir); absErr == nil {
			name = transpile.SanitizeName(filepath.Base(abs))
		} else {
			name = transpile.SanitizeName(filepath.Base(dir))
		}
	}

	image := strings.TrimSpace(imageOverride)
	if image == "" {
		image = fmt.Sprintf("%s:latest", name)
	}

	port := build.DetectExposedPort(dir, "")
	if port <= 0 {
		port = defaultPortForRuntime(det.Runtime)
	}

	return &config.AppSpec{
		Version:     "v1alpha1",
		Name:        name,
		Environment: "development",
		Type:        "service",
		Image:       image,
		Build: config.BuildConfig{
			Context: dir,
			NoCache: noCache,
		},
		Endpoints: []config.EndpointConfig{
			{
				Name:     "http",
				Port:     port,
				HostPort: hostPort,
				Protocol: "TCP",
				Public:   true,
			},
		},
	}, nil
}

func runZeroConfigSingleBuild(cmd *cobra.Command, dir, imageTag string, saveTag, noCache, dryRun bool) error {
	if saveTag {
		return fmt.Errorf("--save requires skipper.yaml; run 'skipper init' first")
	}
	ctx := context.Background()
	spec, err := inferZeroConfigSpec(ctx, dir, "", imageTag, 0, noCache)
	if err != nil {
		return err
	}

	builder := newCNBBuilder()
	out := cmd.OutOrStdout()
	progressOut := out
	if outputFormat == "json" {
		progressOut = cmd.ErrOrStderr()
	}

	if dryRun {
		plan, err := builder.Plan(ctx, spec)
		if err != nil {
			return err
		}
		if outputFormat == "json" {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]interface{}{
				"dryRun":                true,
				"mode":                  "single",
				"service":               spec.Name,
				"image":                 plan.Image,
				"runtime":               plan.Runtime,
				"strategy":              plan.Strategy,
				"context":               plan.Context,
				"command":               plan.Command,
				"synthesizedDockerfile": plan.SynthesizedDockerfile,
				"status":                "DRY_RUN",
				"saved":                 false,
			})
		}
		fmt.Fprintf(out, "==> [DRY RUN] Build plan for '%s' (detected at depth 0):\n", spec.Name)
		fmt.Fprintf(out, "  Runtime:  %s\n", plan.Runtime)
		fmt.Fprintf(out, "  Strategy: %s\n", plan.Strategy)
		fmt.Fprintf(out, "  Context:  %s\n", plan.Context)
		fmt.Fprintf(out, "  Image:    %s\n", plan.Image)
		fmt.Fprintf(out, "  Command:  %s\n", strings.Join(plan.Command, " "))
		if plan.SynthesizedDockerfile != "" {
			fmt.Fprintf(out, "\n--- Synthesized Dockerfile Preview ---\n%s", plan.SynthesizedDockerfile)
			if !strings.HasSuffix(plan.SynthesizedDockerfile, "\n") {
				fmt.Fprintln(out)
			}
		}
		fmt.Fprintln(out, "No image was built (--dry-run).")
		return nil
	}

	fmt.Fprintf(progressOut, "==> No skipper.yaml found; building '%s' from current directory...\n", spec.Name)
	image, err := builder.Build(ctx, spec, progressOut)
	if err != nil {
		return err
	}
	if ledger, err := opmem.NewOperationalMemoryLedger(""); err == nil {
		_ = ledger.RecordTelemetryEvent(&opmem.CausalEvent{
			Timestamp:   time.Now(),
			Type:        "MUTATION",
			Source:      "app build",
			Description: fmt.Sprintf("Built and tagged OCI image %s", image),
			Severity:    "INFO",
		})
	}
	if outputFormat == "json" {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]interface{}{
			"mode":    "single",
			"service": spec.Name,
			"image":   image,
			"status":  "BUILT",
			"saved":   false,
		})
	}
	fmt.Fprintf(out, "==> Built image: %s\n", image)
	fmt.Fprintf(out, "Next: run 'skipper up' to start '%s' locally.\n", spec.Name)
	return nil
}

type discoveredServiceTarget struct {
	ServiceName string
	Spec        *config.AppSpec
}

func resolveDiscoveredServiceTargets(ctx context.Context, servicesFilter []string) (string, []discoveredServiceTarget, bool, error) {
	builder := newCNBBuilder()
	discovered, isRoot, err := builder.DiscoverServicesOrRoot(ctx, ".", 2)
	if err != nil {
		return "", nil, false, err
	}
	if len(discovered) == 0 {
		return "", nil, false, fmt.Errorf("no buildable services found in current directory or subdirectories (searched 2 levels deep)")
	}

	absRoot, err := filepath.Abs(".")
	if err != nil {
		absRoot = "."
	}
	projectName := transpile.SanitizeName(filepath.Base(absRoot))

	usedPorts := make(map[int]bool, len(discovered))
	targets := make([]discoveredServiceTarget, 0, len(discovered))
	avail := make([]string, 0, len(discovered))
	byName := make(map[string]bool, len(discovered))

	for _, svc := range discovered {
		fullName := svc.Name
		if !isRoot {
			fullName = fmt.Sprintf("%s-%s", projectName, svc.Name)
		}
		containerPort := build.DetectExposedPort(svc.Path, "")
		if containerPort <= 0 {
			containerPort = defaultPortForRuntime(svc.Runtime)
		}
		hostPort := containerPort
		for usedPorts[hostPort] {
			hostPort++
		}
		usedPorts[hostPort] = true

		spec, err := inferZeroConfigSpec(ctx, svc.Path, fullName, fmt.Sprintf("%s:latest", fullName), hostPort, false)
		if err != nil {
			return "", nil, false, err
		}
		targets = append(targets, discoveredServiceTarget{
			ServiceName: svc.Name,
			Spec:        spec,
		})
		avail = append(avail, svc.Name)
		byName[svc.Name] = true
	}

	cleanedFilter := cleanStringSlice(servicesFilter)
	if len(cleanedFilter) > 0 {
		wanted := make(map[string]bool, len(cleanedFilter))
		for _, name := range cleanedFilter {
			if !byName[name] {
				return "", nil, false, fmt.Errorf("unknown service %q; available services: %s", name, strings.Join(avail, ", "))
			}
			wanted[name] = true
		}
		filtered := make([]discoveredServiceTarget, 0, len(wanted))
		for _, t := range targets {
			if wanted[t.ServiceName] {
				filtered = append(filtered, t)
			}
		}
		targets = filtered
	}

	return projectName, targets, isRoot, nil
}

func runDiscoverUp(cmd *cobra.Command, servicesFilter []string, buildFlag, noCache, dryRun bool) error {
	if targetRuntime != "docker" {
		return fmt.Errorf("--discover is only supported with the docker runtime")
	}
	ctx := context.Background()
	projectName, targets, _, err := resolveDiscoveredServiceTargets(ctx, servicesFilter)
	if err != nil {
		return err
	}
	if noCache {
		for _, t := range targets {
			t.Spec.Build.NoCache = true
		}
	}

	out := cmd.OutOrStdout()
	progressOut := out
	if outputFormat == "json" {
		progressOut = cmd.ErrOrStderr()
	}

	networkName := ""
	if len(targets) > 1 {
		networkName = runtime.DockerNetworkName(projectName)
	}

	if dryRun {
		type plannedDiscSvc struct {
			Service   string     `json:"service"`
			Container string     `json:"container"`
			Image     string     `json:"image"`
			Port      string     `json:"port,omitempty"`
			Commands  [][]string `json:"commands"`
		}
		planned := make([]plannedDiscSvc, 0, len(targets))
		for _, t := range targets {
			plan, err := runtime.BuildDockerDeployPlan(t.Spec)
			if err != nil {
				return err
			}
			portStr := ""
			if len(t.Spec.Endpoints) > 0 {
				ep := t.Spec.Endpoints[0]
				hp := ep.HostPort
				if hp <= 0 {
					hp = ep.Port
				}
				portStr = fmt.Sprintf("%d->%d/tcp", hp, ep.Port)
			}
			planned = append(planned, plannedDiscSvc{
				Service:   t.ServiceName,
				Container: t.Spec.Name,
				Image:     t.Spec.Image,
				Port:      portStr,
				Commands:  plan.Commands,
			})
		}

		if outputFormat == "json" {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]interface{}{
				"dryRun":   true,
				"mode":     "discover",
				"project":  projectName,
				"network":  networkName,
				"build":    buildFlag,
				"status":   "DRY_RUN",
				"services": planned,
			})
		}

		fmt.Fprintf(out, "==> [DRY RUN] Startup plan for discovered project '%s':\n", projectName)
		if networkName != "" {
			fmt.Fprintf(out, "  Shared network to ensure:\n    - %s\n", networkName)
		}
		fmt.Fprintln(out, "  Services to start:")
		for _, p := range planned {
			fmt.Fprintf(out, "    - %s (container: %s, image: %s, port: %s)\n", p.Service, p.Container, p.Image, p.Port)
		}
		fmt.Fprintln(out, "No containers or networks were created (--dry-run).")
		return nil
	}

	if buildFlag || noCache {
		builder := newCNBBuilder()
		buildTargets := make([]build.ServiceBuildTarget, 0, len(targets))
		for _, t := range targets {
			buildTargets = append(buildTargets, build.ServiceBuildTarget{
				Name: t.ServiceName,
				Spec: t.Spec,
			})
		}
		results := builder.BuildAll(ctx, buildTargets, progressOut)
		for _, r := range results {
			if r.Status == "failed" {
				return fmt.Errorf("build failed for discovered service %q: %s", r.Service, r.Error)
			}
		}
	}

	engine := getRuntimeAdapter()
	if err := engine.Initialize(ctx); err != nil {
		return err
	}

	networkCreated := false
	if networkName != "" {
		if netErr := discoverExecCommand(ctx, "docker", "network", "create", networkName).Run(); netErr == nil {
			networkCreated = true
		}
	}

	startedContainers := make([]string, 0, len(targets))
	statuses := make([]*runtime.WorkloadStatus, 0, len(targets))
	for _, t := range targets {
		fmt.Fprintf(progressOut, "==> Starting discovered service '%s' (%s)...\n", t.ServiceName, t.Spec.Name)
		st, err := engine.Deploy(ctx, t.Spec)
		if err != nil {
			for i := len(startedContainers) - 1; i >= 0; i-- {
				_ = engine.Stop(ctx, startedContainers[i])
			}
			if networkCreated && networkName != "" {
				_ = discoverExecCommand(ctx, "docker", "network", "rm", networkName).Run()
			}
			return fmt.Errorf("failed to start discovered service %q: %w", t.ServiceName, err)
		}
		startedContainers = append(startedContainers, t.Spec.Name)
		if networkName != "" {
			_ = discoverExecCommand(ctx, "docker", "network", "connect", networkName, t.Spec.Name).Run()
		}
		statuses = append(statuses, st)
	}

	if outputFormat == "json" {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]interface{}{
			"mode":     "discover",
			"project":  projectName,
			"network":  networkName,
			"services": statuses,
		})
	}

	fmt.Fprintf(out, "==> Started %d discovered service(s) for '%s'!\n", len(statuses), projectName)
	for _, st := range statuses {
		fmt.Fprintf(out, "  - %-28s state=%s replicas=%d/%d\n", st.Name, st.State, st.Available, st.Replicas)
	}
	return nil
}

func runDiscoverStatus(cmd *cobra.Command, servicesFilter []string) error {
	if targetRuntime != "docker" {
		return fmt.Errorf("--discover is only supported with the docker runtime")
	}
	ctx := context.Background()
	projectName, targets, _, err := resolveDiscoveredServiceTargets(ctx, servicesFilter)
	if err != nil {
		return err
	}

	engine := getRuntimeAdapter()
	statuses := make([]*runtime.WorkloadStatus, 0, len(targets))
	for _, t := range targets {
		st, err := engine.Status(ctx, t.Spec.Name)
		if err != nil {
			statuses = append(statuses, &runtime.WorkloadStatus{
				Name:   t.Spec.Name,
				Target: engine.Name(),
				State:  "NotFound",
			})
			continue
		}
		statuses = append(statuses, st)
	}

	out := cmd.OutOrStdout()
	if outputFormat == "json" {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]interface{}{
			"mode":     "discover",
			"project":  projectName,
			"services": statuses,
		})
	}

	fmt.Fprintf(out, "%-30s %-14s %s\n", "WORKLOAD", "STATE", "REPLICAS")
	for _, st := range statuses {
		fmt.Fprintf(out, "%-30s %-14s %d/%d\n", st.Name, st.State, st.Available, st.Replicas)
	}
	return nil
}

func runDiscoverDown(cmd *cobra.Command, servicesFilter []string, dryRun bool) error {
	if targetRuntime != "docker" {
		return fmt.Errorf("--discover is only supported with the docker runtime")
	}
	ctx := context.Background()
	projectName, targets, _, err := resolveDiscoveredServiceTargets(ctx, servicesFilter)
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	networkName := ""
	if len(targets) > 1 && len(cleanStringSlice(servicesFilter)) == 0 {
		networkName = runtime.DockerNetworkName(projectName)
	}

	containers := make([]string, 0, len(targets))
	for _, t := range targets {
		containers = append(containers, t.Spec.Name)
	}

	if dryRun {
		if outputFormat == "json" {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			return enc.Encode(map[string]interface{}{
				"dryRun":             true,
				"mode":               "discover",
				"project":            projectName,
				"status":             "DRY_RUN",
				"containersToRemove": containers,
				"networkToRemove":    networkName,
			})
		}
		fmt.Fprintf(out, "==> [DRY RUN] Teardown plan for discovered project '%s':\n", projectName)
		fmt.Fprintln(out, "  Containers to stop & remove:")
		for _, c := range containers {
			fmt.Fprintf(out, "    - %s\n", c)
		}
		if networkName != "" {
			fmt.Fprintf(out, "  Shared network to remove (if present):\n    - %s\n", networkName)
		}
		fmt.Fprintln(out, "No resources were stopped or deleted (--dry-run).")
		return nil
	}

	engine := getRuntimeAdapter()
	for _, c := range containers {
		if err := engine.Stop(ctx, c); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "Warning: failed to stop %s: %v\n", c, err)
		}
	}
	if networkName != "" {
		_ = discoverExecCommand(ctx, "docker", "network", "rm", networkName).Run()
	}

	if outputFormat == "json" {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]interface{}{
			"mode":       "discover",
			"project":    projectName,
			"status":     "STOPPED",
			"containers": containers,
		})
	}
	fmt.Fprintf(out, "==> Stopped %d discovered service(s) for '%s'.\n", len(containers), projectName)
	return nil
}

func init() {
	_ = os.ErrNotExist
}
