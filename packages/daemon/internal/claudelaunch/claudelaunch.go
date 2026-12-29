package claudelaunch

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type Paths struct {
	Legion, Claude, PluginDir string
}

const MCPServer = "legion"

var rolePlugins = [...]string{"legion", "superpowers", "compound-engineering"}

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

func PluginFiles() []string {
	files := []string{"dist/envoy-channel.js"}
	for _, role := range claim.Roles {
		for _, dir := range RolePluginDirs("", role) {
			files = append(files, filepath.ToSlash(filepath.Join(dir, ".claude-plugin", "plugin.json")))
		}
	}
	return files
}

type Args struct {
	Role       claim.Role
	MCPConfig  string
	Session    string
	Resume     bool
	PromptFile string
	Model      string
}

func Argv(paths Paths, args Args) []string {
	command, _ := argv(paths, args, false)
	return command
}

type Layout struct {
	Argv     []string
	Manifest string
}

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

// Server is a tool server of the agent: the command that runs it, and its whole environment.
type Server struct {
	Args    []string          `json:"args"`
	Command string            `json:"command"`
	Env     map[string]string `json:"env"`
}

// MCPServers are the tool servers of a Claude Code run, by name. A launcher that runs the program
// itself takes them from here, and a run of today's way reads them from the document MCPConfig
// writes.
func MCPServers(bun, pluginDir, configDir string) map[string]Server {
	return map[string]Server{MCPServer: {
		Args:    []string{filepath.Join(pluginDir, "dist", "envoy-channel.js")},
		Command: bun,
		Env:     map[string]string{"CLAUDE_PLUGIN_DATA": filepath.Join(configDir, "envoy-plugin-data")},
	}}
}

func MCPConfig(bun, pluginDir, configDir string) ([]byte, error) {
	return json.Marshal(map[string]any{"mcpServers": MCPServers(bun, pluginDir, configDir)})
}

func Environment(configDir string) []string {
	env := make([]string, 0, 1+len(runtime.ClaudeDisabledFeatures))
	env = append(env, runtime.ClaudeConfigDirVariable+"="+configDir)
	for _, feature := range runtime.ClaudeDisabledFeatures {
		env = append(env, feature+"=1")
	}
	return env
}

// HoldModelRoute returns env with Claude Code told that its host manages its model route, where env holds the
// role's key: Claude Code then takes the address, a proxy and the key from env and from no settings file.
// It runs no apiKeyHelper then, so an env without a key stays as it is: the role may have only the helper.
func HoldModelRoute(env []string) []string {
	if shimwire.EnvValue(env, "ANTHROPIC_API_KEY") == "" {
		return env
	}
	return append(slices.Clone(env), "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST=1")
}

const SessionVariable = "LEGION_CLAUDE_SESSION_ID"

func NewSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

const sessionID = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

var transcript = regexp.MustCompile(`^(` + sessionID + `)\.jsonl$`)

var isSessionID = regexp.MustCompile(`^` + sessionID + `$`)

func IsSessionID(id string) bool {
	return isSessionID.MatchString(id)
}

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

func ResumeSession(configDir, file string) (string, error) {
	if filepath.Dir(filepath.Dir(file)) != filepath.Join(configDir, "projects") {
		return "", fmt.Errorf("the recorded session %s is not a Claude Code transcript under %s", file, configDir)
	}
	session, ok := Transcript(file)
	if !ok {
		return "", fmt.Errorf("the recorded session %s is not named for a Claude Code session id", file)
	}
	return session, nil
}
