package claudelaunch

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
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
		"--system-prompt-snapshot", "off",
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

const providerManagedByHost = "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"
const fetchDebugEnv = "BUN_CONFIG_VERBOSE_FETCH"
const environmentKeySettings = `{"env":{"` + fetchDebugEnv + `":"0"}}`

// HoldModelRoute returns env with Claude Code told that its host manages its model route, where env holds the
// role's key: Claude Code then takes the address, a proxy and the key from env and from no settings file.
// It runs no apiKeyHelper then, so an env without a key is the role's own route: the role may have only
// the helper. Each call of a held route goes to the deployment's address, so it alone reports the
// launch's issue (spendTagged).
func HoldModelRoute(env []string) []string {
	if shimwire.EnvValue(env, "ANTHROPIC_API_KEY") == "" {
		return spendTagged(env, false)
	}
	return append(spendTagged(env, true), providerManagedByHost+"=1")
}

const customHeaders = "ANTHROPIC_CUSTOM_HEADERS"

// spendTagged returns env with no line of the header runtime.SpendTagsHeader, in any letter case, in
// ANTHROPIC_CUSTOM_HEADERS, whose lines Claude Code sends with each model call, and with the
// variable's other lines kept. Where held and LEGION_ISSUE is one issue key, it adds one line of that
// header with the launch's tags. held is whether the host holds the model route: Claude Code then
// sends each call to the deployment's address, and reads the variable from the environment alone and
// from no settings file, the checkout's and the launch's own --settings among them. On the role's own
// route the role's settings choose the address, so the launch's issue does not go there.
func spendTagged(env []string, held bool) []string {
	var lines []string
	for _, line := range strings.Split(shimwire.EnvValue(env, customHeaders), "\n") {
		name, _, _ := strings.Cut(line, ":")
		if strings.TrimSpace(line) != "" && !strings.EqualFold(strings.TrimSpace(name), runtime.SpendTagsHeader) {
			lines = append(lines, line)
		}
	}
	if tags := runtime.SpendTags(shimwire.EnvValue(env, "LEGION_ISSUE")); held && tags != "" {
		lines = append(lines, runtime.SpendTagsHeader+": "+tags)
	}
	env = shimwire.WithoutEnv(env, customHeaders)
	if len(lines) == 0 {
		return env
	}
	return append(env, customHeaders+"="+strings.Join(lines, "\n"))
}

// ModelRouteSettings carries either an inline settings argument or a launch-owned file. Beside File,
// PrepareModelRouteOfRole makes QuietFile: the same settings, with every hook off.
type ModelRouteSettings struct {
	Inline    string
	File      string
	QuietFile string
}

// PrepareModelRoute returns the launch settings argument and the native process environment.
// The caller removes any launch-owned settings file after Claude Code exits.
// The host-auth marker keeps the native helper enabled while filtering model-routing variables from settings.
// Command-line settings keep the proxy and TLS trust tied to the host environment and system defaults.
// When system CA paths are absent, empty SSL paths block repository overrides and Claude Code still loads its bundled roots.
// An absent proxy alias takes the host's other spelling so clients that prefer lowercase use the host proxy.
// The helper subprocess receives the original host proxy and trust environment.
// The two routes that the host holds, the environment key's and the helper's, report the launch's
// issue to the model gateway; the role's own route does not, as the role's settings choose its
// address (spendTagged).
func PrepareModelRoute(ctx context.Context, env []string) (ModelRouteSettings, []string, error) {
	dir := shimwire.EnvValue(env, runtime.ClaudeConfigDirVariable)
	return prepareModelRoute(ctx, env, settingsFileIn(dir), checkModelKeyCommand, systemCAFiles, systemCADirectories)
}

