package sandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// refusingLauncher is an authenticated launcher whose stop answer is negative and leaves the
// original child running.
type refusingLauncher struct {
	mu    sync.Mutex
	stops []shimwire.LauncherStop
}

func dialRefusingLauncher(t *testing.T, g *rig, token claim.Token, id string, running uint64) *refusingLauncher {
	t.Helper()
	name := SandboxName(token)
	pod := g.pod(name)
	hello := rigLauncherHello(g, name, string(pod.UID), claim.RoleTester)
	hello.LauncherID = id
	handler, _, reason := g.r.LauncherResolver()(hello)
	if handler == nil {
		t.Fatalf("the resolver refused launcher %s: %s", id, reason)
	}
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	go handler.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	l := &refusingLauncher{}
	go func() {
		writer := shimwire.NewWriter(client)
		if writer.WriteFrame(launcherFirstState(running)) != nil {
			return
		}
		reader := shimwire.NewReader(client)
		for {
			line, err := reader.ReadLine()
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			if stop, ok := frame.(shimwire.LauncherStop); ok {
				l.mu.Lock()
				l.stops = append(l.stops, stop)
				l.mu.Unlock()
				_ = writer.WriteFrame(shimwire.LauncherStopResult{ID: stop.ID, Error: "signal fault"})
			}
		}
	}()
	return l
}

func (l *refusingLauncher) stopCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.stops)
}

func dispatchedTesterPlan(t *testing.T, g *rig, loc runtime.Locator, attempt string, sequence uint64) runtime.RelaunchStopPlan {
	t.Helper()
	plan, err := g.r.PrepareRelaunchStop(g.ctx, loc, claim.RoleTester, loc.Sandbox.Generation, runtime.BackendOmp, false, attempt)
	if err != nil {
		t.Fatal(err)
	}
	plan, err = plan.WithDispatch("dispatch-"+attempt, sequence)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

// A negative answer establishes no causal outcome. Only after the exact transport closes and the
// same authenticated launcher reports the original generation still running is the outlived fact
// returned; a different launcher identity is no barrier and stays unresolved.
func TestANegativeReachStopNeedsTheSameLauncherBeforeItIsOutlived(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reconnect string
		want            runtime.RelaunchStopFindingKind
	}{
		{"same launcher", "l-tester", runtime.RelaunchStopOutlived},
		{"changed launcher", "l-other", runtime.RelaunchStopUnresolved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withWaitsToTheDeadline())
			loc := g.spawn(workerSpec(t))
			dropLauncher(t, g, workerToken)
			first := dialRefusingLauncher(t, g, workerToken, "l-tester", 1)
			g.eventually("the original authenticated launcher", func() bool { return g.r.launchers.originalSession(loc, "l-tester") != nil })
			plan := dispatchedTesterPlan(t, g, loc, "outlived", 1)
			type answer struct {
				finding runtime.RelaunchStopFinding
				err     error
			}
			done := make(chan answer, 1)
			go func() {
				finding, err := g.r.ContinueRelaunchStop(g.ctx, plan, true)
				done <- answer{finding, err}
			}()
			g.eventually("the negative answer and transport close", func() bool {
				return first.stopCount() == 1 && g.r.launchers.originalSession(loc, "l-tester") == nil
			})
			second := dialRefusingLauncher(t, g, workerToken, tc.reconnect, 1)
			got := testwait.Receive(t, "the negative stop's finding", done)
			if got.finding.Kind != tc.want || (tc.want == runtime.RelaunchStopOutlived) != errors.Is(got.err, runtime.ErrProcessOutlivedStop) {
				t.Fatalf("negative stop = %+v, %v; want %s", got.finding, got.err, tc.want)
			}
			if second.stopCount() != 0 {
				t.Fatal("the barrier connection received another stop")
			}
		})
	}
}

