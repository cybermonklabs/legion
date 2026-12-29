package sandbox

import (
	"context"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func secretRequests(g *rig) []action {
	var secrets []action
	for _, request := range g.requests() {
		if request.resource == "secrets" {
			secrets = append(secrets, request)
		}
	}
	return secrets
}

func wantBound(t *testing.T, g *rig, name, pod string, roles ...claim.Role) {
	t.Helper()
	for _, role := range roles {
		secret := roleSecretName(name, role)
		if bound := g.secret(secret).Annotations[launcherPodUIDAnnotation]; bound != pod {
			t.Fatalf("%s binds pod %q, want %q", secret, bound, pod)
		}
	}
}

func TestAPodTheControllerRecreatedIsBoundAtItsLaunchersHello(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := workerSpec(t)
	first := g.spawn(spec)
	name := first.Sandbox.Name
	recreated := g.recreatePod(name, first.Sandbox.PodUID)
	g.clearActions()

	accept := g.r.LauncherResolver()
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleReviewer, claim.RoleArchitect} {
		if handler, _, reason := accept(rigLauncherHello(g, name, recreated, role)); handler == nil {
			t.Fatalf("the %s launcher of the recreated pod %s was refused: %s", role, recreated, reason)
		}
	}
	tester := redial(t, g, spec.Claim, 0, false)

	wantBound(t, g, name, recreated, claim.Roles...)
	var want []string
	for _, role := range claim.Roles {
		want = append(want, roleSecretName(name, role))
	}
	if updated := secretUpdates(g.writes()); !slices.Equal(slices.Sorted(slices.Values(updated)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("the hellos updated %v, want each role Secret of the pod once: %v", updated, want)
	}

	next := g.resumeNext(first, &spec)
	if next.Sandbox.PodUID != recreated {
		t.Fatalf("the tester's next launch ran in pod %s, want the recreated pod %s kept", next.Sandbox.PodUID, recreated)
	}
	if got := tester.commands(); got != "start 2" {
		t.Fatalf("the tester's launcher the binding accepted was sent %q, want generation 2 started", got)
	}
}

func TestAHelloBindsNoPodButTheSandboxsCurrentLiveOne(t *testing.T) {
	t.Parallel()
	for label, tc := range map[string]struct {
		owned bool
		edit  func(*corev1.Pod, *string)
	}{
		"a pod the Sandbox does not own": {},
		"a pod being deleted": {owned: true, edit: func(p *corev1.Pod, _ *string) {
			now := metav1.Now()
			p.DeletionTimestamp = &now
		}},
		"a pod that ran to its end":   {owned: true, edit: func(p *corev1.Pod, _ *string) { p.Status.Phase = corev1.PodFailed }},
		"a token that is not current": {owned: true, edit: func(_ *corev1.Pod, token *string) { *token = "not-the-token" }},
	} {
		t.Run(label, func(t *testing.T) {
			g := newRig(t, nil)
			first := g.spawn(workerSpec(t))
			name := first.Sandbox.Name
			g.setHold(true)
			if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
				t.Fatal(err)
			}
			g.eventually("the pod store to lose the bound pod", func() bool { return g.r.storedPod(name) == nil })
			owner := ""
			if tc.owned {
				owner = string(g.sandbox(name).UID)
			}
			const stranger = "uid-pod-unbound"
			pod := podObject(name, stranger, owner, claimLabels(claim.RoleTester), runningStatus())
			hello := rigLauncherHello(g, name, stranger, claim.RoleTester)
			if tc.edit != nil {
				tc.edit(pod, &hello.Token)
			}
			if err := g.kube.Tracker().Add(pod); err != nil {
				t.Fatal(err)
			}
			g.eventually("the pod store to hold the unbound pod", func() bool {
				held := g.r.storedPod(name)
				return held != nil && string(held.UID) == stranger
			})
			g.clearActions()

			if handler, _, reason := g.r.LauncherResolver()(hello); handler != nil || reason == "" {
				t.Fatalf("the hello from %s was accepted (reason %q)", stranger, reason)
			}
			if requests := secretRequests(g); len(requests) > 0 {
				t.Fatalf("the refused hello sent %v", requests)
			}
			wantBound(t, g, name, first.Sandbox.PodUID, claim.Roles...)
		})
	}
}