// PrepareModelRouteOfRole is PrepareModelRoute for a launcher, which is outside the role. The settings file goes
// into dir, and no symlink is followed on the way there. The command that prints the credential runs through run, as
// a command of the role, and its output stays there: the launcher never holds the credential. The settings hold
// hooks, and they are the only settings where the role has a route of its own.
func PrepareModelRouteOfRole(
	ctx context.Context, env []string, dir string, hooks map[string]any, run func(ctx context.Context, argv, env []string) error,
) (ModelRouteSettings, []string, error) {
	check := func(ctx context.Context, path string, env []string) error {
		return CheckModelKeyCommandOfRole(ctx, path, env, run)
	}
	file := settingsFile{
		create: func() (*os.File, error) {
			path := filepath.Join(dir, settingsFilePrefix+rand.Text()+settingsFileSuffix)
			return rolefile.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		},
		remove: rolefile.Remove,
		quiet:  true,
		hooks:  hooks,
	}
	route, env, err := prepareModelRoute(ctx, env, file, check, systemCAFiles, systemCADirectories)
	if err == nil && route.File == "" && hooks != nil {
		route.Inline, err = withHooks(route.Inline, hooks)
	}
	return route, env, err
}

func withHooks(settings string, hooks map[string]any) (string, error) {
	all := map[string]any{}
	if settings != "" {
		if err := json.Unmarshal([]byte(settings), &all); err != nil {
			return "", fmt.Errorf("read the settings of the model route: %w", err)
		}
	}
	all["hooks"] = hooks
	written, err := json.Marshal(all)
	return string(written), err
}

const settingsFilePrefix, settingsFileSuffix = ".legion-model-route-", ".json"

// settingsFile makes the file of the launch settings, and removes one that could not be written. With quiet it makes
// ModelRouteSettings.QuietFile too.
type settingsFile struct {
	create func() (*os.File, error)
	remove func(path string) error
	quiet  bool
	hooks  map[string]any
}

func (made settingsFile) write(settings map[string]any) (string, error) {
	file, err := made.create()
	if err != nil {
		return "", fmt.Errorf("create Claude Code launch settings: %w", err)
	}
	if err := errors.Join(json.NewEncoder(file).Encode(settings), file.Close()); err != nil {
		_ = made.remove(file.Name())
		return "", fmt.Errorf("write Claude Code launch settings: %w", err)
	}
	return file.Name(), nil
}

// WithoutHooks gives these settings of Claude Code, a JSON object or nothing, with every hook off.
func WithoutHooks(settings string) (map[string]any, error) {
	quiet := map[string]any{}
	if settings != "" {
		if err := json.Unmarshal([]byte(settings), &quiet); err != nil {
			return nil, fmt.Errorf("read the settings of the model route: %w", err)
		}
	}
	quiet[hooksOff] = true
	return quiet, nil
}

const hooksOff = "disableAllHooks"

func settingsFileIn(dir string) settingsFile {
	return settingsFile{
		create: func() (*os.File, error) { return os.CreateTemp(dir, settingsFilePrefix+"*"+settingsFileSuffix) },
		remove: os.Remove,
	}
}

var (
	systemCAFiles = []string{
		"/etc/ssl/cert.pem", "/usr/lib/ssl/cert.pem", "/etc/ssl/certs/ca-certificates.crt",
		"/etc/pki/tls/cert.pem", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/ca-bundle.pem",
		"/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
	}
	systemCADirectories = []string{"/etc/ssl/certs", "/etc/pki/tls/certs"}
)

