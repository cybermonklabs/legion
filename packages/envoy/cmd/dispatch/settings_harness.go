package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/legionsession"
)

const (
	harnessURLSetting           = "DISPATCH_HARNESS_URL"
	harnessReaderDSNSetting     = "DISPATCH_HARNESS_READER_DSN_FILE"
	harnessTokenFileSetting     = "DISPATCH_HARNESS_TOKEN_FILE"
	harnessMCPURLSetting        = "DISPATCH_MCP_URL"
	harnessTestAgentsSetting    = "DISPATCH_TEST_AGENTS"
	harnessTestAgentsDirSetting = "DISPATCH_TEST_AGENTS_DIR"
)

var _ = declareSettingGroup(settingGroup{
	Order: 99,
	Settings: []setting{
		{Name: harnessURLSetting, Required: "no",
			Description: "Opt in to the local Legion harness. Use `tcp://127.0.0.1:<port>` or `tcp://[::1]:<port>`. Unset, Dispatch opens no harness reader and keeps its existing model paths."},
		{Name: harnessReaderDSNSetting, Required: "when `DISPATCH_HARNESS_URL` is set",
			Description: "File containing the Postgres connection string for the harness database's `agentsession_reader` login. Dispatch uses it to verify the session and tool call behind an MCP request. It does not use Dispatch's own database for this read, and it does not accept a login that can read the harness's stored MCP headers or write its session and event tables."},
		{Name: harnessTokenFileSetting, Required: "with `DISPATCH_MCP_URL`",
			Description: "File holding the caller token for Dispatch's workspace-free Rewrite and Define sessions."},
		{Name: harnessMCPURLSetting, Required: "with `DISPATCH_HARNESS_TOKEN_FILE`",
			Description: "HTTP URL of Dispatch's `/api/v2/mcp` route, as reached by the harness. Set both values with the harness URL and reader to use the harness for Rewrite and Define."},
		{Name: harnessTestAgentsSetting, Required: "no", Description: "Allowlisted test agent names, separated by spaces. Requires test hooks and the configured harness."},
		{Name: harnessTestAgentsDirSetting, Required: "with `DISPATCH_TEST_AGENTS`", Description: "Directory containing the named test agent Markdown definitions."},
	},
})

func harnessReaderDSNFile(env settingValues, problems *settingProblems) string {
	endpoint := strings.TrimSpace(env.get(harnessURLSetting))
	if endpoint == "" {
		return ""
	}
	problems.invalid(harnessURLSetting, legionsession.ValidateURL(endpoint))
	file := strings.TrimSpace(env.get(harnessReaderDSNSetting))
	if file == "" {
		problems.invalid(harnessReaderDSNSetting, errors.New("a harness reader connection string file is required when DISPATCH_HARNESS_URL is set"))
	}
	return file
}

type featureHarnessSettings = legionsession.Settings

func harnessFeatureSettings(env settingValues, problems *settingProblems) featureHarnessSettings {
	settings := featureHarnessSettings{
		URL:       strings.TrimSpace(env.get(harnessURLSetting)),
		TokenFile: strings.TrimSpace(env.get(harnessTokenFileSetting)),
		MCPURL:    strings.TrimSpace(env.get(harnessMCPURLSetting)),
	}
	if settings.TokenFile == "" && settings.MCPURL == "" {
		return featureHarnessSettings{}
	}
	if settings.TokenFile == "" {
		problems.invalid(harnessTokenFileSetting, errors.New("required when the Dispatch MCP URL is set"))
	}
	if settings.MCPURL == "" {
		problems.invalid(harnessMCPURLSetting, errors.New("required when the harness caller token file is set"))
	}
	if settings.URL == "" {
		problems.invalid(harnessURLSetting, errors.New("required to run Rewrite and Define on the harness"))
		return featureHarnessSettings{}
	}
	if settings.TokenFile != "" && settings.MCPURL != "" {
		_, err := legionsession.New(settings)
		problems.invalid(harnessMCPURLSetting, err)
	}
	return settings
}

func harnessTestAgents(env settingValues, enabled bool) (map[string]string, error) {
	names := strings.Fields(env.get(harnessTestAgentsSetting))
	directory := strings.TrimSpace(env.get(harnessTestAgentsDirSetting))
	if len(names) == 0 && directory == "" {
		return nil, nil
	}
	if !enabled || len(names) == 0 || directory == "" || len(names) > 32 {
		return nil, errors.New("test agents need test hooks, a configured harness, a directory, and 1–32 allowed names")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, fmt.Errorf("open the test agents directory: %w", err)
	}
	defer root.Close()
	definitions := make(map[string]string, len(names))
	for _, name := range names {
		if len(name) > 64 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" || name[0] == '-' {
			return nil, fmt.Errorf("invalid test agent name %q", name)
		}
		if _, exists := definitions[name]; exists {
			return nil, fmt.Errorf("test agent %q is listed twice", name)
		}
		file, err := root.Open(name + ".md")
		if err != nil {
			return nil, fmt.Errorf("open test agent %q: %w", name, err)
		}
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() {
			_ = file.Close()
			return nil, fmt.Errorf("test agent %q must be a regular file", name)
		}
		const maximum = 128 << 10
		data, err := io.ReadAll(io.LimitReader(file, maximum+1))
		_ = file.Close()
		if err != nil || len(data) > maximum || len(data) == 0 {
			return nil, fmt.Errorf("test agent %q must contain at most %d readable bytes", name, maximum)
		}
		definitions[name] = string(data)
	}
	return definitions, nil
}
