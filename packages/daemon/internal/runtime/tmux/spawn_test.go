package tmux

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestTreeName(t *testing.T) {
	t.Parallel()
	if got := treeName("LEGION-42"); got != "legion-42" {
		t.Errorf("treeName = %q", got)
	}
	long := "PROJ-" + strings.Repeat("X", 300)
	sum := sha256.Sum256([]byte(strings.ToLower(long)))
	want := strings.ToLower(long)[:160-17] + "-" + hex.EncodeToString(sum[:])[:16]
	if got := treeName(long); got != want || len(got) != 160 {
		t.Errorf("treeName(long) = %q (%d), want %q", got, len(got), want)
	}
}

func TestProvisionBoundIsZero(t *testing.T) {
	t.Parallel()
	if got := (&Runtime{}).ProvisionBound(); got != 0 {
		t.Errorf("ProvisionBound() = %s, want 0", got)
	}
	if got := (&Runtime{}).LaunchBound(); got != 0 {
		t.Errorf("LaunchBound() = %s, want 0", got)
	}
}

func TestReadPaneReport(t *testing.T) {
	t.Parallel()
	report, err := readPaneReport("new-window", result{stdout: "@42 %1 4242\n"}, true)
	if err != nil || report != (paneReport{window: "@42", pane: "%1", pid: 4242}) {
		t.Errorf("new-window report = (%+v, %v)", report, err)
	}
	report, err = readPaneReport("split-window", result{stdout: "%7 5151\n"}, false)
	if err != nil || report != (paneReport{pane: "%7", pid: 5151}) {
		t.Errorf("split-window report = (%+v, %v)", report, err)
	}
	for _, tc := range []struct {
		command string
		result  result
		window  bool
		want    string
	}{
		{"new-window", result{stdout: "GH_TOKEN=leaked-value\n", stderr: "unexpected output"}, true, "tmux new-window did not report a window id: unexpected output"},
		{"new-window", result{stdout: "@42 leaked 1\n"}, true, "tmux new-window did not report a pane id: tmux printed nothing on stderr"},
		{"split-window", result{stdout: "%7 0\n"}, false, "tmux split-window did not report a pane pid: tmux printed nothing on stderr"},
		{"new-window", result{exitCode: -1, signal: "signal: killed", stdout: "@7 %9 4242\n", stderr: "lost server"}, true, "tmux new-window was ended by signal: killed: lost server"},
		{"split-window", result{exitCode: 1, stdout: "%7 5151\n", stderr: "no space for new pane"}, false, "tmux split-window failed (exit 1): no space for new pane"},
	} {
		_, err := readPaneReport(tc.command, tc.result, tc.window)
		if err == nil || err.Error() != tc.want {
			t.Errorf("readPaneReport(%q) error = %v, want %q", tc.result.stdout, err, tc.want)
		}
	}
}

func testSpec() runtime.SpawnSpec {
	return runtime.SpawnSpec{
		Claim:      claim.Token("legion-omp-legion-43-tester"),
		Project:    "omp",
		Tree:       "LEGION-42",
		Issue:      "LEGION-43",
		Role:       claim.RoleTester,
		Generation: 2,
		BootToken:  "boot-secret",
		Env:        map[string]string{"JJ_USER": "legion-tester", "TZ": "UTC"},
		Secrets:    map[string]string{"ENVOY_TOKEN": "envoy-secret"},
		Prompt:     runtime.PromptParts{RolePromptPaths: []string{"/roles/tester.md"}},
	}
}

