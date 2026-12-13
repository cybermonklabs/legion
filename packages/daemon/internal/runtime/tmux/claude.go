package tmux

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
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
	return filepath.Join(stateDir, "claude", string(token))
}

// writeClaudeMCPConfig writes the pane's MCP configuration (claudelaunch.MCPConfig) into configDir,
// 0600, and returns its path. The pane's Claude Code reads it off the daemon's own disk, which is
// why the writing stays here; a pod's launcher writes the same document into its own directory.
// configDir is the pane's own, which the pane can write, so the file is replaced by rename
// (runtime.ReplaceFile) and never opened where it stands: a fifo the pane left at its path never
// holds the spawn waiting for a reader, and a link there is never written through.
func writeClaudeMCPConfig(configDir string, launch ClaudeLaunch) (string, error) {
	raw, err := claudelaunch.MCPConfig(launch.Bun, launch.PluginDir, configDir)
	if err != nil {
		return "", err
	}
	path := filepath.Join(configDir, "mcp.json")
	if err := runtime.ReplaceFile(path, string(raw)); err != nil {
		return "", fmt.Errorf("write the Claude Code MCP configuration: %w", err)
	}
	return path, nil
}

// claudeInnerCommand is the command the shim runs for a Claude Code role: the agent command
// claudelaunch.Argv builds from the pane's boot-resolved paths and args, ending in
// `--append-system-prompt-file` on args.PromptFile, every word quoted for the pane's shell.
func claudeInnerCommand(legion string, launch ClaudeLaunch, args claudelaunch.Args) string {
	paths := claudelaunch.Paths{Legion: legion, Claude: launch.Binary, PluginDir: launch.PluginDir}
	return shellprefix.Command(claudelaunch.Argv(paths, args))
}

// claudeEnvironment are the -e pairs a Claude Code pane carries beside every pane's: tmux's form of
// the environment claudelaunch.Environment names, the claim's own configuration directory included.
// The final pane environment raises explicit idle settings too, after all sources are merged.
func claudeEnvironment(configDir string, idleBound time.Duration) []string {
	assignments := claudelaunch.Environment(configDir, idleBound)
	pairs := make([]string, 0, 2*len(assignments))
	for _, assignment := range assignments {
		pairs = append(pairs, "-e", assignment)
	}
	return pairs
}

func claudeIdlePairs(pairs []string, idleBound time.Duration) []string {
	value := claudelaunch.IdleTimeout(idleBound)
	kept := pairs[:0]
	for i := 0; i < len(pairs); i += 2 {
		name, explicit, _ := strings.Cut(pairs[i+1], "=")
		if name == claudelaunch.IdleTimeoutVariable {
			value = claudelaunch.IdleTimeout(idleBound, value, explicit)
		} else {
			kept = append(kept, pairs[i], pairs[i+1])
		}
	}
	return append(kept, "-e", claudelaunch.IdleTimeoutVariable+"="+value)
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
func (l claudeLauncher) Launch(spec runtime.SpawnSpec, host Host, promptFile string) (inner string, pairs []string, err error) {
	configDir := ClaudeConfigDir(host.StateDir, spec.Claim)
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		return "", nil, fmt.Errorf("spawn %s: the Claude Code directory: %w", spec.Claim, err)
	}
	session, resume := claudelaunch.NewSessionID(), false
	if spec.ResumeSessionFile != "" {
		// The pane's recorded transcript continues, refusing a session that is not a transcript of
		// the claim's own Claude Code directory.
		if session, err = claudelaunch.ResumeSession(configDir, spec.ResumeSessionFile); err != nil {
			return "", nil, fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
		resume = true
	}
	mcpConfig, err := writeClaudeMCPConfig(configDir, l.launch)
	if err != nil {
		return "", nil, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	args := claudelaunch.Args{Role: spec.Role, MCPConfig: mcpConfig, Session: session, Resume: resume, PromptFile: promptFile, Model: spec.Model}
	return claudeInnerCommand(host.Legion, l.launch, args), claudeEnvironment(configDir, spec.ClaudeMCPIdleBound), nil
}
