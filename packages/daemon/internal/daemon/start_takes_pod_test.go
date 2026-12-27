package daemon

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type waitingStart struct {
	*podUpdateRig
	role claim.Role
}

func startThatCannotRun(t *testing.T, others ...podUpdateRole) *waitingStart {
	t.Helper()
	return startThatCannotRunWith(t, podUpdateRigOptions{}, others...)
}

func startThatCannotRunWith(t *testing.T, opts podUpdateRigOptions, others ...podUpdateRole) *waitingStart {
	t.Helper()
	const role = claim.RoleTester
	return cannotRun(newPodUpdateRigWith(t, opts, append(others, podUpdateRole{role: role, state: supervise.StateQueued})...), role)
}

func cannotRun(rig *podUpdateRig, role claim.Role) *waitingStart {
	rig.rt.CannotRunIn(podUpdatePod, rig.tokens[role], "it was built without "+string(role))
	return &waitingStart{podUpdateRig: rig, role: role}
}

func (w *waitingStart) scriptsLaunch() {
	w.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(w.tokens[w.role], podUpdateIssue, podUpdatePod)})
}

func (w *waitingStart) firstTry() error {
	w.t.Helper()
	w.scriptsLaunch()
	return w.machineOf(w.role).Handle(w.ctx, supervise.RequestSpawn{Claim: w.tokens[w.role]})
}

func (w *waitingStart) nextTry(after time.Duration) {
	w.t.Helper()
	tries := len(w.rt.CallsOf("Spawn"))
	w.scriptsLaunch()
	w.clock.advance(after)
	if ran := w.clock.fireKind(supervise.TimerRelaunch); ran != 1 {
		w.t.Fatalf("%d relaunch timers ran, want the waiting start's one", ran)
	}
	testwait.Eventually(w.t, "the waiting start's next try", func() bool { return len(w.rt.CallsOf("Spawn")) == tries+1 })
	w.settleAll()
}

func (w *waitingStart) wantHeldBy(when string, err error, roles ...claim.Role) {
	w.t.Helper()
	if err != nil {
		if !errors.Is(err, runtime.ErrAwaitingPodRound) {
			w.t.Fatalf("%s the start answered %v, want a wait for its pod", when, err)
		}
		for _, role := range roles {
			if !strings.Contains(err.Error(), string(w.tokens[role])) {
				w.t.Errorf("%s the wait %q does not name the %s, whose turn it waits for", when, err, role)
			}
		}
	}
	if taken := w.rt.CallsOf("StartReplacesPod"); len(taken) != 0 {
		w.t.Fatalf("%s the start replaced the pod: %+v, want it to wait", when, taken)
	}
	if awaited, _ := w.machineOf(w.role).AwaitsPod(); podOf(awaited) != podUpdatePod {
		w.t.Fatalf("%s the start waits for %+v, want pod %s", when, awaited, podUpdatePod)
	}
}

func (w *waitingStart) wantReplacedOnce(when string, ends ...claim.Role) {
	w.t.Helper()
	taken := w.rt.CallsOf("StartReplacesPod")
	if len(taken) != 1 || taken[0].PodUID != podUpdatePod {
		w.t.Fatalf("%s the start replaced %+v, want pod %s once", when, taken, podUpdatePod)
	}
	var want []string
	for _, role := range ends {
		want = append(want, roundClaimName(role, w.tokens[role]))
	}
	slices.Sort(want)
	if got := slices.Sorted(slices.Values(taken[0].Ends)); !slices.Equal(got, want) {
		w.t.Errorf("%s the replacement names the roles %q that it ends, want %q", when, got, want)
	}
	if c := w.claimOf(w.role); c.Locator == nil || podOf(c.Locator) == podUpdatePod {
		w.t.Errorf("%s the role runs at %+v, want it in a new pod", when, c.Locator)
	}
	if c := w.claimOf(w.role); c.Budgets.LaunchFailures != 0 {
		w.t.Errorf("%s the start was charged %d launch failures, want none for its wait", when, c.Budgets.LaunchFailures)
	}
}

func (w *waitingStart) beginsTurn(role claim.Role) {
	w.t.Helper()
	w.clock.advance(time.Second)
	w.handle(role, supervise.StreamTurnStart{Claim: w.tokens[role]})
}

