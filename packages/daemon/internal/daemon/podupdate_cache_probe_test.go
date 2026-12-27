package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func breakingCacheRig(t *testing.T) (*podUpdateRig, *podUpdateCacheRuntime) {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	gate := &podUpdateCacheRuntime{Runtime: rig.rt, ready: map[ghrepo.Repository]bool{roundTestRepository: true}}
	rig.s.runtime = gate
	rig.drifts(roundBreakingDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "")
	rig.settleAll()
	rig.clockAt(podUpdateBound.Add(time.Minute))
	return rig, gate
}

func keepCapableColdRig(t *testing.T) (*podUpdateRig, *podUpdateCacheRuntime) {
	t.Helper()
	return coldRoundRig(t, podUpdateBound.Add(time.Minute), false)
}

func coldRoundRig(t *testing.T, at time.Time, answered bool) (*podUpdateRig, *podUpdateCacheRuntime) {
	t.Helper()
	worker, held := readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester)
	worker.round, worker.reasons, worker.signalled = podUpdateRound, requestedPodUpdateReasons, answered
	held.round, held.reasons, held.signalled = podUpdateRound, requestedPodUpdateReasons, answered
	rig := newPodUpdateRig(t, worker, held)
	gate := &podUpdateCacheRuntime{Runtime: rig.rt}
	rig.s.runtime = gate
	rig.clockAt(at)
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	return rig, gate
}

func podlessCacheRig(t *testing.T) (*podUpdateRig, *podUpdateCacheRuntime) {
	t.Helper()
	held := podlessMember(claim.RoleImplementer, supervise.StateLaunching, false)
	answered := answeredThenSuspended(claim.RoleTester)
	held.reasons, answered.reasons = roundBreakingDrift, roundBreakingDrift
	rig := newPodUpdateRig(t, held, answered)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	gate := &podUpdateCacheRuntime{Runtime: rig.rt, ready: map[ghrepo.Repository]bool{roundTestRepository: true}}
	rig.s.runtime = gate
	rig.clockAt(podUpdateBound.Add(time.Minute))
	return rig, gate
}

func (r *podUpdateCacheRuntime) holdNextCheck() (entered <-chan struct{}, answer func()) {
	in, out := make(chan struct{}), make(chan struct{})
	r.OnCheck(func(ctx context.Context) error {
		r.OnCheck(nil)
		close(in)
		select {
		case <-out:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	return in, sync.OnceFunc(func() { close(out) })
}

func (r *podUpdateRig) walkAway() <-chan struct{} {
	r.t.Helper()
	var mu sync.Mutex
	ended := false
	r.t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		ended = true
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.s.walkFrom(r.ctx, func() []supervise.Claim {
			claims, err := snapshotClaims(r.ctx, r.st, r.sup.project)
			if err != nil {
				mu.Lock()
				if !ended {
					r.t.Errorf("read the claims for the walk: %v", err)
				}
				mu.Unlock()
			}
			return claims
		})
	}()
	return done
}

func (r *podUpdateRig) awaitTimer(kind supervise.TimerKind) time.Duration {
	r.t.Helper()
	testwait.Eventually(r.t, "one "+string(kind)+" timer armed", func() bool { return r.clock.liveOfKind(kind) == 1 })
	return r.clock.delaysOfKind(kind)[0]
}

func (r *podUpdateRig) fireTimer(kind supervise.TimerKind) {
	r.t.Helper()
	r.clock.advance(r.awaitTimer(kind))
	r.clock.fireKind(kind)
}

func (r *podUpdateRig) decisions() []map[string]any {
	r.t.Helper()
	return loggedLines(r.t, r.logs.String(), "supervise: pod update replacement decided")
}

func (r *podUpdateRig) operations() []map[string]any {
	r.t.Helper()
	return loggedLines(r.t, r.logs.String(), "supervise: pod update replacement operation completed")
}

func (r *podUpdateRig) outcomes() []any {
	r.t.Helper()
	var outcomes []any
	for _, op := range r.operations() {
		outcomes = append(outcomes, op["outcome"])
	}
	return outcomes
}

func (r *podUpdateRig) runtimeCalls() int {
	n := 0
	for _, call := range r.rt.Calls() {
		switch call.Method {
		case "ReplacePod", "ReplacePodNotDue", "ReplacePodNoPod", "ReplaceIssuePod", "ReplaceIssuePodNotDue", "ReplaceIssuePodNoPod":
			n++
		}
	}
	return n
}

func (r *podUpdateRig) decidedAt(line map[string]any) time.Time {
	r.t.Helper()
	decided, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["decidedAt"]))
	if err != nil {
		r.t.Fatalf("decision %+v has no time: %v", line, err)
	}
	return decided
}

