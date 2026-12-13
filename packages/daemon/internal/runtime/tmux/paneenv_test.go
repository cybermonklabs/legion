package tmux

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// The operator's `runtime.tmux` block reaches every pane: its plain variables after the runtime's
// own and before the spec's, sorted, and its Oh My Pi overlays in PI_CONFIG_FILES, which names
// them and the role's own and nothing else.
func TestThePaneIsToldTheOperatorsVariablesAndOverlays(t *testing.T) {
	spec := testSpec()
	in := PaneInputs{
		StateDir: "/state", Workspace: "/state/workspaces/LEGION-43", DaemonURL: "http://127.0.0.1:13370",
		OperatorEnv:   map[string]string{"LAKE_CACHE_DIR": "/legion/lake-cache", "DISPATCH_PUBLIC_URL": "https://dispatch.example"},
		PiConfigFiles: []string{"/etc/legion-operator/overlay.yml", "/etc/legion-operator/project.yml"},
	}
	pairs := panePairs(spec, in, secretFiles("/state", spec))
	var values []string
	for i := 1; i < len(pairs); i += 2 {
		values = append(values, pairs[i])
	}
	want := "PI_CONFIG_FILES=/etc/legion-operator/overlay.yml:/etc/legion-operator/project.yml"
	if !slices.Contains(values, want) {
		t.Errorf("a pane's pairs = %q, want %q among them", values, want)
	}
	order := []string{"PERSON_SIGNIN_TRADE=off", "DISPATCH_PUBLIC_URL=https://dispatch.example", "LAKE_CACHE_DIR=/legion/lake-cache", "JJ_USER=legion-tester"}
	last := -1
	for _, pair := range order {
		at := slices.Index(values, pair)
		if at < 0 || at < last {
			t.Fatalf("a pane's pairs = %q, want %q in that order", values, order)
		}
		last = at
	}
}

// New refuses, before any pane opens, an operator pane variable that would change what a pane is
// told by anything but the operator — a name the runtime sets on a tree or controller pane,
// the git identity each launch sets, a provider key or its pointer, a credential-shaped name — and
// an overlay PI_CONFIG_FILES cannot name. PATH is the operator's to set, and is in no row here.
func TestNewRefusesAnOperatorPaneVariableTheRuntimeOwns(t *testing.T) {
	for _, tc := range []struct {
		name     string
		env      map[string]string
		overlays []string
		want     string
	}{
		{"a tree pane's variable", map[string]string{"LEGION_ISSUE": "X-1"}, nil, "tmux runtime: pane variable LEGION_ISSUE is one the runtime sets on every pane itself"},
		{"the controller's marker", map[string]string{"LEGION_CONTROLLER": "1"}, nil, "tmux runtime: pane variable LEGION_CONTROLLER is one the runtime sets on every pane itself"},
		{"the session REST budget", map[string]string{ghconfig.SessionRESTBudgetVariable: "1"}, nil,
			"tmux runtime: pane variable " + ghconfig.SessionRESTBudgetVariable + " is one the runtime sets on every pane itself"},
		{"the git identity", map[string]string{"GIT_AUTHOR_NAME": "someone"}, nil, "tmux runtime: pane variable GIT_AUTHOR_NAME is part of the git identity each launch sets for its role"},
		{"a credential", map[string]string{"LEDGER_TOKEN": "hunter2"}, nil, "tmux runtime: pane variable LEDGER_TOKEN is credential-shaped: a secret reaches a pane as a file (provider_keys), never as a value"},
		{"not a variable name", map[string]string{"1X": "y"}, nil, `tmux runtime: pane variable "1X" is not an environment variable name`},
		{"a relative overlay", nil, []string{"overlay.yml"}, `tmux runtime: Oh My Pi overlay "overlay.yml" is not an absolute path PI_CONFIG_FILES can name`},
		{"an overlay holding the separator", nil, []string{"/etc/a:b.yml"}, `tmux runtime: Oh My Pi overlay "/etc/a:b.yml" is not an absolute path PI_CONFIG_FILES can name`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(paneEnvOptions(t, tc.env, tc.overlays))
			if err == nil || err.Error() != tc.want {
				t.Fatalf("New = %v, want %q", err, tc.want)
			}
		})
	}
	if _, err := New(paneEnvOptions(t, map[string]string{"ELAN_HOME": "/opt/elan", "LEDGER_DSN_FILE": "/etc/legion-ledger/dsn"}, []string{"/etc/legion-operator/overlay.yml"})); err != nil {
		t.Errorf("New with plain variables, a _FILE pointer and an absolute overlay: %v", err)
	}
}

