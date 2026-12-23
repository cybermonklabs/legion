package sandbox

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// stillInitAnotherRepositoryWarning is what a launch logs when it replaces a pod still before its
// launchers that fills a clone of another repository than the launch's.
const stillInitAnotherRepositoryWarning = "sandbox runtime: replacing a pod still in workspace-init that fills a clone of another repository than its issue's"

// cacheRunningBetweenBackOffs is a crash-looping cache's container in the moment it runs between
// two of its back-offs: running, not ready, restarted.
func cacheRunningBetweenBackOffs(p *corev1.Pod) {
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: cacheContainer, RestartCount: 5, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	}}
}

// initializingFrom is a pod's status while the workspace-init attempt it started at runs: the
// moment the wait for its launcher reads its fill's attempt from.
func initializingFrom(at time.Time) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		initializing(p)
		p.Status.InitContainerStatuses[0].State.Running.StartedAt = metav1.NewTime(at)
	}
}

// initializingNow is initializingFrom the rig's clock, the moment the controller stand-in stamps on
// each pod it makes: the cache's pod made before the issue pod has not been ready since before the
// attempt began.
func (g *rig) initializingNow() func(*corev1.Pod) { return initializingFrom(*g.now.Load()) }

// failCache puts the cache of repo in a crash loop (crashLooping) and waits until the runtime's
// store holds it failing, and then for a check of the wait on fc (step), so the launch's wait for
// its role launcher has read it so.
func (g *rig) failCache(fc *clocktest.Fake, repo ghrepo.Repository, ended func() bool) {
	g.t.Helper()
	cacheStored(g, repo)
	g.update(g.pod(CacheSandboxName(testProject, repo)), func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodRunning
		crashLooping(p)
	})
	g.eventually("the store to hold the repository cache failing", func() bool {
		status, _ := g.r.RepositoryCache(repo)
		return status.State == cacheFailing
	})
	g.step(fc, ended)
}

// A launch whose pod's workspace-init waits for a repository cache that is failing gives the pod
// no more time for that wait: no clone can be filled while the cache crash-loops, so the wait stops
// extending its deadline once it sees the cache failing, and the launch gives up at the boot
// timeout, naming the cache, rather than at the end of ProvisionBound (295 minutes at the
// defaults). A crash-looping cache's container runs for a moment between its back-offs, so the
// wait reads the cache as failing from then until it sees it ready. Before, a cache that never
// became ready (one that refuses its repository's object format, say) held the launch, the machine
// that ran it and the issue pod's launch turn for the whole bound at each of the claim's three
// tries.
func TestALaunchGivesUpAtTheBootTimeoutOnAPodWhoseRepositoryCacheIsFailing(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	spec := workerSpec(t)
	fc := clocktest.New(rigNow)
	l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
	g.provisions(l.name, g.initializingNow())
	g.failCache(fc, spec.Repository, l.ended)
	cache := CacheSandboxName(testProject, spec.Repository)
	g.update(g.pod(cache), cacheRunningBetweenBackOffs)
	g.eventually("the store to hold the repository cache running between its back-offs", func() bool {
		pod := g.r.storedPod(cache)
		return pod != nil && len(pod.Status.ContainerStatuses) == 1 && pod.Status.ContainerStatuses[0].State.Running != nil
	})
	g.stepTo(fc, l.began.Add(g.r.bootTimeout+recheckInterval), l.ended)
	err := testwait.Receive(t, "the launch", l.result)
	want := "; its workspace-init is still running; the repository cache of " + spec.Repository.String() + ", which workspace-init fills the clone from, is "
	if err == nil || !strings.Contains(err.Error(), "wait for its role launcher: timed out after "+g.r.bootTimeout.String()) || !strings.Contains(err.Error(), want) {
		t.Fatalf("Spawn = %v, want the launcher wait's timeout at the boot timeout naming workspace-init and %q", err, want)
	}
	if !strings.Contains(err.Error(), "seen failing") {
		t.Errorf("Spawn = %v, want it to say the wait stopped once the cache was seen failing", err)
	}
}

