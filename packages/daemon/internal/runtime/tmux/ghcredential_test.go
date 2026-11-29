package tmux

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// staticCredentialExpiry is the lease expiry every rendered test credential carries.
var staticCredentialExpiry = time.Date(2026, 10, 8, 13, 0, 0, 0, time.UTC)

// appOf is the App a role of Legion's acts as (appauth.AppRoleFor, under a deployment that
// defines no role of its own); a role it does not define fails the test.
func appOf(t testing.TB, role claim.Role) appauth.AppRole {
	t.Helper()
	app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
	if err != nil {
		t.Fatal(err)
	}
	return app
}

// legionApp is appOf for a helper with no test to fail: it panics on a role the deployment does
// not define, which only a test of a role Legion does not have reaches.
func legionApp(role claim.Role) appauth.AppRole {
	app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
	if err != nil {
		panic(err)
	}
	return app
}

// staticCredentialToken is the write token staticCredential renders for role: one per App, so a
// review role's files and an implement role's differ as the two Apps' tokens do.
func staticCredentialToken(role claim.Role) string {
	return "ghs_" + string(legionApp(role)) + "_token"
}

// staticOwnerToken is the lease staticCredential renders for role on an owner other than the
// pane's own: that owner's own installation lease, which a role's bundle holds at the role's
// own permissions and no narrower (appauth.GitHubCredential, INFRA-2543).
func staticOwnerToken(role claim.Role, owner string) string {
	return "ghs_" + string(legionApp(role)) + "_lease_" + owner
}

// staticCredential is the runtime's GitHubCredential in every test that needs one: a bundle of
// the two owners acme and sjawhar (and repo's own, when it is another), the role's App's token
// for repo's owner (appauth.AppRoleFor) in that owner's directory — acme when repo is the zero
// Repository — and each other owner's own lease in its own, rendered as gh's files with a fixed
// expiry.
func staticCredential(_ context.Context, _ string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
	if err != nil {
		return ghconfig.Bundle{}, err
	}
	owner := strings.ToLower(repo.Owner())
	if owner == "" {
		owner = "acme"
	}
	bundle := ghconfig.Bundle{Default: owner, Dirs: map[string]ghconfig.Rendered{}}
	for _, name := range []string{"acme", "sjawhar", owner} {
		bundle.Dirs[name] = ghconfig.Render(staticOwnerToken(role, name), string(app), staticCredentialExpiry)
	}
	bundle.Dirs[owner] = ghconfig.Render(staticCredentialToken(role), string(app), staticCredentialExpiry)
	return bundle, nil
}

// staticControllerCredential is the runtime's ControllerCredential in every test that needs one:
// the bundle staticCredential renders for the controller, whose default is the owner it is asked
// for and acme, the first owner, when it is asked for none, as appauth.ControllerCredential
// answers.
func staticControllerCredential(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
	bundle, err := staticCredential(ctx, "", claim.RoleController, ghrepo.Repository{})
	if err != nil || defaultOwner == "" {
		return bundle, err
	}
	bundle.Default = strings.ToLower(defaultOwner)
	return bundle, nil
}

// fakeServerRuntime is a runtime built by New over a tmux that is never run: its PATH names a stub
// tmux so New resolves one, and run and readProc are replaced by a server that answers every
// launch command as a fresh private server would — no session, then one window, pane %1 with pid
// 4242 under the server's pid 1 — and a /proc in which that pane has exec'd its shell. It records
// every argv, so a test reads what a launch told tmux.
type fakeServerRuntime struct {
	*Runtime
	argvs [][]string
}

// newFakeServerRuntime is a runtime over a fake tmux whose roles' gh bundles come from credential,
// a bundle function that reads a role's App itself (appauth.CredentialOf); nil mints none.
func newFakeServerRuntime(t *testing.T, credential runtime.GitHubCredential, log *slog.Logger) *fakeServerRuntime {
	t.Helper()
	return newFakeServerRuntimeWith(t, credential, log, nil)
}

// newFakeServerRuntimeWith is newFakeServerRuntime over the Options change makes, when not nil.
func newFakeServerRuntimeWith(t *testing.T, credential runtime.GitHubCredential, log *slog.Logger, change func(*Options)) *fakeServerRuntime {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	opts := Options{
		Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		AdoptTimeout: time.Second, Conns: fake.NewConns(), Environ: []string{"PATH=" + bin},
		Executable: func() (string, error) { return "/opt/legion", nil }, GitHubCredential: appauth.CredentialOf(credential), ControllerCredential: staticControllerCredential,
		GH: fakeGH, ClaimRepository: acmeWidgets, Log: log,
	}
	if change != nil {
		change(&opts)
	}
	rt, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeServerRuntime{Runtime: rt}
	rt.run = func(_ context.Context, argv []string) (result, error) {
		f.argvs = append(f.argvs, argv)
		switch verb(argv) {
		case "has-session":
			return result{exitCode: 1, stderr: "no server running on /tmp/tmux/legion-omp"}, nil
		case "new-window":
			return result{stdout: "@1 %1 4242\n"}, nil
		}
		return result{}, nil
	}
	rt.readProc = func(path string) ([]byte, error) {
		switch path {
		case "/proc/4242/stat":
			return []byte("4242 (sh) " + statTail), nil
		case "/proc/1/stat":
			return []byte("1 (tmux: server) " + statTail), nil
		}
		return nil, os.ErrNotExist
	}
	return f
}

// acmeWidgets is the daemon's record of every test claim's repository: acme/widgets, as each
// test spec's is.
func acmeWidgets(context.Context, claim.Token) (ghrepo.Repository, error) {
	return ghrepo.MustParse("acme/widgets"), nil
}

// fakeGH is the real gh every fake server runtime is told, which a pane's LEGION_GH_PATH names.
const fakeGH = "/usr/bin/gh"

