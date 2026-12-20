package runtime_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A pane variable that would move the session a resume reads, override what the runtime sets on a
// Claude Code pane or a resumed Oh My Pi pane, take a launch secret's pointer, forge the table of
// every role's identity each launch sets, or put a password on tmux's command line is refused with
// its reason, which never holds the value; any other variable is the operator's.
func TestPaneVariableRefusalNamesWhyAndNeverTheValue(t *testing.T) {
	const (
		password   = "hunter2-pane"
		session    = "it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"
		claude     = "the runtime sets it on every Claude Code pane itself, after the operator's variables"
		resumed    = "the runtime sets it on every resumed Oh My Pi pane itself, after the operator's variables"
		withSecret = "its value is a URL carrying a password: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line"
	)
	for _, tc := range []struct {
		name, value, want string
	}{
		{"OMP_SESSION_STORAGE", "sql", session},
		{"OMP_SESSION_SQL_DSN_FILE", "/etc/acme/dsn", session},
		{"OMP_SESSION_SQL_DSN", "/etc/acme/dsn", session},
		{"PI_CODING_AGENT_DIR", "/srv/agent", session},
		{"PI_CONFIG_DIR", ".elsewhere", session},
		{"OMP_CONFIG_ROOT", "/srv/omp", session},
		{"CLAUDE_CONFIG_DIR", "/srv/claude", claude},
		{"CLAUDE_CODE_DISABLE_CRON", "0", claude},
		// A resumed Oh My Pi pane is held to the session it resumes; the operator may not turn that
		// off for every pane, nor set it on the fresh ones.
		{"OMP_SESSION_EXCLUSIVE", "0", resumed},
		{"OMP_SESSION_EXCLUSIVE", "1", resumed},
		// Every workflow launch sets the identities of the issue's roles for the push step of
		// `legion jj`; an operator's value on every pane would forge another role's author.
		{"LEGION_ROLE_IDENTITIES", `{"implementer":{"name":"x","email":"x@example.invalid"}}`, "every launch sets it (the identities of the issue's roles, which the push step reads)"},
		{"LEGION_ROLE_PROFILE", "legacy", "every launch sets it (the role catalog the agent runs)"},
		// A role of the deployment or of a plan is told the type of its step, which picks its
		// skills; an operator's value on every pane would change the skills such a role loads.
		{"LEGION_ROLE_TYPE", "testing", "the launch of a role of the deployment or of a plan sets it (the type of its step, which picks its skills)"},
		// Claude Code's background tasks are the operator's to set, as its other variables are: the
		// runtime sets nothing that turns them off, so no value of the operator's is overridden.
		{"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS", "0", ""},
		{"ENVOY_TOKEN_FILE", "/etc/acme/envoy", "it points at the launch secret ENVOY_TOKEN, which the runtime hands every launch as a file of the launch's own"},
		{"LEGION_PRIVATE_NAME_RULES_FILE", "/etc/acme/private-names.toml", "it points at the launch secret LEGION_PRIVATE_NAME_RULES, which the runtime hands every launch as a file of the launch's own"},
		{"NATS_NKEY_SEED_FILE", "/etc/acme/seed", "it points at the launch secret NATS_NKEY_SEED, which the runtime hands every launch as a file of the launch's own"},
		{"DATABASE_URL", "postgres://acme:" + password + "@db.internal.example/widgets", withSecret},
		{"WIDGETS_NATS", "nats://h1.internal.example:4222,nats://acme:" + password + "@h2.internal.example:4222", withSecret},
		// A query's password is a password too, and a client reads the key percent-decoded, so
		// an escape in the key hides nothing (pgx's parseURLQueryParams).
		{"WIDGETS_DSN", "postgres://db.internal.example/widgets?password=" + password, withSecret},
		{"WIDGETS_DSN_SSL", "postgresql://acme@db.internal.example:5432/widgets?sslmode=require&password=" + password, withSecret},
		{"WIDGETS_DSN_ESCAPED_KEY", "postgres://db.internal.example/widgets?%70assword=" + password, withSecret},
		{"WIDGETS_DSN_ESCAPED_INSIDE", "postgres://db.internal.example/widgets?pass%77ord=" + password, withSecret},
		// `sslpassword`, the pass phrase of the client key a connection authenticates with, is
		// the query's other password: pgx names it and `password` as the two secrets of a
		// URL's query, and reads its key percent-decoded as it reads the other's.
		{"WIDGETS_DSN_SSLPASSWORD", "postgres://db.internal.example/widgets?sslpassword=" + password, withSecret},
		{"WIDGETS_DSN_SSLPASSWORD_ESCAPED", "postgresql://acme@db.internal.example:5432/widgets?sslmode=verify-full&%73slpassword=" + password, withSecret},
		// Each URL of a comma-separated list is read on its own, so a second URL's password is
		// no parameter value of the first.
		{"WIDGETS_DSN_LIST", "postgres://db1.internal.example/widgets?sslmode=require,postgres://db2.internal.example/widgets?password=" + password, withSecret},
		// An empty password parameter carries no password, and PASSWORD is another parameter
		// altogether: libpq and pgx compare the key exactly.
		{"WIDGETS_DSN_EMPTY_PASSWORD", "postgres://db.internal.example/widgets?password=&sslmode=require", ""},
		{"WIDGETS_DSN_EMPTY_SSLPASSWORD", "postgres://db.internal.example/widgets?sslpassword=&sslmode=verify-full", ""},
		{"WIDGETS_DSN_UPPER", "postgres://db.internal.example/widgets?PASSWORD=" + password, ""},
		{"WIDGETS_ONLY_PASSWORD", "redis://:" + password + "@cache.internal.example:6379", withSecret},
		// The secrets broker's airlock proxy, as `agent-secrets NAME -- command` sets it, carries
		// the grant as its password, and is refused as any other URL with a password is: a pane's
		// agent is given it as a file (runtime.AirlockProxy). So is another proxy's URL with a
		// password, and the airlock's URL under a name that is no proxy variable.
		{"HTTPS_PROXY", "http://agent-secrets:" + password + "@127.0.0.1:43821", withSecret},
		{"https_proxy", "http://agent-secrets:" + password + "@127.0.0.1:43821", withSecret},
		{"HTTPS_PROXY", "http://acme:" + password + "@proxy.internal.example:3128", withSecret},
		{"WIDGETS_PROXY_URL", "http://agent-secrets:" + password + "@127.0.0.1:43821", withSecret},
		// pgx cuts a URL's user info at the first "@" ahead of the first "/", and its password at the
		// user info's first ":", so a "#" or a "?" in the password, a space before it and a "#" in
		// the user name each leave a password pgx reads.
		{"WIDGETS_DSN_HASH_IN_PASSWORD", "postgres://acme:zq#" + password + "@db.internal.example/widgets", withSecret},
		{"WIDGETS_DSN_QUESTION_IN_PASSWORD", "postgres://acme:zq?" + password + "@db.internal.example/widgets", withSecret},
		{"WIDGETS_DSN_SPACE_BEFORE_PASSWORD", "postgres://acme: " + password + "@db.internal.example/widgets", withSecret},
		{"WIDGETS_DSN_HASH_IN_USER", "postgres://ac#me:" + password + "@db.internal.example/widgets", withSecret},
		// A user name holding an unencoded "@", as an Azure `user@server` login does: net/url, which
		// a NATS client reads its URL with, ends the user info at the last "@" and reads the
		// password after the first ":".
		{"WIDGETS_DSN_AT_IN_USER", "postgres://acme@widgets-server:" + password + "@db.internal.example/widgets", withSecret},
		{"WIDGETS_NATS_AT_IN_USER", "nats://acme@widgets-server:" + password + "@h2.internal.example:4222", withSecret},
		// Another URL in a query value ends nothing: pgx reads the pairs after it.
		{"WIDGETS_DSN_URL_BEFORE_PASSWORD", "postgres://db.internal.example/widgets?application_name=https://ci.example/run/1&password=" + password, withSecret},
		// pgx drops the spaces at a key's ends, so `password =` names the password.
		{"WIDGETS_DSN_SPACE_IN_KEY", "postgres://db.internal.example/widgets?password =" + password, withSecret},
		// net/url cuts the query at the first "?", which pgx reads as part of the user name.
		{"WIDGETS_DSN_QUERY_IN_USER", "postgres://acme?password=" + password + "@db.internal.example/widgets", withSecret},
		// An empty query password overrides the user info's for pgx, and for no other reader.
		{"WIDGETS_DSN_EMPTY_QUERY_PASSWORD", "postgres://acme:" + password + "@db.internal.example/widgets?password=", withSecret},
		// A URL with no password passes: one whose query holds another URL, and an Azure login with
		// its "@" encoded.
		{"WIDGETS_DSN_NO_PASSWORD", "postgresql://acme@db.internal.example:5432/widgets?sslmode=require&application_name=https://ci.example/run/1", ""},
		{"WIDGETS_DSN_ENCODED_AT_IN_USER", "postgres://acme%40widgets-server@db.internal.example/widgets", ""},
		{"ELAN_HOME", "/opt/elan", ""},
		{"DISPATCH_PUBLIC_URL", "https://dispatch.example:8443/acme@widgets", ""},
		{"WIDGETS_MIRROR", "https://acme@mirror.internal.example/widgets", ""},
		{"WIDGETS_NATS_PLAIN", "nats://h1.internal.example:4222", ""},
		{"WIDGETS_QUERY", "https://widgets.example/search?q=a:b@c", ""},
		{"LEDGER_DSN_FILE", "/etc/legion-ledger/dsn", ""},
	} {
		got := runtime.PaneVariableRefusal(tc.name, tc.value)
		if got != tc.want {
			t.Errorf("PaneVariableRefusal(%s) = %q, want %q", tc.name, got, tc.want)
		}
		if strings.Contains(got, password) {
			t.Errorf("PaneVariableRefusal(%s) = %q holds the value's password", tc.name, got)
		}
	}
}

// The names that place a session are the ones the Sandbox runtime refuses in an operator's pod for
// the same reason, read from the constants it builds its refusal from (ompsessions' session
// variables, the pod baseline's reserved names, and ompdirs' config root variable). ompsessions
// imports package runtime, so runtime spells its names out.
func TestPaneVariableRefusalCoversTheSandboxRuntimesSessionNames(t *testing.T) {
	names := []string{ompsessions.StorageVariable, ompsessions.DSNFileVariable, ompsessions.DSNFileName, ompdirs.ConfigRootVariable}
	for _, v := range podsafety.Variables() {
		if v.Reserved != "" {
			names = append(names, v.Name)
		}
	}
	for _, name := range names {
		if runtime.PaneVariableRefusal(name, "x") == "" {
			t.Errorf("PaneVariableRefusal(%s) refuses nothing; the Sandbox runtime refuses it as placing the session a resume reads", name)
		}
	}
}
