package tmux

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// paneEnvironmentStateDir is the state directory the rows below read the pane environment for.
const paneEnvironmentStateDir = "/var/lib/legion"

// paneEnvironmentKept is the daemon's environment a pane keeps whole: the operator's own
// variables, which Legion neither reads nor needs (ERRANDS_HOME), the XDG base directories the
// operator set, which the runtime no longer moves, the daemon's own account and locale, and PATH,
// which the runtime no longer prepends its launcher directory to (the operator puts it first,
// and boot refuses a PATH that does not).
var paneEnvironmentKept = map[string]string{
	"ERRANDS_HOME":    "/home/operator/errands",
	"XDG_CONFIG_HOME": "/home/operator/.config",
	"XDG_CACHE_HOME":  "/home/operator/.cache",
	"XDG_DATA_HOME":   "/home/operator/.local/share",
	"XDG_STATE_HOME":  "/home/operator/.local/state",
	"HOME":            "/home/legion",
	"LANG":            "en_US.UTF-8",
	"PATH":            "/usr/local/bin:/usr/bin",
}

// paneEnvironmentDropped is every name a pane does not get, each with the class that drops it:
// the rows are made from the lists themselves, so a name added to a list gains a row here and a
// pane environment that still carried it fails by that name.
func paneEnvironmentDropped(t *testing.T) map[string]string {
	t.Helper()
	dropped := map[string]string{
		// Credential-shaped, by name and by pointer (runtime.IsSecretLikeName).
		"ERRANDS_TOKEN":    "hunter2",
		"ERRANDS_KEY_FILE": "/etc/errands/key",
		// A value that is a URL carrying a password (runtime.PaneVariableRefusal's urlPassword),
		// a proxy's among them, and the secrets broker's airlock proxy that `agent-secrets NAME --
		// command` sets too, whose password is the grant: a pane's agent is given it as a file
		// (runtime.AirlockProxy, config.MaterializeProviderKeys).
		"ERRANDS_LEDGER_URL": "https://u:p@h",
		"HTTP_PROXY":         "http://acme:p@proxy.internal.example:3128",
		"HTTPS_PROXY":        "http://agent-secrets:grant-password@127.0.0.1:43821",
		"https_proxy":        "http://agent-secrets:grant-password@127.0.0.1:43821",
		// Every LEGION_* name, whether or not the runtime sets it itself.
		"LEGION_FOO": "anything",
		// The private server the daemon's own tmux client talks to, and the pane it runs in.
		"TMUX":      "/tmp/tmux-1000/default,1,0",
		"TMUX_PANE": "%7",
	}
	add := func(class string, names ...string) {
		for _, name := range names {
			if _, keeps := paneEnvironmentKept[name]; keeps {
				t.Errorf("%s names %s, which paneEnvironmentKept says a pane keeps: one of the two is wrong", class, name)
				continue
			}
			dropped[name] = "the daemon's " + name
		}
	}
	// The PG* names the daemon's database connection reads (pgx's parseEnvSettings).
	add("runtime.PostgresNames", runtime.PostgresNames...)
	// The names that place the session a resume reads.
	add("runtime.SessionPlacingNames", runtime.SessionPlacingNames...)
	// The session identities of whatever shell the daemon was started from.
	add("runtime.SessionIdentityNames", runtime.SessionIdentityNames...)
	// Git's own environment configuration, which outranks a repository's.
	add("runtime.GitConfigurationNames", runtime.GitConfigurationNames...)
	for _, prefix := range runtime.GitConfigurationPrefixes {
		add("runtime.GitConfigurationPrefixes", prefix+"0", prefix+"1")
	}
	// The names the runtime sets on a pane itself, and the git identity each launch sets.
	add("runtimeOwned", slices.Sorted(maps.Keys(runtimeOwned))...)
	add("controllerOwned", slices.Sorted(maps.Keys(controllerOwned))...)
	add("composed", slices.Sorted(maps.Keys(composed))...)
	add("runtime.GitIdentity{}.Env()", slices.Sorted(maps.Keys(runtime.GitIdentity{}.Env()))...)
	return dropped
}