// A cache that was failing and then becomes ready lets its pod's fill go on, so the wait extends
// its deadline again while the pod provisions, past the boot timeout, and the launch starts the
// role once the launcher connects, charged nothing: only a cache that stays failing ends the wait
// early.
func TestALaunchWaitsAgainOnceItsFailingRepositoryCacheIsReady(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	spec := workerSpec(t)
	fc := clocktest.New(rigNow)
	l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
	g.provisions(l.name, g.initializingNow())
	g.failCache(fc, spec.Repository, l.ended)
	g.update(g.pod(CacheSandboxName(testProject, spec.Repository)), func(p *corev1.Pod) {
		p.Status.PodIP = "10.0.0.5"
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: cacheContainer, Ready: true, RestartCount: 5, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	})
	g.eventually("the store to hold the repository cache ready", func() bool {
		status, _ := g.r.RepositoryCache(spec.Repository)
		return status.Ready
	})
	g.stepTo(fc, l.began.Add(g.r.bootTimeout+time.Second+recheckInterval), l.ended)
	if l.ended() {
		t.Fatalf("the launch ended %s into its wait, while its pod still provisioned from a cache that is ready again: %v", fc.Now().Sub(l.began), <-l.result)
	}
	g.launcherConnects(spec.Claim, l.name)
	if err := testwait.Receive(t, "the launch", l.result); err != nil {
		t.Fatalf("Spawn = %v, want the role started once its launcher connected", err)
	}
}

// A claim whose launch's pod waits for a failing repository cache fails its launch at each try
// within the boot timeout, so its launch budget runs out and the claim is failed, reported as every
// launch whose failures ran out is, within minutes rather than the hours three tries of
// ProvisionBound took. Its machine then takes the end of the update round posted to it while it
// launched, which it could take only once the launch had ended: until it does, the claim records
// the round, and the daemon refuses to replace the issue's pod (409 POD_CHANGING).
func TestAClaimWhoseRepositoryCacheFailsFailsItsLaunchAndTakesTheEndOfItsRound(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	fc := clocktest.New(rigNow)
	g.r.clock = fc
	spec := workerSpec(t)
	const round = supervise.PodRoundPrefix + "uid-pod-before"
	opened := rigNow
	machine, _, _ := loggedSandboxMachine(t, g, spec, supervise.Claim{
		Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued,
		UpdateRound: round, UpdateOpenedAt: &opened,
	}, io.Discard)
	launched := make(chan error, 1)
	go func() { launched <- machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim}) }()
	stopped := func() bool { return len(launched) > 0 }
	name := SandboxName(spec.Claim)
	g.pendingPod(name, g.initializingNow())
	began := g.launcherWaitBegun(fc, g.r.bootTimeout)
	g.failCache(fc, spec.Repository, stopped)
	ended := make(chan error, 1)
	go func() { ended <- machine.Handle(g.ctx, supervise.PodUpdateEnded{Claim: spec.Claim, Round: round}) }()

	g.stepTo(fc, began.Add(3*(g.r.bootTimeout+2*recheckInterval)), stopped)
	testwait.Receive(t, "the claim's launch", launched)
	if err := testwait.Receive(t, "the end of the round", ended); err != nil {
		t.Fatalf("PodUpdateEnded = %v, want the round's end taken", err)
	}
	got := machine.Claim()
	if got.State != supervise.StateFailed || got.UpdateRound != "" {
		t.Fatalf("claim = state %s, round %q; want failed, its launch failures run out, and in no round", got.State, got.UpdateRound)
	}
}

// readyCacheSince is the cache's pod ready since at: it passed its readiness probe then, a minute
// after its node started it.
func readyCacheSince(at time.Time) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		started := metav1.NewTime(at.Add(-time.Minute))
		p.Status.Phase, p.Status.StartTime = corev1.PodRunning, &started
		p.Status.PodIP = "10.0.0.5"
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: cacheContainer, Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at)}}
	}
}