// A Dispatch token file whose path is not absolute is refused without its path: a made-up token
// pasted where dispatch_token_file's path goes would print.
func TestNewRefusesARelativeDispatchTokenFileNamingNoPath(t *testing.T) {
	const pasted = "madeUpDispatchToken0123456789"
	opts := paneEnvOptions(t, nil, nil)
	opts.DispatchURL, opts.DispatchTokenFile = "https://dispatch.example", pasted
	if _, err := New(opts); err == nil || err.Error() != "tmux runtime: the Dispatch token file's path is not absolute" {
		t.Fatalf("New with a relative Dispatch token file = %v, want the refusal naming no path", err)
	}
}

// At boot the runtime also refuses, before any pane opens, a pane variable that places the session
// a resume reads, one a Claude Code pane is told after the operator's, a launch secret's pointer,
// which every launch would then be refused over, and a value that is a URL carrying a password:
// each named with why, never with its value.
func TestNewRefusesAPaneVariableThatMovesSessionsOrHoldsAPassword(t *testing.T) {
	const password = "hunter2-boot"
	for _, tc := range []struct {
		name, value, want string
	}{
		{"OMP_SESSION_STORAGE", "sql", "tmux runtime: pane variable OMP_SESSION_STORAGE: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"},
		{"OMP_SESSION_SQL_DSN", "/etc/acme/dsn", "tmux runtime: pane variable OMP_SESSION_SQL_DSN: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"},
		{"OMP_SESSION_SQL_DSN_FILE", "/etc/acme/dsn", "tmux runtime: pane variable OMP_SESSION_SQL_DSN_FILE: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"},
		{"PI_CODING_AGENT_DIR", "/srv/agent", "tmux runtime: pane variable PI_CODING_AGENT_DIR: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"},
		{"PI_CONFIG_DIR", ".elsewhere", "tmux runtime: pane variable PI_CONFIG_DIR: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"},
		{"CLAUDE_CONFIG_DIR", "/srv/claude", "tmux runtime: pane variable CLAUDE_CONFIG_DIR: the runtime sets it on every Claude Code pane itself, after the operator's variables"},
		{"CLAUDE_CODE_DISABLE_CRON", "0", "tmux runtime: pane variable CLAUDE_CODE_DISABLE_CRON: the runtime sets it on every Claude Code pane itself, after the operator's variables"},
		{"ENVOY_TOKEN_FILE", "/etc/acme/envoy", "tmux runtime: pane variable ENVOY_TOKEN_FILE: it points at the launch secret ENVOY_TOKEN, which the runtime hands every launch as a file of the launch's own"},
		{"NATS_NKEY_SEED_FILE", "/etc/acme/seed", "tmux runtime: pane variable NATS_NKEY_SEED_FILE: it points at the launch secret NATS_NKEY_SEED, which the runtime hands every launch as a file of the launch's own"},
		{"WIDGETS_DATABASE_URL", "postgres://acme:" + password + "@db.internal.example/widgets", "tmux runtime: pane variable WIDGETS_DATABASE_URL: its value is a URL carrying a password: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := refusedPaneVariables(map[string]string{"ELAN_HOME": "/opt/elan", tc.name: tc.value}, nil)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("CheckOperatorNames = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), password) {
				t.Errorf("the refusal %q holds the value's password", err)
			}
		})
	}
	// The idle timeout is composed from explicit settings rather than reserved outright.
	_, ompPairs, err := NewOmpLauncher(nil, "omp").Launch(runtime.SpawnSpec{ResumeSessionFile: "/state/s.jsonl"}, Host{}, "/state/p.md")
	if err != nil {
		t.Fatal(err)
	}
	for kind, pairs := range map[string][]string{
		"a Claude Code pane":      claudeEnvironment("/state/claude/c", 309*time.Minute),
		"a resumed Oh My Pi pane": ompPairs,
	} {
		if len(pairs) == 0 {
			t.Errorf("%s carries no pair of its own", kind)
		}
		for i := 1; i < len(pairs); i += 2 {
			name, _, _ := strings.Cut(pairs[i], "=")
			if name == claudelaunch.IdleTimeoutVariable {
				if err := refusedPaneVariables(map[string]string{name: "28800000"}, nil); err != nil {
					t.Errorf("a larger explicit MCP idle timeout is refused: %v", err)
				}
			} else if refusedPaneVariables(map[string]string{name: "x"}, nil) == nil {
				t.Errorf("%s is told %s after the operator's variables, and the operator may set it", kind, name)
			}
			if refusedProviderKeys(name) == nil {
				t.Errorf("%s is told %s after the operator's variables, and a provider key may take its name", kind, name)
			}
		}
	}
	if err := refusedPaneVariables(map[string]string{"WIDGETS_URL": "https://widgets.example/acme", "LEDGER_DSN_FILE": "/etc/legion-ledger/dsn",
		// Claude Code's background tasks are on under either runtime, so nothing a Claude Code pane
		// is told turns them off and the operator's own value stands.
		"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS": "1"}, nil); err != nil {
		t.Errorf("CheckOperatorNames with a URL holding no password, a _FILE pointer of the operator's and Claude Code's background tasks: %v", err)
	}
}

