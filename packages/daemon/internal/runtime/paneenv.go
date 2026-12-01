package runtime

import (
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ompdirs"
)

// SessionPlacingNames are the variables that decide where Oh My Pi keeps the session a resume
// reads: its config root and agent directory, under which a file session lives (PI_CONFIG_DIR,
// PI_CODING_AGENT_DIR, and OMP_CONFIG_ROOT, which from the pinned Oh My Pi on replaces the config
// root the agent directory and file sessions live under), its session store (OMP_SESSION_STORAGE),
// and the session database's URL, by pointer or by value (OMP_SESSION_SQL_DSN_FILE,
// OMP_SESSION_SQL_DSN). The Sandbox runtime refuses the same names in an operator's pod, from
// ompdirs', ompsessions' and podsafety's constants (sandbox.CheckPod), and
// TestPaneVariableRefusalCoversTheSandboxRuntimesSessionNames holds this list to those constants:
// ompsessions imports this package, so its names are spelled out here. It is exported because the
// tmux runtime keeps every one of them out of the environment a pane inherits from the daemon
// (tmux.PaneEnvironment), where this package's own refusal reads only one name at a time.
var SessionPlacingNames = []string{ompdirs.ConfigRootVariable, "OMP_SESSION_SQL_DSN", "OMP_SESSION_SQL_DSN_FILE", "OMP_SESSION_STORAGE", "PI_CODING_AGENT_DIR", "PI_CONFIG_DIR"}

// PostgresNames are the variables the daemon's database connection reads: the 25 names pgx's
// parseEnvSettings looks up (pgconn/config.go at v5.13.0, the version packages/daemon/go.mod
// pins). A pane inherits none of them (tmux.PaneEnvironment): with them a pane reaches the
// deployment's database as the daemon does, and PGPASSWORD, PGPASSFILE and PGSSLKEY are the
// credentials of that reach.
var PostgresNames = []string{
	"PGHOST", "PGPORT", "PGDATABASE", "PGUSER", "PGPASSWORD", "PGPASSFILE", "PGAPPNAME",
	"PGCONNECT_TIMEOUT", "PGSSLMODE", "PGSSLKEY", "PGSSLCERT", "PGSSLCERTMODE", "PGSSLSNI",
	"PGSSLROOTCERT", "PGSSLPASSWORD", "PGSSLNEGOTIATION", "PGTARGETSESSIONATTRS", "PGSERVICE",
	"PGSERVICEFILE", "PGTZ", "PGOPTIONS", "PGMINPROTOCOLVERSION", "PGMAXPROTOCOLVERSION",
	"PGCHANNELBINDING", "PGREQUIREAUTH",
}

// SessionIdentityNames name another agent session: the one the daemon was started from, where an
// operator started it from an agent's shell. A pane inherits none of them
// (tmux.PaneEnvironment), because a pane told them registers as that session and reports its
// turns under it: ENVOY_SESSION_ID outranks a Claude Code pane's own id
// (envoy-client's dispatch-commands/host-session.ts), and an inherited DISPATCH_SESSION_ID has
// already emptied a pane's own (packages/pi-envoy, pr4153-dispatch-session-id-empty).
var SessionIdentityNames = []string{
	"DISPATCH_HOST", "DISPATCH_SESSION_ID", "DISPATCH_SESSION_TITLE", "ENVOY_ROLE_TOPICS",
	"ENVOY_SESSION_ID", "ENVOY_SESSION_ROLE", "ENVOY_SESSION_ROLE_SESSION", "OMP_SESSION_ID",
	"PI_SESSION_FILE", "PI_SESSION_ID",
}

// GitConfigurationNames are the variables that carry git configuration in the environment, which
// outranks every file a repository holds and can name a credential helper. A pane inherits
// neither them nor a name of GitConfigurationPrefixes (tmux.PaneEnvironment), for the reason
// provisioning strips the same names from the git commands it runs (workspace's config.go).
var GitConfigurationNames = []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS"}

// GitConfigurationPrefixes begin the numbered keys and values GIT_CONFIG_COUNT counts
// (GIT_CONFIG_KEY_0, GIT_CONFIG_VALUE_0, …), which no pane inherits either.
var GitConfigurationPrefixes = []string{"GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_"}

// ClaudeConfigDirVariable is the variable a Claude Code worker's own configuration directory is
// named in, under either runtime (claudelaunch.Environment): the claim's session transcripts, MCP
// configuration and bridge state (tmux.ClaudeConfigDir).
const ClaudeConfigDirVariable = "CLAUDE_CONFIG_DIR"

// ClaudeDisabledFeatures are the variables every Claude Code worker carries set to 1, under either
// runtime (claudelaunch.Environment), to turn off what would start a turn no task of the daemon's
// asked for and nothing would read: scheduled prompts. Background tasks are on, and a task that
// finishes while no turn runs wakes Claude Code into a turn of its own, which the bridge tells the
// daemon of like any other (internal/claudebridge).
var ClaudeDisabledFeatures = []string{"CLAUDE_CODE_DISABLE_CRON"}