// A cache that was ready at some moment of the workspace-init attempt may have served it already:
// workspace-init asks the cache every CachePoll and goes on at its first ready answer, so the
// attempt may be past the cache, in its jj steps or the checkout. A launch into such a pod keeps
// waiting on it as before, even when the cache's pod is then evicted and reads failing, since the
// eviction says nothing of a fill that no longer needs the cache. Only a cache that has not been
// ready at any moment since the attempt began ends the wait early. Here the cache is ready when
// the attempt begins and is evicted a second later, so its pod has been not ready only since after
// the attempt began.
func TestALaunchKeepsWaitingOnAFillWhoseCacheWasReadyDuringItsAttempt(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	spec := workerSpec(t)
	cache := CacheSandboxName(testProject, spec.Repository)
	began := *g.now.Load()
	fc := clocktest.New(rigNow)
	l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
	g.provisions(l.name, initializingFrom(began))
	cacheStored(g, spec.Repository)
	g.update(g.pod(cache), readyCacheSince(began))
	g.eventually("the store to hold the repository cache ready", func() bool {
		status, _ := g.r.RepositoryCache(spec.Repository)
		return status.State == cacheReady
	})
	g.update(g.pod(cache), func(p *corev1.Pod) {
		p.Status.Phase, p.Status.Reason, p.Status.Message = corev1.PodFailed, "Evicted", "The node was low on resource: ephemeral-storage."
		p.Status.ContainerStatuses[0].Ready = false
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(began.Add(time.Second))}}
	})
	g.eventually("the store to hold the repository cache evicted", func() bool {
		status, _ := g.r.RepositoryCache(spec.Repository)
		return status.State == cacheFailing
	})

	g.stepTo(fc, l.began.Add(g.r.bootTimeout+time.Second), l.ended)
	if l.ended() {
		t.Fatalf("the launch ended %s into its wait on a pod whose cache was ready while its fill's attempt ran: %v", fc.Now().Sub(l.began), <-l.result)
	}
	g.launcherConnects(spec.Claim, l.name)
	if err := testwait.Receive(t, "the launch", l.result); err != nil {
		t.Fatalf("Spawn = %v, want the role started once its launcher connected", err)
	}
}

// The kubelet writes a pod's first Ready condition, False, at its first status of the pod, with
// the pod's StartTime, so a cache pod made before the fill's attempt began but first reached by its
// node a moment after reads not ready only since then, though it has never been ready. A Ready
// condition born False with the pod's start has never been True, so the wait reads the cache as
// not ready since the pod's creation, and a crash-looping cache whose node came late still ends
// the wait at the boot timeout.
func TestALaunchGivesUpOnANeverReadyCacheWhoseNodeReachedItAfterTheAttemptBegan(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	spec := workerSpec(t)
	cache := CacheSandboxName(testProject, spec.Repository)
	began := *g.now.Load()
	fc := clocktest.New(rigNow)
	l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
	g.provisions(l.name, initializingFrom(began))
	cacheStored(g, spec.Repository)
	reached := metav1.NewTime(began.Add(time.Second))
	g.update(g.pod(cache), func(p *corev1.Pod) {
		p.Status.Phase, p.Status.StartTime = corev1.PodRunning, &reached
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, Reason: "ContainersNotReady", LastTransitionTime: reached}}
		crashLooping(p)
	})
	g.eventually("the store to hold the repository cache failing", func() bool {
		status, _ := g.r.RepositoryCache(spec.Repository)
		return status.State == cacheFailing
	})

	g.stepTo(fc, l.began.Add(g.r.bootTimeout+recheckInterval), l.ended)
	err := testwait.Receive(t, "the launch", l.result)
	if err == nil || !strings.Contains(err.Error(), "; the wait gave the pod no more time once that cache "+cacheSeenFailing) {
		t.Fatalf("Spawn = %v, want the launcher wait's timeout on a cache seen failing", err)
	}
}

