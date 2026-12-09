package sandbox

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestAnOwnersSlotWritesAndProvesTheAppOfItsStep(t *testing.T) {
	t.Parallel()
	active := new(atomic.Bool)
	projected := new(atomic.Bool)
	proofs := new(atomic.Int32)
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
		o.ActsAs = func(_ context.Context, token claim.Token) (claim.Role, bool, error) {
			return claim.RoleImplementer, token == rootToken && active.Load(), nil
		}
	}), func(g *rig, _ *Options) {
		g.credentialProof = func(token claim.Token, command shimwire.LauncherCredentialCheck) shimwire.LauncherCredentialCheckResult {
			proofs.Add(1)
			want := "ghs_review_current"
			if active.Load() {
				want = "ghs_implement_current"
			}
			return shimwire.LauncherCredentialCheckResult{ID: command.ID, OK: token == rootToken && projected.Load() && command.HostsFile == "sjawhar/hosts.yml" && command.TokenDigest == shimwire.GitHubTokenDigest(want)}
		}
	})
	loc := g.spawn(rootSpec(t))
	name := loc.Sandbox.Name
	if got := slotHostsToken(t, g, name, claim.RoleArchitect); got != "ghs_review_current" {
		t.Fatalf("owner's own App = %q", got)
	}
	active.Store(true)
	if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
		t.Fatal(err)
	}
	if got := slotHostsToken(t, g, name, claim.RoleArchitect); got != "ghs_implement_current" {
		t.Fatalf("owner step's App = %q", got)
	}
	if err := g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleImplementer); !errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("unprojected Secret passed proof: %v", err)
	}
	if proofs.Load() != 1 {
		t.Fatalf("got %d live launcher proofs, want one", proofs.Load())
	}
	projected.Store(true)
	if err := g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleImplementer); err != nil {
		t.Fatalf("projected credential refused: %v", err)
	}
	active.Store(false)
	if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
		t.Fatal(err)
	}
	if got := slotHostsToken(t, g, name, claim.RoleArchitect); got != "ghs_review_current" {
		t.Fatalf("restored App = %q", got)
	}
	if err := g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleArchitect); err != nil {
		t.Fatalf("restored credential refused: %v", err)
	}
}

func TestASlotCredentialProofDoesNotTrustASecretHoldingAnotherToken(t *testing.T) {
	t.Parallel()
	proofs := new(atomic.Int32)
	g := newRig(t, nil, withOptions(func(o *Options) { o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current")) }), func(g *rig, _ *Options) {
		g.credentialProof = func(_ claim.Token, command shimwire.LauncherCredentialCheck) shimwire.LauncherCredentialCheckResult {
			proofs.Add(1)
			return shimwire.LauncherCredentialCheckResult{ID: command.ID, OK: true}
		}
	})
	name := g.spawn(rootSpec(t)).Sandbox.Name
	editSecret(g, roleSecretName(name, claim.RoleArchitect), func(secret *corev1.Secret) {
		secret.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("another-fixture-token"))
	})
	if err := g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleArchitect); !errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("stale Secret proof = %v", err)
	}
	if proofs.Load() != 0 {
		t.Fatalf("sent %d proofs of a token the writer did not project", proofs.Load())
	}
}

func TestALegacyLauncherRefusesCredentialProofFrames(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) { o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current")) }), func(g *rig, _ *Options) { g.legacyCredentialHello = true })
	loc := g.spawn(rootSpec(t))
	if err := g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleArchitect); !errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Fatalf("old launcher proof = %v, want pod-update wait", err)
	}
	pod, checks, err := g.r.SlotChecksCredential(testTree, claim.Agent(claim.RoleArchitect))
	if err != nil || checks || pod != loc.Sandbox.PodUID {
		t.Fatalf("old launcher capability = %q,%t,%v", pod, checks, err)
	}
	for _, frame := range g.sent(rootToken) {
		if _, sent := frame.(shimwire.LauncherCredentialCheck); sent {
			t.Fatal("sent an unnegotiated frame to the old launcher")
		}
	}
}

