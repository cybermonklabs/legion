package tmux

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnOwnersPaneWritesProvesAndRestoresItsStepsApp(t *testing.T) {
	active := new(atomic.Bool)
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.ActsAs = func(_ context.Context, _ claim.Token) (claim.Role, bool, error) {
			return claim.RoleImplementer, active.Load(), nil
		}
	})
	spec := f.spec(t, claim.RoleArchitect)
	if _, err := f.Spawn(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if err := f.SlotHoldsCredential(t.Context(), spec.Claim, claim.RoleArchitect); err != nil {
		t.Fatal(err)
	}
	active.Store(true)
	if err := f.SlotHoldsCredential(t.Context(), spec.Claim, claim.RoleImplementer); !errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("old App proved the new act: %v", err)
	}
	if err := f.WriteSlotCredential(t.Context(), spec.Claim); err != nil {
		t.Fatal(err)
	}
	if err := f.SlotHoldsCredential(t.Context(), spec.Claim, claim.RoleImplementer); err != nil {
		t.Fatal(err)
	}
	active.Store(false)
	if err := f.WriteSlotCredential(t.Context(), spec.Claim); err != nil {
		t.Fatal(err)
	}
	if err := f.SlotHoldsCredential(t.Context(), spec.Claim, claim.RoleArchitect); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(runtime.GHConfigDir(f.stateDir, spec.Claim), "acme", ghconfig.HostsFile)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := f.SlotHoldsCredential(t.Context(), spec.Claim, claim.RoleArchitect); err == nil || errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("missing file read failure was hidden: %v", err)
	}
}

func TestAnOwnersPaneReturnsItsActReadFailure(t *testing.T) {
	failed := new(atomic.Bool)
	unavailable := errors.New("the current owner act cannot be read")
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.ActsAs = func(_ context.Context, _ claim.Token) (claim.Role, bool, error) {
			if failed.Load() {
				return "", false, unavailable
			}
			return "", false, nil
		}
	})
	spec := f.spec(t, claim.RoleArchitect)
	if _, err := f.Spawn(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	failed.Store(true)
	if err := f.WriteSlotCredential(t.Context(), spec.Claim); !errors.Is(err, unavailable) {
		t.Fatalf("act read failure = %v", err)
	}
}

// mintGate is the credential of a fake server runtime whose test can hold one bundle build. The
// next build after hold closes minting and waits until release runs. Each build renders
// staticCredential with the lease the gate held when the build began, as gateToken names it in
// the bundle's default directory, so a test reads which build a pane's files hold.
type mintGate struct {
	lease   atomic.Pointer[string]
	armed   atomic.Bool
	minting chan struct{}
	held    chan struct{}
	release func()
}

func newMintGate(t *testing.T, lease string) *mintGate {
	t.Helper()
	g := &mintGate{minting: make(chan struct{}), held: make(chan struct{})}
	g.setLease(lease)
	g.release = sync.OnceFunc(func() { close(g.held) })
	t.Cleanup(g.release)
	return g
}

// hold makes the next build wait until release runs.
func (g *mintGate) hold() { g.armed.Store(true) }

// setLease names the lease every later build renders.
func (g *mintGate) setLease(lease string) { g.lease.Store(&lease) }

func (g *mintGate) credential(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
	lease := *g.lease.Load()
	if g.armed.CompareAndSwap(true, false) {
		close(g.minting)
		<-g.held
	}
	bundle, err := staticCredential(ctx, issue, role, repo)
	if err != nil {
		return bundle, err
	}
	bundle.Dirs[bundle.Default] = ghconfig.Render(gateToken(role, lease), string(legionApp(role)), staticCredentialExpiry)
	return bundle, nil
}

// gateToken is the token a mintGate build renders for role's App under lease.
func gateToken(role claim.Role, lease string) string {
	return "ghs_" + string(legionApp(role)) + "_" + lease
}