// spec is testSpec on acme/widgets, with the issue's workspace provisioned and a role prompt that
// exists, as a launch requires.
func (f *fakeServerRuntime) spec(t *testing.T, role claim.Role) runtime.SpawnSpec {
	t.Helper()
	prompt := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(prompt, []byte("You are the stand-in.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := testSpec()
	token, err := claim.NewToken(spec.Project, spec.Issue, role)
	if err != nil {
		t.Fatal(err)
	}
	spec.Claim, spec.Role = token, role
	spec.Prompt.RolePromptPaths = []string{prompt}
	spec.Repository, spec.DefaultBranch = ghrepo.MustParse("acme/widgets"), "main"
	located, err := workspace.Location(f.stateDir, spec.Repository, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(located.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return spec
}

// pairs are the -e pairs of the one new-window the fake server answered, NAME=value.
func (f *fakeServerRuntime) pairs(t *testing.T) []string {
	t.Helper()
	for _, argv := range f.argvs {
		if verb(argv) != "new-window" {
			continue
		}
		var pairs []string
		for i := 0; i+1 < len(argv); i++ {
			if argv[i] == "-e" {
				pairs = append(pairs, argv[i+1])
			}
		}
		return pairs
	}
	t.Fatal("no new-window reached the fake server")
	return nil
}

// readHostsToken is the github.com token the hosts.yml under dir holds.
func readHostsToken(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ghconfig.HostsFile))
	if err != nil {
		t.Fatalf("hosts.yml under %s: %v", dir, err)
	}
	token, err := ghconfig.TokenFromHosts(data)
	if err != nil {
		t.Fatalf("hosts.yml under %s: %v", dir, err)
	}
	return token
}

// ghDirEntries are the names under a claim's gh directory: the two files, and never a temporary
// file a replaced hosts.yml left behind.
func ghDirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

// logLines are the log's lines holding what.
func logLines(logs string, what string) []string {
	var lines []string
	for _, line := range strings.Split(logs, "\n") {
		if strings.Contains(line, what) {
			lines = append(lines, line)
		}
	}
	return lines
}

// A daemon with no GitHub Apps (Stage 2's, which configures no workflow) hands the runtime no
// credential function, and its panes still boot: New accepts the nil, a spawn writes no gh
// directory under the claim's secrets and tells the pane none of the six gh variables, logs no
// written credential, and the refresher — started by Observe for every runtime — does nothing.
func TestARuntimeWithoutACredentialFunctionSpawnsPanesWithNoGhFiles(t *testing.T) {
	var logs strings.Builder
	f := newFakeServerRuntime(t, nil, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	spec := f.spec(t, claim.RoleTester)

	loc, err := f.Spawn(context.Background(), spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if loc.Claim != spec.Claim || loc.Incarnation != "4242:1234567" {
		t.Fatalf("Spawn returned %+v", loc)
	}
	if _, err := os.Stat(runtime.GHConfigDir(f.stateDir, spec.Claim)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the launch made a gh directory with no credential to put in it (%v)", err)
	}
	for _, pair := range f.pairs(t) {
		for _, name := range []string{"GH_CONFIG_DIR=", "GH_TOKEN=", "GITHUB_TOKEN=", "GH_HOST=", "LEGION_GH_OWNERS_DIR=", "LEGION_GH_PATH="} {
			if strings.HasPrefix(pair, name) {
				t.Errorf("the pane was told %q with no credential function", pair)
			}
		}
	}
	if written := logLines(logs.String(), "github credential"); len(written) != 0 {
		t.Errorf("the runtime logged %q with no credential function", written)
	}
	// Spawn tracked the pane, so the refresher's walk reaches it and still writes nothing.
	f.refreshGitHubCredentials(context.Background())
	if _, err := os.Stat(runtime.GHConfigDir(f.stateDir, spec.Claim)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refresher made a gh directory with no credential to put in it (%v)", err)
	}
}

// A spawn writes the claim's gh bundle beside its other secret files, from the daemon's function
// for the pane's role and its repository's owner: a 0700 root `<state_dir>/secrets/<claim>-gh`
// holding one 0700 directory per owner — acme's with the role's App token for the pane's own
// owner, sjawhar's with sjawhar's own lease, each a 0600 hosts.yml and config.yml — and the
// default owner's name; the pane is told
// GH_CONFIG_DIR, acme's directory, with GH_TOKEN, GITHUB_TOKEN and GH_HOST emptied,
// LEGION_GH_OWNERS_DIR, the root, and LEGION_GH_PATH, the real gh, and no other tool path; the log
// line names the claim, role, App, expiry and owners. A mint that fails fails the launch before
// tmux is asked anything: a pane whose gh holds no token would start unable to reach GitHub.
func TestSpawnWritesTheClaimsGhBundleAndNamesItOnThePane(t *testing.T) {
	var logs strings.Builder
	var asked []string
	credential := func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		asked = append(asked, repo.String())
		return staticCredential(ctx, issue, role, repo)
	}
	f := newFakeServerRuntime(t, credential, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	spec := f.spec(t, claim.RoleTester)

	loc, err := f.Spawn(context.Background(), spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if loc.Claim != spec.Claim || loc.Incarnation != "4242:1234567" {
		t.Fatalf("Spawn returned %+v", loc)
	}
	if !slices.Equal(asked, []string{"acme/widgets"}) {
		t.Errorf("the launch asked the credential for %q, want its own repository, acme/widgets", asked)
	}
	root := runtime.GHConfigDir(f.stateDir, spec.Claim)
	if want := filepath.Join(f.stateDir, "secrets", string(spec.Claim)+"-gh"); root != want {
		t.Fatalf("the claim's gh root is %s, want %s", root, want)
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("gh root stat = %v, %v; want a 0700 directory", info, err)
	}
	if entries := ghDirEntries(t, root); !slices.Equal(entries, []string{"acme", ghconfig.PairsFile, "sjawhar"}) {
		t.Errorf("the gh root holds %v, want one directory per owner, the bundle's pairs file and nothing else", entries)
	}
	for owner, token := range map[string]string{"acme": staticCredentialToken(claim.RoleTester), "sjawhar": staticOwnerToken(claim.RoleTester, "sjawhar")} {
		dir := ghconfig.Dir(root, owner)
		for _, name := range []string{ghconfig.HostsFile, ghconfig.ConfigFile} {
			if info, err := os.Stat(filepath.Join(dir, name)); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%s's %s stat = %v, %v; want mode 0600", owner, name, info, err)
			}
		}
		if got := readHostsToken(t, dir); got != token {
			t.Errorf("%s's hosts.yml holds %q, want %q", owner, got, token)
		}
	}
	pairs := f.pairs(t)
	for _, want := range []string{"GH_CONFIG_DIR=" + filepath.Join(root, "acme"), "GH_TOKEN=", "GITHUB_TOKEN=", "GH_HOST=", "LEGION_GH_OWNERS_DIR=" + root, "LEGION_GH_PATH=" + fakeGH} {
		if !slices.Contains(pairs, want) {
			t.Errorf("the pane's pairs %q lack %q", pairs, want)
		}
	}
	for _, pair := range pairs {
		name, value, _ := strings.Cut(pair, "=")
		if strings.HasSuffix(name, "_PATH") && name != "LEGION_GH_PATH" {
			t.Errorf("the pane is told a tool path %q", pair)
		}
		if strings.Contains(value, staticCredentialToken(claim.RoleTester)) || strings.Contains(value, "_lease_") {
			t.Errorf("the pane's %s carries a token", name)
		}
	}
	written := logLines(logs.String(), "github credential written")
	if len(written) != 1 {
		t.Fatalf("the runtime logged %d written credentials %q, want one", len(written), written)
	}
	for _, want := range []string{"claim=" + string(spec.Claim), "role=" + string(claim.RoleTester), "app=" + string(appauth.Review), "expiresAt=2026-10-08T13:00:00", "dirs=\"[acme sjawhar]\""} {
		if !strings.Contains(written[0], want) {
			t.Errorf("the runtime logged %q, want %q in it", written[0], want)
		}
	}

	// A mint that fails fails the launch, naming the claim, and nothing reaches tmux.
	refused := newFakeServerRuntime(t, func(context.Context, string, claim.Role, ghrepo.Repository) (ghconfig.Bundle, error) {
		return ghconfig.Bundle{}, errors.New("no installation token: GitHub is down")
	}, nil)
	spec = refused.spec(t, claim.RoleImplementer)
	_, err = refused.Spawn(context.Background(), spec)
	if want := "spawn " + string(spec.Claim) + ": write the github credential: no installation token: GitHub is down"; err == nil || err.Error() != want {
		t.Fatalf("Spawn with a failing mint = %v, want %q", err, want)
	}
	if len(refused.argvs) != 0 {
		t.Errorf("the refused launch ran tmux: %q", refused.argvs)
	}
	if _, err := os.Stat(runtime.GHConfigDir(refused.stateDir, spec.Claim)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused launch left a gh directory (%v)", err)
	}
}

// New refuses a credential function without the real gh the panes' `legion gh` runs: an absolute
// path, which the daemon resolves at boot.
func TestNewRefusesACredentialFunctionWithoutTheRealGh(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, gh := range []string{"", "gh"} {
		_, err := New(Options{
			Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
			EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
			AdoptTimeout: time.Second, Conns: fake.NewConns(), Environ: []string{"PATH=" + bin},
			Executable: func() (string, error) { return "/opt/legion", nil }, GitHubCredential: appauth.CredentialOf(staticCredential), GH: gh, ClaimRepository: acmeWidgets,
		})
		if err == nil || !strings.Contains(err.Error(), "real gh") {
			t.Errorf("New with GH %q = %v, want a refusal naming the real gh", gh, err)
		}
	}
}

// The refresher brings every tracked pane's gh bundle to the current render of the credential of
// the role the pane works as (paneRole: the role it was launched as, here, where the runtime has no
// ActsAs), for the pane's own repository, the one its launch recorded (none for the controller), and
// touches nothing else: a stale owner's hosts.yml is replaced whole, by rename, and logged with the
// claim, role, App, expiry and the owners it rewrote; an owner already at the render is not
// rewritten; a root that is gone is made again, including the controller's, whose render is the
// review App's (appauth.AppRoleFor); a pane whose role it cannot know, a token that names no claim,
// is skipped. A mint that fails is
// logged and leaves the pane's last tokens in place until the next tick, and so does a render whose
// default is not the owner of the pane's own repository.
func TestTheRefresherRewritesOnlyTheOwnersWhoseHostsAreStale(t *testing.T) {
	ctx := context.Background()
	var logs strings.Builder
	r := &Runtime{
		stateDir:             t.TempDir(),
		gitHubCredential:     appauth.CredentialOf(staticCredential),
		controllerCredential: staticControllerCredential,
		log:                  slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		tracked:              map[string]*trackedProcess{},
		writeBundle:          ghconfig.WriteBundle,
	}
	token := func(issue string, role claim.Role) claim.Token {
		t.Helper()
		token, err := claim.NewToken("omp", issue, role)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	stale, current, gone := token("LEGION-43", claim.RoleTester), token("LEGION-44", claim.RoleImplementer), token("LEGION-45", claim.RoleReviewer)
	controller, nameless := claim.ControllerToken("omp"), claim.Token("not-a-claim")
	repos := map[claim.Token]ghrepo.Repository{
		stale: ghrepo.MustParse("acme/widgets"), current: ghrepo.MustParse("sjawhar/widgets"),
		gone: ghrepo.MustParse("sjawhar/widgets"), controller: {}, nameless: ghrepo.MustParse("acme/widgets"),
	}
	launched := map[claim.Token]claim.Role{stale: claim.RoleTester, current: claim.RoleImplementer, gone: claim.RoleReviewer, controller: claim.RoleController}
	for i, token := range []claim.Token{stale, current, gone, controller, nameless} {
		r.track(runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:" + string(rune('1'+i)),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%" + string(rune('1'+i))},
		}, "LEGION-45", repos[token], "acme", launched[token])
	}
	root := func(token claim.Token) string { return runtime.GHConfigDir(r.stateDir, token) }
	staleBundle, _ := staticCredential(ctx, "", claim.RoleTester, ghrepo.MustParse("acme/widgets"))
	staleBundle.Dirs["sjawhar"] = ghconfig.Render("ghs_stale_lease", string(appauth.Review), staticCredentialExpiry)
	if _, err := ghconfig.WriteBundle(root(stale), staleBundle); err != nil {
		t.Fatal(err)
	}
	currentBundle, _ := staticCredential(ctx, "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/widgets"))
	if _, err := ghconfig.WriteBundle(root(current), currentBundle); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	for _, owner := range []string{"acme", "sjawhar"} {
		if err := os.Chtimes(filepath.Join(root(current), owner, ghconfig.HostsFile), past, past); err != nil {
			t.Fatal(err)
		}
	}
	r.refreshGitHubCredentials(ctx)

	if got := readHostsToken(t, ghconfig.Dir(root(stale), "sjawhar")); got != staticOwnerToken(claim.RoleTester, "sjawhar") {
		t.Errorf("the stale owner's hosts.yml holds %q, want %q", got, staticOwnerToken(claim.RoleTester, "sjawhar"))
	}
	if info, err := os.Stat(filepath.Join(root(stale), "sjawhar", ghconfig.HostsFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the replaced hosts.yml stat = %v, %v; want mode 0600", info, err)
	}
	for _, owner := range []string{"acme", "sjawhar"} {
		if info, err := os.Stat(filepath.Join(root(current), owner, ghconfig.HostsFile)); err != nil || !info.ModTime().Equal(past) {
			t.Errorf("the current pane's %s hosts.yml was rewritten (mtime %v, %v), want it left as it was", owner, info.ModTime(), err)
		}
	}
	if got := readHostsToken(t, ghconfig.Dir(root(gone), "sjawhar")); got != staticCredentialToken(claim.RoleReviewer) {
		t.Errorf("the recreated root's sjawhar hosts.yml holds %q, want %q", got, staticCredentialToken(claim.RoleReviewer))
	}
	if info, err := os.Stat(root(gone)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the recreated root stat = %v, %v; want mode 0700", info, err)
	}
	if got := readHostsToken(t, ghconfig.Dir(root(controller), "acme")); got != staticCredentialToken(claim.RoleController) {
		t.Errorf("the controller's acme hosts.yml holds %q, want the review App's %q", got, staticCredentialToken(claim.RoleController))
	}
	if _, err := os.Stat(root(nameless)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refresher made a gh directory for %s (%v)", nameless, err)
	}
	for _, token := range []claim.Token{stale, current, gone, controller} {
		if entries := ghDirEntries(t, root(token)); !slices.Equal(entries, []string{"acme", ghconfig.PairsFile, "sjawhar"}) {
			t.Errorf("%s's gh root holds %v, want the two owners' directories and the bundle's pairs file alone", token, entries)
		}
	}
	refreshed := logLines(logs.String(), "github credential refreshed")
	if len(refreshed) != 3 {
		t.Fatalf("the runtime logged %d refreshed credentials %q, want the controller, the stale and the recreated panes'", len(refreshed), refreshed)
	}
	if !strings.Contains(refreshed[0], "claim="+string(controller)) {
		t.Errorf("the runtime logged %q, want the controller's claim in it", refreshed[0])
	}
	for _, want := range []string{"claim=" + string(stale), "role=" + string(claim.RoleTester), "app=" + string(appauth.Review), "expiresAt=2026-10-08T13:00:00", "dirs=[sjawhar]"} {
		if !strings.Contains(refreshed[1], want) {
			t.Errorf("the runtime logged %q, want %q in it", refreshed[1], want)
		}
	}
	if !strings.Contains(refreshed[2], "claim="+string(gone)) {
		t.Errorf("the runtime logged %q, want the recreated pane's claim in it", refreshed[2])
	}
	if failed := logLines(logs.String(), "refresh failed"); len(failed) != 0 {
		t.Errorf("the runtime logged failures %q, want none", failed)
	}

	// A mint that fails leaves the pane's last tokens, logged; a render naming another default than
	// the owner of the pane's own repository is refused the same way; their siblings are still refreshed, each only
	// for the owner that turned.
	logs.Reset()
	r.gitHubCredential = appauth.CredentialOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		switch role {
		case claim.RoleTester:
			return ghconfig.Bundle{}, errors.New("no installation token: GitHub is down")
		case claim.RoleReviewer:
			return staticCredential(ctx, issue, role, ghrepo.MustParse("acme/widgets"))
		}
		bundle, err := staticCredential(ctx, issue, role, repo)
		if err != nil {
			return bundle, err
		}
		bundle.Dirs["acme"] = ghconfig.Render("ghs_acme_second", string(legionApp(role)), staticCredentialExpiry)
		return bundle, nil
	})
	r.controllerCredential = func(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
		bundle, err := staticControllerCredential(ctx, defaultOwner)
		if err != nil {
			return bundle, err
		}
		bundle.Dirs["acme"] = ghconfig.Render("ghs_acme_second", string(legionApp(claim.RoleController)), staticCredentialExpiry)
		return bundle, nil
	}
	r.refreshGitHubCredentials(ctx)
	if got := readHostsToken(t, ghconfig.Dir(root(stale), "sjawhar")); got != staticOwnerToken(claim.RoleTester, "sjawhar") {
		t.Errorf("after a failed mint the pane's hosts.yml holds %q, want its last token %q", got, staticOwnerToken(claim.RoleTester, "sjawhar"))
	}
	for owner, want := range map[string]string{"sjawhar": staticCredentialToken(claim.RoleReviewer), "acme": staticOwnerToken(claim.RoleReviewer, "acme")} {
		if got := readHostsToken(t, ghconfig.Dir(root(gone), owner)); got != want {
			t.Errorf("after a render naming another default the reviewer's %s hosts.yml holds %q, want its last token %q", owner, got, want)
		}
	}
	for _, token := range []claim.Token{current, controller} {
		if got := readHostsToken(t, ghconfig.Dir(root(token), "acme")); got != "ghs_acme_second" {
			t.Errorf("%s's acme hosts.yml holds %q, want the re-minted ghs_acme_second", token, got)
		}
	}
	if info, err := os.Stat(filepath.Join(root(current), "sjawhar", ghconfig.HostsFile)); err != nil || !info.ModTime().Equal(past) {
		t.Errorf("the current pane's sjawhar hosts.yml was rewritten (mtime %v, %v), want only acme's", info.ModTime(), err)
	}
	failed := strings.Join(logLines(logs.String(), "github credential refresh failed"), "\n")
	if n := strings.Count(failed, "refresh failed"); n != 2 {
		t.Fatalf("the runtime logged %d failed refreshes %q, want the tester's and the reviewer's", n, failed)
	}
	for _, want := range []string{
		"claim=" + string(gone), "default owner acme is not the pane's own owner sjawhar",
		"claim=" + string(stale), "role=" + string(claim.RoleTester), "GitHub is down",
	} {
		if !strings.Contains(failed, want) {
			t.Errorf("the runtime logged %q, want %q in it", failed, want)
		}
	}
	for _, line := range logLines(logs.String(), "github credential refreshed") {
		if !strings.Contains(line, "dirs=[acme]") {
			t.Errorf("the runtime logged %q, want acme alone rewritten", line)
		}
	}
}

// The repository of a pane the runtime adopted after a restart is the daemon's own record
// (Options.ClaimRepository), never anything under the pane's gh directory, which the pane's user
// can write: a bundle root whose default and files were rewritten to name another owner is
// brought back to the recorded repository's own token and the other owner's own lease. An
// adopted controller's bundle is every owner read-only, its default the first owner, and asks the
// record nothing. A record that cannot name the repository is logged and nothing is written.
func TestAnAdoptedPanesRepositoryIsTheDaemonsRecordNotItsGhDirectory(t *testing.T) {
	ctx := context.Background()
	var logs strings.Builder
	var asked []claim.Token
	tester, err := claim.NewToken("omp", "LEGION-43", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	planner, err := claim.NewToken("omp", "LEGION-46", claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	controller := claim.ControllerToken("omp")
	r := &Runtime{
		stateDir:             t.TempDir(),
		gitHubCredential:     appauth.CredentialOf(staticCredential),
		controllerCredential: staticControllerCredential,
		claimRepository: func(_ context.Context, token claim.Token) (ghrepo.Repository, error) {
			asked = append(asked, token)
			if token == planner {
				return ghrepo.Repository{}, errors.New("no record of LEGION-46")
			}
			return ghrepo.MustParse("acme/widgets"), nil
		},
		// Each pane here was adopted, so its role is the daemon's record of its claim, which for
		// these claims is the role their token names.
		claimRole: func(_ context.Context, token claim.Token) (claim.Role, error) {
			_, agent, _ := token.Cut()
			return claim.Role(agent), nil
		},
		log:         slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		tracked:     map[string]*trackedProcess{},
		writeBundle: ghconfig.WriteBundle,
	}
	for i, token := range []claim.Token{tester, planner, controller} {
		r.track(runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:" + string(rune('1'+i)),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%" + string(rune('1'+i))},
		}, "", ghrepo.Repository{}, "", "")
	}
	root := func(token claim.Token) string { return runtime.GHConfigDir(r.stateDir, token) }
	// The pane's user rewrote its bundle to name sjawhar its default, with sjawhar's directory
	// holding a write token: the bundle such a default would mint.
	tampered, _ := staticCredential(ctx, "", claim.RoleTester, ghrepo.MustParse("sjawhar/widgets"))
	if _, err := ghconfig.WriteBundle(root(tester), tampered); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root(tester), ".default"), []byte("sjawhar"), 0o600); err != nil {
		t.Fatal(err)
	}

	r.refreshGitHubCredentials(ctx)

	for owner, want := range map[string]string{"acme": staticCredentialToken(claim.RoleTester), "sjawhar": staticOwnerToken(claim.RoleTester, "sjawhar")} {
		if got := readHostsToken(t, ghconfig.Dir(root(tester), owner)); got != want {
			t.Errorf("the adopted tester's %s hosts.yml holds %q, want %q", owner, got, want)
		}
	}
	if entries := ghDirEntries(t, root(tester)); !slices.Equal(entries, []string{"acme", ghconfig.PairsFile, "sjawhar"}) {
		t.Errorf("the adopted tester's gh root holds %v, want the two owners' directories and the bundle's pairs file alone", entries)
	}
	for owner, want := range map[string]string{"acme": staticCredentialToken(claim.RoleController), "sjawhar": staticOwnerToken(claim.RoleController, "sjawhar")} {
		if got := readHostsToken(t, ghconfig.Dir(root(controller), owner)); got != want {
			t.Errorf("the adopted controller's %s hosts.yml holds %q, want %q", owner, got, want)
		}
	}
	if _, err := os.Stat(root(planner)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refresher wrote a gh directory for %s, whose repository the record could not name (%v)", planner, err)
	}
	if !slices.Equal(asked, []claim.Token{tester, planner}) {
		t.Errorf("the refresher asked the record for %v, want the adopted tree panes' %v", asked, []claim.Token{tester, planner})
	}
	failed := logLines(logs.String(), "github credential refresh failed")
	if len(failed) != 1 || !strings.Contains(failed[0], "claim="+string(planner)) || !strings.Contains(failed[0], "no record of LEGION-46") {
		t.Errorf("the runtime logged failures %q, want the planner's alone, naming the record's error", failed)
	}
}

