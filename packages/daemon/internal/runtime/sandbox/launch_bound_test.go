package sandbox

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestALaunchTryEndsAtItsBoundNamingIt(t *testing.T) {
	t.Parallel()
	for name, launch := range map[string]func(g *rig, spec runtime.SpawnSpec) error{
		"Spawn": func(g *rig, spec runtime.SpawnSpec) error {
			_, err := g.r.Spawn(g.ctx, spec)
			return err
		},
		"Resume": func(g *rig, spec runtime.SpawnSpec) error {
			spec.ResumeSessionFile = resumeSession
			_, err := g.r.Resume(g.ctx, nil, spec)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			g.autoStart.Store(false)
			spec := workerSpec(t)
			awaitingItsRoleLauncher(t, g, spec)
			g.r.launchBound = 500 * time.Millisecond

			err := launch(g, spec)

			want := "wait for its role launcher: context deadline exceeded (the launch try's bound of 500ms ran out)"
			if err == nil || !strings.Contains(err.Error(), want) || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s = %v, want %q", name, err, want)
			}
			if g.ctx.Err() != nil {
				t.Fatalf("the caller's context ended with the try: %v", g.ctx.Err())
			}
		})
	}
}

func awaitingItsRoleLauncher(t *testing.T, g *rig, spec runtime.SpawnSpec) {
	t.Helper()
	l, err := g.r.prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	reaching, cutShort := context.WithCancel(g.ctx)
	defer cutShort()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = g.r.Spawn(reaching, spec)
	}()
	name := SandboxName(spec.Claim)
	testwait.Eventually(t, "the Sandbox Running with its new pod, its role launchers bound to it", func() bool {
		stored, err := g.r.storedSandbox(name)
		if err != nil || stored == nil || stored.mode() != modeRunning {
			return false
		}
		pod := g.r.storedPod(name)
		if !ownedBy(pod, stored.UID) {
			return false
		}
		unbound, err := g.r.launcherBound(g.ctx, stored, pod, &l)
		return err == nil && unbound == ""
	})
	cutShort()
	testwait.Receive(t, "the first launch to end once cut short", ended)
}

//nolint:paralleltest // it reads the second 500 ms try while that try runs, which other tests' load could make it read only after the try ran out.
func TestALaunchTryThatRunsOutIsNotChargedAndTheNextTryRuns(t *testing.T) {
	g := newRig(t, nil)
	g.autoStart.Store(false)
	g.r.launchBound = 500 * time.Millisecond
	spec := workerSpec(t)
	machine, retry := sandboxRelaunchMachine(t, g, spec, supervise.Claim{
		Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued,
	}, time.Minute)
	const bound = "the launch try's bound of 500ms ran out"
	checkDeadline := func(attempt int, delay time.Duration) {
		t.Helper()
		got := machine.Claim()
		if got.State != supervise.StateLaunching || got.Generation != uint64(attempt) || got.Budgets != (supervise.Budgets{}) || got.Locator != nil {
			t.Fatalf("try %d left state %s, generation %d, budgets %+v, locator %+v, want an uncharged retry",
				attempt, got.State, got.Generation, got.Budgets, got.Locator)
		}
		f := got.InfrastructureFailure
		if f == nil || f.Boundary != fault.WorkerRuntimeBoundary || f.Stage != fault.LaunchWorker || f.Class != fault.Transient.String() ||
			f.Code != "DeadlineExceeded" || f.Cause != supervise.CauseLaunchRefused || f.Retry != attempt-1 || !strings.Contains(f.Detail, bound) {
			t.Fatalf("try %d recorded %+v, want a transient launch deadline naming the bound", attempt, f)
		}
		if retry.fire == nil || retry.delay != delay {
			t.Fatalf("try %d scheduled a retry = %t after %s, want a retry after %s", attempt, retry.fire != nil, retry.delay, delay)
		}
	}
	err := machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim})
	if !errors.Is(err, context.DeadlineExceeded) || !errors.Is(err, runtime.ErrNoProcessStarted) || !strings.Contains(err.Error(), bound) {
		t.Fatalf("launch = %v, want the launch deadline before a process started, naming the bound", err)
	}
	checkDeadline(1, time.Second)

	second := make(chan struct{})
	go func() {
		defer close(second)
		retry.fire()
	}()
	testwait.Eventually(t, "the second try to begin", func() bool { return machine.View().Generation >= 2 })
	if view := machine.View(); view.Generation != 2 || view.State != supervise.StateLaunching || view.Budgets.LaunchFailures != 0 || view.Locator != nil {
		t.Fatalf("as the second try begins the claim is %s at generation %d with %d launch failures and locator %+v, want launching at 2 without charge or locator",
			view.State, view.Generation, view.Budgets.LaunchFailures, view.Locator)
	}
	testwait.Receive(t, "the second launch to reach its bound", second)
	checkDeadline(2, 2*time.Second)
	retry.fire()
	checkDeadline(3, 4*time.Second)

	g.launcherConnects(spec.Claim, SandboxName(spec.Claim))
	retry.fire()
	got := machine.Claim()
	if got.Generation != 4 || got.Locator == nil || got.Locator.Sandbox == nil || got.Locator.Sandbox.Generation != 4 ||
		got.Budgets != (supervise.Budgets{}) || commandsOf(g.sent(spec.Claim)) != "start 4" {
		t.Fatalf("after recovery, generation %d, locator %+v, budgets %+v, commands %q, want only generation 4 started without charge",
			got.Generation, got.Locator, got.Budgets, commandsOf(g.sent(spec.Claim)))
	}
	if g.ctx.Err() != nil {
		t.Fatalf("the caller's context ended with the tries: %v", g.ctx.Err())
	}
}