// answerASecondPane has f's server answer every new-window after the first with pane %2 of pid
// 4243 in window @2, and /proc answer that pid as a shell the server started. So a second launch
// records an incarnation of its own.
func answerASecondPane(f *fakeServerRuntime) {
	run, readProc := f.run, f.readProc
	var windows atomic.Int32
	f.run = func(ctx context.Context, argv []string) (result, error) {
		if verb(argv) == "new-window" && windows.Add(1) > 1 {
			return result{stdout: "@2 %2 4243\n"}, nil
		}
		return run(ctx, argv)
	}
	f.readProc = func(path string) ([]byte, error) {
		if path == "/proc/4243/stat" {
			return []byte("4243 (sh) " + statTail), nil
		}
		return readProc(path)
	}
}

// A slot write builds its bundle before it takes the launch lock, so a held mint holds back no
// launch. A launch that replaces the pane while the mint is held writes its own files. Once the
// mint is released, the write does not put the old pane's bundle over the replacement's files.
func TestASlotWriteMintsOutsideTheLaunchLockAndWritesTheReplacedPanesBundle(t *testing.T) {
	ctx := t.Context()
	gate := newMintGate(t, "first")
	active := new(atomic.Bool)
	f := newFakeServerRuntimeWith(t, gate.credential, nil, func(o *Options) {
		o.ActsAs = func(context.Context, claim.Token) (claim.Role, bool, error) {
			return claim.RoleImplementer, active.Load(), nil
		}
	})
	answerASecondPane(f)
	spec := f.spec(t, claim.RoleArchitect)
	if _, err := f.Spawn(ctx, spec); err != nil {
		t.Fatal(err)
	}
	dir := ghconfig.Dir(runtime.GHConfigDir(f.stateDir, spec.Claim), "acme")
	active.Store(true)
	gate.setLease("slot")
	gate.hold()
	written := make(chan error, 1)
	go func() { written <- f.WriteSlotCredential(ctx, spec.Claim) }()
	testwait.Receive(t, "the slot write's mint", gate.minting)
	active.Store(false)
	gate.setLease("replacement")
	launched := make(chan error, 1)
	go func() {
		_, err := f.Spawn(ctx, spec)
		launched <- err
	}()
	if err := testwait.Receive(t, "the replacement launch while the slot write's mint is held", launched); err != nil {
		t.Fatal(err)
	}
	replacement := gateToken(claim.RoleArchitect, "replacement")
	if got := readHostsToken(t, dir); got != replacement {
		t.Fatalf("the replacement launch left %q, want %q", got, replacement)
	}
	gate.release()
	if err := testwait.Receive(t, "the slot write's answer", written); err != nil {
		t.Fatal(err)
	}
	if got := readHostsToken(t, dir); got != replacement {
		t.Fatalf("the slot write left %q over the replacement's %q", got, replacement)
	}
}

// A slot proof builds its bundle before it takes the launch lock too, so another claim's launch
// finishes while the proof's mint is held.
func TestASlotProofMintsOutsideTheLaunchLock(t *testing.T) {
	ctx := t.Context()
	gate := newMintGate(t, "first")
	f := newFakeServerRuntimeWith(t, gate.credential, nil, nil)
	answerASecondPane(f)
	architect := f.spec(t, claim.RoleArchitect)
	if _, err := f.Spawn(ctx, architect); err != nil {
		t.Fatal(err)
	}
	tester := f.spec(t, claim.RoleTester)
	gate.hold()
	answered := make(chan error, 1)
	go func() { answered <- f.SlotHoldsCredential(ctx, architect.Claim, claim.RoleArchitect) }()
	testwait.Receive(t, "the slot proof's mint", gate.minting)
	gate.setLease("tester")
	launched := make(chan error, 1)
	go func() {
		_, err := f.Spawn(ctx, tester)
		launched <- err
	}()
	if err := testwait.Receive(t, "another claim's launch while the slot proof's mint is held", launched); err != nil {
		t.Fatal(err)
	}
	if got, want := readHostsToken(t, ghconfig.Dir(runtime.GHConfigDir(f.stateDir, tester.Claim), "acme")), gateToken(claim.RoleTester, "tester"); got != want {
		t.Fatalf("the tester's launch left %q, want %q", got, want)
	}
	gate.release()
	if err := testwait.Receive(t, "the slot proof's answer", answered); err != nil {
		t.Fatalf("the architect's proof = %v, want its launch's token held", err)
	}
}

