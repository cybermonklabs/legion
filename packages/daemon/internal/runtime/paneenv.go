package runtime

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/pgdsn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ompdirs"
)

var SessionPlacingNames = []string{ompdirs.ConfigRootVariable, "OMP_SESSION_SQL_DSN", "OMP_SESSION_SQL_DSN_FILE", "OMP_SESSION_STORAGE", "PI_CODING_AGENT_DIR", "PI_CONFIG_DIR"}

var PostgresNames = []string{
	"PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGPASSFILE", "PGAPPNAME",
	"PGCONNECT_TIMEOUT", "PGSSLMODE", "PGSSLKEY", "PGSSLCERT", "PGSSLCERTMODE", "PGSSLSNI",
	"PGSSLROOTCERT", "PGSSLPASSWORD", "PGSSLNEGOTIATION", "PGTARGETSESSIONATTRS", "PGSERVICE",
	"PGSERVICEFILE", "PGTZ", "PGOPTIONS", "PGMINPROTOCOLVERSION", "PGMAXPROTOCOLVERSION",
	"PGCHANNELBINDING", "PGREQUIREAUTH",
}

var SessionIdentityNames = []string{
	"DISPATCH_HOST", "DISPATCH_SESSION_ID", "DISPATCH_SESSION_TITLE", "ENVOY_ROLE_TOPICS",
	"ENVOY_SESSION_ID", "ENVOY_SESSION_ROLE", "ENVOY_SESSION_ROLE_SESSION", "OMP_SESSION_ID",
	"PI_SESSION_FILE", "PI_SESSION_ID",
}

var GitConfigurationNames = []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS"}

var GitConfigurationPrefixes = []string{"GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"}

const ClaudeConfigDirVariable = "CLAUDE_CONFIG_DIR"

const ClaudeModelKeyCommandSecret = "LEGION_CLAUDE_MODEL_KEY_COMMAND"
const ClaudeModelKeyCommandFileVariable = ClaudeModelKeyCommandSecret + "_FILE"

var ClaudeDisabledFeatures = []string{"CLAUDE_CODE_DISABLE_CRON"}

const SessionExclusiveVariable = "OMP_SESSION_EXCLUSIVE"

const SessionExclusiveValue = "1"

const PersonTradeVariable = "PERSON_SIGNIN_TRADE"

const PersonTradeOff = "off"

var LaunchSecrets = []string{"ENVOY_TOKEN", "LEGION_GIT_ORIGIN_CA", "NATS_NKEY_SEED", ClaudeModelKeyCommandSecret}

func urlPassword(value string) bool {
	for rest := value; ; {
		start := strings.Index(rest, "://")
		if start < 0 {
			return false
		}
		if pgdsn.URLHasPassword("postgres" + rest[start:]) {
			return true
		}
		rest = rest[start+len("://"):]
	}
}

func PaneVariableRefusal(name, value string) string {
	switch {
	case slices.Contains(CodexRuntimeVariables, name):
		return "the runtime sets it for a Codex launch"
	case slices.Contains(SessionPlacingNames, name):
		return "it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"
	case name == ClaudeConfigDirVariable || slices.Contains(ClaudeDisabledFeatures, name):
		return "the runtime sets it on every Claude Code pane itself, after the operator's variables"
	case name == SessionExclusiveVariable:
		return "the runtime sets it on every resumed Oh My Pi pane itself, after the operator's variables"
	case name == SystemPromptArmsVariable:
		return "the runtime points it at the launch's own system prompt arm manifest"
	case name == RoleIdentitiesVariable:
		return "every launch sets it (the identities of the issue's roles, which the push step reads)"
	case name == RoleProfileVariable:
		return "every launch sets it (the role catalog the agent runs)"
	case name == RoleTypeVariable:
		return "the launch of a custom plan role sets it (the type of its step, which picks its skills)"
	case name == GeneratedRetroVariable:
		return "the daemon sets it only when it generates the retrospective"
	case name == GitBaseURLVariable:
		return "the daemon tells every launch its git base URL itself (git_base_url in legion.yaml)"
	}
	for _, secret := range LaunchSecrets {
		if name == secret+"_FILE" {
			return "it points at the launch secret " + secret + ", which the runtime hands every launch as a file of the launch's own"
		}
	}
	if urlPassword(value) {
		return "its value is a URL carrying a password: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line"
	}
	return ""
}

var airlockProxyNames = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"}

func AirlockProxy(environ []string) map[string]string {
	var proxy map[string]string
	for _, entry := range environ {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || !slices.Contains(airlockProxyNames, name) {
			continue
		}
		if !cipheraddr.NamesAirlockProxy(value) {
			delete(proxy, name)
			continue
		}
		if proxy == nil {
			proxy = map[string]string{}
		}
		proxy[name] = value
	}
	return proxy
}

func UnderPaneData(file string, dirs []string) bool {
	if !filepath.IsAbs(file) || file != filepath.Clean(file) {
		return false
	}
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			continue
		}
		if below, err := filepath.Rel(filepath.Clean(dir), file); err == nil && filepath.IsLocal(below) {
			return true
		}
	}
	return false
}

const GitBaseURLVariable = "LEGION_GIT_BASE_URL"