func TestACapableLauncherDisconnectBetweenDiscoveryAndProofStaysPending(t *testing.T) {
	t.Parallel()
	for _, replace := range []bool{false, true} {
		name := "disconnected"
		if replace {
			name = "replaced"
		}
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
			}))
			loc := g.spawn(rootSpec(t))
			if err := g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleArchitect); err != nil {
				t.Fatal(err)
			}
			pod, uid, err := g.r.slotPod(rootToken)
			if err != nil || pod == nil {
				t.Fatalf("slot pod = %v, %v", pod, err)
			}
			session := g.r.launchers.credentialChecker(rootToken, loc.Sandbox.PodUID)
			if session == nil || !session.checksCredential() {
				t.Fatal("the launcher did not advertise a live credential check")
			}
			if replace {
				g.connectRunning(rootToken, 1)
			} else {
				session.close()
			}
			if session.checksCredential() {
				t.Fatal("the old disconnected session can still authorize an App switch")
			}
			// Resume the same proof after connection discovery, without selecting a successor.
			err = g.r.slotHoldsCredential(g.ctx, rootToken, claim.RoleArchitect, pod, uid, session)
			if !errors.Is(err, runtime.ErrSlotCredentialPending) || errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Fatalf("%s capable launcher proof = %v, want pending, not a pod update", name, err)
			}
			checks := 0
			for _, frame := range g.sent(rootToken) {
				if _, ok := frame.(shimwire.LauncherCredentialCheck); ok {
					checks++
				}
			}
			if checks != 1 {
				t.Fatalf("received %d checks, want only the initial proof and none on a successor", checks)
			}
			if !replace {
				if _, capable, err := g.r.SlotChecksCredential(testTree, claim.Agent(claim.RoleArchitect)); err != nil || capable {
					t.Fatalf("disconnected capability = %t, %v", capable, err)
				}
			}
		})
	}
}

func TestAnArchitectSlotKeepsItsAppWithoutACheckingLauncher(t *testing.T) {
	t.Parallel()
	for _, legacy := range []bool{true, false} {
		name := "no session"
		if legacy {
			name = "legacy launcher"
		}
		t.Run(name, func(t *testing.T) {
			active := new(atomic.Bool)
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
				o.ActsAs = func(_ context.Context, token claim.Token) (claim.Role, bool, error) {
					return claim.RoleImplementer, token == rootToken && active.Load(), nil
				}
			}), func(g *rig, _ *Options) { g.legacyCredentialHello = legacy })
			spec := rootSpec(t)
			loc := g.spawn(spec)
			if !legacy {
				session := g.r.launchers.credentialChecker(rootToken, loc.Sandbox.PodUID)
				if session == nil {
					t.Fatal("the initial launch connected no launcher")
				}
				session.close()
			}
			active.Store(true)
			if pod, checks, err := g.r.SlotChecksCredential(testTree, claim.Agent(claim.RoleArchitect)); err != nil || checks || pod != loc.Sandbox.PodUID {
				t.Fatalf("capability = %q,%t,%v, want the live pod without credential checks", pod, checks, err)
			}
			l, err := g.r.prepare(spec)
			if err != nil {
				t.Fatal(err)
			}
			bundles, err := g.r.gitHubBundles(g.ctx, &l)
			if err != nil {
				t.Fatal(err)
			}
			bundle := bundles[claim.RoleArchitect]
			if got, err := ghconfig.TokenFromHosts([]byte(bundle.Dirs[bundle.Default].Hosts)); err != nil || got != "ghs_review_current" {
				t.Fatalf("pod build chose %q (%v), want the architect's App", got, err)
			}
			for _, write := range []struct {
				name string
				run  func() error
			}{
				{"public write", func() error { return g.r.WriteSlotCredential(g.ctx, rootToken) }},
				{"refresh", func() error { g.r.refreshGitHubCredentials(g.ctx); return nil }},
			} {
				editSecret(g, roleSecretName(loc.Sandbox.Name, claim.RoleArchitect), func(secret *corev1.Secret) {
					secret.Data[GitHubHostsKey("sjawhar")] = []byte(ghconfig.Hosts("ghs_stale"))
				})
				if err := write.run(); err != nil {
					t.Fatalf("%s: %v", write.name, err)
				}
				if got := slotHostsToken(t, g, loc.Sandbox.Name, claim.RoleArchitect); got != "ghs_review_current" {
					t.Fatalf("%s left %q, want the architect's App", write.name, got)
				}
			}
		})
	}
}