// refusedPaneVariables is the one rule over an operator's pane variables alone (CheckOperatorNames):
// a daemon whose environment is empty, no pane user, Dispatch configured, and the provider keys
// the caller names. refusedProviderKeys is the same rule over provider key names alone.
func refusedPaneVariables(env map[string]string, providerKeys []string) error {
	return CheckOperatorNames(nil, paneuser.Account{}, env, providerKeys, true)
}

func refusedProviderKeys(names ...string) error {
	return CheckOperatorNames(nil, paneuser.Account{}, nil, names, true)
}

// A provider key is refused at boot — by `legion config check` and by the runtime's own
// construction, which run the one rule (CheckOperatorNames) — when a pane would carry its name or
// its `<NAME>_FILE` pointer already: from the daemon's own environment, which every pane inherits
// what Legion owns none of (PaneEnvironment), or from the operator's own pane variables, an empty
// value included, since the shim refuses to start over a name its environment holds and skips
// without a word a key whose pointer it holds (internal/shim/config.go); or, under a pane user,
// from the account the runtime gives the pane its HOME, USER and LOGNAME from, or from the sudo
// the pane's own command runs, which sets every name SUDO_* begins. A credential-shaped
// name in the daemon's environment is no collision and is refused nowhere: a pane inherits no such
// name, so exporting a provider's key in the daemon's own shell and naming it in `provider_keys`
// is how a deployment hands that key to Oh My Pi and to nothing else.
func TestAProviderKeyThePaneWouldCarryIsRefusedAtBoot(t *testing.T) {
	paneUser := paneuser.Account{Name: "legion-pane", UID: 4242, GID: 4242, Home: "/var/lib/legion-pane"}
	// The word that stands where a provider's key does in the daemon's environment; no refusal
	// may print it.
	const planted = "hunter2-provider-key"
	environ := []string{
		"LEDGER_ENDPOINT=https://ledger.example",
		"LEDGER_REGION_FILE=/etc/legion-ledger/region",
		"LEDGER_EMPTY=",
		"LEDGER_TOKEN=" + planted,
	}
	for _, tc := range []struct {
		name, key string
		account   paneuser.Account
		paneEnv   map[string]string
		want      string
	}{
		{name: "a name the daemon's environment carries", key: "LEDGER_ENDPOINT",
			want: "tmux runtime: provider key LEDGER_ENDPOINT is a variable every pane already carries"},
		{name: "a name the daemon's environment carries with no value", key: "LEDGER_EMPTY",
			want: "tmux runtime: provider key LEDGER_EMPTY is a variable every pane already carries"},
		{name: "a pointer the daemon's environment carries", key: "LEDGER_REGION",
			want: "tmux runtime: provider key LEDGER_REGION would not reach OMP: every pane carries LEDGER_REGION_FILE"},
		{name: "a name the operator's pane variables carry", key: "LEDGER_SUFFIX", paneEnv: map[string]string{"LEDGER_SUFFIX": "eu"},
			want: "tmux runtime: pane variable LEDGER_SUFFIX would keep provider key LEDGER_SUFFIX from OMP: the shim refuses a key its environment already carries, and skips one whose pointer it carries"},
		{name: "a pane variable of the key's name set to nothing", key: "LEDGER_SUFFIX", paneEnv: map[string]string{"LEDGER_SUFFIX": ""},
			want: "tmux runtime: pane variable LEDGER_SUFFIX would keep provider key LEDGER_SUFFIX from OMP: the shim refuses a key its environment already carries, and skips one whose pointer it carries"},
		{name: "a pointer the operator's pane variables carry", key: "LEDGER_SUFFIX", paneEnv: map[string]string{"LEDGER_SUFFIX_FILE": "/etc/legion-ledger/suffix"},
			want: "tmux runtime: pane variable LEDGER_SUFFIX_FILE would keep provider key LEDGER_SUFFIX from OMP: the shim refuses a key its environment already carries, and skips one whose pointer it carries"},
		{name: "a credential-shaped name the daemon's environment carries", key: "LEDGER_TOKEN"},
		{name: "the home of a pane user", key: "HOME", account: paneUser,
			want: "tmux runtime: provider key HOME is a variable every pane already carries"},
		{name: "the home of no pane user", key: "HOME"},
		// The names sudo 1.9.16p2, Debian 13's, sets on the process it runs as the pane user.
		{name: "SUDO_USER under a pane user", key: "SUDO_USER", account: paneUser,
			want: "tmux runtime: provider key SUDO_USER is a variable every pane already carries"},
		{name: "SUDO_UID under a pane user", key: "SUDO_UID", account: paneUser,
			want: "tmux runtime: provider key SUDO_UID is a variable every pane already carries"},
		{name: "SUDO_GID under a pane user", key: "SUDO_GID", account: paneUser,
			want: "tmux runtime: provider key SUDO_GID is a variable every pane already carries"},
		{name: "SUDO_COMMAND under a pane user", key: "SUDO_COMMAND", account: paneUser,
			want: "tmux runtime: provider key SUDO_COMMAND is a variable every pane already carries"},
		{name: "SUDO_HOME under a pane user", key: "SUDO_HOME", account: paneUser,
			want: "tmux runtime: provider key SUDO_HOME is a variable every pane already carries"},
		{name: "SUDO_USER with no pane user", key: "SUDO_USER"},
		{name: "SUDO_UID with no pane user", key: "SUDO_UID"},
		{name: "SUDO_GID with no pane user", key: "SUDO_GID"},
		{name: "SUDO_COMMAND with no pane user", key: "SUDO_COMMAND"},
		{name: "SUDO_HOME with no pane user", key: "SUDO_HOME"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckOperatorNames(environ, tc.account, tc.paneEnv, []string{tc.key}, true)
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("CheckOperatorNames = %v, want no refusal", err)
			case tc.want != "" && (err == nil || err.Error() != tc.want):
				t.Fatalf("CheckOperatorNames = %v, want %q", err, tc.want)
			case err != nil && strings.Contains(err.Error(), planted):
				t.Errorf("the refusal %q holds the key's value", err)
			}
		})
	}
}