// A workspace-init the kubelet restarted (initRestartGrace) keeps the clone an earlier attempt
// renamed into place, and uses it without asking the cache (workspace's ensureRepoClone), so a
// restarted attempt is read against the pod's first one: here the cache was ready while the first
// attempt ran and was evicted before the second began, and the launch keeps waiting on the second,
// as it does on a first attempt the cache was ready during.
func TestALaunchKeepsWaitingOnARestartedFillWhoseEarlierAttemptTheCacheServed(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	spec := workerSpec(t)
	cache := CacheSandboxName(testProject, spec.Repository)
	began := *g.now.Load()
	fc := clocktest.New(rigNow)
	l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
	g.provisions(l.name, func(p *corev1.Pod) {
		initializingFrom(began.Add(2 * time.Second))(p)
		start := metav1.NewTime(began)
		p.Status.StartTime = &start
		status := &p.Status.InitContainerStatuses[0]
		status.RestartCount = 1
		status.LastTerminationState = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{
			ExitCode: 1, Reason: "Error", StartedAt: metav1.NewTime(began), FinishedAt: metav1.NewTime(began.Add(2 * time.Second)),
		}}
	})
	cacheStored(g, spec.Repository)
	g.update(g.pod(cache), readyCacheSince(began))
	g.eventually("the store to hold the repository cache ready", func() bool {
		status, _ := g.r.RepositoryCache(spec.Repository)
		return status.State == cacheReady
	})
	g.update(g.pod(cache), func(p *corev1.Pod) {
		p.Status.Phase, p.Status.Reason, p.Status.Message = corev1.PodFailed, "Evicted", "The node was low on resource: ephemeral-storage."
		p.Status.ContainerStatuses[0].Ready = false
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(began.Add(time.Second))}}
	})
	g.eventually("the store to hold the repository cache evicted", func() bool {
		status, _ := g.r.RepositoryCache(spec.Repository)
		return status.State == cacheFailing
	})

	g.stepTo(fc, l.began.Add(g.r.bootTimeout+time.Second), l.ended)
	if l.ended() {
		t.Fatalf("the launch ended %s into its wait on a restarted fill whose earlier attempt the cache served: %v", fc.Now().Sub(l.began), <-l.result)
	}
	g.launcherConnects(spec.Claim, l.name)
	if err := testwait.Receive(t, "the launch", l.result); err != nil {
		t.Fatalf("Spawn = %v, want the role started once its launcher connected", err)
	}
}

// A kept volume can hold the clone an earlier pod filled, which workspace-init uses without asking
// the cache at all (workspace's ensureRepoClone), so a launch into a pod of a kept volume keeps
// waiting on it however long its cache fails: the rule reads only a pod whose disk is new, every
// fill of which comes from the cache.
func TestALaunchIntoAKeptVolumeKeepsWaitingWhileItsCacheFails(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)), withTestBootTimeout())
	g.r.keptVolumeBound = time.Second
	g.autoStart.Store(false)
	spec := workerSpec(t)
	fc := clocktest.New(rigNow)
	l := g.launchOnFakeClock(fc, spec, g.r.startBoundFor(true))
	g.provisions(l.name, g.initializingNow())
	g.failCache(fc, spec.Repository, l.ended)
	if !ownsKeptVolume(g.sandbox(l.name)) {
		t.Fatal("the issue's Sandbox owns no kept volume")
	}

	g.stepTo(fc, l.began.Add(g.r.bootTimeout+time.Second), l.ended)
	if l.ended() {
		t.Fatalf("the launch into a pod of a kept volume ended %s into its wait while its cache failed: %v", fc.Now().Sub(l.began), <-l.result)
	}
	g.launcherConnects(spec.Claim, l.name)
	if err := testwait.Receive(t, "the launch", l.result); err != nil {
		t.Fatalf("Spawn = %v, want the role started once its launcher connected", err)
	}
}