// The controller pane's refresh asks for its bundle by the default owner its launch recorded
// (Options.ControllerCredential), so a project that gains an owner sorting before that one keeps
// the pane's GH_CONFIG_DIR the bundle's default: the controller works no repository, and a bundle
// asked for by repository takes its default from the first owner the project serves, which after
// such a change is another owner than the one the pane was launched with.
func TestAControllerPaneIsRefreshedForTheOwnerItsLaunchRecorded(t *testing.T) {
	ctx := context.Background()
	var logs strings.Builder
	var asked []string
	app := string(appOf(t, claim.RoleController))
	// The project served sjawhar alone when the pane was launched, and has since gained acme,
	// which sorts before it.
	r := &Runtime{
		stateDir: t.TempDir(),
		gitHubCredential: appauth.CredentialOf(func(context.Context, string, claim.Role, ghrepo.Repository) (ghconfig.Bundle, error) {
			return ghconfig.Bundle{}, errors.New("the controller's bundle is not asked for by repository")
		}),
		controllerCredential: func(_ context.Context, defaultOwner string) (ghconfig.Bundle, error) {
			asked = append(asked, defaultOwner)
			if defaultOwner == "" {
				defaultOwner = "acme"
			}
			return ghconfig.Bundle{Default: defaultOwner, Dirs: map[string]ghconfig.Rendered{
				"acme":    ghconfig.Render("read-acme", app, staticCredentialExpiry),
				"sjawhar": ghconfig.Render("read-sjawhar", app, staticCredentialExpiry),
			}}, nil
		},
		log:         slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		tracked:     map[string]*trackedProcess{},
		writeBundle: ghconfig.WriteBundle,
	}
	controller := claim.ControllerToken("omp")
	r.track(runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: controller, Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
	}, "", ghrepo.Repository{}, "sjawhar", claim.RoleController)
	root := runtime.GHConfigDir(r.stateDir, controller)
	if _, err := ghconfig.WriteBundle(root, ghconfig.Bundle{Default: "sjawhar", Dirs: map[string]ghconfig.Rendered{
		"sjawhar": ghconfig.Render("read-sjawhar-first-lease", app, staticCredentialExpiry),
	}}); err != nil {
		t.Fatal(err)
	}

	r.refreshGitHubCredentials(ctx)

	if !slices.Equal(asked, []string{"sjawhar"}) {
		t.Errorf("the refresher asked the controller's credential for %q, want the owner its launch recorded, sjawhar", asked)
	}
	for owner, want := range map[string]string{"acme": "read-acme", "sjawhar": "read-sjawhar"} {
		if got := readHostsToken(t, ghconfig.Dir(root, owner)); got != want {
			t.Errorf("the controller's %s hosts.yml holds %q, want %q", owner, got, want)
		}
	}
	if failed := logLines(logs.String(), "github credential refresh failed"); len(failed) != 0 {
		t.Errorf("the runtime logged failures %q, want the controller refreshed rather than refused", failed)
	}
}

