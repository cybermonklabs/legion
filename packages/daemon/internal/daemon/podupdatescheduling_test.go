package daemon

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestPodUpdateActiveReplacementKeepsItsRecordAndAsksLateClaim(t *testing.T) {
	t.Parallel()
	var opens atomic.Int32
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{beforeDecision: func(_ claim.Token, event supervise.Event) {
		if _, opening := event.(supervise.PodUpdateOpen); opening {
			opens.Add(1)
		}
	}}, readyWorker(claim.RoleImplementer), suspendedRole(claim.RoleTester, supervise.SuspendedByReleased))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.settleAll()
	before := opens.Load()

	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	rig.rt.HoldReplacePod(func() { close(entered); <-release })
	claims := rig.snapshot()
	go func() {
		defer close(finished)
		rig.s.reconcilePodUpdates(rig.worker(), claims)
	}()
	t.Cleanup(func() { letGo(); <-finished })
	testwait.Eventually(t, "the replacement call before its runtime turn", func() bool {
		select {
		case <-entered:
			return true
		default:
			return false
		}
	})
	standing, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(standing) != 1 {
		t.Fatalf("active records = %+v, error %v, want one before the runtime turn", standing, err)
	}

	// The released claim already records the round. Its new ready session is still owed an
	// ask while the operation waits outside the launch turn, but no PodUpdateOpen may race an end.
	rig.wakesInto(claim.RoleTester, podUpdatePod)
	for range 2 {
		if replacements := rig.s.walkPodUpdates(rig.ctx, rig.snapshot()); len(replacements) != 0 {
			t.Fatalf("an active issue was redecided: %+v", replacements)
		}
	}
	rig.settleAll()
	if got := opens.Load(); got != before {
		t.Fatalf("active issue received %d more PodUpdateOpen posts, want none", got-before)
	}
	after, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(after) != 1 || after[0].Operation != standing[0].Operation {
		t.Fatalf("recovery changed active record: before %+v, after %+v, error %v", standing, after, err)
	}
	rig.runLane()
	if c := rig.claimOf(claim.RoleTester); c.UpdateTaskedAt == nil || c.UpdateRound != podUpdateRound {
		t.Fatalf("late ready claim was not asked during active replacement: %+v", c)
	}
	if n := rig.askedOf(claim.RoleTester); n != 1 {
		t.Fatalf("late claim asks = %d, want exactly one", n)
	}
	letGo()
	<-finished
	if len(rig.notDue()) != 1 || len(rig.replacements()) != 0 {
		t.Fatal("the runtime's fresh last word must refuse the early replacement for the late unanswered claim")
	}
	if active := rig.s.activePodReplacements(); len(active) != 0 {
		t.Fatalf("completed call kept active registration: %v", active)
	}
}

func TestPodUpdateAskSettleDoesNotOpenOrReopenRounds(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("ask-only pass opened a round: %+v", c)
	}
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	claims := rig.snapshot()
	for range 2 {
		rig.s.settlePodUpdateAsks(rig.ctx, claims)
	}
	if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 1 {
		t.Fatalf("settle asks = %d, want exactly one committed row", len(rows))
	}
	release := rig.holdInDecision(claim.RoleImplementer)
	rig.s.endPodUpdates(podUpdateIssue, claims, podUpdateRound)
	rig.s.settlePodUpdateAsks(rig.ctx, claims)
	if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 1 {
		t.Fatalf("pending end was asked again: %d rows", len(rows))
	}
	release()
	rig.awaitClaim(claim.RoleImplementer, "the pending end to land", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	// Even a stale tick's input must reread the now-ended machine and must never post an open.
	rig.s.settlePodUpdateAsks(rig.ctx, claims)
	rig.settleAll()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("ask-only pass reopened an ended round: %+v", c)
	}
}