// The controller pane's slot write and proof ask for its bundle by the default owner its launch
// recorded (Options.ControllerCredential), as its refresh does, never by repository. A controller
// whose project has no GitHub owner has no gh files, so the write leaves its files and the proof
// finds nothing to hold.
func TestAControllerPanesSlotCredentialUsesTheOwnerItsLaunchRecorded(t *testing.T) {
	ctx := context.Background()
	app := string(legionApp(claim.RoleController))
	var noOwner atomic.Bool
	r := &Runtime{
		stateDir: t.TempDir(),
		newGitHubBundles: appauth.BundlesOf(func(context.Context, string, claim.Role, ghrepo.Repository) (ghconfig.Bundle, error) {
			return ghconfig.Bundle{}, errors.New("the controller's bundle is not asked for by repository")
		}),
		controllerCredential: func(_ context.Context, defaultOwner string) (ghconfig.Bundle, error) {
			if noOwner.Load() {
				return ghconfig.Bundle{}, runtime.ErrNoGitHubOwner
			}
			asked := defaultOwner
			if defaultOwner == "" {
				defaultOwner = "acme"
			}
			return ghconfig.Bundle{Default: defaultOwner, Dirs: map[string]ghconfig.Rendered{
				"acme":    ghconfig.Render("read-acme-for-"+asked, app, staticCredentialExpiry),
				"sjawhar": ghconfig.Render("read-sjawhar-for-"+asked, app, staticCredentialExpiry),
			}}, nil
		},
		log:         slog.New(slog.DiscardHandler),
		tracked:     map[string]*trackedProcess{},
		writeBundle: ghconfig.WriteBundle,
	}
	controller := claim.ControllerToken("omp")
	// The launch record names the controller's window, as openPane records a launched controller.
	r.track(runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: controller, Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
	}, controllerWindow, ghrepo.Repository{}, "sjawhar", claim.RoleController)
	root := runtime.GHConfigDir(r.stateDir, controller)
	if err := r.WriteSlotCredential(ctx, controller); err != nil {
		t.Fatal(err)
	}
	if got := readHostsToken(t, ghconfig.Dir(root, "sjawhar")); got != "read-sjawhar-for-sjawhar" {
		t.Fatalf("the controller's sjawhar hosts.yml holds %q, want the bundle of the owner its launch recorded", got)
	}
	if err := r.SlotHoldsCredential(ctx, controller, claim.RoleController); err != nil {
		t.Fatalf("the controller's proof = %v, want its recorded owner's bundle held", err)
	}
	noOwner.Store(true)
	if err := r.WriteSlotCredential(ctx, controller); err != nil {
		t.Fatalf("a write for a controller with no GitHub owner = %v, want nothing written", err)
	}
	if got := readHostsToken(t, ghconfig.Dir(root, "sjawhar")); got != "read-sjawhar-for-sjawhar" {
		t.Fatalf("a write for a controller with no GitHub owner left %q", got)
	}
	if err := r.SlotHoldsCredential(ctx, controller, claim.RoleController); err != nil {
		t.Fatalf("a proof for a controller with no GitHub owner = %v, want no files to hold", err)
	}
}

func TestSlotCredentialOperationsRejectABundleForAnotherRoutedOwner(t *testing.T) {
	for _, adopted := range []bool{false, true} {
		name := "launched pane"
		if adopted {
			name = "adopted pane"
		}
		t.Run(name, func(t *testing.T) {
			var logs strings.Builder
			wrong := false
			f := newFakeServerRuntime(t, func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
				bundle, err := staticCredential(ctx, issue, role, repo)
				if wrong {
					bundle.Default = "sjawhar"
				}
				return bundle, err
			}, slog.New(slog.NewTextHandler(&logs, nil)))
			spec := f.spec(t, claim.RoleArchitect)
			loc, err := f.Spawn(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			if adopted {
				adoptAfterARestart(t, f, loc)
				f.claimRepository = func(_ context.Context, token claim.Token) (ghrepo.Repository, error) {
					if token != spec.Claim {
						t.Fatalf("repository asked for %s, want %s", token, spec.Claim)
					}
					return spec.Repository, nil
				}
			}
			wrong = true
			for _, run := range []func() error{
				func() error { return f.WriteSlotCredential(t.Context(), spec.Claim) },
				func() error { return f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role) },
			} {
				if err := run(); err == nil {
					t.Fatalf("misrouted bundle = %v, want the refresher's routed-owner refusal", err)
				}
			}
			f.refreshGitHubCredentials(t.Context())
			if failed := logLines(logs.String(), "github credential refresh failed"); len(failed) != 1 {
				t.Fatalf("refresh logs = %v, want one refresh failure", failed)
			}
			if got := readHostsToken(t, ghconfig.Dir(runtime.GHConfigDir(f.stateDir, spec.Claim), "acme")); got != staticCredentialToken(spec.Role) {
				t.Fatalf("a misrouted operation overwrote the pane's credential with %q", got)
			}
		})
	}
}

