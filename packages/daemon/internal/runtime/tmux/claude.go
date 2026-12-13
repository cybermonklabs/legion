package tmux

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"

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

// writeClaudeMCPConfig writes the pane's MCP configuration (claudelaunch.MCPConfig) into
// configDir and returns its path. The pane's Claude Code reads it off the daemon's own disk,
// which is why the writing stays here; a pod's launcher writes the same document into its own
// directory. configDir is the pane's own, which the pane can write, so the file is replaced by
// rename (paneuser.Modes.WriteFile) and never opened where it stands: a fifo the pane left at
// its path never holds the spawn waiting for a reader, and a link there is never written
// through. Under a pane user modes gives it that user's group and 0640, since the pane reads it
// as another user, and the write opens configDir with no symlink followed at any step and makes
// and renames the file under that one descriptor: a symlink the pane put at the file's name, or
// at a directory above it, is refused by name and the launch fails, rather than the daemon
// writing where it leads. Without a pane user it is the 0600 every launch has written.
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
		// The pane's recorded transcript continues, refusing a session that is not a transcript of
		// the claim's own Claude Code directory.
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
	return claudeInnerCommand(host.Legion, l.launch, args), claudeEnvironment(configDir, spec.ClaudeMCPIdleBound), nil
}

// makeClaudeConfigDir makes token's own Claude Code directory and the `claude` directory above it
// as Launch does (paneuser.Modes.MakeDirForPaneUser at SharedDir), and answers the claim's.
func makeClaudeConfigDir(stateDir string, token claim.Token, modes paneuser.Modes) (string, error) {
	configDir := ClaudeConfigDir(stateDir, token)
	for _, dir := range []string{filepath.Dir(configDir), configDir} {
		if err := modes.MakeDirForPaneUser(dir, modes.SharedDir()); err != nil {
			return "", fmt.Errorf("the Claude Code directory: %w", err)
		}
	}
	return configDir, nil
}

// shareClaudeSessions gives the pane user what token's Claude Code claim left of its own Claude
// Code directory while it ran as this daemon's own user, before that user's search for the
// session a resume continues reads it (resumedSession): a claim directory, its `projects`, each
// folder there and each transcript an earlier launch with no pane user made, which stand
// owner-only and the daemon's. The claim's directory and the `claude` directory above it are
// brought to the mode a pane enters them by as Launch brings them (makeClaudeConfigDir), and every
// directory and transcript below `projects` the daemon owns to SharedDir and SharedFile of the pane
// user's group (paneuser.Modes.ShareTheDaemonsTree), with no symlink followed, so the search
// reads the transcript and the pane's Claude Code appends to it. What the pane user made there
// already is that user's and is left as it is. Without a pane user nothing here runs.
func shareClaudeSessions(stateDir string, token claim.Token, modes paneuser.Modes) error {
	configDir, err := makeClaudeConfigDir(stateDir, token, modes)
	if err != nil {
		return err
	}
	return modes.ShareTheDaemonsTree(filepath.Join(configDir, "projects"))
}