// Under a pane user the runtime gives every pane the account's HOME, USER and LOGNAME
// (PaneUserEnvironment), which the `sudo -H -u` of the pane's own command gives its process
// anyway, and that sudo sets every name SUDO_* begins on it, so `pane_env` may set none of
// these: a value the operator wrote would reach no pane, and for the first three would still be
// what the daemon reads for the pane's own data directories. A deployment that names no pane user
// sets none of them itself, and the operator may write all of them. Boot and `legion config
// check` run this one rule (CheckOperatorNames).
func TestPaneVariablesOfThePaneUsersAccountAreRefused(t *testing.T) {
	account := paneuser.Account{Name: "legion-pane", UID: 4242, GID: 4242, Home: "/var/lib/legion-pane"}
	for _, name := range []string{"HOME", "USER", "LOGNAME", "SUDO_USER", "SUDO_UID", "SUDO_GID", "SUDO_COMMAND", "SUDO_HOME"} {
		t.Run(name, func(t *testing.T) {
			paneEnv := map[string]string{name: "/srv/panes"}
			want := "tmux runtime: pane variable " + name + " is one the runtime sets on every pane itself"
			if err := CheckOperatorNames(nil, account, paneEnv, nil, true); err == nil || err.Error() != want {
				t.Errorf("CheckOperatorNames under a pane user = %v, want %q", err, want)
			}
			if err := CheckOperatorNames(nil, paneuser.Account{}, paneEnv, nil, true); err != nil {
				t.Errorf("CheckOperatorNames with no pane user = %v, want no refusal", err)
			}
		})
	}
}

// paneEnvOptions are the Options of a runtime given the operator's pane variables and overlays.
func paneEnvOptions(t *testing.T, env map[string]string, overlays []string) Options {
	t.Helper()
	tmuxPath := requireTmux(t)
	return Options{
		Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		AdoptTimeout: time.Second, Conns: fake.NewConns(), Environ: []string{"PATH=/usr/bin:/bin"}, TmuxPath: tmuxPath,
		Executable: func() (string, error) { return "/opt/legion", nil }, GitHubBundles: appauth.BundlesOf(staticCredential),
		ControllerCredential: staticControllerCredential, GH: fakeGH, ClaimRepository: acmeWidgets, ClaimRole: claimNamedRole,
		PaneEnv: env, PiConfigFiles: overlays,
	}
}

