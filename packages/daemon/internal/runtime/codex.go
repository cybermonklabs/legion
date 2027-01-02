package runtime

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	CodexHomeVariable          = "CODEX_HOME"
	CodexThreadFileVariable    = "LEGION_CODEX_THREAD_FILE"
	CodexResumeIDVariable      = "LEGION_CODEX_RESUME_THREAD_ID"
	CodexResumeFileVariable    = "LEGION_CODEX_RESUME_TRANSCRIPT"
	CodexResumeMarkerVariable  = "LEGION_CODEX_RESUME_MARKER"
	CodexPromptVariable        = "LEGION_CODEX_PROMPT_FILE"
	CodexMarketplaceVariable   = "LEGION_CODEX_MARKETPLACE"
	CodexPluginVariable        = "LEGION_CODEX_PLUGIN_DIR"
	CodexBunVariable           = "LEGION_CODEX_BUN"
	CodexRoleEntryVariable     = "LEGION_CODEX_ROLE_ENTRY"
	CodexBinaryVariable        = "LEGION_CODEX_BINARY"
	CodexWorkDirectoryVariable = "LEGION_CODEX_WORK_DIR"
	CodexURLVariable           = "LEGION_CODEX_BASE_URL"
	CodexModelVariable         = "LEGION_CODEX_MODEL"
	CodexTokenFileVariable     = "LEGION_CODEX_TOKEN_FILE"
	CodexPodTokenFile          = "/var/run/operator/token"
	CodexRepositoryVariable    = "LEGION_CODEX_REPOSITORY"
	// CodexTagsCommandVariable is the operator's shell command whose output a Codex launch sends as the gateway's
	// x-litellm-tags request header. The launch runs it once, in its own environment (LEGION_ISSUE, LEGION_ROLE,
	// LEGION_TREE and OTEL_RESOURCE_ATTRIBUTES among it), before Codex starts, and Codex sends the header with every
	// Responses request, a fresh launch's and a resume's alike. A command that prints nothing sends no header. A
	// launch with no command sends SpendTags of its LEGION_ISSUE, and no header where that is empty.
	CodexTagsCommandVariable = "LEGION_CODEX_TAGS_COMMAND"
	// CodexTagsVariable holds the header's value for Codex's env_http_headers; the launch sets it and nothing else may.
	CodexTagsVariable = "LEGION_CODEX_TAGS"
	CodexRoleEntry    = "legion/codex-role-server.js"
)

const CodexFreshGenerationVariable = "LEGION_CODEX_FRESH_GENERATION"

var CodexRuntimeVariables = []string{
	CodexThreadFileVariable, CodexResumeIDVariable, CodexResumeFileVariable, CodexPromptVariable,
	CodexResumeMarkerVariable, CodexFreshGenerationVariable,
	"LEGION_CODEX_LAUNCH_LOCK_FD",
	CodexMarketplaceVariable, CodexPluginVariable, CodexBunVariable, CodexRoleEntryVariable, CodexBinaryVariable,
	CodexWorkDirectoryVariable,
	CodexRepositoryVariable, CodexTagsVariable,
	"LEGION_CODEX_QUEUE_REMOTE", "LEGION_CODEX_CLAIM_FILE", "LEGION_CODEX_LEGION_BINARY", "LEGION_CODEX_PANE_RECEIPT",
}

func ReplacedByCodex(name string) bool {
	return name == CodexHomeVariable || name == "AGENT_SESSION_OMP_ID"
}

// CodexModel is a model of the gateway, and how much it thinks, which is empty for the model's own choice.
type CodexModel struct {
	ID, Effort string
}

var codexModelID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)