func TestPodUpdateDecisionLogFollowsFreshHoldsAndPrecedesWorkspaceRead(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), suspendedRole(claim.RoleTester, supervise.SuspendedByOperator))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.clock.advance(podUpdateGrace + time.Minute)
	replace := podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: recordedReasons(podUpdateDrift)}
	rig.s.replacePodForRound(rig.ctx, replace)
	const decided = "supervise: pod update replacement decided"
	if lines := loggedLines(t, rig.logs.String(), decided); len(lines) != 0 || rig.workspaceReads() != 0 {
		t.Fatalf("a fresh holding suspension produced a decision or workspace read: %v", lines)
	}
	rig.intoPod(claim.RoleTester, podUpdatePod)
	rig.handle(claim.RoleTester, supervise.RequestResume{Claim: rig.tokens[claim.RoleTester], By: supervise.SuspendedByOperator})
	rig.registerInto(claim.RoleTester, podUpdatePod)
	rig.settleAll()
	rig.rt.OnWorkspaceWork(func() {
		lines := loggedLines(t, rig.logs.String(), decided)
		if len(lines) != 1 || lines[0]["atTheBound"] != true || len(rig.replacements()) != 0 {
			t.Errorf("workspace read saw decisions %+v, want one bound decision before any runtime replacement", lines)
		}
	})
	rig.s.replacePodForRound(rig.ctx, replace)
	lines := loggedLines(t, rig.logs.String(), decided)
	if len(lines) != 1 || lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) {
		t.Fatalf("decision must identify the existing bound: %+v", lines)
	}
	rows, ok := lines[0]["unanswered"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("decision unanswered identities = %+v, want both fresh unanswered claims", lines[0]["unanswered"])
	}
	states := map[string]string{}
	for _, row := range rows {
		c := row.(map[string]any)
		states[c["claim"].(string)] = c["deliveryState"].(string)
		if c["session"] == "" || c["lastReady"] == nil {
			t.Fatalf("decision lacks fresh identity/readiness: %+v", c)
		}
	}
	if states[string(rig.tokens[claim.RoleImplementer])] != "delivered" || states[string(rig.tokens[claim.RoleTester])] != "unasked" {
		t.Fatalf("fresh delivery states = %v, want delivered implementer and unasked tester", states)
	}
}

func TestPodUpdateAskDeliveryReadFailureDoesNotHoldReplacement(t *testing.T) {
	t.Parallel()
	delivered := onRecord(readyWorker(claim.RoleImplementer))
	unmarked := onRecord(readyWorker(claim.RoleTester))
	unmarked.unasked = true
	rig := newPodUpdateRig(t, delivered, unmarked)
	rig.settleAll()
	rig.clockAt(podUpdateBound)
	// A row with neither claim nor role makes the real queued-ask read fail to scan its NULL
	// recipient. Other store reads and writes remain available, including the fresh hold gates.
	enqueueOutbox(t, rig.pool, rig.records, record.OutboxRow{
		Kind: record.OutboxKindUpdateAsk, Issue: podUpdateIssue, NextAt: rig.clock.Now(),
		Payload: []byte(`{"round":"` + podUpdateRound + `"}`),
	})
	_, readErr := rig.st.QueuedUpdateAsks(rig.ctx, podUpdateIssue, podUpdateRound)
	if readErr == nil {
		t.Fatal("the malformed queued ask must fail the delivery-state read")
	}
	const decided = "supervise: pod update replacement decided"
	rig.rt.OnWorkspaceWork(func() {
		if lines := loggedLines(t, rig.logs.String(), decided); len(lines) != 1 || len(rig.replacements()) != 0 {
			t.Errorf("workspace read saw decisions %+v, want one decision before any runtime replacement", lines)
		}
	})

	rig.s.replacePodForRound(rig.ctx, podReplacement{
		issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: recordedReasons(podUpdateDrift),
	})

	if reads, calls := rig.workspaceReads(), rig.replacements(); reads != 1 || len(calls) != 1 || len(rig.notDue()) != 0 {
		t.Fatalf("delivery-state read failure held an authorized replacement: workspace reads %d, replacements %+v, logs:\n%s",
			reads, calls, rig.logs.String())
	}
	lines := loggedLines(t, rig.logs.String(), decided)
	if len(lines) != 1 || lines[0]["deliveryStateError"] != readErr.Error() ||
		lines[0]["issue"] != podUpdateIssue || lines[0]["round"] != podUpdateRound || lines[0]["pod"] != podUpdatePod ||
		lines[0]["decidedAt"] != podUpdateBound.Format(time.RFC3339Nano) ||
		lines[0]["roundOpenedAt"] != podUpdateStart.Format(time.RFC3339Nano) ||
		lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) || lines[0]["atTheBound"] != true {
		t.Fatalf("decision must retain identity, timing and the delivery-state error: %+v", lines)
	}
	rows, ok := lines[0]["unanswered"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("decision unanswered identities = %+v, want both unanswered claims", lines[0]["unanswered"])
	}
	states := map[string]string{}
	for _, row := range rows {
		c := row.(map[string]any)
		states[c["claim"].(string)] = c["deliveryState"].(string)
	}
	if states[string(rig.tokens[claim.RoleImplementer])] != "delivered" || states[string(rig.tokens[claim.RoleTester])] != "unknown" {
		t.Fatalf("delivery states = %v, want known delivered implementer and unknown tester", states)
	}
	failed := loggedLines(t, rig.logs.String(), "supervise: read ask delivery state before the update round's replacement decision")
	if len(failed) != 1 || failed[0]["level"] != "ERROR" || failed[0]["error"] != readErr.Error() {
		t.Fatalf("the delivery-state read error must remain visible: %+v", failed)
	}
	rig.awaitClaim(claim.RoleTester, "the authorized replacement to end its round", func(c supervise.Claim) bool {
		return c.UpdateRound == ""
	})
}

