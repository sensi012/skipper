package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/sensi012/skipper/pkg/mcp"
	"github.com/spf13/cobra"
)

const openCodeSchemaURL = "https://opencode.ai/config.json"

func newMCPConfigCmd() *cobra.Command {
	var client string
	var binary string
	var write bool
	var outPath string

	cmd := &cobra.Command{
		Use:   "config",
		Short: "Print or write MCP client configuration for OpenCode, Claude, Cursor, Windsurf, Antigravity, VS Code, or Codex",
		RunE: func(cmd *cobra.Command, args []string) error {
			normalizedClient := strings.ToLower(strings.TrimSpace(client))
			switch normalizedClient {
			case "opencode", "claude", "cursor", "windsurf", "antigravity", "vscode", "codex":
			default:
				return fmt.Errorf("unsupported MCP client %q: supported clients are opencode, claude, cursor, windsurf, antigravity, vscode, codex", client)
			}

			bin := strings.TrimSpace(binary)
			if bin == "" {
				bin = "skipper"
			}

			if !write {
				if normalizedClient == "codex" {
					_, err := io.WriteString(cmd.OutOrStdout(), formatCodexTOMLBlock(bin)+"\n")
					return err
				}
				payload := buildMCPConfigPayload(normalizedClient, bin)
				data, err := json.MarshalIndent(payload, "", "  ")
				if err != nil {
					return fmt.Errorf("marshal MCP config: %w", err)
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s\n", data)
				return err
			}

			targetPath, err := resolveMCPConfigOutPath(normalizedClient, outPath)
			if err != nil {
				return err
			}

			if normalizedClient == "codex" {
				if err := writeCodexTOMLConfig(targetPath, bin); err != nil {
					return err
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "==> Wrote Skipper MCP config for %s to %s\n", normalizedClient, targetPath)
				return err
			}

			root, err := loadExistingMCPConfig(targetPath)
			if err != nil {
				return err
			}

			if err := mergeSkipperMCPConfig(root, normalizedClient, bin, targetPath); err != nil {
				return err
			}

			if err := writeJSONConfigFile(targetPath, root); err != nil {
				return err
			}

			_, err = fmt.Fprintf(cmd.OutOrStdout(), "==> Wrote Skipper MCP config for %s to %s\n", normalizedClient, targetPath)
			return err
		},
	}

	cmd.Flags().StringVar(&client, "client", "opencode", "Target MCP client: opencode, claude, cursor, windsurf, antigravity, vscode, or codex")
	cmd.Flags().StringVar(&binary, "binary", "skipper", "Skipper binary path or name to invoke")
	cmd.Flags().BoolVar(&write, "write", false, "Write or merge configuration into target config file")
	cmd.Flags().StringVar(&outPath, "out", "", "Target config file path when --write is set")

	return cmd
}

func newMCPSkillCmd() *cobra.Command {
	var outPath string

	cmd := &cobra.Command{
		Use:   "skill",
		Short: "Print or export the Skipper SKILL.md guide for AI coding agents (OpenCode, Claude, Cursor, Antigravity, Windsurf, VS Code, Codex)",
		RunE: func(cmd *cobra.Command, args []string) error {
			target := strings.TrimSpace(outPath)
			if target == "" {
				_, err := io.WriteString(cmd.OutOrStdout(), mcp.EmbeddedSkillMarkdown)
				return err
			}

			if err := ensureParentDir(target); err != nil {
				return err
			}
			if err := os.WriteFile(target, []byte(mcp.EmbeddedSkillMarkdown), 0o644); err != nil {
				return fmt.Errorf("write skill file %s: %w", target, err)
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "==> Wrote Skipper SKILL.md to %s\n", target)
			return err
		},
	}

	cmd.Flags().StringVar(&outPath, "out", "", "Write SKILL.md content to the specified file path")
	return cmd
}

func buildMCPConfigPayload(client, binary string) map[string]interface{} {
	switch client {
	case "opencode":
		return map[string]interface{}{
			"$schema": openCodeSchemaURL,
			"mcp": map[string]interface{}{
				"skipper": openCodeSkipperEntry(binary),
			},
		}
	case "vscode":
		return map[string]interface{}{
			"servers": map[string]interface{}{
				"skipper": vsCodeSkipperEntry(binary),
			},
		}
	default:
		return map[string]interface{}{
			"mcpServers": map[string]interface{}{
				"skipper": standardSkipperEntry(binary),
			},
		}
	}
}

func openCodeSkipperEntry(binary string) map[string]interface{} {
	return map[string]interface{}{
		"type":    "local",
		"command": []string{binary, "mcp"},
		"enabled": true,
	}
}

func standardSkipperEntry(binary string) map[string]interface{} {
	return map[string]interface{}{
		"command": binary,
		"args":    []string{"mcp"},
	}
}

func vsCodeSkipperEntry(binary string) map[string]interface{} {
	return map[string]interface{}{
		"type":    "stdio",
		"command": binary,
		"args":    []string{"mcp"},
	}
}

func formatCodexTOMLBlock(binary string) string {
	return fmt.Sprintf("[mcp_servers.skipper]\ncommand = %s\nargs = [\"mcp\"]", strconv.Quote(binary))
}

func resolveMCPConfigOutPath(client, outPath string) (string, error) {
	if trimmed := strings.TrimSpace(outPath); trimmed != "" {
		return trimmed, nil
	}
	switch client {
	case "opencode":
		return "opencode.json", nil
	case "claude":
		return ".mcp.json", nil
	case "cursor":
		return filepath.Join(".cursor", "mcp.json"), nil
	case "vscode":
		return filepath.Join(".vscode", "mcp.json"), nil
	case "antigravity":
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", fmt.Errorf("resolve home directory for %s config: %w", client, err)
		}
		return filepath.Join(home, ".gemini", "config", "mcp_config.json"), nil
	case "windsurf":
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", fmt.Errorf("resolve home directory for %s config: %w", client, err)
		}
		return filepath.Join(home, ".codeium", "windsurf", "mcp_config.json"), nil
	case "codex":
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", fmt.Errorf("resolve home directory for %s config: %w", client, err)
		}
		return filepath.Join(home, ".codex", "config.toml"), nil
	default:
		return "", fmt.Errorf("unsupported MCP client %q", client)
	}
}

