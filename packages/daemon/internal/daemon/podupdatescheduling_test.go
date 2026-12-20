package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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
	testwait.Receive(t, "the replacement call before its runtime turn", entered)
	standing, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(standing) != 1 {
		t.Fatalf("active records = %+v, error %v, want one before the runtime turn", standing, err)
	}

	// The released claim already records the round. Its new ready session is still owed an
	// ask while the operation waits outside the launch turn, but no PodUpdateOpen may race an end.
	rig.wakesInto(claim.RoleTester, podUpdatePod)
	for range 2 {
		replacements, finishing := rig.s.walkPodUpdates(rig.ctx, rig.snapshot())
		for _, f := range finishing {
			rig.s.endPodReplacement(f.issue)
		}
		if len(replacements) != 0 || len(finishing) != 0 {
			t.Fatalf("an active issue was redecided: replacements %+v, records to finish %+v", replacements, finishing)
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
	go func() { defer rig.s.wg.Done(); rig.s.reconcileOrphans(pg.Worker(ctx, pg.ClassSupervise)) }()
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); close(blocked.release); rig.s.wg.Wait() })
	testwait.Receive(t, "orphan work to block", blocked.orphanEntered)
	testwait.Receive(t, "the first replacement to block independently of orphan work", blocked.callEntered)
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

// slowActRuntime fails the replacement call of one claim, so the round's record stands, and holds
// every read of that issue's acts (ReadAct) until the test releases it, as an API server that does
// not answer would hold the sandbox runtime's two reads.
type slowActRuntime struct {
	*fake.Runtime
	failed  claim.Token
	issue   string
	slow    atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *slowActRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if k.Claim == r.failed {
		return errors.New("the API server timed out on the replacement")
	}
	return r.Runtime.ReplacePod(ctx, k, due)
}

func (r *slowActRuntime) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if issue == r.issue && r.slow.Load() {
		r.once.Do(func() { close(r.entered) })
		select {
		case <-r.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.Runtime.ReadAct(ctx, issue, act, decide)
}

// A replacement record another round's failed call left standing is finished off the scheduler's
// path: while every read of its act waits on the API server, the next walk still decides the
// other issue's round at its bound, and the issue whose record is being finished stays active,
// its record standing. The negative control is the walk reading each standing record's act
// itself, under its turn, before its issues: the other issue's round is then never decided while
// the read waits.
func TestPodUpdateSchedulerDoesNotWaitForAnotherRoundsStandingRecord(t *testing.T) {
	t.Parallel()
	rig := newLimitRig(t, fleetIssueA, fleetIssueB)
	rig.tick()
	rig.awaitRounds("the initial walk", fleetIssueA, fleetIssueB)
	rig.answer(fleetIssueA)
	slow := &slowActRuntime{Runtime: rig.rt, failed: rig.tokens[fleetClaim{fleetIssueA, claim.RoleArchitect}], issue: fleetIssueA,
		entered: make(chan struct{}), release: make(chan struct{})}
	rig.s.runtime = slow
	rig.tick()
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	if len(standing) != 1 || standing[0].Issue != fleetIssueA {
		t.Fatalf("the failed replacement left %+v standing, want the one record of %s", standing, fleetIssueA)
	}
	slow.slow.Store(true)
	rig.s.plan.orphanSweep = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(1)
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); close(slow.release); rig.s.wg.Wait() })
	testwait.Receive(t, "the read of the standing record's act to wait on the API server", slow.entered)
	rig.clock.advance(podUpdateGrace + time.Minute)
	testwait.Eventually(t, "the other issue's round to be replaced at its bound while the read waits", func() bool {
		for _, call := range rig.rt.CallsOf("ReplacePod") {
			if call.Pod.Claim == rig.tokens[fleetClaim{fleetIssueB, claim.RoleArchitect}] {
				return true
			}
		}
		return false
	})
	standing, err = rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, record := range standing {
		found = found || record.Issue == fleetIssueA
	}
	if !found || !rig.s.activePodReplacements()[fleetIssueA] {
		t.Fatalf("the issue whose record is being finished is active %t with records %+v, want it active with its record standing",
			rig.s.activePodReplacements()[fleetIssueA], standing)
	}
}