func ResolveCodexModel(base, selector string) (CodexModel, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(base, "#") || strings.ContainsFunc(base, unicode.IsSpace) {
		return CodexModel{}, fmt.Errorf("%s must name an absolute HTTP or HTTPS Responses gateway base URL without credentials, query or fragment", CodexURLVariable)
	}
	model, effort, hasEffort := strings.Cut(strings.TrimPrefix(selector, "openai/"), ":")
	if !codexModelID.MatchString(model) {
		return CodexModel{}, fmt.Errorf("%s must name a bare Responses model or a model prefixed by openai/", CodexModelVariable)
	}
	if hasEffort {
		switch effort {
		case "none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "persistent":
		default:
			return CodexModel{}, fmt.Errorf("%s has an unsupported Codex reasoning effort", CodexModelVariable)
		}
	}
	return CodexModel{ID: model, Effort: effort}, nil
}

var codexID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func CodexHome(root string, spec SpawnSpec) (string, error) {
	if !filepath.IsAbs(root) || spec.Generation == 0 {
		return "", errors.New("Codex needs an absolute claim home root and a launch generation")
	}
	if spec.CodexFreshGeneration > spec.Generation {
		return "", errors.New("the Codex claim's fresh session generation is newer than its launch generation")
	}
	if spec.ResumeSession != "" || spec.ResumeByAgent {
		return "", errors.New("Codex resumes only from its recorded thread ID and transcript together")
	}
	file, id := spec.ResumeSessionFile, spec.ResumeSessionID
	if file == "" && id == "" {
		generation := spec.CodexHomeGeneration
		if generation == 0 {
			generation = spec.Generation
		}
		if generation < spec.CodexFreshGeneration || generation > spec.Generation {
			return "", errors.New("the recorded Codex home is outside the authorized fresh session's generations")
		}
		return filepath.Join(root, strconv.FormatUint(generation, 10)), nil
	}
	if !codexID.MatchString(id) || file == "" {
		return "", errors.New("Codex resumes only from its recorded native thread ID and transcript together")
	}
	rel, err := filepath.Rel(root, file)
	if err != nil || !filepath.IsLocal(rel) || file != filepath.Clean(file) {
		return "", errors.New("the recorded transcript is outside the claim's Codex home")
	}
	generation, subpath, ok := strings.Cut(rel, string(filepath.Separator))
	parsed, parseErr := strconv.ParseUint(generation, 10, 64)
	if !ok || parseErr != nil || parsed == 0 || parsed > spec.Generation || strconv.FormatUint(parsed, 10) != generation ||
		!strings.HasPrefix(subpath, "sessions/") || !strings.HasPrefix(filepath.Base(subpath), "rollout-") ||
		!strings.HasSuffix(subpath, "-"+id+".jsonl") {
		return "", errors.New("the recorded transcript is not a native rollout for that thread in the claim's Codex home")
	}
	return filepath.Join(root, generation), nil
}

type CodexInstall struct {
	Binary, Bun, Plugin, RoleEntry string
}

func (i CodexInstall) Validate() error {
	for _, tool := range []struct{ name, path string }{{"Codex", i.Binary}, {"Bun", i.Bun}} {
		info, err := os.Stat(tool.path)
		if !filepath.IsAbs(tool.path) || err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			return fmt.Errorf("Codex worker needs the %s executable at an absolute path", tool.name)
		}
	}
	for _, asset := range []struct{ name, path string }{
		{"codex-envoy manifest", filepath.Join(i.Plugin, ".codex-plugin", "plugin.json")},
		{"codex-envoy hooks", filepath.Join(i.Plugin, "hooks", "hooks.json")},
		{"codex-envoy server", filepath.Join(i.Plugin, "dist", "envoy-channel.js")},
		{"Legion role server", i.RoleEntry},
	} {
		info, err := os.Stat(asset.path)
		if !filepath.IsAbs(asset.path) || err != nil || !info.Mode().IsRegular() {
			return fmt.Errorf("Codex worker is missing the %s", asset.name)
		}
	}
	return nil
}