func (r *podUpdateRig) wantDecidedWithin(line map[string]any, cleared time.Time, within time.Duration) {
	r.t.Helper()
	if decided := r.decidedAt(line); decided.Before(cleared) || decided.After(cleared.Add(within)) {
		r.t.Fatalf("decision at %s, %s after the hold cleared at %s, want within %s", decided, decided.Sub(cleared), cleared, within)
	}
}

func TestPodUpdateACacheHoldDecidesNothingUntilItClears(t *testing.T) {
	t.Parallel()
	cold := func(gate *podUpdateCacheRuntime) { gate.setReady(roundTestRepository, false) }
	warm := func(gate *podUpdateCacheRuntime) { gate.setReady(roundTestRepository, true) }
	for _, tc := range []struct {
		name        string
		rig         func(*testing.T) (*podUpdateRig, *podUpdateCacheRuntime)
		hold, clear func(*podUpdateCacheRuntime)
		replaced    func(*podUpdateRig) int
	}{
		{
			name: "the informer finds the cache cold", rig: breakingCacheRig, hold: cold, clear: warm,
			replaced: func(r *podUpdateRig) int { return len(r.replacements()) },
		},
		{
			name: "the live check refuses", rig: breakingCacheRig,
			hold:     func(gate *podUpdateCacheRuntime) { gate.setRefusal(errors.New("the cache Sandbox is being deleted")) },
			clear:    func(gate *podUpdateCacheRuntime) { gate.setRefusal(nil) },
			replaced: func(r *podUpdateRig) int { return len(r.replacements()) },
		},
		{
			name: "a replacement by issue, the informer finding the cache cold", rig: podlessCacheRig, hold: cold, clear: warm,
			replaced: func(r *podUpdateRig) int { return len(r.issueReplacements()) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, gate := tc.rig(t)
			tc.hold(gate)
			for range 3 {
				rig.tick()
				rig.settleAll()
				rig.clock.advance(time.Minute)
			}
			if lines, calls := rig.decisions(), rig.runtimeCalls(); len(lines) != 0 || calls != 0 {
				t.Fatalf("walks under the cache hold logged decisions %+v and made %d runtime calls, want neither", lines, calls)
			}
			if ops := rig.operations(); len(ops) != 0 {
				t.Fatalf("walks under the cache hold logged operations %+v, want none: a hold that reads nothing is no operation", ops)
			}
			if notices := rig.notices(); len(notices) != 1 {
				t.Fatalf("the controller was told %+v of the round the cache holds past its bound, want once", notices)
			}

			tc.clear(gate)
			cleared := rig.clock.Now()
			rig.tick()
			rig.settleAll()
			lines := rig.decisions()
			if len(lines) != 1 {
				t.Fatalf("the walk after the hold cleared logged decisions %+v, want one", lines)
			}
			rig.wantDecidedWithin(lines[0], cleared, 2*time.Minute)
			if n := tc.replaced(rig); n != 1 {
				t.Fatalf("the walk after the hold cleared replaced the pod %d times, want once", n)
			}
		})
	}
}

