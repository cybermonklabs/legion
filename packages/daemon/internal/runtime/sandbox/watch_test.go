package sandbox

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func next(t *testing.T, observations <-chan runtime.Observation) runtime.Observation {
	t.Helper()
	select {
	case obs, ok := <-observations:
		if !ok {
			t.Fatal("the observation channel closed")
		}
		return obs
	case <-testwait.Context(t).Done():
		t.Fatal("no observation before its testwait bound expired")
	}
	return runtime.Observation{}
}

func sameReport(a, b runtime.Observation) bool { return a.Kind == b.Kind && a.Locator == b.Locator }

func nextChange(t *testing.T, observations <-chan runtime.Observation, seen runtime.Observation) runtime.Observation {
	t.Helper()
	for {
		if obs := next(t, observations); !sameReport(seen, obs) {
			return obs
		}
	}
}

func firstOfEach(t *testing.T, observations <-chan runtime.Observation, claims ...claim.Token) []runtime.Observation {
	t.Helper()
	var seen []runtime.Observation
	for len(seen) < len(claims) {
		obs := next(t, observations)
		i := slices.IndexFunc(seen, func(earlier runtime.Observation) bool { return earlier.Locator.Claim == obs.Locator.Claim })
		switch {
		case i < 0 && slices.Contains(claims, obs.Locator.Claim):
			seen = append(seen, obs)
		case i >= 0 && sameReport(seen[i], obs):
		default:
			t.Fatalf("%s of %s at %+v after %+v, want one first observation of each of %v", obs.Kind, obs.Locator.Claim, obs.Locator, seen, claims)
		}
	}
	return seen
}

func quiet(t *testing.T, observations <-chan runtime.Observation, window time.Duration) {
	t.Helper()
	select {
	case obs := <-observations:
		t.Fatalf("unexpected observation %s of %s at %s: %s", obs.Kind, obs.Locator.Claim, obs.Locator.Incarnation, obs.Detail)
	case <-time.After(window):
	}
}

func runningPod(token claim.Token, uid string, role claim.Role) *corev1.Pod {
	return podObject(SandboxName(token), uid, "uid-sandbox-"+string(role), claimLabels(role), runningStatus())
}

func runningSandbox(t *testing.T, token claim.Token, role claim.Role) k8sruntime.Object {
	return sandboxObject(t, SandboxName(token), "uid-sandbox-"+string(role), modeRunning, claimLabels(role))
}

func TestStartupReportsAnInitialInformerFailureWithoutWaitingForAPoll(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		kube := kubefake.NewSimpleClientset()
		kube.PrependReactor("list", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
			// An expired list avoids client-go's process-wide logging backoff in fake time.
			return true, nil, apierrors.NewResourceExpired("the pod list was refused")
		})
		clients := kubeClients{dyn: newDynamic(t), kube: kube}
		r, err := configure(testOptions())
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		err = r.startInformers(ctx, runtimeClients{informers: clients, requests: clients})
		if err == nil || !strings.Contains(err.Error(), "failed before the stores synced") || !strings.Contains(err.Error(), "the pod list was refused") {
			t.Fatalf("starting the informers = %v, want the initial pod list failure before the startup deadline", err)
		}
	})
}

