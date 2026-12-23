package tmux

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// staticCredentialExpiry is the lease expiry every rendered test credential carries.
var staticCredentialExpiry = time.Date(2026, 10, 8, 13, 0, 0, 0, time.UTC)

// legionApp is the App a role of Legion's acts as (appauth.AppRoleFor, under a deployment that
// defines no role of its own); it panics on any other role, which no caller hands it.
func legionApp(role claim.Role) appauth.AppRole {
	app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
	if err != nil {
		panic(err)
	}
	return app
}

// staticOwnerToken is the role's installation-wide lease for owner, regardless of which
// repository selected the bundle's default directory.
func staticOwnerToken(role claim.Role, owner string) string {
	return "ghs_" + string(legionApp(role)) + "_lease_" + owner
}

// staticCredential renders the role's App lease for each installed owner, acme and sjawhar
// (and the repository's owner when different), with the repository selecting only the default.
// An absent repository selects acme.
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
	return bundle, nil
}

// staticControllerCredential renders read-only leases for the controller's owners. Its default
// is the requested owner, or acme when none was requested.
func staticControllerCredential(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
	bundle, err := staticCredential(ctx, "", claim.RoleController, ghrepo.Repository{})
	if err != nil {
		return bundle, err
	}
	for owner := range bundle.Dirs {
		bundle.Dirs[owner] = ghconfig.Render("ghs_review_read_"+owner, string(appauth.Review), staticCredentialExpiry)
	}
	if defaultOwner == "" {
		return bundle, nil
	}
	bundle.Default = strings.ToLower(defaultOwner)
	return bundle, nil
}

func claimNamedRole(_ context.Context, token claim.Token) (claim.Role, error) {
	_, agent, _ := token.Cut()
	return claim.Role(agent), nil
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

func newFakeServerRuntime(t *testing.T, credential appauth.RoleCredential, log *slog.Logger) *fakeServerRuntime {
	t.Helper()
	return newFakeServerRuntimeWith(t, credential, log, nil)
}

// stubTmuxBin is the directory of the stub tmux every fake server runtime is told boot resolved
// (Options.TmuxPath), made once for the whole test binary and removed with the stand-ins
// (TestMain). It is one directory and not one per runtime because a pane's marker command names
// that path: two runtimes whose panes a test compares must name the same tmux. Nothing here ever
// runs it.
var stubTmuxBin = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "lgt-stub-tmux")
	if err != nil {
		return "", err
	}
	stubTmuxDir = dir
	return dir, execfile.Write(filepath.Join(dir, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o700)
})

// stubTmuxDir is the directory stubTmuxBin made, which TestMain removes.
var stubTmuxDir string