func TestASlotWriteReturnsItsActReadFailure(t *testing.T) {
	t.Parallel()
	failed := new(atomic.Bool)
	unavailable := errors.New("the owner's current work could not be read")
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
		o.ActsAs = func(_ context.Context, _ claim.Token) (claim.Role, bool, error) {
			if failed.Load() {
				return "", false, unavailable
			}
			return "", false, nil
		}
	}))
	g.spawn(rootSpec(t))
	failed.Store(true)
	if err := g.r.WriteSlotCredential(g.ctx, rootToken); !errors.Is(err, unavailable) || errors.Is(err, runtime.ErrAwaitsPodUpdate) {
		t.Fatalf("failed act read = %v, want the actual read failure", err)
	}
}

func TestSlotCredentialOperationsReturnTheSandboxDecodeError(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
	}))
	if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
		t.Fatalf("write with no Sandbox: %v", err)
	}
	if err := g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleArchitect); !errors.Is(err, runtime.ErrSlotCredentialPending) {
		t.Fatalf("proof with no Sandbox = %v, want pending", err)
	}
	if pod, checks, err := g.r.SlotChecksCredential(testTree, claim.Agent(claim.RoleArchitect)); err != nil || pod != "" || checks {
		t.Fatalf("capability with no Sandbox = %q, %t, %v", pod, checks, err)
	}

	name := SandboxName(rootToken)
	bad := &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": name, "namespace": g.r.namespace},
		"spec":     "not a sandbox spec",
	}}
	if err := g.r.sandboxes.GetStore().Add(bad); err != nil {
		t.Fatalf("seed a Sandbox that cannot be decoded: %v", err)
	}
	_, want := g.r.storedSandbox(name)
	if want == nil {
		t.Fatal("the malformed Sandbox decoded successfully")
	}
	for _, operation := range []struct {
		name string
		run  func() error
	}{
		{"write", func() error { return g.r.WriteSlotCredential(g.ctx, rootToken) }},
		{"proof", func() error { return g.r.SlotHoldsCredential(g.ctx, rootToken, claim.RoleArchitect) }},
		{"capability", func() error {
			_, _, err := g.r.SlotChecksCredential(testTree, claim.Agent(claim.RoleArchitect))
			return err
		}},
	} {
		t.Run(operation.name, func(t *testing.T) {
			err := operation.run()
			if err == nil || err.Error() != want.Error() {
				t.Fatalf("unreadable Sandbox = %v, want %v", err, want)
			}
			if errors.Is(err, runtime.ErrSlotCredentialPending) || errors.Is(err, runtime.ErrAwaitsPodUpdate) {
				t.Fatalf("Sandbox decode error hidden as a wait: %v", err)
			}
		})
	}
}