func TestPanePairs(t *testing.T) {
	t.Parallel()
	spec := testSpec()
	spec.IssueTrailer = spec.Issue
	in := PaneInputs{
		StateDir:    "/state",
		Workspace:   "/state/workspaces/LEGION-43",
		DaemonURL:   "http://127.0.0.1:13370",
		EnvoyURL:    "http://127.0.0.1:9020",
		NATSURLs:    []string{"nats://a:4222", "nats://b:4222"},
		GHOwnersDir: "/state/secrets/legion-omp-legion-43-tester-gh",
		GHDefault:   "acme",
		GH:          "/usr/bin/gh",
	}
	spec.Secrets["NATS_NKEY_SEED"] = "SU-seed"
	files := secretFiles("/state", spec)
	got := panePairs(spec, in, files)
	want := []string{
		"-e", "LEGION_TREE=LEGION-42",
		"-e", "LEGION_ISSUE=LEGION-43",
		"-e", "LEGION_ISSUE_TRAILER=LEGION-43",
		"-e", "LEGION_ROLE=tester",
		"-e", "LEGION_GENERATION=2",
		"-e", "LEGION_PROJECT=omp",
		"-e", "LEGION_DAEMON_URL=http://127.0.0.1:13370",
		"-e", "LEGION_STATE_DIR=/state",
		"-e", "LEGION_WORKSPACE=/state/workspaces/LEGION-43",
		"-e", "ENVOY_NATS_URL=nats://a:4222,nats://b:4222",
		"-e", "ENVOY_URL=http://127.0.0.1:9020",
		"-e", "GH_CONFIG_DIR=/state/secrets/legion-omp-legion-43-tester-gh/acme",
		"-e", "GH_TOKEN=",
		"-e", "GITHUB_TOKEN=",
		"-e", "GH_HOST=",
		"-e", "LEGION_GH_OWNERS_DIR=/state/secrets/legion-omp-legion-43-tester-gh",
		"-e", "LEGION_GH_PATH=/usr/bin/gh",
		"-e", "PI_SHELL_PREFIX=" + shellprefix.For("/state/bin"),
		"-e", "PI_CONFIG_FILES=",
		"-e", "GIT_TERMINAL_PROMPT=0",
		"-e", "PERSON_SIGNIN_TRADE=off",
		"-e", "OTEL_RESOURCE_ATTRIBUTES=legion.issue=LEGION-43,legion.role=tester",
		"-e", "JJ_USER=legion-tester",
		"-e", "TZ=UTC",
		"-e", "LEGION_BOOT_TOKEN_FILE=/state/secrets/legion-omp-legion-43-tester",
		"-e", "ENVOY_TOKEN_FILE=/state/secrets/legion-omp-legion-43-tester-envoy_token",
		"-e", "NATS_NKEY_SEED_FILE=/state/secrets/legion-omp-legion-43-tester-nats_nkey_seed",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("panePairs =\n%q\nwant\n%q", got, want)
	}

	in.NATSURLs = nil
	for _, pair := range panePairs(spec, in, files) {
		if strings.HasPrefix(pair, "ENVOY_NATS_URL=") {
			t.Errorf("an unconfigured NATS still produced %q", pair)
		}
	}

	unstamped := spec
	unstamped.IssueTrailer = ""
	for _, pair := range panePairs(unstamped, in, files) {
		if strings.HasPrefix(pair, "LEGION_ISSUE_TRAILER=") {
			t.Errorf("a pane that stamps no issue key still produced %q", pair)
		}
	}

	controller := runtime.SpawnSpec{
		Claim: claim.ControllerToken("omp"), Project: "omp", Role: claim.RoleController, Generation: 1, BootToken: "boot-secret",
		Prompt: runtime.PromptParts{RolePromptPaths: []string{"/roles/controller-root.md"}},
	}
	in.GHOwnersDir = runtime.GHConfigDir("/state", controller.Claim)
	wantPairs := map[string]string{
		"GH_CONFIG_DIR=":        in.GHOwnersDir + "/acme",
		"GH_TOKEN=":             "",
		"GITHUB_TOKEN=":         "",
		"GH_HOST=":              "",
		"LEGION_GH_OWNERS_DIR=": in.GHOwnersDir,
		"LEGION_GH_PATH=":       "/usr/bin/gh",
	}
	found := map[string]bool{}
	for _, pair := range panePairs(controller, in, secretFiles("/state", controller)) {
		for name, value := range wantPairs {
			if pair == name+value {
				found[name] = true
			}
		}
	}
	for name := range wantPairs {
		if !found[name] {
			t.Errorf("a controller pane was not told %q", name)
		}
	}
}