// A cache whose pod is never scheduled, or whose volume never binds, stays starting, and a fill
// that can only be waiting for it gets the share of workspace.CacheWaitTimeout its pod has to be
// scheduled and its volume bound (workspace.CacheStartTimeout, which the rig shortens to a
// second): once the cache has been starting that long, the wait gives the pod no more time and the
// launch gives up at the boot timeout, naming the cache. A cache starting for less than that is
// waited on, as one whose pod is about to be scheduled. The cache's moments are the API server's,
// read against the rig's wall clock, which the test moves.
func TestALaunchGivesUpOnAPodWhoseRepositoryCacheStaysStarting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		aged    time.Duration
		givesUp bool
	}{
		{name: "starting past CacheStartTimeout", aged: 2 * time.Second, givesUp: true},
		{name: "starting for less than CacheStartTimeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withTestBootTimeout())
			g.r.cacheStartBound = time.Second
			g.autoStart.Store(false)
			spec := workerSpec(t)
			cache := CacheSandboxName(testProject, spec.Repository)
			fc := clocktest.New(rigNow)
			l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
			g.provisions(l.name, g.initializingNow())
			cacheStored(g, spec.Repository)
			g.update(g.pod(cache), func(p *corev1.Pod) {
				p.Status = corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
					Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: "0/3 nodes are available",
				}}}
			})
			g.eventually("the store to hold the repository cache unscheduled", func() bool {
				pod := g.r.storedPod(cache)
				return pod != nil && len(pod.Status.Conditions) == 1 && pod.Status.Conditions[0].Reason == "Unschedulable"
			})
			g.advance(tc.aged)

			if tc.givesUp {
				g.stepTo(fc, l.began.Add(g.r.bootTimeout+recheckInterval), l.ended)
				err := testwait.Receive(t, "the launch", l.result)
				want := "; the wait gave the pod no more time once that cache had been starting for " + g.r.cacheStartBound.String()
				if err == nil || !strings.Contains(err.Error(), "wait for its role launcher: timed out after") || !strings.Contains(err.Error(), want) {
					t.Fatalf("Spawn = %v, want the launcher wait's timeout saying %q", err, want)
				}
				return
			}
			g.stepTo(fc, l.began.Add(g.r.bootTimeout+2*time.Second), l.ended)
			if l.ended() {
				t.Fatalf("the launch ended %s into its wait on a cache starting for less than CacheStartTimeout: %v", fc.Now().Sub(l.began), <-l.result)
			}
			g.launcherConnects(spec.Claim, l.name)
			if err := testwait.Receive(t, "the launch", l.result); err != nil {
				t.Fatalf("Spawn = %v, want the role started once its launcher connected", err)
			}
		})
	}
}

// An operator's stop of a claim whose launch waits on a pod still provisioning acts at once rather
// than after the launch: it cancels the start in flight before it takes the machine's lock, as a
// suspension does, and retires the claim, well inside a caller's two-minute timeout. Before, the
// stop waited on the lock for as long as the launch ran, up to ProvisionBound at each try, logged
// nothing while it did, and retired the claim long after its caller had given up. The request now
// says, as it starts to wait for the decision in progress, what it waits behind.
func TestAStopOfAClaimWhoseLaunchWaitsOnAProvisioningPodActsAtOnce(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	fc := clocktest.New(rigNow)
	g.r.clock = fc
	spec := workerSpec(t)
	logs := &lockedLog{}
	machine, _, _ := loggedSandboxMachine(t, g, spec, supervise.Claim{
		Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued,
	}, logs)
	launched := make(chan error, 1)
	go func() { launched <- machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim}) }()
	ended := func() bool { return len(launched) > 0 }
	g.pendingPod(SandboxName(spec.Claim), initializing)
	began := g.launcherWaitBegun(fc, g.r.bootTimeout)
	g.stepTo(fc, began.Add(g.r.bootTimeout+time.Second), ended)
	if ended() {
		t.Fatalf("the launch ended %s into its wait while its pod still provisioned: %v", fc.Now().Sub(began), <-launched)
	}
	if failures := machine.View().Claim.Budgets.LaunchFailures; failures != 0 {
		t.Fatalf("the claim was charged %d launch failures while its pod still provisioned, want none", failures)
	}
	// A resume, which cancels no start, waits behind the launch, and says so as it starts to.
	resumed := make(chan error, 1)
	go func() {
		resumed <- machine.Handle(g.ctx, supervise.RequestResume{Claim: spec.Claim, By: supervise.SuspendedByOperator})
	}()
	g.eventually("the resume's line that it waits for the launch", func() bool {
		said := logs.String()
		return strings.Contains(said, "supervise: this request waits for the decision the claim's machine is making") &&
			strings.Contains(said, "request=resume") && strings.Contains(said, "deciding=supervise.RequestSpawn")
	})

	stopped := make(chan error, 1)
	go func() {
		stopped <- machine.Handle(g.ctx, supervise.RequestStop{Claim: spec.Claim, By: supervise.SuspendedByOperator, Asked: true})
	}()
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("stop = %v, want the claim stopped", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the stop still waits 10 s behind the claim's launch on a pod that provisions")
	}
	if err := testwait.Receive(t, "the launch", launched); err == nil {
		t.Error("the launch the stop cancelled answered nil, want its cut-short error")
	}
	if got := machine.Claim(); got.State != supervise.StateRetired {
		t.Fatalf("claim after the stop = %s, want retired", got.State)
	}
	testwait.Receive(t, "the resume", resumed)
}