// A spec variable, or a secret's pointer, of a name the operator's pane variables set would have
// one of the two silently win, so the launch is refused before tmux is asked anything.
func TestALaunchCollidingWithAnOperatorPaneVariableIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*runtime.SpawnSpec)
		want   string
	}{
		{"a spec variable", func(s *runtime.SpawnSpec) { s.Env["ELAN_HOME"] = "/home/me/.elan" },
			"spawn legion-omp-legion-43-tester: Env sets ELAN_HOME, which runtime.tmux.pane_env sets on every pane"},
		{"a secret's pointer", func(s *runtime.SpawnSpec) { s.Secrets["LEDGER_DSN"] = "dsn" },
			"spawn legion-omp-legion-43-tester: secret LEDGER_DSN's pointer LEDGER_DSN_FILE is set on every pane by runtime.tmux.pane_env"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeServerRuntime(t, staticCredential, nil)
			f.operatorEnv = map[string]string{"ELAN_HOME": "/opt/elan", "LEDGER_DSN_FILE": "/etc/legion-ledger/dsn"}
			spec := f.spec(t, claim.RoleTester)
			tc.mutate(&spec)
			if _, err := f.Spawn(context.Background(), spec); err == nil || err.Error() != tc.want {
				t.Fatalf("Spawn = %v, want %q", err, tc.want)
			}
			if len(f.argvs) != 0 {
				t.Errorf("a refused launch ran tmux: %q", f.argvs)
			}
		})
	}
}

// The boot gate probes a pane's Oh My Pi under the environment a pane gets: the operator's
// variables and overlays among it (gateEnvironment, internal/daemon), which PaneEnvironment and the
// block compose as panePairs does; a pane launched by a runtime given the block is told the same.
func TestALaunchedPaneIsToldTheOperatorsBlock(t *testing.T) {
	f := newFakeServerRuntime(t, staticCredential, nil)
	f.operatorEnv = map[string]string{"LAKE_CACHE_DIR": "/legion/lake-cache"}
	f.piConfigFiles = []string{"/etc/legion-operator/overlay.yml"}
	f.gitHubSessionRESTBudget = 731
	spec := f.spec(t, claim.RoleTester)
	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	pairs := f.pairs(t)
	for _, want := range []string{"LAKE_CACHE_DIR=/legion/lake-cache", "PI_CONFIG_FILES=/etc/legion-operator/overlay.yml", ghconfig.SessionRESTBudgetVariable + "=731"} {
		if !slices.Contains(pairs, want) {
			t.Errorf("the pane's pairs = %q, want %q", pairs, want)
		}
	}
	for _, pair := range pairs {
		if strings.HasPrefix(pair, "PATH=") {
			t.Errorf("PATH rode a -e pair: %q", pair)
		}
	}
}

// paneEnvXDGFile is a whole legion.yaml whose `runtime.tmux` block sets the four XDG base
// directories under `<state_dir>/home`: the four lines the release notes and docs/deployment.md
// give an operator who wants their panes' plugins, profile, sessions and envoy.json there.
const paneEnvXDGFile = `project: DEMO
state_dir: /var/lib/legion
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
projects:
  DEMO: {}
github_apps:
  implement:
    app_id: "1"
    private_key: implement-stand-in-key
  review:
    app_id: "2"
    private_key: review-stand-in-key
runtime:
  tmux:
    pane_env:
      XDG_CONFIG_HOME: /var/lib/legion/home/.config
      XDG_CACHE_HOME: /var/lib/legion/home/.cache
      XDG_DATA_HOME: /var/lib/legion/home/.local/share
      XDG_STATE_HOME: /var/lib/legion/home/.local/state
`