func TestABindingAtAHelloChecksTheTokenItsSecretHoldsNow(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	first := g.spawn(workerSpec(t))
	name := first.Sandbox.Name
	recreated := g.recreatePod(name, first.Sandbox.PodUID)
	secret := roleSecretName(name, claim.RoleTester)
	stale := rigLauncherHello(g, name, recreated, claim.RoleTester)
	editSecret(g, secret, func(s *corev1.Secret) { s.Data[LauncherTokenFile] = []byte("launcher-token-written-since") })
	if held, ok := g.r.launcherAuth.lookup(secret, g.sandbox(name).UID); !ok || held.hash != sha256.Sum256([]byte(stale.Token)) {
		t.Fatal("the runtime does not hold the token the Secret held before, so this test proves nothing")
	}
	g.clearActions()
	accept := g.r.LauncherResolver()

	if handler, _, reason := accept(stale); handler != nil {
		t.Fatalf("the hello with the token the Secret no longer holds was accepted (reason %q)", reason)
	}
	if updated := secretUpdates(g.writes()); len(updated) > 0 {
		t.Fatalf("the refused hello updated %v, want no Secret written", updated)
	}
	wantBound(t, g, name, first.Sandbox.PodUID, claim.Roles...)

	g.clearActions()
	if handler, _, reason := accept(stale); handler != nil {
		t.Fatalf("the stale token's next hello was accepted (reason %q)", reason)
	}
	if requests := g.requests(); len(requests) > 0 {
		t.Fatalf("the stale token's next hello sent %v, want it refused from memory", requests)
	}
	if handler, _, reason := accept(rigLauncherHello(g, name, recreated, claim.RoleTester)); handler == nil {
		t.Fatalf("the hello with the token the Secret holds was refused: %s", reason)
	}
	wantBound(t, g, name, recreated, claim.RoleTester)
}