type blockedSchedulingRuntime struct {
	*fake.Runtime
	held          claim.Token
	orphanEntered chan struct{}
	callEntered   chan struct{}
	release       chan struct{}
	orphanOnce    sync.Once
	callOnce      sync.Once
}

func (r *blockedSchedulingRuntime) ReconcileOrphans(ctx context.Context, _ []runtime.Known, _ time.Duration) error {
	r.orphanOnce.Do(func() { close(r.orphanEntered) })
	<-ctx.Done()
	return ctx.Err()
}

func (r *blockedSchedulingRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if k.Claim == r.held {
		r.callOnce.Do(func() { close(r.callEntered) })
		<-r.release // Deliberately outside the fake's pod turn, as the live proof's runtime barrier is.
	}
	return r.Runtime.ReplacePod(ctx, k, due)
}

func TestPodUpdateSchedulerDoesNotWaitForOrphansOrAnotherReplacement(t *testing.T) {
	t.Parallel()
	rig := newLimitRig(t, fleetIssueA, fleetIssueB)
	rig.tick()
	rig.awaitRounds("the initial walk", fleetIssueA, fleetIssueB)
	rig.answer(fleetIssueA)
	blocked := &blockedSchedulingRuntime{Runtime: rig.rt, held: rig.tokens[fleetClaim{fleetIssueA, claim.RoleArchitect}],
		orphanEntered: make(chan struct{}), callEntered: make(chan struct{}), release: make(chan struct{})}
	rig.s.runtime = blocked
	rig.s.plan.orphanSweep = time.Second
	rig.s.refreshGate = supervise.NewRefreshGate(0)
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(2)
	go func() { defer rig.s.wg.Done(); rig.s.reconcileOrphans(store.ForConcurrentWorker(ctx)) }()
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(store.ForConcurrentWorker(ctx)) }()
	t.Cleanup(func() { cancel(); close(blocked.release); rig.s.wg.Wait() })
	testwait.Eventually(t, "orphan work and the first replacement to block independently", func() bool {
		select {
		case <-blocked.orphanEntered:
		default:
			return false
		}
		select {
		case <-blocked.callEntered:
			return true
		default:
			return false
		}
	})
	// Require a later walk to decide the second round, rather than dispatching both together.
	rig.clock.advance(podUpdateGrace + time.Minute)
	testwait.Eventually(t, "the other issue to replace while both calls stay blocked", func() bool {
		for _, call := range rig.rt.CallsOf("ReplacePod") {
			if call.Pod.Claim == rig.tokens[fleetClaim{fleetIssueB, claim.RoleArchitect}] {
				return true
			}
		}
		return false
	})
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, record := range standing {
		found = found || record.Issue == fleetIssueA
	}
	if !found || !rig.s.activePodReplacements()[fleetIssueA] {
		t.Fatalf("the blocked operation lost its active record: %+v", standing)
	}
}
