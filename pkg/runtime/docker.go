package runtime

import (
	"context"
	"fmt"
	"io"
	"math"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/sensi012/skipper/pkg/config"
)

// DockerAdapter implements RuntimeEngine using local Docker daemon
type DockerAdapter struct {
	execCommand func(ctx context.Context, name string, arg ...string) *exec.Cmd
}

// NewDockerAdapter constructs a Docker runtime driver
func NewDockerAdapter() *DockerAdapter {
	return &DockerAdapter{
		execCommand: exec.CommandContext,
	}
}

func (d *DockerAdapter) command(ctx context.Context, name string, arg ...string) *exec.Cmd {
	if d.execCommand != nil {
		return d.execCommand(ctx, name, arg...)
	}
	return exec.CommandContext(ctx, name, arg...)
}

func (d *DockerAdapter) Name() string {
	return "docker"
}

func (d *DockerAdapter) Initialize(ctx context.Context) error {
	cmd := d.command(ctx, "docker", "info", "--format", "{{.ServerVersion}}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("failed to connect to local Docker daemon: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// normalizeDockerMemory converts Kubernetes and human memory quantities into Docker CLI-compatible
// memory strings. Binary units (Ki/Mi/Gi/Ti, KiB/MiB/GiB/TiB) and Compose mb/gb/kb units map to
// Docker's k/m/g. Decimal units (K/M/G/T) are rounded to the nearest binary unit so local limits
// mirror production without unreadable multi-digit byte strings (e.g. 500M -> 477m, 1G -> 954m).
func normalizeDockerMemory(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	switch {
	case strings.HasSuffix(s, "Ki"):
		return strings.TrimSuffix(s, "Ki") + "k"
	case strings.HasSuffix(s, "Mi"):
		return strings.TrimSuffix(s, "Mi") + "m"
	case strings.HasSuffix(s, "Gi"):
		return strings.TrimSuffix(s, "Gi") + "g"
	case strings.HasSuffix(s, "Ti"):
		if n, err := strconv.ParseFloat(strings.TrimSuffix(s, "Ti"), 64); err == nil {
			return strconv.FormatFloat(n*1024, 'f', -1, 64) + "g"
		}
		return strings.TrimSuffix(s, "Ti") + "g"
	case strings.HasSuffix(s, "K"):
		if n, err := strconv.ParseFloat(strings.TrimSuffix(s, "K"), 64); err == nil && n > 0 {
			kib := int64(math.Round(n * 1000.0 / 1024.0))
			if kib < 1 {
				kib = 1
			}
			return fmt.Sprintf("%dk", kib)
		}
		return strings.TrimSuffix(s, "K") + "k"
	case strings.HasSuffix(s, "M"):
		if n, err := strconv.ParseFloat(strings.TrimSuffix(s, "M"), 64); err == nil && n > 0 {
			mib := int64(math.Round(n * 1e6 / (1024.0 * 1024.0)))
			if mib < 1 {
				mib = 1
			}
			return fmt.Sprintf("%dm", mib)
		}
		return strings.TrimSuffix(s, "M") + "m"
	case strings.HasSuffix(s, "G"):
		if n, err := strconv.ParseFloat(strings.TrimSuffix(s, "G"), 64); err == nil && n > 0 {
			mib := int64(math.Round(n * 1e9 / (1024.0 * 1024.0)))
			if mib < 1 {
				mib = 1
			}
			return fmt.Sprintf("%dm", mib)
		}
		return strings.TrimSuffix(s, "G") + "g"
	case strings.HasSuffix(s, "T"):
		if n, err := strconv.ParseFloat(strings.TrimSuffix(s, "T"), 64); err == nil && n > 0 {
			gib := int64(math.Round(n * 1e12 / (1024.0 * 1024.0 * 1024.0)))
			if gib < 1 {
				gib = 1
			}
			return fmt.Sprintf("%dg", gib)
		}
		return strings.TrimSuffix(s, "T") + "g"
	}

	lower := strings.ToLower(s)
	switch {
	case strings.HasSuffix(lower, "kib"):
		return s[:len(s)-3] + "k"
	case strings.HasSuffix(lower, "mib"):
		return s[:len(s)-3] + "m"
	case strings.HasSuffix(lower, "gib"):
		return s[:len(s)-3] + "g"
	case strings.HasSuffix(lower, "tib"):
		if n, err := strconv.ParseFloat(s[:len(s)-3], 64); err == nil {
			return strconv.FormatFloat(n*1024, 'f', -1, 64) + "g"
		}
		return s[:len(s)-3] + "g"
	case strings.HasSuffix(lower, "kb"):
		return s[:len(s)-2] + "k"
	case strings.HasSuffix(lower, "mb"):
		return s[:len(s)-2] + "m"
	case strings.HasSuffix(lower, "gb"):
		return s[:len(s)-2] + "g"
	case strings.HasSuffix(lower, "tb"):
		if n, err := strconv.ParseFloat(s[:len(s)-2], 64); err == nil {
			return strconv.FormatFloat(n*1024, 'f', -1, 64) + "g"
		}
		return s[:len(s)-2] + "g"
	case strings.HasSuffix(lower, "t"):
		if n, err := strconv.ParseFloat(s[:len(s)-1], 64); err == nil {
			return strconv.FormatFloat(n*1024, 'f', -1, 64) + "g"
		}
		return s[:len(s)-1] + "g"
	case strings.HasSuffix(lower, "b"):
		return s[:len(s)-1]
	default:
		return s
	}
}

// normalizeDockerCPU converts Kubernetes CPU quantities (e.g. 500m, 1500m, 2)
// into Docker --cpus decimal values (e.g. 0.5, 1.5, 2).
func normalizeDockerCPU(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasSuffix(s, "m") {
		milliStr := strings.TrimSuffix(s, "m")
		if milli, err := strconv.ParseFloat(milliStr, 64); err == nil && milli > 0 {
			return strconv.FormatFloat(milli/1000.0, 'f', -1, 64)
		}
		return ""
	}
	if cores, err := strconv.ParseFloat(s, 64); err == nil && cores > 0 {
		return strconv.FormatFloat(cores, 'f', -1, 64)
	}
	return ""
}

func buildDockerRunArgs(spec *config.AppSpec) []string {
	return buildDockerRunArgsWithDeps(spec, "", nil)
}

func buildDockerRunArgsWithDeps(spec *config.AppSpec, networkName string, extraEnv []config.EnvVar) []string {
	args := []string{"run", "-d", "--name", spec.Name}

	if networkName != "" {
		args = append(args, "--network", networkName)
	}

	for _, ep := range spec.Endpoints {
		hostPort := ep.HostPort
		if hostPort <= 0 {
			hostPort = ep.Port
		}
		mapping := fmt.Sprintf("%d:%d", hostPort, ep.Port)
		if strings.EqualFold(ep.Protocol, "UDP") {
			mapping += "/udp"
		}
		args = append(args, "-p", mapping)
	}

	existingEnv := make(map[string]bool, len(spec.Env))
	for _, env := range spec.Env {
		existingEnv[env.Name] = true
		if env.Value != "" {
			args = append(args, "-e", fmt.Sprintf("%s=%s", env.Name, env.Value))
		}
	}

	for _, env := range extraEnv {
		if !existingEnv[env.Name] && env.Value != "" {
			args = append(args, "-e", fmt.Sprintf("%s=%s", env.Name, env.Value))
			existingEnv[env.Name] = true
		}
	}

	// Apply security defaults
	if spec.Security.RunAsNonRoot {
		args = append(args, "--security-opt=no-new-privileges:true")
	}
	if spec.Security.ReadOnlyRootFilesystem {
		args = append(args, "--read-only", "--tmpfs", "/tmp:rw,noexec,nosuid")
	}

	// Memory limits if set (normalize Kubernetes Mi/Gi/Ki and decimal K/M/G units for Docker CLI)
	if mem := normalizeDockerMemory(spec.Runtime.Resources.Memory.Limit); mem != "" {
		args = append(args, "-m", mem)
	}

	// CPU limits if set (normalize Kubernetes millicores e.g. 500m -> 0.5)
	if cpus := normalizeDockerCPU(spec.Runtime.Resources.CPU.Limit); cpus != "" {
		args = append(args, "--cpus", cpus)
	}

	// Translate Kubernetes liveness probe to Docker healthcheck
	if spec.Health.Liveness != nil && strings.TrimSpace(spec.Health.Liveness.Path) != "" {
		probePort := spec.Health.Liveness.Port
		if probePort == 0 && len(spec.Endpoints) > 0 {
			probePort = spec.Endpoints[0].Port
		}
		if probePort == 0 {
			probePort = 8080
		}
		args = append(args, "--health-cmd", fmt.Sprintf("wget -qO- http://127.0.0.1:%d%s || exit 1", probePort, spec.Health.Liveness.Path))
		if spec.Health.Liveness.PeriodSeconds > 0 {
			args = append(args, "--health-interval", fmt.Sprintf("%ds", spec.Health.Liveness.PeriodSeconds))
		}
	}

	targetImage := spec.Image
	if targetImage == "" {
		targetImage = fmt.Sprintf("%s:latest", spec.Name)
	}
	args = append(args, targetImage)
	return args
}

// DockerDeployPlan describes the containers, network, and Docker commands
// that DockerAdapter.Deploy will create or replace.
type DockerDeployPlan struct {
	Workload   string     `json:"workload"`
	Image      string     `json:"image"`
	Network    string     `json:"network,omitempty"`
	Containers []string   `json:"containers"`
	Commands   [][]string `json:"commands"`
}

// BuildDockerDeployPlan resolves dependencies and constructs a dry-run execution plan
// for launching spec with DockerAdapter without contacting the Docker daemon.
func BuildDockerDeployPlan(spec *config.AppSpec) (*DockerDeployPlan, error) {
	if spec == nil || strings.TrimSpace(spec.Name) == "" {
		return nil, fmt.Errorf("app spec with a non-empty name is required")
	}
	if err := validateSafeArg("workload name", spec.Name); err != nil {
		return nil, err
	}
	if err := validateOptionalSafeArg("image", spec.Image); err != nil {
		return nil, err
	}

	targetImage := spec.Image
	if targetImage == "" {
		targetImage = fmt.Sprintf("%s:latest", spec.Name)
	}

	plan := &DockerDeployPlan{
		Workload: spec.Name,
		Image:    targetImage,
	}

	var networkName string
	var extraEnv []config.EnvVar
	if len(spec.Dependencies.Services) > 0 {
		resolved := make([]resolvedDependency, 0, len(spec.Dependencies.Services))
		for _, dep := range spec.Dependencies.Services {
			if strings.TrimSpace(dep.Name) == "" {
				return nil, fmt.Errorf("service dependency name must not be empty")
			}
			img, port, env, err := ResolveDependencyPreset(spec.Name, dep)
			if err != nil {
				return nil, fmt.Errorf("failed to resolve dependency %s: %w", dep.Name, err)
			}
			resolved = append(resolved, resolvedDependency{
				name:  dep.Name,
				image: img,
				port:  port,
				env:   env,
			})
		}

		networkName = DockerNetworkName(spec.Name)
		plan.Network = networkName
		plan.Commands = append(plan.Commands, []string{"docker", "network", "create", networkName})

		for i, dep := range spec.Dependencies.Services {
			depContainer := fmt.Sprintf("%s-%s", spec.Name, dep.Name)
			plan.Containers = append(plan.Containers, depContainer)
			plan.Commands = append(plan.Commands, []string{"docker", "rm", "-f", depContainer})
			depArgs := buildDependencyRunArgs(spec.Name, networkName, dep, resolved[i].image, resolved[i].env)
			plan.Commands = append(plan.Commands, append([]string{"docker"}, depArgs...))
		}
		extraEnv = buildDependencyEnvVars(resolved)
	}

	plan.Containers = append(plan.Containers, spec.Name)
	plan.Commands = append(plan.Commands, []string{"docker", "rm", "-f", spec.Name})
	runArgs := buildDockerRunArgsWithDeps(spec, networkName, extraEnv)
	plan.Commands = append(plan.Commands, append([]string{"docker"}, runArgs...))
	return plan, nil
}

// BuildDockerStopPlan returns the containers, network, and Docker commands
// that DockerAdapter.Stop will stop and remove without mutating any resources.
func BuildDockerStopPlan(workloadName string, spec *config.AppSpec) ([]string, string, [][]string, error) {
	workload := strings.TrimSpace(workloadName)
	if err := validateSafeArg("workload name", workload); err != nil {
		return nil, "", nil, err
	}

	containers := []string{workload}
	var depContainers []string
	if spec != nil && strings.TrimSpace(spec.Name) == workload {
		for _, dep := range spec.Dependencies.Services {
			depName := strings.TrimSpace(dep.Name)
			if depName == "" {
				continue
			}
			c := fmt.Sprintf("%s-%s", workload, depName)
			containers = append(containers, c)
			depContainers = append(depContainers, c)
		}
	}

	network := DockerNetworkName(workload)
	commands := [][]string{
		{"docker", "stop", workload},
		{"docker", "rm", "-f", workload},
	}
	if len(depContainers) > 0 {
		commands = append(commands, append([]string{"docker", "rm", "-f"}, depContainers...))
	}
	commands = append(commands, []string{"docker", "network", "rm", network})

	return containers, network, commands, nil
}

func (d *DockerAdapter) Deploy(ctx context.Context, spec *config.AppSpec) (*WorkloadStatus, error) {
	if spec == nil || strings.TrimSpace(spec.Name) == "" {
		return nil, fmt.Errorf("app spec with a non-empty name is required")
	}
	if err := validateSafeArg("workload name", spec.Name); err != nil {
		return nil, err
	}
	if err := validateOptionalSafeArg("image", spec.Image); err != nil {
		return nil, err
	}

	var networkName string
	var extraEnv []config.EnvVar
	var startedDeps []string
	var createdNetwork bool

	cleanupFailedDeploy := func(removeMain bool) {
		cleanupCtx := context.WithoutCancel(ctx)
		if removeMain {
			_ = d.command(cleanupCtx, "docker", "rm", "-f", spec.Name).Run()
		}
		for i := len(startedDeps) - 1; i >= 0; i-- {
			_ = d.command(cleanupCtx, "docker", "rm", "-f", startedDeps[i]).Run()
		}
		if createdNetwork && networkName != "" {
			_ = d.command(cleanupCtx, "docker", "network", "rm", networkName).Run()
		}
	}

	if len(spec.Dependencies.Services) > 0 {
		resolved := make([]resolvedDependency, 0, len(spec.Dependencies.Services))
		for _, dep := range spec.Dependencies.Services {
			if strings.TrimSpace(dep.Name) == "" {
				return nil, fmt.Errorf("service dependency name must not be empty")
			}
			img, port, env, err := ResolveDependencyPreset(spec.Name, dep)
			if err != nil {
				return nil, fmt.Errorf("failed to resolve dependency %s: %w", dep.Name, err)
			}
			resolved = append(resolved, resolvedDependency{
				name:  dep.Name,
				image: img,
				port:  port,
				env:   env,
			})
		}

		networkName = DockerNetworkName(spec.Name)
		netOut, err := d.command(ctx, "docker", "network", "create", networkName).CombinedOutput()
		if err != nil {
			if !strings.Contains(strings.ToLower(string(netOut)), "already exists") {
				return nil, fmt.Errorf("failed to create docker network %s: %w: %s", networkName, err, strings.TrimSpace(string(netOut)))
			}
		} else {
			createdNetwork = true
		}

		for i, dep := range spec.Dependencies.Services {
			depContainer := fmt.Sprintf("%s-%s", spec.Name, dep.Name)
			_ = d.command(ctx, "docker", "rm", "-f", depContainer).Run()

			depArgs := buildDependencyRunArgs(spec.Name, networkName, dep, resolved[i].image, resolved[i].env)
			depOut, err := d.command(ctx, "docker", depArgs...).CombinedOutput()
			if err != nil {
				_ = d.command(context.WithoutCancel(ctx), "docker", "rm", "-f", depContainer).Run()
				cleanupFailedDeploy(false)
				return nil, fmt.Errorf("failed to start dependency %s: %w: %s", dep.Name, err, strings.TrimSpace(string(depOut)))
			}
			startedDeps = append(startedDeps, depContainer)
		}

		extraEnv = buildDependencyEnvVars(resolved)
	}

	// 1. Remove existing container if running
	_ = d.command(ctx, "docker", "rm", "-f", spec.Name).Run()

	// 2. Build docker run arguments
	args := buildDockerRunArgsWithDeps(spec, networkName, extraEnv)

	cmd := d.command(ctx, "docker", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		cleanupFailedDeploy(true)
		outStr := string(out)
		if spec.Image == "" && (strings.Contains(outStr, "Unable to find image") || strings.Contains(outStr, "No such image")) {
			return nil, fmt.Errorf("image '%s:latest' not found locally; run 'skipper build' first or set 'image:' in skipper.yaml (%w: %s)", spec.Name, err, strings.TrimSpace(outStr))
		}
		return nil, fmt.Errorf("docker run failed: %w: %s", err, outStr)
	}

	return d.Status(ctx, spec.Name)
}

func (d *DockerAdapter) Status(ctx context.Context, workloadName string) (*WorkloadStatus, error) {
	if err := validateSafeArg("workload name", workloadName); err != nil {
		return nil, err
	}
	cmd := d.command(ctx, "docker", "inspect", workloadName, "--format", "{{.State.Status}}|{{.State.Running}}|{{.Created}}")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("failed to inspect container %s: %w", workloadName, err)
	}

	parts := strings.Split(strings.TrimSpace(string(out)), "|")
	state := "Stopped"
	replicas := 0
	if len(parts) > 1 && parts[1] == "true" {
		state = "Running"
		replicas = 1
	}

	createdAt := time.Now()
	if len(parts) > 2 && parts[2] != "" {
		if parsed, err := time.Parse(time.RFC3339Nano, parts[2]); err == nil {
			createdAt = parsed
		}
	}

	return &WorkloadStatus{
		Name:      workloadName,
		Target:    "docker",
		State:     state,
		Replicas:  replicas,
		Available: replicas,
		CreatedAt: createdAt,
		Labels: map[string]string{
			"runtime": "docker",
		},
	}, nil
}

func isDockerNotFoundOutput(out string) bool {
	lower := strings.ToLower(out)
	return strings.Contains(lower, "no such container") ||
		strings.Contains(lower, "no such object") ||
		strings.Contains(lower, "no such network")
}

func (d *DockerAdapter) Stop(ctx context.Context, workloadName string) error {
	if err := validateSafeArg("workload name", workloadName); err != nil {
		return err
	}

	var mainCleaned bool
	var stopFatalErr error
	stopOut, stopErr := d.command(ctx, "docker", "stop", workloadName).CombinedOutput()
	if stopErr == nil {
		mainCleaned = true
		// Best-effort removal of stopped main container so single-service down matches Compose semantics
		_ = d.command(ctx, "docker", "rm", "-f", workloadName).Run()
	} else if !isDockerNotFoundOutput(string(stopOut)) {
		stopFatalErr = fmt.Errorf("failed to stop container %s: %w (%s)", workloadName, stopErr, strings.TrimSpace(string(stopOut)))
	}

	// Always clean up any dependency containers labeled with skipper.parent=<workloadName>
	var depsCleaned bool
	var depsFatalErr error
	psOut, psErr := d.command(ctx, "docker", "ps", "-aq", "--filter", fmt.Sprintf("label=skipper.parent=%s", workloadName)).CombinedOutput()
	if psErr == nil {
		var depIDs []string
		for _, line := range strings.Split(string(psOut), "\n") {
			if id := strings.TrimSpace(line); id != "" {
				depIDs = append(depIDs, id)
			}
		}
		if len(depIDs) > 0 {
			rmArgs := append([]string{"rm", "-f"}, depIDs...)
			if rmErr := d.command(ctx, "docker", rmArgs...).Run(); rmErr == nil {
				depsCleaned = true
			}
		}
	} else {
		depsFatalErr = fmt.Errorf("failed to list dependency containers for %s: %w (%s)", workloadName, psErr, strings.TrimSpace(string(psOut)))
	}

	// Always clean up the app's local dependency bridge network
	netErr := d.command(ctx, "docker", "network", "rm", DockerNetworkName(workloadName)).Run()
	netCleaned := netErr == nil

	if stopFatalErr != nil {
		return stopFatalErr
	}
	if depsFatalErr != nil {
		return depsFatalErr
	}
	if !mainCleaned && !depsCleaned && !netCleaned {
		return fmt.Errorf("workload %q not found", workloadName)
	}

	return nil
}

func (d *DockerAdapter) Logs(ctx context.Context, workloadName string, opts LogOptions, out io.Writer) error {
	if err := validateSafeArg("workload name", workloadName); err != nil {
		return err
	}
	args := []string{"logs"}
	if opts.Follow {
		args = append(args, "-f")
	}
	if opts.TailLines > 0 {
		args = append(args, fmt.Sprintf("--tail=%d", opts.TailLines))
	}
	if opts.Timestamps {
		args = append(args, "-t")
	}
	args = append(args, workloadName)

	cmd := d.command(ctx, "docker", args...)
	cmd.Stdout = out
	cmd.Stderr = out
	return cmd.Run()
}

func (d *DockerAdapter) Debug(ctx context.Context, opts DebugOptions, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if err := validateSafeArg("workload name", opts.WorkloadName); err != nil {
		return 1, err
	}
	// Execute interactive command inside target container
	args := []string{"exec", "-it", opts.WorkloadName}
	if len(opts.Command) > 0 {
		args = append(args, opts.Command...)
	} else {
		args = append(args, "/bin/sh")
	}

	cmd := d.command(ctx, "docker", args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	err := cmd.Run()
	if exitErr, ok := err.(*exec.ExitError); ok {
		return exitErr.ExitCode(), nil
	}
	return 0, err
}