func prepareModelRoute(
	ctx context.Context, env []string, made settingsFile, check func(ctx context.Context, path string, env []string) error,
	caFiles, caDirectories []string,
) (ModelRouteSettings, []string, error) {
	path := shimwire.EnvValue(env, runtime.ClaudeModelKeyCommandFileVariable)
	if path != "" {
		env = shimwire.WithoutEnv(env, runtime.ClaudeModelKeyCommandFileVariable)
	}
	if shimwire.EnvValue(env, "ANTHROPIC_API_KEY") != "" {
		return ModelRouteSettings{Inline: environmentKeySettings}, HoldModelRoute(env), nil
	}
	if path == "" {
		return ModelRouteSettings{}, spendTagged(env, false), nil
	}
	if err := check(ctx, path, env); err != nil {
		return ModelRouteSettings{}, nil, err
	}
	routeEnv := map[string]string{fetchDebugEnv: "0"}
	var unsetEnv []string
	setHostValue := func(name, fallback string) {
		value := shimwire.EnvValue(env, name)
		if value == "" && !slices.Contains(env, name+"=") {
			value = fallback
			unsetEnv = append(unsetEnv, name)
		}
		routeEnv[name] = value
	}
	for _, pair := range helperProxyPairs {
		setHostValue(pair[0], shimwire.EnvValue(env, pair[1]))
		setHostValue(pair[1], shimwire.EnvValue(env, pair[0]))
	}
	setHostValue("CLAUDE_CODE_HTTP_PROXY", "")
	setHostValue("CLAUDE_CODE_HTTPS_PROXY", "")
	for name, fallback := range modelTrustDefaults(caFiles, caDirectories) {
		setHostValue(name, fallback)
	}
	const ttl = "CLAUDE_CODE_API_KEY_HELPER_TTL_MS"
	routeEnv[ttl] = shimwire.EnvValue(env, ttl)
	if routeEnv[ttl] == "" {
		routeEnv[ttl] = "300000"
	}
	command := "key=$(PATH=" + shellprefix.Literal(shimwire.EnvValue(env, "PATH")) +
		" ENV= BASH_ENV= /bin/sh " + shellprefix.Literal(path) + " 2>/dev/null) || exit \"$?\"; printf '%s\\n' \"$key\""
	if len(unsetEnv) > 0 {
		slices.Sort(unsetEnv)
		command = "unset " + strings.Join(unsetEnv, " ") + "; " + command
	}
	settings := map[string]any{"apiKeyHelper": command, "env": routeEnv, "model": ""}
	if made.hooks != nil {
		settings["hooks"] = made.hooks
	}
	file, err := made.write(settings)
	if err != nil {
		return ModelRouteSettings{}, nil, err
	}
	route := ModelRouteSettings{File: file}
	if made.quiet {
		settings[hooksOff] = true
		if route.QuietFile, err = made.write(settings); err != nil {
			_ = made.remove(file)
			return ModelRouteSettings{}, nil, err
		}
	}
	env = shimwire.WithoutEnv(env, providerManagedByHost)
	env = append(spendTagged(env, true), "CLAUDE_CODE_HOST_AUTH_ENV_VAR=ANTHROPIC_API_KEY")
	return route, env, nil
}

var helperProxyPairs = [][2]string{
	{"HTTP_PROXY", "http_proxy"},
	{"HTTPS_PROXY", "https_proxy"},
	{"ALL_PROXY", "all_proxy"},
	{"NO_PROXY", "no_proxy"},
	{"NPM_CONFIG_PROXY", "npm_config_proxy"},
	{"NPM_CONFIG_HTTP_PROXY", "npm_config_http_proxy"},
	{"NPM_CONFIG_HTTPS_PROXY", "npm_config_https_proxy"},
}

func modelTrustDefaults(caFiles, caDirectories []string) map[string]string {
	caFile := firstSystemCAPath(false, caFiles...)
	caDir := firstSystemCAPath(true, caDirectories...)
	return map[string]string{
		"SSL_CERT_FILE":                     caFile,
		"SSL_CERT_DIR":                      caDir,
		"CLAUDE_CODE_CERT_STORE":            "bundled,system",
		"NODE_TLS_REJECT_UNAUTHORIZED":      "1",
		"NODE_EXTRA_CA_CERTS":               "",
		"BUN_TLS_REFUSE_DISTRUSTED_KEYS":    "",
		"CLAUDE_CODE_CLIENT_CERT":           "",
		"CLAUDE_CODE_CLIENT_KEY":            "",
		"CLAUDE_CODE_CLIENT_KEY_PASSPHRASE": "",
	}
}