func CodexInstallFromEnv(env []string) CodexInstall {
	return CodexInstall{
		Binary: shimwire.EnvValue(env, CodexBinaryVariable), Bun: shimwire.EnvValue(env, CodexBunVariable),
		Plugin: shimwire.EnvValue(env, CodexPluginVariable), RoleEntry: shimwire.EnvValue(env, CodexRoleEntryVariable),
	}
}

func (i CodexInstall) Environment(home, prompt string, spec SpawnSpec) []string {
	original := ""
	if spec.ResumeSessionID != "" {
		original = filepath.Join(home, "thread-"+filepath.Base(home)+".json")
	}
	return []string{
		CodexHomeVariable + "=" + home,
		CodexThreadFileVariable + "=" + filepath.Join(home, fmt.Sprintf("thread-%d.json", spec.Generation)),
		CodexResumeIDVariable + "=" + spec.ResumeSessionID,
		CodexResumeFileVariable + "=" + spec.ResumeSessionFile,
		CodexResumeMarkerVariable + "=" + original,
		CodexFreshGenerationVariable + "=" + strconv.FormatUint(spec.CodexFreshGeneration, 10),
		CodexPromptVariable + "=" + prompt,
		CodexBinaryVariable + "=" + i.Binary,
		CodexBunVariable + "=" + i.Bun,
		CodexPluginVariable + "=" + i.Plugin,
		CodexRoleEntryVariable + "=" + i.RoleEntry,
		CodexRepositoryVariable + "=" + spec.Repository.StringOrEmpty(),
	}
}

const codexMarketplace = `{"name":"legion","plugins":[{"name":"codex-envoy","policy":{"authentication":"ON_INSTALL","installation":"AVAILABLE"},"source":{"source":"local","path":"./plugins/codex-envoy"}}]}`

const codexStartupHead = `set -eu
umask 077
fail() { printf '%s\n' "$1" >&2; exit 1; }
`

const codexCredentialCheck = `[ -f "$3" ] && [ -s "$3" ] && [ -r "$3" ] || fail 'Codex worker needs a readable gateway credential file'
`