func TestPodUpdateADecisionComesWithinTwoMinutesOfTheCacheClearing(t *testing.T) {
	t.Parallel()
	const within = 2*time.Minute - 20*time.Second
	t.Run("through a probe, in its slowest order", func(t *testing.T) {
		t.Parallel()
		rig, gate := keepCapableColdRig(t)
		release := make(chan struct{})
		rig.rt.HoldWorkspaceWork(release)
		t.Cleanup(sync.OnceFunc(func() { close(release) }))
		walked := rig.walkAway()
		testwait.Eventually(t, "the probe's read to begin", func() bool { return rig.workspaceReads() == 1 })
		if err := rig.sup.awaitUpdateTold(rig.ctx); err != nil {
			t.Fatalf("wait for the told marks the replacement would find being written: %v", err)
		}
		rig.fireTimer(podUpdateCacheTimer)
		rig.awaitTimer(podUpdateCacheTimer)
		rig.rt.HoldWorkspaceWork(nil)
		gate.setReady(roundTestRepository, true)
		cleared := rig.clock.Now()

		entered, answer := gate.holdNextCheck()
		rig.fireTimer(podUpdateCacheTimer)
		testwait.Receive(t, "the probe's live check", entered)
		turn := rig.s.podUpdateWalkTurn()
		turn <- struct{}{}
		rig.clock.advance(rig.awaitTimer(podUpdateCacheCheckTimer) - time.Millisecond)
		next, answerNext := gate.holdNextCheck()
		answer()
		testwait.Eventually(t, "the probe to end", func() bool { return len(rig.operations()) == 1 })
		rig.clock.advance(defaultPodRoundRecordBound)
		<-turn
		testwait.Receive(t, "the live check of the operation the probe's walk starts", next)
		rig.clock.advance(rig.awaitTimer(podUpdateCacheCheckTimer) - time.Millisecond)
		answerNext()
		testwait.Receive(t, "the walks to end", walked)

		lines := rig.decisions()
		if len(lines) != 1 {
			t.Fatalf("decisions %+v, want one", lines)
		}
		rig.wantDecidedWithin(lines[0], cleared, within)
	})
	t.Run("through a probe whose read ends after the cache clears", func(t *testing.T) {
		t.Parallel()
		rig, gate := keepCapableColdRig(t)
		release := make(chan struct{})
		rig.rt.HoldWorkspaceWork(release)
		free := sync.OnceFunc(func() { close(release) })
		t.Cleanup(free)
		walked := rig.walkAway()
		testwait.Eventually(t, "the probe's read to begin", func() bool { return rig.workspaceReads() == 1 })
		if err := rig.sup.awaitUpdateTold(rig.ctx); err != nil {
			t.Fatalf("wait for the told marks the replacement would find being written: %v", err)
		}
		rig.awaitTimer(podUpdateCacheTimer)
		rig.rt.HoldWorkspaceWork(nil)
		gate.setReady(roundTestRepository, true)
		cleared := rig.clock.Now()
		free()
		testwait.Receive(t, "the walk the probe asked for", walked)

		if got := rig.outcomes(); len(got) != 2 || got[0] != "cancelled" || got[1] != "completed" {
			t.Fatalf("operations ended %v, want the probe cancelled by its check at the read's end and then the decided replacement completed", got)
		}
		lines := rig.decisions()
		if len(lines) != 1 {
			t.Fatalf("decisions %+v, want one", lines)
		}
		rig.wantDecidedWithin(lines[0], cleared, within)
		if reads := rig.workspaceReads(); reads != 2 {
			t.Fatalf("workspace reads %d, want the probe's and the decision's own", reads)
		}
	})
	t.Run("for a round that breaks its pod, in its slowest order", func(t *testing.T) {
		t.Parallel()
		rig, gate := breakingCacheRig(t)
		gate.setReady(roundTestRepository, false)
		rig.tick()
		rig.settleAll()
		if lines := rig.decisions(); len(lines) != 0 {
			t.Fatalf("the walk under a cold cache logged decisions %+v, want none", lines)
		}
		gate.setReady(roundTestRepository, true)
		cleared := rig.clock.Now()

		rig.clock.advance(orphanSweepInterval)
		turn := rig.s.podUpdateWalkTurn()
		turn <- struct{}{}
		entered, answer := gate.holdNextCheck()
		walked := rig.walkAway()
		rig.clock.advance(defaultPodRoundRecordBound)
		<-turn
		testwait.Receive(t, "the operation's live check", entered)
		rig.clock.advance(rig.awaitTimer(podUpdateCacheCheckTimer) - time.Millisecond)
		answer()
		testwait.Receive(t, "the walk to end", walked)

		lines := rig.decisions()
		if len(lines) != 1 {
			t.Fatalf("decisions %+v, want one", lines)
		}
		rig.wantDecidedWithin(lines[0], cleared, within)
	})
}

