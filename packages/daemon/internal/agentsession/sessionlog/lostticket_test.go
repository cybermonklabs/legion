package sessionlog

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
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
		Generation: 1, CgroupID: 78, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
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

// The executor restarts on the same boot and the crashed Run's reaper does not answer. The
// restart records the loss, retires the instance the log recorded, and answers the group
// challenge with the instance read empty. That reading does not discharge the consumed right:
// the reaper is not inside the instance it read, so a reaper that only stopped answering may be
// alive and clone under the right after the reading. The right stays consumed, the incarnation
// keeps owing, and the stop is refused. Only a fence, which proves no process of the incarnation
// is left, discharges it, and the stop then completes. Control: the same group report settles
// nothing before it either, so the refusal after it is the report's, not a stop never owed.
func TestAGroupDrainLeavesTheRightOfALostReaperOwed(t *testing.T) {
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
	if state, reason := ticketState(t, l, crashed.AttemptID); state != "consumed" {
		t.Fatalf("after the group report the crashed right is %s/%s; want it still consumed", state, reason)
	}
	if !owes(t, l, sid, crashedInc.Incarnation) {
		t.Fatal("after the group report the crashed incarnation owes nothing; want it to keep owing for its open right")
	}
	if err := completeStop(t, l, sid, epoch, request, "stop-lost-reaper"); !errors.Is(err, ErrStopNotDone) {
		t.Fatalf("the stop after the group report: %v, want ErrStopNotDone while the right is open", err)
	}

	// A newer boot of the same executor fences the crashed one: that proof covers its reaper.
	reboot := registerOn(t, l, start.ExecutorID, "host:test:b2")
	if _, fenced, err := l.FenceExecutor(ctx, Fence{ExecutorID: crashedInc.ExecutorID, Incarnation: crashedInc.Incarnation,
		HostRef: "host:test:b1", Method: "host_rebooted", Proof: reboot.Token}); err != nil || !slices.Contains(fenced, sid) {
		t.Fatalf("the fence of the crashed boot: %v, %v; want it to name the session", fenced, err)
	}
	if state, reason := ticketState(t, l, crashed.AttemptID); state != "closed" || reason != "discharged" {
		t.Fatalf("after the fence the crashed right is %s/%s; want closed/discharged", state, reason)
	}
	if err := completeStop(t, l, sid, epoch, request, "stop-lost-reaper"); err != nil {
		t.Fatalf("the stop after the fence: %v", err)
	}
}