// A first dispatch that never began its write can be refused by its own nonce; a later replay
// authorization cannot prove what the first invocation did.
func TestOnlyTheFirstDispatchCanProveItSentNoReachStop(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheDeadline())
	loc := g.spawn(workerSpec(t))
	first := dispatchedTesterPlan(t, g, loc, "not-sent", 1)
	dropLauncher(t, g, workerToken)
	finding, err := g.r.ContinueRelaunchStop(g.ctx, first, true)
	if finding.Kind != runtime.RelaunchStopNotSent || finding.NoSend == nil || finding.NoSend.DispatchID != "dispatch-not-sent" || finding.NoSend.DispatchSequence != 1 || !errors.Is(err, runtime.ErrLauncherNotConnected) {
		t.Fatalf("first dispatch = %+v, %v; want its no-send proof", finding, err)
	}
	replay, err := first.WithDispatch("dispatch-replay", 2)
	if err != nil {
		t.Fatal(err)
	}
	if finding, err := g.r.ContinueRelaunchStop(g.ctx, replay, true); finding.Kind != runtime.RelaunchStopUnresolved || finding.NoSend != nil || err == nil {
		t.Fatalf("replay = %+v, %v; want unresolved", finding, err)
	}
}

// The controller's first answer only proposes the original-Sandbox subaction. Its armed plan
// suspends that Sandbox, a lost patch answer stays unresolved, and the next same-attempt read
// reconciles the applied suspension rather than issuing a second reach request.
func TestTheControllerPodSuspensionIsProposedBeforeItsEffect(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheDeadline())
	loc := g.spawn(controllerSpec(t))
	plan, err := g.r.PrepareRelaunchStop(g.ctx, loc, claim.RoleController, loc.Sandbox.Generation, runtime.BackendOmp, true, "controller")
	if err != nil {
		t.Fatal(err)
	}
	plan, err = plan.WithDispatch("dispatch-controller", 1)
	if err != nil {
		t.Fatal(err)
	}
	dropLauncher(t, g, controllerToken)
	g.clearActions()
	finding, err := g.r.ContinueRelaunchStop(g.ctx, plan, true)
	if err != nil || finding.Kind != runtime.RelaunchStopNeedsPodSuspension || finding.NextPlan == nil {
		t.Fatalf("disconnected controller = %+v, %v; want a proposal", finding, err)
	}
	for _, a := range g.requests() {
		if a.verb == "patch" && a.resource == "sandboxes" {
			t.Fatalf("the proposal patched a Sandbox: %+v", a)
		}
	}
	armed, err := finding.NextPlan.WithDispatch("dispatch-pod", 2)
	if err != nil {
		t.Fatal(err)
	}
	var lose atomic.Bool
	lose.Store(true)
	apply := applySandboxPatches(g.dyn.Tracker())
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if !lose.CompareAndSwap(true, false) || a.(k8stesting.PatchAction).GetName() != loc.Sandbox.Name {
			return false, nil, nil
		}
		_, _, err := apply(a)
		if err != nil {
			t.Errorf("apply the lost patch: %v", err)
		}
		return true, nil, context.DeadlineExceeded
	})
	if finding, err := g.r.ContinueRelaunchStop(g.ctx, armed, true); err == nil || finding.Kind != runtime.RelaunchStopUnresolved {
		t.Fatalf("lost patch answer = %+v, %v; want unresolved", finding, err)
	}
	finding, err = g.r.ContinueRelaunchStop(g.ctx, armed, true)
	if err != nil || finding.Kind != runtime.RelaunchStopEnded || finding.Observation.Locator.Incarnation != loc.Incarnation {
		t.Fatalf("same-attempt reconciliation = %+v, %v; want the original target ended", finding, err)
	}
}