// leaseTokens leases "write-<owner>" for a write mint and "read-<owner>" for a read-only one, so a
// test reads which mint each owner's directory holds.
type leaseTokens struct{}

func (leaseTokens) Token(_ context.Context, _ appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: "write-" + owner, ExpiresAt: staticCredentialExpiry}, nil
}

func (leaseTokens) ReadToken(_ context.Context, _ appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: "read-" + owner, ExpiresAt: staticCredentialExpiry}, nil
}

// leaseTokens also answers the owners each App is installed on, which a bundle reads at every
// build (appauth.OwnerInstallations): the two accounts the pane's served repositories are on,
// which is the ordinary deployment.
func (leaseTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"acme", "sjawhar"}, nil
}

// servesOneOf is the `served` predicate the daemon hands a gh bundle builder
// (appauth.GitHubCredential; internal/daemon's servesRepository): whether GitHub answered both role
// Apps installed on a repository, which here is whether it is one of repos, compared as GitHub
// compares names, regardless of case.
func servesOneOf(repos ...ghrepo.Repository) func(ghrepo.Repository) bool {
	return func(repo ghrepo.Repository) bool {
		return slices.ContainsFunc(repos, func(served ghrepo.Repository) bool { return strings.EqualFold(served.String(), repo.String()) })
	}
}