// A stop cancels the start in flight only where it can act once it holds the machine's lock, since
// a start it cut and then refused would leave the claim launching with no process until the next
// boot. So these stops cancel nothing, and the launch runs on and starts the role: a stop of a
// tree's root, which only the tree's close ends; the controller's stop of a claim the operator's
// suspension holds; a stop nobody asked (Asked false), which is the daemon's own; and a stop whose
// source is neither the operator nor the controller.
func TestAStopThatCannotActCancelsNoStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		spec func(*testing.T) runtime.SpawnSpec
		held bool
		stop func(claim.Token) supervise.RequestStop
	}{
		{name: "a tree's root", spec: rootSpec, stop: func(c claim.Token) supervise.RequestStop {
			return supervise.RequestStop{Claim: c, By: supervise.SuspendedByOperator, Asked: true}
		}},
		{name: "the controller's stop under the operator's hold", spec: workerSpec, held: true, stop: func(c claim.Token) supervise.RequestStop {
			return supervise.RequestStop{Claim: c, By: supervise.SuspendedByController, Asked: true}
		}},
		{name: "a stop nobody asked", spec: workerSpec, stop: func(c claim.Token) supervise.RequestStop {
			return supervise.RequestStop{Claim: c, By: supervise.SuspendedByOperator}
		}},
		{name: "a stop of the daemon's own", spec: workerSpec, stop: func(c claim.Token) supervise.RequestStop {
			return supervise.RequestStop{Claim: c, By: supervise.SuspendedByDaemon, Asked: true}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withTestBootTimeout())
			g.autoStart.Store(false)
			fc := clocktest.New(rigNow)
			g.r.clock = fc
			spec := tc.spec(t)
			restored := supervise.Claim{
				Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued,
			}
			if tc.held {
				restored.SuspensionHeld, restored.SuspensionHeldBy = true, supervise.SuspendedByOperator
			}
			machine, _, _ := loggedSandboxMachine(t, g, spec, restored, io.Discard)
			launched := make(chan error, 1)
			go func() { launched <- machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim}) }()
			ended := func() bool { return len(launched) > 0 }
			name := SandboxName(spec.Claim)
			g.pendingPod(name, initializing)
			began := g.launcherWaitBegun(fc, g.r.bootTimeout)
			g.stepTo(fc, began.Add(g.r.bootTimeout+time.Second), ended)
			if ended() {
				t.Fatalf("the launch ended %s into its wait while its pod still provisioned: %v", fc.Now().Sub(began), <-launched)
			}
			if failures := machine.View().Claim.Budgets.LaunchFailures; failures != 0 {
				t.Fatalf("the claim was charged %d launch failures while its pod still provisioned, want none", failures)
			}

			stopped := make(chan error, 1)
			go func() { stopped <- machine.Handle(g.ctx, tc.stop(spec.Claim)) }()
			select {
			case err := <-launched:
				t.Fatalf("the stop cut the launch short: %v", err)
			case <-time.After(2 * time.Second):
			}
			g.launcherConnects(spec.Claim, name)
			if err := testwait.Receive(t, "the launch", launched); err != nil {
				t.Fatalf("the launch = %v, want the role started in the pod the stop left alone", err)
			}
			testwait.Receive(t, "the stop", stopped)
		})
	}
}

