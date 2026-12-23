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

// ClaudeLaunch is how a pane runs Claude Code for a role `worker_backends` puts on claude, each an
// absolute path boot resolved: the `claude` executable (LEGION_CLAUDE_PATH, else PATH's), the
// claude-envoy plugin's package root (LEGION_CLAUDE_PLUGIN_DIR), whose `legion/` directory holds
// each role's generated plugins and whose `dist/envoy-channel.js` is the MCP server every Claude
// pane runs, and the `bun` that server runs on.
type ClaudeLaunch struct {
	Binary, PluginDir, Bun string
}

// NewClaudeLauncher is Claude Code's launch, from what boot resolved.
func NewClaudeLauncher(launch ClaudeLaunch) Launcher {
	return claudeLauncher{launch: launch}
}

type claudeLauncher struct{ launch ClaudeLaunch }

// Marker is " claude-bridge -- ", the `legion` subcommand and its separator that the pane's
// command line runs Claude Code under (claudeInnerCommand).
func (claudeLauncher) Marker() string { return " claude-bridge -- " }

// ClaudeMCPServer is the name the pane's one MCP server is configured under, which prefixes each of
// its tools in Claude Code: `mcp__legion__legion`, `mcp__legion__envoy_publish`, …
const ClaudeMCPServer = claudelaunch.MCPServer

// ClaudeConfigDir is a claim's own Claude Code directory, its CLAUDE_CONFIG_DIR: the session
// transcripts `--resume` reads, the MCP configuration, and the phase-stall record the pane's
// Legion MCP server keeps (packages/claude-envoy/src/legion-phase-hook.ts). It is named
// for the claim token, under the state directory but outside its secrets, so it outlives every
// launch of the claim and no secret pruning removes it.
func ClaudeConfigDir(stateDir string, token claim.Token) string {
	return filepath.Join(ClaudeConfigRoot(stateDir), string(token))
}

// ClaudeConfigRoot is the directory under stateDir that holds every claim's own Claude Code
// directory (ClaudeConfigDir).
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

// SessionsDir is the claim's own Claude Code projects directory, under which Claude Code keeps each
// transcript as `<folder named for the working directory>/<session id>.jsonl`: the directory a
// resumed transcript must be under (claudeResumeSession).
func (claudeLauncher) SessionsDir(spec runtime.SpawnSpec, host Host, _ map[string]string, _ string) (string, error) {
	return filepath.Join(ClaudeConfigDir(host.StateDir, spec.Claim), "projects"), nil
}

// Launch is the inner command and the extra -e pairs of a Claude Code launch: the claim's
// directory made, its MCP configuration written, the session it starts or continues, and
// promptFile as the system prompt.
//
// Under a pane user the claim's directory and the `claude` directory above it are the pane
// user's to write — Claude Code keeps its transcripts and its phase-stall record there as that
// user — so both are 02770 of that user's group (paneuser.Modes.SharedDir), each is made under a
// descriptor of the directory above it opened following no symlink, and one an earlier run
// left is given that mode and group too (paneuser.Modes.MakeDirForPaneUser). Because the pane
// user writes `<state_dir>/claude`, a pane may put a symlink of its own where an earlier launch
// made `claude/<claim>`: the maker refuses the path, naming it, rather than make a directory or
// give what the symlink names to that user's group, and the launch fails with that error,
// deleting nothing. Without a pane user both are made 0700 by os.MkdirAll alone, as every launch
// has made them, and one that stands keeps its mode and its owner.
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
	configDir := ClaudeConfigDir(stateDir, token)
	for _, dir := range []string{filepath.Dir(configDir), configDir} {
		if err := modes.MakeDirForPaneUser(dir, modes.SharedDir()); err != nil {
			return "", fmt.Errorf("the Claude Code directory: %w", err)
		}
	}
	return configDir, nil
}

func shareClaudeSessions(stateDir string, token claim.Token, modes paneuser.Modes) error {
	configDir, err := makeClaudeConfigDir(stateDir, token, modes)
	if err != nil {
		return err
	}
	return modes.ShareTheDaemonsTree(filepath.Join(configDir, "projects"))
}
