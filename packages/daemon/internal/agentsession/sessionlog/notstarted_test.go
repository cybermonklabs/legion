package sessionlog

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func notStarted(t *testing.T, call string) event.Event {
	t.Helper()
	return mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{
		CallID: call, Status: event.StatusNotStarted})
}

func ticketState(t *testing.T, l *PG, attempt uuid.UUID) (state, reason string) {
	t.Helper()
	if err := l.pool.Read(testwait.Context(t), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select state, coalesce(closed_reason, '') from public.launch_tickets
			where attempt_id = $1`, attempt)).Scan(&state, &reason)
	}); err != nil {
		t.Fatal(err)
	}
	return state, reason
}

func callResults(t *testing.T, l *PG, sid uuid.UUID, call string) int {
	t.Helper()
	var n int
	if err := l.pool.Read(testwait.Context(t), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select count(*) from public.events
			where session_id = $1 and kind = 'tool_result' and call_id = $2`, sid, call)).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func planCall(t *testing.T, l *PG, sid uuid.UUID, epoch int64, turn int, call string) {
	t.Helper()
	mustWrite(t, l, sid, epoch,
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: turn}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
			Turn: turn, CallID: call, Name: "bash", Placement: event.PlacementExecutor}))
}

// A not_started result closes a call the live holder could still run, so it is written only under
// the live lease. A Run whose lease moved writes nothing, the successor's write lands once, and a
// repeat answers the one result. The control is the successor's own write: without it a refusal
// of every write would pass the first half.
func TestANotStartedResultIsWrittenOnlyUnderTheLiveLease(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-lease")
	reporter := reporterOf(t, start)
	old := acquire(t, l, sid, "driver")
	planCall(t, l, sid, old, 1, "call-1")
	if err := l.Release(ctx, sid, old); err != nil {
		t.Fatal(err)
	}
	successor := acquire(t, l, sid, "successor")
	if _, _, err := l.EndNotStarted(ctx, sid, reporter, old, start.WorkspaceDir, nil, notStarted(t, "call-1")); !errors.Is(err, ErrFenced) {
		t.Fatalf("a not_started under the lease that moved: %v, want ErrFenced", err)
	}
	if n := callResults(t, l, sid, "call-1"); n != 0 {
		t.Fatalf("the refused write left %d results", n)
	}
	seq, inserted, err := l.EndNotStarted(ctx, sid, reporter, successor, start.WorkspaceDir, nil, notStarted(t, "call-1"))
	if err != nil || !inserted || seq <= 0 {
		t.Fatalf("the live holder's not_started: %d, %v, %v", seq, inserted, err)
	}
	again, inserted, err := l.EndNotStarted(ctx, sid, reporter, successor, start.WorkspaceDir, nil, notStarted(t, "call-1"))
	if err != nil || inserted || again != seq {
		t.Fatalf("a repeat answered %d, %v, %v; want %d and nothing written", again, inserted, err, seq)
	}
	if n := callResults(t, l, sid, "call-1"); n != 1 {
		t.Fatalf("the call has %d results, want 1", n)
	}
}

// The result is the placed executor's alone, and never for a call that started.
func TestANotStartedResultNeedsItsPlacementAndNoStart(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-placement")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	if _, _, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir+"/elsewhere", nil, notStarted(t, "call-1")); !errors.Is(err, ErrWriter) {
		t.Fatalf("a not_started for another directory: %v, want ErrWriter", err)
	}
	if _, _, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, nil, notStarted(t, "never-planned")); !errors.Is(err, ErrNotPlanned) {
		t.Fatalf("a not_started for an unplanned call: %v, want ErrNotPlanned", err)
	}
	wrong := mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: "call-1", Status: event.StatusError})
	if _, _, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, nil, wrong); !errors.Is(err, ErrWriter) {
		t.Fatalf("an error result through the not_started door: %v, want ErrWriter", err)
	}
	started := start
	started.CallID = "call-1"
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, started))
	if _, _, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, nil, notStarted(t, "call-1")); !errors.Is(err, ErrStarted) {
		t.Fatalf("a not_started for a started call: %v, want ErrStarted", err)
	}
	if n := callResults(t, l, sid, "call-1"); n != 0 {
		t.Fatalf("the refused writes left %d results", n)
	}
}