// SessionExclusiveVariable is the variable that holds a resumed Oh My Pi to the session it was
// told to resume. From the pinned Oh My Pi on, a session another live process still holds moves
// the resuming process onto a new session id, which the daemon never recorded: under the SQL
// store, which holds a lease per session, the resume first waits up to 35 s for the holder's lease;
// under the file store a tmux pane keeps, it moves at its first write. Set to
// SessionExclusiveValue, nothing moves: that resume ends the process non-zero, and so do a lease
// lost and a session file another writer replaced. Every runtime sets it on each launch that
// resumes a recorded Oh My Pi session, after the operator's variables, and on no other launch: the
// tmux runtime as a resumed pane's -e pair (tmux's ompLauncher), the Sandbox runtime in the resumed
// generation's start command (sandbox's mainEnvironment).
const SessionExclusiveVariable = "OMP_SESSION_EXCLUSIVE"

// SessionExclusiveValue is the one value of SessionExclusiveVariable Oh My Pi reads as on
// (`process.env.OMP_SESSION_EXCLUSIVE === "1"`, session-manager.ts at the pinned tag), which every
// runtime sets.
const SessionExclusiveValue = "1"

// PersonTradeVariable holds a process Legion starts off the person sign-in an operator made on
// this machine: the TypeScript broker client reads it (PERSON_TRADE_VAR,
// packages/cipher-client/src/signins.ts) and under PersonTradeOff trades this machine's own
// identity even where a sign-in record is there to be found. A pane of the tmux runtime and the
// controller `legion controller start` runs each keep the operator's HOME and XDG_STATE_HOME,
// where that record lives, so without it each would act in Dispatch as the person who signed
// in: the controller would write Dispatch and speak on Envoy in its operator's name. Both set
// it, which is why the name and its value are here and not in either of them (tmux's panePairs,
// cmd/legion's controllerEnvironment).
//
// agent-secrets neither reads the variable nor strips it (its name lies outside the
// AGENT_SECRETS_ prefix that the exec form drops from its child: sessionIdentityVars and
// buildChildEnv, packages/envoy/cmd/cipher/main.go), so a process's own agent-secrets reads are
// signed exactly as they are without it, and a `dispatch` command it runs under
// `agent-secrets NAME --` keeps the setting.
const PersonTradeVariable = "PERSON_SIGNIN_TRADE"

// PersonTradeOff is that variable's one value: unset or blank leaves the person trade on, and
// any other value fails every broker call of the process that carries it.
const PersonTradeOff = "off"

// LaunchSecrets are every secret the daemon hands a launch in its spec (daemon.launchSecrets: the
// Envoy bearer, the deployment's private-name rule file and the pane NATS nkey seed, each when the
// daemon has one), which a runtime gives the agent as a file of the launch's own behind a
// `<NAME>_FILE` pointer it sets per launch. Each is refused here whether or not this daemon has
// it: a pane_env value would otherwise stand in for the secret of a daemon that named none, and
// be refused at every launch the day the daemon names one. LEGION_PRIVATE_NAME_RULES is
// leakguard.RulesSecret, written out so that this package does not import the leak guard and the
// rule engine behind it for one name; internal/daemon's
// TestEveryLaunchSecretsPointerIsRefusedAsAPaneVariable holds the two spellings together.
//
// It is exported because `legion config check`'s inventory of the names the boot refuses makes
// one row per name of each list that refuses one (cmd/legion's
// TestConfigCheckRefusesWhatTheBootRefuses), so that a secret added here gains its two rows
// rather than going unchecked.
var LaunchSecrets = []string{"ENVOY_TOKEN", "LEGION_PRIVATE_NAME_RULES", "NATS_NKEY_SEED"}

// urlUserinfoPassword is a URL whose userinfo carries a password, `scheme://user:password@`,
// anywhere in a value: a database URL, a NATS URL with credentials, one of a comma-separated
// list of either.
var urlUserinfoPassword = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s/?#@:]*:[^\s/?#@]+@`)

// urlStart is where a URL begins, `scheme://`, anywhere in a value: what urlPassword cuts a
// value into, so that each URL of a comma-separated list is read on its own.
var urlStart = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://`)

// urlEnds are the characters no URL of a value runs past: whitespace, and the `#` that opens a
// fragment.
const urlEnds = "\t\n\v\f\r #"