const codexStartupBody = `[ -x "$LEGION_CODEX_BINARY" ] && [ -x "$LEGION_CODEX_BUN" ] && [ -r "$LEGION_CODEX_ROLE_ENTRY" ] &&
  [ -r "$LEGION_CODEX_PLUGIN_DIR/.codex-plugin/plugin.json" ] && [ -r "$LEGION_CODEX_PLUGIN_DIR/hooks/hooks.json" ] &&
  [ -r "$LEGION_CODEX_PLUGIN_DIR/dist/envoy-channel.js" ] || fail 'Codex worker bundle is incomplete'
[ -s "$LEGION_CODEX_PROMPT_FILE" ] || fail 'Codex worker cannot read its launch prompt'
[ "$(realpath -m -- "$CODEX_HOME")" = "$CODEX_HOME" ] || fail 'Codex launch home has a symbolic link in its path'
[ ! -e "$LEGION_CODEX_THREAD_FILE" ] && [ ! -L "$LEGION_CODEX_THREAD_FILE" ] || fail 'This Codex launch already has a thread marker'
if [ -n "$LEGION_CODEX_RESUME_THREAD_ID" ]; then
  for file in "$LEGION_CODEX_RESUME_MARKER" "$LEGION_CODEX_RESUME_TRANSCRIPT"; do
    [ "$(realpath -e -- "$file")" = "$file" ] && [ -f "$file" ] || fail 'The recorded Codex thread or transcript is missing or was replaced by a symbolic link'
  done
else
  mkdir -p -- "$CODEX_HOME"
  chmod 00700 -- "$CODEX_HOME"
fi
[ "$(stat -c '%a' -- "$CODEX_HOME")" = 700 ] || fail 'Codex launch home must be mode 0700'
lock="${CODEX_HOME%/*}/.native-launch.lock"
[ ! -L "$lock" ] || fail 'The Codex launch lock must not be a symbolic link'
exec 9>>"$lock"
flock -n 9 || fail 'Another native Codex process still holds this claim'
export LEGION_CODEX_LAUNCH_LOCK_FD=9
if [ -n "${LEGION_CODEX_WORK_DIR:-}" ]; then
  [ "$LEGION_CODEX_WORK_DIR" = "${CODEX_HOME%/*}/work" ] || fail 'The retained Codex work directory is outside its claim'
  [ "$(realpath -m -- "$LEGION_CODEX_WORK_DIR")" = "$LEGION_CODEX_WORK_DIR" ] || fail 'The retained Codex work directory has a symbolic link in its path'
  if [ ! -d "$LEGION_CODEX_WORK_DIR" ]; then
    mkdir -- "$LEGION_CODEX_WORK_DIR"
    chmod 00700 -- "$LEGION_CODEX_WORK_DIR"
  fi
  [ "$(stat -c '%u:%a' -- "$LEGION_CODEX_WORK_DIR")" = "$(id -u):700" ] || fail 'The retained Codex work directory must be private to the worker'
fi
git_count=${GIT_CONFIG_COUNT:-0}
case "$git_count" in
  *[!0-9]*) fail 'The role has an invalid GIT_CONFIG_COUNT' ;;
esac
[ "$git_count" -ge 0 ] 2>/dev/null || fail 'The role has an invalid GIT_CONFIG_COUNT'
config=$(mktemp "$CODEX_HOME/config.XXXXXX")
printf '%s\n' "$1" > "$config"
git_index=0
while [ "$git_index" -lt "$git_count" ]; do
  git_key=GIT_CONFIG_KEY_$git_index
  git_value=GIT_CONFIG_VALUE_$git_index
  printenv "$git_key" "$git_value" >/dev/null || fail 'The role has an incomplete Git configuration pair'
  printf '  "%s", "%s",\n' "$git_key" "$git_value" >> "$config"
  git_index=$((git_index + 1))
done
printf ']\n' >> "$config"
mv -fT -- "$config" "$CODEX_HOME/config.toml"
market=$(mktemp -d "$CODEX_HOME/marketplace.XXXXXX")
mkdir -p -- "$market/.agents/plugins" "$market/plugins/codex-envoy" "$market/bin"
cp -R -- "$LEGION_CODEX_PLUGIN_DIR/." "$market/plugins/codex-envoy/"
ln -s -- "$LEGION_CODEX_BUN" "$market/bin/bun"
export PATH="$market/bin:$PATH"
LEGION_CODEX_MARKETPLACE="$market/.agents/plugins/marketplace.json"
export LEGION_CODEX_MARKETPLACE
printf '%s\n' "$2" > "$LEGION_CODEX_MARKETPLACE"
LEGION_CODEX_SHELL_GATEWAY_PATH="$3"
if [ "$3" = '` + CodexPodTokenFile + `' ]; then
  LEGION_CODEX_SHELL_GATEWAY_PATH="${3%/*}"
fi
export LEGION_CODEX_SHELL_GATEWAY_PATH
shift 3
case "$1" in
  /*) [ -x "$1" ] || fail 'The Codex worker needs its executable Legion binary' ;;
  *) fail 'The Codex worker needs an absolute Legion executable' ;;
esac
export LEGION_CODEX_LEGION_BINARY="$1"
unset AGENT_SESSION_OMP_ID CODEX_THREAD_ID ` + CodexTagsVariable + `
if [ -n "${` + CodexTagsCommandVariable + `:-}" ]; then
  tags=$(/bin/sh -c "$` + CodexTagsCommandVariable + `" </dev/null) || fail 'The gateway tag command ` + CodexTagsCommandVariable + ` failed'
  case "$tags" in
    *[[:cntrl:]]*) fail 'The gateway tag command ` + CodexTagsCommandVariable + ` printed a control character' ;;
  esac
  [ -z "$tags" ] || export ` + CodexTagsVariable + `="$tags"
else
  spend_issue=${LEGION_ISSUE:-}
  spend_project=${spend_issue%%-*}
  spend_number=${spend_issue#*-}
  case "$spend_project" in
    ''|[!ABCDEFGHIJKLMNOPQRSTUVWXYZ]*|*[!ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789]*) spend_issue= ;;
  esac
  case "$spend_number" in
    ''|*[!0123456789]*) spend_issue= ;;
  esac
  [ -z "$spend_issue" ] || export ` + CodexTagsVariable + `="legion-project:$spend_project,legion-issue:$spend_issue"
fi
exec "$@"
`

