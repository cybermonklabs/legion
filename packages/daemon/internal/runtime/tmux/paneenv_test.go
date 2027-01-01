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

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

func checkWorkerPaneOverlays(t *testing.T, pairs []string, stateDir string, configured ...string) {
	t.Helper()
	raw, found := pairValue(pairs, "PI_CONFIG_FILES")
	files := filepath.SplitList(raw)
	if !found || len(files) != len(configured)+1 || !slices.Equal(files[1:], configured) {
		t.Fatalf("worker PI_CONFIG_FILES = %q, want the staged settings file followed by %q", raw, configured)
	}
	if path := files[0]; filepath.Dir(path) != filepath.Join(stateDir, "secrets") {
		t.Errorf("worker's first overlay %q is outside the pane's secrets directory", path)
	}
}

func TestThePaneIsToldTheOperatorsVariablesAndOverlays(t *testing.T) {
	t.Parallel()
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
	const want = "/etc/legion-operator/overlay.yml:/etc/legion-operator/project.yml"
	if got, set := pairValue(values, "PI_CONFIG_FILES"); !set || got != want {
		t.Errorf("PI_CONFIG_FILES=%q (set %t), want %q", got, set, want)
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

func TestNewRefusesAnOperatorPaneVariableTheRuntimeOwns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		env      map[string]string
		overlays []string
		want     string
	}{
		{"a tree pane's variable", map[string]string{"LEGION_ISSUE": "X-1"}, nil, "tmux runtime: pane variable LEGION_ISSUE is one the runtime sets on every pane itself"},
		{"the controller's marker", map[string]string{"LEGION_CONTROLLER": "1"}, nil, "tmux runtime: pane variable LEGION_CONTROLLER is one the runtime sets on every pane itself"},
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

func TestNewRefusesARelativeDispatchTokenFileNamingNoPath(t *testing.T) {
	t.Parallel()
	const pasted = "madeUpDispatchToken0123456789"
	opts := paneEnvOptions(t, nil, nil)
	opts.DispatchURL, opts.DispatchTokenFile = "https://dispatch.example", pasted
	if _, err := New(opts); err == nil || err.Error() != "tmux runtime: the Dispatch token file's path is not absolute" {
		t.Fatalf("New with a relative Dispatch token file = %v, want the refusal naming no path", err)
	}
}

func TestNewRefusesAPaneVariableThatMovesSessionsOrHoldsAPassword(t *testing.T) {
	t.Parallel()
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
	_, ompPairs, err := NewOmpLauncher(nil, "omp").Launch(runtime.SpawnSpec{ResumeSessionFile: "/state/s.jsonl"}, Host{}, "/state/p.md")
	if err != nil {
		t.Fatal(err)
	}
	for kind, pairs := range map[string][]string{
		"a Claude Code pane":      claudeEnvironment("/state/claude/c"),
		"a resumed Oh My Pi pane": ompPairs,
	} {
		if len(pairs) == 0 {
			t.Errorf("%s carries no pair of its own", kind)
		}
		for i := 1; i < len(pairs); i += 2 {
			name, _, _ := strings.Cut(pairs[i], "=")
			if refusedPaneVariables(map[string]string{name: "x"}, nil) == nil {
				t.Errorf("%s is told %s after the operator's variables, and the operator may set it", kind, name)
			}
			if refusedProviderKeys(name) == nil {
				t.Errorf("%s is told %s after the operator's variables, and a provider key may take its name", kind, name)
			}
		}
	}
	if err := refusedPaneVariables(map[string]string{"WIDGETS_URL": "https://widgets.example/acme", "LEDGER_DSN_FILE": "/etc/legion-ledger/dsn",
		"CLAUDE_CODE_DISABLE_BACKGROUND_TASKS": "1"}, nil); err != nil {
		t.Errorf("CheckOperatorNames with a URL holding no password, a _FILE pointer of the operator's and Claude Code's background tasks: %v", err)
	}
}

func refusedPaneVariables(env map[string]string, providerKeys []string) error {
	return CheckOperatorNames(nil, paneuser.Account{}, env, providerKeys, true, false)
}

func refusedProviderKeys(names ...string) error {
	return CheckOperatorNames(nil, paneuser.Account{}, nil, names, true, false)
}

func TestAProviderKeyThePaneWouldCarryIsRefusedAtBoot(t *testing.T) {
	t.Parallel()
	paneUser := paneuser.Account{Name: "legion-pane", UID: 4242, GID: 4242, Home: "/var/lib/legion-pane"}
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
			err := CheckOperatorNames(environ, tc.account, tc.paneEnv, []string{tc.key}, true, false)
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

func TestPaneVariablesOfThePaneUsersAccountAreRefused(t *testing.T) {
	t.Parallel()
	account := paneuser.Account{Name: "legion-pane", UID: 4242, GID: 4242, Home: "/var/lib/legion-pane"}
	for _, name := range []string{"HOME", "USER", "LOGNAME", "SUDO_USER", "SUDO_UID", "SUDO_GID", "SUDO_COMMAND", "SUDO_HOME"} {
		t.Run(name, func(t *testing.T) {
			paneEnv := map[string]string{name: "/srv/panes"}
			want := "tmux runtime: pane variable " + name + " is one the runtime sets on every pane itself"
			if err := CheckOperatorNames(nil, account, paneEnv, nil, true, false); err == nil || err.Error() != want {
				t.Errorf("CheckOperatorNames under a pane user = %v, want %q", err, want)
			}
			if err := CheckOperatorNames(nil, paneuser.Account{}, paneEnv, nil, true, false); err != nil {
				t.Errorf("CheckOperatorNames with no pane user = %v, want no refusal", err)
			}
		})
	}
}

func paneEnvOptions(t *testing.T, env map[string]string, overlays []string) Options {
	t.Helper()
	tmuxPath := requireTmux(t)
	return Options{
		Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		Conns: fake.NewConns(), Environ: []string{"PATH=/usr/bin:/bin"}, TmuxPath: tmuxPath,
		Executable: func() (string, error) { return "/opt/legion", nil }, GitHubBundles: appauth.BundlesOf(staticCredential),
		ControllerCredential: staticControllerCredential, GH: fakeGH, ClaimRepository: acmeWidgets, ClaimRole: claimNamedRole,
		PaneEnv: env, PiConfigFiles: overlays,
	}
}

func TestALaunchCollidingWithAnOperatorPaneVariableIsRefused(t *testing.T) {
	t.Parallel()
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

func TestALaunchedPaneIsToldTheOperatorsBlock(t *testing.T) {
	t.Parallel()
	f := newFakeServerRuntime(t, staticCredential, nil)
	f.operatorEnv = map[string]string{"LAKE_CACHE_DIR": "/legion/lake-cache"}
	f.piConfigFiles = []string{"/etc/legion-operator/overlay.yml"}
	spec := f.spec(t, claim.RoleTester)
	if _, err := f.Spawn(context.Background(), spec); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	pairs := f.pairs(t)
	if want := "LAKE_CACHE_DIR=/legion/lake-cache"; !slices.Contains(pairs, want) {
		t.Errorf("the pane's pairs = %q, want %q", pairs, want)
	}
	checkWorkerPaneOverlays(t, pairs, f.stateDir, "/etc/legion-operator/overlay.yml")
	for _, pair := range pairs {
		if strings.HasPrefix(pair, "PATH=") {
			t.Errorf("PATH rode a -e pair: %q", pair)
		}
	}
}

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

func TestPaneEnvMaySetXDGConfigHome(t *testing.T) {
	t.Parallel()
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

func TestAPaneWithNoOverlayNamesTheDaemonsSettingsAlone(t *testing.T) {
	t.Parallel()
	f := newFakeServerRuntimeWith(t, nil, nil, func(*Options) {})
	for _, spec := range []runtime.SpawnSpec{f.spec(t, claim.RoleTester), controllerSpec(t, "omp")} {
		_, pairs := newWindow(t, f, spec)
		checkWorkerPaneOverlays(t, pairs, f.stateDir)
	}
}

func TestOnlyTheNamedRolesPanesAreToldTheirOwnOverlays(t *testing.T) {
	t.Parallel()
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
	specs := map[claim.Role]runtime.SpawnSpec{claim.RoleController: controllerSpec(t, "omp")}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleImplementer, claim.RoleArchitect} {
		specs[role] = runtimeOn(t, nil).spec(t, role)
	}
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
	_, tester := launch(t, own, claim.RoleTester)
	checkWorkerPaneOverlays(t, tester, stateDir, "/etc/legion-operator/overlay.yml", "/etc/legion-operator/fallback.yml", "/etc/legion-operator/tester.yml")
	_, controller := launch(t, own, claim.RoleController)
	checkWorkerPaneOverlays(t, controller, stateDir, "/etc/legion-operator/overlay.yml", "/etc/legion-operator/fallback.yml")
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleArchitect} {
		with, pairs := launch(t, own, role)
		without, _ := launch(t, nil, role)
		if !slices.Equal(with, without) {
			t.Errorf("the %s's new-window with another role's overlays =\n%q\nwant the one without the key:\n%q", role, with, without)
		}
		checkWorkerPaneOverlays(t, pairs, stateDir, "/etc/legion-operator/overlay.yml")
	}
}

func TestNewRefusesARoleOverlayPIConfigFilesCannotName(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"fallback.yml", "/etc/a:b.yml"} {
		opts := paneEnvOptions(t, nil, nil)
		opts.RoleConfigFiles = map[claim.Role][]string{claim.RoleMerger: {file}}
		want := `tmux runtime: Oh My Pi overlay "` + file + `" is not an absolute path PI_CONFIG_FILES can name`
		if _, err := New(opts); err == nil || err.Error() != want {
			t.Errorf("New with the merger's overlay %q = %v, want %q", file, err, want)
		}
	}
}

func daemonPATH(o *Options) string {
	for _, entry := range o.Environ {
		if path, ok := strings.CutPrefix(entry, "PATH="); ok {
			return path
		}
	}
	return ""
}

func TestAPaneIsToldTheCheckTheDaemonResolvedOnItsOwnMachine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		environ func(t *testing.T, o *Options) string
		broken  bool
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

func TestAnOperatorsCheckAndASpecsOutrankTheResolvedOne(t *testing.T) {
	t.Parallel()
	if ownedNames["PUBLIC_LEAK_CHECK"] {
		t.Fatal("PUBLIC_LEAK_CHECK is a runtime-owned name, so no pane variable and no spec Env may set it")
	}
	in := PaneInputs{StateDir: "/state", Workspace: "/state/workspaces/LEGION-43", LeakCheck: "/opt/machine/public-leak-check.sh"}
	in.OperatorEnv = map[string]string{"PUBLIC_LEAK_CHECK": "/opt/operator/public-leak-check.sh"}
	spec := testSpec()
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