// An attempt that may still start blocks a not_started without it, and any second attempt of the
// call. A right never consumed closes with its result, so nothing can fork after it; a consumed
// one needs the executor's proof that its gate stayed shut.
func TestAnOpenAttemptBlocksOtherAttemptsAndUnprovenResults(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-attempt")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	planCall(t, l, sid, epoch, 2, "call-2")
	reserve := func(call string) LaunchRequest {
		req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: call,
			Generation: 1, CgroupID: 77, LauncherID: uuid.New()}
		if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, req); err != nil {
			t.Fatalf("reserve %s: %v", call, err)
		}
		return req
	}

	reserved := reserve("call-1")
	if _, _, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, nil, notStarted(t, "call-1")); !errors.Is(err, ErrAttemptOpen) {
		t.Fatalf("a not_started with no attempt while one is reserved: %v, want ErrAttemptOpen", err)
	}
	second := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "call-1",
		Generation: 1, CgroupID: 77, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, second); !errors.Is(err, ErrAttemptOpen) {
		t.Fatalf("a second attempt while the first is open: %v, want ErrAttemptOpen", err)
	}
	foreign := &NotStartedAttempt{AttemptID: reserved.AttemptID, LauncherID: uuid.New(), Proof: "refused before the consume"}
	if _, _, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, foreign, notStarted(t, "call-1")); !errors.Is(err, ErrAttemptOpen) {
		t.Fatalf("a not_started naming another launcher: %v, want ErrAttemptOpen", err)
	}
	own := &NotStartedAttempt{AttemptID: reserved.AttemptID, LauncherID: reserved.LauncherID, Proof: "refused before the consume"}
	if _, inserted, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, own, notStarted(t, "call-1")); err != nil || !inserted {
		t.Fatalf("the reserved attempt's own not_started: %v, %v", inserted, err)
	}
	if state, reason := ticketState(t, l, reserved.AttemptID); state != "closed" || reason != "no_fork" {
		t.Fatalf("the reserved right is %s/%s after its result; want closed/no_fork", state, reason)
	}
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, reserved.AttemptID, reserved.LauncherID, reaperForker()); err != nil || granted {
		t.Fatalf("the right was taken after its not_started: %v, %v", granted, err)
	}

	consumed := reserve("call-2")
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, consumed.AttemptID, consumed.LauncherID, reaperForker()); err != nil || !granted {
		t.Fatalf("consume: %v, %v", granted, err)
	}
	unproven := &NotStartedAttempt{AttemptID: consumed.AttemptID, LauncherID: consumed.LauncherID}
	if _, _, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, unproven, notStarted(t, "call-2")); !errors.Is(err, ErrWriter) {
		t.Fatalf("a consumed attempt's not_started with no proof: %v, want ErrWriter", err)
	}
	proven := &NotStartedAttempt{AttemptID: consumed.AttemptID, LauncherID: consumed.LauncherID, Proof: "toolwrap ended with its gate shut"}
	if _, inserted, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, proven, notStarted(t, "call-2")); err != nil || !inserted {
		t.Fatalf("a consumed attempt's not_started with its proof: %v, %v", inserted, err)
	}
	if n := callResults(t, l, sid, "call-2"); n != 1 {
		t.Fatalf("call-2 has %d results, want 1", n)
	}
	if state, reason := ticketState(t, l, consumed.AttemptID); state != "closed" || reason != "abort" {
		t.Fatalf("the consumed right is %s/%s after its result; want closed/abort", state, reason)
	}
}

// reserveAndConsume takes one call attempt's right as the fixture's reaper would.
func reserveAndConsume(t *testing.T, l *PG, sid uuid.UUID, reporter ExecutorCredential, epoch int64, call string) LaunchRequest {
	t.Helper()
	ctx := testwait.Context(t)
	req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: call,
		Generation: 1, CgroupID: 77, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, req); err != nil {
		t.Fatalf("reserve %s: %v", call, err)
	}
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, req.AttemptID, req.LauncherID, reaperForker()); err != nil || !granted {
		t.Fatalf("consume %s: %v, %v", call, granted, err)
	}
	return req
}

func provenAttempt(req LaunchRequest) *NotStartedAttempt {
	return &NotStartedAttempt{AttemptID: req.AttemptID, LauncherID: req.LauncherID, Proof: "toolwrap ended with its gate shut"}
}