func TestASlotProofReadsTheLaunchedDirectoryAfterARenameChangesTheDefault(t *testing.T) {
	for _, pane := range []struct {
		name    string
		adopted bool
	}{
		{name: "launched"},
		{name: "adopted", adopted: true},
	} {
		t.Run(pane.name, func(t *testing.T) {
			moved := false
			credential := func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
				bundle, err := staticCredential(ctx, issue, role, repo)
				if moved {
					bundle.Default = "sjawhar"
					bundle.Pairs = []ghrepo.Rename{ghrepo.MustRename("acme/widgets", "sjawhar/widgets")}
					bundle.Dirs["acme"] = ghconfig.Render("ghs_recorded_owner_current", string(legionApp(role)), staticCredentialExpiry)
					bundle.Dirs["sjawhar"] = ghconfig.Render("ghs_new_default_current", string(legionApp(role)), staticCredentialExpiry)
				}
				return bundle, err
			}
			f := newFakeServerRuntime(t, credential, nil)
			spec := f.spec(t, claim.RoleArchitect)
			loc, err := f.Spawn(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			if pane.adopted {
				adoptAfterARestart(t, f, loc)
			}
			if err := f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role); err != nil {
				t.Fatalf("the pane could not prove its launch credential: %v", err)
			}
			root := runtime.GHConfigDir(f.stateDir, spec.Claim)
			moved = true
			// Only the new default holds its current token. The pane still reads acme, which is stale.
			if _, err := ghconfig.Write(ghconfig.Dir(root, "sjawhar"), ghconfig.Render("ghs_new_default_current", string(legionApp(spec.Role)), staticCredentialExpiry)); err != nil {
				t.Fatal(err)
			}
			if err := f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role); !errors.Is(err, runtime.ErrSlotCredentialPending) {
				t.Fatalf("a matching token in the wrong directory proved the pane: %v", err)
			}
			if err := f.WriteSlotCredential(t.Context(), spec.Claim); err != nil {
				t.Fatalf("a correctly routed renamed bundle was refused: %v", err)
			}
			if got := readHostsToken(t, ghconfig.Dir(root, "acme")); got != "ghs_recorded_owner_current" {
				t.Fatalf("the slot writer left the recorded directory on %q", got)
			}
			// A wrong token in the new default cannot invalidate the recorded directory's proof either.
			if _, err := ghconfig.Write(ghconfig.Dir(root, "sjawhar"), ghconfig.Render("ghs_wrong_directory", string(legionApp(spec.Role)), staticCredentialExpiry)); err != nil {
				t.Fatal(err)
			}
			if err := f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role); err != nil {
				t.Fatalf("the pane's recorded directory did not prove its token: %v", err)
			}
		})
	}
}