// An operator may set any XDG base directory in `pane_env`, because the runtime sets none of
// them itself: the loader takes the four (config's readPaneEnv), the runtime takes them at boot
// (CheckOperatorNames, which reads runtimeOwned), and the pane the runtime launches is told each
// one. That is how a deployment keeps its panes' home at `<state_dir>/home`.
func TestPaneEnvMaySetXDGConfigHome(t *testing.T) {
	file := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(file, []byte(paneEnvXDGFile), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(file, func(string) string { return "" })
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	want := map[string]string{
		"XDG_CONFIG_HOME": "/var/lib/legion/home/.config",
		"XDG_CACHE_HOME":  "/var/lib/legion/home/.cache",
		"XDG_DATA_HOME":   "/var/lib/legion/home/.local/share",
		"XDG_STATE_HOME":  "/var/lib/legion/home/.local/state",
	}
	if !maps.Equal(cfg.Runtime.Tmux.PaneEnv, want) {
		t.Fatalf("the loaded pane_env = %v, want %v", cfg.Runtime.Tmux.PaneEnv, want)
	}
	if err := refusedPaneVariables(cfg.Runtime.Tmux.PaneEnv, nil); err != nil {
		t.Fatalf("CheckOperatorNames of the operator's XDG directories: %v", err)
	}

	f := newFakeServerRuntime(t, staticCredential, nil)
	f.operatorEnv = cfg.Runtime.Tmux.PaneEnv
	if _, err := f.Spawn(context.Background(), f.spec(t, claim.RoleTester)); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	pairs := f.pairs(t)
	for name, value := range want {
		if !slices.Contains(pairs, name+"="+value) {
			t.Errorf("the pane's pairs = %q, want %s=%s among them", pairs, name, value)
		}
	}
}

// role_config_files reaches the panes of the roles it names alone: such a pane's PI_CONFIG_FILES is
// the operator's overlays, then the role's own in order, and nothing after them — the
// daemon-launched controller's pane too. A pane of a role it does not name gets the very pane
// command a daemon without the key gives it.
func TestOnlyTheNamedRolesPanesAreToldTheirOwnOverlays(t *testing.T) {
	own := map[claim.Role][]string{
		claim.RoleTester:     {"/etc/legion-operator/fallback.yml", "/etc/legion-operator/tester.yml"},
		claim.RoleController: {"/etc/legion-operator/fallback.yml"},
	}
	stateDir := t.TempDir()
	runtimeOn := func(t *testing.T, files map[claim.Role][]string) *fakeServerRuntime {
		return newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
			o.StateDir, o.PiConfigFiles, o.RoleConfigFiles = stateDir, []string{"/etc/legion-operator/overlay.yml"}, files
		})
	}
	// specs are one launch spec per role, the same for every runtime below, so two launches of a
	// role differ by the runtime alone.
	specs := map[claim.Role]runtime.SpawnSpec{claim.RoleController: controllerSpec(t, "omp")}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer, claim.RoleArchitect} {
		specs[role] = runtimeOn(t, nil).spec(t, role)
	}
	// launch is the new-window argv, and its pairs, of one launch of role by a runtime given the
	// operator's overlay and files, on stateDir.
	launch := func(t *testing.T, files map[claim.Role][]string, role claim.Role) ([]string, []string) {
		t.Helper()
		f := runtimeOn(t, files)
		if _, err := f.Spawn(context.Background(), specs[role]); err != nil {
			t.Fatalf("Spawn %s: %v", role, err)
		}
		for _, argv := range f.argvs {
			if verb(argv) == "new-window" {
				return argv, f.pairs(t)
			}
		}
		t.Fatal("no new-window")
		return nil, nil
	}
	for role, want := range map[claim.Role]string{
		claim.RoleTester:     "PI_CONFIG_FILES=/etc/legion-operator/overlay.yml:/etc/legion-operator/fallback.yml:/etc/legion-operator/tester.yml",
		claim.RoleController: "PI_CONFIG_FILES=/etc/legion-operator/overlay.yml:/etc/legion-operator/fallback.yml",
	} {
		if _, pairs := launch(t, own, role); !slices.Contains(pairs, want) {
			t.Errorf("the %s's pane pairs = %q, want %q", role, pairs, want)
		}
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleArchitect} {
		with, pairs := launch(t, own, role)
		without, _ := launch(t, nil, role)
		if !slices.Equal(with, without) {
			t.Errorf("the %s's new-window with another role's overlays =\n%q\nwant the one without the key:\n%q", role, with, without)
		}
		if want := "PI_CONFIG_FILES=/etc/legion-operator/overlay.yml"; !slices.Contains(pairs, want) {
			t.Errorf("the %s's pane pairs = %q, want %q", role, pairs, want)
		}
	}
}

// A role the plan in force of its issue defines is the plan's role, even where the deployment
// defines a role of that name, and it takes none of that role's own settings: its pane names none
// of the overlays role_config_files names for the name. The deployment's own prober, launched for
// an issue whose plan defines no prober, names them.
func TestAPaneOfAPlansRoleNamesNoneOfTheDeploymentRolesOverlays(t *testing.T) {
	for _, tc := range []struct {
		name string
		plan bool
		want string
	}{
		{"the deployment's prober", false, "PI_CONFIG_FILES=/etc/legion-operator/overlay.yml:/etc/legion-operator/prober.yml"},
		{"the plan's prober", true, "PI_CONFIG_FILES=/etc/legion-operator/overlay.yml"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeServerRuntimeWith(t, nil, nil, func(o *Options) {
				o.PiConfigFiles = []string{"/etc/legion-operator/overlay.yml"}
				o.RoleConfigFiles = map[claim.Role][]string{"prober": {"/etc/legion-operator/prober.yml"}}
			})
			spec := f.spec(t, "prober")
			spec.PlanRole = tc.plan
			if _, err := f.Spawn(context.Background(), spec); err != nil {
				t.Fatalf("Spawn: %v", err)
			}
			if pairs := f.pairs(t); !slices.Contains(pairs, tc.want) {
				t.Errorf("the pane's pairs = %q, want %q", pairs, tc.want)
			}
		})
	}
}

// New refuses a role's overlay PI_CONFIG_FILES cannot name, as it refuses the operator's.
func TestNewRefusesARoleOverlayPIConfigFilesCannotName(t *testing.T) {
	for _, file := range []string{"fallback.yml", "/etc/a:b.yml"} {
		opts := paneEnvOptions(t, nil, nil)
		opts.RoleConfigFiles = map[claim.Role][]string{claim.RoleMerger: {file}}
		want := `tmux runtime: Oh My Pi overlay "` + file + `" is not an absolute path PI_CONFIG_FILES can name`
		if _, err := New(opts); err == nil || err.Error() != want {
			t.Errorf("New with the merger's overlay %q = %v, want %q", file, err, want)
		}
	}
}