// A consumed right is what a pending stop waits on. The proven not_started closes it with the
// result, and the generation's drain and report then settle the stop. Control: the open right
// leaves the session owing evidence before the result.
func TestAProvenNotStartedClosesTheRightAPendingStopWaitsOn(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-stop")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	req := reserveAndConsume(t, l, sid, reporter, epoch, "call-1")
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-not-started", Reason: "test"}), AppendOpts{})
	if head, err := l.Head(ctx, sid); err != nil || !head.AwaitingEvidence {
		t.Fatalf("an open consumed right left awaiting %v, %v; want the session to owe evidence", head.AwaitingEvidence, err)
	}
	if _, inserted, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, provenAttempt(req), notStarted(t, "call-1")); err != nil || !inserted {
		t.Fatalf("the proven not_started during the stop: %v, %v", inserted, err)
	}
	if state, reason := ticketState(t, l, req.AttemptID); state != "closed" || reason != "abort" {
		t.Fatalf("the consumed right is %s/%s after its result; want closed/abort", state, reason)
	}
	drain, err := l.ConfirmDrained(ctx, sid, reporter, DrainRequest{RequestSeq: request, Incarnation: reporter.Incarnation, Generation: 1})
	if err != nil {
		t.Fatalf("the drain after the right closed: %v", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		Generation:  1, Cutoff: drain.Cutoff, RequestSeq: request, DrainID: &drain.DrainID})); err != nil {
		t.Fatalf("the challenged report: %v", err)
	}
	status, err := l.StopStatus(ctx, sid)
	if err != nil || len(status.AwaitingEvidence) != 0 {
		t.Fatalf("after the report the stop awaits %+v, %v; want nothing owed", status, err)
	}
}

// A result written while the attempt's right stayed open is repaired by the attempt's proven
// not_started: the right closes, the one result stands, and nothing more is written. The repair
// needs no live lease, since it only records that the attempt's tool never ran.
func TestAProvenNotStartedRepairsARightLeftOpenUnderAResult(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-repair")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	req := reserveAndConsume(t, l, sid, reporter, epoch, "call-1")
	settled := mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolResult, event.AuthorDriver,
		event.ToolResult{CallID: "call-1", Status: event.StatusMayHaveRun}))[0]
	if state, _ := ticketState(t, l, req.AttemptID); state == "closed" {
		t.Fatal("the driver's result closed the right, so there is nothing to repair")
	}
	if err := l.Release(ctx, sid, epoch); err != nil {
		t.Fatal(err)
	}
	seq, inserted, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, provenAttempt(req), notStarted(t, "call-1"))
	if err != nil || inserted || seq != settled {
		t.Fatalf("the repair answered %d, %v, %v; want the driver's result %d and nothing written", seq, inserted, err, settled)
	}
	if state, reason := ticketState(t, l, req.AttemptID); state != "closed" || reason != "abort" {
		t.Fatalf("the right is %s/%s after the repair; want closed/abort", state, reason)
	}
	if n := callResults(t, l, sid, "call-1"); n != 1 {
		t.Fatalf("the call has %d results, want 1", n)
	}
}

// A call whose start names an attempt takes a not_started only for that attempt, under any lease,
// since the results of a started call belong to its start. No attempt, or another, is refused.
func TestAStartedCallEndsNotStartedOnlyForTheAttemptItsStartNames(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-bound")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	req := reserveAndConsume(t, l, sid, reporter, epoch, "call-1")
	started := start
	started.CallID, started.AttemptID, started.Generation, started.CgroupID = "call-1", &req.AttemptID, 1, 77
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, started))
	if err := l.Release(ctx, sid, epoch); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, nil, notStarted(t, "call-1")); !errors.Is(err, ErrStarted) {
		t.Fatalf("a not_started with no attempt for a started call: %v, want ErrStarted", err)
	}
	other := &NotStartedAttempt{AttemptID: uuid.New(), LauncherID: req.LauncherID, Proof: "toolwrap ended with its gate shut"}
	if _, _, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, other, notStarted(t, "call-1")); !errors.Is(err, ErrStarted) {
		t.Fatalf("a not_started naming another attempt of a started call: %v, want ErrStarted", err)
	}
	if _, inserted, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, provenAttempt(req), notStarted(t, "call-1")); err != nil || !inserted {
		t.Fatalf("the started attempt's own not_started after the lease ended: %v, %v", inserted, err)
	}
	if state, reason := ticketState(t, l, req.AttemptID); state != "closed" || reason != "abort" {
		t.Fatalf("the started attempt's right is %s/%s; want closed/abort", state, reason)
	}
}

