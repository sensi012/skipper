package build

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// DiscoveredService describes a buildable service found in a subdirectory.
type DiscoveredService struct {
	Name       string
	Path       string
	Runtime    LanguageRuntime
	FilesFound []string
}

var skipDiscoverDirs = map[string]bool{
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	"target":       true,
	"venv":         true,
	"__pycache__":  true,
	"bin":          true,
	"obj":          true,
	"coverage":     true,
}

// DiscoverServices walks subdirectories up to maxDepth levels below root to locate
// services with a Dockerfile or supported language stack marker.
func (b *CNBBuilder) DiscoverServices(ctx context.Context, root string, maxDepth int) ([]DiscoveredService, error) {
	if strings.TrimSpace(root) == "" {
		root = "."
	}
	if maxDepth <= 0 {
		maxDepth = 2
	}
	root = filepath.Clean(root)

	var services []DiscoveredService
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if !d.IsDir() {
			return nil
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}

		name := d.Name()
		if strings.HasPrefix(name, ".") || skipDiscoverDirs[name] {
			return filepath.SkipDir
		}

		slashRel := filepath.ToSlash(rel)
		depth := strings.Count(slashRel, "/") + 1
		if depth > maxDepth {
			return filepath.SkipDir
		}

		det, err := b.Detect(ctx, path)
		if err != nil {
			return err
		}
		if det.Runtime != RuntimeUnknown {
			services = append(services, DiscoveredService{
				Name:       sanitizeDiscoveredName(slashRel),
				Path:       path,
				Runtime:    det.Runtime,
				FilesFound: det.FilesFound,
			})
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(services, func(i, j int) bool {
		return services[i].Path < services[j].Path
	})
	return services, nil
}

// DiscoverServicesOrRoot scans subdirectories up to maxDepth levels below root; if no child
// services are found, it falls back to checking root itself (depth 0) so running --discover
// inside a standalone service folder works seamlessly.
func (b *CNBBuilder) DiscoverServicesOrRoot(ctx context.Context, root string, maxDepth int) ([]DiscoveredService, bool, error) {
	if strings.TrimSpace(root) == "" {
		root = "."
	}
	svcs, err := b.DiscoverServices(ctx, root, maxDepth)
	if err != nil {
		return nil, false, err
	}
	if len(svcs) > 0 {
		return svcs, false, nil
	}

	det, err := b.Detect(ctx, root)
	if err != nil {
		return nil, false, err
	}
	if det.Runtime == RuntimeUnknown {
		return nil, false, nil
	}

	absRoot, absErr := filepath.Abs(root)
	baseName := filepath.Base(root)
	if absErr == nil {
		baseName = filepath.Base(absRoot)
	}
	return []DiscoveredService{
		{
			Name:       sanitizeDiscoveredName(baseName),
			Path:       filepath.Clean(root),
			Runtime:    det.Runtime,
			FilesFound: det.FilesFound,
		},
	}, true, nil
}

// DetectExposedPort inspects a Dockerfile in dir (or explicit dockerfilePath) and returns the
// first valid port declared via an EXPOSE instruction, or 0 if none is found.
func DetectExposedPort(dir, dockerfilePath string) int {
	dfPath := strings.TrimSpace(dockerfilePath)
	if dfPath == "" {
		dfPath = filepath.Join(dir, "Dockerfile")
	} else if !filepath.IsAbs(dfPath) {
		dfPath = filepath.Join(dir, dfPath)
	}

	data, err := os.ReadFile(dfPath)
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 2 || !strings.EqualFold(fields[0], "EXPOSE") {
			continue
		}
		for _, tok := range fields[1:] {
			portPart := strings.Split(tok, "/")[0]
			if p, err := strconv.Atoi(portPart); err == nil && p > 0 && p <= 65535 {
				return p
			}
		}
	}
	return 0
}

func sanitizeDiscoveredName(rel string) string {
	lower := strings.ToLower(strings.TrimSpace(rel))
	var b strings.Builder
	prevDash := false
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "service"
	}
	return out
}