func TestAnObservationCarriesTheRecordedIncarnation(t *testing.T) {
	t.Parallel()
	t.Run("gone", func(t *testing.T) {
		g := newRig(t, []k8sruntime.Object{runningSandbox(t, workerToken, claim.RoleTester), runningPod(workerToken, recorded, claim.RoleTester)},
			withoutController())
		session := g.r.launchers.Accept(workerToken, launcherIssue(workerToken), g.keptSince(workerToken),
			shimwire.LauncherHello{LauncherID: "test-" + string(workerToken), PodUID: recorded})
		launcher, _ := serveLauncherPipe(t, session)
		sendFrame(t, launcher, launcherFirstState(1))
		g.eventually("the launcher to report its running child", session.Ready)
		observations, err := g.r.Observe(g.ctx)
		if err != nil {
			t.Fatal(err)
		}
		loc := sandboxLocator(workerToken, recorded)
		if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, time.Hour); err != nil {
			t.Fatal(err)
		}
		first := next(t, observations)
		if first.Kind != runtime.Alive || first.Locator != loc {
			t.Fatalf("%s at %+v, want Alive at the recorded locator", first.Kind, first.Locator)
		}
		g.update(g.pod(SandboxName(workerToken)), func(p *corev1.Pod) {
			p.Status = corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{terminated(workerContainer, 137, "Error")}}
		})
		if obs := nextChange(t, observations, first); obs.Kind != runtime.Gone || obs.Locator != loc {
			t.Fatalf("%s at %+v, want Gone at the recorded locator", obs.Kind, obs.Locator)
		}
		if ended, err := g.r.TaskScopeEnd(g.ctx, loc, 1); err != nil || ended {
			t.Fatalf("the failed pod alone proved scope end: %t, %v", ended, err)
		}
		sendFrame(t, launcher, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 137, ScopeEnded: true}})
		if final := next(t, observations); final.Kind != runtime.Gone || final.Locator != loc {
			t.Fatalf("%s at %+v, want Gone at the recorded locator on scope closure", final.Kind, final.Locator)
		}
		g.eventually("the watch to forget the closed generation", func() bool {
			_, ok := g.r.recorded(workerToken)
			return !ok
		})
		g.update(g.pod(SandboxName(workerToken)), func(p *corev1.Pod) { p.Labels["touched"] = "yes" })
		quiet(t, observations, 200*time.Millisecond)
	})
	t.Run("not the recorded process", func(t *testing.T) {
		g := newRig(t, []k8sruntime.Object{runningSandbox(t, workerToken, claim.RoleTester), runningPod(workerToken, recorded, claim.RoleTester)},
			withoutController())
		g.reportLauncher(workerToken, shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1, PID: 42}})
		observations, err := g.r.Observe(g.ctx)
		if err != nil {
			t.Fatal(err)
		}
		loc := sandboxLocator(workerToken, recorded)
		if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, time.Hour); err != nil {
			t.Fatal(err)
		}
		first := next(t, observations)
		if err := g.kube.Tracker().Update(podsGVR, runningPod(workerToken, "uid-pod-recreated", claim.RoleTester), testNamespace); err != nil {
			t.Fatal(err)
		}
		obs := nextChange(t, observations, first)
		if obs.Kind != runtime.NotRecordedProcess || obs.Locator != loc {
			t.Fatalf("%s at %+v, want NotRecordedProcess at the recorded locator", obs.Kind, obs.Locator)
		}
	})
}

func TestALaunchersReportOfAnExitIsObservedWhenItArrives(t *testing.T) {
	t.Parallel()
	g := newRig(t, []k8sruntime.Object{runningSandbox(t, workerToken, claim.RoleTester), runningPod(workerToken, recorded, claim.RoleTester)},
		withoutController())
	session := g.r.launchers.Accept(workerToken, launcherIssue(workerToken), g.keptSince(workerToken),
		shimwire.LauncherHello{LauncherID: "test-" + string(workerToken), PodUID: recorded})
	launcher, _ := serveLauncherPipe(t, session)
	running := shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1, PID: 42}}
	sendFrame(t, launcher, running)
	sendFrame(t, launcher, running)
	observations, err := g.r.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	loc := sandboxLocator(workerToken, recorded)
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	first := next(t, observations)
	if first.Kind != runtime.Alive || first.Locator != loc {
		t.Fatalf("%s at %+v, want Alive at the recorded locator", first.Kind, first.Locator)
	}
	sendFrame(t, launcher, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 1}})
	obs := nextChange(t, observations, first)
	if obs.Kind != runtime.Gone || obs.Locator != loc || !strings.Contains(obs.Detail, "reports generation 1 exited (code 1") {
		t.Fatalf("%s at %+v (%s), want Gone at the recorded locator for the exit the launcher reported", obs.Kind, obs.Locator, obs.Detail)
	}
	if ended, err := g.r.TaskScopeEnd(g.ctx, loc, 1); err != nil || ended {
		t.Fatalf("early exit proved scope end: %t, %v", ended, err)
	}
	sendFrame(t, launcher, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, Code: 1, ScopeEnded: true}})
	select {
	case final := <-observations:
		if final.Locator != loc || final.Kind != runtime.Gone {
			t.Fatalf("observation at final closure = %+v", final)
		}
	case <-time.After(testwait.Bounded(t, 2*time.Second, time.Second)):
		t.Fatal("the watch dropped the generation before its final scope report")
	}
	g.eventually("the watch to forget the closed generation", func() bool {
		_, ok := g.r.recorded(workerToken)
		return !ok
	})
}