func TestPodUpdateALiveCacheCheckPastItsBoundHoldsAndTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	rig, gate := breakingCacheRig(t)
	for range 2 {
		entered, _ := gate.holdNextCheck()
		walked := rig.walkAway()
		testwait.Receive(t, "the operation's live check", entered)
		rig.fireTimer(podUpdateCacheCheckTimer)
		testwait.Receive(t, "the walk to end", walked)
		rig.settleAll()
		rig.clock.advance(time.Minute)
	}
	if lines, calls := rig.decisions(), rig.runtimeCalls(); len(lines) != 0 || calls != 0 {
		t.Fatalf("walks whose live check passed its bound logged decisions %+v and made %d runtime calls, want neither", lines, calls)
	}
	if notices := rig.notices(); len(notices) != 1 || !strings.Contains(notices[0].Reason, "did not answer within") {
		t.Fatalf("the controller was told %+v, want once that the live check did not answer within its bound", notices)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("the implementer is in round %q, want the round kept open", c.UpdateRound)
	}
}

func TestPodUpdateAProbeUnderAColdCacheKeepsThePodItsReadCannotClear(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		read func(*podUpdateRig)
	}{
		{name: "the read finds work", read: func(r *podUpdateRig) { r.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed) }},
		{name: "the read fails", read: func(r *podUpdateRig) {
			r.rt.FailWorkspaceWork(podUpdateIssue, errors.New("the role's reader did not answer"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := keepCapableColdRig(t)
			tc.read(rig)
			rig.tick()
			rig.settleAll()
			if lines := rig.decisions(); len(lines) != 0 {
				t.Fatalf("the probe logged decisions %+v, want none", lines)
			}
			if got := rig.outcomes(); len(got) != 1 || got[0] != "kept" {
				t.Fatalf("operations ended %v, want one probe that kept the pod", got)
			}
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				rig.awaitClaim(role, "the round to end with the pod kept", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			}
			if n := rig.runtimeCalls(); n != 0 {
				t.Fatalf("the probe made %d runtime calls, want none", n)
			}
		})
	}
}