// A launch that finds its issue's pod still before its launchers (beforeLaunchers: in
// workspace-init, or before it) and filling a clone of another repository than the launch's own
// replaces the pod, so the role starts in a pod of its issue's repository now, with that
// repository's cache: no launcher of such a pod has run since its init containers began, so no
// role's process runs in it and none an update round could ask first. Kept, it would fill the clone
// of a repository the issue no longer names, from that repository's cache, which may never become
// ready: an issue whose repository moved and moved back kept such a pod for as long as its launch
// waited on it. A pod of the same repository is kept, and so is one of the other name of a
// configured rename, which is the same repository; and so is a pod past its launchers whose
// repository moved: its roles' work is the update round's to keep (podupdate's repository drift).
func TestALaunchReplacesAPodStillInWorkspaceInitForAnotherRepository(t *testing.T) {
	t.Parallel()
	moved := ghrepo.MustParse("sjawhar/legion-moved")
	for _, tc := range []struct {
		name     string
		repo     func(ghrepo.Repository) ghrepo.Repository
		renamed  bool
		started  bool
		replaces bool
	}{
		{name: "in workspace-init, the issue's repository moved", repo: func(ghrepo.Repository) ghrepo.Repository { return moved }, replaces: true},
		{name: "in workspace-init, the same repository", repo: func(r ghrepo.Repository) ghrepo.Repository { return r }},
		{name: "in workspace-init, the other name of a configured rename", repo: func(ghrepo.Repository) ghrepo.Repository { return moved }, renamed: true},
		{name: "past workspace-init, the issue's repository moved", repo: func(ghrepo.Repository) ghrepo.Repository { return moved }, started: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedLog{}
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
				if tc.renamed {
					o.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion-smoke", moved.String()))
				}
			}), withTestBootTimeout())
			spec := workerSpec(t)
			name := SandboxName(spec.Claim)
			if tc.started {
				g.spawn(spec)
			} else {
				g.autoStart.Store(false)
				g.r.provisionBound = time.Second
				fc := clocktest.New(rigNow)
				l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
				g.provisions(l.name, initializing)
				g.stepTo(fc, l.began.Add(g.r.bootTimeout+g.r.provisionBound+recheckInterval), l.ended)
				if err := testwait.Receive(t, "the first try", l.result); err == nil || !strings.Contains(err.Error(), "wait for its role launcher: timed out after") {
					t.Fatalf("Spawn = %v, want the launcher wait's timeout on a pod still in workspace-init", err)
				}
				g.r.clock = clock.Real()
				g.autoStart.Store(true)
			}
			before := g.pod(name).UID

			next := spec
			next.Generation = 2
			next.Repository = tc.repo(spec.Repository)
			loc := g.spawn(next)
			if replaced := loc.Sandbox.PodUID != string(before); replaced != tc.replaces {
				t.Fatalf("the next try launched in pod %s, the earlier pod being %s: replaced %t, want %t", loc.Sandbox.PodUID, before, replaced, tc.replaces)
			}
			said := strings.Contains(logs.String(), stillInitAnotherRepositoryWarning)
			if said != tc.replaces {
				t.Errorf("the next try logged %q; want the replacement's warning said %t", logs.String(), tc.replaces)
			}
			if !tc.replaces {
				return
			}
			if repo, ok := fetchRepository(g.pod(name)); !ok || repo != moved {
				t.Errorf("the new pod's workspace-init fills %s (%t), want %s", repo, ok, moved)
			}
			if want := "http://" + CacheSandboxName(testProject, moved) + "." + testNamespace + ".svc:8418"; g.initEnv(name)["LEGION_REPOSITORY_CACHE_URL"] != want {
				t.Errorf("the new pod's workspace-init is told LEGION_REPOSITORY_CACHE_URL=%q, want %q", g.initEnv(name)["LEGION_REPOSITORY_CACHE_URL"], want)
			}
			if displaced := g.sandbox(name).Annotations[displacedAnnotation]; displaced == string(before) {
				t.Errorf("the Sandbox names the pod no role ran in, %s, displaced", before)
			}
			for _, want := range []string{"pod=" + name, "uid=" + string(before), "podRepository=" + spec.Repository.String(), "repository=" + moved.String()} {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("the try that replaced the pod logged %q, want it to say %q", logs.String(), want)
				}
			}
		})
	}
}
