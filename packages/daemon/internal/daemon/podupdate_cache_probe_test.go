package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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
	worker, held := readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester)
	worker.round, worker.reasons = podUpdateRound, requestedPodUpdateReasons
	held.round, held.reasons = podUpdateRound, requestedPodUpdateReasons
	rig := newPodUpdateRig(t, worker, held)
	gate := &podUpdateCacheRuntime{Runtime: rig.rt}
	rig.s.runtime = gate
	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	return rig, gate
}

func podlessCacheRig(t *testing.T) (*podUpdateRig, *podUpdateCacheRuntime) {
	t.Helper()
	held := podlessMember(claim.RoleImplementer, supervise.StateLaunchUncertain, "", false)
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
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.s.walkFrom(r.ctx, func() []supervise.Claim {
			claims, err := snapshotClaims(r.ctx, r.st, r.sup.project)
			if err != nil {
				r.t.Errorf("read the claims for the walk: %v", err)
			}
			return claims
		})
	}()
	return done
}

func (r *podUpdateRig) walkHeld(hold func(during func()), what string) (free func(), finished <-chan struct{}) {
	r.t.Helper()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var enter, letGo sync.Once
	free = func() { letGo.Do(func() { close(release) }) }
	hold(func() {
		enter.Do(func() { close(entered) })
		<-release
	})
	claims := r.snapshot()
	go func() {
		defer close(done)
		r.s.walkAndStart(r.ctx, claims, make(chan struct{}, 1), func(op func()) { op() }, true)
	}()
	r.t.Cleanup(func() { free(); <-done })
	testwait.Receive(r.t, what, entered)
	return free, done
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

func (r *podUpdateRig) wantDecidedWithinTwoMinutesOf(line map[string]any, cleared time.Time) {
	r.t.Helper()
	if decided := r.decidedAt(line); decided.Before(cleared) || decided.After(cleared.Add(2*time.Minute)) {
		r.t.Fatalf("decision at %s, %s after the hold cleared at %s, want within two minutes", decided, decided.Sub(cleared), cleared)
	}
}

func (r *podUpdateRig) askRowsOf(role claim.Role, round string) []record.OutboxRow {
	r.t.Helper()
	var of []record.OutboxRow
	for _, row := range r.rows(record.OutboxKindUpdateAsk) {
		var ask record.UpdateAsk
		if err := json.Unmarshal(row.Payload, &ask); err != nil {
			r.t.Fatalf("decode update ask %d: %v", row.ID, err)
		}
		if ask.Role == role && ask.Round == round {
			of = append(of, row)
		}
	}
	return of
}

func (r *podUpdateRig) wantAskedOnce(role claim.Role, round string) {
	r.t.Helper()
	if n := r.deliveredTo(role); n != 1 {
		r.t.Fatalf("the %s's topic was delivered %d asks, want one", role, n)
	}
	if c := r.claimOf(role); c.UpdateRound != round || c.UpdateTaskedAt == nil {
		r.t.Fatalf("the %s records round %q, asked at %v, want round %s marked asked", role, c.UpdateRound, c.UpdateTaskedAt, round)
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
			rig.wantDecidedWithinTwoMinutesOf(lines[0], cleared)
			if n := tc.replaced(rig); n != 1 {
				t.Fatalf("the walk after the hold cleared replaced the pod %d times, want once", n)
			}
		})
	}
}