func TestATreePaneWithoutADefaultOwnerCannotProveACredential(t *testing.T) {
	for _, absent := range []string{"launch record", "bundle default", "recorded directory"} {
		t.Run(absent, func(t *testing.T) {
			broken := false
			f := newFakeServerRuntime(t, func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
				bundle, err := staticCredential(ctx, issue, role, repo)
				if broken {
					switch absent {
					case "bundle default":
						bundle.Default = ""
					case "recorded directory":
						delete(bundle.Dirs, "acme")
					}
				}
				return bundle, err
			}, nil)
			spec := f.spec(t, claim.RoleArchitect)
			loc, err := f.Spawn(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			owner := "acme"
			if absent == "launch record" {
				owner = ""
			}
			f.untrack(loc)
			// No repository means the default-owner refusal cannot be supplied by the route guard.
			f.track(loc, spec.Issue, ghrepo.Repository{}, owner, spec.Role)
			broken = true
			if err := f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role); err == nil || errors.Is(err, runtime.ErrSlotCredentialPending) {
				t.Fatalf("missing %s = %v, want a recorded-owner/directory error, never success", absent, err)
			}
		})
	}
}

func TestASlotProofRechecksAReplacedOrReleasedPane(t *testing.T) {
	for _, state := range []struct {
		name    string
		replace bool
		adopted bool
	}{
		{name: "released"},
		{name: "replaced", replace: true},
		{name: "adopted released", adopted: true},
		{name: "adopted replaced", replace: true, adopted: true},
	} {
		t.Run(state.name, func(t *testing.T) {
			gate := newMintGate(t, "first")
			f := newFakeServerRuntime(t, gate.credential, nil)
			answerASecondPane(f)
			spec := f.spec(t, claim.RoleArchitect)
			loc, err := f.Spawn(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			if state.adopted {
				adoptAfterARestart(t, f, loc)
			}
			gate.hold()
			answered := make(chan error, 1)
			go func() { answered <- f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role) }()
			testwait.Receive(t, "the proof's mint", gate.minting)
			if err := f.Release(t.Context(), runtime.Known{Claim: spec.Claim}); err != nil {
				t.Fatal(err)
			}
			if state.replace {
				gate.setLease("replacement")
				if _, err := f.Spawn(t.Context(), spec); err != nil {
					t.Fatal(err)
				}
			}
			gate.release()
			err = testwait.Receive(t, "the proof after the pane was "+state.name, answered)
			if state.replace {
				if err != nil {
					t.Fatalf("the replacement's new token was not re-read: %v", err)
				}
			} else if !errors.Is(err, runtime.ErrSlotCredentialPending) {
				t.Fatalf("a released pane proved its old token: %v", err)
			}
		})
	}
}

// adoptAfterARestart discards the launch record and adopts its locator through boot's path.
// The fake process reads the -e pairs that Spawn actually handed tmux.
func adoptAfterARestart(t *testing.T, f *fakeServerRuntime, loc runtime.Locator) {
	t.Helper()
	f.untrack(loc)
	if err := f.ReconcileOrphans(t.Context(), []runtime.Known{{Claim: loc.Claim, Locator: &loc}}, 0); err != nil {
		t.Fatal(err)
	}
	entry, ok := f.trackedClaim(loc.Claim)
	if !ok || entry.issue != "" || entry.ghDefault != "" || entry.role != "" || !entry.ghRepo.IsZero() {
		t.Fatalf("adoption retained launch metadata: %+v, watched %t", entry, ok)
	}
}

func TestAnAdoptedControllerUsesItsActualNonFirstOwner(t *testing.T) {
	var asked []string
	later := false
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.ControllerCredential = func(_ context.Context, owner string) (ghconfig.Bundle, error) {
			asked = append(asked, owner)
			selected := owner
			if selected == "" {
				selected = "sjawhar"
				if later {
					selected = "acme"
				}
			}
			app := string(legionApp(claim.RoleController))
			bundle := ghconfig.Bundle{Default: selected, Dirs: map[string]ghconfig.Rendered{
				"sjawhar": ghconfig.Render("read-sjawhar-for-"+owner, app, staticCredentialExpiry),
			}}
			if later {
				bundle.Dirs["acme"] = ghconfig.Render("read-acme-for-"+owner, app, staticCredentialExpiry)
			}
			return bundle, nil
		}
	})
	spec := controllerSpec(t, "omp")
	loc, err := f.Spawn(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	later = true // The project gained an owner that now sorts before the actual launch owner.
	adoptAfterARestart(t, f, loc)
	asked = nil
	if err := f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role); !errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("the adopted controller did not ask by its actual owner: %v", err)
	}
	if err := f.WriteSlotCredential(t.Context(), spec.Claim); err != nil {
		t.Fatal(err)
	}
	if err := f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 3 {
		t.Fatalf("controller bundle requests = %v, want three actual-owner requests", asked)
	}
	for _, owner := range asked {
		if owner != "sjawhar" {
			t.Fatalf("controller asked for %q, not the actual non-first owner", owner)
		}
	}
	if got := readHostsToken(t, ghconfig.Dir(runtime.GHConfigDir(f.stateDir, spec.Claim), "sjawhar")); got != "read-sjawhar-for-sjawhar" {
		t.Fatalf("the adopted controller's actual directory holds %q", got)
	}
}