func TestAHelloBindsNoPodWhoseLaunchTurnIsHeld(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	first := g.spawn(workerSpec(t))
	name := first.Sandbox.Name
	recreated := g.recreatePod(name, first.Sandbox.PodUID)
	release, err := g.r.lockPod(g.ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	g.clearActions()

	select {
	case reason := <-helloAsync(g, rigLauncherHello(g, name, recreated, claim.RoleTester)):
		if reason == "" {
			t.Fatal("the hello was accepted while its pod's launch turn was held")
		}
	case <-time.After(apiTimeout / 3):
		t.Fatal("the hello waited for its pod's held launch turn")
	}
	if requests := secretRequests(g); len(requests) > 0 {
		t.Fatalf("the hello refused under the held turn sent %v", requests)
	}

	release()
	if handler, _, reason := g.r.LauncherResolver()(rigLauncherHello(g, name, recreated, claim.RoleTester)); handler == nil {
		t.Fatalf("the hello after the turn was given back was refused: %s", reason)
	}
	wantBound(t, g, name, recreated, claim.RoleTester)
}

func TestABindingAtAHelloThatCannotReadItsPodIsLogged(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	g := newRig(t, nil, withBreakableFeeds(), withOptions(func(o *Options) { o.Log = slogTo(logs) }))
	first := g.spawn(workerSpec(t))
	name := first.Sandbox.Name
	recreated := g.recreatePod(name, first.Sandbox.PodUID)
	sandboxUID := g.sandbox(name).UID
	hash := sha256.Sum256(g.secret(roleSecretName(name, claim.RoleTester)).Data[LauncherTokenFile])
	g.refuseFeeds(apierrors.NewServiceUnavailable("the API server refuses the informers' lists and watches"))
	testwait.Eventually(t, "the stores to refuse to answer", func() bool {
		_, err := g.r.view(name)
		return err != nil
	})

	err := g.r.bindCurrentPod(name, sandboxUID, types.UID(recreated), claim.RoleTester, hash)
	if err == nil || errors.Is(err, errDeclined) {
		t.Fatalf("the binding over stores that cannot answer = %v, want it failed", err)
	}
	if logged := logs.String(); !strings.Contains(logged, "sandbox runtime: binding the role launchers of a pod made outside a launch failed") {
		t.Fatalf("the binding failed with %v and logged no failure", err)
	}
}

type blockingLimiter struct {
	blocked  atomic.Bool
	waiting  chan struct{}
	checked  chan struct{}
	released chan struct{}
	passing  sync.Once
	letting  sync.Once
}

func newBlockingLimiter(t *testing.T) *blockingLimiter {
	l := &blockingLimiter{waiting: make(chan struct{}, 1), checked: make(chan struct{}), released: make(chan struct{})}
	t.Cleanup(l.release)
	return l
}

func (l *blockingLimiter) awaitHeld(t *testing.T, guard time.Duration) {
	t.Helper()
	select {
	case <-l.waiting:
	case <-time.After(guard):
		t.Fatal("no request reached the limiter to be held")
	}
}

func (l *blockingLimiter) pass() { l.passing.Do(func() { close(l.checked) }) }

func (l *blockingLimiter) release() {
	l.blocked.Store(false)
	l.pass()
	l.letting.Do(func() { close(l.released) })
}

func (l *blockingLimiter) Wait(ctx context.Context) error {
	if !l.blocked.Load() {
		return nil
	}
	select {
	case l.waiting <- struct{}{}:
	default:
	}
	<-l.checked
	select {
	case <-l.released:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *blockingLimiter) Accept()         {}
func (l *blockingLimiter) TryAccept() bool { return !l.blocked.Load() }
func (l *blockingLimiter) Stop()           {}
func (l *blockingLimiter) QPS() float32    { return 50 }

func helloAsync(g *rig, hello shimwire.LauncherHello) <-chan string {
	refused := make(chan string, 1)
	go func() {
		handler, _, reason := g.r.LauncherResolver()(hello)
		if handler != nil {
			reason = ""
		}
		refused <- reason
	}()
	return refused
}

func TestAHelloNeverJoinsABindingAnotherTokenBegan(t *testing.T) {
	t.Parallel()
	for label, second := range map[string]func(g *rig, name string) (claim.Role, [sha256.Size]byte){
		"a hello of another role": func(g *rig, name string) (claim.Role, [sha256.Size]byte) {
			return claim.RoleArchitect, sha256.Sum256(g.secret(roleSecretName(name, claim.RoleArchitect)).Data[LauncherTokenFile])
		},
		"a hello of the same role with another token": func(*rig, string) (claim.Role, [sha256.Size]byte) {
			return claim.RoleTester, sha256.Sum256([]byte("another-launcher-token"))
		},
	} {
		t.Run(label, func(t *testing.T) {
			const guard = 10 * time.Second
			limiter := newBlockingLimiter(t)
			g := newRig(t, nil, withClientLimiter(limiter))
			first := g.spawn(workerSpec(t))
			name := first.Sandbox.Name
			recreated := g.recreatePod(name, first.Sandbox.PodUID)
			limiter.blocked.Store(true)

			tester := helloAsync(g, rigLauncherHello(g, name, recreated, claim.RoleTester))
			limiter.awaitHeld(t, guard)
			v, err := g.r.view(name)
			if err != nil || v.pod == nil || string(v.pod.UID) != recreated {
				t.Fatalf("the stores hold pod %v (%v), want the recreated pod %s", v.pod, err, recreated)
			}
			role, hash := second(g, name)
			joining, cancel := context.WithTimeout(g.ctx, guard)
			defer cancel()
			if err := g.r.bindAtHello(joining, v.sandbox, v.pod, role, hash); !errors.Is(err, errTurnHeld) {
				t.Fatalf("the %s binding with another token answered %v, want it declined at once for the turn the tester's binding holds", role, err)
			}

			limiter.release()
			select {
			case reason := <-tester:
				if reason != "" {
					t.Fatalf("the tester's hello was refused once its binding went on: %s", reason)
				}
			case <-time.After(guard):
				t.Fatal("the tester's hello was not answered once its binding went on")
			}
			wantBound(t, g, name, recreated, claim.Roles...)
		})
	}
}

func TestABindingAtAHelloGivesItsPodsTurnBackAtItsDeadline(t *testing.T) {
	t.Parallel()
	const bound, guard = 200 * time.Millisecond, 10 * time.Second
	limiter := newBlockingLimiter(t)
	g := newRig(t, nil, withClientLimiter(limiter))
	first := g.spawn(workerSpec(t))
	name := first.Sandbox.Name
	recreated := g.recreatePod(name, first.Sandbox.PodUID)
	g.r.helloBindBound = bound
	limiter.blocked.Store(true)

	refused := helloAsync(g, rigLauncherHello(g, name, recreated, claim.RoleTester))
	limiter.awaitHeld(t, guard)
	if release, free := g.r.tryLockPod(name); free {
		release()
		t.Fatal("the pod's launch turn was free while its binding's request waited, so this test proves nothing")
	}
	limiter.pass()

	taking, cancel := context.WithTimeout(g.ctx, guard)
	defer cancel()
	release, err := g.r.lockPod(taking, name)
	if err != nil {
		t.Fatalf("the pod's launch turn was still held %s into its binding, whose bound is %s: %v", guard, bound, err)
	}
	release()
	select {
	case reason := <-refused:
		if reason == "" {
			t.Fatal("the hello whose binding ran out of its bound was accepted")
		}
	case <-time.After(guard):
		t.Fatal("the hello whose binding ran out of its bound was not answered")
	}
}

func TestABindingAtAHelloThatFailedWaitsOutTheRetryInterval(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	first := g.spawn(workerSpec(t))
	name := first.Sandbox.Name
	recreated := g.recreatePod(name, first.Sandbox.PodUID)
	var refuse atomic.Bool
	refuse.Store(true)
	g.kube.PrependReactor("update", "secrets", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		if refuse.Load() {
			return true, nil, apierrors.NewForbidden(corev1.Resource("secrets"), name, errors.New("the binding is refused"))
		}
		return false, nil, nil
	})
	g.clearActions()
	accept := g.r.LauncherResolver()

	if handler, _, reason := accept(rigLauncherHello(g, name, recreated, claim.RoleTester)); handler != nil {
		t.Fatalf("the tester's hello was accepted while its pod's binding was refused (reason %q)", reason)
	}
	tried := len(secretRequests(g))
	if tried == 0 {
		t.Fatal("the first hello sent no Secret request, so the binding was never tried and this test proves nothing")
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleArchitect} {
		if handler, _, reason := accept(rigLauncherHello(g, name, recreated, role)); handler != nil {
			t.Fatalf("the %s hello was accepted inside the retry interval (reason %q)", role, reason)
		}
	}
	if again := len(secretRequests(g)); again != tried {
		t.Fatalf("the hellos inside the retry interval sent %d Secret requests, want none after the failed binding's %d", again-tried, tried)
	}

	refuse.Store(false)
	g.advance(credentialRetry)
	if handler, _, reason := accept(rigLauncherHello(g, name, recreated, claim.RoleTester)); handler == nil {
		t.Fatalf("the tester's hello after the retry interval was refused: %s", reason)
	}
	wantBound(t, g, name, recreated, claim.Roles...)
}