// A pane whose claim the daemon records no repository for is rendered for that same absent
// repository, at its launch and at every refresh, and never for its default owner: a tree pane
// launched on no repository, and one the runtime adopted whose record answers the zero
// Repository (ClaimRepository), are both of them that pane. What its directories hold is what
// every role's bundle holds — the lease of the owner each one is named for, at the role's own
// permissions — since what a role may do is its App's installation and not what its claim
// records (appauth.GitHubCredential, INFRA-2543 R2). Neither pane is logged as a failure.
func TestAPaneWithNoRepositoryIsRenderedForThatSameAbsentRepository(t *testing.T) {
	ctx := context.Background()
	var logs strings.Builder
	bundle := appauth.GitHubCredential(leaseTokens{},
		servesOneOf(ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("acme/widgets")),
		ghrepo.Renames{}, nil, nil, appauth.RoleApps{}, slog.Default())
	var mu sync.Mutex
	var asked []string
	credential := func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		mu.Lock()
		asked = append(asked, repo.String())
		mu.Unlock()
		return bundle.Bundle(ctx, issue, role, repo)
	}
	f := newFakeServerRuntime(t, credential, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	spec := f.spec(t, claim.RoleImplementer)
	spec.Repository, spec.DefaultBranch = ghrepo.Repository{}, ""
	if _, err := f.Spawn(ctx, spec); err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	adopted, err := claim.NewToken(spec.Project, "LEGION-47", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	f.claimRepository = func(_ context.Context, token claim.Token) (ghrepo.Repository, error) {
		if token != adopted {
			t.Errorf("the refresher asked the record for %s, which the runtime launched itself", token)
		}
		return ghrepo.Repository{}, nil
	}
	f.claimRole = func(context.Context, claim.Token) (claim.Role, error) { return claim.RoleTester, nil }
	f.track(runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: adopted, Incarnation: "4242:7",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%7"},
	}, "", ghrepo.Repository{}, "", "")
	ownLeases := func(when string, tokens ...claim.Token) {
		t.Helper()
		for _, token := range tokens {
			root := runtime.GHConfigDir(f.stateDir, token)
			for _, owner := range []string{"acme", "sjawhar"} {
				if got := readHostsToken(t, ghconfig.Dir(root, owner)); got != "write-"+owner {
					t.Errorf("%s, %s's %s hosts.yml holds %q, want that owner's own lease write-%s", when, token, owner, got, owner)
				}
			}
		}
	}
	ownLeases("after the launch", spec.Claim)

	f.refreshGitHubCredentials(ctx)

	ownLeases("after a refresh", spec.Claim, adopted)
	var absent ghrepo.Repository
	mu.Lock()
	for _, repo := range asked {
		if repo != absent.String() {
			t.Errorf("a bundle was asked for the repository %q, want the absent repository every one of these panes records", repo)
		}
	}
	mu.Unlock()
	if failed := logLines(logs.String(), "github credential refresh failed"); len(failed) != 0 {
		t.Errorf("the runtime logged failures %q, want none", failed)
	}
}