// urlPassword is whether value holds a URL that carries a password, anywhere in it: a database
// URL, a NATS URL with credentials, one of a comma-separated list of either. A password stands
// in one of two places, and both are this one rule (dispatch://INFRA-3930 R1 point 1): the
// userinfo, `scheme://user:password@` (urlUserinfoPassword), and the query,
// `scheme://host/db?password=…` and `?sslpassword=…`, the two connection parameters libpq and
// pgx read a secret from (urlPasswordKeys). The query is read as pgx reads it (v5.13.0's
// pgconn/parse_url.go, parseURLQueryParams, written to match libpq's
// conninfo_uri_parse_params): `&`-separated pairs, each cut at its first `=`, the key and the
// value percent-decoded, and the key compared exactly and case-sensitively, so `%70assword=`
// carries a password as `password=` does and `PASSWORD=` is another parameter altogether. An
// empty value carries no password and is no match.
//
// Each URL runs to the next URL's start, so the query of the second URL of a comma-separated
// list is read as its own rather than as a parameter value of the first.
func urlPassword(value string) bool {
	if urlUserinfoPassword.MatchString(value) {
		return true
	}
	starts := urlStart.FindAllStringIndex(value, -1)
	for i, start := range starts {
		held := value[start[0]:]
		if i+1 < len(starts) {
			held = value[start[0]:starts[i+1][0]]
		}
		if end := strings.IndexAny(held, urlEnds); end >= 0 {
			held = held[:end]
		}
		_, query, asked := strings.Cut(held, "?")
		if !asked {
			continue
		}
		for _, pair := range strings.Split(query, "&") {
			key, keyValue, cut := strings.Cut(pair, "=")
			if cut && slices.Contains(urlPasswordKeys, unescaped(key)) && unescaped(keyValue) != "" {
				return true
			}
		}
	}
	return false
}

// urlPasswordKeys are the query parameters of a URL that carry a secret, which pgx names as the
// two it masks wherever it prints a connection string (v5.13.0's pgconn/errors.go,
// redactURLPassword: "a query value is masked when its percent-decoded key canonicalizes to
// password or sslpassword"): the login's own password, and `sslpassword`, the pass phrase of
// the client key a connection authenticates with, which the deployment guide's `PGSSLPASSWORD`
// row keeps out of a pane for the same reason (dispatch://INFRA-3930, the architect's answer at
// ff888c50).
var urlPasswordKeys = []string{"password", "sslpassword"}

// unescaped is s percent-decoded as pgx decodes a query key and a query value
// (url.QueryUnescape), and s itself where it holds an escape no decoder reads: pgx refuses such
// a URL outright, and the text as written is what this rule can still read a key out of.
func unescaped(s string) string {
	decoded, err := url.QueryUnescape(s)
	if err != nil {
		return s
	}
	return decoded
}

// PaneVariableRefusal is why the operator may not add name, set to value, to every pane of the tmux
// runtime (`runtime.tmux.pane_env`), or "" when nothing here refuses it. The loader asks it at load
// (config) and the tmux runtime again at boot (tmux.New), each beside its own checks of what only
// it can see. The tmux runtime also asks it, with no value, of each provider key's name at boot
// (tmux's readProviderKeyNames), and the loader of each provider key's name under runtime tmux
// (config's checkTmuxProviderKeyNames), since the shim exports a provider key into Oh My Pi's
// environment. A variable that places the session a resume reads is refused, since the runtime
// places a pane's sessions itself and a resume must find the session where the agent left it; so
// is one the runtime sets after the operator's variables on every Claude Code pane, or on every
// resumed Oh My Pi pane (SessionExclusiveVariable), where the operator's value would be overridden
// without a word, a launch secret's pointer, which every launch sets to a file of its own and
// the runtime then refuses at every launch, and the table of every role's identity
// (RoleIdentitiesVariable), which every workflow launch sets for the push step of `legion jj` and
// which an operator's value would forge. A value that is a URL carrying a password, in its
// userinfo or in its query, is refused too: a pane variable is a value on tmux's command line,
// which every process on the host can read, and a secret reaches a pane as a file. The reason
// names the variable's role and never the value.
func PaneVariableRefusal(name, value string) string {
	switch {
	case slices.Contains(SessionPlacingNames, name):
		return "it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"
	case name == ClaudeConfigDirVariable || slices.Contains(ClaudeDisabledFeatures, name):
		return "the runtime sets it on every Claude Code pane itself, after the operator's variables"
	case name == SessionExclusiveVariable:
		return "the runtime sets it on every resumed Oh My Pi pane itself, after the operator's variables"
	case name == RoleIdentitiesVariable:
		return "every launch sets it (the identities of the issue's roles, which the push step reads)"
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

// UnderPaneData is whether file stands below one of dirs, the directories a pane keeps its own
// data in (PaneDataDirsNamer): the registration rule's one reading of "under" (supervise's
// checkSessionNames) and the launch's own, which carries a recorded file that stands under none
// of them rather than have the pane user look for it (tmux's launch, D16 of the plan of
// dispatch://INFRA-3930).
//
// It is a prefix by path element and never by string, over paths this process does not resolve:
// file and the directory must each be absolute and already clean, and the part of file below the
// directory must lead nowhere above it (filepath.Rel and filepath.IsLocal, as cmd/legion reads a
// recorded session's path against a sessions directory). So `/home/pane-user-2/x` stands under
// none of `/home/pane-user`, and neither does `/home/pane-user/../legion/x`. A file equal to a
// directory stands under it, which no session file is: a session is a file in a folder of one.
// Nothing here reads the filesystem, so a symlink that leads out of a directory is not seen —
// what the daemon then opens is held to its own rule, which follows no symlink at any step
// (paneuser.OpenRegularNoFollow, tmux's theDaemonsOwnPaneSession).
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
