package sessionlog

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The executor of a crashed Run took its call's right and crashed before the start, so the right
// stays consumed and no process of the restart can close it. Only independent evidence that no
// process of it can exist discharges it: the fence of its incarnation, or an authenticated empty
// whose drain challenge covered it. These tests put each one in turn after that crash.

// registerOn registers a new incarnation of the executor id on host, as a restart does.
func registerOn(t *testing.T, l *PG, id, host string) ExecutorCredential {
	t.Helper()
	reg := Registration{Executor: Executor{ID: id, URL: "http://127.0.0.1:1", Token: "test",
		Incarnation: uuid.New()}, HostRef: host, Evidence: "reaper", RecordDirID: uuid.New()}
	if _, err := l.RegisterExecutor(testwait.Context(t), reg); err != nil {
		t.Fatalf("register %s on %s: %v", id, host, err)
	}
	return ExecutorCredential{ExecutorID: reg.ID, Incarnation: reg.Incarnation, Token: reg.Token}
}

// settleByDriver is the live driver's end of a call whose executor has no record of it: the
// call may have run, and the turn ends.
func settleByDriver(t *testing.T, l *PG, sid uuid.UUID, epoch int64, turn int, call string) {
	t.Helper()
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolResult, event.AuthorDriver,
		event.ToolResult{CallID: call, Status: event.StatusMayHaveRun}))
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnEnded, event.AuthorDriver,
		event.TurnEnded{Turn: turn, Code: event.CodeDone}))
}

func requestStop(t *testing.T, l *PG, sid uuid.UUID, delivery string) int64 {
	t.Helper()
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: delivery, Reason: "test"}), AppendOpts{})
	return request
}

func completeStop(t *testing.T, l *PG, sid uuid.UUID, epoch, request int64, delivery string) error {
	t.Helper()
	_, err := l.Write(testwait.Context(t), sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: delivery}))
	return err
}

// owes says whether the stop status names the incarnation as owing evidence.
func owes(t *testing.T, l *PG, sid, incarnation uuid.UUID) bool {
	t.Helper()
	status, err := l.StopStatus(testwait.Context(t), sid)
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(status.AwaitingEvidence, func(w EvidenceWait) bool {
		return w.Incarnation.Incarnation == incarnation
	})
}

// closedAt is the log sequence a right was closed at, 0 when none was recorded.
func closedAt(t *testing.T, l *PG, attempt uuid.UUID) int64 {
	t.Helper()
	var seq int64
	if err := l.pool.Read(testwait.Context(t), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select coalesce(closed_seq, 0) from public.launch_tickets
			where attempt_id = $1`, attempt)).Scan(&seq)
	}); err != nil {
		t.Fatal(err)
	}
	return seq
}

// fencedAt is the sequence of the session's one calls_fenced row, 0 when there is none.
func fencedAt(t *testing.T, l *PG, sid uuid.UUID) int64 {
	t.Helper()
	var seq int64
	if err := l.pool.Read(testwait.Context(t), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select coalesce(max(seq), 0) from public.events
			where session_id = $1 and kind = 'calls_fenced'`, sid)).Scan(&seq)
	}); err != nil {
		t.Fatal(err)
	}
	return seq
}

// The crashed Run's machine is lost and the executor comes back on a new boot. The fence of the
// lost boot discharges the consumed right in the transaction that writes calls_fenced, and the
// stop completes. Control: before the fence the stop is refused, the incarnation owes evidence,
// and its right is still consumed.
func TestAFenceDischargesTheRightALostMachineHeld(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "lost-machine-right")
	lost := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	crashed := reserveAndConsume(t, l, sid, lost, epoch, "call-1")
	restart := registerOn(t, l, start.ExecutorID, "host:test:b2")
	settleByDriver(t, l, sid, epoch, 1, "call-1")
	request := requestStop(t, l, sid, "stop-lost-machine")

	if err := completeStop(t, l, sid, epoch, request, "stop-lost-machine"); !errors.Is(err, ErrStopNotDone) {
		t.Fatalf("the stop before the fence: %v, want ErrStopNotDone", err)
	}
	if !owes(t, l, sid, lost.Incarnation) {
		t.Fatal("before the fence the lost incarnation owes nothing; want it to owe evidence")
	}
	if state, reason := ticketState(t, l, crashed.AttemptID); state != "consumed" {
		t.Fatalf("before the fence the crashed right is %s/%s; want consumed", state, reason)
	}

	fenceID, fenced, err := l.FenceExecutor(ctx, Fence{ExecutorID: lost.ExecutorID, Incarnation: lost.Incarnation,
		HostRef: "host:test:b1", Method: "host_rebooted", Proof: restart.Token})
	if err != nil || fenceID == 0 || !slices.Contains(fenced, sid) {
		t.Fatalf("the fence of the lost boot: %d, %v, %v; want it to name the session", fenceID, fenced, err)
	}
	if state, reason := ticketState(t, l, crashed.AttemptID); state != "closed" || reason != "discharged" {
		t.Fatalf("after the fence the crashed right is %s/%s; want closed/discharged", state, reason)
	}
	if at, fence := closedAt(t, l, crashed.AttemptID), fencedAt(t, l, sid); at == 0 || at != fence {
		t.Fatalf("the right closed at %d and the fence wrote calls_fenced at %d; want the same row", at, fence)
	}
	if err := completeStop(t, l, sid, epoch, request, "stop-lost-machine"); err != nil {
		t.Fatalf("the stop after the fence: %v", err)
	}
}