// Key a's claim `…-implementer` took the role tester for its tester step, and its pane was
// launched as the tester. The refresh of that pane writes the review App's bundle, the tester's:
// the role the pane was launched as, and for a pane this runtime adopted, the daemon's record of
// the claim's role, never the token's name.
func TestATmuxPaneOfAReroledClaimFollowsItsRole(t *testing.T) {
	ctx := context.Background()
	keyed, err := claim.NewToken("omp", "LEGION-48", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	adopted, err := claim.NewToken("omp", "LEGION-49", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	r := &Runtime{
		stateDir:             t.TempDir(),
		gitHubCredential:     appauth.CredentialOf(staticCredential),
		controllerCredential: staticControllerCredential,
		claimRepository:      acmeWidgets,
		claimRole:            func(context.Context, claim.Token) (claim.Role, error) { return claim.RoleTester, nil },
		log:                  slog.New(slog.NewTextHandler(io.Discard, nil)),
		tracked:              map[string]*trackedProcess{},
		writeBundle:          ghconfig.WriteBundle,
	}
	r.track(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: keyed, Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}, "LEGION-48", ghrepo.MustParse("acme/widgets"), "acme", claim.RoleTester)
	r.track(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: adopted, Incarnation: "4242:2",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%2"}}, "", ghrepo.Repository{}, "", "")

	r.refreshGitHubCredentials(ctx)

	for _, token := range []claim.Token{keyed, adopted} {
		if got := readHostsToken(t, ghconfig.Dir(runtime.GHConfigDir(r.stateDir, token), "acme")); got != staticCredentialToken(claim.RoleTester) {
			t.Errorf("%s's pane holds %q, want the tester's App's %q", token, got, staticCredentialToken(claim.RoleTester))
		}
	}
}

// appLeaseTokens is leaseTokens whose write lease names the App that minted it,
// "ghs_<app>_<owner>", so a test reads which App each pane's files hold.
type appLeaseTokens struct{ leaseTokens }

func (appLeaseTokens) Token(_ context.Context, app appauth.AppRole, owner string) (appauth.Lease, error) {
	return appauth.Lease{Token: "ghs_" + string(app) + "_" + owner, ExpiresAt: staticCredentialExpiry}, nil
}

// planOf43 is the plan in force of LEGION-43 alone: coder, of the type implementation, and prober,
// of the type testing. Every other issue's plan defines no role.
func planOf43(_ context.Context, issue string, role claim.Role) (appauth.Planned, error) {
	if issue != "LEGION-43" {
		return appauth.Planned{}, nil
	}
	return map[claim.Role]appauth.Planned{
		"coder":  {Defines: true, Type: plan.TypeImplementation},
		"prober": {Defines: true, Type: plan.TypeTesting},
	}[role], nil
}

// A pane of a role of its issue's plan is refreshed with the gh files of the App of that role's
// type, read on the pane's own issue: coder of LEGION-43 (implementation) holds the implement
// App's lease, and prober (testing) the review App's. The coder's pane is one this runtime
// launched, which recorded its issue; the prober's is one it adopted after a restart, whose
// launch it never saw, so its issue is the one its claim's token names.
func TestAPaneOfARoleOfAPlanHoldsTheAppOfItsType(t *testing.T) {
	ctx := context.Background()
	var logs strings.Builder
	widgets := ghrepo.MustParse("acme/widgets")
	coder, err := claim.AgentToken("omp", "LEGION-43", "coder")
	if err != nil {
		t.Fatal(err)
	}
	prober, err := claim.AgentToken("omp", "LEGION-43", "prober")
	if err != nil {
		t.Fatal(err)
	}
	apps := appauth.RoleApps{Plan: planOf43}
	r := &Runtime{
		stateDir:             t.TempDir(),
		gitHubCredential:     appauth.GitHubCredential(appLeaseTokens{}, servesOneOf(widgets), ghrepo.Renames{}, nil, nil, apps, slog.Default()),
		roleApps:             apps,
		controllerCredential: staticControllerCredential,
		claimRepository:      acmeWidgets,
		claimRole:            func(context.Context, claim.Token) (claim.Role, error) { return "prober", nil },
		log:                  slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		tracked:              map[string]*trackedProcess{},
		writeBundle:          ghconfig.WriteBundle,
	}
	r.track(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: coder, Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}, "LEGION-43", widgets, "acme", "coder")
	r.track(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: prober, Incarnation: "4242:2",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%2"}}, "", ghrepo.Repository{}, "", "")

	r.refreshGitHubCredentials(ctx)

	if failed := logLines(logs.String(), "github credential refresh failed"); len(failed) != 0 {
		t.Errorf("the runtime logged failures %q, want both panes refreshed", failed)
	}
	for token, want := range map[claim.Token]string{coder: "ghs_implement_acme", prober: "ghs_review_acme"} {
		if got := readHostsToken(t, ghconfig.Dir(runtime.GHConfigDir(r.stateDir, token), "acme")); got != want {
			t.Errorf("%s's pane holds %q, want %q", token, got, want)
		}
	}
}

// A role of the deployment acts as one App on every issue whose plan does not define its name, so
// one walk of the panes builds its bundle once for the repository however many issues' panes run
// it (Options.RoleApps, appauth.NewBundles), while a role of a plan is built once for each App it
// acts as, since each issue's plan decides its App: coder of LEGION-43 (implementation) and coder
// of LEGION-45 (review) are two builds.
func TestAWalkBuildsARoleOfTheDeploymentOnceForEveryIssue(t *testing.T) {
	ctx := context.Background()
	widgets := ghrepo.MustParse("acme/widgets")
	plans := func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		if issue == "LEGION-45" && role == "coder" {
			return appauth.Planned{Defines: true, Type: plan.TypeReview}, nil
		}
		return planOf43(ctx, issue, role)
	}
	apps := appauth.RoleApps{Deployed: appauth.DeploymentApps{"checker": appauth.Implement}, Plan: plans}
	credential := appauth.GitHubCredential(appLeaseTokens{}, servesOneOf(widgets), ghrepo.Renames{}, nil, nil, apps, slog.Default())
	var built []string
	counting := func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		built = append(built, issue+"/"+string(role))
		return credential.Bundle(ctx, issue, role, repo)
	}
	f := newFakeServerRuntimeWith(t, counting, slog.New(slog.NewTextHandler(io.Discard, nil)), func(o *Options) { o.RoleApps = apps })
	for i, pane := range []struct {
		issue string
		role  claim.Role
	}{{"LEGION-43", "checker"}, {"LEGION-45", "checker"}, {"LEGION-43", "coder"}, {"LEGION-45", "coder"}} {
		token, err := claim.AgentToken("omp", pane.issue, claim.Agent(pane.role))
		if err != nil {
			t.Fatal(err)
		}
		f.track(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:" + string(rune('1'+i)),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%" + string(rune('1'+i))}}, pane.issue, widgets, "acme", pane.role)
	}

	f.refreshGitHubCredentials(ctx)

	builds := map[claim.Role][]string{}
	for _, b := range built {
		issue, role, _ := strings.Cut(b, "/")
		builds[claim.Role(role)] = append(builds[claim.Role(role)], issue)
	}
	slices.Sort(builds["coder"])
	if len(builds["checker"]) != 1 || !slices.Equal(builds["coder"], []string{"LEGION-43", "LEGION-45"}) {
		t.Errorf("the walk built %v, want the checker once for both issues and the coder once for each", built)
	}
}