const codexStartup = codexStartupHead + codexCredentialCheck + codexStartupBody

// CodexRoleArgs prevents the worker checkout from supplying Bun startup configuration for a trusted role entrypoint.
func CodexRoleArgs(entry string, args ...string) []string {
	return append([]string{"--no-env-file", "--config=/dev/null", entry}, args...)
}

// CodexAuth is how Codex's model client gets the gateway's credential: it runs Command with Args each
// time it needs one and takes what the command prints. File is the credential file that the start
// checks and that the worker shell may not read; it is empty for a command that reads no file.
type CodexAuth struct {
	Command string
	Args    []string
	File    string
}

// CodexFileAuth reads the credential from tokenFile, a file that something else keeps fresh, as the
// kubelet keeps a pod's projected token fresh.
func CodexFileAuth(tokenFile string) CodexAuth {
	return CodexAuth{Command: "/bin/cat", Args: []string{tokenFile}, File: tokenFile}
}

// Argv starts a Codex worker whose model client reads its credential from tokenFile (CodexFileAuth).
func (i CodexInstall) Argv(legion, base string, model CodexModel, prompt, tokenFile string, writableRoots ...string) []string {
	return i.ArgvWith(legion, base, model, prompt, CodexFileAuth(tokenFile), writableRoots...)
}

