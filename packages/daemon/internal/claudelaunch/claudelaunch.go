// Package claudelaunch is the one definition of how Claude Code is launched for a Legion phase
// worker: the agent command around `claude -p`, the session id a launch starts or continues, the
// MCP document naming the one claude-envoy server, and the environment Claude Code reads. A tmux
// pane (runtime/tmux/claude.go) and a Kubernetes pod (runtime/sandbox) run the same worker, so
// both build these shapes here and neither holds a second copy of one.
//
// The package holds no path of its own and resolves none: every executable and directory it names
// is an argument, because the two runtimes find them in different places. Under tmux they are
// boot resolved from LEGION_CLAUDE_PATH, LEGION_BUN_PATH and LEGION_CLAUDE_PLUGIN_DIR on the
// daemon's own host (internal/daemon/launchers.go); under Kubernetes the bun and the plugin root
// are the worker image's constants, which the daemon never sees, and `claude` is the copy the
// generation's start script installed from the image's pin onto the issue's volume
// (runtime/sandbox, claudeCodeBlock), since the image carries no Claude Code. Nor does anything
// here touch a file: the MCP document is returned as bytes, and each runtime writes it where that
// runtime keeps it.
package claudelaunch

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Paths are the absolute paths a Claude Code agent command names, each resolved by the caller: the
// `legion` executable whose claude-bridge subcommand runs the worker's turns, the `claude`
// executable it runs, and the claude-envoy plugin's package root. Current images hold generated
// plugins under `legion/roles/<role>/` (RolePluginDirs); older images hold one `legion/` plugin.
// The root's `dist/envoy-channel.js` is the MCP server every worker runs (MCPConfig).
type Paths struct {
	Legion, Claude, PluginDir string
}

// MCPServer is the name a worker's one MCP server is configured under, which prefixes each of its
// tools in Claude Code: `mcp__legion__legion`, `mcp__legion__envoy_publish`, …
const MCPServer = "legion"

// rolePlugins are the plugins claude-envoy's build writes for each row of the role skill table,
// each in a directory of its own named for the plugin, under `legion/roles/<row>/`
// (packages/claude-envoy/scripts/build.ts, buildLegionPlugin). `legion` is Legion's own: the
// row's Legion skills, the task agents and the phase reminder's hooks. Each other is a community
// package Legion pins, under the plugin name that package gives itself, holding the row's skills
// of that package and its LICENSE and no other file of it: a community skill calls its siblings
// by that name (`superpowers:writing-plans`), so each must load under it. A plugin holds the
// skills of its row alone, since Claude Code loads a plugin's skills whole and a permission rule
// can deny a skill but not hide it. The build writes every one for every row, so the launch needs
// no table of which row has which; the release's check of a build
// (.github/scripts/release-push.sh check-built) and the image probe
// (capabilities.ClaudePluginFiles) hold a build to this same list.
var rolePlugins = [...]string{"legion", "superpowers", "compound-engineering"}

// RolePluginDirs selects the role's plugins under legion/roles/<row>, one per source.
func RolePluginDirs(pluginDir string, row claim.Role) []string {
	dirs := make([]string, len(rolePlugins))
	for i, plugin := range rolePlugins {
		dirs[i] = rolePluginDir(pluginDir, row, plugin)
	}
	return dirs
}

func rolePluginDir(pluginDir string, row claim.Role, plugin string) string {
	return filepath.Join(pluginDir, "legion", "roles", string(row), plugin)
}

// PluginFiles are the slash-separated files a current Claude image must hold under the plugin
// root: the channel server and every role plugin's manifest.
func PluginFiles() []string {
	files := []string{"dist/envoy-channel.js"}
	for _, role := range claim.Roles {
		for _, dir := range RolePluginDirs("", role) {
			files = append(files, filepath.ToSlash(filepath.Join(dir, ".claude-plugin", "plugin.json")))
		}
	}
	return files
}

// Args are what one launch of Claude Code names beyond its host's Paths: the Role, the path of
// the worker's MCP document (MCPConfig's bytes), the session — Session, a fresh one's id, or with
// Resume the one ResumeSession read — the file PromptFile the runtime wrote the system prompt to,
// and Model, the model the launch runs (runtime.SpawnSpec.Model), "" naming none, so that Claude
// Code runs its own default.
type Args struct {
	Role       claim.Role
	MCPConfig  string
	Session    string
	Resume     bool
	PromptFile string
	Model      string
}