func TestAPodKilledWhileNoRuntimeRanIsGoneAtReadoption(t *testing.T) {
	t.Parallel()
	killed := podObject(SandboxName(childToken), "uid-pod-child", "uid-sandbox-implementer", claimLabels(claim.RoleImplementer), corev1.PodStatus{
		Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{terminated(string(claim.RoleImplementer), 137, "Error")},
	})
	g := newRig(t, []k8sruntime.Object{
		runningSandbox(t, childToken, claim.RoleImplementer), killed,
		runningSandbox(t, rootToken, claim.RoleArchitect), runningPod(rootToken, "uid-pod-root", claim.RoleArchitect),
	})
	g.reportLauncher(rootToken, shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1, PID: 42}})
	observations, err := g.r.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, root := sandboxLocator(childToken, "uid-pod-child"), sandboxLocator(rootToken, "uid-pod-root")
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: childToken, Locator: &child}, {Claim: rootToken, Locator: &root}}, 0); err != nil {
		t.Fatal(err)
	}
	seen := firstOfEach(t, observations, childToken, rootToken)
	if obs := observationOf(t, seen, child); obs.Kind != runtime.Gone || obs.Locator != child {
		t.Errorf("the killed child issue's role: %s at %+v, want Gone at %s", obs.Kind, obs.Locator, child.Incarnation)
	}
	if obs := observationOf(t, seen, root); obs.Kind != runtime.Alive || obs.Locator != root {
		t.Errorf("the living root: %s at %+v, want Alive at %s", obs.Kind, obs.Locator, root.Incarnation)
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Fatalf("re-adoption wrote %v; it only observes", writes)
	}
}

func TestADisconnectedLauncherAtReadoptionIsUncertainThenAliveNeverRelaunched(t *testing.T) {
	t.Parallel()
	g := newRig(t, []k8sruntime.Object{runningSandbox(t, rootToken, claim.RoleArchitect), runningPod(rootToken, "uid-pod-root", claim.RoleArchitect)},
		withOptions(func(o *Options) { o.ProbeInterval = 50 * time.Millisecond }))
	loc := sandboxLocator(rootToken, "uid-pod-root")
	observations, err := g.r.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: rootToken, Locator: &loc}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if obs := next(t, observations); obs.Kind != runtime.Uncertain || obs.Locator != loc || !strings.Contains(obs.Detail, "disconnected") {
		t.Fatalf("%s at %+v (%q), want Uncertain quoting the disconnected launcher at the recorded locator", obs.Kind, obs.Locator, obs.Detail)
	}
	g.reportLauncher(rootToken, shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1, PID: 42}})
	alive := false
	for range 5 {
		obs := next(t, observations)
		if obs.Locator != loc {
			t.Fatalf("%s at %+v, want every observation at the one recorded locator %s", obs.Kind, obs.Locator, loc.Incarnation)
		}
		switch obs.Kind {
		case runtime.Alive:
			alive = true
		case runtime.Uncertain:
			continue
		default:
			t.Fatalf("%s at %+v, want Uncertain until the launcher reconnects, then Alive — never %s", obs.Kind, obs.Locator, obs.Kind)
		}
		break
	}
	if !alive {
		t.Fatal("the launcher reported in, but no Alive observation followed within 5 probe intervals")
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Fatalf("a disconnected-then-reconnected launcher wrote %v; re-adoption only observes, it never relaunches", writes)
	}
}