func TestPodUpdateAProbeThatSeesTheCacheReadyDropsItsReadAndTheNextWalkDecidesAtOnce(t *testing.T) {
	t.Parallel()
	rig, gate := keepCapableColdRig(t)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	release := make(chan struct{})
	rig.rt.HoldWorkspaceWork(release)
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	walked := rig.walkAway()
	testwait.Eventually(t, "the probe's read to begin", func() bool { return rig.workspaceReads() == 1 })
	if err := rig.sup.awaitUpdateTold(rig.ctx); err != nil {
		t.Fatalf("wait for the told marks the replacement would find being written: %v", err)
	}
	if delay := rig.awaitTimer(podUpdateCacheTimer); delay != orphanSweepInterval/4 {
		t.Fatalf("the probe's cache watch is armed for %s, want a quarter of the sweep interval, %s", delay, orphanSweepInterval/4)
	}
	rig.rt.HoldWorkspaceWork(nil)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{})
	gate.setReady(roundTestRepository, true)

	entered, answer := gate.holdNextCheck()
	rig.fireTimer(podUpdateCacheTimer)
	testwait.Receive(t, "the probe's live check", entered)
	checked := rig.clock.Now()
	if bound := rig.awaitTimer(podUpdateCacheCheckTimer); bound != orphanSweepInterval/6 {
		t.Fatalf("the live check's bound is %s, want a sixth of the sweep interval, %s", bound, orphanSweepInterval/6)
	}
	answer()
	testwait.Eventually(t, "the probe to end", func() bool { return len(rig.operations()) > 0 })
	testwait.Eventually(t, "the probe's read to end through its context", func() bool {
		return len(rig.rt.CallsOf("WorkspaceWorkCancelled")) == 1
	})
	free()
	testwait.Receive(t, "the walk the probe asked for", walked)
	rig.settleAll()

	if got := rig.outcomes(); len(got) != 2 || got[0] != "cancelled" || got[1] != "completed" {
		t.Fatalf("operations ended %v, want the probe cancelled and then the decided replacement completed", got)
	}
	lines := rig.decisions()
	if len(lines) != 1 || !rig.decidedAt(lines[0]).Equal(checked) {
		t.Fatalf("decisions %+v, want one at %s, when the probe saw the cache ready: the walk it asks for decides at once", lines, checked)
	}
	if n := len(rig.replacements()); n != 1 {
		t.Fatalf("replacements %d, want one: the fresh read finds the work pushed, and the dropped read keeps nothing", n)
	}
	if reads := rig.workspaceReads(); reads != 2 {
		t.Fatalf("workspace reads %d, want the probe's and the decision's own", reads)
	}
}

func TestPodUpdateAProbeWhoseReadEndsUnderAColdCacheAsksForNoWalk(t *testing.T) {
	t.Parallel()
	rig, _ := keepCapableColdRig(t)
	rig.tick()
	if got, reads := rig.outcomes(), rig.workspaceReads(); len(got) != 1 || got[0] != "cache-wait" || reads != 1 {
		t.Fatalf("the walk's probe ended %v after %d workspace reads, want one cache-wait after one read, with no walk asked", got, reads)
	}
	rig.tick()
	if reads := rig.workspaceReads(); reads != 2 {
		t.Fatalf("workspace reads %d after the next periodic walk, want that walk's probe to read once more", reads)
	}
	if lines := rig.decisions(); len(lines) != 0 {
		t.Fatalf("probes under a cold cache logged decisions %+v, want none", lines)
	}
}

type connectionHoldingRead struct {
	*podUpdateCacheRuntime
	pool          *pg.Pool
	held, release chan struct{}
	taken         atomic.Bool
}

func (r *connectionHoldingRead) WorkspaceWork(ctx context.Context, issue string, token claim.Token, mergedHeads []string) (runtime.WorkspaceWork, error) {
	if r.taken.Swap(true) {
		return r.podUpdateCacheRuntime.WorkspaceWork(ctx, issue, token, mergedHeads)
	}
	conn, release, err := r.pool.Acquire(ctx)
	if err != nil {
		return runtime.WorkspaceWork{}, err
	}
	defer func() {
		conn.Release()
		release()
	}()
	close(r.held)
	select {
	case <-r.release:
	case <-ctx.Done():
		return runtime.WorkspaceWork{}, ctx.Err()
	}
	return r.podUpdateCacheRuntime.WorkspaceWork(ctx, issue, token, mergedHeads)
}