// A generation's reaper seals its admission, ends its calls and answers the generation's
// challenge. When the executor that consumed a right reports its own generation, as it does after
// the log refused that right's handoff, the report discharges the right and the stop completes.
// When a restart on the same boot relays the report of the crashed incarnation's surviving
// reaper, the report discharges nothing: the crashed right closes only through the adoption,
// against what that reaper recorded, or through a fence. Control: before each report the right is
// consumed and the stop is refused; without the reporter check in the discharge, the restart's
// report closes the crashed right and the second case fails.
func TestAGenerationDrainDischargesOnlyItsOwnIncarnationsRight(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		name := "its_own_incarnation"
		if restart {
			name = "a_restart_relaying_the_crashed_incarnation"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			l := openLog(t, time.Minute)
			sid, start := registeredToolWorkspace(t, l, "drained-right")
			holder := reporterOf(t, start)
			epoch := acquire(t, l, sid, "driver")
			planCall(t, l, sid, epoch, 1, "call-1")
			held := reserveAndConsume(t, l, sid, holder, epoch, "call-1")
			reporter := holder
			if restart {
				reporter = registerOn(t, l, start.ExecutorID, "host:test:b1")
			}
			settleByDriver(t, l, sid, epoch, 1, "call-1")
			request := requestStop(t, l, sid, "stop-drained")

			if err := completeStop(t, l, sid, epoch, request, "stop-drained"); !errors.Is(err, ErrStopNotDone) {
				t.Fatalf("the stop before the generation's report: %v, want ErrStopNotDone", err)
			}
			if state, reason := ticketState(t, l, held.AttemptID); state != "consumed" {
				t.Fatalf("before the report the right is %s/%s; want consumed", state, reason)
			}

			drain, err := l.ConfirmDrained(ctx, sid, reporter, DrainRequest{RequestSeq: request,
				Incarnation: holder.Incarnation, Generation: 1})
			if err != nil {
				t.Fatalf("the generation's challenge: %v", err)
			}
			seq, err := l.AppendEvidence(ctx, sid, reporter, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor,
				event.ProcessesEnded{Incarnation: event.Incarnation{ExecutorID: holder.ExecutorID, Incarnation: holder.Incarnation},
					Generation: 1, RequestSeq: request, Cutoff: drain.Cutoff, DrainID: &drain.DrainID}))
			if err != nil || seq == 0 {
				t.Fatalf("the generation's report: %d, %v", seq, err)
			}

			if restart {
				if state, reason := ticketState(t, l, held.AttemptID); state != "consumed" {
					t.Fatalf("after the restart's report the crashed right is %s/%s; want it still consumed", state, reason)
				}
				if !owes(t, l, sid, holder.Incarnation) {
					t.Fatal("after the restart's report the crashed incarnation no longer owes evidence")
				}
				if err := completeStop(t, l, sid, epoch, request, "stop-drained"); !errors.Is(err, ErrStopNotDone) {
					t.Fatalf("the stop after the restart's report: %v, want ErrStopNotDone", err)
				}
				// The surviving reaper kept its abort and proves that nothing was cloned; the
				// restart adopts the right on that proof.
				if err := l.AdoptAbortLaunchTicket(ctx, sid, reporter, holder.Incarnation, held.AttemptID, held.LauncherID,
					"aborted before fork", reaperForker()); err != nil {
					t.Fatalf("adopt the crashed right's abort: %v", err)
				}
				if state, reason := ticketState(t, l, held.AttemptID); state != "closed" || reason != "abort" {
					t.Fatalf("after the adoption the crashed right is %s/%s; want closed/abort", state, reason)
				}
			} else {
				if state, reason := ticketState(t, l, held.AttemptID); state != "closed" || reason != "discharged" {
					t.Fatalf("after the report the right is %s/%s; want closed/discharged", state, reason)
				}
				if at := closedAt(t, l, held.AttemptID); at != seq {
					t.Fatalf("the right closed at %d; want the report's row %d", at, seq)
				}
			}
			if owes(t, l, sid, holder.Incarnation) {
				t.Fatal("the incarnation still owes evidence after its right closed")
			}
			if err := completeStop(t, l, sid, epoch, request, "stop-drained"); err != nil {
				t.Fatalf("the stop after the right closed: %v", err)
			}
		})
	}
}

