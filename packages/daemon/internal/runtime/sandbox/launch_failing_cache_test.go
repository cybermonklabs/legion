package sandbox

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const stillInitAnotherRepositoryWarning = "sandbox runtime: replacing a pod still in workspace-init that fills a clone of another repository than its issue's"

func cacheRunningBetweenBackOffs(p *corev1.Pod) {
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: cacheContainer, RestartCount: 5, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	}}
}

func initializingFrom(at time.Time) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		initializing(p)
		p.Status.InitContainerStatuses[0].State.Running.StartedAt = metav1.NewTime(at)
	}
}

func (g *rig) initializingNow() func(*corev1.Pod) { return initializingFrom(*g.now.Load()) }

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
	detail := requireLauncherTimeout(t, err, spec.Claim, g.r.bootTimeout)
	if !strings.Contains(detail, want) {
		t.Fatalf("Spawn = %v, want the launcher wait's timeout at the boot timeout naming workspace-init and %q", err, want)
	}
	if !strings.Contains(detail, "seen failing") {
		t.Errorf("Spawn = %v, want it to say the wait stopped once the cache was seen failing", err)
	}
}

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

func TestAClaimWhoseRepositoryCacheFailsFailsItsLaunchAndTakesTheEndOfItsRound(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	fc := clocktest.New(rigNow)
	g.r.clock = fc
	spec := workerSpec(t)
	const round = supervise.PodRoundPrefix + "uid-pod-before"
	opened := rigNow
	machine, retry := sandboxRelaunchMachine(t, g, spec, supervise.Claim{
		Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued,
		UpdateRound: round, UpdateOpenedAt: &opened,
	}, time.Minute)
	launched := make(chan error, 1)
	go func() { launched <- machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim}) }()
	stopped := func() bool { return len(launched) > 0 }
	name := SandboxName(spec.Claim)
	g.pendingPod(name, g.initializingNow())
	began := g.launcherWaitBegun(fc, g.r.bootTimeout)
	g.failCache(fc, spec.Repository, stopped)
	ended := make(chan error, 1)
	go func() { ended <- machine.Handle(g.ctx, supervise.PodUpdateEnded{Claim: spec.Claim, Round: round}) }()

	g.stepTo(fc, began.Add(g.r.bootTimeout+recheckInterval), stopped)
	err := testwait.Receive(t, "the claim's launch", launched)
	detail := requireLauncherTimeout(t, err, spec.Claim, g.r.bootTimeout)
	if !strings.Contains(detail, "the repository cache of "+spec.Repository.String()) || !strings.Contains(detail, "seen failing") {
		t.Fatalf("launch = %v, want the failure of the claim's repository cache", err)
	}
	if err := testwait.Receive(t, "the end of the round", ended); err != nil {
		t.Fatalf("PodUpdateEnded = %v, want the round's end taken", err)
	}
	for attempt, delay := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
		if attempt > 0 {
			fired := make(chan struct{}, 1)
			go func() {
				retry.fire()
				fired <- struct{}{}
			}()
			began := g.launcherWaitBegun(fc, g.r.bootTimeout)
			g.stepTo(fc, began.Add(g.r.bootTimeout+recheckInterval), func() bool { return len(fired) > 0 })
			testwait.Receive(t, "the retry", fired)
		}
		got := machine.Claim()
		if got.State != supervise.StateLaunching || got.UpdateRound != "" || got.UpdateOpenedAt != nil ||
			got.Generation != uint64(attempt+1) || got.Locator != nil || got.Budgets != (supervise.Budgets{}) {
			t.Fatalf("attempt %d left state %s, round %q opened %v, generation %d, locator %v, budgets %+v, want an uncharged retry outside the round",
				attempt+1, got.State, got.UpdateRound, got.UpdateOpenedAt, got.Generation, got.Locator, got.Budgets)
		}
		f := got.InfrastructureFailure
		if f == nil || f.Stage != fault.RegisterWorker || f.Boundary != fault.WorkerRuntimeBoundary ||
			f.Class != fault.Transient.String() || f.Code != "RegistrationTimeout" || f.Cause != supervise.CauseNeverRegistered ||
			f.Detail != detail || f.Retry != attempt {
			t.Fatalf("infrastructure failure = %+v, want registration timeout %q at retry %d", f, detail, attempt)
		}
		if retry.fire == nil || retry.delay != delay {
			t.Fatalf("retry scheduled = %t, delay = %s, want a retry after %s", retry.fire != nil, retry.delay, delay)
		}
	}

	g.update(g.pod(CacheSandboxName(testProject, spec.Repository)), readyCacheSince(*g.now.Load()))
	g.eventually("the recovered repository cache", func() bool {
		status, _ := g.r.RepositoryCache(spec.Repository)
		return status.Ready
	})
	g.launcherConnects(spec.Claim, name)
	if sent := commandsOf(g.sent(spec.Claim)); sent != "" {
		t.Fatalf("sent %q before the scheduled retry", sent)
	}
	retry.fire()
	got := machine.Claim()
	if got.Generation != 4 || got.Locator == nil || got.Locator.Sandbox == nil || got.Locator.Sandbox.Generation != 4 ||
		got.Locator.Sandbox.PodUID != string(g.pod(name).UID) || got.Budgets != (supervise.Budgets{}) || got.UpdateRound != "" {
		t.Fatalf("after recovery, generation %d, locator %+v, budgets %+v, round %q, want generation 4 started without charge outside the round",
			got.Generation, got.Locator, got.Budgets, got.UpdateRound)
	}
	if sent := commandsOf(g.sent(spec.Claim)); sent != "start 4" {
		t.Fatalf("sent %q after recovery, want only the start of generation 4", sent)
	}
}

