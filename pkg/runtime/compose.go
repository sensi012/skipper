package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"unicode"
)

// ComposeUpOptions configures a `docker compose up` invocation.
type ComposeUpOptions struct {
	File          string
	Files         []string
	Services      []string
	Build         bool
	NoCache       bool
	ForceRecreate bool
	Detach        bool
}

// ComposeBuildOptions configures a `docker compose build` invocation.
type ComposeBuildOptions struct {
	File     string
	Files    []string
	Services []string
	NoCache  bool
}

// ComposeDownOptions configures a `docker compose down` invocation.
type ComposeDownOptions struct {
	File          string
	Files         []string
	RemoveVolumes bool
	RemoveOrphans bool
}

// ComposeLogsOptions configures a `docker compose logs` invocation.
type ComposeLogsOptions struct {
	File      string
	Files     []string
	Services  []string
	TailLines int64
	Follow    bool
}

// ComposeServiceStatus represents the normalized status of a single Compose service container.
type ComposeServiceStatus struct {
	Name    string `json:"name"`
	Service string `json:"service"`
	Image   string `json:"image"`
	State   string `json:"state"`
	Status  string `json:"status"`
	Health  string `json:"health,omitempty"`
	Ports   string `json:"ports,omitempty"`
}

// ComposeRunner executes multi-service Docker Compose lifecycle commands safely.
type ComposeRunner struct {
	execCommand func(ctx context.Context, name string, arg ...string) *exec.Cmd
}

// NewComposeRunner constructs a ComposeRunner backed by os/exec.CommandContext.
func NewComposeRunner() *ComposeRunner {
	return &ComposeRunner{
		execCommand: exec.CommandContext,
	}
}

// NewComposeRunnerWithExec constructs a ComposeRunner with a custom command factory for testing.
func NewComposeRunnerWithExec(fn func(ctx context.Context, name string, arg ...string) *exec.Cmd) *ComposeRunner {
	if fn == nil {
		fn = exec.CommandContext
	}
	return &ComposeRunner{
		execCommand: fn,
	}
}

func (r *ComposeRunner) command(ctx context.Context, name string, arg ...string) *exec.Cmd {
	if r != nil && r.execCommand != nil {
		return r.execCommand(ctx, name, arg...)
	}
	return exec.CommandContext(ctx, name, arg...)
}

func validateComposeFile(file string) (string, error) {
	trimmed := strings.TrimSpace(file)
	if trimmed == "" {
		return "", fmt.Errorf("compose file path is required")
	}
	if strings.HasPrefix(trimmed, "-") {
		return "", fmt.Errorf("invalid compose file path %q: must not start with '-'", file)
	}
	for _, r := range trimmed {
		if r == 0 || unicode.IsControl(r) {
			return "", fmt.Errorf("invalid compose file path %q: must not contain control characters or null bytes", file)
		}
	}
	return trimmed, nil
}

func validateComposeServices(services []string) ([]string, error) {
	if len(services) == 0 {
		return nil, nil
	}
	cleaned := make([]string, 0, len(services))
	for _, svc := range services {
		if err := validateSafeArg("service name", svc); err != nil {
			return nil, err
		}
		cleaned = append(cleaned, strings.TrimSpace(svc))
	}
	return cleaned, nil
}

func resolveComposeFiles(single string, many []string) ([]string, error) {
	raw := many
	if len(raw) == 0 && strings.TrimSpace(single) != "" {
		raw = []string{single}
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("compose file path is required")
	}
	cleaned := make([]string, 0, len(raw))
	for _, f := range raw {
		c, err := validateComposeFile(f)
		if err != nil {
			return nil, err
		}
		cleaned = append(cleaned, c)
	}
	return cleaned, nil
}

func composeBaseArgs(files []string) []string {
	args := make([]string, 0, 1+2*len(files))
	args = append(args, "compose")
	for _, f := range files {
		args = append(args, "-f", f)
	}
	return args
}

// BuildComposeUpArgs validates options and constructs the `docker compose up` argument list.
func BuildComposeUpArgs(opts ComposeUpOptions) ([]string, error) {
	files, err := resolveComposeFiles(opts.File, opts.Files)
	if err != nil {
		return nil, err
	}
	services, err := validateComposeServices(opts.Services)
	if err != nil {
		return nil, err
	}
	args := append(composeBaseArgs(files), "up")
	if opts.Detach {
		args = append(args, "-d")
	}
	if opts.Build && !opts.NoCache {
		args = append(args, "--build")
	}
	if opts.ForceRecreate || opts.NoCache {
		args = append(args, "--force-recreate")
	}
	args = append(args, services...)
	return args, nil
}