func TestPodUpdateADecisionComesWithinTwoMinutesOfTheCacheClearing(t *testing.T) {
	t.Parallel()
	t.Run("through a probe, in its slowest order", func(t *testing.T) {
		t.Parallel()
		rig, gate := keepCapableColdRig(t)
		release := make(chan struct{})
		rig.rt.HoldWorkspaceWork(release)
		t.Cleanup(sync.OnceFunc(func() { close(release) }))
		walked := rig.walkAway()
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
		rig.wantDecidedWithinTwoMinutesOf(lines[0], cleared)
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
		rig.wantDecidedWithinTwoMinutesOf(lines[0], cleared)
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
	free()
	testwait.Receive(t, "the walk the probe asked for", walked)
	rig.settleAll()

	testwait.Eventually(t, "the probe's read to end through its context", func() bool {
		return len(rig.rt.CallsOf("WorkspaceWorkCancelled")) == 1
	})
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

func TestPodUpdateARoleStartedInTheRoundsPodIsAskedWithinTwoMinutes(t *testing.T) {
	t.Parallel()
	implementer, tester := claim.RoleImplementer, claim.RoleTester
	for _, tc := range []struct {
		name      string
		operation bool
	}{
		{name: "while the issue's replacement runs", operation: true},
		{name: "with no operation of the issue running"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(implementer), podUpdateRole{role: tester, state: supervise.StateQueued})
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitAsked(implementer, podUpdateRound)
			rig.settleAll()
			if tc.operation {
				rig.signal(implementer, "a1b2c3d")
				rig.settleAll()
				rig.walkHeld(rig.rt.HoldReplacePod, "the replacement call before its runtime turn")
			}
			rig.clockAt(podUpdateBound.Add(-2 * time.Minute))
			rig.startInPod(tester, podUpdatePod)
			ready := rig.clock.Now()
			for pass := 0; len(rig.askRowsOf(tester, podUpdateRound)) == 0 && !rig.clock.Now().After(ready.Add(2*time.Minute)); pass++ {
				if pass > 0 {
					rig.clock.advance(orphanSweepInterval / 2)
				}
				if pass%2 == 0 {
					rig.s.walkAndStart(rig.ctx, rig.snapshot(), make(chan struct{}, 1), func(op func()) { op() }, true)
				} else {
					rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
				}
				rig.settleAll()
			}
			if rows := rig.askRowsOf(tester, podUpdateRound); len(rows) != 1 {
				t.Fatalf("the passes within two minutes of the tester's start wrote %d asks of it, want one", len(rows))
			}
			for range 2 {
				rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
				rig.settleAll()
			}
			rows := rig.askRowsOf(tester, podUpdateRound)
			if len(rows) != 1 {
				t.Fatalf("later passes left %d asks of the tester, want the one", len(rows))
			}
			rig.runAsk(rows[0])
			rig.wantAskedOnce(tester, podUpdateRound)
		})
	}
}

func TestPodUpdateAJoinNeverReopensAnEndedRound(t *testing.T) {
	t.Parallel()
	implementer, tester := claim.RoleImplementer, claim.RoleTester
	started := func(t *testing.T) *podUpdateRig {
		rig := newPodUpdateRig(t, readyWorker(implementer), podUpdateRole{role: tester, state: supervise.StateQueued})
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitAsked(implementer, podUpdateRound)
		rig.settleAll()
		rig.startInPod(tester, podUpdatePod)
		return rig
	}
	t.Run("an end between the ask pass's read and its join", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		read := rig.s.noticeGroup(rig.snapshot())
		rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
		rig.s.postRoundOpen(podUpdateIssue, joiningClaims(read, podUpdateRound), supervise.PodUpdateOpen{Round: podUpdateRound, Reasons: podUpdateDrift})
		rig.awaitClaim(implementer, "the end to land", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		rig.settleAll()
		if c := rig.claimOf(tester); c.UpdateRound != "" {
			t.Fatalf("a join after the round's end put the tester in round %q", c.UpdateRound)
		}
	})
	t.Run("an end after the join", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		rig.awaitRound(tester, podUpdateRound)
		rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
		rig.awaitClaim(tester, "the end to reach the claim that joined", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	})
	t.Run("an end between a join's post and its machine taking the open", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		release := rig.holdInDecision(tester)
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
		release()
		rig.settleAll()
		if c := rig.claimOf(tester); c.UpdateRound != "" {
			t.Fatalf("the tester took its join's open after the round's end and stayed in round %q", c.UpdateRound)
		}
	})
	t.Run("an end after a walk that read no member while the join's open waited", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		release := rig.holdInDecision(tester)
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		rig.s.supervisor.post(rig.tokens[implementer], supervise.PodUpdateEnded{Claim: rig.tokens[implementer], Round: podUpdateRound})
		rig.awaitClaim(implementer, "the implementer to leave the round", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		active := rig.s.beginPodOperations([]podOperation{{issue: podUpdateIssue, replace: &podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod}}}, nil)
		if len(active) != 1 {
			t.Fatalf("registered operations %+v, want the issue's one", active)
		}
		rig.s.walkPodUpdates(rig.ctx, rig.snapshot(), true)
		release()
		rig.awaitRound(tester, podUpdateRound)
		rig.s.endPodOperation(podUpdateIssue, false)
		rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
		rig.awaitClaim(tester, "the end to reach the claim whose open landed after the walk", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	})
}