func readyCacheSince(at time.Time) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		started := metav1.NewTime(at.Add(-time.Minute))
		p.Status.Phase, p.Status.StartTime = corev1.PodRunning, &started
		p.Status.PodIP = "10.0.0.5"
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: cacheContainer, Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(at)}}
	}
}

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
				if !strings.Contains(requireLauncherTimeout(t, err, spec.Claim, g.r.bootTimeout), want) {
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
	retryCtx := supervise.Standing(g.ctx, func(context.Context) (bool, error) { return false, nil })
	retried := make(chan error, 1)
	go func() {
		retried <- machine.Handle(retryCtx, supervise.RequestAskedRetry{Claim: spec.Claim, By: supervise.AskedByOperator})
	}()
	g.eventually("the retry's line that it waits for the launch", func() bool {
		said := logs.String()
		return strings.Contains(said, "supervise: this request waits for the decision the claim's machine is making") &&
			strings.Contains(said, "request=retry") && strings.Contains(said, "deciding=supervise.RequestSpawn")
	})

	stopped := make(chan error, 1)
	go func() {
		stopped <- machine.Handle(g.ctx, supervise.RequestStop{Claim: spec.Claim, By: supervise.AskedByOperator, Asked: true})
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
	if got := machine.Claim(); got.State != supervise.StateQueued {
		t.Fatalf("claim after the stop = %s, want queued", got.State)
	}
	if err := testwait.Receive(t, "the retry", retried); err == nil {
		t.Fatal("the superseded retry was accepted")
	}
}

func TestAStopThatCannotActCancelsNoStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ctx  func(context.Context) context.Context
		stop supervise.RequestStop
	}{
		{name: "a superseded controller stop",
			ctx: func(ctx context.Context) context.Context {
				return supervise.Standing(ctx, func(context.Context) (bool, error) { return false, nil })
			},
			stop: supervise.RequestStop{By: supervise.AskedByController, Asked: true}},
		{name: "a stop nobody asked", stop: supervise.RequestStop{By: supervise.AskedByOperator}},
		{name: "a stop of the daemon's own", stop: supervise.RequestStop{By: supervise.AskedByDaemon, Asked: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withTestBootTimeout())
			g.autoStart.Store(false)
			fc := clocktest.New(rigNow)
			g.r.clock = fc
			spec := workerSpec(t)
			restored := supervise.Claim{
				Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued,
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
			ctx := g.ctx
			if tc.ctx != nil {
				ctx = tc.ctx(ctx)
			}
			stop := tc.stop
			stop.Claim = spec.Claim
			go func() { stopped <- machine.Handle(ctx, stop) }()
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
				err := testwait.Receive(t, "the first try", l.result)
				if !strings.Contains(requireLauncherTimeout(t, err, spec.Claim, 0), "its workspace-init is still running") {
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