// BuildComposeBuildArgs validates options and constructs the `docker compose build` argument list.
func BuildComposeBuildArgs(opts ComposeBuildOptions) ([]string, error) {
	files, err := resolveComposeFiles(opts.File, opts.Files)
	if err != nil {
		return nil, err
	}
	services, err := validateComposeServices(opts.Services)
	if err != nil {
		return nil, err
	}
	args := append(composeBaseArgs(files), "build")
	if opts.NoCache {
		args = append(args, "--no-cache")
	}
	args = append(args, services...)
	return args, nil
}

// Build builds or rebuilds Compose services via `docker compose -f ... build`.
func (r *ComposeRunner) Build(ctx context.Context, opts ComposeBuildOptions, out, errOut io.Writer) error {
	args, err := BuildComposeBuildArgs(opts)
	if err != nil {
		return err
	}
	if out == nil {
		out = io.Discard
	}
	if errOut == nil {
		errOut = io.Discard
	}

	cmd := r.command(ctx, "docker", args...)
	cmd.Stdout = out
	cmd.Stderr = errOut
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker compose build failed: %w", err)
	}
	return nil
}

// Up launches services defined in the Compose file(s) via `docker compose -f ... up`.
func (r *ComposeRunner) Up(ctx context.Context, opts ComposeUpOptions, out, errOut io.Writer) error {
	args, err := BuildComposeUpArgs(opts)
	if err != nil {
		return err
	}
	if out == nil {
		out = io.Discard
	}
	if errOut == nil {
		errOut = io.Discard
	}

	cmd := r.command(ctx, "docker", args...)
	cmd.Stdout = out
	cmd.Stderr = errOut
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker compose up failed: %w", err)
	}
	return nil
}

// BuildComposeDownArgs validates options and constructs the `docker compose down` argument list.
func BuildComposeDownArgs(opts ComposeDownOptions) ([]string, error) {
	files, err := resolveComposeFiles(opts.File, opts.Files)
	if err != nil {
		return nil, err
	}
	args := append(composeBaseArgs(files), "down")
	if opts.RemoveVolumes {
		args = append(args, "-v")
	}
	if opts.RemoveOrphans {
		args = append(args, "--remove-orphans")
	}
	return args, nil
}

// Down stops and removes Compose resources via `docker compose -f ... down`.
func (r *ComposeRunner) Down(ctx context.Context, opts ComposeDownOptions, out, errOut io.Writer) error {
	args, err := BuildComposeDownArgs(opts)
	if err != nil {
		return err
	}
	if out == nil {
		out = io.Discard
	}
	if errOut == nil {
		errOut = io.Discard
	}

	cmd := r.command(ctx, "docker", args...)
	cmd.Stdout = out
	cmd.Stderr = errOut
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker compose down failed: %w", err)
	}
	return nil
}

// BuildComposeLogsArgs validates options and constructs the `docker compose logs` argument list.
func BuildComposeLogsArgs(opts ComposeLogsOptions) ([]string, error) {
	files, err := resolveComposeFiles(opts.File, opts.Files)
	if err != nil {
		return nil, err
	}
	services, err := validateComposeServices(opts.Services)
	if err != nil {
		return nil, err
	}
	args := append(composeBaseArgs(files), "logs")
	if opts.TailLines > 0 {
		args = append(args, "--tail", fmt.Sprintf("%d", opts.TailLines))
	}
	if opts.Follow {
		args = append(args, "-f")
	}
	args = append(args, services...)
	return args, nil
}

// Logs streams Compose service logs via `docker compose -f ... logs`.
func (r *ComposeRunner) Logs(ctx context.Context, opts ComposeLogsOptions, out, errOut io.Writer) error {
	args, err := BuildComposeLogsArgs(opts)
	if err != nil {
		return err
	}
	if out == nil {
		out = io.Discard
	}
	if errOut == nil {
		errOut = io.Discard
	}

	cmd := r.command(ctx, "docker", args...)
	cmd.Stdout = out
	cmd.Stderr = errOut
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker compose logs failed: %w", err)
	}
	return nil
}

type rawComposePublisher struct {
	URL           string `json:"URL"`
	TargetPort    int    `json:"TargetPort"`
	PublishedPort int    `json:"PublishedPort"`
	Protocol      string `json:"Protocol"`
}

type rawComposePSItem struct {
	Name       string          `json:"Name"`
	Service    string          `json:"Service"`
	Image      string          `json:"Image"`
	State      string          `json:"State"`
	Status     string          `json:"Status"`
	Health     string          `json:"Health"`
	Ports      string          `json:"Ports"`
	Publishers json.RawMessage `json:"Publishers"`
}