// The writes run in a synctest bubble so Wait reaches each blocked consumer without a wall-clock
// delay. The rig's stores and clients are set up before the bubble.
func TestSlotCredentialWritersWaitForTheLastLaunchAndCanBeCanceled(t *testing.T) {
	t.Parallel()
	active := new(atomic.Bool)
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
		o.ActsAs = func(_ context.Context, token claim.Token) (claim.Role, bool, error) {
			return claim.RoleImplementer, token == rootToken && active.Load(), nil
		}
	}))
	name := g.spawn(rootSpec(t)).Sandbox.Name
	active.Store(true)
	synctest.Test(t, func(t *testing.T) {
		life, stop := context.WithCancel(context.Background())
		defer stop()
		key := slotKey{sandbox: name, slot: claim.Agent(claim.RoleArchitect)}
		first, err := g.r.markSlotLaunch(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		releaseFirst := sync.OnceFunc(first)
		defer releaseFirst()
		last, err := g.r.markSlotLaunch(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		releaseLast := sync.OnceFunc(last)
		ctx, cancel := context.WithCancel(life)
		defer func() {
			stop()
			cancel()
			releaseLast()
			releaseFirst()
			synctest.Wait()
		}()
		canceled, written := make(chan error, 1), make(chan error, 1)
		go func() { canceled <- g.r.WriteSlotCredential(ctx, rootToken) }()
		go func() { written <- g.r.WriteSlotCredential(life, rootToken) }()
		synctest.Wait()
		releaseFirst()
		synctest.Wait()
		select {
		case err := <-written:
			t.Fatalf("write ended before the last launch: %v", err)
		default:
		}
		cancel()
		synctest.Wait()
		select {
		case err := <-canceled:
			if !errors.Is(err, context.Canceled) || !errors.Is(err, runtime.ErrSlotCredentialPending) {
				t.Fatalf("canceled launch wait = %v", err)
			}
		default:
			t.Fatal("the writer ignored cancellation while waiting for a launch")
		}
		if got := slotHostsToken(t, g, name, claim.RoleArchitect); got != "ghs_review_current" {
			t.Fatalf("a waiting writer changed the slot to %q", got)
		}
		releaseLast()
		synctest.Wait()
		select {
		case err := <-written:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("the writer did not resume after the last launch ended")
		}
		if got := slotHostsToken(t, g, name, claim.RoleArchitect); got != "ghs_implement_current" {
			t.Fatalf("the released writer left %q", got)
		}

		next, err := g.r.markSlotLaunch(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		releaseNext := sync.OnceFunc(next)
		defer func() {
			stop()
			releaseNext()
			synctest.Wait()
		}()
		active.Store(false)
		go func() { written <- g.r.WriteSlotCredential(life, rootToken) }()
		synctest.Wait()
		select {
		case err := <-written:
			t.Fatalf("write crossed a later launch: %v", err)
		default:
		}
		releaseNext()
		synctest.Wait()
		select {
		case err := <-written:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("the writer did not resume after the later launch")
		}
		if got := slotHostsToken(t, g, name, claim.RoleArchitect); got != "ghs_review_current" {
			t.Fatalf("the later writer left %q", got)
		}
	})
}

func TestSlotCredentialWritersWaitForAnUpdateAndCanBeCanceled(t *testing.T) {
	t.Parallel()
	active := new(atomic.Bool)
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
		o.ActsAs = func(_ context.Context, token claim.Token) (claim.Role, bool, error) {
			return claim.RoleImplementer, token == rootToken && active.Load(), nil
		}
	}))
	name := g.spawn(rootSpec(t)).Sandbox.Name
	active.Store(true)
	synctest.Test(t, func(t *testing.T) {
		life, stop := context.WithCancel(context.Background())
		entered, hold := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(hold) })
		var held atomic.Bool
		g.kube.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
			secret := action.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
			if secret.Name == roleSecretName(name, claim.RoleArchitect) && held.CompareAndSwap(false, true) {
				close(entered)
				<-hold
			}
			return false, nil, nil
		})
		ctx, cancel := context.WithCancel(life)
		defer func() {
			stop()
			cancel()
			release()
			synctest.Wait()
		}()
		updating := make(chan error, 1)
		go func() { updating <- g.r.WriteSlotCredential(life, rootToken) }()
		synctest.Wait()
		select {
		case <-entered:
		default:
			t.Fatal("the first writer did not reach its Secret update")
		}
		canceled, written := make(chan error, 1), make(chan error, 1)
		go func() { canceled <- g.r.WriteSlotCredential(ctx, rootToken) }()
		go func() { written <- g.r.WriteSlotCredential(life, rootToken) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-canceled:
			if !errors.Is(err, context.Canceled) || !errors.Is(err, runtime.ErrSlotCredentialPending) {
				t.Fatalf("canceled update wait = %v", err)
			}
		default:
			t.Fatal("the writer ignored cancellation while waiting for an update")
		}
		select {
		case err := <-written:
			t.Fatalf("a second writer ended while the update was in flight: %v", err)
		default:
		}
		active.Store(false)
		release()
		synctest.Wait()
		for _, result := range []<-chan error{updating, written} {
			select {
			case err := <-result:
				if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal("a writer did not finish after the in-flight update")
			}
		}
		if got := slotHostsToken(t, g, name, claim.RoleArchitect); got != "ghs_review_current" {
			t.Fatalf("the waiting writer did not re-read the App after the update: %q", got)
		}
	})
}