// A restart of the executor on the same host reads its predecessor's records, so it may end the
// predecessor's attempt with that attempt's proof. An incarnation on another host may not.
func TestOnlyASameHostRestartEndsItsPredecessorsAttempt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-restart")
	stale := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	req := reserveAndConsume(t, l, sid, stale, epoch, "call-1")
	register := func(host string) ExecutorCredential {
		reg := Registration{Executor: Executor{ID: start.ExecutorID, URL: "http://127.0.0.1:1", Token: "test",
			Incarnation: uuid.New()}, HostRef: host, Evidence: "reaper", RecordDirID: uuid.New()}
		if _, err := l.RegisterExecutor(ctx, reg); err != nil {
			t.Fatalf("register on %s: %v", host, err)
		}
		return ExecutorCredential{ExecutorID: reg.ID, Incarnation: reg.Incarnation, Token: reg.Token}
	}
	elsewhere := register("host:test:b2")
	if _, _, err := l.EndNotStarted(ctx, sid, elsewhere, epoch, start.WorkspaceDir, provenAttempt(req), notStarted(t, "call-1")); !errors.Is(err, ErrAttemptOpen) {
		t.Fatalf("another host ended the attempt: %v, want ErrAttemptOpen", err)
	}
	if n := callResults(t, l, sid, "call-1"); n != 0 {
		t.Fatalf("the refused write left %d results", n)
	}
	restart := register("host:test:b1")
	if _, inserted, err := l.EndNotStarted(ctx, sid, restart, epoch, start.WorkspaceDir, provenAttempt(req), notStarted(t, "call-1")); err != nil || !inserted {
		t.Fatalf("the same-host restart's not_started for its predecessor's attempt: %v, %v", inserted, err)
	}
	if state, reason := ticketState(t, l, req.AttemptID); state != "closed" || reason != "abort" {
		t.Fatalf("the predecessor's right is %s/%s; want closed/abort", state, reason)
	}
}

// A lease with no expiry is not live. Control: the same write under a live lease is admitted by
// the first test.
func TestALeaseWithNoExpiryIsNotLive(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-null-lease")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`update sessions set lease_expires_at = null where id = $1`, sid))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, nil, notStarted(t, "call-1")); !errors.Is(err, ErrFenced) {
		t.Fatalf("a not_started under a lease with no expiry: %v, want ErrFenced", err)
	}
	if n := callResults(t, l, sid, "call-1"); n != 0 {
		t.Fatalf("the refused write left %d results", n)
	}
}

// A right never consumed gives no exception to the lease: the live holder may still take it and
// run the call. Under a lease that moved, or one with no expiry, the reserved attempt's not_started
// writes nothing and leaves the right reserved. Control: the live holder's write of the same
// attempt lands and closes the right as no_fork.
func TestAReservedAttemptEndsNotStartedOnlyUnderTheLiveLease(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-reserved-lease")
	reporter := reporterOf(t, start)
	reserve := func(epoch int64, call string) LaunchRequest {
		req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: call,
			Generation: 1, CgroupID: 77, LauncherID: uuid.New()}
		if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, req); err != nil {
			t.Fatalf("reserve %s: %v", call, err)
		}
		return req
	}
	refused := func(epoch int64, req LaunchRequest, want string) {
		t.Helper()
		if _, _, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, provenAttempt(req), notStarted(t, req.CallID)); !errors.Is(err, ErrFenced) {
			t.Fatalf("a reserved attempt's not_started under %s: %v, want ErrFenced", want, err)
		}
		if n := callResults(t, l, sid, req.CallID); n != 0 {
			t.Fatalf("the refused write under %s left %d results", want, n)
		}
		if state, reason := ticketState(t, l, req.AttemptID); state != "reserved" || reason != "" {
			t.Fatalf("the right is %s/%s after the refusal under %s; want reserved", state, reason, want)
		}
	}

	old := acquire(t, l, sid, "driver")
	planCall(t, l, sid, old, 1, "call-1")
	moved := reserve(old, "call-1")
	if err := l.Release(ctx, sid, old); err != nil {
		t.Fatal(err)
	}
	successor := acquire(t, l, sid, "successor")
	refused(old, moved, "a lease that moved")
	if _, inserted, err := l.EndNotStarted(ctx, sid, reporter, successor, start.WorkspaceDir, provenAttempt(moved), notStarted(t, "call-1")); err != nil || !inserted {
		t.Fatalf("the live holder's not_started of the reserved attempt: %v, %v", inserted, err)
	}
	if state, reason := ticketState(t, l, moved.AttemptID); state != "closed" || reason != "no_fork" {
		t.Fatalf("the reserved right is %s/%s after the live holder's result; want closed/no_fork", state, reason)
	}

	planCall(t, l, sid, successor, 2, "call-2")
	unexpiring := reserve(successor, "call-2")
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`update sessions set lease_expires_at = null where id = $1`, sid))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	refused(successor, unexpiring, "a lease with no expiry")
}