func writeCodexTOMLConfig(path, binary string) error {
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read existing config %s: %w", path, err)
	}
	merged := mergeCodexTOML(string(raw), binary)
	if err := ensureParentDir(path); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(merged), 0o644); err != nil {
		return fmt.Errorf("write config file %s: %w", path, err)
	}
	return nil
}

func mergeCodexTOML(existing, binary string) string {
	block := formatCodexTOMLBlock(binary)
	normalized := strings.ReplaceAll(existing, "\r\n", "\n")
	if strings.TrimSpace(normalized) == "" {
		return block + "\n"
	}

	lines := strings.Split(normalized, "\n")
	startIdx := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "[mcp_servers.skipper]" {
			startIdx = i
			break
		}
	}

	if startIdx == -1 {
		trimmed := strings.TrimRight(normalized, "\n")
		return trimmed + "\n\n" + block + "\n"
	}

	endIdx := len(lines)
	for i := startIdx + 1; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			endIdx = i
			break
		}
	}

	var out []string
	out = append(out, lines[:startIdx]...)
	out = append(out, strings.Split(block, "\n")...)
	if endIdx < len(lines) {
		out = append(out, "")
		out = append(out, lines[endIdx:]...)
	}
	return strings.TrimRight(strings.Join(out, "\n"), "\n") + "\n"
}

func loadExistingMCPConfig(path string) (map[string]interface{}, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return map[string]interface{}{}, nil
		}
		return nil, fmt.Errorf("read existing config %s: %w", path, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return map[string]interface{}{}, nil
	}
	var root map[string]interface{}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("parse existing config %s: %w", path, err)
	}
	if root == nil {
		root = map[string]interface{}{}
	}
	return root, nil
}

func mergeSkipperMCPConfig(root map[string]interface{}, client, binary, targetPath string) error {
	sectionKey := "mcpServers"
	var entry map[string]interface{}
	switch client {
	case "opencode":
		sectionKey = "mcp"
		if _, ok := root["$schema"]; !ok {
			root["$schema"] = openCodeSchemaURL
		}
		entry = openCodeSkipperEntry(binary)
	case "vscode":
		sectionKey = "servers"
		entry = vsCodeSkipperEntry(binary)
	default:
		entry = standardSkipperEntry(binary)
	}

	sectionMap := map[string]interface{}{}
	if raw, exists := root[sectionKey]; exists && raw != nil {
		existing, ok := raw.(map[string]interface{})
		if !ok {
			return fmt.Errorf("existing %s has non-object %q field", targetPath, sectionKey)
		}
		sectionMap = existing
	}

	sectionMap["skipper"] = entry
	root[sectionKey] = sectionMap
	return nil
}

func ensureParentDir(path string) error {
	dir := filepath.Dir(path)
	if dir == "" || dir == "." {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create directory %s: %w", dir, err)
	}
	return nil
}

func writeJSONConfigFile(path string, payload map[string]interface{}) error {
	if err := ensureParentDir(path); err != nil {
		return err
	}
	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal MCP config: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write config file %s: %w", path, err)
	}
	return nil
}