// The controller's slot proof asks for its bundle by the owner its Secret records
// (Options.ControllerCredential), as its writer and its refresh ask, never by repository. Each
// rendered token names the owner it was asked for, so a proof that asked for another owner reads
// the Secret's token as another one.
func TestAControllerSlotProofAsksForTheOwnerItsSecretRecords(t *testing.T) {
	t.Parallel()
	app := string(appOf(t, claim.RoleController))
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			if role == claim.RoleController {
				return ghconfig.Bundle{}, errors.New("the controller's bundle is not asked for by repository")
			}
			return namedAppBundle("current")(ctx, issue, role, repo)
		})
		o.ControllerCredential = func(_ context.Context, defaultOwner string) (ghconfig.Bundle, error) {
			asked := defaultOwner
			if defaultOwner == "" {
				defaultOwner = "sjawhar"
			}
			return ghconfig.Bundle{Default: defaultOwner, Dirs: map[string]ghconfig.Rendered{
				"sjawhar": ghconfig.Render("ghs_review_read_sjawhar_for_"+asked, app, staticCredentialExpiry),
			}}, nil
		}
	}))
	name := g.spawn(controllerSpec(t)).Sandbox.Name
	if err := g.r.WriteSlotCredential(g.ctx, controllerToken); err != nil {
		t.Fatal(err)
	}
	if got := slotHostsToken(t, g, name, claim.RoleController); got != "ghs_review_read_sjawhar_for_sjawhar" {
		t.Fatalf("the controller's write left %q, want the bundle of the owner its Secret records", got)
	}
	if err := g.r.SlotHoldsCredential(g.ctx, controllerToken, claim.RoleController); err != nil {
		t.Fatalf("the controller's proof = %v, want its recorded owner's bundle held", err)
	}
}

// Options.Project is the legion.dev/project label's value, which may carry characters a claim
// token drops. A pod's build, a slot write and the capability read name the slot's claim from
// claim.ProjectToken of it, as the launcher's hello does.
func TestSlotCredentialOperationsNameTheClaimOfAProjectItsTokenNormalizes(t *testing.T) {
	t.Parallel()
	dashed := "s4a-dashed-project"
	normalized, err := claim.ProjectToken(dashed)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(normalized, testTree, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	active := new(atomic.Bool)
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Project = dashed
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
		o.ActsAs = func(_ context.Context, asked claim.Token) (claim.Role, bool, error) {
			return claim.RoleImplementer, asked == token && active.Load(), nil
		}
	}))
	spec := testSpec(t, token, claim.RoleArchitect, testTree)
	spec.Project = normalized
	loc := g.spawn(spec)
	name := loc.Sandbox.Name
	if pod, checks, err := g.r.SlotChecksCredential(testTree, claim.Agent(claim.RoleArchitect)); err != nil || !checks || pod != loc.Sandbox.PodUID {
		t.Fatalf("capability = %q, %t, %v; want pod %s whose launcher checks", pod, checks, err, loc.Sandbox.PodUID)
	}
	active.Store(true)
	if err := g.r.WriteSlotCredential(g.ctx, token); err != nil {
		t.Fatal(err)
	}
	if got := slotHostsToken(t, g, name, claim.RoleArchitect); got != "ghs_implement_current" {
		t.Fatalf("the slot write left %q, want the App ActsAs names for the normalized claim", got)
	}
	if err := g.r.SlotHoldsCredential(g.ctx, token, claim.RoleImplementer); err != nil {
		t.Fatalf("proof = %v, want the written App held", err)
	}
}

func TestASlotWriteOvertakenByARealLaunchRereadsTheCredential(t *testing.T) {
	t.Parallel()
	var g *rig
	lease, overtake, launched := "initial", false, false
	next := rootSpec(t)
	next.Generation++
	g = newRig(t, nil, withWaitsToTheDeadline(), withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			bundle, err := namedAppBundle(lease)(ctx, issue, role, repo)
			if overtake && role == claim.RoleArchitect {
				overtake = false
				lease = "launch"
				g.spawn(next)
				launched = true
			}
			return bundle, err
		})
	}))
	loc := g.spawn(rootSpec(t))
	lease, overtake = "slot-write", true
	if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
		t.Fatal(err)
	}
	if !launched {
		t.Fatal("the launch did not overtake the public writer's mint")
	}
	start := lastStart(t, g, rootToken)
	if start.Generation != next.Generation || start.GitHubCredential == nil ||
		start.GitHubCredential.TokenDigest != shimwire.GitHubTokenDigest("ghs_review_launch") {
		t.Fatalf("the real launch named %+v", start)
	}
	if got := slotHostsToken(t, g, loc.Sandbox.Name, claim.RoleArchitect); got != "ghs_review_launch" {
		t.Fatalf("the overtaken writer left %q over the launch's credential", got)
	}
}