func TestSuspendTakesTheClaimOutOfTheWatch(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	observations, err := g.r.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	loc := g.spawn(workerSpec(t))
	if obs := next(t, observations); obs.Kind != runtime.Alive || obs.Locator != loc {
		t.Fatalf("%s at %+v, want Alive at the new locator", obs.Kind, obs.Locator)
	}
	if err := g.r.Stop(g.ctx, loc); err != nil {
		t.Fatal(err)
	}
	returnedAt := g.r.now()
	g.advance(time.Second)
	if recorded, ok := g.r.recorded(workerToken); ok {
		t.Fatalf("Stop returned with the claim still in the watch, at %s", recorded.Incarnation)
	}
	g.eventually("the launcher to report the child gone", func() bool {
		state, connected := g.r.launchers.State(workerToken, loc.Sandbox.PodUID)
		return connected && state.Child == nil
	})
	if g.pod(loc.Sandbox.Name) == nil {
		t.Fatal("suspending one role removed the issue pod")
	}
	var late []runtime.Observation
	for window := time.After(200 * time.Millisecond); ; {
		select {
		case obs := <-observations:
			late = append(late, obs)
			continue
		case <-window:
		}
		break
	}
	for _, obs := range late {
		if obs.At.After(returnedAt) {
			t.Fatalf("after Stop: %s of %s evaluated at %s, after Stop returned at %s", obs.Kind, obs.Locator.Claim, obs.At, returnedAt)
		}
	}
	obs, err := g.r.Probe(g.ctx, loc)
	if err != nil || obs.Kind != runtime.Gone {
		t.Fatalf("Probe after Stop: %s %q, %v; want Gone", obs.Kind, obs.Detail, err)
	}
}

func TestAVerdictEvaluatedAcrossSuspendIsNotDelivered(t *testing.T) {
	t.Parallel()
	reading := make(chan struct{})
	allowRead, resumeRead := context.WithCancel(t.Context())
	defer resumeRead()
	var once sync.Once
	logServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		once.Do(func() { close(reading) })
		select {
		case <-allowRead.Done():
			w.WriteHeader(http.StatusOK)
		case <-req.Context().Done():
		}
	}))
	t.Cleanup(logServer.Close)
	logs, err := corev1client.NewForConfig(&rest.Config{Host: logServer.URL})
	if err != nil {
		t.Fatal(err)
	}
	g := newRig(t, []k8sruntime.Object{runningSandbox(t, workerToken, claim.RoleTester), runningPod(workerToken, recorded, claim.RoleTester)},
		withoutController(), func(g *rig, _ *Options) { g.podLogs = logs })
	g.connectRunning(workerToken, 1)
	observations, err := g.r.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	loc := sandboxLocator(workerToken, recorded)
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	first := next(t, observations)
	if first.Kind != runtime.Alive {
		t.Fatalf("%s, want Alive", first.Kind)
	}
	g.update(g.pod(SandboxName(workerToken)), func(p *corev1.Pod) {
		p.Status = corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{terminated(workerContainer, 143, "Error")}}
	})
	ended := testwait.Context(t)
	for evaluating := false; !evaluating; {
		select {
		case <-reading:
			evaluating = true
		case obs, ok := <-observations:
			if !ok || !sameReport(first, obs) {
				t.Fatalf("%s at %+v (open %t) before Observe began evaluating the ended pod, want only a repeat of the first Alive", obs.Kind, obs.Locator, ok)
			}
		case <-ended.Done():
			t.Fatal("Observe never began evaluating the ended pod before its testwait bound expired")
		}
	}
	if err := g.r.Stop(g.ctx, loc); err != nil {
		t.Fatal(err)
	}
	resumeRead()
	quiet(t, observations, 300*time.Millisecond)
}

func TestEveryWatchedClaimIsEvaluatedEachProbeInterval(t *testing.T) {
	t.Parallel()
	g := newRig(t, []k8sruntime.Object{runningSandbox(t, workerToken, claim.RoleTester), runningPod(workerToken, recorded, claim.RoleTester)},
		withoutController(), withOptions(func(o *Options) { o.ProbeInterval = 50 * time.Millisecond }))
	loc := sandboxLocator(workerToken, recorded)
	g.reportLauncher(workerToken, shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 1, PID: 42}})
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	observations, err := g.r.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if obs := next(t, observations); obs.Kind != runtime.Alive || obs.Locator != loc {
			t.Fatalf("%s at %+v, want Alive at the recorded locator", obs.Kind, obs.Locator)
		}
	}
	if _, err := g.r.Observe(g.ctx); err == nil {
		t.Fatal("a second Observe ran beside the first")
	}
}