func firstSystemCAPath(directory bool, paths ...string) string {
	for _, path := range paths {
		info, err := os.Stat(path)
		if err == nil && (directory && info.IsDir() || !directory && info.Mode().IsRegular()) {
			return path
		}
	}
	return ""
}

const modelKeyCheckTimeout = 30 * time.Second

// The first line keeps a shell that traces its commands from writing the key to standard error.
const roleModelKeyCheck = `exec 2>/dev/null
key=$(/bin/sh "$1") || { echo "model_key_command failed (exit status $?)"; exit 1; }
case $key in *[![:space:]]*) ;; *) echo "model_key_command produced empty output"; exit 1 ;; esac`

// CheckModelKeyCommandOfRole runs the command in the file at path, as the role sees that path, and refuses one that
// fails or prints nothing. Its output stays with the role.
func CheckModelKeyCommandOfRole(
	ctx context.Context, path string, env []string, run func(ctx context.Context, argv, env []string) error,
) error {
	ctx, cancel := context.WithTimeout(ctx, modelKeyCheckTimeout)
	defer cancel()
	err := run(ctx, []string{"/bin/sh", "-c", roleModelKeyCheck, "model_key_command", path}, runtime.WithoutNATSSeeds(env))
	if err != nil && ctx.Err() != nil {
		return fmt.Errorf("model_key_command did not finish: %w", ctx.Err())
	}
	return err
}

func checkModelKeyCommand(ctx context.Context, path string, env []string) error {
	ctx, cancel := context.WithTimeout(ctx, modelKeyCheckTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", path)
	cmd.Env = runtime.WithoutNATSSeeds(env)
	cmd.Stderr = io.Discard
	cmd.WaitDelay = 2 * time.Second
	output, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("model_key_command did not finish: %w", ctx.Err())
		}
		return fmt.Errorf("model_key_command failed (%v)", err)
	}
	if len(bytes.TrimSpace(output)) == 0 {
		return errors.New("model_key_command produced empty output")
	}
	return nil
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

// RecordedTranscript is the transcript of the session that a claim recorded. The recorded file says only
// in which folder it lies: Claude Code names a transcript for its session, so a file with another name holds
// another conversation. A claim that recorded no session keeps the file.
func RecordedTranscript(file, session string) string {
	if file == "" || !IsSessionID(session) {
		return file
	}
	return filepath.Join(filepath.Dir(file), session+".jsonl")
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

var projectName = regexp.MustCompile("[^a-zA-Z0-9]")

// TranscriptPath is where Claude Code keeps the transcript of a session that runs in directory, which
// must be the directory with its symbolic links resolved, as Claude Code sees its working directory.
func TranscriptPath(configDir, directory, session string) string {
	return filepath.Join(configDir, "projects", projectName.ReplaceAllString(directory, "-"), session+".jsonl")
}

// HoldsConversation is whether Claude Code resumes a transcript: it ends on one where it finds no
// conversation. It needs a line of the user or of Claude that is not a subagent's. Where neither has a line,
// an attachment or a line of the system is enough.
func HoldsConversation(transcript io.Reader) (bool, error) {
	lines := bufio.NewReader(transcript)
	subagents, others := false, false
	for {
		line, err := lines.ReadBytes('\n')
		var entry struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
		}
		if json.Unmarshal(line, &entry) == nil {
			switch entry.Type {
			case "user", "assistant":
				if !entry.IsSidechain {
					return true, nil
				}
				subagents = true
			case "attachment", "system":
				others = others || !entry.IsSidechain
			}
		}
		if errors.Is(err, io.EOF) {
			return others && !subagents, nil
		}
		if err != nil {
			return false, err
		}
	}
}

// Resolved is directory with its symbolic links resolved, or directory itself when they cannot be.
func Resolved(directory string) string {
	if resolved, err := filepath.EvalSymlinks(directory); err == nil {
		return resolved
	}
	return directory
}