func TestSlotCredentialProofBoundsTreeAndControllerMints(t *testing.T) {
	t.Parallel()
	for _, controller := range []bool{false, true} {
		name := "tree"
		if controller {
			name = "controller"
		}
		t.Run(name, func(t *testing.T) {
			armed := new(atomic.Bool)
			refused := errors.New("the credential source refused the mint")
			var fail atomic.Bool
			mint := func(ctx context.Context) error {
				if !armed.Load() {
					return nil
				}
				if fail.Load() {
					return refused
				}
				if _, bounded := ctx.Deadline(); !bounded {
					return errors.New("the mint has no deadline")
				}
				<-ctx.Done()
				return ctx.Err()
			}
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
					if err := mint(ctx); err != nil {
						return ghconfig.Bundle{}, err
					}
					return namedAppBundle("current")(ctx, issue, role, repo)
				})
				o.ControllerCredential = func(ctx context.Context, owner string) (ghconfig.Bundle, error) {
					if err := mint(ctx); err != nil {
						return ghconfig.Bundle{}, err
					}
					return staticControllerCredential(ctx, owner)
				}
			}))
			spec := rootSpec(t)
			if controller {
				spec = controllerSpec(t)
			}
			g.spawn(spec)
			armed.Store(true)
			fail.Store(true)
			if err := g.r.SlotHoldsCredential(g.ctx, spec.Claim, spec.Role); !errors.Is(err, refused) {
				t.Fatalf("mint failure = %v, want the source's error", err)
			}
			fail.Store(false)
			synctest.Test(t, func(t *testing.T) {
				started := time.Now()
				err := g.r.SlotHoldsCredential(context.Background(), spec.Claim, spec.Role)
				if !errors.Is(err, context.DeadlineExceeded) || time.Since(started) != apiTimeout {
					t.Fatalf("mint ended after %s with %v, want its %s API bound", time.Since(started), err, apiTimeout)
				}
			})
		})
	}
}

func TestSlotCredentialProofChecksRecordedOwnerBeforeMinting(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"foreign Secret", "missing default", "empty tree default", "empty controller default"} {
		t.Run(state, func(t *testing.T) {
			var mints, proofs atomic.Int32
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
					mints.Add(1)
					return namedAppBundle("current")(ctx, issue, role, repo)
				})
				o.ControllerCredential = func(ctx context.Context, owner string) (ghconfig.Bundle, error) {
					mints.Add(1)
					return staticControllerCredential(ctx, owner)
				}
			}), func(g *rig, _ *Options) {
				g.credentialProof = func(_ claim.Token, command shimwire.LauncherCredentialCheck) shimwire.LauncherCredentialCheckResult {
					proofs.Add(1)
					return shimwire.LauncherCredentialCheckResult{ID: command.ID, OK: true}
				}
			})
			spec := rootSpec(t)
			if state == "empty controller default" {
				spec = controllerSpec(t)
			}
			loc := g.spawn(spec)
			editSecret(g, roleSecretName(loc.Sandbox.Name, spec.Role), func(secret *corev1.Secret) {
				switch state {
				case "foreign Secret":
					secret.OwnerReferences[0].UID = "another-sandbox"
				case "missing default":
					delete(secret.Data, GitHubDefaultKey)
				default:
					secret.Data[GitHubDefaultKey] = nil
				}
			})
			mints.Store(0)
			for _, run := range []func() error{
				func() error { return g.r.SlotHoldsCredential(g.ctx, spec.Claim, spec.Role) },
				func() error { return g.r.WriteSlotCredential(g.ctx, spec.Claim) },
			} {
				err := run()
				switch state {
				case "empty controller default":
					if err != nil {
						t.Fatalf("ownerless controller = %v, want no-op", err)
					}
				case "foreign Secret":
					if !errors.Is(err, errSecretNotOwned) {
						t.Fatalf("foreign Secret = %v", err)
					}
				default:
					if err == nil || errors.Is(err, runtime.ErrSlotCredentialPending) || errors.Is(err, runtime.ErrAwaitsPodUpdate) {
						t.Fatalf("ownerless tree slot = %v, want the recorded-owner error, not a wait", err)
					}
				}
			}
			if mints.Load() != 0 || proofs.Load() != 0 {
				t.Fatalf("invalid or empty owner made %d mints and %d projection checks", mints.Load(), proofs.Load())
			}
		})
	}
}

