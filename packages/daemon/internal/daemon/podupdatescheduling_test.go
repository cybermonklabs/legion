package daemon

// The pod-update scheduler (podupdatescheduling.go): the update rounds' asks and decisions run on
// a goroutine of their own, apart from the orphan sweep, and each replacement a walk decides runs on
// a goroutine of its own, registered active from its dispatch to its last end post. These tests
// drive the pod-update rig of podupdate_test.go and the limit rig of podupdate_limits_test.go.

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// podUpdateDecidedLine is the line of each replacement of an update round decided after its fresh
// reads, before the read of its workspace (logPodReplacementDecision).
const podUpdateDecidedLine = "supervise: pod update replacement decided"

// A replacement whose call waits outside the pod's launch turn keeps its record through the walks
// beside it, which decide its issue nothing again and post it no PodUpdateOpen; and a queued claim
// that a start brings into the pod meanwhile is asked the round once. When the call goes on, the
// runtime's last word refuses the replacement for that claim, which has not answered.
func TestPodUpdateActiveReplacementKeepsItsRecordAndAsksLateClaim(t *testing.T) {
	t.Parallel()
	var opens atomic.Int32
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{beforeDecision: func(_ claim.Token, event supervise.Event) {
		if _, opening := event.(supervise.PodUpdateOpen); opening {
			opens.Add(1)
		}
	}}, readyWorker(claim.RoleImplementer), queuedRole(claim.RoleTester))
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
	testwait.Receive(t, "the replacement call before its pod's launch turn", entered)
	standing, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(standing) != 1 {
		t.Fatalf("standing records = %+v, error %v, want one before the pod's launch turn", standing, err)
	}

	// The queued tester already records the round. Its start brings it into the pod while the call
	// waits outside the launch turn: it is owed an ask, and no PodUpdateOpen may race the end.
	rig.wakesInto(claim.RoleTester, podUpdatePod)
	for range 2 {
		if replacements := rig.s.walkPodUpdates(rig.ctx, rig.snapshot()); len(replacements) != 0 {
			t.Fatalf("an issue whose replacement runs was decided again: %+v", replacements)
		}
	}
	rig.settleAll()
	if got := opens.Load(); got != before {
		t.Fatalf("an issue whose replacement runs was posted %d more PodUpdateOpen, want none", got-before)
	}
	after, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(after) != 1 || after[0].Operation != standing[0].Operation {
		t.Fatalf("the walk changed the record of a replacement that runs: before %+v, after %+v, error %v", standing, after, err)
	}
	rig.runLane()
	if c := rig.claimOf(claim.RoleTester); c.UpdateTaskedAt == nil || c.UpdateRound != podUpdateRound {
		t.Fatalf("the tester that started late was not asked while the replacement ran: %+v", c)
	}
	if n := rig.askedOf(claim.RoleTester); n != 1 {
		t.Fatalf("the late tester was asked %d times, want once", n)
	}
	letGo()
	<-finished
	if len(rig.notDue()) != 1 || len(rig.replacements()) != 0 {
		t.Fatal("the runtime's last word must refuse the replacement for the late tester, which has not answered")
	}
	if active := rig.s.activePodReplacements(); len(active) != 0 {
		t.Fatalf("the replacement that ended kept its active registration: %v", active)
	}
}