// ArgvWith starts a Codex worker whose model client gets its credential as auth says. For a file
// credential (auth.File set) the startup shell refuses a start without a readable, non-empty file;
// for a credential command it checks no file.
func (i CodexInstall) ArgvWith(legion, base string, model CodexModel, prompt string, auth CodexAuth, writableRoots ...string) []string {
	var roots strings.Builder
	for _, root := range writableRoots {
		fmt.Fprintf(&roots, "%s = true\n", codexTOMLString(root))
	}
	effort := ""
	if model.Effort != "" {
		effort = "model_reasoning_effort = " + codexTOMLString(model.Effort) + "\n"
	}
	roleArgs := CodexRoleArgs(i.RoleEntry)
	for index, arg := range roleArgs {
		roleArgs[index] = codexTOMLString(arg)
	}
	config := fmt.Sprintf(`model = %s
%smodel_provider = "legion"
model_instructions_file = %s
approval_policy = "never"
default_permissions = "legion_shell"
check_for_update_on_startup = false
[features]
code_mode = true
use_legacy_landlock = false
[features.multi_agent_v2]
enabled = true
wait_agent_enabled = true
non_code_mode_only = false
[tools.experimental_request_user_input]
enabled = false
[permissions.legion_worker]
extends = ":workspace"
[permissions.legion_worker.network]
enabled = true
[permissions.legion_worker.workspace_roots]
%s[shell_environment_policy]
exclude = ["LEGION_BOOT_TOKEN_FILE", "LEGION_CODEX_CLAIM_FILE", "LEGION_CODEX_QUEUE_REMOTE", "LEGION_CODEX_SHELL_GATEWAY_PATH"]
[model_providers.legion]
name = "Legion Responses gateway"
base_url = %s
wire_api = "responses"
requires_openai_auth = false
env_http_headers = { "x-litellm-tags" = "`+CodexTagsVariable+`" }
[model_providers.legion.auth]
command = %s
args = [%s]
refresh_interval_ms = 300000
[plugins."codex-envoy@legion".mcp_servers.envoy.tools]
envoy_inbox = { approval_mode = "approve" }
envoy_list = { approval_mode = "approve" }
envoy_publish = { approval_mode = "approve" }
envoy_role_get = { approval_mode = "approve" }
envoy_send = { approval_mode = "approve" }
envoy_sessions = { approval_mode = "approve" }
envoy_subscribe = { approval_mode = "approve" }
envoy_unsubscribe = { approval_mode = "approve" }
envoy_whoami = { approval_mode = "approve" }
[mcp_servers.legion]
command = %s
args = [%s]
tools = { legion = { approval_mode = "approve" } }
env_vars = [
  "CODEX_HOME", "LEGION_CODEX_THREAD_FILE", "LEGION_CODEX_CLAIM_FILE", "LEGION_CODEX_LEGION_BINARY",
  "LEGION_CODEX_BINARY", "LEGION_CODEX_REPOSITORY",
  "LEGION_BOOT_TOKEN_FILE", "LEGION_DAEMON_URL", "LEGION_ROLE", "LEGION_GENERATION", "LEGION_ISSUE", "LEGION_WORKSPACE",
  "LEGION_CODEX_PANE_RECEIPT", "AGENT_SECRETS_URL", "AGENT_SECRETS_KEY_DIR",
  "AGENT_SECRETS_MACHINE_IDENTITY", "AGENT_SECRETS_MACHINE_TOKEN_FILE",
  "ENVOY_URL", "LEGION_PROJECT",
  "DISPATCH_URL", "ENVOY_CONFIG_FILE", "DISPATCH_TOKEN_BROKER", "DISPATCH_TOKEN_BROKER_READ", "DISPATCH_TOKEN_BROKER_AS_OF",
  "DISPATCH_STATE_DIR", "XDG_STATE_HOME",
  "GH_CONFIG_DIR", "LEGION_GH_OWNERS_DIR", "LEGION_GH_PATH", "LEGION_STATE_DIR",
  "GIT_TERMINAL_PROMPT", "GIT_CONFIG_COUNT", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM", "LEGION_POD_GIT_INCLUDES",
  "JJ_USER", "JJ_EMAIL", "LEGION_GIT_BASE_URL", "LEGION_GIT_ORIGIN_CA_FILE",
  "PUBLIC_LEAK_CHECK", "LEGION_LEAK_CHECK_TAG", "LEGION_LEAK_CHECK_MANIFEST_SHA256", "LEGION_LEAK_CHECKER_MANIFEST_SHA256",
  "LEGION_LEAK_CHECKER_BYTECODE_SHA256",
  "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "GIT_SSL_CAINFO",
`, codexTOMLString(model.ID), effort, codexTOMLString(prompt), roots.String(), codexTOMLString(base),
		codexTOMLString(auth.Command), codexTOMLStrings(auth.Args), codexTOMLString(i.Bun), strings.Join(roleArgs, ", "))
	startup := codexStartup
	if auth.File == "" {
		startup = codexStartupHead + codexStartupBody
	}
	return []string{"/bin/sh", "-c", startup, "legion-codex", config, codexMarketplace, auth.File, legion, "codex-bridge", "--", i.Binary, "app-server"}
}

// CodexShellGatewayVariable identifies the gateway file or projection hidden from the worker shell. The
// start sets it on every worker; it is empty for a worker whose credential command reads no file. Its
// presence, not its value, says that the worker shell must be protected.
const CodexShellGatewayVariable = "LEGION_CODEX_SHELL_GATEWAY_PATH"

const CodexWorkingCopyDirectory = ".legion-working-copy"