func TestANewPodsArchitectBundleDoesNotTrustTheOldPodsLauncher(t *testing.T) {
	t.Parallel()
	active := new(atomic.Bool)
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
		o.ActsAs = func(_ context.Context, token claim.Token) (claim.Role, bool, error) {
			return claim.RoleImplementer, token == rootToken && active.Load(), nil
		}
	}))
	spec := rootSpec(t)
	loc := g.spawn(spec)
	active.Store(true)
	if err := g.r.WriteSlotCredential(g.ctx, rootToken); err != nil {
		t.Fatal(err)
	}
	if got := slotHostsToken(t, g, loc.Sandbox.Name, claim.RoleArchitect); got != "ghs_implement_current" {
		t.Fatalf("the connected launcher's slot holds %q, want the acting App", got)
	}
	l, err := g.r.prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	bundles, err := g.r.gitHubBundles(g.ctx, &l)
	if err != nil {
		t.Fatal(err)
	}
	bundle := bundles[claim.RoleArchitect]
	if got, err := ghconfig.TokenFromHosts([]byte(bundle.Dirs[bundle.Default].Hosts)); err != nil || got != "ghs_review_current" {
		t.Fatalf("the replacement's architect bundle holds %q (%v), want the architect's App until its own launcher connects", got, err)
	}
}

func TestASlotWriterWaitsForARealRefreshAndRereadsItsApp(t *testing.T) {
	t.Parallel()
	active := new(atomic.Bool)
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.GitHubBundles = appauth.BundlesOf(namedAppBundle("current"))
		o.ActsAs = func(_ context.Context, token claim.Token) (claim.Role, bool, error) {
			return claim.RoleImplementer, token == rootToken && active.Load(), nil
		}
	}))
	name := g.spawn(rootSpec(t)).Sandbox.Name
	active.Store(true)
	synctest.Test(t, func(t *testing.T) {
		entered, hold := make(chan struct{}), make(chan struct{})
		release := sync.OnceFunc(func() { close(hold) })
		var held atomic.Bool
		g.kube.PrependReactor("update", "secrets", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
			secret := action.(k8stesting.UpdateAction).GetObject().(*corev1.Secret)
			if secret.Name == roleSecretName(name, claim.RoleArchitect) && held.CompareAndSwap(false, true) {
				close(entered)
				<-hold
			}
			return false, nil, nil
		})
		life, stop := context.WithCancel(context.Background())
		defer func() {
			stop()
			release()
			synctest.Wait()
		}()
		refreshed := make(chan struct{})
		go func() {
			g.r.refreshGitHubCredentials(life)
			close(refreshed)
		}()
		synctest.Wait()
		select {
		case <-entered:
		default:
			t.Fatal("the refresher did not reach its slot Secret update")
		}
		written := make(chan error, 1)
		go func() { written <- g.r.WriteSlotCredential(life, rootToken) }()
		synctest.Wait()
		select {
		case err := <-written:
			t.Fatalf("the public writer crossed a refresh still updating its Secret: %v", err)
		default:
		}
		active.Store(false)
		release()
		synctest.Wait()
		select {
		case <-refreshed:
		default:
			t.Fatal("the refresher did not finish")
		}
		select {
		case err := <-written:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("the public writer did not resume after the refresh")
		}
		if got := slotHostsToken(t, g, name, claim.RoleArchitect); got != "ghs_review_current" {
			t.Fatalf("the waiting writer did not re-read the App: %q", got)
		}
	})
}
