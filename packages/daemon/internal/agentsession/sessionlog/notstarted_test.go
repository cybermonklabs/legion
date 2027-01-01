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
}