func TestALaunchTryItsContextEndsIsChargedNothing(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.autoStart.Store(false)
	spec := workerSpec(t)
	log := &lockedLog{}
	machine, _, _ := loggedSandboxMachine(t, g, spec, supervise.Claim{
		Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued,
	}, log)
	ctx, cancel := context.WithCancel(g.ctx)
	launched := make(chan error, 1)
	go func() { launched <- machine.Handle(ctx, supervise.RequestSpawn{Claim: spec.Claim}) }()
	g.pendingPod(SandboxName(spec.Claim), pulling)
	cancel()

	err := testwait.Receive(t, "the cut-short launch", launched)
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "the launch try's bound") {
		t.Fatalf("the launch ended with %v, want the caller's cancellation, naming no bound", err)
	}
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Budgets.LaunchFailures != 0 || got.Generation != 1 || got.Locator != nil {
		t.Fatalf("claim after the cut-short launch = %s at generation %d with %d launch failures and locator %+v, want launching at 1 with none",
			got.State, got.Generation, got.Budgets.LaunchFailures, got.Locator)
	}
	if !strings.Contains(log.String(), "supervise: launch cut short; its context ended") {
		t.Fatalf("the machine logged:\n%s\nwant the launch cut short by its context", log.String())
	}
}

func TestLaunchBoundSumsTheTrysWaitsAndCalls(t *testing.T) {
	t.Parallel()
	boot, provision, grace := 120*time.Second, 295*time.Minute, 10*time.Second
	if relaunchCalls(len(claim.Roles)) != 105 || cacheEnsureCalls != 15 {
		t.Fatalf("relaunchCalls = %d, want 105: %d per try (%d of them the repository cache's ensure) and %d per each of %d roles", relaunchCalls(len(claim.Roles)), relaunchPodCalls, cacheEnsureCalls, relaunchRoleCalls, len(claim.Roles))
	}
	cache := 5*boot + 15*apiTimeout
	waits := 3*boot + cache + (boot + boot + provision + 2*recheckInterval) + grace
	if got, want := launchBound(boot, boot, provision, grace, len(claim.Roles)), waits+105*apiTimeout; got != want || want != 6*time.Hour+15*time.Minute+11*time.Second {
		t.Fatalf("launchBound = %s, want %s (6h15m11s)", got, want)
	}
	production := testOptions()
	production.BootTimeout, production.TerminationGrace = boot, grace
	r, err := configure(production)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.LaunchBound(); got != launchBound(boot, boot, provision, grace, len(claim.Roles)) || got < boot+r.ProvisionBound()+grace || got <= 295*time.Minute {
		t.Fatalf("LaunchBound at the production defaults = %s, want %s, at least %s and past 295m", got, launchBound(boot, boot, provision, grace, len(claim.Roles)), boot+r.ProvisionBound()+grace)
	}
	kept := production
	kept.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM()}
	if r, err = configure(kept); err != nil {
		t.Fatal(err)
	}
	if got, want := r.LaunchBound(), launchBound(boot, keptVolumeAttachWait, provision, grace, len(claim.Roles)); got != want || want != 6*time.Hour+20*time.Minute+11*time.Second {
		t.Fatalf("LaunchBound with keep_volume on = %s, want %s (6h20m11s)", got, want)
	}
	g := newRig(t, nil)
	if got, want := g.r.LaunchBound(), launchBound(g.opts.BootTimeout, g.opts.BootTimeout, g.r.ProvisionBound(), g.opts.TerminationGrace, len(claim.Roles)); got != want {
		t.Fatalf("the rig's LaunchBound = %s, want %s", got, want)
	}
}

