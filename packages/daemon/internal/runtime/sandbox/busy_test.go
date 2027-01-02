package sandbox

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const etcdThrottle = "rpc error: code = ResourceExhausted desc = etcdserver: throttle: too many requests"

func etcdThrottled() error {
	return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusInternalServerError, Message: etcdThrottle}}
}

func TestOnlyALaunchsRequestsAreSentAgainWhileTheServerIsOverloaded(t *testing.T) {
	t.Parallel()
	for answerName, overloaded := range map[string]func(name string) error{
		"etcd's throttle": func(string) error { return apierrors.NewInternalError(errors.New(etcdThrottle)) },
		"a proxy's 408": func(name string) error {
			return apierrors.NewGenericServerResponse(http.StatusRequestTimeout, "get",
				corev1.Resource("secrets"), name, "<html>408 Request Timeout</html>", 0, true)
		},
	} {
		for name, tc := range map[string]struct {
			ctx       func(context.Context) context.Context
			wantSent  int32
			wantError bool
		}{
			"a request no launch made": {ctx: func(ctx context.Context) context.Context { return ctx }, wantSent: 1, wantError: true},
			"a launch's request":       {ctx: launching, wantSent: 4},
		} {
			t.Run(answerName+", "+name, func(t *testing.T) {
				g := newRig(t, nil)
				loc := g.spawn(workerSpec(t))
				name := roleSecretName(loc.Sandbox.Name, claim.RoleTester)
				var sent atomic.Int32
				g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					if a.(k8stesting.GetAction).GetName() != name || sent.Add(1) > 3 {
						return false, nil, nil
					}
					return true, nil, overloaded(name)
				})
				secret, err := g.r.kube.CoreV1().Secrets(testNamespace).Get(tc.ctx(g.ctx), name, metav1.GetOptions{})
				if (err != nil) != tc.wantError {
					t.Fatalf("get %s = %v, want an error: %t", name, err, tc.wantError)
				}
				if err == nil && (secret == nil || secret.Name != name) {
					t.Fatalf("get %s answered %v", name, secret)
				}
				if got := sent.Load(); got != tc.wantSent {
					t.Fatalf("the read was sent %d times, want %d", got, tc.wantSent)
				}
			})
		}
	}
}

func TestAProxysRequestTimeoutReachesTheRuntimeWithNoReason(t *testing.T) {
	t.Parallel()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusRequestTimeout)
		_, _ = w.Write([]byte("<html><body>408 Request Timeout</body></html>"))
	}))
	defer proxy.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: proxy.URL})
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.CoreV1().Secrets(testNamespace).Get(context.Background(), "s", metav1.GetOptions{})
	var status apierrors.APIStatus
	if !errors.As(err, &status) || status.Status().Code != http.StatusRequestTimeout || status.Status().Reason != metav1.StatusReasonUnknown {
		t.Fatalf("the read through a proxy answering 408 = %v, want a status of code 408 naming no reason", err)
	}
	if !fault.Kubernetes(fault.KubeResend, err).RecognizedTransient() {
		t.Fatalf("launch resend policy did not read the proxy's 408 as busy: %v", err)
	}
}

func TestALaunchsRequestStopsWaitingAtItsDeadline(t *testing.T) {
	t.Parallel()
	const bootTimeout = 400 * time.Millisecond
	for name, tc := range map[string]struct {
		deadline time.Duration
		least    time.Duration
	}{
		"a deadline on its context":  {deadline: 50 * time.Millisecond},
		"no deadline on its context": {least: 200 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(func(o *Options) { o.BootTimeout = bootTimeout }))
			synctest.Test(t, func(t *testing.T) {
				ctx := launching(context.Background())
				start := time.Now()
				bound := start.Add(bootTimeout)
				if tc.deadline != 0 {
					bound = start.Add(tc.deadline)
					var cancel context.CancelFunc
					ctx, cancel = context.WithDeadline(ctx, bound)
					defer cancel()
				}
				sent := 0
				g.kube.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
					sent++
					if !time.Now().Before(bound) {
						t.Errorf("read %d was sent after waiting %s, want before %s", sent, time.Since(start), bound.Sub(start))
					}
					return true, nil, apierrors.NewInternalError(errors.New(etcdThrottle))
				})
				_, err := g.r.kube.CoreV1().Secrets(testNamespace).Get(ctx, "a-secret", metav1.GetOptions{})
				if !apierrors.IsInternalError(err) || !strings.Contains(err.Error(), "the API server answered get secrets a-secret overloaded") {
					t.Fatalf("get through a throttle that never clears = %v, want the server's last answer saying how long it was waited out", err)
				}
				if sent < 2 {
					t.Fatalf("the read was sent %d times, want it sent again inside its deadline", sent)
				}
				if took, budget := time.Since(start), bound.Sub(start); took < tc.least || took > budget {
					t.Fatalf("the read was waited out for %s, want between %s and %s", took, tc.least, budget)
				}
			})
		})
	}
}