// The decision line follows the replacement's fresh holds and comes before the read of the
// workspace. Past the bound, a project's pause read at the replacement holds it: no decision line
// and no read. Once the pause clears, one line decides the replacement at the bound before the
// workspace is read, and names the round's opening, its bound and each unanswered claim with the
// state of its ask.
func TestPodUpdateDecisionLogFollowsFreshHoldsAndPrecedesWorkspaceRead(t *testing.T) {
	t.Parallel()
	var paused atomic.Bool
	paused.Store(true)
	delivered := onRecord(readyWorker(claim.RoleImplementer))
	unmarked := onRecord(readyWorker(claim.RoleTester))
	unmarked.unasked = true
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: func() (int64, bool) { return 1, paused.Load() }}, delivered, unmarked)
	rig.settleAll()
	rig.clockAt(podUpdateBound.Add(time.Minute))
	replace := podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: recordedReasons(termsOnRecord)}

	rig.s.replacePodForRound(rig.ctx, replace)
	if lines := loggedLines(t, rig.logs.String(), podUpdateDecidedLine); len(lines) != 0 || rig.workspaceReads() != 0 {
		t.Fatalf("a project's pause read at the replacement left decisions %+v and %d workspace reads, want none", lines, rig.workspaceReads())
	}

	paused.Store(false)
	rig.rt.OnWorkspaceWork(func() {
		lines := loggedLines(t, rig.logs.String(), podUpdateDecidedLine)
		if len(lines) != 1 || lines[0]["atTheBound"] != true || len(rig.replacements()) != 0 {
			t.Errorf("the workspace read saw decisions %+v, want one decision at the bound before any replacement", lines)
		}
	})
	rig.s.replacePodForRound(rig.ctx, replace)
	if reads, calls := rig.workspaceReads(), rig.replacements(); reads != 1 || len(calls) != 1 {
		t.Fatalf("after the pause cleared: %d workspace reads and replacements %+v, want one of each", reads, calls)
	}
	lines := loggedLines(t, rig.logs.String(), podUpdateDecidedLine)
	if len(lines) != 1 || lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) ||
		lines[0]["roundOpenedAt"] != podUpdateStart.Format(time.RFC3339Nano) || lines[0]["atTheBound"] != true {
		t.Fatalf("the decision must name the round's opening and its bound, the opening plus the grace: %+v", lines)
	}
	rows, ok := lines[0]["unanswered"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("the decision's unanswered claims = %+v, want both claims, which have not answered", lines[0]["unanswered"])
	}
	states := map[string]string{}
	for _, row := range rows {
		c := row.(map[string]any)
		states[c["claim"].(string)] = c["deliveryState"].(string)
		if c["session"] == "" || c["lastReady"] == nil {
			t.Fatalf("the decision lacks a claim's session or readiness: %+v", c)
		}
	}
	if states[string(rig.tokens[claim.RoleImplementer])] != "delivered" || states[string(rig.tokens[claim.RoleTester])] != "unasked" {
		t.Fatalf("delivery states = %v, want the implementer delivered and the tester unasked", states)
	}
}

// A failed read of the asks' delivery state is logged, named on the decision line, and holds back
// no replacement the fresh reads let through.
func TestPodUpdateAskDeliveryReadFailureDoesNotHoldReplacement(t *testing.T) {
	t.Parallel()
	delivered := onRecord(readyWorker(claim.RoleImplementer))
	unmarked := onRecord(readyWorker(claim.RoleTester))
	unmarked.unasked = true
	rig := newPodUpdateRig(t, delivered, unmarked)
	rig.settleAll()
	rig.clockAt(podUpdateBound)
	// A row with neither claim nor role makes the real queued-ask read fail to scan its NULL
	// recipient. Other store reads and writes stay available, the fresh holds' among them.
	enqueueOutbox(t, rig.pool, rig.records, record.OutboxRow{
		Kind: record.OutboxKindUpdateAsk, Issue: podUpdateIssue, NextAt: rig.clock.Now(),
		Payload: []byte(`{"round":"` + podUpdateRound + `"}`),
	})
	_, readErr := rig.st.QueuedUpdateAsks(rig.ctx, podUpdateIssue, podUpdateRound)
	if readErr == nil {
		t.Fatal("premise: the malformed queued ask must fail the delivery-state read")
	}
	rig.rt.OnWorkspaceWork(func() {
		if lines := loggedLines(t, rig.logs.String(), podUpdateDecidedLine); len(lines) != 1 || len(rig.replacements()) != 0 {
			t.Errorf("the workspace read saw decisions %+v, want one decision before any replacement", lines)
		}
	})

	rig.s.replacePodForRound(rig.ctx, podReplacement{
		issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: recordedReasons(termsOnRecord),
	})

	if reads, calls := rig.workspaceReads(), rig.replacements(); reads != 1 || len(calls) != 1 || len(rig.notDue()) != 0 {
		t.Fatalf("the failed delivery-state read held a replacement the fresh reads let through: %d workspace reads, replacements %+v, logs:\n%s",
			reads, calls, rig.logs.String())
	}
	lines := loggedLines(t, rig.logs.String(), podUpdateDecidedLine)
	if len(lines) != 1 || lines[0]["deliveryStateError"] != readErr.Error() ||
		lines[0]["issue"] != podUpdateIssue || lines[0]["round"] != podUpdateRound || lines[0]["pod"] != podUpdatePod ||
		lines[0]["decidedAt"] != podUpdateBound.Format(time.RFC3339Nano) ||
		lines[0]["roundOpenedAt"] != podUpdateStart.Format(time.RFC3339Nano) ||
		lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) || lines[0]["atTheBound"] != true {
		t.Fatalf("the decision must keep its identity, its times and the delivery-state error: %+v", lines)
	}
	rows, ok := lines[0]["unanswered"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("the decision's unanswered claims = %+v, want both claims, which have not answered", lines[0]["unanswered"])
	}
	states := map[string]string{}
	for _, row := range rows {
		c := row.(map[string]any)
		states[c["claim"].(string)] = c["deliveryState"].(string)
	}
	if states[string(rig.tokens[claim.RoleImplementer])] != "delivered" || states[string(rig.tokens[claim.RoleTester])] != "unknown" {
		t.Fatalf("delivery states = %v, want the implementer delivered, which its claim records, and the tester unknown", states)
	}
	failed := loggedLines(t, rig.logs.String(), "supervise: read ask delivery state before the update round's replacement decision")
	if len(failed) != 1 || failed[0]["level"] != "ERROR" || failed[0]["error"] != readErr.Error() {
		t.Fatalf("the delivery-state read's error must be logged: %+v", failed)
	}
	rig.awaitClaim(claim.RoleTester, "the replacement the fresh reads let through to end its round", func(c supervise.Claim) bool {
		return c.UpdateRound == ""
	})
}