func TestAStaleKnownLocatorNeverDisplacesANewerIncarnation(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	stale := g.spawn(spec)
	if err := g.r.Stop(g.ctx, stale); err != nil {
		t.Fatal(err)
	}
	spec.Generation, spec.BootToken = 2, "boot-g2"
	newer := g.spawn(spec)
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &stale}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if recorded, ok := g.r.recorded(workerToken); !ok || recorded != newer {
		t.Fatalf("the watch holds %+v after a stale sweep, want the newer incarnation %s", recorded, newer.Incarnation)
	}
	if err := g.r.Stop(g.ctx, stale); err != nil {
		t.Fatal(err)
	}
	if obs, err := g.r.Probe(g.ctx, newer); err != nil || obs.Kind != runtime.Alive {
		t.Fatalf("a stale Stop after a stale sweep left the newer generation %s, %v", obs.Kind, err)
	}
}

func TestTheBootReconciliationWarnsOfEachPodRunningAnotherImage(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	issue, controller := g.spawn(spec), g.spawn(controllerSpec(t))
	child := g.spawn(childSpec(t))
	g.update(g.pod(child.Sandbox.Name), func(pod *corev1.Pod) {
		for _, containers := range [][]corev1.Container{pod.Spec.InitContainers, pod.Spec.Containers} {
			for i := range containers {
				containers[i].Image = nextImage
			}
		}
	})
	logs := &lockedLog{}
	r2 := secondRuntime(t, g, func(o *Options) {
		o.Image = nextImage
		o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	})()
	warnings := func(sandbox string) int {
		return strings.Count(logs.String(), "sandbox runtime: "+sandbox+" runs image ")
	}
	known := []runtime.Known{{Claim: workerToken, Locator: &issue}, {Claim: controllerToken, Locator: &controller}, {Claim: childToken, Locator: &child}}

	g.clearActions()
	if err := r2.ReconcileOrphans(g.ctx, known, 0); err != nil {
		t.Fatal(err)
	}
	for loc, keeps := range map[runtime.Locator]string{
		issue:      "the pod keeps it until it is next made",
		controller: "its next launch that installs no plugin replaces the pod",
	} {
		want := "sandbox runtime: " + loc.Sandbox.Name + " runs image " + testImage + ", the configured image is " + nextImage +
			"; its agents call this daemon as the older release, and " + keeps
		if !strings.Contains(logs.String(), want) || warnings(loc.Sandbox.Name) != 1 {
			t.Errorf("the boot reconciliation logged %q, want one warning %q", logs.String(), want)
		}
	}
	if warnings(child.Sandbox.Name) != 0 {
		t.Errorf("the boot reconciliation warned of %s, whose pod runs the configured image: %q", child.Sandbox.Name, logs.String())
	}
	if recorded, ok := r2.recorded(workerToken); !ok || recorded != issue {
		t.Errorf("the watch holds %+v for the drifted pod's claim, want it adopted at %s", recorded, issue.Incarnation)
	}
	cache := CacheSandboxName(testProject, spec.Repository)
	var writes []action
	for _, w := range g.writes() {
		if w.name != cache && w.name != cacheSecretName(cache) {
			writes = append(writes, w)
		}
	}
	if len(writes) > 0 {
		t.Fatalf("the boot reconciliation wrote %v; a drifted pod is only warned of", writes)
	}

	g.connectRunning(workerToken, issue.Sandbox.Generation)
	g.eventually("the tester's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.State(workerToken, issue.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", resumeSession
	kept, err := r2.Resume(g.ctx, &issue, spec)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if kept.Sandbox.PodUID != issue.Sandbox.PodUID {
		t.Fatalf("Resume replaced the pod %s running the older image, which its update round replaces", issue.Sandbox.PodUID)
	}
	if err := r2.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &kept}, stillDue); err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	spec.Generation, spec.BootToken = 3, "boot-g3"
	newIssue, err := r2.Resume(g.ctx, &kept, spec)
	if err != nil {
		t.Fatalf("Resume after the round: %v", err)
	}
	if newIssue.Sandbox.PodUID == issue.Sandbox.PodUID {
		t.Fatalf("the round kept the pod %s running the older image", issue.Sandbox.PodUID)
	}
	known[0].Locator = &newIssue
	if err := r2.ReconcileOrphans(g.ctx, known, time.Hour); err != nil {
		t.Fatal(err)
	}
	if warnings(issue.Sandbox.Name) != 1 || warnings(controller.Sandbox.Name) != 2 {
		t.Errorf("after the issue pod's replacement the sweep logged %q, want the controller's pod warned of again and the issue's not", logs.String())
	}
}