// After the same crash and loss, the consumed right keeps any fresh attempt of its call from
// being admitted (P1026), in any incarnation. The fence discharges it and revokes the right the
// lost incarnation reserved and never took, and the restart's fresh attempt of the call is then
// admitted. Control: the same attempt before the fence is refused with ErrAttemptOpen.
func TestAFenceLetsAFreshAttemptOfTheCrashedCallIn(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "fenced-attempt")
	lost := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	crashed := reserveAndConsume(t, l, sid, lost, epoch, "call-1")
	untaken := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "helper", Generation: 1,
		CgroupID: 77, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, lost, epoch, untaken); err != nil {
		t.Fatalf("the lost incarnation's helper right: %v", err)
	}
	restart := registerOn(t, l, start.ExecutorID, "host:test:b2")
	reaper := reapGeneration(t, l, sid, restart, epoch, 1, 78)
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, restart, reaper.AttemptID, reaper.LauncherID,
		executorForker()); err != nil || !granted {
		t.Fatalf("the restart took its reaper's right: %v, %v", granted, err)
	}
	if err := l.HandoffLaunchTicket(ctx, sid, restart, reaper.AttemptID, reaper.LauncherID,
		"reaper", reaperForker()); err != nil {
		t.Fatal(err)
	}
	retry := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "call-1",
		Generation: 1, CgroupID: 78, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, restart, epoch, retry); !errors.Is(err, ErrAttemptOpen) {
		t.Fatalf("a fresh attempt while the crashed right is consumed: %v, want ErrAttemptOpen", err)
	}

	if _, fenced, err := l.FenceExecutor(ctx, Fence{ExecutorID: lost.ExecutorID, Incarnation: lost.Incarnation,
		HostRef: "host:test:b1", Method: "host_rebooted", Proof: restart.Token}); err != nil || !slices.Contains(fenced, sid) {
		t.Fatalf("the fence of the lost boot: %v, %v; want it to name the session", fenced, err)
	}
	if state, reason := ticketState(t, l, crashed.AttemptID); state != "closed" || reason != "discharged" {
		t.Fatalf("after the fence the crashed right is %s/%s; want closed/discharged", state, reason)
	}
	if state, reason := ticketState(t, l, untaken.AttemptID); state != "closed" || reason != "revoked" {
		t.Fatalf("after the fence the untaken right is %s/%s; want closed/revoked", state, reason)
	}
	if _, err := l.ReserveToolAttempt(ctx, sid, restart, epoch, retry); err != nil {
		t.Fatalf("the fresh attempt after the fence: %v", err)
	}
}