func (w *waitingStart) endsTurn(role claim.Role) {
	w.t.Helper()
	w.clock.advance(time.Second)
	w.handle(role, supervise.StreamTurnEnd{Claim: w.tokens[role]})
	w.settleAll()
}

func TestAStartThatCannotRunInItsPodWaitsUntilNoTurnRunsInIt(t *testing.T) {
	t.Parallel()
	const first, second = claim.RoleImplementer, claim.RoleReviewer
	w := startThatCannotRun(t, readyWorker(first), readyWorker(second))
	w.beginsTurn(first)
	w.wantHeldBy("at its first try", w.firstTry(), first)

	w.beginsTurn(second)
	w.endsTurn(first)
	w.nextTry(time.Minute)
	w.wantHeldBy("while a turn that began during the wait runs", nil)

	w.endsTurn(second)
	w.nextTry(time.Minute)
	w.wantReplacedOnce("once no turn runs", first, second)
}

func TestAStartThatCannotRunInItsPodWaitsThirtyMinutesAtMost(t *testing.T) {
	t.Parallel()
	for _, grace := range []time.Duration{15 * time.Minute, 720 * time.Minute} {
		t.Run("pod_update_grace_minutes "+grace.String(), func(t *testing.T) {
			t.Parallel()
			w := startThatCannotRun(t, readyWorker(claim.RoleImplementer))
			w.s.cfg.PodUpdateGrace = grace
			w.beginsTurn(claim.RoleImplementer)
			w.wantHeldBy("at its first try", w.firstTry(), claim.RoleImplementer)
			w.nextTry(29 * time.Minute)
			w.wantHeldBy("after 29 minutes", nil)
			w.nextTry(time.Minute)
			w.wantReplacedOnce("after 30 minutes", claim.RoleImplementer)
		})
	}
}

func TestAStartThatCannotRunInItsPodReplacesItAtOnceWhereNoTurnRuns(t *testing.T) {
	t.Parallel()
	const idle, background = claim.RoleImplementer, claim.RoleReviewer
	w := startThatCannotRun(t, readyWorker(idle), readyWorker(background))
	w.reportsBackgroundWork(background, "subagent")
	if err := w.firstTry(); err != nil {
		t.Fatalf("the start answered %v, want it launched in a new pod", err)
	}
	w.wantReplacedOnce("beside an idle role and one with background work", idle, background)
}

func TestAStartThatCannotRunInItsPodReplacesNothingWhileTheProjectIsPaused(t *testing.T) {
	t.Parallel()
	const other = claim.RoleImplementer
	var paused atomic.Bool
	w := startThatCannotRunWith(t, podUpdateRigOptions{paused: func() (int64, bool) { return 1, paused.Load() }}, readyWorker(other))
	w.beginsTurn(other)
	w.wantHeldBy("at its first try", w.firstTry(), other)

	paused.Store(true)
	w.endsTurn(other)
	w.clock.advance(startWaitLimit)
	w.clock.fireKind(supervise.TimerRelaunch)
	w.settleAll()
	if taken := w.rt.CallsOf("StartReplacesPod"); len(taken) != 0 {
		t.Fatalf("the start replaced the pod of a paused project: %+v", taken)
	}
}

func TestAStartThatCannotRunInItsPodBeginsItsWaitAgainAfterADaemonRestart(t *testing.T) {
	t.Parallel()
	const other = claim.RoleImplementer
	w := startThatCannotRun(t, readyWorker(other))
	w.beginsTurn(other)
	w.wantHeldBy("at its first try", w.firstTry(), other)
	w.nextTry(20 * time.Minute)

	next := cannotRun(w.restart(), w.role)
	next.scriptsLaunch()
	next.wantHeldBy("at the first try after the restart",
		next.machineOf(next.role).Handle(next.ctx, supervise.RequestSpawn{Claim: next.tokens[next.role], Unfinished: true}), other)
	next.nextTry(29 * time.Minute)
	next.wantHeldBy("29 minutes after the restart", nil)
	next.nextTry(time.Minute)
	next.wantReplacedOnce("30 minutes after the restart", other)
}