type countingTokens struct{ mints *atomic.Int32 }

func (c countingTokens) Token(ctx context.Context, repo ghrepo.Repository) (string, error) {
	c.mints.Add(1)
	return staticTokens{}.Token(ctx, repo)
}

type countingStore struct {
	Store
	reads *atomic.Int32
}

func (s countingStore) IssueRunsElsewhere(ctx context.Context, project, issue, tree string) (string, error) {
	s.reads.Add(1)
	return s.Store.IssueRunsElsewhere(ctx, project, issue, tree)
}

func TestAReplacingLaunchMakesNoMoreCallsThanTheBoundCounts(t *testing.T) {
	t.Parallel()
	var mints, renders, reads atomic.Int32
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Tokens = countingTokens{&mints}
		o.GitHubBundles = appauth.BundlesOf(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
			renders.Add(1)
			return staticCredential(ctx, issue, role, repo)
		})
		o.Store = countingStore{Store: o.Store, reads: &reads}
	}))
	tester := g.spawn(workerSpec(t))
	editSecret(g, roleSecretName(tester.Sandbox.Name, claim.RoleMerger), func(s *corev1.Secret) {
		s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod"
	})
	g.clearActions()
	mints.Store(0)
	renders.Store(0)
	reads.Store(0)

	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	loc := g.spawn(reviewer)
	if loc.Sandbox.PodUID == tester.Sandbox.PodUID {
		t.Fatal("the reviewer's start kept the pod, want it replaced")
	}
	requests := g.requests()
	frames := len(g.sent(reviewer.Claim))
	calls := len(requests) + int(mints.Load()) + int(renders.Load()) + int(reads.Load()) + frames
	t.Logf("the replacing try made %d calls: %d requests, %d mints, %d credential renders, %d store reads, %d launcher frames; relaunchCalls is %d",
		calls, len(requests), mints.Load(), renders.Load(), reads.Load(), frames, relaunchCalls(len(claim.Roles)))
	if calls > relaunchCalls(len(claim.Roles)) {
		var listed []string
		for _, a := range requests {
			listed = append(listed, a.String())
		}
		t.Fatalf("the replacing try made %d bounded calls, more than the %d relaunchCalls counts; its requests:\n%s", calls, relaunchCalls(len(claim.Roles)), strings.Join(listed, "\n"))
	}
	if frames != 1 || mints.Load() != 2 || renders.Load() != int32(len(appauth.Roles)) {
		t.Fatalf("the replacing try sent %d launcher frames, minted %d tokens and rendered %d credentials, want one Start, two mints (the provisioning token and the repository cache's) and one credential per App role",
			frames, mints.Load(), renders.Load())
	}
}