// The executor restarts on the same boot and the crashed Run's reaper is gone. The restart
// records the loss, retires the instance the log recorded, and answers the group challenge with
// the instance read empty: that report discharges the consumed right, the incarnation settles,
// and the stop completes. Control: loss and retirement discharge nothing, so before the report
// the right is consumed and the stop is refused.
func TestAGroupDrainDischargesTheRightOfALostReaper(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "lost-reaper-right")
	crashedInc := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	crashed := reserveAndConsume(t, l, sid, crashedInc, epoch, "call-1")
	restart := registerOn(t, l, start.ExecutorID, "host:test:b1")
	settleByDriver(t, l, sid, epoch, 1, "call-1")
	request := requestStop(t, l, sid, "stop-lost-reaper")
	who := event.Incarnation{ExecutorID: crashedInc.ExecutorID, Incarnation: crashedInc.Incarnation}
	if _, err := l.AppendEvidence(ctx, sid, restart, mustEvent(t, event.KindProcessesLost, event.AuthorExecutor,
		event.ProcessesLost{Incarnation: who, Generation: 1, Reason: "the reaper does not answer"})); err != nil {
		t.Fatalf("the loss: %v", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, restart, mustEvent(t, event.KindCgroupRetired, event.AuthorExecutor,
		event.CgroupRetired{Incarnation: who, CgroupID: 77, RequestSeq: request})); err != nil {
		t.Fatalf("the retirement: %v", err)
	}

	if state, reason := ticketState(t, l, crashed.AttemptID); state != "consumed" {
		t.Fatalf("after loss and retirement the crashed right is %s/%s; want consumed", state, reason)
	}
	if err := completeStop(t, l, sid, epoch, request, "stop-lost-reaper"); !errors.Is(err, ErrStopNotDone) {
		t.Fatalf("the stop before the group report: %v, want ErrStopNotDone", err)
	}
	if !owes(t, l, sid, crashedInc.Incarnation) {
		t.Fatal("before the group report the crashed incarnation owes nothing; want it to owe evidence")
	}

	drain, err := l.ConfirmDrained(ctx, sid, restart, DrainRequest{RequestSeq: request,
		Incarnation: crashedInc.Incarnation, Generation: 1, CgroupID: 77})
	if err != nil {
		t.Fatalf("the group challenge: %v", err)
	}
	seq, err := l.AppendEvidence(ctx, sid, restart, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor,
		event.ProcessesEnded{Incarnation: who, Generation: 1, Scope: "session_cgroup", CgroupID: 77,
			RequestSeq: request, Cutoff: drain.Cutoff, DrainID: &drain.DrainID}))
	if err != nil || seq == 0 {
		t.Fatalf("the group report: %d, %v", seq, err)
	}
	if state, reason := ticketState(t, l, crashed.AttemptID); state != "closed" || reason != "discharged" {
		t.Fatalf("after the group report the crashed right is %s/%s; want closed/discharged", state, reason)
	}
	if at := closedAt(t, l, crashed.AttemptID); at != seq {
		t.Fatalf("the right closed at %d; want the group report's row %d", at, seq)
	}
	if !slices.Contains(settledIncarnations(t, l, sid), crashedInc.Incarnation) {
		t.Fatal("the group report settled nothing for the crashed incarnation")
	}
	if err := completeStop(t, l, sid, epoch, request, "stop-lost-reaper"); err != nil {
		t.Fatalf("the stop after the group report: %v", err)
	}
}

// The executor restarts on the same boot and the crashed Run's reaper survives, so the restart
// drains that generation: the reaper seals its admission, ends its calls and answers the
// generation's challenge. That report discharges the consumed right it covered, the incarnation
// settles, and the stop completes. Control: before the report the right is consumed and the stop
// is refused.
func TestAGenerationDrainDischargesTheRightItsSealedReaperHeld(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "drained-right")
	crashedInc := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")
	crashed := reserveAndConsume(t, l, sid, crashedInc, epoch, "call-1")
	restart := registerOn(t, l, start.ExecutorID, "host:test:b1")
	settleByDriver(t, l, sid, epoch, 1, "call-1")
	request := requestStop(t, l, sid, "stop-drained")

	if err := completeStop(t, l, sid, epoch, request, "stop-drained"); !errors.Is(err, ErrStopNotDone) {
		t.Fatalf("the stop before the generation's report: %v, want ErrStopNotDone", err)
	}
	if state, reason := ticketState(t, l, crashed.AttemptID); state != "consumed" {
		t.Fatalf("before the report the crashed right is %s/%s; want consumed", state, reason)
	}

	drain, err := l.ConfirmDrained(ctx, sid, restart, DrainRequest{RequestSeq: request,
		Incarnation: crashedInc.Incarnation, Generation: 1})
	if err != nil {
		t.Fatalf("the generation's challenge: %v", err)
	}
	seq, err := l.AppendEvidence(ctx, sid, restart, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor,
		event.ProcessesEnded{Incarnation: event.Incarnation{ExecutorID: crashedInc.ExecutorID, Incarnation: crashedInc.Incarnation},
			Generation: 1, RequestSeq: request, Cutoff: drain.Cutoff, DrainID: &drain.DrainID}))
	if err != nil || seq == 0 {
		t.Fatalf("the generation's report: %d, %v", seq, err)
	}
	if state, reason := ticketState(t, l, crashed.AttemptID); state != "closed" || reason != "discharged" {
		t.Fatalf("after the report the crashed right is %s/%s; want closed/discharged", state, reason)
	}
	if at := closedAt(t, l, crashed.AttemptID); at != seq {
		t.Fatalf("the right closed at %d; want the report's row %d", at, seq)
	}
	if owes(t, l, sid, crashedInc.Incarnation) {
		t.Fatal("after the report the crashed incarnation still owes evidence")
	}
	if err := completeStop(t, l, sid, epoch, request, "stop-drained"); err != nil {
		t.Fatalf("the stop after the generation's report: %v", err)
	}
}
