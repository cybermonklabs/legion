package tmux

import (
	"fmt"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// ClaudeLaunch names the programs of a Claude Code launch. Adapter and SkillInstaller are those of a
// run whose launcher speaks to Claude Code itself.
type ClaudeLaunch struct {
	Binary, PluginDir, Bun string
	Adapter                []string
	SkillInstaller         string
}

func NewClaudeLauncher(launch ClaudeLaunch) Launcher {
	return claudeLauncher{launch: launch}
}

type claudeLauncher struct{ launch ClaudeLaunch }

func (claudeLauncher) Marker() string { return " claude-bridge -- " }

const ClaudeMCPServer = claudelaunch.MCPServer

func ClaudeConfigDir(stateDir string, token claim.Token) string {
	return filepath.Join(ClaudeConfigRoot(stateDir), string(token))
}

func ClaudeConfigRoot(stateDir string) string { return filepath.Join(stateDir, "claude") }

func writeClaudeMCPConfig(configDir string, launch ClaudeLaunch, modes paneuser.Modes) (string, error) {
	raw, err := claudelaunch.MCPConfig(launch.Bun, launch.PluginDir, configDir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(configDir, "mcp.json")
	if err := modes.WriteFile(path, modes.File(), string(raw)); err != nil {
		return "", fmt.Errorf("write the Claude Code MCP configuration: %w", err)
	}
	return path, nil
}

func claudeInnerCommand(legion string, launch ClaudeLaunch, args claudelaunch.Args) string {
	paths := claudelaunch.Paths{Legion: legion, Claude: launch.Binary, PluginDir: launch.PluginDir}
	return shellprefix.Command(claudelaunch.Argv(paths, args))
}

func claudeEnvironment(configDir string) []string {
	assignments := claudelaunch.Environment(configDir)
	pairs := make([]string, 0, 2*len(assignments))
	for _, assignment := range assignments {
		pairs = append(pairs, "-e", assignment)
	}
	return pairs
}

func (claudeLauncher) SessionsDir(spec runtime.SpawnSpec, host Host, _ map[string]string, _ string) (string, error) {
	return filepath.Join(ClaudeConfigDir(host.StateDir, spec.Claim), "projects"), nil
}

func (l claudeLauncher) Launch(spec runtime.SpawnSpec, host Host, promptFile string) (inner string, pairs []string, err error) {
	configDir, err := makeClaudeConfigDir(host.StateDir, spec.Claim, host.Modes)
	if err != nil {
		return "", nil, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	session, resume := claudelaunch.NewSessionID(), false
	if spec.ResumeSessionFile != "" {
		if session, err = claudelaunch.ResumeSession(configDir, spec.ResumeSessionFile); err != nil {
			return "", nil, fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
		resume = true
	}
	mcpConfig, err := writeClaudeMCPConfig(configDir, l.launch, host.Modes)
	if err != nil {
		return "", nil, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	args := claudelaunch.Args{Role: spec.Role, MCPConfig: mcpConfig, Session: session, Resume: resume, PromptFile: promptFile, Model: spec.Model}
	return claudeInnerCommand(host.Legion, l.launch, args), claudeEnvironment(configDir), nil
}

func makeClaudeConfigDir(stateDir string, token claim.Token, modes paneuser.Modes) (string, error) {
	return makeClaimDir(ClaudeConfigDir(stateDir, token), "the Claude Code directory", modes)
}

func makeClaimDir(path, what string, modes paneuser.Modes) (string, error) {
	for _, dir := range []string{filepath.Dir(path), path} {
		if err := modes.MakeDirForPaneUser(dir, modes.SharedDir()); err != nil {
			return "", fmt.Errorf("%s: %w", what, err)
		}
	}
	return path, nil
}

func shareClaudeSessions(stateDir string, token claim.Token, modes paneuser.Modes) error {
	configDir, err := makeClaudeConfigDir(stateDir, token, modes)
	if err != nil {
		return err
	}
	return modes.ShareTheDaemonsTree(filepath.Join(configDir, "projects"))
}