func TestPanePairsCarryTheSessionVariablesUnderASessionDatabaseAlone(t *testing.T) {
	spec := testSpec()
	files := secretFiles("/state", spec)
	in := PaneInputs{StateDir: "/state", Workspace: "/state/workspaces/LEGION-43", DaemonURL: "http://127.0.0.1:13370", EnvoyURL: "http://127.0.0.1:9020"}
	told := func(pairs []string) map[string]string {
		values := map[string]string{}
		for i := 1; i < len(pairs); i += 2 {
			name, value, _ := strings.Cut(pairs[i], "=")
			values[name] = value
		}
		return values
	}

	onFiles := panePairs(spec, in, files)
	for _, name := range []string{"OMP_SESSION_STORAGE", "OMP_SESSION_SQL_DSN_FILE"} {
		if value, ok := told(onFiles)[name]; ok {
			t.Errorf("a pane under the files store is told %s=%s", name, value)
		}
	}

	in.SessionDSNFile = "/etc/legion/session-dsn"
	inDatabase := panePairs(spec, in, files)
	values := told(inDatabase)
	if values["OMP_SESSION_STORAGE"] != "sql" || values["OMP_SESSION_SQL_DSN_FILE"] != "/etc/legion/session-dsn" {
		t.Errorf("a pane under a session database is told OMP_SESSION_STORAGE=%q, OMP_SESSION_SQL_DSN_FILE=%q; want sql and the URL file",
			values["OMP_SESSION_STORAGE"], values["OMP_SESSION_SQL_DSN_FILE"])
	}
	if len(inDatabase) != len(onFiles)+4 {
		t.Errorf("a pane under a session database is told %d pairs, want the files store's %d and the two session variables", len(inDatabase)/2, len(onFiles)/2)
	}
}