func TestABurstOfRelaunchesThroughAThrottlingAPIServerConvergesUncharged(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]error{
		"the feeds refused with 429":        apierrors.NewTooManyRequests("the request has been limited by the API server's flow control", 1),
		"the feeds refused with etcd's 500": apierrors.NewInternalError(errors.New(etcdThrottle)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			burstOfRelaunches(t, refusal)
		})
	}
}

func burstOfRelaunches(t *testing.T, feedRefusal error) {
	const issues = 8
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}
	g := newRig(t, nil, withBreakableFeeds(), withOptions(func(o *Options) { o.BootTimeout = 15 * time.Second }))
	type role struct {
		spec    runtime.SpawnSpec
		machine *supervise.Machine
		clock   *sandboxRelaunchClock
		first   *runtime.Locator
	}
	var all, held []role
	for i := range issues {
		issue := fmt.Sprintf("LEGION-%d", 300+i)
		var name string
		for _, r := range roles {
			token, err := claim.NewToken(testProject, issue, r)
			if err != nil {
				t.Fatal(err)
			}
			spec := testSpec(t, token, r, issue)
			machine, clock := sandboxRelaunchMachine(t, g, spec, supervise.Claim{
				Token: token, Project: spec.Project, Tree: spec.Tree, Issue: issue, Role: r, State: supervise.StateQueued,
			}, time.Hour)
			all = append(all, role{spec: spec, machine: machine, clock: clock, first: startSupervisedSandboxRole(t, g, machine, spec, resumeSession)})
			name = SandboxName(token)
		}
		if i%2 == 0 {
			g.update(g.pod(name), toEarlierLayout)
			g.eventually("the pod store to see "+name+"'s earlier layout", func() bool {
				_, moved := movedLayout(g.r.storedPod(name))
				return moved
			})
		}
	}

	var throttling atomic.Bool
	var sent, tooMany, serverError atomic.Int64
	throttle := func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		switch a.GetVerb() {
		case "get", "create", "update", "patch", "delete":
		default:
			return false, nil, nil
		}
		if !throttling.Load() {
			return false, nil, nil
		}
		n := sent.Add(1)
		if n%5 != 0 {
			return false, nil, nil
		}
		switch (n / 5) % 2 {
		case 0:
			tooMany.Add(1)
			return true, nil, apierrors.NewTooManyRequests("the request has been limited by the API server's flow control", 1)
		default:
			serverError.Add(1)
			return true, nil, etcdThrottled()
		}
	}
	g.dyn.PrependReactor("*", "sandboxes", throttle)
	g.kube.PrependReactor("*", "secrets", throttle)
	g.kube.PrependReactor("*", "pods", throttle)
	throttling.Store(true)
	g.refuseFeeds(feedRefusal)
	testwait.Eventually(t, "the stores' feeds to fail", func() bool { return g.r.sandboxFeed.check() != nil && g.r.podFeed.check() != nil })
	time.AfterFunc(500*time.Millisecond, func() { g.refuseFeeds(nil) })

	type ended struct {
		role
		err error
	}
	relaunched := make(chan ended, len(all))
	for _, r := range all {
		go func() {
			relaunched <- ended{r, r.machine.Handle(g.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *r.first, Kind: runtime.StaleAddress, At: rigNow}})}
		}()
	}
	failed := 0
	for range all {
		select {
		case one := <-relaunched:
			switch {
			case errors.Is(one.err, runtime.ErrAwaitingPodRound):
				held = append(held, one.role)
			case one.err != nil:
				failed++
				t.Errorf("a relaunch of the burst: %v", one.err)
			}
		case <-time.After(time.Minute):
			t.Fatal("the burst of relaunches did not end")
		}
	}
	if failed != 0 {
		t.Fatalf("%d of the burst's %d relaunches failed", failed, len(all))
	}
	if len(held) == 0 {
		t.Fatal("no relaunch of the burst waited for the reports of the pod that it replaces")
	}
	later := g.now.Load().Add(runtime.UnknownReportsBound)
	g.now.Store(&later)
	var fired sync.WaitGroup
	for _, r := range held {
		fired.Go(r.clock.fire)
	}
	fired.Wait()
	throttling.Store(false)
	for _, r := range all {
		if got := r.machine.Claim(); got.State == supervise.StateFailed || got.Budgets.LaunchFailures != 0 || got.Locator == nil {
			t.Errorf("%s after the burst: %s with %d launch failures and locator %v, want launched with none",
				r.spec.Claim, got.State, got.Budgets.LaunchFailures, got.Locator)
		}
	}
	for i := 0; i < issues; i += 2 {
		name := SandboxName(all[i*len(roles)].spec.Claim)
		pod := g.pod(name)
		if pod == nil {
			t.Fatalf("%s has no pod after the burst, want its replacement", name)
		}
		if _, moved := movedLayout(pod); moved {
			t.Errorf("%s still runs the layout before one container after the burst, want its pod replaced", name)
		}
	}
	if tooMany.Load() == 0 || serverError.Load() == 0 {
		t.Fatalf("the throttle answered %d requests 429 and %d 500 of %d sent; want some of each", tooMany.Load(), serverError.Load(), sent.Load())
	}
	feedRefusals := g.refuseFeeds(nil)
	if feedRefusals == 0 {
		t.Fatal("the server refused none of the informers' lists and watches")
	}
	t.Logf("the throttle answered %d requests 429 and %d 500 of %d sent, and refused %d of the informers' lists and watches",
		tooMany.Load(), serverError.Load(), sent.Load(), feedRefusals)
}