// daemonPATH is the PATH the fake runtime's options carry, which names the stub tmux New
// resolves: a case that adds a directory to the daemon's PATH keeps that one on it.
func daemonPATH(o *Options) string {
	for _, entry := range o.Environ {
		if path, ok := strings.CutPrefix(entry, "PATH="); ok {
			return path
		}
	}
	return ""
}

// A pane is told the shared public leak check the daemon resolved on its own machine, by each of
// the three routes the check documents, and is told no such variable where no place names one.
// The daemon resolves it rather than the pane (resolveLeakCheck): a pane's own PATH and
// configuration home are the operator's to set in `pane_env`, and its configuration home is the
// pane user's under one, so neither need hold the check of this machine, and what a pane is told
// is the daemon's own answer. A broken setup on the machine (a stale PUBLIC_LEAK_CHECK, a pointer
// file naming a moved check, a pointer file that names nothing or is a directory, a dangling link
// or a file with no execute bit of the check's name on PATH) is told to the pane all the same, as
// the path it is broken at, and a guard in the pane's environment with no checker then refuses a
// write for it, rather than taking it for no check named and running the rules alone. None is a
// launch failure, since Legion installs no check on a tmux machine.
func TestAPaneIsToldTheCheckTheDaemonResolvedOnItsOwnMachine(t *testing.T) {
	for _, tc := range []struct {
		name string
		// environ adds the route's names to the daemon's own environment and answers the check
		// the pane must then be told, "" where the machine carries none.
		environ func(t *testing.T, o *Options) string
		// broken is a setup that names or holds a check that does not run, which a guard in the
		// pane's environment must refuse a write for.
		broken bool
	}{
		{
			name: "PUBLIC_LEAK_CHECK in the daemon's own environment",
			environ: func(t *testing.T, o *Options) string {
				check := leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes)
				o.Environ = append(slices.Clone(o.Environ), "PUBLIC_LEAK_CHECK="+check)
				return check
			},
		},
		{
			name: "public-leak-check.sh on the daemon's PATH",
			environ: func(t *testing.T, o *Options) string {
				check := leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes)
				o.Environ = append(slices.Clone(o.Environ), "PATH="+filepath.Dir(check)+":"+daemonPATH(o))
				return check
			},
		},
		{
			name: "the pointer file under the daemon's configuration home",
			environ: func(t *testing.T, o *Options) string {
				check := leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes)
				config := t.TempDir()
				if err := os.MkdirAll(filepath.Join(config, "public-leak-check"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(config, "public-leak-check", "path"), []byte(check+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				o.Environ = append(slices.Clone(o.Environ), "XDG_CONFIG_HOME="+config)
				return check
			},
		},
		{
			name: "a machine that carries none",
			environ: func(t *testing.T, o *Options) string {
				// Nothing is added: the fake runtime's environment is a PATH naming the stub
				// tmux's directory alone, with no HOME and no XDG_CONFIG_HOME, so each of the
				// three places answers nothing.
				return ""
			},
		},
		{
			name: "PUBLIC_LEAK_CHECK naming a check that is not there", broken: true,
			environ: func(t *testing.T, o *Options) string {
				gone := filepath.Join(t.TempDir(), "moved", "public-leak-check.sh")
				o.Environ = append(slices.Clone(o.Environ), "PUBLIC_LEAK_CHECK="+gone)
				return gone
			},
		},
		{
			name: "a pointer file naming a check that is not there", broken: true,
			environ: func(t *testing.T, o *Options) string {
				gone := filepath.Join(t.TempDir(), "moved", "public-leak-check.sh")
				config := t.TempDir()
				if err := os.MkdirAll(filepath.Join(config, "public-leak-check"), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(config, "public-leak-check", "path"), []byte(gone+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				o.Environ = append(slices.Clone(o.Environ), "XDG_CONFIG_HOME="+config)
				return gone
			},
		},
		{
			name: "a pointer file that names nothing", broken: true,
			environ: func(t *testing.T, o *Options) string {
				config := t.TempDir()
				pointer := filepath.Join(config, "public-leak-check", "path")
				if err := os.MkdirAll(filepath.Dir(pointer), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(pointer, []byte("\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				o.Environ = append(slices.Clone(o.Environ), "XDG_CONFIG_HOME="+config)
				return pointer
			},
		},
		{
			name: "a pointer file that is a directory", broken: true,
			environ: func(t *testing.T, o *Options) string {
				config := t.TempDir()
				pointer := filepath.Join(config, "public-leak-check", "path")
				if err := os.MkdirAll(pointer, 0o700); err != nil {
					t.Fatal(err)
				}
				o.Environ = append(slices.Clone(o.Environ), "XDG_CONFIG_HOME="+config)
				return pointer
			},
		},
		{
			name: "a dangling link of the check's name on the daemon's PATH", broken: true,
			environ: func(t *testing.T, o *Options) string {
				dir := t.TempDir()
				link := filepath.Join(dir, "public-leak-check.sh")
				if err := os.Symlink(filepath.Join(t.TempDir(), "moved"), link); err != nil {
					t.Fatal(err)
				}
				o.Environ = append(slices.Clone(o.Environ), "PATH="+dir+":"+daemonPATH(o))
				return link
			},
		},
		{
			name: "a file of the check's name with no execute bit on the daemon's PATH", broken: true,
			environ: func(t *testing.T, o *Options) string {
				dir := t.TempDir()
				file := filepath.Join(dir, "public-leak-check.sh")
				if err := os.WriteFile(file, []byte("#!/bin/sh\nexit 0\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				o.Environ = append(slices.Clone(o.Environ), "PATH="+dir+":"+daemonPATH(o))
				return file
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want string
			f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) { want = tc.environ(t, o) })
			if _, err := f.Spawn(context.Background(), f.spec(t, claim.RoleTester)); err != nil {
				t.Fatalf("Spawn: %v", err)
			}
			told := ""
			n := 0
			for _, pair := range f.pairs(t) {
				if value, ok := strings.CutPrefix(pair, "PUBLIC_LEAK_CHECK="); ok {
					told, n = value, n+1
				}
			}
			switch {
			case want == "" && n != 0:
				t.Errorf("the pane was told PUBLIC_LEAK_CHECK=%q, want no such pair: the daemon resolved no check", told)
			case want != "" && (n != 1 || told != want):
				t.Errorf("the pane was told %d PUBLIC_LEAK_CHECK pairs, the last %q; want one naming the check the daemon resolved, %q", n, told, want)
			}
			if !tc.broken {
				return
			}
			// A broken setup the pane was told: a guard in the pane's own environment — told this
			// check, no checker, its PATH and configuration home holding nothing of the check —
			// refuses a clean write for it.
			guard := leakguard.New(leakguard.Options{
				Visibility: func(context.Context, string) (leakguard.Visibility, error) { return leakguard.Public, nil },
				Env:        []string{"PATH=" + t.TempDir(), "HOME=" + t.TempDir(), "XDG_CONFIG_HOME=" + t.TempDir(), "PUBLIC_LEAK_CHECK=" + told},
			})
			if err := guard.Text(context.Background(), leakguard.TextRequest{Repo: "invented-org/invented-repo", Text: "a clean title\n"}); err == nil {
				t.Errorf("a pane guard told PUBLIC_LEAK_CHECK=%s and no checker cleared a write; want it refused for the broken setup", told)
			}
		})
	}
}

// The resolved check is no runtime-owned name: an operator's pane variable and a spec's own Env
// are told after it and outrank it, since an operator may point a pane at another copy of the
// check. Both are refused for a name the runtime owns, so this is what keeps them allowed.
func TestAnOperatorsCheckAndASpecsOutrankTheResolvedOne(t *testing.T) {
	if ownedNames["PUBLIC_LEAK_CHECK"] {
		t.Fatal("PUBLIC_LEAK_CHECK is a runtime-owned name, so no pane variable and no spec Env may set it")
	}
	in := PaneInputs{StateDir: "/state", Workspace: "/state/workspaces/LEGION-43", LeakCheck: "/opt/machine/public-leak-check.sh"}
	in.OperatorEnv = map[string]string{"PUBLIC_LEAK_CHECK": "/opt/operator/public-leak-check.sh"}
	spec := testSpec()
	// The order tmux applies is the order of the pairs, so the last of a name is what the pane
	// holds: the daemon's resolved check, then the operator's, then the spec's.
	want := []string{"/opt/machine/public-leak-check.sh", "/opt/operator/public-leak-check.sh"}
	for _, told := range [][]string{nil, {"/opt/spec/public-leak-check.sh"}} {
		if told != nil {
			spec.Env["PUBLIC_LEAK_CHECK"] = told[0]
			want = append(want, told[0])
		}
		var got []string
		for _, pair := range panePairs(spec, in, secretFiles("/state", spec)) {
			if value, ok := strings.CutPrefix(pair, "PUBLIC_LEAK_CHECK="); ok {
				got = append(got, value)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("a pane's PUBLIC_LEAK_CHECK pairs = %q, want %q in that order", got, want)
		}
	}
}
