package tmux

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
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
	r.track(runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: controller, Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
	}, "", ghrepo.Repository{}, "sjawhar", claim.RoleController)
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