// newFakeServerRuntimeWith is newFakeServerRuntime over the Options change makes, when not nil.
// A nil credential is a runtime with no bundle source, whose panes hold no gh files.
func newFakeServerRuntimeWith(t *testing.T, credential appauth.RoleCredential, log *slog.Logger, change func(*Options)) *fakeServerRuntime {
	t.Helper()
	bin, err := stubTmuxBin()
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{
		Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		Conns: fake.NewConns(), Environ: []string{"PATH=" + bin}, TmuxPath: filepath.Join(bin, "tmux"),
		Executable: func() (string, error) { return "/opt/legion", nil }, ControllerCredential: staticControllerCredential,
		GH: fakeGH, ClaimRepository: acmeWidgets, ClaimRole: claimNamedRole, Log: log,
	}
	if credential != nil {
		opts.GitHubBundles = appauth.BundlesOf(credential)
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

// spec is testSpec on acme/widgets, with an issue workspace and an existing role prompt.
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

// paneCommand is the shell command of the one new-window the fake server answered, the last word
// of its argv (shimShellCommand).
func (f *fakeServerRuntime) paneCommand(t *testing.T) string {
	t.Helper()
	for _, argv := range f.argvs {
		if verb(argv) == "new-window" {
			return argv[len(argv)-1]
		}
	}
	t.Fatal("no new-window reached the fake server")
	return ""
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
	t.Parallel()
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

func TestTmuxLaunchPassesOnlyPrivateFilePointerAndRevokesOnRelease(t *testing.T) {
	t.Parallel()
	const id = "01234567-89ab-4cde-8123-0123456789ab"
	const secret = "per-launch-only-fixture"
	var enrolledClaim string
	revoked := make(chan string, 1)
	var enrolledGeneration int64
	f := newFakeServerRuntimeWith(t, staticCredential, slog.New(slog.DiscardHandler), func(o *Options) {
		o.GitHubSession = &GitHubSession{
			BrokerURL: "https://broker.example", Binary: "/opt/agent-secrets",
			Enroll: func(_ context.Context, claim string, generation int64) (string, []byte, error) {
				enrolledClaim, enrolledGeneration = claim, generation
				return id, []byte(secret), nil
			},
			Revoke: func(_ context.Context, enrollment string) error {
				revoked <- enrollment
				return nil
			},
		}
	})
	spec := f.spec(t, claim.RoleTester)
	spec.Generation = 7
	loc, err := f.Spawn(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if enrolledClaim != string(spec.Claim) || enrolledGeneration != 7 || loc.GitHubEnrollmentID != id {
		t.Fatalf("spawn did not persist the enrollment for this claim generation: %+v", loc)
	}
	path := filepath.Join(f.stateDir, "tmux-github-launches", id, "key.json")
	command := f.paneCommand(t)
	if !strings.Contains(command, "--github-launch-file "+path) || strings.Contains(command, secret) ||
		slices.ContainsFunc(f.pairs(t), func(pair string) bool { return strings.Contains(pair, secret) }) {
		t.Fatal("tmux must receive the launch file path, not the launch key")
	}
	gitDir := filepath.Join(runtime.GHConfigDir(f.stateDir, spec.Claim), "acme")
	if pairs := f.pairs(t); !slices.Contains(pairs, "LEGION_GIT_CREDENTIAL_CONFIG_DIR="+gitDir) ||
		slices.ContainsFunc(pairs, func(pair string) bool { return strings.HasPrefix(pair, "GH_CONFIG_DIR=") }) {
		t.Fatal("the independent Git credential must not become a gh fallback")
	}
	if token, err := ghconfig.DirToken(gitDir); err != nil || token != staticOwnerToken(claim.RoleTester, "acme") {
		t.Fatal("Git lost its independent credential")
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("launch file not private: %v %v", info, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Key []byte
	}
	if err := json.Unmarshal(raw, &body); err != nil || string(body.Key) != secret {
		t.Fatal("launch file does not hold the per-launch key")
	}
	// The process has already gone. Releasing the claim must still end its enrollment.
	f.readProc = func(string) ([]byte, error) { return nil, os.ErrNotExist }
	if err := f.Release(t.Context(), runtime.Known{Claim: spec.Claim, Locator: &loc}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Observe(t.Context()); err != nil {
		t.Fatal(err)
	}
	if revokedID := testwait.Receive(t, "the released enrollment to be revoked", revoked); revokedID != id {
		t.Fatalf("release revoked %q, want its persisted enrollment", revokedID)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("release left its launch key: %v", err)
	}
}

func TestTmuxStopWithCipherUnavailable(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"stop", "suspend", "release", "cannot-list", "cannot-kill", "cancel-observe"} {
		t.Run(action, func(t *testing.T) {
			const oldID = "01234567-89ab-4cde-8123-0123456789ab"
			const newID = "12345678-9abc-4def-8123-0123456789ab"
			key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			var recovered atomic.Bool
			type attempt struct {
				path   string
				status int
			}
			attempts := make(chan attempt, 1)
			requestCanceled := make(chan struct{})
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodDelete || req.Header.Get("Proof") == "" {
					http.Error(w, "expected a signed DELETE", http.StatusBadRequest)
					return
				}
				status := http.StatusServiceUnavailable
				if recovered.Load() {
					status = http.StatusNoContent
				}
				select {
				case attempts <- attempt{req.URL.Path, status}:
				case <-req.Context().Done():
					return
				}
				if action == "cancel-observe" && status == http.StatusNoContent {
					select {
					case <-req.Context().Done():
						close(requestCanceled)
					case <-t.Context().Done():
					}
					return
				}
				w.WriteHeader(status)
			}))
			t.Cleanup(broker.Close)
			client := &cipher.Client{
				URL: broker.URL, HTTP: broker.Client(),
				MachineLauncher: func(context.Context) (string, *ecdsa.PrivateKey, error) {
					return "fixture-launcher", key, nil
				},
			}
			f := newFakeServerRuntimeWith(t, nil, slog.New(slog.DiscardHandler), func(o *Options) {
				o.ProbeInterval = 20 * time.Millisecond
				o.GitHubSession = &GitHubSession{
					BrokerURL: broker.URL, Binary: "/opt/agent-secrets", Revoke: client.Revoke,
					Enroll: func(_ context.Context, _ string, generation int64) (string, []byte, error) {
						if generation == 8 {
							return newID, []byte("replacement-launch-key"), nil
						}
						return oldID, []byte("old-launch-key"), nil
					},
				}
			})
			var panePresent atomic.Bool
			var killed bool
			run := f.run
			f.run = func(ctx context.Context, argv []string) (result, error) {
				switch verb(argv) {
				case "list-panes":
					if action == "cannot-list" {
						return result{exitCode: 1, stderr: "fixture cannot list"}, nil
					}
					if panePresent.Load() {
						return result{stdout: "%1 4242\n"}, nil
					}
					return result{exitCode: 1, stderr: "can't find pane: %1"}, nil
				case "kill-pane":
					if action == "cannot-kill" {
						return result{exitCode: 1, stderr: "fixture cannot kill"}, nil
					}
					killed = slices.Contains(argv, "%1")
					panePresent.Store(!killed)
					return result{}, nil
				case "new-window":
					panePresent.Store(true)
				}
				return run(ctx, argv)
			}
			readProc := f.readProc
			f.readProc = func(path string) ([]byte, error) {
				if path == "/proc/4242/cmdline" {
					return []byte("legion\x00worker-shim\x00--\x00omp\x00"), nil
				}
				return readProc(path)
			}
			spec := f.spec(t, claim.RoleTester)
			spec.Generation = 7
			loc, err := f.Spawn(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			stopCtx, cancelStop := context.WithCancel(t.Context())
			defer cancelStop()
			switch action {
			case "release":
				err = f.Release(stopCtx, runtime.Known{Claim: spec.Claim, Locator: &loc})
			case "suspend":
				err = f.Suspend(stopCtx, loc)
			default:
				err = f.stop(stopCtx, loc)
			}
			cancelStop()
			oldKey := paneuser.GitHubLaunchKeyPath(f.stateDir, oldID)
			_, statErr := os.Stat(oldKey)
			if action == "cannot-list" || action == "cannot-kill" {
				if err == nil || killed || !panePresent.Load() || statErr != nil {
					t.Errorf("failed stop = %v; killed = %v, pane present = %v, launch key = %v", err, killed, panePresent.Load(), statErr)
				}
				select {
				case got := <-attempts:
					t.Fatalf("failed stop sent DELETE to Cipher: %+v", got)
				default:
				}
				return
			}
			if !killed || panePresent.Load() || !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("stop did not kill its pane and remove its key: killed = %v, pane present = %v, launch key = %v", killed, panePresent.Load(), statErr)
			}
			if err != nil {
				t.Fatalf("stopped the pane, but %s failed because Cipher was down: %v", action, err)
			}
			observeCtx, cancelObserve := context.WithCancel(t.Context())
			defer cancelObserve()
			out, err := f.Observe(observeCtx)
			if err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "original enrollment revoke to hit the outage", attempts); got != (attempt{"/v1/enrollments/" + oldID, http.StatusServiceUnavailable}) {
				t.Fatalf("first revoke = %+v, want the original enrollment and HTTP 503", got)
			}
			spec.Generation = 8
			next, err := f.Spawn(t.Context(), spec)
			if err != nil || next.GitHubEnrollmentID != newID {
				t.Fatalf("replacement launch = %+v, %v", next, err)
			}
			recovered.Store(true)
			for {
				got := testwait.Receive(t, "original enrollment to be revoked after Cipher recovers", attempts)
				if got.path != "/v1/enrollments/"+oldID {
					t.Fatalf("retry touched the replacement enrollment: %+v", got)
				}
				if got.status == http.StatusNoContent {
					break
				}
			}
			_, err = os.Stat(paneuser.GitHubLaunchKeyPath(f.stateDir, newID))
			if err != nil || !panePresent.Load() {
				t.Fatalf("retry disturbed the replacement pane or launch key: %v", err)
			}
			cancelObserve()
			if action == "cancel-observe" {
				testwait.ReceiveWithin(t, time.Second, "the in-flight revoke to be canceled", "Observe ended before the revoke's own timeout", requestCanceled)
			}
			for range out {
			}
		})
	}
}

func TestTmuxRecordsGoneEnrollmentBeforeReportingStoppedPane(t *testing.T) {
	t.Parallel()
	const id = "01234567-89ab-4cde-8123-0123456789ab"
	log := slog.New(slog.DiscardHandler)
	unavailable := &GitHubSession{
		BrokerURL: "http://127.0.0.1:1", Binary: "/opt/agent-secrets",
		Enroll: func(context.Context, string, int64) (string, []byte, error) {
			return id, []byte("old-launch-key"), nil
		},
		Revoke: func(context.Context, string) error { return errors.New("Cipher unavailable") },
	}
	before := newFakeServerRuntimeWith(t, nil, log, func(o *Options) { o.GitHubSession = unavailable })
	spec := before.spec(t, claim.RoleTester)
	loc, err := before.Spawn(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}

	// The old daemon died before it could record the revoke. The new daemon adopts the
	// persisted locator, and its tmux fixture reports that the pane no longer exists.
	after := newFakeServerRuntimeWith(t, nil, log, func(o *Options) {
		o.StateDir, o.GitHubSession = before.stateDir, unavailable
	})
	if err := after.ReconcileOrphans(t.Context(), []runtime.Known{{Claim: spec.Claim, Locator: &loc}}, 0); err != nil {
		t.Fatal(err)
	}
	watch, stop := context.WithCancel(t.Context())
	defer stop()
	out, err := after.Observe(watch)
	if err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the adopted locator's gone observation", out); got.Kind != runtime.Gone {
		t.Fatalf("observation = %s, want Gone", got.Kind)
	}
	if _, err := os.Stat(paneuser.GitHubLaunchKeyPath(before.stateDir, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reported Gone before disposing of the stopped launch: %v", err)
	}
	stop()
	for range out {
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
	t.Parallel()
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
	for owner, token := range map[string]string{"acme": staticOwnerToken(claim.RoleTester, "acme"), "sjawhar": staticOwnerToken(claim.RoleTester, "sjawhar")} {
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
		if strings.Contains(value, "_lease_") {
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
	t.Parallel()
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, gh := range []string{"", "gh"} {
		_, err := New(Options{
			Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
			EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
			Conns: fake.NewConns(), Environ: []string{"PATH=" + bin},
			Executable: func() (string, error) { return "/opt/legion", nil }, GitHubBundles: appauth.BundlesOf(staticCredential), GH: gh, ClaimRepository: acmeWidgets,
			ControllerCredential: staticControllerCredential, ClaimRole: claimNamedRole,
		})
		if err == nil || !strings.Contains(err.Error(), "real gh") {
			t.Errorf("New with GH %q = %v, want a refusal naming the real gh", gh, err)
		}
	}
}

func TestNewRefusesGitHubBundlesWithoutClaimRole(t *testing.T) {
	t.Parallel()
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "tmux"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := New(Options{
		Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		Conns: fake.NewConns(), Environ: []string{"PATH=" + bin},
		Executable: func() (string, error) { return "/opt/legion", nil }, GitHubBundles: appauth.BundlesOf(staticCredential),
		ControllerCredential: staticControllerCredential, GH: fakeGH, ClaimRepository: acmeWidgets,
	})
	if err == nil || !strings.Contains(err.Error(), "ClaimRole") {
		t.Fatalf("New with GitHubBundles and no ClaimRole = %v, want a refusal naming ClaimRole", err)
	}
}

// The refresher brings every tracked pane's gh bundle to the current render of its role's
// credential for the pane's own repository, the one its launch recorded (none for the controller), and
// touches nothing else: a stale owner's hosts.yml is replaced whole, by rename, and logged with the
// claim, role, App, expiry and the owners it rewrote; an owner already at the render is not
// rewritten; a root that is gone is made again, including the controller's, whose render is the
// review App's (appauth.AppRoleFor); a token that names no role is skipped. A mint that fails is
// logged and leaves the pane's last tokens in place until the next tick, and so does a render whose
// default is not the owner of the pane's own repository.
func TestTheRefresherRewritesOnlyTheOwnersWhoseHostsAreStale(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var logs strings.Builder
	r := &Runtime{
		stateDir:             t.TempDir(),
		newGitHubBundles:     appauth.BundlesOf(staticCredential),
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
	for i, pane := range []struct {
		token claim.Token
		role  claim.Role
		repo  ghrepo.Repository
	}{
		{stale, claim.RoleTester, ghrepo.MustParse("acme/widgets")},
		{current, claim.RoleImplementer, ghrepo.MustParse("sjawhar/widgets")},
		{gone, claim.RoleReviewer, ghrepo.MustParse("sjawhar/widgets")},
		{controller, claim.RoleController, ghrepo.Repository{}},
		{nameless, "", ghrepo.MustParse("acme/widgets")},
	} {
		r.track(runtime.Locator{
			Runtime: runtime.RuntimeTmux, Claim: pane.token, Incarnation: "4242:" + string(rune('1'+i)),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%" + string(rune('1'+i))},
		}, "LEGION-45", pane.repo, "acme", pane.role)
	}
	root := func(token claim.Token) string { return runtime.GHConfigDir(r.stateDir, token) }
	staleBundle, _ := staticCredential(ctx, "", claim.RoleTester, ghrepo.MustParse("acme/widgets"))
	staleBundle.Dirs["sjawhar"] = ghconfig.Render("ghs_stale_lease", string(appauth.Review), staticCredentialExpiry)
	if _, err := ghconfig.WriteBundle(root(stale), staleBundle, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	currentBundle, _ := staticCredential(ctx, "", claim.RoleImplementer, ghrepo.MustParse("sjawhar/widgets"))
	if _, err := ghconfig.WriteBundle(root(current), currentBundle, paneuser.Modes{}); err != nil {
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
	if got := readHostsToken(t, ghconfig.Dir(root(gone), "sjawhar")); got != staticOwnerToken(claim.RoleReviewer, "sjawhar") {
		t.Errorf("the recreated root's sjawhar hosts.yml holds %q, want %q", got, staticOwnerToken(claim.RoleReviewer, "sjawhar"))
	}
	if info, err := os.Stat(root(gone)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the recreated root stat = %v, %v; want mode 0700", info, err)
	}
	if got := readHostsToken(t, ghconfig.Dir(root(controller), "acme")); got != "ghs_review_read_acme" {
		t.Errorf("the controller's acme hosts.yml holds %q, want the review App's read-only lease", got)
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
	r.newGitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		switch role {
		case claim.RoleTester:
			return ghconfig.Bundle{}, errors.New("no installation token: GitHub is down")
		case claim.RoleReviewer:
			return staticCredential(ctx, issue, role, ghrepo.MustParse("acme/widgets"))
		}
		bundle, err := staticCredential(ctx, issue, role, repo)
		bundle.Dirs["acme"] = ghconfig.Render("ghs_acme_second", string(legionApp(role)), staticCredentialExpiry)
		return bundle, err
	})
	r.controllerCredential = func(ctx context.Context, defaultOwner string) (ghconfig.Bundle, error) {
		bundle, err := staticControllerCredential(ctx, defaultOwner)
		bundle.Dirs["acme"] = ghconfig.Render("ghs_acme_second", string(legionApp(claim.RoleController)), staticCredentialExpiry)
		return bundle, err
	}
	r.refreshGitHubCredentials(ctx)
	if got := readHostsToken(t, ghconfig.Dir(root(stale), "sjawhar")); got != staticOwnerToken(claim.RoleTester, "sjawhar") {
		t.Errorf("after a failed mint the pane's hosts.yml holds %q, want its last token %q", got, staticOwnerToken(claim.RoleTester, "sjawhar"))
	}
	for owner, want := range map[string]string{"sjawhar": staticOwnerToken(claim.RoleReviewer, "sjawhar"), "acme": staticOwnerToken(claim.RoleReviewer, "acme")} {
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

// An adopted pane gets its default repository from the daemon's record, never from its writable
// gh directory. Refresh replaces tampered files with each owner's installation-wide lease. The
// adopted controller receives read-only leases. A record error is logged and leaves no directory.
func TestAnAdoptedPanesRepositoryIsTheDaemonsRecordNotItsGhDirectory(t *testing.T) {
	t.Parallel()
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
		newGitHubBundles:     appauth.BundlesOf(staticCredential),
		controllerCredential: staticControllerCredential,
		claimRepository: func(_ context.Context, token claim.Token) (ghrepo.Repository, error) {
			asked = append(asked, token)
			if token == planner {
				return ghrepo.Repository{}, errors.New("no record of LEGION-46")
			}
			return ghrepo.MustParse("acme/widgets"), nil
		},
		claimRole: func(_ context.Context, token claim.Token) (claim.Role, error) {
			if token == planner {
				return claim.RolePlanner, nil
			}
			return claim.RoleTester, nil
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
	// The pane's user rewrote its bundle and its default to point at another owner.
	tampered, _ := staticCredential(ctx, "", claim.RoleTester, ghrepo.MustParse("sjawhar/widgets"))
	tampered.Dirs["acme"] = ghconfig.Render("ghs_tampered_acme", string(appauth.Review), staticCredentialExpiry)
	tampered.Dirs["sjawhar"] = ghconfig.Render("ghs_tampered_sjawhar", string(appauth.Review), staticCredentialExpiry)
	if _, err := ghconfig.WriteBundle(root(tester), tampered, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root(tester), ".default"), []byte("sjawhar"), 0o600); err != nil {
		t.Fatal(err)
	}

	r.refreshGitHubCredentials(ctx)

	for owner, want := range map[string]string{"acme": staticOwnerToken(claim.RoleTester, "acme"), "sjawhar": staticOwnerToken(claim.RoleTester, "sjawhar")} {
		if got := readHostsToken(t, ghconfig.Dir(root(tester), owner)); got != want {
			t.Errorf("the adopted tester's %s hosts.yml holds %q, want %q", owner, got, want)
		}
	}
	if entries := ghDirEntries(t, root(tester)); !slices.Equal(entries, []string{"acme", ghconfig.PairsFile, "sjawhar"}) {
		t.Errorf("the adopted tester's gh root holds %v, want the two owners' directories and the bundle's pairs file alone", entries)
	}
	for owner, want := range map[string]string{"acme": "ghs_review_read_acme", "sjawhar": "ghs_review_read_sjawhar"} {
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
	t.Parallel()
	ctx := context.Background()
	var logs strings.Builder
	var asked []string
	app := string(legionApp(claim.RoleController))
	// The project served sjawhar alone when the pane was launched, and has since gained acme,
	// which sorts before it.
	r := &Runtime{
		stateDir: t.TempDir(),
		newGitHubBundles: appauth.BundlesOf(func(context.Context, string, claim.Role, ghrepo.Repository) (ghconfig.Bundle, error) {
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
	}}, paneuser.Modes{}); err != nil {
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

// leaseTokens also answers the owners each App is installed on, independently of which
// repositories a claim names.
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

// A pane launched with no repository and an adopted pane whose record names none both receive
// every installed owner's lease, even though no repository in the claim selects those owners.
func TestAPaneWithNoRepositoryIsRenderedForThatSameAbsentRepository(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var logs strings.Builder
	served := []ghrepo.Repository{ghrepo.MustParse("acme/widgets")}
	bundle := appauth.GitHubCredential(leaseTokens{}, servesOneOf(served...),
		ghrepo.Renames{}, nil, nil, appauth.RoleApps{}, slog.Default())

	var mu sync.Mutex
	var asked []string
	credential := func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		mu.Lock()
		asked = append(asked, repo.String())
		mu.Unlock()
		return bundle(ctx, issue, role, repo)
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
// launch it never saw, so its issue is the one its claim's token names (claim.Token.IssueKey).
func TestAPaneOfARoleOfAPlanHoldsTheAppOfItsType(t *testing.T) {
	t.Parallel()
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
	r := &Runtime{
		stateDir: t.TempDir(),
		newGitHubBundles: appauth.GitHubBundles(appLeaseTokens{}, servesOneOf(widgets), ghrepo.Renames{}, nil, nil,
			appauth.RoleApps{Plan: planOf43}, slog.Default()),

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
	for token, want := range map[claim.Token]string{coder: "implement-write-acme", prober: "review-write-acme"} {
		if got := readHostsToken(t, ghconfig.Dir(runtime.GHConfigDir(r.stateDir, token), "acme")); got != want {
			t.Errorf("%s's pane holds %q, want %q", token, got, want)
		}
	}
}

// One walk of the panes builds each App's bundle once for a repository, whichever role asks for it
// (appauth.Bundles, keyed by the App a role acts as on its issue): a role of the deployment acts as
// one App on every issue whose plan does not define its name, so the checker's panes of LEGION-43
// and LEGION-45 are one build, and a role of a plan acts as the App of its type on its own issue,
// so coder of LEGION-43 (implementation) shares the implement App's build while coder of LEGION-45
// (review) is the review App's. Each pane holds the App its role acts as on its own issue.
func TestAWalkBuildsARoleOfTheDeploymentOnceForEveryIssue(t *testing.T) {
	t.Parallel()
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
		return credential(ctx, issue, role, repo)
	}
	f := newFakeServerRuntimeWith(t, nil, slog.New(slog.DiscardHandler), func(o *Options) {
		o.GitHubBundles = appauth.BundlesOver(counting, apps)
	})
	want := map[claim.Token]string{}
	for i, pane := range []struct {
		issue string
		role  claim.Role
		app   string
	}{{"LEGION-43", "checker", "implement"}, {"LEGION-45", "checker", "implement"}, {"LEGION-43", "coder", "implement"}, {"LEGION-45", "coder", "review"}} {
		token, err := claim.AgentToken("omp", pane.issue, claim.Agent(pane.role))
		if err != nil {
			t.Fatal(err)
		}
		f.track(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:" + string(rune('1'+i)),
			Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%" + string(rune('1'+i))}}, pane.issue, widgets, "acme", pane.role)
		want[token] = pane.app + "-write-acme"
	}

	f.refreshGitHubCredentials(ctx)

	if len(built) != 2 || !slices.Contains(built, "LEGION-45/coder") {
		t.Errorf("the walk built %v, want one build of each App for the repository: the checker at most once for both issues, and the coder of LEGION-45 as the review App", built)
	}
	for token, lease := range want {
		if got := readHostsToken(t, ghconfig.Dir(runtime.GHConfigDir(f.stateDir, token), "acme")); got != lease {
			t.Errorf("%s's pane holds %q, want %q", token, got, lease)
		}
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
	t.Parallel()
	ctx := context.Background()
	var logs strings.Builder
	pair := ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))
	credential := appauth.GitHubCredential(pairTokens{},
		servesOneOf(ghrepo.MustParse("cybermonklabs/legion"), ghrepo.MustParse("sjawhar/ygo")),
		pair, nil, nil, appauth.RoleApps{}, slog.Default())

	f := newFakeServerRuntime(t, credential, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	token, err := claim.NewToken("omp", "LEGION-48", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	f.claimRepository = func(context.Context, claim.Token) (ghrepo.Repository, error) {
		return ghrepo.MustParse("sjawhar/legion"), nil
	}
	f.claimRole = func(context.Context, claim.Token) (claim.Role, error) { return claim.RoleImplementer, nil }
	f.track(runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:8",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%8"},
	}, "", ghrepo.Repository{}, "", "")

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

// Both a tracked launch and a pane adopted after restart use the claim's role, not its slot.
func TestATmuxPaneOfAReroledClaimFollowsItsRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	repo := ghrepo.MustParse("acme/widgets")
	launched := claim.Token("legion-omp-legion-47-implementer")
	adopted := claim.Token("legion-omp-legion-48-implementer")
	r := &Runtime{
		stateDir:             t.TempDir(),
		newGitHubBundles:     appauth.BundlesOf(staticCredential),
		controllerCredential: staticControllerCredential,
		claimRepository:      acmeWidgets,
		claimRole: func(_ context.Context, token claim.Token) (claim.Role, error) {
			if token != adopted {
				t.Fatalf("role lookup on %s, want only the adopted pane's claim %s", token, adopted)
			}
			return claim.RoleTester, nil
		},
		log:         slog.New(slog.DiscardHandler),
		tracked:     map[string]*trackedProcess{},
		writeBundle: ghconfig.WriteBundle,
	}
	r.track(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: launched, Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}, "LEGION-47", repo, "acme", claim.RoleTester)
	r.track(runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: adopted, Incarnation: "4242:2",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%2"}}, "", ghrepo.Repository{}, "", "")

	r.refreshGitHubCredentials(ctx)
	for _, token := range []claim.Token{launched, adopted} {
		dir := ghconfig.Dir(runtime.GHConfigDir(r.stateDir, token), "acme")
		if got, want := readHostsToken(t, dir), staticOwnerToken(claim.RoleTester, "acme"); got != want {
			t.Errorf("the pane for %s holds %q, want its tester role's token %q", token, got, want)
		}
	}
}

func TestAnOrphanSweepKeepsThePanesLaunchRoleForRefresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var rendered []claim.Role
	credential := func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		rendered = append(rendered, role)
		return staticCredential(ctx, issue, role, repo)
	}
	f := newFakeServerRuntime(t, credential, slog.New(slog.DiscardHandler))
	spec := f.spec(t, claim.RoleTester)
	loc, err := f.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	f.claimRole = func(_ context.Context, token claim.Token) (claim.Role, error) {
		t.Fatalf("role lookup on %s after the orphan sweep, want the pane's launch role", token)
		return "", nil
	}
	if err := f.ReconcileOrphans(ctx, []runtime.Known{{Claim: loc.Claim, Locator: &loc}}, 0); err != nil {
		t.Fatalf("ReconcileOrphans: %v", err)
	}

	rendered = nil
	f.refreshGitHubCredentials(ctx)
	if !slices.Equal(rendered, []claim.Role{spec.Role}) {
		t.Errorf("the refresh rendered roles %v, want only the pane's launch role %s", rendered, spec.Role)
	}
}

// This fake source has one lease per App, so each walk builds one bundle per App and repository.
// The next walk builds afresh, and a failed build is retried for the next pane and logged for
// each claim. Token-command sources can distinguish roles of the same App.
func TestAWalkBuildsOneBundlePerAppRoleAndRepository(t *testing.T) {
	t.Parallel()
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
	r.newGitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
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