// pairTokens is leaseTokens with the App installed on both accounts of the pair sjawhar/legion ->
// cybermonklabs/legion: cybermonklabs, which holds the repository the pair moved, and sjawhar,
// which holds every other repository of that account.
type pairTokens struct{ leaseTokens }

func (pairTokens) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"cybermonklabs", "sjawhar"}, nil
}

// A pane whose issue is recorded on a configured pair's `from` keeps refreshing: its bundle's
// default is the directory its repository routes to (ghconfig.RouteDir), cybermonklabs, where
// the repository GitHub serves for that name is, and the refresher holds the render to that same
// rule. Held to the recorded owner instead, every refresh of the pane would be refused and its
// tokens would expire within the hour.
func TestAPaneRecordedOnAPairsFromKeepsRefreshing(t *testing.T) {
	ctx := context.Background()
	var logs strings.Builder
	pair := ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))
	credential := appauth.GitHubCredential(pairTokens{},
		servesOneOf(ghrepo.MustParse("cybermonklabs/legion"), ghrepo.MustParse("sjawhar/ygo")),
		pair, nil, nil, appauth.RoleApps{}, slog.Default())
	f := newFakeServerRuntimeWith(t, nil, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		func(o *Options) { o.GitHubCredential = credential })
	token, err := claim.NewToken("omp", "LEGION-48", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	f.claimRepository = func(context.Context, claim.Token) (ghrepo.Repository, error) {
		return ghrepo.MustParse("sjawhar/legion"), nil
	}
	f.track(runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:8",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%8"},
	}, "", ghrepo.Repository{}, "", claim.RoleImplementer)

	f.refreshGitHubCredentials(ctx)

	if failed := logLines(logs.String(), "github credential refresh failed"); len(failed) != 0 {
		t.Fatalf("the runtime logged failures %q, want the pane refreshed", failed)
	}
	root := runtime.GHConfigDir(f.stateDir, token)
	for _, owner := range []string{"cybermonklabs", "sjawhar"} {
		if got := readHostsToken(t, ghconfig.Dir(root, owner)); got != "write-"+owner {
			t.Errorf("the pane's %s hosts.yml holds %q, want that owner's own lease write-%s", owner, got, owner)
		}
	}
	if pairs, err := ghconfig.ReadPairs(root); err != nil || len(pairs) != 1 {
		t.Errorf("the pane's bundle routes by %v (%v), want the one configured pair", pairs, err)
	}
}