// blockedSchedulingRuntime is the fake runtime with the orphan reconcile held until its context
// ends, and the replacement of held's pod held, outside the fake's pod turn, until release closes.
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
		<-r.release
	}
	return r.Runtime.ReplacePod(ctx, k, due)
}

// Neither a held orphan reconcile nor another issue's held replacement holds back an update
// round's decision: with the runtime's orphan reconcile held and issue A's replacement call held,
// issue B's round is replaced at its bound, and A's record stands.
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
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(2)
	go func() { defer rig.s.wg.Done(); rig.s.reconcileOrphans(pg.Worker(ctx, pg.ClassSupervise)) }()
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); close(blocked.release); rig.s.wg.Wait() })
	testwait.Receive(t, "the orphan reconcile to hold", blocked.orphanEntered)
	testwait.Receive(t, "issue A's replacement to reach its call beside the held orphan reconcile", blocked.callEntered)
	// A later walk decides B's round at its bound, so the two are not dispatched together.
	rig.clock.advance(podUpdateGrace + time.Minute)
	testwait.Eventually(t, "issue B's replacement while both calls stay held", func() bool {
		return len(rig.replacementsOf(rig.pods[fleetIssueB])) > 0
	})
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range standing {
		found = found || r.Issue == fleetIssueA
	}
	if !found || !rig.s.activePodReplacements()[fleetIssueA] {
		t.Fatalf("the held replacement of issue A lost its record: %+v", standing)
	}
}

// The ask-only pass opens no round and opens no ended round again: with no round it asks and posts
// nothing; with a round open it queues one ask however often it runs; and once the round's end is
// pending or landed it asks nothing more, even over claims read before the end. The ask of a round
// (askRound) asks nothing of a round the walk has ended, even over claims read before the end
// whose ask has since been published.
func TestPodUpdateAskSettleDoesNotOpenOrReopenRounds(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("the ask-only pass opened a round: %+v", c)
	}
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	claims := rig.snapshot()
	for range 2 {
		rig.s.settlePodUpdateAsks(rig.ctx, claims)
	}
	if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 1 {
		t.Fatalf("the ask-only passes queued %d asks, want exactly one", len(rows))
	}
	// The lane publishes the ask, which marks the claim and deletes the row; claims, read before,
	// still shows the claim unasked.
	rig.runLane()
	release := rig.holdInDecision(claim.RoleImplementer)
	rig.s.endPodUpdates(podUpdateIssue, claims, podUpdateRound)
	rig.s.settlePodUpdateAsks(rig.ctx, claims)
	rig.s.askRound(rig.ctx, podUpdateIssue, claims, podUpdateRound, podUpdatePod, rig.s.roundClockNow())
	if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 0 {
		t.Fatalf("a round whose end is pending was asked again: %d rows", len(rows))
	}
	release()
	rig.awaitClaim(claim.RoleImplementer, "the pending end to land", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	// A pass over claims read before the end reads the ended machine again and never posts an open.
	rig.s.settlePodUpdateAsks(rig.ctx, claims)
	rig.settleAll()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("the ask-only pass opened an ended round again: %+v", c)
	}
	if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 0 {
		t.Fatalf("an ended round was asked again: %d rows", len(rows))
	}
}