func TestReachStopPreflightRefusesADisconnectedWorkflowLauncherWithoutEffect(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheDeadline())
	loc := g.spawn(workerSpec(t))
	dropLauncher(t, g, workerToken)
	g.clearActions()
	if _, err := g.r.PrepareRelaunchStop(g.ctx, loc, claim.RoleTester, 1, runtime.BackendOmp, false, "attempt-1"); !errors.Is(err, runtime.ErrLauncherNotConnected) {
		t.Fatalf("preflight = %v, want disconnected launcher", err)
	}
	for _, a := range g.requests() {
		if a.verb == "patch" || a.verb == "delete" {
			t.Fatalf("preflight made an effect: %+v", a)
		}
	}
}

func TestReachStopReplaysItsFrozenPayloadAfterLateReconnect(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheDeadline())
	loc := g.spawn(workerSpec(t))
	dropLauncher(t, g, workerToken)
	redial(t, g, workerToken, 1, false)
	g.eventually("the first authenticated reconnect", func() bool {
		return g.r.launchers.originalSession(loc, "l-tester") != nil
	})
	plan, err := g.r.PrepareRelaunchStop(g.ctx, loc, claim.RoleTester, 1, runtime.BackendOmp, false, "attempt-frozen")
	if err != nil {
		t.Fatal(err)
	}
	plan, err = plan.WithDispatch("dispatch-1", 1)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	dropLauncher(t, g, workerToken)
	finding, err := g.r.ContinueRelaunchStop(g.ctx, plan, false)
	if finding.Kind != runtime.RelaunchStopUnresolved {
		t.Fatalf("disconnected observation = %+v, %v", finding, err)
	}
	var restored runtime.RelaunchStopPlan
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	g.r.terminationGrace *= 2
	redialed := redial(t, g, workerToken, 1, false)
	g.eventually("the authenticated launcher's original state", func() bool {
		_, ok := g.r.launchers.state(workerToken, loc.Sandbox.PodUID)
		return ok
	})
	if finding, err := g.r.ContinueRelaunchStop(g.ctx, restored, false); err != nil || finding.Kind != runtime.RelaunchStopUnresolved || redialed.commands() != "" {
		t.Fatalf("observation without authorization = %+v, %v; commands %s", finding, err, redialed.commands())
	}
	restored, err = restored.WithDispatch("dispatch-2", 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.ContinueRelaunchStop(g.ctx, restored, true); err != nil {
		t.Fatal(err)
	}
	redialed.mu.Lock()
	var got shimwire.LauncherStop
	for _, frame := range redialed.got {
		if stop, ok := frame.(shimwire.LauncherStop); ok {
			got = stop
		}
	}
	redialed.mu.Unlock()
	if !reflect.DeepEqual(got, plan.Data().LauncherStop) {
		t.Fatalf("replayed stop = %+v, want original %+v", got, plan.Data().LauncherStop)
	}
	g.eventually("the original target's end", func() bool {
		finding, err := g.r.ContinueRelaunchStop(g.ctx, restored, false)
		return err == nil && finding.Kind == runtime.RelaunchStopEnded && finding.Observation.Locator.Incarnation == loc.Incarnation
	})
}

func TestReachStopNeverTargetsANewerGeneration(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withWaitsToTheDeadline())
	loc := g.spawn(workerSpec(t))
	plan, err := g.r.PrepareRelaunchStop(g.ctx, loc, claim.RoleTester, 1, runtime.BackendOmp, false, "attempt-old")
	if err != nil {
		t.Fatal(err)
	}
	plan, err = plan.WithDispatch("dispatch", 1)
	if err != nil {
		t.Fatal(err)
	}
	g.reportLauncher(workerToken, shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: 2}})
	before := len(g.sent(workerToken))
	finding, err := g.r.ContinueRelaunchStop(context.Background(), plan, true)
	if err != nil || finding.Kind != runtime.RelaunchStopEnded || len(g.sent(workerToken)) != before {
		t.Fatalf("old target reconciliation = %+v, %v; a newer generation must receive no stop", finding, err)
	}
}