// A drain discharges a consumed right only when the report comes from the right's own
// incarnation, answers the challenge the log issued to that incarnation, and that challenge names
// the right's own generation. An exec_failed close takes a consumed right only on a call leaf that
// is not the right's own cgroup. Each case below consumes call-1 of incarnation A in generation 1,
// then puts one wrong report or close against it through the executor's own login, and reads the
// row: the right stays consumed, A still owes evidence, and the stop is refused. Where the log
// raises, the case checks the exact refusal; where it writes the report, the case checks that the
// report discharged nothing.
//
// Controls: A's own report, answering its own challenge, discharges the right and the stop then
// completes; an exec_failed close, and its adoption by a restart, on a leaf that is not the
// right's cgroup closes it. So each check below can see a discharge in the setup it runs in.
func TestOnlyItsOwnDrainAnswerDischargesAConsumedRight(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_sessionlog")
	l, _ := openLogAt(t, dsn, time.Minute)
	executor := OpenLoginForTest(t, ctx, l, dsn, "agentsession_executor")
	const (
		notCurrent  = "executor credential or reported incarnation is not current"
		noChallenge = "stale_report: the report answers no challenge of this instance"
		failedExec  = "call-1 failed its exec: exec format error"
	)

	// held is one session whose call-1 right incarnation A (holder) consumed in generation 1,
	// cgroup 77, through the reaper's recorded tuple.
	type held struct {
		name    string
		sid     uuid.UUID
		holder  ExecutorCredential
		right   LaunchRequest
		epoch   int64
		request int64
	}
	consumed := func(t *testing.T, name string) *held {
		t.Helper()
		sid, start := registeredToolWorkspace(t, l, name)
		holder := reporterOf(t, start)
		epoch := acquire(t, l, sid, "driver")
		planCall(t, l, sid, epoch, 1, "call-1")
		return &held{name: name, sid: sid, holder: holder, epoch: epoch,
			right: reserveAndConsume(t, l, sid, holder, epoch, "call-1")}
	}
	// stop ends the turn as the live driver does and requests the stop that the right holds.
	stop := func(t *testing.T, h *held) {
		t.Helper()
		settleByDriver(t, l, h.sid, h.epoch, 1, "call-1")
		h.request = requestStop(t, l, h.sid, "stop-"+h.name)
	}
	// challenge is the drain the log issues for the holder's instance, asked for by the
	// credential by: one generation when cgroup is 0, the retired session cgroup otherwise.
	challenge := func(t *testing.T, h *held, by ExecutorCredential, generation int64, cgroup uint64) Drain {
		t.Helper()
		drain, err := executor.ConfirmDrained(ctx, h.sid, by, DrainRequest{RequestSeq: h.request,
			Incarnation: h.holder.Incarnation, Generation: generation, CgroupID: cgroup})
		if err != nil {
			t.Fatalf("the challenge for generation %d, cgroup %d: %v", generation, cgroup, err)
		}
		return drain
	}
	who := func(h *held) event.Incarnation {
		return event.Incarnation{ExecutorID: h.holder.ExecutorID, Incarnation: h.holder.Incarnation}
	}
	// answer is the report that answers drain exactly, as the holder's reaper writes it.
	answer := func(h *held, drain Drain) event.ProcessesEnded {
		body := event.ProcessesEnded{Incarnation: who(h), Generation: drain.Generation,
			RequestSeq: drain.RequestSeq, Cutoff: drain.Cutoff, DrainID: &drain.DrainID}
		if drain.CgroupID != 0 {
			body.Scope, body.CgroupID = "session_cgroup", drain.CgroupID
		}
		return body
	}
	// report writes body through the executor's own login, under the credential as.
	report := func(t *testing.T, h *held, as ExecutorCredential, body event.ProcessesEnded) (int64, error) {
		t.Helper()
		return executor.AppendEvidence(ctx, h.sid, as, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, body))
	}
	evidence := func(t *testing.T, h *held, kind event.Kind, body any) {
		t.Helper()
		if _, err := l.AppendEvidence(ctx, h.sid, h.holder, mustEvent(t, kind, event.AuthorExecutor, body)); err != nil {
			t.Fatalf("the holder's %s: %v", kind, err)
		}
	}
	lose := func(t *testing.T, h *held) {
		t.Helper()
		evidence(t, h, event.KindProcessesLost, event.ProcessesLost{Incarnation: who(h), Generation: 1,
			Reason: "the reaper does not answer"})
	}
	// loseAndReopen records generation 1 lost and opens generation 2 on the same incarnation, as
	// a reaper that stopped answering is replaced. The consumed right stays in generation 1.
	loseAndReopen := func(t *testing.T, h *held) {
		t.Helper()
		lose(t, h)
		reapGeneration(t, l, h.sid, h.holder, h.epoch, 2, 78)
	}
	// retire records the holder's session cgroup retired for the pending stop.
	retire := func(t *testing.T, h *held) {
		t.Helper()
		evidence(t, h, event.KindCgroupRetired, event.CgroupRetired{Incarnation: who(h),
			CgroupID: h.right.CgroupID, RequestSeq: h.request})
	}
	// refused checks the sessionlog error and the words the SQL raised.
	refused := func(t *testing.T, err, want error, words string) {
		t.Helper()
		if !errors.Is(err, want) || !strings.Contains(err.Error(), words) {
			t.Errorf("the log answered %v; want %v raised as %q", err, want, words)
		}
	}
	// recorded checks that the log wrote the report, so the right is all that shows what it did.
	recorded := func(t *testing.T, seq int64, err error) {
		t.Helper()
		if err != nil || seq <= 0 {
			t.Errorf("the log answered %d, %v; want the report written", seq, err)
		}
	}
	// stillOwed reads the row, the stop status and the stop after the wrong report or close.
	stillOwed := func(t *testing.T, h *held) {
		t.Helper()
		if state, reason := ticketState(t, l, h.right.AttemptID); state != "consumed" {
			t.Errorf("the right is %s/%s; want it still consumed", state, reason)
		}
		if !owes(t, l, h.sid, h.holder.Incarnation) {
			t.Errorf("incarnation %s owes no evidence; want it to owe for its consumed right", h.holder.Incarnation)
		}
		if err := completeStop(t, l, h.sid, h.epoch, h.request, "stop-"+h.name); !errors.Is(err, ErrStopNotDone) {
			t.Errorf("the stop: %v; want ErrStopNotDone while the right is consumed", err)
		}
	}
	closedAs := func(t *testing.T, attempt uuid.UUID, want string) {
		t.Helper()
		if state, reason := ticketState(t, l, attempt); state != "closed" || reason != want {
			t.Fatalf("the right is %s/%s; want closed/%s", state, reason, want)
		}
	}
	// ticketSeq is the log sequence the right was reserved at.
	ticketSeq := func(t *testing.T, attempt uuid.UUID) int64 {
		t.Helper()
		var seq int64
		if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Read(`select seq from public.launch_tickets where attempt_id = $1`,
				attempt)).Scan(&seq)
		}); err != nil {
			t.Fatal(err)
		}
		return seq
	}
	// coverThrough sets, as the log's owner, the sequence a drain challenge covers.
	coverThrough := func(t *testing.T, drain uuid.UUID, seq int64) {
		t.Helper()
		if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, pg.Write(`update public.stop_drains set covers_seq = $2 where drain_id = $1`,
				drain, seq))
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("its_own_drain_answer", func(t *testing.T) {
		h := consumed(t, "own-answer")
		stop(t, h)
		drain := challenge(t, h, h.holder, 1, 0)
		// The boundary the discharge reads: the right is the generation's last, so the challenge
		// covers exactly its sequence, and equality discharges it.
		if at := ticketSeq(t, h.right.AttemptID); drain.CoversSeq != at {
			t.Fatalf("the challenge covers through %d; want the right's own sequence %d", drain.CoversSeq, at)
		}
		seq, err := report(t, h, h.holder, answer(h, drain))
		if err != nil || seq <= 0 {
			t.Fatalf("the right's own report: %d, %v", seq, err)
		}
		closedAs(t, h.right.AttemptID, "discharged")
		if at := closedAt(t, l, h.right.AttemptID); at != seq {
			t.Fatalf("the right closed at %d; want the report's row %d", at, seq)
		}
		if owes(t, l, h.sid, h.holder.Incarnation) {
			t.Fatal("the incarnation still owes evidence after its right was discharged")
		}
		if err := completeStop(t, l, h.sid, h.epoch, h.request, "stop-"+h.name); err != nil {
			t.Fatalf("the stop after the discharge: %v", err)
		}
	})

	// (a) The credential is not the right's incarnation's own.
	t.Run("another_executor_id", func(t *testing.T) {
		h := consumed(t, "stranger-report")
		stop(t, h)
		drain := challenge(t, h, h.holder, 1, 0)
		reg := testRegistration(Executor{ID: h.name + "-stranger", URL: "http://127.0.0.1:1", Token: "test"})
		if _, err := l.RegisterExecutor(ctx, reg); err != nil {
			t.Fatal(err)
		}
		stranger := ExecutorCredential{ExecutorID: reg.ID, Incarnation: reg.Incarnation, Token: reg.Token}
		// The stranger names itself, so the Go wrapper passes the body to the log, and claims the
		// holder's incarnation and drain.
		body := answer(h, drain)
		body.ExecutorID = stranger.ExecutorID
		_, err := report(t, h, stranger, body)
		refused(t, err, ErrFenced, notCurrent)
		stillOwed(t, h)
	})
	t.Run("a_relayed_report_from_another_incarnation", func(t *testing.T) {
		h := consumed(t, "relayed-report")
		restart := registerOn(t, l, h.holder.ExecutorID, "host:test:b1")
		stop(t, h)
		seq, err := report(t, h, restart, answer(h, challenge(t, h, restart, 1, 0)))
		recorded(t, seq, err)
		stillOwed(t, h)
	})
	t.Run("a_stale_token", func(t *testing.T) {
		h := consumed(t, "stale-token")
		stop(t, h)
		drain := challenge(t, h, h.holder, 1, 0)
		stale := h.holder
		stale.Token = "test-replaced"
		_, err := report(t, h, stale, answer(h, drain))
		refused(t, err, ErrFenced, notCurrent)
		stillOwed(t, h)
	})
	t.Run("a_superseded_incarnation", func(t *testing.T) {
		h := consumed(t, "superseded")
		stop(t, h)
		drain := challenge(t, h, h.holder, 1, 0)
		registerOn(t, l, h.holder.ExecutorID, "host:test:b1")
		_, err := report(t, h, h.holder, answer(h, drain))
		refused(t, err, ErrFenced, notCurrent)
		stillOwed(t, h)
	})

	// (b) The generation is not the right's, or the log holds it lost.
	t.Run("a_report_for_a_later_generation", func(t *testing.T) {
		h := consumed(t, "later-generation")
		loseAndReopen(t, h)
		stop(t, h)
		seq, err := report(t, h, h.holder, answer(h, challenge(t, h, h.holder, 2, 0)))
		recorded(t, seq, err)
		stillOwed(t, h)
	})
	t.Run("a_report_for_a_lost_generation", func(t *testing.T) {
		h := consumed(t, "lost-generation")
		lose(t, h)
		stop(t, h)
		_, err := report(t, h, h.holder, answer(h, challenge(t, h, h.holder, 1, 0)))
		refused(t, err, ErrStaleReport, "stale_report: generation 1 cutoff 0, this generation started 0")
		stillOwed(t, h)
	})

	// (c) The answer matches no challenge the log issued. Each setup lets the other checks of the
	// report pass, so the challenge is what refuses it.
	t.Run("a_wrong_drain_id", func(t *testing.T) {
		h := consumed(t, "wrong-drain")
		stop(t, h)
		body := answer(h, challenge(t, h, h.holder, 1, 0))
		stray := uuid.New()
		body.DrainID = &stray
		_, err := report(t, h, h.holder, body)
		refused(t, err, ErrStaleReport, noChallenge)
		stillOwed(t, h)
	})
	t.Run("a_wrong_request_seq", func(t *testing.T) {
		h := consumed(t, "wrong-request")
		stop(t, h)
		body := answer(h, challenge(t, h, h.holder, 1, 0))
		body.RequestSeq++
		_, err := report(t, h, h.holder, body)
		refused(t, err, ErrStaleReport, noChallenge)
		stillOwed(t, h)
	})
	t.Run("a_wrong_incarnation", func(t *testing.T) {
		h := consumed(t, "wrong-incarnation")
		// The restart opens its own generation 1, so the log holds a reaper of its own for the
		// report to name; the report then names the restart but echoes the holder's challenge.
		restart := registerOn(t, l, h.holder.ExecutorID, "host:test:b1")
		reapGeneration(t, l, h.sid, restart, h.epoch, 1, 78)
		stop(t, h)
		body := answer(h, challenge(t, h, restart, 1, 0))
		body.Incarnation.Incarnation = restart.Incarnation
		_, err := report(t, h, restart, body)
		refused(t, err, ErrStaleReport, noChallenge)
		stillOwed(t, h)
	})
	t.Run("a_wrong_generation", func(t *testing.T) {
		h := consumed(t, "wrong-generation")
		// The log records generation 2 as the incarnation's current one, so a report naming it
		// passes the reaper rules; it echoes the challenge of generation 1.
		loseAndReopen(t, h)
		stop(t, h)
		body := answer(h, challenge(t, h, h.holder, 1, 0))
		body.Generation = 2
		_, err := report(t, h, h.holder, body)
		refused(t, err, ErrStaleReport, noChallenge)
		stillOwed(t, h)
	})
	t.Run("a_wrong_scope", func(t *testing.T) {
		h := consumed(t, "wrong-scope")
		stop(t, h)
		// The cgroup is retired for this stop, so a session_cgroup report of it passes the reaper
		// rules; it echoes the generation's challenge.
		retire(t, h)
		body := answer(h, challenge(t, h, h.holder, 1, 0))
		body.Scope, body.CgroupID = "session_cgroup", h.right.CgroupID
		_, err := report(t, h, h.holder, body)
		refused(t, err, ErrStaleReport, noChallenge)
		stillOwed(t, h)
	})
	t.Run("a_wrong_cutoff", func(t *testing.T) {
		h := consumed(t, "wrong-cutoff")
		stop(t, h)
		body := answer(h, challenge(t, h, h.holder, 1, 0))
		body.Cutoff++
		_, err := report(t, h, h.holder, body)
		refused(t, err, ErrStaleReport, noChallenge)
		stillOwed(t, h)
	})
	// A session_cgroup report answers its own group challenge and is written, but the instance it
	// read empty does not hold the reaper, so it discharges no right.
	t.Run("a_group_answer_to_its_own_group_challenge", func(t *testing.T) {
		h := consumed(t, "group-answer")
		stop(t, h)
		retire(t, h)
		seq, err := report(t, h, h.holder, answer(h, challenge(t, h, h.holder, 1, h.right.CgroupID)))
		recorded(t, seq, err)
		stillOwed(t, h)
	})

	// The challenge did not cover the right: its sequence is past the one the drain covers. The
	// log never issues such a challenge today, because no right is reserved while the stop is
	// pending, so the drain row is lowered here as the owner to one below the right. The report
	// still goes through the executor's login, answers its challenge exactly and is written.
	t.Run("a_challenge_that_did_not_cover_the_right", func(t *testing.T) {
		h := consumed(t, "uncovered")
		stop(t, h)
		drain := challenge(t, h, h.holder, 1, 0)
		coverThrough(t, drain.DrainID, ticketSeq(t, h.right.AttemptID)-1)
		seq, err := report(t, h, h.holder, answer(h, drain))
		recorded(t, seq, err)
		stillOwed(t, h)
	})
	// The right's instance is retired for the stop. From then on the group evidence of that
	// retirement answers for the instance, so the generation's own answer, which still matches its
	// challenge, is refused and discharges nothing.
	t.Run("its_own_answer_for_a_retired_instance", func(t *testing.T) {
		h := consumed(t, "retired-instance")
		stop(t, h)
		retire(t, h)
		_, err := report(t, h, h.holder, answer(h, challenge(t, h, h.holder, 1, 0)))
		refused(t, err, ErrCgroupRetired, "cgroup_retired: generation 1 ran in cgroup 77, which is retired")
		stillOwed(t, h)
	})
	// Control: another executor on the same host retires an instance it also numbers 77. That is
	// its own instance, not the right's, so the right's own answer still discharges it.
	t.Run("its_own_answer_beside_another_executors_retired_instance", func(t *testing.T) {
		h := consumed(t, "retired-elsewhere")
		other := registerOn(t, l, h.name+"-other", "host:test:b1")
		reapGeneration(t, l, h.sid, other, h.epoch, 1, 77)
		stop(t, h)
		if _, err := l.AppendEvidence(ctx, h.sid, other, mustEvent(t, event.KindCgroupRetired, event.AuthorExecutor,
			event.CgroupRetired{Incarnation: event.Incarnation{ExecutorID: other.ExecutorID, Incarnation: other.Incarnation},
				CgroupID: 77, RequestSeq: h.request})); err != nil {
			t.Fatalf("the other executor's retirement: %v", err)
		}
		seq, err := report(t, h, h.holder, answer(h, challenge(t, h, h.holder, 1, 0)))
		if err != nil || seq <= 0 {
			t.Fatalf("the right's own report beside the other retirement: %d, %v", seq, err)
		}
		closedAs(t, h.right.AttemptID, "discharged")
	})
	// Control: a fence of the right's incarnation after the retirement still discharges it.
	t.Run("a_fence_after_the_retirement", func(t *testing.T) {
		h := consumed(t, "retired-fence")
		stop(t, h)
		retire(t, h)
		reboot := registerOn(t, l, h.holder.ExecutorID, "host:test:b2")
		if _, fenced, err := l.FenceExecutor(ctx, Fence{ExecutorID: h.holder.ExecutorID, Incarnation: h.holder.Incarnation,
			HostRef: "host:test:b1", Method: "host_rebooted", Proof: reboot.Token}); err != nil || !slices.Contains(fenced, h.sid) {
			t.Fatalf("the fence after the retirement: %v, %v; want it to name the session", fenced, err)
		}
		closedAs(t, h.right.AttemptID, "discharged")
	})

	// (d) An exec_failed close whose leaf the log cannot take as the clone's own empty call leaf.
	t.Run("exec_failed_on_another_leaf", func(t *testing.T) {
		// Control for the close: a leaf that is not the right's cgroup closes it.
		h := consumed(t, "leaf-control")
		stop(t, h)
		if err := executor.ExecFailedLaunchTicket(ctx, h.sid, h.holder, h.right.AttemptID, h.right.LauncherID,
			failedExec, 99001); err != nil {
			t.Fatalf("an exec_failed close on another leaf: %v", err)
		}
		closedAs(t, h.right.AttemptID, "exec_failed")
	})
	t.Run("exec_failed_on_the_rights_own_cgroup", func(t *testing.T) {
		h := consumed(t, "leaf-own-cgroup")
		stop(t, h)
		if err := executor.ExecFailedLaunchTicket(ctx, h.sid, h.holder, h.right.AttemptID, h.right.LauncherID,
			failedExec, h.right.CgroupID); !errors.Is(err, ErrNoTicket) {
			t.Errorf("an exec_failed close on the right's own cgroup: %v; want ErrNoTicket", err)
		}
		stillOwed(t, h)
	})
	t.Run("exec_failed_naming_no_leaf", func(t *testing.T) {
		h := consumed(t, "leaf-none")
		stop(t, h)
		err := executor.ExecFailedLaunchTicket(ctx, h.sid, h.holder, h.right.AttemptID, h.right.LauncherID, failedExec, 0)
		refused(t, err, ErrWriter, "only a failed exec closes on a call leaf, and it names no child")
		stillOwed(t, h)
	})
	t.Run("exec_failed_on_a_right_never_consumed", func(t *testing.T) {
		// A reserved right would be revoked by a stop, so this one is closed with no stop pending.
		sid, start := registeredToolWorkspace(t, l, "leaf-reserved")
		holder := reporterOf(t, start)
		epoch := acquire(t, l, sid, "driver")
		planCall(t, l, sid, epoch, 1, "call-1")
		right := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "call-1",
			Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
		if _, err := l.ReserveToolAttempt(ctx, sid, holder, epoch, right); err != nil {
			t.Fatalf("reserve call-1: %v", err)
		}
		if err := executor.ExecFailedLaunchTicket(ctx, sid, holder, right.AttemptID, right.LauncherID,
			failedExec, 99001); !errors.Is(err, ErrNoTicket) {
			t.Errorf("an exec_failed close of a right never consumed: %v; want ErrNoTicket", err)
		}
		if state, reason := ticketState(t, l, right.AttemptID); state != "reserved" {
			t.Errorf("the right is %s/%s; want it still reserved", state, reason)
		}
		if head, err := l.Head(ctx, sid); err != nil || !head.AwaitingEvidence {
			t.Errorf("the session awaits evidence: %v, %v; want it to owe for the open right", head.AwaitingEvidence, err)
		}
	})
	t.Run("adopted_exec_failed_on_another_leaf", func(t *testing.T) {
		// Control for the adoption: a restart on the same boot adopts the close on a leaf that is
		// not the right's cgroup, on the surviving reaper's tuple.
		h := consumed(t, "adopt-control")
		restart := registerOn(t, l, h.holder.ExecutorID, "host:test:b1")
		stop(t, h)
		if err := executor.AdoptExecFailedLaunchTicket(ctx, h.sid, restart, h.holder.Incarnation, h.right.AttemptID,
			h.right.LauncherID, failedExec, reaperForker(), 99001); err != nil {
			t.Fatalf("an adopted exec_failed close on another leaf: %v", err)
		}
		closedAs(t, h.right.AttemptID, "exec_failed")
	})
	t.Run("adopted_exec_failed_on_the_rights_own_cgroup", func(t *testing.T) {
		h := consumed(t, "adopt-own-cgroup")
		restart := registerOn(t, l, h.holder.ExecutorID, "host:test:b1")
		stop(t, h)
		if err := executor.AdoptExecFailedLaunchTicket(ctx, h.sid, restart, h.holder.Incarnation, h.right.AttemptID,
			h.right.LauncherID, failedExec, reaperForker(), h.right.CgroupID); !errors.Is(err, ErrNoTicket) {
			t.Errorf("an adopted exec_failed close on the right's own cgroup: %v; want ErrNoTicket", err)
		}
		stillOwed(t, h)
	})
	t.Run("adopted_exec_failed_naming_no_leaf", func(t *testing.T) {
		h := consumed(t, "adopt-leaf-none")
		restart := registerOn(t, l, h.holder.ExecutorID, "host:test:b1")
		stop(t, h)
		if err := executor.AdoptExecFailedLaunchTicket(ctx, h.sid, restart, h.holder.Incarnation, h.right.AttemptID,
			h.right.LauncherID, failedExec, reaperForker(), 0); !errors.Is(err, ErrNoTicket) {
			t.Errorf("an adopted exec_failed close naming no leaf: %v; want ErrNoTicket", err)
		}
		stillOwed(t, h)
	})
}