func TestPodUpdateAProbesCacheWatchReadsTheStoreWhileItsReadHoldsAConnection(t *testing.T) {
	t.Parallel()
	rig, gate := keepCapableColdRig(t)
	read := &connectionHoldingRead{podUpdateCacheRuntime: gate, pool: rig.s.supervisor.store.PG(), held: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(sync.OnceFunc(func() { close(read.release) }))
	rig.s.runtime = read
	walked := rig.walkAway()
	testwait.Receive(t, "the probe's read to hold a connection of the store's pool", read.held)
	if err := rig.sup.awaitUpdateTold(rig.ctx); err != nil {
		t.Fatalf("wait for the told marks the replacement would find being written: %v", err)
	}
	gate.setReady(roundTestRepository, true)
	rig.fireTimer(podUpdateCacheTimer)
	testwait.Receive(t, "the walk the probe asked for", walked)
	if got := rig.outcomes(); len(got) != 2 || got[0] != "cancelled" || got[1] != "completed" {
		t.Fatalf("operations ended %v, want the probe's watch to read the repository and see the cache ready, then the decided replacement completed", got)
	}
	if lines := rig.decisions(); len(lines) != 1 {
		t.Fatalf("decisions %+v, want one", lines)
	}
}

func TestPodUpdateAProbeWhoseKeepIsNotRecordedLeavesTheRoundOpen(t *testing.T) {
	t.Parallel()
	rig, _ := keepCapableColdRig(t)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	for _, statement := range []string{
		`create function refuse_the_keep() returns trigger language plpgsql as $$
	begin raise exception 'the keep''s write did not commit'; end $$`,
		`create trigger refuse_the_keep before insert or update on idle_release_declines for each row execute function refuse_the_keep()`,
	} {
		if _, err := rig.pool.Exec(rig.ctx, statement); err != nil {
			t.Fatalf("make the keep's write fail: %v", err)
		}
	}
	rig.tick()
	rig.settleAll()
	ops := rig.operations()
	if len(ops) != 1 || ops[0]["outcome"] != "unrecorded" || !strings.Contains(fmt.Sprint(ops[0]["error"]), "did not commit") {
		t.Fatalf("operations %+v, want one probe whose keep was not recorded, with the write's error", ops)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
			t.Fatalf("the %s is in round %q, want the round open while its keep is unrecorded", role, c.UpdateRound)
		}
	}
}

func TestPodUpdateAProbeWhoseContextEndsLogsItsOperation(t *testing.T) {
	t.Parallel()
	rig, _ := keepCapableColdRig(t)
	release := make(chan struct{})
	rig.rt.HoldWorkspaceWork(release)
	t.Cleanup(sync.OnceFunc(func() { close(release) }))
	ctx, cancel := context.WithCancel(rig.ctx)
	defer cancel()
	claims := rig.snapshot()
	walked := make(chan struct{})
	go func() {
		defer close(walked)
		rig.s.walkAndStart(ctx, claims, make(chan struct{}, 1), func(op func()) { op() }, true)
	}()
	testwait.Eventually(t, "the probe's read to begin", func() bool { return rig.workspaceReads() == 1 })
	cancel()
	testwait.Receive(t, "the walk to end", walked)
	ops := rig.operations()
	if len(ops) != 1 || ops[0]["outcome"] != "error" || !strings.Contains(fmt.Sprint(ops[0]["error"]), context.Canceled.Error()) {
		t.Fatalf("operations %+v, want one probe ended by its context, with the context's error", ops)
	}
}

func TestPodUpdateAProbeTellsTheControllerOnceTheBoundPassesUnderItsHold(t *testing.T) {
	t.Parallel()
	rig, _ := coldRoundRig(t, podUpdateBound.Add(-time.Minute), true)
	release := make(chan struct{})
	rig.rt.HoldWorkspaceWork(release)
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	walked := rig.walkAway()
	testwait.Eventually(t, "the probe's read to begin", func() bool { return rig.workspaceReads() == 1 })
	rig.awaitTimer(podUpdateCacheTimer)
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v before the round's bound, want nothing", notices)
	}
	rig.clockAt(podUpdateBound.Add(time.Second))
	for range 2 {
		rig.fireTimer(podUpdateCacheTimer)
		rig.awaitTimer(podUpdateCacheTimer)
	}
	free()
	testwait.Receive(t, "the walk to end", walked)
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("the controller was told %+v of the round the cache holds past its bound during the probe, want once", notices)
	}
	if got := rig.outcomes(); len(got) != 1 || got[0] != "cache-wait" {
		t.Fatalf("operations ended %v, want one probe that waits for the cache", got)
	}
}