func TestAnAdoptedOwnerlessControllerNeedsNoCredential(t *testing.T) {
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.ControllerCredential = func(context.Context, string) (ghconfig.Bundle, error) {
			return ghconfig.Bundle{}, runtime.ErrNoGitHubOwner
		}
	})
	spec := controllerSpec(t, "omp")
	loc, err := f.Spawn(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	adoptAfterARestart(t, f, loc)
	if err := f.WriteSlotCredential(t.Context(), spec.Claim); err != nil {
		t.Fatal(err)
	}
	if err := f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role); err != nil {
		t.Fatal(err)
	}
	if entries := ghDirEntries(t, runtime.GHConfigDir(f.stateDir, spec.Claim)); len(entries) != 0 {
		t.Fatalf("an adopted ownerless controller gained gh files: %v", entries)
	}
}

func TestAnAdoptedSlotProofRefusesMissingOrInvalidProcessMetadata(t *testing.T) {
	for _, state := range []string{"missing variable", "empty variable", "empty environment", "duplicate variable", "foreign root", "nested owner", "root only", "missing owner directory", "environment read failure", "stat read failure", "malformed stat", "gone process", "reused pid", "reused pid with unreadable environment"} {
		t.Run(state, func(t *testing.T) {
			f := newFakeServerRuntime(t, staticCredential, nil)
			spec := f.spec(t, claim.RoleArchitect)
			loc, err := f.Spawn(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			adoptAfterARestart(t, f, loc)
			readProc := f.readProc
			unreadable := errors.New("the process metadata cannot be read")
			root := runtime.GHConfigDir(f.stateDir, spec.Claim)
			f.readProc = func(path string) ([]byte, error) {
				if path == "/proc/4242/environ" {
					switch state {
					case "missing variable":
						return []byte("OTHER=value\x00"), nil
					case "empty variable":
						return []byte("GH_CONFIG_DIR=\x00"), nil
					case "empty environment":
						return nil, nil
					case "duplicate variable":
						return []byte("GH_CONFIG_DIR=" + ghconfig.Dir(root, "acme") + "\x00GH_CONFIG_DIR=" + ghconfig.Dir(root, "sjawhar") + "\x00"), nil
					case "foreign root":
						return []byte("GH_CONFIG_DIR=" + ghconfig.Dir(root+"-other", "acme") + "\x00"), nil
					case "nested owner":
						return []byte("GH_CONFIG_DIR=" + filepath.Join(root, "acme", "nested") + "\x00"), nil
					case "root only":
						return []byte("GH_CONFIG_DIR=" + root + "\x00"), nil
					case "missing owner directory":
						return []byte("GH_CONFIG_DIR=" + ghconfig.Dir(root, "unserved") + "\x00"), nil
					case "environment read failure", "reused pid with unreadable environment":
						return nil, unreadable
					case "gone process":
						return nil, os.ErrNotExist
					}
				}
				if path == "/proc/4242/stat" {
					switch state {
					case "stat read failure":
						return nil, unreadable
					case "malformed stat":
						return []byte("not a stat line"), nil
					case "reused pid", "reused pid with unreadable environment":
						return []byte("4242 (sh) " + strings.Replace(statTail, "1234567", "1234568", 1)), nil
					}
				}
				return readProc(path)
			}
			err = f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role)
			if state == "gone process" || state == "reused pid" || state == "reused pid with unreadable environment" {
				if !errors.Is(err, runtime.ErrSlotCredentialPending) || errors.Is(err, runtime.ErrAwaitsPodUpdate) {
					t.Fatalf("%s proof = %v, want pending", state, err)
				}
			} else if err == nil || errors.Is(err, runtime.ErrSlotCredentialPending) || errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Fatalf("%s proof = %v, want a metadata or directory error", state, err)
			}
			if (state == "environment read failure" || state == "stat read failure") && !errors.Is(err, unreadable) {
				t.Fatalf("%s hid the read failure: %v", state, err)
			}
		})
	}
}