// A pane gets the daemon's own environment, less the classes Legion owns and nothing else: the
// rows are the lists themselves, so this fails for each name a class gains that the pane
// environment still carries, and for each name it loses that a pane no longer gets.
//
// The four XDG base directories are the operator's own here, so they are kept and may be in no
// class: the runtime sets none of them any more, and `pane_env` is where an operator who wants a
// pane's own directories sets them.
func TestThePaneEnvironmentIsTheDaemonsLessWhatLegionOwns(t *testing.T) {
	t.Parallel()
	dropped := paneEnvironmentDropped(t)
	var environ []string
	for _, each := range []map[string]string{paneEnvironmentKept, dropped} {
		for _, name := range slices.Sorted(maps.Keys(each)) {
			environ = append(environ, name+"="+each[name])
		}
	}
	// An entry with no `=` is no variable, and a pane is told nothing of it.
	environ = append(environ, "MALFORMED")

	got := PaneEnvironment(environ, paneEnvironmentStateDir)

	if !reflect.DeepEqual(got, paneEnvironmentKept) {
		for _, name := range slices.Sorted(maps.Keys(dropped)) {
			if value, carried := got[name]; carried {
				t.Errorf("a pane carries %s=%q, which Legion owns", name, value)
			}
		}
		for name, want := range paneEnvironmentKept {
			if got[name] != want {
				t.Errorf("a pane's %s = %q, want the daemon's own %q", name, got[name], want)
			}
		}
		t.Fatalf("PaneEnvironment =\n%v\nwant\n%v", got, paneEnvironmentKept)
	}
}

// Where the daemon's own environment holds the secrets broker's airlock proxy, which every pane's
// agent is given as a file, a pane also has its model endpoint's host in NO_PROXY and no_proxy,
// after what was there, so its model calls do not go to the airlock, which opens no tunnel to a
// host its grant does not name. pane_env's ANTHROPIC_BASE_URL outranks the daemon's own.
// Controls: with no airlock proxy, or a proxy that is not the airlock, NO_PROXY is left as it
// was; a host already there is not added again.
func TestAPaneOfADaemonWithTheAirlockProxyReachesItsModelEndpointDirectly(t *testing.T) {
	const airlock = "http://agent-secrets:grant-password@127.0.0.1:43821"
	for _, tc := range []struct {
		name          string
		environ       []string
		env, operator map[string]string
		want          string
	}{
		{"the airlock and pane_env's endpoint", []string{"HTTPS_PROXY=" + airlock},
			map[string]string{"NO_PROXY": "localhost,127.0.0.1", "no_proxy": "localhost,127.0.0.1", "ANTHROPIC_BASE_URL": "https://daemon.example"},
			map[string]string{"ANTHROPIC_BASE_URL": "https://model-gateway.internal.example:8443/v1"},
			"localhost,127.0.0.1,model-gateway.internal.example"},
		{"the airlock and the daemon's own endpoint, no NO_PROXY yet", []string{"https_proxy=" + airlock},
			map[string]string{"ANTHROPIC_BASE_URL": "https://model-gateway.internal.example"},
			nil, "model-gateway.internal.example"},
		{"a host already there", []string{"HTTPS_PROXY=" + airlock},
			map[string]string{"NO_PROXY": "model-gateway.internal.example", "no_proxy": "model-gateway.internal.example"},
			map[string]string{"ANTHROPIC_BASE_URL": "https://model-gateway.internal.example"},
			"model-gateway.internal.example"},
		{"no airlock proxy", nil,
			map[string]string{"NO_PROXY": "localhost", "no_proxy": "localhost"},
			map[string]string{"ANTHROPIC_BASE_URL": "https://model-gateway.internal.example"},
			"localhost"},
		{"a proxy that is not the airlock", []string{"HTTPS_PROXY=http://proxy.internal.example:3128"},
			map[string]string{"HTTPS_PROXY": "http://proxy.internal.example:3128", "NO_PROXY": "localhost", "no_proxy": "localhost"},
			map[string]string{"ANTHROPIC_BASE_URL": "https://model-gateway.internal.example"},
			"localhost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := maps.Clone(tc.env)
			modelHostsPastTheAirlock(env, tc.operator, tc.environ)
			if env["NO_PROXY"] != tc.want || env["no_proxy"] != tc.want {
				t.Errorf("NO_PROXY = %q, no_proxy = %q, want both %q", env["NO_PROXY"], env["no_proxy"], tc.want)
			}
		})
	}
}