// CodexShellPolicy stores the worker and side-question profiles before native startup. An empty
// gatewayPath names no gateway file: the profiles then deny the private directory, the boot token and
// the receipts, and nothing in place of the gateway file.
func CodexShellPolicy(home, privateDir, bootTokenFile, gatewayPath string) ([]string, error) {
	if !filepath.IsAbs(home) {
		return nil, errors.New("Codex shell protection requires an absolute Codex home")
	}
	receipts := filepath.Join(home, ".legion-phase-news")
	if err := os.Mkdir(receipts, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("create the retained Codex delivery receipt directory: %w", err)
	}
	info, err := os.Lstat(receipts)
	if err != nil {
		return nil, fmt.Errorf("inspect the retained Codex delivery receipt directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 {
		return nil, errors.New("the retained Codex delivery receipt directory must be a mode-0700 directory")
	}
	copyState := filepath.Join(home, CodexWorkingCopyDirectory)
	if err := os.Mkdir(copyState, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("create the Codex working-copy state directory: %w", err)
	}
	info, err = os.Lstat(copyState)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return nil, errors.New("the Codex working-copy state must be a mode-0700 directory")
	}
	paths := make(map[string]bool)
	var masks []string
	protected := []string{privateDir, bootTokenFile, gatewayPath, receipts}
	if gatewayPath == "" {
		protected = []string{privateDir, bootTokenFile, receipts}
	}
	for _, path := range protected {
		if !filepath.IsAbs(path) {
			return nil, errors.New("Codex shell protection requires absolute private directory, boot token and gateway paths")
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, fmt.Errorf("resolve a Codex shell protection path: %w", err)
		}
		if path == gatewayPath && filepath.Clean(path) != resolved {
			suffix, underRun := strings.CutPrefix(filepath.Clean(path), "/var/run/")
			if !underRun || resolved != filepath.Join("/run", suffix) {
				return nil, errors.New("Codex shell protection requires a stable gateway path or the dedicated operator token projection")
			}
		}
		for _, mask := range []string{filepath.Clean(path), resolved} {
			if mask == "/" || strings.ContainsAny(mask, "*?[]{}\\") || strings.ContainsFunc(mask, unicode.IsControl) {
				return nil, errors.New("Codex shell protection requires concrete private paths")
			}
			if !paths[mask] {
				paths[mask] = true
				masks = append(masks, codexTOMLString(mask)+` = "deny"`)
			}
		}
	}
	managed := "filesystem = {" + strings.Join(append(slices.Clone(masks), codexTOMLString(copyState)+` = "read"`), ", ") + "}\n"
	filesystem := "filesystem = {" + strings.Join(append(masks, codexTOMLString(copyState)+` = "deny"`), ", ") + "}\n"
	profiles := "\n[permissions.legion_shell]\nextends = \"legion_worker\"\n" + filesystem +
		"\n[permissions.legion_side]\nextends = \":read-only\"\n" + filesystem +
		"\n[permissions.legion_working_copy]\nextends = \"legion_worker\"\n" + managed
	if err := storeCodexShellProfiles(home, profiles); err != nil {
		return nil, fmt.Errorf("store Codex shell profiles: %w", err)
	}
	return []string{
		"--config", `permissions.legion_shell={extends = "legion_worker", ` + strings.TrimSuffix(filesystem, "\n") + `}`,
		"--config", `default_permissions="legion_shell"`,
		"--config", `features.use_legacy_landlock=false`,
		"--config", `approval_policy="never"`,
	}, nil
}

func storeCodexShellProfiles(home, profiles string) error {
	config := filepath.Join(home, "config.toml")
	current, err := os.ReadFile(config)
	if err != nil {
		return err
	}
	next, err := os.CreateTemp(home, "config.*")
	if err != nil {
		return err
	}
	defer os.Remove(next.Name())
	_, writeErr := next.Write(append(current, profiles...))
	if err := errors.Join(writeErr, next.Close()); err != nil {
		return err
	}
	return os.Rename(next.Name(), config)
}

func codexTOMLString(value string) string {
	quoted, _ := json.Marshal(value)
	return string(quoted)
}

func codexTOMLStrings(values []string) string {
	quoted := make([]string, len(values))
	for index, value := range values {
		quoted[index] = codexTOMLString(value)
	}
	return strings.Join(quoted, ", ")
}