// One walk of the tracked panes builds one gh bundle per App role and repository
// (appauth.Bundles): a bundle of Legion's roles is that pair and no more (a role that is none of
// Legion's is held under its own name too), and each build opens with a live read
// of every page of its App's installations under a fresh JWT (appauth.GitHubCredential), so
// the panes of one issue running as one App cost the tick one read rather than one apiece. The
// memo is the walk's own: the next walk builds afresh, which is what a bundle's directories
// must rest on (INFRA-2543 R2). A build that fails is kept by nothing, so the walk's next pane
// of that App asks again and its failure names its own claim.
func TestAWalkBuildsOneBundlePerAppRoleAndRepository(t *testing.T) {
	ctx := context.Background()
	var logs strings.Builder
	type built struct {
		app  appauth.AppRole
		repo string
	}
	var mu sync.Mutex
	builds := map[built]int{}
	var fail atomic.Bool
	r := &Runtime{
		stateDir:             t.TempDir(),
		controllerCredential: staticControllerCredential,
		log:                  slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		tracked:              map[string]*trackedProcess{},
		writeBundle:          ghconfig.WriteBundle,
	}
	r.gitHubCredential = appauth.CredentialOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
		if err != nil {
			return ghconfig.Bundle{}, err
		}
		mu.Lock()
		builds[built{app, strings.ToLower(repo.String())}]++
		mu.Unlock()
		if fail.Load() && app == appauth.Implement {
			return ghconfig.Bundle{}, errors.New("no installation token: GitHub is down")
		}
		return staticCredential(ctx, issue, role, repo)
	})
	token := func(issue string, role claim.Role) claim.Token {
		t.Helper()
		token, err := claim.NewToken("omp", issue, role)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	widgets, tools := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("sjawhar/widgets")
	panes := []struct {
		issue string
		role  claim.Role
		repo  ghrepo.Repository
	}{
		{"LEGION-43", claim.RoleTester, widgets},
		{"LEGION-43", claim.RoleReviewer, widgets},
		{"LEGION-43", claim.RoleImplementer, widgets},
		{"LEGION-43", claim.RoleMerger, widgets},
		{"LEGION-44", claim.RoleTester, tools},
	}
	for i, pane := range panes {
		r.track(runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: token(pane.issue, pane.role), Incarnation: "4242:" + string(rune('1'+i)),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%" + string(rune('1'+i))},
		}, pane.issue, pane.repo, strings.ToLower(pane.repo.Owner()), pane.role)
	}

	walk := func() map[built]int {
		t.Helper()
		mu.Lock()
		builds = map[built]int{}
		mu.Unlock()
		r.refreshGitHubCredentials(ctx)
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(builds)
	}
	want := map[built]int{
		{appauth.Review, "acme/widgets"}:    1,
		{appauth.Implement, "acme/widgets"}: 1,
		{appauth.Review, "sjawhar/widgets"}: 1,
	}
	if got := walk(); !maps.Equal(got, want) {
		t.Fatalf("the walk built %v, want one bundle per App role and repository: %v", got, want)
	}
	if got := walk(); !maps.Equal(got, want) {
		t.Fatalf("the next walk built %v, want it to read GitHub afresh: %v", got, want)
	}

	fail.Store(true)
	if got := walk()[built{appauth.Implement, "acme/widgets"}]; got != 2 {
		t.Fatalf("the walk asked the failing App %d times, want once for each of its two panes", got)
	}
	for _, pane := range []claim.Role{claim.RoleImplementer, claim.RoleMerger} {
		if claim := string(token("LEGION-43", pane)); !strings.Contains(logs.String(), "claim="+claim) {
			t.Errorf("the runtime logged %q, want the failure of %s named", logs.String(), claim)
		}
	}
}

// A pane whose role names no App on its claim's issue — the checker, which the deployment no
// longer defines and no plan defines — is passed over by the refresher without a word, and its gh
// files keep what they hold until it expires: the pane launched as the checker keeps the lease its
// launch wrote, and a pane the runtime adopted, whose role is the daemon's record of its claim's
// (Options.ClaimRole), gets no gh directory. In the same tick the tester's pane is refreshed, its
// root made again. The walk's read of a pane's App (appauth.RoleApps.Of, here over a deployment
// and plans that define no role) refuses such a role (appauth.ErrRoleNotDefined) before it asks
// GitHub for anything. The fault: the refusal logged for each such pane at every tick for the
// pane's life.
func TestTheRefresherPassesOverAPaneWhoseRoleNamesNoApp(t *testing.T) {
	ctx := context.Background()
	const checker claim.Role = "checker"
	var logs strings.Builder
	repo := ghrepo.MustParse("sjawhar/widgets")
	r := &Runtime{
		stateDir:             t.TempDir(),
		gitHubCredential:     appauth.CredentialOf(staticCredential),
		controllerCredential: staticControllerCredential,
		claimRepository:      func(context.Context, claim.Token) (ghrepo.Repository, error) { return repo, nil },
		claimRole:            func(context.Context, claim.Token) (claim.Role, error) { return checker, nil },
		log:                  slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})),
		tracked:              map[string]*trackedProcess{},
		writeBundle:          ghconfig.WriteBundle,
	}
	token := func(issue string, role claim.Role) claim.Token {
		t.Helper()
		token, err := claim.NewToken("omp", issue, role)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	launched, adopted, tester := token("LEGION-50", checker), token("LEGION-51", checker), token("LEGION-52", claim.RoleTester)
	for i, pane := range []struct {
		token claim.Token
		issue string
		role  claim.Role
	}{{launched, "LEGION-50", checker}, {adopted, "", ""}, {tester, "LEGION-52", claim.RoleTester}} {
		var at ghrepo.Repository
		if pane.issue != "" {
			at = repo
		}
		r.track(runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: pane.token, Incarnation: "4242:" + string(rune('1'+i)),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%" + string(rune('1'+i))},
		}, pane.issue, at, "sjawhar", pane.role)
	}
	root := func(token claim.Token) string { return runtime.GHConfigDir(r.stateDir, token) }
	written := ghconfig.Bundle{Default: "sjawhar", Dirs: map[string]ghconfig.Rendered{
		"sjawhar": ghconfig.Render("ghs_checker_launch_lease", string(appauth.Implement), staticCredentialExpiry),
	}}
	if _, err := ghconfig.WriteBundle(root(launched), written); err != nil {
		t.Fatal(err)
	}

	r.refreshGitHubCredentials(ctx)

	if failed := logLines(logs.String(), "refresh failed"); len(failed) != 0 {
		t.Errorf("the refresher logged %q, want no failure for a pane whose role names no App", failed)
	}
	if got := readHostsToken(t, ghconfig.Dir(root(launched), "sjawhar")); got != "ghs_checker_launch_lease" {
		t.Errorf("the checker's pane's sjawhar hosts.yml holds %q, want the lease its launch wrote", got)
	}
	if _, err := os.Stat(root(adopted)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refresher made a gh directory for the adopted checker's pane (%v), want none", err)
	}
	if got := readHostsToken(t, ghconfig.Dir(root(tester), "sjawhar")); got != staticCredentialToken(claim.RoleTester) {
		t.Errorf("the tester's pane's sjawhar hosts.yml holds %q, want the refreshed %q: the tick refreshed no pane", got, staticCredentialToken(claim.RoleTester))
	}
}