// Argv is the current-layout agent command a Legion phase worker's Claude Code runs under.
// Tmux uses it directly; sandbox uses Layouts to select from the worker's files after setup.
// Both run `legion claude-bridge` around `claude -p` in stream-json both ways, re-emitting
// each user message taken from stdin
// (`--replay-user-messages`, which is how the bridge answers an Envoy delivery once Claude Code
// has taken it), with its thinking summarized rather than withheld
// (`--thinking-display summarized`, so a worker's thinking reaches the pane and the Agents page
// as text; the default, `updates`, writes a thinking block with no text in it), with every
// permission granted (a headless worker has no one to ask), only the MCP server args.MCPConfig
// names (an operator's own servers never load), the claude-envoy plugin and the generated plugins
// selected for the role for their skills, agents and the `dispatch` command,
// `--model` where args names a model, the session — `--session-id` for a fresh one, `--resume`
// to continue one — and the system prompt, `--append-system-prompt-file` naming args.PromptFile.
// A `-p` session is offered no `AskUserQuestion` (measured on 2.1.310 and 2.1.311 by
// packages/claude-envoy/tests/legion-phase-hook-claude.test.ts), so a role reaches its person
// through Dispatch alone, and no flag takes that tool away.
//
// The prompt rides a file, under either runtime, for the reason an Oh My Pi launch's does
// (runtime.SystemPromptFile). Claude Code sends the whole file as its appended system prompt and
// refuses to start on one that is missing ("Append
// system prompt file not found"), measured on 2.1.310, the worker image's pin
// (docker/claude-code), and on 2.1.311, `.claude-code-pin`'s.
func Argv(paths Paths, args Args) []string {
	command, _ := argv(paths, args, false)
	return command
}

// Layout keeps a manifest paired with the command that loads its Legion plugin.
type Layout struct {
	Argv     []string
	Manifest string
}

// Layouts supplies both plugin layouts so the sandbox can select from the worker's files after setup.
func Layouts(paths Paths, args Args) (current, legacy Layout) {
	var currentDir, legacyDir string
	current.Argv, currentDir = argv(paths, args, false)
	current.Manifest = filepath.Join(currentDir, ".claude-plugin", "plugin.json")
	legacy.Argv, legacyDir = argv(paths, args, true)
	legacy.Manifest = filepath.Join(legacyDir, ".claude-plugin", "plugin.json")
	return current, legacy
}

func argv(paths Paths, args Args, legacy bool) ([]string, string) {
	flag := "--session-id"
	if args.Resume {
		flag = "--resume"
	}
	argv := []string{
		paths.Legion, "claude-bridge", "--", paths.Claude,
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--replay-user-messages",
		"--thinking-display", "summarized",
		"--permission-mode", "bypassPermissions",
		"--strict-mcp-config", "--mcp-config", args.MCPConfig,
		"--plugin-dir", paths.PluginDir,
	}
	var legionDir string
	if legacy {
		legionDir = filepath.Join(paths.PluginDir, "legion")
		argv = append(argv, "--plugin-dir", legionDir)
	} else if claim.IsDeploymentRole(args.Role) {
		// Deployment roles have no generated row. The implementer's Legion plugin preserves the
		// phase hooks and task agents without loading another role's community skills.
		legionDir = rolePluginDir(paths.PluginDir, claim.RoleImplementer, "legion")
		argv = append(argv, "--plugin-dir", legionDir)
	} else {
		for _, plugin := range rolePlugins {
			dir := rolePluginDir(paths.PluginDir, args.Role, plugin)
			if plugin == "legion" {
				legionDir = dir
			}
			argv = append(argv, "--plugin-dir", dir)
		}
	}
	if args.Model != "" {
		argv = append(argv, "--model", args.Model)
	}
	return append(argv, flag, args.Session, "--append-system-prompt-file", args.PromptFile), legionDir
}

// MCPConfig is the worker's MCP document, the JSON `--mcp-config` reads: the claude-envoy server
// under MCPServer, run by bun from pluginDir's `dist/envoy-channel.js`, its plugin data under
// configDir. Claude Code runs the server with the worker's own environment, which names the
// daemon, Envoy and Dispatch. The caller writes the bytes where its runtime keeps them.
func MCPConfig(bun, pluginDir, configDir string) ([]byte, error) {
	config := map[string]any{"mcpServers": map[string]any{MCPServer: map[string]any{
		"command": bun,
		"args":    []string{filepath.Join(pluginDir, "dist", "envoy-channel.js")},
		"env":     map[string]string{"CLAUDE_PLUGIN_DATA": filepath.Join(configDir, "envoy-plugin-data")},
	}}}
	return json.Marshal(config)
}

// Environment is what a Claude Code worker carries beside its runtime's own pairs, each a
// `NAME=VALUE`: its Claude Code configuration directory (runtime.ClaudeConfigDirVariable), and
// Claude Code's scheduled prompts off (runtime.ClaudeDisabledFeatures, each set to 1), since a
// prompt of the clock's is a turn no task of the daemon's asked for. Background tasks are not
// turned off: a background result wakes Claude Code into a turn of its own, which the bridge
// reports to the daemon as a turn (internal/claudebridge).
func Environment(configDir string) []string {
	env := make([]string, 0, 1+len(runtime.ClaudeDisabledFeatures))
	env = append(env, runtime.ClaudeConfigDirVariable+"="+configDir)
	for _, feature := range runtime.ClaudeDisabledFeatures {
		env = append(env, feature+"=1")
	}
	return env
}