// Status queries container status via `docker compose -f <file> ps -a --format json`
// and parses both Compose v2.21+ NDJSON and legacy JSON array formats.
func (r *ComposeRunner) Status(ctx context.Context, file string, services []string) ([]ComposeServiceStatus, error) {
	return r.StatusWithFiles(ctx, []string{file}, services)
}

// StatusWithFiles queries container status across one or more Compose files.
func (r *ComposeRunner) StatusWithFiles(ctx context.Context, files []string, services []string) ([]ComposeServiceStatus, error) {
	cleanFiles, err := resolveComposeFiles("", files)
	if err != nil {
		return nil, err
	}
	cleanServices, err := validateComposeServices(services)
	if err != nil {
		return nil, err
	}

	args := append(composeBaseArgs(cleanFiles), "ps", "-a", "--format", "json")
	args = append(args, cleanServices...)

	cmd := r.command(ctx, "docker", args...)
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	if err := cmd.Run(); err != nil {
		errDetail := strings.TrimSpace(stderrBuf.String())
		if errDetail == "" {
			errDetail = strings.TrimSpace(stdoutBuf.String())
		}
		if errDetail != "" {
			return nil, fmt.Errorf("docker compose ps failed: %w (%s)", err, errDetail)
		}
		return nil, fmt.Errorf("docker compose ps failed: %w", err)
	}

	return parseComposePSJSON(stdoutBuf.String())
}

type composeInspectHealthLog struct {
	ExitCode int    `json:"ExitCode"`
	Output   string `json:"Output"`
}

type composeInspectEntry struct {
	State struct {
		Status    string `json:"Status"`
		Running   bool   `json:"Running"`
		ExitCode  int    `json:"ExitCode"`
		OOMKilled bool   `json:"OOMKilled"`
		Error     string `json:"Error"`
		Health    *struct {
			Status        string                    `json:"Status"`
			FailingStreak int                       `json:"FailingStreak"`
			Log           []composeInspectHealthLog `json:"Log"`
		} `json:"Health"`
	} `json:"State"`
}

// FormatFailureSummary inspects unhealthy or failed Compose containers after a failed `up`
// and returns a concise human-readable diagnostic summary with probe output and hints.
func (r *ComposeRunner) FormatFailureSummary(ctx context.Context, files []string, services []string) string {
	statuses, err := r.StatusWithFiles(ctx, files, services)
	if err != nil || len(statuses) == 0 {
		return ""
	}

	var b strings.Builder
	var primaryHintTarget string
	for _, st := range statuses {
		state := strings.ToLower(strings.TrimSpace(st.State))
		health := strings.ToLower(strings.TrimSpace(st.Health))
		isFailing := health == "unhealthy" || state == "exited" || state == "dead" || state == "restarting"
		if !isFailing || strings.TrimSpace(st.Name) == "" {
			continue
		}

		label := st.Service
		if label == "" {
			label = st.Name
		}
		if primaryHintTarget == "" {
			primaryHintTarget = label
		}

		var entries []composeInspectEntry
		if out, err := r.command(ctx, "docker", "inspect", st.Name).CombinedOutput(); err == nil {
			_ = json.Unmarshal(out, &entries)
		}

		if b.Len() == 0 {
			b.WriteString("==> Startup failure details:\n")
		}

		if len(entries) > 0 {
			cs := entries[0].State
			if cs.Health != nil && strings.EqualFold(cs.Health.Status, "unhealthy") {
				lastExit := 0
				lastOut := ""
				if len(cs.Health.Log) > 0 {
					last := cs.Health.Log[len(cs.Health.Log)-1]
					lastExit = last.ExitCode
					lastOut = strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(last.Output, "\r\n", "\n"), "\n", " | "))
					if len(lastOut) > 240 {
						lastOut = lastOut[:237] + "..."
					}
				}
				fmt.Fprintf(&b, "  - %s (%s): state=%s, health=unhealthy (failing streak: %d, exit code: %d)\n",
					label, st.Name, cs.Status, cs.Health.FailingStreak, lastExit)
				if lastOut != "" {
					fmt.Fprintf(&b, "    Last healthcheck output: %s\n", lastOut)
				}
				if cs.Running {
					var crashLines []string
					if logOut, err := r.command(ctx, "docker", "logs", "--tail", "40", st.Name).CombinedOutput(); err == nil {
						crashLines = extractComposeAppCrashLines(string(logOut))
					}
					if len(crashLines) > 0 {
						limit := len(crashLines)
						if limit > 3 {
							limit = 3
						}
						for _, line := range crashLines[:limit] {
							fmt.Fprintf(&b, "    Application crash in logs: %s\n", line)
						}
						b.WriteString("    Hint: Process watcher (e.g., nodemon) kept the container running after the app crashed; fix the error above.\n")
					} else if strings.Contains(strings.ToLower(lastOut), "connection refused") && !strings.Contains(lastOut, "127.0.0.1") {
						b.WriteString("    Hint: Container is running while healthcheck got 'Connection refused' — check port or IPv4 (127.0.0.1) vs IPv6 (localhost -> ::1) listener binding.\n")
					}
				}
				continue
			}

			fmt.Fprintf(&b, "  - %s (%s): state=%s, exitCode=%d", label, st.Name, cs.Status, cs.ExitCode)
			if cs.OOMKilled {
				b.WriteString(" (OOMKilled)")
			}
			b.WriteByte('\n')
			if strings.TrimSpace(cs.Error) != "" {
				fmt.Fprintf(&b, "    Error: %s\n", strings.TrimSpace(cs.Error))
			}
			if (state == "exited" || state == "dead") && cs.ExitCode != 0 {
				if logOut, err := r.command(ctx, "docker", "logs", "--tail", "10", st.Name).CombinedOutput(); err == nil {
					tail := strings.TrimSpace(string(logOut))
					if tail != "" {
						lines := strings.Split(strings.ReplaceAll(tail, "\r\n", "\n"), "\n")
						if len(lines) > 5 {
							lines = lines[len(lines)-5:]
						}
						fmt.Fprintf(&b, "    Recent logs: %s\n", strings.Join(lines, " | "))
					}
				}
			}
			continue
		}

		fmt.Fprintf(&b, "  - %s (%s): state=%s, status=%s\n", label, st.Name, st.State, st.Status)
	}

	if b.Len() > 0 && primaryHintTarget != "" {
		fmt.Fprintf(&b, "  Run 'skipper diagnose %s' for full root-cause analysis.\n", primaryHintTarget)
	}
	return b.String()
}