func TestNoPaneIsToldAnXDGDirectory(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	in := PaneInputs{
		StateDir: stateDir, Workspace: filepath.Join(stateDir, "workspaces", "LEGION-43"),
		DaemonURL: "http://127.0.0.1:13370", EnvoyURL: "http://127.0.0.1:9020",
		GHOwnersDir: filepath.Join(stateDir, "secrets", "gh"), GHDefault: "acme", GH: "/usr/bin/gh",
	}
	for kind, spec := range map[string]runtime.SpawnSpec{"a tree pane": testSpec(), "the controller's pane": controllerSpec(t, "omp")} {
		variables, err := PaneVariables(spec, in, secretFiles(stateDir, spec))
		if err != nil {
			t.Fatalf("PaneVariables for %s: %v", kind, err)
		}
		for _, variable := range variables {
			if name, _, _ := strings.Cut(variable, "="); strings.HasPrefix(name, "XDG_") {
				t.Errorf("%s is told %q", kind, variable)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(stateDir, "home")); !os.IsNotExist(err) {
		t.Errorf("the runtime made a home under the state directory (stat: %v)", err)
	}
}

func TestTmuxRuntimeNeverReadsSpecPlugins(t *testing.T) {
	t.Parallel()
	in := PaneInputs{
		StateDir:    "/state",
		Workspace:   "/state/workspaces/LEGION-43",
		DaemonURL:   "http://127.0.0.1:13370",
		EnvoyURL:    "http://127.0.0.1:9020",
		NATSURLs:    []string{"nats://a:4222"},
		GHOwnersDir: "/state/secrets/legion-omp-legion-43-tester-gh", GHDefault: "acme", GH: "/usr/bin/gh",
	}
	plain := testSpec()
	withPlugins := testSpec()
	withPlugins.Plugins = &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: 24}
	if got, want := panePairs(withPlugins, in, secretFiles("/state", withPlugins)), panePairs(plain, in, secretFiles("/state", plain)); !reflect.DeepEqual(got, want) {
		t.Errorf("panePairs with Plugins set =\n%q\nwant the same as without it:\n%q", got, want)
	}
	if got, want := secretFiles("/state", withPlugins), secretFiles("/state", plain); !reflect.DeepEqual(got, want) {
		t.Errorf("secretFiles with Plugins set = %+v, want the same as without it: %+v", got, want)
	}
}

func TestPaneVariablesNamesNoOverlayOfLegionsOwn(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	variables, err := PaneVariables(testSpec(), PaneInputs{StateDir: stateDir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(variables, "PI_CONFIG_FILES=") {
		t.Errorf("a pane's variables = %q, want an empty PI_CONFIG_FILES among them", variables)
	}
	var settings []string
	if err := filepath.WalkDir(stateDir, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case entry.IsDir():
			return nil
		}
		if ext := filepath.Ext(path); ext == ".yml" || ext == ".yaml" {
			settings = append(settings, path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(settings) != 0 {
		t.Errorf("PaneVariables wrote %q under the state directory, want no settings file of Legion's", settings)
	}
}

func TestValidateSpawnSpecRefuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mutate func(*runtime.SpawnSpec)
		want   string
	}{
		{"no claim", func(s *runtime.SpawnSpec) { s.Claim = "" }, "spawn: no claim token"},
		{"the person sign-in trade", func(s *runtime.SpawnSpec) { s.Env[runtime.PersonTradeVariable] = "on" }, "spawn legion-omp-legion-43-tester: Env sets PERSON_SIGNIN_TRADE, which the runtime sets itself"},
		{"the controller's marker", func(s *runtime.SpawnSpec) { s.Env["LEGION_CONTROLLER"] = "1" }, "spawn legion-omp-legion-43-tester: Env sets LEGION_CONTROLLER, which the runtime sets itself"},
		{"the composed spend attributes", func(s *runtime.SpawnSpec) { s.Env[runtime.SpendAttributesVariable] = "legion.issue=OTHER-1" },
			"spawn legion-omp-legion-43-tester: Env sets " + runtime.SpendAttributesVariable + ", which the runtime sets itself"},
		{"the pane's PATH", func(s *runtime.SpawnSpec) { s.Env["PATH"] = "/srv/tools/bin:/usr/bin" },
			"spawn legion-omp-legion-43-tester: Env sets PATH, which the runtime sets itself"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := testSpec()
			tc.mutate(&spec)
			err := validateSpawnSpec(spec, nil, nil)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("validateSpawnSpec = %v, want %q", err, tc.want)
			}
		})
	}
	if err := validateSpawnSpec(testSpec(), []string{"ANTHROPIC_API_KEY"}, map[string]string{"ELAN_HOME": "/opt/elan"}); err != nil {
		t.Errorf("a well-formed spec was refused: %v", err)
	}
}

func TestValidateSpawnSpecRefusesACollisionWithAProviderKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		key    string
		mutate func(*runtime.SpawnSpec)
		want   string
	}{
		{"a secret of the same name", "ENVOY_TOKEN", func(*runtime.SpawnSpec) {},
			"spawn legion-omp-legion-43-tester: provider key ENVOY_TOKEN would not reach OMP: the pane carries ENVOY_TOKEN_FILE"},
		{"its pointer in Env", "ANTHROPIC_API_KEY", func(s *runtime.SpawnSpec) { s.Env["ANTHROPIC_API_KEY_FILE"] = "/state/anthropic" },
			"spawn legion-omp-legion-43-tester: provider key ANTHROPIC_API_KEY would not reach OMP: the pane carries ANTHROPIC_API_KEY_FILE"},
		{"a variable of the same name in Env", "JJ_USER", func(*runtime.SpawnSpec) {},
			"spawn legion-omp-legion-43-tester: provider key JJ_USER is also set in Env"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := testSpec()
			tc.mutate(&spec)
			if err := validateSpawnSpec(spec, []string{tc.key}, nil); err == nil || err.Error() != tc.want {
				t.Fatalf("validateSpawnSpec = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestNewRefusesAProviderKeyEveryPaneCarries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		file string
		want string
	}{
		{"one the daemon's own environment carries", "HOME", "tmux runtime: provider key HOME is a variable every pane already carries"},
		{"a variable the runtime sets", "LEGION_TREE", "tmux runtime: provider key LEGION_TREE is a variable every pane already carries"},
		{"PATH", "PATH", "tmux runtime: provider key PATH is a variable every pane already carries"},
		{"one whose pointer every pane carries", "LEGION_BOOT_TOKEN", "tmux runtime: provider key LEGION_BOOT_TOKEN would not reach OMP: every pane carries LEGION_BOOT_TOKEN_FILE"},
		{"one a resumed Oh My Pi pane is told", "OMP_SESSION_EXCLUSIVE", "tmux runtime: provider key OMP_SESSION_EXCLUSIVE: the runtime sets it on every resumed Oh My Pi pane itself, after the operator's variables"},
		{"one a Claude Code pane is told", "CLAUDE_CONFIG_DIR", "tmux runtime: provider key CLAUDE_CONFIG_DIR: the runtime sets it on every Claude Code pane itself, after the operator's variables"},
		{"Oh My Pi's config root", "OMP_CONFIG_ROOT", "tmux runtime: provider key OMP_CONFIG_ROOT: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"},
		{"Oh My Pi's config directory", "PI_CONFIG_DIR", "tmux runtime: provider key PI_CONFIG_DIR: it decides where Oh My Pi keeps the session a resume reads, which the runtime places itself"},
		{"a file not named for a variable", "KEY.tmp", `tmux runtime: provider-env entry "KEY.tmp" is not named for an environment variable`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			dir := filepath.Join(stateDir, "secrets", "provider-env")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := New(Options{
				Project: "omp", StateDir: stateDir, StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
				EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
				Conns: fake.NewConns(), Environ: []string{"HOME=/home/legion", "PATH=/usr/bin:/bin"},
				Executable: func() (string, error) { return "/opt/legion", nil }, ProviderEnvDir: dir, GitHubBundles: appauth.BundlesOf(staticCredential),
				ControllerCredential: staticControllerCredential, GH: fakeGH, ClaimRepository: acmeWidgets, ClaimRole: claimNamedRole,
			})
			if err == nil || err.Error() != tc.want {
				t.Fatalf("New = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestNewRefusesAProviderDispatchTokenOnlyWhenDispatchIsConfigured(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		dispatch   bool
		wantRefuse bool
	}{
		{"configured", true, true},
		{"not configured", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			dir := filepath.Join(stateDir, "secrets", "provider-env")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "DISPATCH_TOKEN"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			opts := Options{
				Project: "omp", StateDir: stateDir, StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
				EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
				Conns: fake.NewConns(), Environ: []string{"PATH=/usr/bin:/bin"}, TmuxPath: filepath.Join(stateDir, "tmux"),
				Executable: func() (string, error) { return "/opt/legion", nil }, ProviderEnvDir: dir, GitHubBundles: appauth.BundlesOf(staticCredential),
				ControllerCredential: staticControllerCredential, GH: fakeGH, ClaimRepository: acmeWidgets, ClaimRole: claimNamedRole,
			}
			if tc.dispatch {
				opts.DispatchURL = "http://127.0.0.1:18766"
				opts.DispatchTokenFile = filepath.Join(stateDir, "secrets", runtime.DispatchTokenFileName)
			}
			_, err := New(opts)
			want := "tmux runtime: provider key DISPATCH_TOKEN would not reach OMP: every pane carries DISPATCH_TOKEN_FILE"
			if tc.wantRefuse && (err == nil || err.Error() != want) {
				t.Fatalf("New = %v, want %q", err, want)
			}
			if !tc.wantRefuse && err != nil && strings.Contains(err.Error(), "DISPATCH_TOKEN") {
				t.Fatalf("New refused DISPATCH_TOKEN without configured Dispatch: %v", err)
			}
		})
	}
}

func TestRuntimeOwnedIsWhatEveryPaneIsToldByTheRuntime(t *testing.T) {
	t.Parallel()
	spec := testSpec()
	spec.Env, spec.Secrets = nil, nil
	spec.IssueTrailer = spec.Issue
	spec.Session = runtime.SessionStart{
		Mode: "a2", Role: "reviewer", RequestID: "request", AttemptID: "attempt", RunEpoch: 1, ModeEpoch: 1,
		ReviewRoundID: "f2475550-bfd9-4c92-a8e6-de899967c20a",
	}
	in := PaneInputs{
		StateDir: "/state", Workspace: "/state/workspaces/LEGION-43", DaemonURL: "http://127.0.0.1:13370",
		Checkout: workspace.Copy{TargetRef: "refs/legion/target/fixture"},
		EnvoyURL: "http://127.0.0.1:9020", NATSURLs: []string{"nats://a:4222"},
		DispatchURL: "http://127.0.0.1:18766", DispatchTokenFile: "/state/secrets/" + runtime.DispatchTokenFileName,
		GHOwnersDir: "/state/secrets/legion-omp-legion-43-tester-gh", GHDefault: "acme", GH: "/usr/bin/gh",
		SessionDSNFile:          "/etc/legion/session-dsn",
		LeakCheckManifestSHA256: strings.Repeat("5e", 32),
	}
	owned := maps.Clone(runtimeOwned)
	maps.Copy(owned, composed)
	told := map[string]bool{}
	pairs := panePairs(spec, in, secretFiles("/state", spec))
	for i := 1; i < len(pairs); i += 2 {
		name, _, _ := strings.Cut(pairs[i], "=")
		told[name] = true
	}
	if !reflect.DeepEqual(told, owned) {
		t.Errorf("a pane is told %v by the runtime, and runtimeOwned with the composed names is %v", slices.Sorted(maps.Keys(told)), slices.Sorted(maps.Keys(owned)))
	}
	in.LeakCheck = "/opt/machine/public-leak-check.sh"
	withCheck := map[string]bool{}
	pairs = panePairs(spec, in, secretFiles("/state", spec))
	for i := 1; i < len(pairs); i += 2 {
		name, _, _ := strings.Cut(pairs[i], "=")
		withCheck[name] = true
	}
	want := maps.Clone(owned)
	want["PUBLIC_LEAK_CHECK"] = true
	if !reflect.DeepEqual(withCheck, want) {
		t.Errorf("a pane told a resolved check is told %v, want the runtime's own names and PUBLIC_LEAK_CHECK", slices.Sorted(maps.Keys(withCheck)))
	}
	if ownedNames["PUBLIC_LEAK_CHECK"] {
		t.Error("PUBLIC_LEAK_CHECK is in ownedNames, so a spec that points its pane at another copy of the check is refused")
	}
}

func TestAPinnedTargetGivesTheReviewHeadAndGitAndABaseOnlyWhenNamed(t *testing.T) {
	t.Parallel()
	const head, base = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	spec := testSpec()
	for _, tc := range []struct {
		name     string
		checkout workspace.Copy
		want     map[string]string
	}{
		{"no target", workspace.Copy{}, map[string]string{}},
		{"a head alone", workspace.Copy{TargetRef: "refs/legion/target/r", Head: head},
			map[string]string{workspace.ReviewHeadEnv: head, workspace.ReviewGitExecEnv: "/usr/bin/git"}},
		{"a head and a base", workspace.Copy{TargetRef: "refs/legion/target/r", Head: head, Base: base},
			map[string]string{workspace.ReviewHeadEnv: head, workspace.ReviewBaseEnv: base, workspace.ReviewGitExecEnv: "/usr/bin/git"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := PaneInputs{StateDir: "/state", Workspace: "/state/workspaces/LEGION-43", Checkout: tc.checkout, ReviewGit: "/usr/bin/git"}
			got := map[string]string{}
			pairs := panePairs(spec, in, secretFiles("/state", spec))
			for i := 1; i < len(pairs); i += 2 {
				name, value, _ := strings.Cut(pairs[i], "=")
				if name == workspace.ReviewHeadEnv || name == workspace.ReviewBaseEnv || name == workspace.ReviewGitExecEnv {
					got[name] = value
				}
			}
			if !maps.Equal(got, tc.want) {
				t.Errorf("the pane is told %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAPaneIsToldTheDeploymentsCheckerOnlyWhereItNamesOne(t *testing.T) {
	t.Parallel()
	checker := strings.Repeat("5e", 32)
	for _, tc := range []struct {
		name, sha string
		want      []string
	}{
		{name: "a deployment that names a check", sha: checker, want: []string{checker}},
		{name: "a deployment that names none", sha: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := testSpec()
			in := PaneInputs{StateDir: "/state", Workspace: "/state/workspaces/LEGION-43", LeakCheckManifestSHA256: tc.sha}
			var told []string
			for _, pair := range panePairs(spec, in, secretFiles("/state", spec)) {
				if value, ok := strings.CutPrefix(pair, leakguard.CheckerVar+"="); ok {
					told = append(told, value)
				}
			}
			if !slices.Equal(told, tc.want) {
				t.Errorf("the pane was told %s %q, want %q", leakguard.CheckerVar, told, tc.want)
			}
		})
	}
}

func TestNoPaneIsToldTheBytecodeCheckerNorMaySetIt(t *testing.T) {
	t.Parallel()
	name := leakguard.BytecodeCheckerVar
	spec := testSpec()
	in := PaneInputs{StateDir: "/state", Workspace: "/state/workspaces/LEGION-43", LeakCheck: "/opt/machine/public-leak-check.sh",
		LeakCheckManifestSHA256: strings.Repeat("5e", 32)}
	for _, pair := range panePairs(spec, in, secretFiles("/state", spec)) {
		if strings.HasPrefix(pair, name+"=") {
			t.Errorf("a pane is told %s, which only a pod's launcher tells", pair)
		}
	}
	spec.Env[name] = "cpython-313:" + strings.Repeat("6f", 32)
	if err, want := validateSpawnSpec(spec, nil, nil), "spawn legion-omp-legion-43-tester: Env sets "+name+", which the runtime sets itself"; err == nil || err.Error() != want {
		t.Errorf("validateSpawnSpec with %s in its Env = %v, want %q", name, err, want)
	}
	if err, want := CheckOperatorNames(nil, paneuser.Account{}, map[string]string{name: "cpython-313:" + strings.Repeat("6f", 32)}, nil, true),
		"tmux runtime: pane variable "+name+" is one only a pod's launcher sets, which no pane is told"; err == nil || err.Error() != want {
		t.Errorf("CheckOperatorNames with the pane variable %s = %v, want %q", name, err, want)
	}
	if err, want := CheckOperatorNames(nil, paneuser.Account{}, nil, []string{name}, true),
		"tmux runtime: provider key "+name+" is one only a pod's launcher sets, which no pane is told"; err == nil || err.Error() != want {
		t.Errorf("CheckOperatorNames with the provider key %s = %v, want %q", name, err, want)
	}
}

func TestAWorkspaceThatCannotBeReadIsNotReportedAsNeverProvisioned(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a directory whatever its mode")
	}
	stateDir := t.TempDir()
	r := &Runtime{stateDir: stateDir}
	spec := testSpec()
	spec.Repository = ghrepo.MustParse("sjawhar/legion")
	repositories := filepath.Join(stateDir, "workspaces", "sjawhar", "legion")
	if err := os.MkdirAll(filepath.Join(repositories, "legion-43"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(repositories, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(repositories, 0o700) })
	_, err := r.workspaceDir(spec)
	if err == nil || strings.Contains(err.Error(), "never provisioned") || !strings.Contains(err.Error(), "permission denied") {
		t.Fatalf("workspaceDir under an unreadable directory = %v, want the stat's own failure", err)
	}

	if err := os.Chmod(repositories, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repositories, "legion-43")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repositories, "legion-43"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.workspaceDir(spec); err == nil || strings.Contains(err.Error(), "never provisioned") || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatalf("workspaceDir over a file = %v, want it named as not a directory", err)
	}
}

func TestAPaneWorksInTheWorkspaceItsRuntimeLocates(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	r := &Runtime{stateDir: stateDir}
	spec := testSpec()

	spec.Repository = ghrepo.MustParse("sjawhar/legion")
	provisioned := filepath.Join(stateDir, "workspaces", "sjawhar", "legion", "legion-43")
	if _, err := r.workspaceDir(spec); err == nil || !strings.Contains(err.Error(), "never provisioned") {
		t.Fatalf("workspaceDir before the outbox provisioned it = %v, want a refusal", err)
	}
	if _, err := os.Stat(provisioned); !os.IsNotExist(err) {
		t.Fatalf("a refused launch made %s (%v)", provisioned, err)
	}
	if err := os.MkdirAll(provisioned, 0o700); err != nil {
		t.Fatal(err)
	}
	if dir, err := r.workspaceDir(spec); err != nil || dir != provisioned {
		t.Fatalf("workspaceDir = %q, %v; want the provisioned %s", dir, err, provisioned)
	}

	spec.Repository = ghrepo.Repository{}
	own := filepath.Join(stateDir, "workspaces", "LEGION-43")
	if dir, err := r.workspaceDir(spec); err != nil || dir != own {
		t.Fatalf("workspaceDir with no repository = %q, %v; want %s", dir, err, own)
	}
	if info, err := os.Stat(own); err != nil || !info.IsDir() {
		t.Fatalf("the issue's own workspace %s was not made: %v", own, err)
	}
}

func TestAnA1ReviewerOnAnIssueWithNoWorkspaceIsProvisionedThenPreparedThenStarted(t *testing.T) {
	t.Parallel()
	const head, base, git = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222", "/usr/bin/git"
	launch := func(t *testing.T, refuse error) (*fakeServerRuntime, workspace.Workspace, runtime.SpawnSpec, []string, error) {
		t.Helper()
		f := newFakeServerRuntimeWith(t, nil, quietLog(), nil)
		spec := f.spec(t, claim.RoleReviewer)
		located, err := workspace.Location(f.stateDir, spec.Repository, spec.Issue)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(located.Dir); err != nil {
			t.Fatal(err)
		}
		spec.ReviewHead, spec.ReviewBase = head, base
		spec.Env[workspace.ReviewHeadEnv], spec.Env[workspace.ReviewBaseEnv], spec.Env[workspace.ReviewGitExecEnv] = head, base, git
		var steps []string
		f.provisionSession = func(_ context.Context, req workspace.Request, target workspace.Checkout) (workspace.Copy, error) {
			steps = append(steps, fmt.Sprintf("provision %s %s %s %q", req.Issue, req.Repo, req.DefaultBranch, target.Ref))
			return workspace.Copy{Workspace: located}, os.MkdirAll(located.Dir, 0o700)
		}
		f.prepareReview = func(_ context.Context, issue string, repo ghrepo.Repository, git, base, head string) error {
			if _, err := os.Stat(located.Dir); err != nil {
				return fmt.Errorf("the review objects go into the provisioned workspace: %w", err)
			}
			started := slices.ContainsFunc(f.argvs, func(argv []string) bool { return verb(argv) == "new-window" })
			steps = append(steps, fmt.Sprintf("prepare %s %s %s %s..%s started=%t", issue, repo, git, base, head, started))
			return refuse
		}
		_, err = f.Spawn(t.Context(), spec)
		return f, located, spec, steps, err
	}

	f, located, spec, steps, err := launch(t, nil)
	if err != nil {
		t.Fatalf("Spawn of the reviewer: %v", err)
	}
	want := []string{
		`provision LEGION-43 acme/widgets main ""`,
		"prepare LEGION-43 acme/widgets " + git + " " + base + ".." + head + " started=false",
	}
	if !slices.Equal(steps, want) {
		t.Fatalf("the reviewer's launch ran %q, want %q", steps, want)
	}
	if got := strings.Join(f.pairs(t), "\n"); !strings.Contains(got, "LEGION_WORKSPACE="+located.Dir+"\n") {
		t.Errorf("the reviewer did not start in its issue's provisioned workspace %s: %s", located.Dir, got)
	}

	refused := errors.New("the recorded commit is unavailable")
	f, _, spec, _, err = launch(t, refused)
	if !errors.Is(err, refused) || !strings.Contains(err.Error(), string(spec.Claim)) {
		t.Errorf("Spawn of a reviewer whose commits cannot be prepared = %v, want the refusal naming the claim", err)
	}
	if slices.ContainsFunc(f.argvs, func(argv []string) bool { return verb(argv) == "new-window" }) {
		t.Error("a reviewer whose commits could not be prepared was started")
	}
}