func TestAWriteTheServerAppliedButAnsweredTimedOutIsLaunchedUncharged(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	machine, _, _ := supervisedSandboxMachine(t, g, spec)
	provisioning := secretName(SandboxName(spec.Claim))
	apply := k8stesting.ObjectReaction(g.kube.Tracker())
	var answered atomic.Bool
	g.kube.PrependReactor("create", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		object, err := metaOf(a.(k8stesting.CreateAction).GetObject())
		if err != nil || object.GetName() != provisioning || !answered.CompareAndSwap(false, true) {
			return false, nil, nil
		}
		g.record(a)
		if _, _, err := apply(a); err != nil {
			t.Errorf("apply the create of %s: %v", provisioning, err)
		}
		return true, nil, apierrors.NewTimeoutError("the request did not complete in time", 0)
	})
	g.launcher(spec.Claim)
	if err := machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim}); err != nil {
		t.Fatalf("spawn through a create applied and answered 504: %v", err)
	}
	if !answered.Load() {
		t.Fatalf("the launch never created %s", provisioning)
	}
	if got := machine.Claim(); got.State != supervise.StateLaunching || got.Budgets.LaunchFailures != 0 || got.Locator == nil {
		t.Fatalf("claim after a create applied and answered 504 = %s with %d launch failures and locator %v, want launching with none",
			got.State, got.Budgets.LaunchFailures, got.Locator)
	}
}

func relabelSandbox(t *testing.T, answer func(sent int32, a k8stesting.Action) (bool, k8sruntime.Object, error)) (*rig, *atomic.Int32) {
	t.Helper()
	name := SandboxName(workerToken)
	old := map[string]string{labelProject: testProject, labelTree: "LEGION-100", labelIssue: testTree}
	suspended := sandboxObject(t, name, "uid-moved", modeSuspended, old)
	suspended.Object["status"] = map[string]any{"conditions": []any{map[string]any{
		"type": conditionSuspended, "status": string(metav1.ConditionTrue), "reason": "PodTerminated",
		"lastTransitionTime": rigNow.Format(time.RFC3339), "observedGeneration": suspended.GetGeneration(),
	}}}
	g := newRig(t, []k8sruntime.Object{suspended})
	var sent atomic.Int32
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if !strings.Contains(string(a.(k8stesting.PatchAction).GetPatch()), labelPatchPath(labelTree)) {
			return false, nil, nil
		}
		return answer(sent.Add(1), a)
	})
	return g, &sent
}

func fenceRefused(name string) error {
	return apierrors.NewInvalid(sandboxGVR.GroupVersion().WithKind("Sandbox").GroupKind(), name, nil)
}

func TestARelabelTheServerAppliedButAnsweredTimedOutGoesOn(t *testing.T) {
	t.Parallel()
	var g *rig
	g, sent := relabelSandbox(t, func(sent int32, a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if sent > 1 {
			return true, nil, fenceRefused(SandboxName(workerToken))
		}
		if _, _, err := applySandboxPatches(generationTracker{g.dyn.Tracker()})(a); err != nil {
			t.Errorf("apply the relabel: %v", err)
		}
		return true, nil, apierrors.NewTimeoutError("the request did not complete in time", 0)
	})
	g.spawn(workerSpec(t))
	if got := g.sandbox(SandboxName(workerToken)).Labels[labelTree]; got != testTree {
		t.Fatalf("the Sandbox is labelled for tree %q after the launch, want %q", got, testTree)
	}
	if got := sent.Load(); got != 2 {
		t.Fatalf("the relabel was sent %d times, want twice: once applied and answered 504, once refused by its fence", got)
	}
}