func TestAnAdoptedControllerChecksItsIncarnationAfterAnEnvironmentReadFailure(t *testing.T) {
	for _, state := range []string{"current pid", "reused pid", "gone process"} {
		t.Run(state, func(t *testing.T) {
			f := newFakeServerRuntime(t, staticCredential, nil)
			spec := controllerSpec(t, "omp")
			loc, err := f.Spawn(t.Context(), spec)
			if err != nil {
				t.Fatal(err)
			}
			adoptAfterARestart(t, f, loc)
			readProc := f.readProc
			f.readProc = func(path string) ([]byte, error) {
				if path == "/proc/4242/environ" {
					return nil, os.ErrPermission
				}
				if path == "/proc/4242/stat" {
					switch state {
					case "reused pid":
						return []byte("4242 (sh) " + strings.Replace(statTail, "1234567", "1234568", 1)), nil
					case "gone process":
						return nil, os.ErrNotExist
					}
				}
				return readProc(path)
			}
			for _, operation := range []struct {
				name string
				run  func() error
			}{
				{name: "write", run: func() error { return f.WriteSlotCredential(t.Context(), spec.Claim) }},
				{name: "proof", run: func() error { return f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role) }},
			} {
				t.Run(operation.name, func(t *testing.T) {
					err := operation.run()
					if state == "current pid" {
						if !errors.Is(err, os.ErrPermission) || errors.Is(err, runtime.ErrSlotCredentialPending) || errors.Is(err, runtime.ErrAwaitsPodUpdate) {
							t.Fatalf("the current process's environment read failure = %v, want the permission error", err)
						}
					} else if !errors.Is(err, runtime.ErrSlotCredentialPending) || errors.Is(err, os.ErrPermission) || errors.Is(err, runtime.ErrAwaitsPodUpdate) {
						t.Fatalf("the stale process's environment read failure = %v, want pending", err)
					}
				})
			}
		})
	}
}

func TestAnAdoptedSlotProofRechecksTheProcessAfterMinting(t *testing.T) {
	gate := newMintGate(t, "first")
	f := newFakeServerRuntime(t, gate.credential, nil)
	spec := f.spec(t, claim.RoleArchitect)
	loc, err := f.Spawn(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	adoptAfterARestart(t, f, loc)
	gate.hold()
	answered := make(chan error, 1)
	go func() { answered <- f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role) }()
	testwait.Receive(t, "the adopted proof's mint", gate.minting)
	readProc := f.readProc
	f.readProc = func(path string) ([]byte, error) {
		if path == "/proc/4242/stat" {
			return []byte("4242 (sh) " + strings.Replace(statTail, "1234567", "1234568", 1)), nil
		}
		return readProc(path)
	}
	gate.release()
	if err := testwait.Receive(t, "the proof after pid reuse", answered); !errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("a replaced process proved the old files: %v", err)
	}
}

func TestAnAdoptedPaneWithoutAGitHubSourceNeedsNoCredential(t *testing.T) {
	f := newFakeServerRuntime(t, nil, nil)
	spec := f.spec(t, claim.RoleArchitect)
	loc, err := f.Spawn(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	adoptAfterARestart(t, f, loc)
	f.readProc = func(string) ([]byte, error) {
		t.Fatal("a runtime without a GitHub source read process metadata for a credential")
		return nil, os.ErrPermission
	}
	if err := f.WriteSlotCredential(t.Context(), spec.Claim); err != nil {
		t.Fatal(err)
	}
	if err := f.SlotHoldsCredential(t.Context(), spec.Claim, spec.Role); err != nil {
		t.Fatal(err)
	}
}