var composeCrashIndicators = []string{
	"[nodemon] app crashed",
	"error:",
	"typeerror:",
	"referenceerror:",
	"syntaxerror:",
	"cannot find module",
	"module_not_found",
	"eaddrinuse",
	"traceback",
	"panic:",
	"fatal:",
}

func extractComposeAppCrashLines(logs string) []string {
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
		for _, ind := range composeCrashIndicators {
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

func parseComposePSJSON(raw string) ([]ComposeServiceStatus, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []ComposeServiceStatus{}, nil
	}

	var items []rawComposePSItem
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
			return nil, fmt.Errorf("failed to parse docker compose ps json array: %w", err)
		}
	} else {
		lines := strings.Split(strings.ReplaceAll(trimmed, "\r\n", "\n"), "\n")
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var item rawComposePSItem
			if err := json.Unmarshal([]byte(line), &item); err != nil {
				return nil, fmt.Errorf("failed to parse docker compose ps ndjson line: %w", err)
			}
			items = append(items, item)
		}
	}

	statuses := make([]ComposeServiceStatus, 0, len(items))
	for _, it := range items {
		ports := formatComposePublishers(it.Publishers)
		if ports == "" {
			ports = strings.TrimSpace(it.Ports)
		}
		statuses = append(statuses, ComposeServiceStatus{
			Name:    it.Name,
			Service: it.Service,
			Image:   it.Image,
			State:   it.State,
			Status:  it.Status,
			Health:  it.Health,
			Ports:   ports,
		})
	}
	return statuses, nil
}

func formatComposePublishers(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}

	var pubs []rawComposePublisher
	if err := json.Unmarshal(raw, &pubs); err == nil {
		seen := make(map[string]struct{}, len(pubs))
		parts := make([]string, 0, len(pubs))
		for _, p := range pubs {
			proto := strings.TrimSpace(p.Protocol)
			if proto == "" {
				proto = "tcp"
			}
			var entry string
			if p.PublishedPort > 0 {
				if strings.TrimSpace(p.URL) != "" {
					entry = fmt.Sprintf("%s:%d->%d/%s", strings.TrimSpace(p.URL), p.PublishedPort, p.TargetPort, proto)
				} else {
					entry = fmt.Sprintf("%d->%d/%s", p.PublishedPort, p.TargetPort, proto)
				}
			} else if p.TargetPort > 0 {
				entry = fmt.Sprintf("%d/%s", p.TargetPort, proto)
			}
			if entry != "" {
				if _, dup := seen[entry]; !dup {
					seen[entry] = struct{}{}
					parts = append(parts, entry)
				}
			}
		}
		return strings.Join(parts, ", ")
	}

	var fallback string
	if err := json.Unmarshal(raw, &fallback); err == nil {
		return strings.TrimSpace(fallback)
	}
	return ""
}