func TestALastingRefusalOfTheRelabelFailsTheTryAfterOnePatch(t *testing.T) {
	t.Parallel()
	g, sent := relabelSandbox(t, func(int32, k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, fenceRefused(SandboxName(workerToken))
	})
	g.launcher(workerToken)
	if _, err := g.r.Spawn(g.ctx, workerSpec(t)); err == nil || !strings.Contains(err.Error(), "relabel sandbox") {
		t.Fatalf("Spawn through a lasting refusal of the relabel = %v, want the refusal", err)
	}
	if got := sent.Load(); got != 1 {
		t.Fatalf("the relabel was sent %d times, want once", got)
	}
}

func TestARelabelReadsAgainAfterAConcurrentStatusUpdate(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	const written = "rv-status-written"
	old := map[string]string{labelProject: testProject, labelTree: "LEGION-100", labelIssue: testTree}
	var g *rig
	var armed atomic.Bool
	hooks := &sandboxHooks{
		beforeDelete: func(string) {},
		afterGet: func(read string) {
			if read == name && armed.CompareAndSwap(true, false) {
				setResourceVersion(g, name, written)
			}
		},
	}
	g = newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-moved", modeSuspended, old)}, withSandboxHooks(hooks), withoutController())
	l, err := g.r.prepare(workerSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	seeded := g.sandbox(name).ResourceVersion
	armed.Store(true)
	relabelled, err := g.r.ensureSandbox(g.ctx, l)
	if err != nil {
		t.Fatalf("relabel a Sandbox written since the launch read it: %v", err)
	}
	if armed.Load() {
		t.Fatal("the launch never read the Sandbox, so nothing wrote it between the read and the relabel")
	}
	if relabelled.UID != "uid-moved" || relabelled.Labels[labelTree] != testTree {
		t.Fatalf("the relabel answered %s labelled for tree %q, want uid-moved labelled for %q", relabelled.UID, relabelled.Labels[labelTree], testTree)
	}
	if s := g.sandbox(name); s == nil || s.UID != "uid-moved" || s.Labels[labelTree] != testTree {
		t.Fatalf("the Sandbox after the relabel = %+v, want uid-moved kept and labelled for tree %s", s, testTree)
	}
	if remade := sandboxRemakes(g, name); len(remade) != 0 {
		t.Fatalf("the relabel sent %v of the Sandbox, want it kept", remade)
	}
	var relabels []string
	for _, w := range g.writes() {
		if w.resource == "sandboxes" && w.verb == "patch" && w.name == name && strings.Contains(w.patch, labelPatchPath(labelTree)) {
			relabels = append(relabels, w.patch)
		}
	}
	stale := fmt.Sprintf(`{"op":"test","path":"/metadata/resourceVersion","value":%q}`, seeded)
	fresh := `{"op":"test","path":"/metadata/resourceVersion","value":"` + written + `"}`
	if len(relabels) != 2 || !strings.Contains(relabels[0], stale) || !strings.Contains(relabels[1], fresh) {
		t.Fatalf("relabel patches %q; want two: the first fenced to the version read before the write (%s) and refused, the second fenced to the version read again (%s)",
			relabels, stale, fresh)
	}
}

//nolint:paralleltest // it holds awaitPodGone's wall-clock span to 1.3 s of its 1 s budget, a bound other tests' load would move.
func TestARequestInsideALaunchsWaitEndsWithTheWaitsBudget(t *testing.T) {
	const boot = time.Second
	name := SandboxName(workerToken)
	labels := map[string]string{labelProject: testProject, labelTree: testTree, labelIssue: testTree}
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, name, "uid-waited", modeSuspended, labels),
		podObject(name, "uid-old-pod", "uid-waited", labels, runningStatus()),
	}, withoutController(), withOptions(func(o *Options) { o.BootTimeout = boot }))
	g.kube.PrependReactor("get", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, nil, apierrors.NewInternalError(errors.New(etcdThrottle))
	})
	time.AfterFunc(boot*7/10, func() { _ = g.kube.Tracker().Delete(podsGVR, testNamespace, name) })
	start := time.Now()
	_, err := g.r.awaitPodGone(launching(g.ctx), g.sandbox(name), false)
	took := time.Since(start)
	if err == nil {
		t.Fatal("awaitPodGone through a read answered overloaded throughout = nil, want it to end with an error")
	}
	if took > boot*13/10 {
		t.Fatalf("awaitPodGone took %s, past its %s budget: %v", took, boot, err)
	}
}