// SessionVariable is how the Kubernetes runtime tells a pod's role launcher that a generation runs
// Claude Code, and which session: the id the agent command starts or resumes, set in the start
// command's environment of every Claude launch and of nothing else, never under tmux. The launcher
// keeps that session's transcript and its phase-reminder record in Oh My Pi's session table while
// the generation runs (internal/launcher, claude.go), since the pod's disk dies with the pod, and
// the claim boot of claude-envoy waits for the launcher's first save before it registers the
// transcript (packages/claude-envoy, src/legion-claim.ts).
const SessionVariable = "LEGION_CLAUDE_SESSION_ID"

// SaveGateVariable, set to "1", tells a Claude launch's bridge that its pod's disk dies with the
// pod: the Kubernetes runtime sets it for each Claude launch whose pod keeps no volume, never for
// one that keeps its volume and never under tmux. The bridge then counts a transcript row as
// durable only once the launcher's committed save covers it too (SavedLengthSuffix), since a
// restart in a new pod restores the transcript from that save alone.
const SaveGateVariable = "LEGION_CLAUDE_SAVE_GATE"

// SavedLengthSuffix names the file the launcher writes beside a kept transcript after each save
// of it that committed, and after its restore, `<transcript>.legion-saved-len`: the JSON
// {"dev":…,"ino":…,"saved":…}, the file the saved bytes were read from and how many of its first
// bytes the session table holds. Only the launcher writes it, by a rename, so a reader sees a
// whole one.
const SavedLengthSuffix = ".legion-saved-len"

// SavedLength is the content of a SavedLengthSuffix file.
type SavedLength struct {
	Dev   uint64 `json:"dev"`
	Ino   uint64 `json:"ino"`
	Saved int64  `json:"saved"`
}

// NewSessionID is a random (version 4) UUID, the form `--session-id` takes.
func NewSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// sessionID is the form of a Claude Code session id, a lowercase uuid.
const sessionID = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

// transcript is the name of a transcript Claude Code writes, `<session>.jsonl`, its one group the
// session id.
var transcript = regexp.MustCompile(`^(` + sessionID + `)\.jsonl$`)

// isSessionID matches the whole of a session id, and nothing longer.
var isSessionID = regexp.MustCompile(`^` + sessionID + `$`)

// IsSessionID reports whether id is a Claude Code session id, by the rule a transcript's name
// (Transcript) holds it to: a uuid, with no separator or dot that could lead a path built from it
// outside its directory.
func IsSessionID(id string) bool {
	return isSessionID.MatchString(id)
}

// Transcript is the session id of file when file is a transcript Claude Code writes —
// `<CLAUDE_CONFIG_DIR>/projects/<cwd>/<session>.jsonl`, wherever that configuration directory is —
// and ok false for any other path. A pod keeps a role's configuration directory on the issue's
// volume and a tmux pane the claim's under the daemon's state directory, and a reader of a recorded
// session is told neither, so the shape is the whole test: no Oh My Pi session file, named for a
// timestamp and a counter, has it.
func Transcript(file string) (session string, ok bool) {
	if filepath.Base(filepath.Dir(filepath.Dir(file))) != "projects" {
		return "", false
	}
	match := transcript.FindStringSubmatch(filepath.Base(file))
	if match == nil {
		return "", false
	}
	return match[1], true
}

// ResumeSession is the session id a recorded transcript continues, refusing a recorded session
// that is not a transcript (Transcript) of the claim's own Claude Code directory: an Oh My Pi
// session, recorded before the role's backend changed, which `--resume` could not continue.
func ResumeSession(configDir, file string) (string, error) {
	if filepath.Dir(filepath.Dir(file)) != filepath.Join(configDir, "projects") {
		return "", fmt.Errorf("the recorded session %s is not a Claude Code transcript under %s: the role's backend changed since it was recorded", file, configDir)
	}
	session, ok := Transcript(file)
	if !ok {
		return "", fmt.Errorf("the recorded session %s is not named for a Claude Code session id", file)
	}
	return session, nil
}

// JournalPath is where the Claude Code bridge of sessionID keeps its delivery journal, config
// being the Claude configuration directory. It is defined here because the bridge, which writes the
// journal, and the launcher, which restores it on a resume, are separate processes.
func JournalPath(config, sessionID string) string {
	return filepath.Join(config, "legion-bridge", sessionID+".jsonl")
}