// A finish that leaves no record of its issue standing has the scheduler walk again at once,
// outside its alternation, so a round whose failed call took nothing is tried again right after
// the finish, as when the walk finished its issues' records itself, not at the walk a sweep later.
// The negative control is a finish that sends nothing on rewalk: the pass after the walk that
// handed the record on is then the ask-only pass, and the retry waits for the walk after it.
func TestPodUpdateSchedulerWalksAgainOnceAFinishClearsItsIssue(t *testing.T) {
	t.Parallel()
	rig := newLimitRig(t, fleetIssueA)
	rig.tick()
	rig.awaitRounds("the initial walk", fleetIssueA)
	rig.answer(fleetIssueA)
	rig.rt.FailReplacePod(errors.New("the API server timed out on the replacement"))
	rig.tick()
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	if len(standing) != 1 || standing[0].Issue != fleetIssueA {
		t.Fatalf("the failed replacement left %+v standing, want the one record of %s", standing, fleetIssueA)
	}
	rig.rt.FailReplacePod(nil)
	calls := len(rig.rt.CallsOf("ReplacePod"))
	logs := &syncBuffer{}
	rig.s.log = slog.New(slog.NewJSONHandler(logs, nil))
	rig.s.plan.orphanSweep = 2 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(1)
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); rig.s.wg.Wait() })

	testwait.Eventually(t, "the round whose call failed to be tried again", func() bool {
		return len(rig.rt.CallsOf("ReplacePod")) > calls
	})
	var modes []string
	testwait.Eventually(t, "two walks to be logged", func() bool {
		modes = modes[:0]
		walks := 0
		for _, line := range loggedMessages(t, logs.String(), "supervise: pod update scheduling pass completed") {
			mode := fmt.Sprint(line["mode"])
			modes = append(modes, mode)
			if mode == "walk" {
				walks++
			}
		}
		return walks >= 2
	})
	if first := slices.Index(modes, "walk"); modes[first+1] != "walk" {
		t.Fatalf("the passes ran %v, want the walk that handed the record on followed at once by another walk", modes)
	}
}

// uncertainActRuntime reads every act as one it cannot say was made, as the sandbox runtime reads
// a volume act while that Sandbox stands Suspended, so every record it is asked about stands.
type uncertainActRuntime struct{ *fake.Runtime }

func (r *uncertainActRuntime) ReadAct(ctx context.Context, _ string, _ runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	return decide(ctx, runtime.ActUncertain)
}

// failedActReadRuntime fails every read of an act, as the sandbox runtime does where the API
// server refuses its read, so every record it is asked about stands.
type failedActReadRuntime struct{ *fake.Runtime }

func (r *failedActReadRuntime) ReadAct(context.Context, string, runtime.RecordedAct, func(context.Context, runtime.ActState) error) error {
	return errors.New("the API server refused the read of an earlier launch's act")
}

// standLaunchRecord writes an earlier launch's record of its replacement of the issue's Sandbox and
// volume, a record of no round, and has the runtime read every act through read from then on.
func standLaunchRecord(rig *podUpdateRig, read func(*fake.Runtime) runtime.Runtime) {
	rig.t.Helper()
	if err := rig.s.recordLaunchTakes(rig.ctx, volumeResetTaken(rig, "earlier-launch-record", "")); err != nil {
		rig.t.Fatalf("record the launch's replacement of the Sandbox and its volume: %v", err)
	}
	rig.s.runtime = read(rig.rt)
}

func readsUncertain(rt *fake.Runtime) runtime.Runtime { return &uncertainActRuntime{rt} }
func readsFailing(rt *fake.Runtime) runtime.Runtime   { return &failedActReadRuntime{rt} }

// A standing record that is not the record of an open round holds its issue only while its finish
// runs: while an earlier launch's record, of no round, stands at every walk, a drift opens the
// issue's round and the round is replaced at its bound.
func TestPodUpdateAStandingLaunchRecordHoldsNoRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	standLaunchRecord(rig, readsUncertain)
	rig.drifts(podUpdateDrift)
	for range 3 {
		rig.tick()
	}
	rig.settleAll()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("after 3 walks the implementer records round %q, want %q: the launch's standing record held the issue's round from opening", c.UpdateRound, podUpdateRound)
	}
	rig.clock.advance(podUpdateGrace + time.Minute)
	for range 3 {
		rig.tick()
	}
	if len(rig.replacements()) == 0 {
		t.Fatalf("no replacement 3 walks after the bound; records standing: %d", rig.replacementRecords())
	}
}

// An earlier launch's record whose every act read fails holds no round that was open before it came
// past that round's bound.
func TestPodUpdateAStandingLaunchRecordWhoseReadFailsHoldsNoOpenRoundPastItsBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	standLaunchRecord(rig, readsFailing)
	rig.clock.advance(podUpdateGrace + time.Minute)
	for range 3 {
		rig.tick()
	}
	if len(rig.replacements()) == 0 {
		t.Fatalf("the open round was not replaced after its bound and three walks; only an earlier launch record's act reads failed; standing records=%d round=%q",
			rig.replacementRecords(), rig.claimOf(claim.RoleImplementer).UpdateRound)
	}
}

// After a finish that leaves only such a record standing, the controller's request opens the
// issue's round, and the walk decides that round at its bound.
func TestPodUpdateTheControllerAsksForBesideAStandingLaunchRecordIsDecidedAtTheBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	standLaunchRecord(rig, readsFailing)
	rig.tick()
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records after the finish, want the launch's one standing", records)
	}
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.answered(podUpdateIssue, requestedRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.clock.advance(podUpdateGrace + time.Minute)
	for range 3 {
		rig.tick()
	}
	if len(rig.replacements()) == 0 {
		t.Fatalf("no replacement 3 walks after the bound of the round the controller asked for; records standing: %d", rig.replacementRecords())
	}
}
