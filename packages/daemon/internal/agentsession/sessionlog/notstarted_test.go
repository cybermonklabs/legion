package sessionlog

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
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
// call. A right never consumed closes with its result, as no_fork, so nothing can fork after it; a
// consumed one needs the executor's proof that its gate stayed shut, and stays consumed.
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
			Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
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
		Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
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
	if state, reason := ticketState(t, l, consumed.AttemptID); state != "consumed" || reason != "" {
		t.Fatalf("the consumed right is %s/%s after its result; want it left consumed", state, reason)
	}
}

// reserveAndConsume takes one call attempt's right as the fixture's reaper would, in the
// session's workspace directory.
func reserveAndConsume(t *testing.T, l *PG, sid uuid.UUID, reporter ExecutorCredential, epoch int64, call string) LaunchRequest {
	t.Helper()
	ctx := testwait.Context(t)
	var dir string
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select coalesce(workspace ->> 'dir', '') from public.sessions where id = $1`, sid)).Scan(&dir)
	}); err != nil {
		t.Fatal(err)
	}
	req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: call,
		Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: dir}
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

// A consumed right is what a pending stop waits on, and a proven not_started leaves it consumed:
// the session still owes evidence after the result. Two kinds of evidence then close the right,
// in either order, and each close keeps its reason.
//
// The reaper-backed abort closes it as abort. The generation's reaper handed off its own right,
// so the session still owes the drain's answer, and that answer then settles the stop and leaves
// the abort as it was. Or the drain's answer comes first: the generation's own authenticated
// empty, whose challenge covered the right, discharges it and settles the stop, and a later abort
// finds no open right to close. Control: the open right leaves the session owing evidence before
// the result.
func TestAProvenNotStartedLeavesTheRightAPendingStopWaitsOn(t *testing.T) {
	t.Parallel()
	type underStop struct {
		l        *PG
		sid      uuid.UUID
		reporter ExecutorCredential
		req      LaunchRequest
		request  int64
	}
	rightIs := func(t *testing.T, s underStop, state, reason, when string) {
		t.Helper()
		if got, why := ticketState(t, s.l, s.req.AttemptID); got != state || why != reason {
			t.Fatalf("the right is %s/%s %s; want %s/%s", got, why, when, state, reason)
		}
	}
	awaits := func(t *testing.T, s underStop, owed bool, when string) {
		t.Helper()
		status, err := s.l.StopStatus(testwait.Context(t), s.sid)
		if err != nil || (len(status.AwaitingEvidence) != 0) != owed {
			t.Fatalf("%s the stop awaits %+v, %v; want evidence owed: %v", when, status.AwaitingEvidence, err, owed)
		}
	}
	// resulted asks a session to stop while its call's right is consumed, and writes the call's
	// proven not_started.
	resulted := func(t *testing.T, name string) underStop {
		t.Helper()
		ctx := testwait.Context(t)
		l := openLog(t, time.Minute)
		sid, start := registeredToolWorkspace(t, l, name)
		reporter := reporterOf(t, start)
		epoch := acquire(t, l, sid, "driver")
		planCall(t, l, sid, epoch, 1, "call-1")
		req := reserveAndConsume(t, l, sid, reporter, epoch, "call-1")
		request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
			event.StopRequested{DeliveryID: "stop-" + name, Reason: "test"}), AppendOpts{})
		if head, err := l.Head(ctx, sid); err != nil || !head.AwaitingEvidence {
			t.Fatalf("an open consumed right left awaiting %v, %v; want the session to owe evidence", head.AwaitingEvidence, err)
		}
		if _, inserted, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, provenAttempt(req), notStarted(t, "call-1")); err != nil || !inserted {
			t.Fatalf("the proven not_started during the stop: %v, %v", inserted, err)
		}
		s := underStop{l: l, sid: sid, reporter: reporter, req: req, request: request}
		rightIs(t, s, "consumed", "", "after its result")
		awaits(t, s, true, "after the result with the right still consumed")
		return s
	}
	// report writes the generation's own authenticated empty, answering the drain challenge.
	report := func(t *testing.T, s underStop) {
		t.Helper()
		ctx := testwait.Context(t)
		drain, err := s.l.ConfirmDrained(ctx, s.sid, s.reporter, DrainRequest{RequestSeq: s.request, Incarnation: s.reporter.Incarnation, Generation: 1})
		if err != nil {
			t.Fatalf("the drain of the generation: %v", err)
		}
		if _, err := s.l.AppendEvidence(ctx, s.sid, s.reporter, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
			Incarnation: event.Incarnation{ExecutorID: s.reporter.ExecutorID, Incarnation: s.reporter.Incarnation},
			Generation:  1, Cutoff: drain.Cutoff, RequestSeq: s.request, DrainID: &drain.DrainID})); err != nil {
			t.Fatalf("the challenged report: %v", err)
		}
	}
	abort := func(t *testing.T, s underStop) error {
		t.Helper()
		return s.l.AbortLaunchTicket(testwait.Context(t), s.sid, s.reporter, s.req.AttemptID, s.req.LauncherID,
			"the reaper reported that the attempt's child never came to exist")
	}

	t.Run("the_abort_first", func(t *testing.T) {
		t.Parallel()
		s := resulted(t, "not-started-abort-first")
		if err := abort(t, s); err != nil {
			t.Fatalf("the reaper-backed abort of the consumed right: %v", err)
		}
		rightIs(t, s, "closed", "abort", "after the reaper-backed abort")
		awaits(t, s, true, "after the abort and before the drain's report")
		report(t, s)
		rightIs(t, s, "closed", "abort", "after the drain's report")
		awaits(t, s, false, "after the abort and the report")
	})
	t.Run("the_drain_answer_first", func(t *testing.T) {
		t.Parallel()
		s := resulted(t, "not-started-drain-first")
		report(t, s)
		rightIs(t, s, "closed", "discharged", "after the generation's own drain answer")
		awaits(t, s, false, "after the drain answer discharged the right")
		if err := abort(t, s); !errors.Is(err, ErrNoTicket) {
			t.Fatalf("the abort after the discharge answered %v; want ErrNoTicket", err)
		}
		rightIs(t, s, "closed", "discharged", "after a later abort")
	})
}

// A result written while an attempt's right stayed open is answered, not repeated, by that
// attempt's proven not_started: the one result stands and nothing more is written. A reserved
// right is closed as no_fork by it, which needs no live lease, since nothing forked under it. A
// consumed right stays consumed.
func TestAProvenNotStartedUnderAResultClosesOnlyAReservedRight(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-repair")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	planCall(t, l, sid, epoch, 2, "call-2")
	reserved := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "call-1",
		Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, reserved); err != nil {
		t.Fatalf("reserve call-1: %v", err)
	}
	consumed := reserveAndConsume(t, l, sid, reporter, epoch, "call-2")
	settled := map[string]int64{}
	for _, call := range []string{"call-1", "call-2"} {
		settled[call] = mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolResult, event.AuthorDriver,
			event.ToolResult{CallID: call, Status: event.StatusMayHaveRun}))[0]
	}
	for _, attempt := range []uuid.UUID{reserved.AttemptID, consumed.AttemptID} {
		if state, _ := ticketState(t, l, attempt); state == "closed" {
			t.Fatal("the driver's result closed a right, so there is nothing to repair")
		}
	}
	if err := l.Release(ctx, sid, epoch); err != nil {
		t.Fatal(err)
	}
	for _, req := range []LaunchRequest{reserved, consumed} {
		seq, inserted, err := l.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, provenAttempt(req), notStarted(t, req.CallID))
		if err != nil || inserted || seq != settled[req.CallID] {
			t.Fatalf("%s's not_started answered %d, %v, %v; want the driver's result %d and nothing written", req.CallID, seq, inserted, err, settled[req.CallID])
		}
		if n := callResults(t, l, sid, req.CallID); n != 1 {
			t.Fatalf("%s has %d results, want 1", req.CallID, n)
		}
	}
	if state, reason := ticketState(t, l, reserved.AttemptID); state != "closed" || reason != "no_fork" {
		t.Fatalf("the reserved right is %s/%s after the repair; want closed/no_fork", state, reason)
	}
	if state, reason := ticketState(t, l, consumed.AttemptID); state != "consumed" || reason != "" {
		t.Fatalf("the consumed right is %s/%s after the not_started; want it left consumed", state, reason)
	}
}

// A call whose start names an attempt takes a not_started only for that attempt, under any lease,
// since the results of a started call belong to its start. No attempt, or another, is refused. The
// attempt's consumed right stays consumed.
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
	if state, reason := ticketState(t, l, req.AttemptID); state != "consumed" || reason != "" {
		t.Fatalf("the started attempt's right is %s/%s; want it left consumed", state, reason)
	}
}

// A restart of the executor on the same host reads its predecessor's records, so it may end the
// predecessor's attempt with that attempt's proof. An incarnation on another host may not. The
// predecessor's consumed right stays consumed: the restart's proof does not close it.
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
	if state, reason := ticketState(t, l, req.AttemptID); state != "consumed" || reason != "" {
		t.Fatalf("the predecessor's right is %s/%s; want it left consumed", state, reason)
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
			Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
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

// No door but agentsession_end_not_started writes a not_started, whoever it names as its author.
// The Go doors refuse one before the round trip. The database refuses it too, as the authority:
// at the generic append a driver or executor login may call, and at a plain insert by each role
// that may insert events. The append is asked again after the result exists, where it would
// otherwise answer the stored result as a repeat. Control: the executor login's fenced door
// writes the one result in the same test, so a log that refused every not_started fails here;
// a door that let one through fails on its refusal or on the count of results.
func TestOnlyTheFencedDoorWritesANotStarted(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_sessionlog")
	l, _ := openLogAt(t, dsn, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-doors")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "c1")
	login := map[string]*PG{}
	for _, role := range []string{"agentsession_executor", "agentsession_driver", "agentsession_gateway"} {
		login[role] = OpenLoginForTest(t, ctx, l, dsn, role)
	}
	result := func(author event.Author) event.Event {
		return mustEvent(t, event.KindToolResult, author, event.ToolResult{CallID: "c1", Status: event.StatusNotStarted})
	}
	authors := []event.Author{event.AuthorExecutor, event.AuthorDriver}
	head := func() int64 {
		t.Helper()
		var seq int64
		if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Read(`select head_seq from public.sessions where id = $1`, sid)).Scan(&seq)
		}); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	refusedByTheDatabase := func(door string, err error, want string) {
		t.Helper()
		var db *pgconn.PgError
		if !errors.As(err, &db) || db.Code != "P1001" || !strings.Contains(db.Message, want) {
			t.Errorf("%s: %v; want P1001 saying %q", door, err, want)
		}
	}
	// Go reads a body's keys ignoring case, the long s folding to s, so each of these bodies is a
	// not_started to a reader. The log refuses them for their spelling, before the status is read.
	variants := []string{`{"call_id":"c1","Status":"not_started"}`, `{"call_id":"c1","ſtatus":"not_started"}`}
	for _, v := range variants {
		if got, err := event.Decode[event.ToolResult]([]byte(v)); err != nil || got.Status != event.StatusNotStarted || got.CallID != "c1" {
			t.Fatalf("Go reads %s as %+v, %v; this case needs a body Go reads as c1's not_started", v, got, err)
		}
	}
	type body struct{ text, want string }
	bodies := func(author event.Author) []body {
		out := []body{{string(result(author).Body), "agentsession_end_not_started"}}
		for _, v := range variants {
			out = append(out, body{v, "only as status and call_id"})
		}
		return out
	}
	sqlDoors := func(when string) {
		t.Helper()
		for _, role := range []string{"agentsession_executor", "agentsession_driver"} {
			for _, author := range authors {
				for _, b := range bodies(author) {
					next := head() + 1
					err := login[role].pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
						var seq int64
						return tx.QueryRow(ctx, pg.Write(`select public.agentsession_append_event_v2($1, $2, 'tool_result', $3, $4, $5::jsonb, null, 'c1', 'agentsession')`,
							sid, next, string(author), epoch, b.text)).Scan(&seq)
					})
					refusedByTheDatabase(when+": "+role+" appends the "+string(author)+"'s "+b.text, err, b.want)
				}
			}
		}
		for _, role := range []string{"agentsession_executor", "agentsession_driver", "agentsession_gateway"} {
			for _, author := range authors {
				for _, b := range bodies(author) {
					next := head() + 1
					err := login[role].pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
						_, err := tx.Exec(ctx, pg.Write(`insert into public.events (session_id, seq, kind, author, epoch, body)
							values ($1, $2, 'tool_result', $3, $4, $5::jsonb)`, sid, next, string(author), epoch, b.text))
						return err
					})
					refusedByTheDatabase(when+": "+role+" inserts the "+string(author)+"'s "+b.text, err, b.want)
				}
			}
		}
	}

	executor, driver := login["agentsession_executor"], login["agentsession_driver"]
	for _, author := range authors {
		ev := result(author)
		for _, door := range []struct {
			name  string
			write func() error
		}{
			{"AppendResult", func() error { _, err := executor.AppendResult(ctx, sid, ev); return err }},
			{"AppendFileResult", func() error { _, err := executor.AppendFileResult(ctx, sid, ev); return err }},
			{"Write", func() error { _, err := driver.Write(ctx, sid, epoch, ev); return err }},
		} {
			if err := door.write(); !errors.Is(err, ErrWriter) {
				t.Errorf("%s of the %s's not_started: %v, want ErrWriter", door.name, author, err)
			}
		}
	}
	sqlDoors("before the result")
	if n := callResults(t, l, sid, "c1"); n != 0 {
		t.Fatalf("the refused doors left %d results", n)
	}

	seq, inserted, err := executor.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, nil, result(event.AuthorExecutor))
	if err != nil || !inserted || seq <= 0 {
		t.Fatalf("the executor login's fenced door: %d, %v, %v; want the call's one result", seq, inserted, err)
	}
	sqlDoors("after the result")
	if n := callResults(t, l, sid, "c1"); n != 1 {
		t.Fatalf("the call has %d results, want the fenced door's one", n)
	}
}

// The executor role reaches agentsession_end_not_started only through its grant, connected as
// TestOnlyTheFencedDoorWritesANotStarted connects. Through that login, a proven not_started closes
// a reserved right as no_fork and leaves a consumed right consumed. Control: the reserved right's
// close, through the same login in the same test, shows the door closes what it may; a door that
// closes a consumed right fails on that right's state.
func TestTheExecutorRolesNotStartedLeavesAConsumedRightConsumed(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_sessionlog")
	l, _ := openLogAt(t, dsn, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "not-started-role-consumed")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "c1")
	planCall(t, l, sid, epoch, 2, "c2")
	executor := OpenLoginForTest(t, ctx, l, dsn, "agentsession_executor")
	request := func(call string) LaunchRequest {
		req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: call,
			Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
		if _, err := executor.ReserveToolAttempt(ctx, sid, reporter, epoch, req); err != nil {
			t.Fatalf("the executor login's reservation of %s: %v", call, err)
		}
		return req
	}
	reserved, consumed := request("c1"), request("c2")
	if granted, err := executor.ConsumeLaunchTicket(ctx, sid, reporter, consumed.AttemptID, consumed.LauncherID, reaperForker()); err != nil || !granted {
		t.Fatalf("the executor login's consume of c2: %v, %v", granted, err)
	}
	for _, req := range []LaunchRequest{reserved, consumed} {
		if _, inserted, err := executor.EndNotStarted(ctx, sid, reporter, epoch, start.WorkspaceDir, provenAttempt(req), notStarted(t, req.CallID)); err != nil || !inserted {
			t.Fatalf("the executor login's not_started of %s: %v, %v", req.CallID, inserted, err)
		}
		if n := callResults(t, l, sid, req.CallID); n != 1 {
			t.Fatalf("%s has %d results, want the one not_started", req.CallID, n)
		}
	}
	if state, reason := ticketState(t, l, reserved.AttemptID); state != "closed" || reason != "no_fork" {
		t.Fatalf("the reserved right is %s/%s after the executor login's not_started; want closed/no_fork", state, reason)
	}
	if state, reason := ticketState(t, l, consumed.AttemptID); state != "consumed" || reason != "" {
		t.Fatalf("the consumed right is %s/%s after the executor login's not_started; want it left consumed", state, reason)
	}
}