func TestPodUpdateAProbeTellsTheControllerBeforeItsLastCacheCheck(t *testing.T) {
	t.Parallel()
	rig, gate := coldRoundRig(t, podUpdateBound.Add(-time.Minute), true)
	release := make(chan struct{})
	rig.rt.HoldWorkspaceWork(release)
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	walked := rig.walkAway()
	testwait.Eventually(t, "the probe's read to begin", func() bool { return rig.workspaceReads() == 1 })
	rig.awaitTimer(podUpdateCacheTimer)
	rig.clockAt(podUpdateBound.Add(time.Second))
	gate.setReady(roundTestRepository, true)
	entered, answer := gate.holdNextCheck()
	t.Cleanup(answer)
	free()
	testwait.Receive(t, "the probe's last cache check, when its read ends", entered)
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("the controller was told %+v while the probe's last cache check ran, want once before it", notices)
	}
	answer()
	testwait.Receive(t, "the walks to end", walked)
}

func TestPodUpdateAProbeTellsTheControllerAgainAfterANoticeThatFailed(t *testing.T) {
	t.Parallel()
	rig, _ := coldRoundRig(t, podUpdateBound.Add(-time.Minute), true)
	enqueue := rig.s.plan.enqueue
	var attempts atomic.Int32
	rig.s.plan.enqueue = func(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
		for _, payload := range payloads {
			if _, notice := payload.(record.ControllerNotice); notice && attempts.Add(1) == 1 {
				return false, errors.New("the outbox did not take the notice")
			}
		}
		return enqueue(ctx, issue, payloads...)
	}
	release := make(chan struct{})
	rig.rt.HoldWorkspaceWork(release)
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	walked := rig.walkAway()
	testwait.Eventually(t, "the probe's read to begin", func() bool { return rig.workspaceReads() == 1 })
	rig.awaitTimer(podUpdateCacheTimer)
	rig.clockAt(podUpdateBound.Add(time.Second))
	for range 2 {
		rig.fireTimer(podUpdateCacheTimer)
		rig.awaitTimer(podUpdateCacheTimer)
	}
	free()
	testwait.Receive(t, "the walk to end", walked)
	if notices, n := rig.notices(), attempts.Load(); len(notices) != 1 || n != 2 {
		t.Fatalf("the controller was told %+v after %d attempts, want once, on the attempt after the one that failed", notices, n)
	}
}

func TestPodUpdateAProbeWhoseContextEndsInItsLastCacheCheckLogsAnError(t *testing.T) {
	t.Parallel()
	rig, gate := keepCapableColdRig(t)
	release := make(chan struct{})
	rig.rt.HoldWorkspaceWork(release)
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	ctx, cancel := context.WithCancel(rig.ctx)
	defer cancel()
	claims := rig.snapshot()
	walked := make(chan struct{})
	go func() {
		defer close(walked)
		rig.s.walkAndStart(ctx, claims, make(chan struct{}, 1), func(op func()) { op() }, true)
	}()
	testwait.Eventually(t, "the probe's read to begin", func() bool { return rig.workspaceReads() == 1 })
	gate.setReady(roundTestRepository, true)
	entered, answer := gate.holdNextCheck()
	t.Cleanup(answer)
	free()
	testwait.Receive(t, "the probe's last cache check, when its read ends", entered)
	cancel()
	testwait.Receive(t, "the walk to end", walked)
	ops := rig.operations()
	if len(ops) != 1 || ops[0]["outcome"] != "error" || !strings.Contains(fmt.Sprint(ops[0]["error"]), context.Canceled.Error()) {
		t.Fatalf("operations %+v, want one probe ended by its context in its last cache check, with the context's error", ops)
	}
}
