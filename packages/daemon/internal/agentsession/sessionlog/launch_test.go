package sessionlog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func reporterOf(t *testing.T, start event.ToolStarted) ExecutorCredential {
	t.Helper()
	return ExecutorCredential{ExecutorID: start.ExecutorID, Incarnation: uuid.MustParse(start.ExecutorIncarnation), Token: "test"}
}

func testForker(pid int) Forker {
	return Forker{PID: pid, StartTicks: 4211, BootID: "boot-1", PIDNamespace: 4026531836, CgroupNamespace: 4026531835}
}

// reapGeneration opens a generation on the reporter's incarnation, which is the only launch that
// may: a call or a helper must name the generation its reaper recorded.
func reapGeneration(t *testing.T, l *PG, sid uuid.UUID, reporter ExecutorCredential, epoch, generation int64, cgroup uint64) LaunchRequest {
	t.Helper()
	req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "reaper", Generation: generation,
		CgroupID: cgroup, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(testwait.Context(t), sid, reporter, epoch, req); err != nil {
		t.Fatalf("open generation %d: %v", generation, err)
	}
	return req
}

func TestOnlyAReaperOpensTheNextGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, _ := registeredToolWorkspace(t, l, "generation-exec")
	// A second executor, whose generations this test owns from the first one.
	fresh := testRegistration(Executor{ID: "generation-exec-2", URL: "http://127.0.0.1:1", Token: "test"})
	if _, err := l.RegisterExecutor(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	reporter := ExecutorCredential{ExecutorID: fresh.ID, Incarnation: fresh.Incarnation, Token: fresh.Token}
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	second := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "reaper", Generation: 2,
		CgroupID: 78, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, second); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("a first reaper naming generation 2: %v, want ErrStaleGeneration", err)
	}
	first := reapGeneration(t, l, sid, reporter, epoch, 1, 78)
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, second); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("generation 2 while 1 is uncovered: %v, want ErrStaleGeneration", err)
	}
	if err := l.AbortLaunchTicket(ctx, sid, reporter, first.AttemptID, first.LauncherID, "never forked"); err != nil {
		t.Fatal(err)
	}
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-generation", Reason: "test"}), AppendOpts{})
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, second); !errors.Is(err, ErrStopping) {
		t.Fatalf("a reaper during a stop: %v, want ErrStopping", err)
	}
	drain, err := l.ConfirmDrained(ctx, sid, reporter, DrainRequest{
		RequestSeq: request, Incarnation: reporter.Incarnation, Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	report := mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		Generation:  1, Cutoff: 0, RequestSeq: request, DrainID: &drain.DrainID})
	if _, err := l.AppendEvidence(ctx, sid, reporter, report); err != nil {
		t.Fatalf("generation 1's report after the refusals: %v; it must stay admissible", err)
	}
}

func TestLaunchTicketIsReservedOnceAndConsumedOnce(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "ticket-exec")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch,
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
			Turn: 1, CallID: "call-1", Name: "bash", Placement: event.PlacementExecutor}))

	req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "call-1",
		Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
	ticket, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, req)
	if err != nil || ticket.AttemptID != req.AttemptID || ticket.Seq <= 0 {
		t.Fatalf("reserve: %+v, %v", ticket, err)
	}
	again, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, req)
	if err != nil || again != ticket {
		t.Fatalf("a repeat of the same attempt: %+v, %v; want %+v", again, err, ticket)
	}
	changed := req
	changed.Generation = 2
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, changed); !errors.Is(err, ErrLaunchConflict) {
		t.Fatalf("the same attempt with another generation: %v, want ErrLaunchConflict", err)
	}
	head, err := l.Head(ctx, sid)
	if err != nil || !head.AwaitingEvidence {
		t.Fatalf("a reservation with no start left awaiting %v, %v; want the session to owe evidence", head.AwaitingEvidence, err)
	}

	// The process that took the right to create the reaper is not the reaper: the executor's own
	// recorded tuple, every field as the log stored it at that consume, takes no inside right,
	// and neither does an unrelated one. Only the reaper the handoff named is granted.
	for _, tc := range []struct {
		name   string
		forker Forker
	}{
		{"the recorded consumer of the reaper's own right", executorForker()},
		{"an unrelated process", testForker(4242)},
	} {
		if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, req.AttemptID, req.LauncherID, tc.forker); err != nil || granted {
			t.Fatalf("%s took the reaper's right: %v, %v", tc.name, granted, err)
		}
	}
	granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, req.AttemptID, req.LauncherID, reaperForker())
	if err != nil || !granted {
		t.Fatalf("consume: %v, %v; want the one grant", granted, err)
	}
	for _, tc := range []struct {
		name     string
		launcher uuid.UUID
	}{{"a lost acknowledgement", req.LauncherID}, {"another launcher", uuid.New()}} {
		if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, req.AttemptID, tc.launcher, reaperForker()); err != nil || granted {
			t.Fatalf("%s got a second fork right: %v, %v", tc.name, granted, err)
		}
	}
}

// A call's right is reserved only for the session's workspace directory, since the fenced door
// takes a not_started only for that directory. A reservation that names another directory, or
// none, is refused with ErrWorkspaceChanged and reserves nothing, so no attempt of the call can
// start there. Control: the same reservation with the session's directory is granted.
func TestACallReservationForAnotherDirectoryReservesNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "wrong-dir-exec")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	planCall(t, l, sid, epoch, 1, "call-1")

	req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "call-1",
		Generation: 1, CgroupID: 77, LauncherID: uuid.New()}
	for _, dir := range []string{start.WorkspaceDir + "-elsewhere", ""} {
		req.WorkspaceDir = dir
		_, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, req)
		if !errors.Is(err, ErrWorkspaceChanged) || !strings.Contains(err.Error(), "workspace changed") {
			t.Fatalf("a reservation for directory %q: %v; want ErrWorkspaceChanged saying the workspace changed", dir, err)
		}
		if rights := l.LaunchTicketsForTest(t, ctx, sid, "call-1"); len(rights) != 0 {
			t.Fatalf("the refused reservation for %q left the rights %v; want none", dir, rights)
		}
	}
	req.WorkspaceDir = start.WorkspaceDir
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, req); err != nil {
		t.Fatalf("the reservation for the session's workspace: %v", err)
	}
	if rights := l.LaunchTicketsForTest(t, ctx, sid, "call-1"); !slices.Equal(rights, []string{"reserved"}) {
		t.Fatalf("the granted reservation left the rights %v; want one reserved", rights)
	}
}

func TestStopRevokesAnUnconsumedTicket(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "revoke-exec")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch,
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
			Turn: 1, CallID: "call-1", Name: "bash", Placement: event.PlacementExecutor}))
	req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "call-1",
		Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, req); err != nil {
		t.Fatal(err)
	}
	mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-revoke", Reason: "test"}), AppendOpts{})

	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, req.AttemptID, req.LauncherID, testForker(4242)); err != nil || granted {
		t.Fatalf("a revoked right was granted: %v, %v", granted, err)
	}
	later := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "call-1",
		Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, later); !errors.Is(err, ErrStopping) {
		t.Fatalf("a reservation during a stop: %v, want ErrStopping", err)
	}
}

func TestDrainWaitsForEveryOutsideRight(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "drain-exec")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	// A call whose plan places it outside the executor is forked by no reaper of this generation,
	// so the drain must wait for it. A helper is inside the instance and is covered by the
	// reaper's own evidence (TestAHelperIsAnInsideRightOfItsGeneration).
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolPlanned, event.AuthorDriver,
		event.ToolPlanned{Turn: 1, CallID: "call-out", Name: "bash", Placement: event.PlacementDriver}))
	helper := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "call-out",
		Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, helper); err != nil {
		t.Fatal(err)
	}
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, helper.AttemptID, helper.LauncherID, testForker(5150)); err != nil || !granted {
		t.Fatalf("consume the outside right: %v, %v", granted, err)
	}
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-drain", Reason: "test"}), AppendOpts{})
	drain := DrainRequest{RequestSeq: request, Incarnation: reporter.Incarnation, Generation: 1}

	if _, err := l.ConfirmDrained(ctx, sid, reporter, drain); !errors.Is(err, ErrNotDrained) {
		t.Fatalf("a drain while an outside right can fork: %v, want ErrNotDrained", err)
	}
	if err := l.HandoffLaunchTicket(ctx, sid, reporter, helper.AttemptID, helper.LauncherID, "child-1", testForker(5151)); err != nil {
		t.Fatalf("handoff: %v", err)
	}
	first, err := l.ConfirmDrained(ctx, sid, reporter, drain)
	// This generation started no tool, so its challenge carries cutoff 0 (spec v120).
	if err != nil || first.DrainID == uuid.Nil || first.Cutoff != 0 || first.CoversSeq <= 0 {
		t.Fatalf("drain: %+v, %v", first, err)
	}
	second, err := l.ConfirmDrained(ctx, sid, reporter, drain)
	if err != nil || second != first {
		t.Fatalf("a repeated drain: %+v, %v; want the same challenge %+v", second, err, first)
	}
	if first.Incarnation != reporter.Incarnation || first.Generation != 1 || first.RequestSeq != request {
		t.Fatalf("the challenge is bound to %+v; want incarnation %s, generation 1, request %d",
			first, reporter.Incarnation, request)
	}
}

func TestGroupDrainWaitsForPriorIncarnation(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	register := func() ExecutorCredential {
		reg := testRegistration(Executor{ID: "shared-instance", URL: "http://127.0.0.1:1", Token: "test"})
		if _, err := l.RegisterExecutor(ctx, reg); err != nil {
			t.Fatal(err)
		}
		return ExecutorCredential{ExecutorID: reg.ID, Incarnation: reg.Incarnation, Token: reg.Token}
	}
	prior := register()
	ticket := reapGeneration(t, l, sid, prior, epoch, 1, 0)
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, prior, ticket.AttemptID, ticket.LauncherID, executorForker()); err != nil || !granted {
		t.Fatalf("consume prior fork right: %v, %v", granted, err)
	}
	bind := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "helper", Generation: 1, CgroupID: 77, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, prior, epoch, bind); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ReserveToolAttempt(ctx, sid, prior, epoch, ticket); err != nil {
		t.Fatalf("retry after group binding: %v", err)
	}
	current := register()
	reapGeneration(t, l, sid, current, epoch, 1, 77)
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-shared-instance", Reason: "test"}), AppendOpts{})
	if _, err := l.AppendEvidence(ctx, sid, current, mustEvent(t, event.KindCgroupRetired, event.AuthorExecutor, event.CgroupRetired{Incarnation: event.Incarnation{ExecutorID: current.ExecutorID, Incarnation: current.Incarnation}, CgroupID: 77, RequestSeq: request})); err != nil {
		t.Fatal(err)
	}
	drain := DrainRequest{RequestSeq: request, Incarnation: current.Incarnation, Generation: 1, CgroupID: 77}
	if _, err := l.ConfirmDrained(ctx, sid, current, drain); !errors.Is(err, ErrNotDrained) {
		t.Fatalf("group drain with prior fork right: %v, want ErrNotDrained", err)
	}
}

func TestAnUnchallengedReportIsRefusedAndSettlementIsTheAggregate(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "settle-exec")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	start.CallID, start.Generation, start.CgroupID = "call-1", 1, 77
	mustWrite(t, l, sid, epoch,
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
			Turn: 1, CallID: "call-1", Name: "bash", Placement: event.PlacementExecutor}))
	req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "call-1",
		Generation: 1, CgroupID: 77, LauncherID: uuid.New(), WorkspaceDir: start.WorkspaceDir}
	ticket, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, req)
	if err != nil {
		t.Fatal(err)
	}
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, req.AttemptID, req.LauncherID, reaperForker()); err != nil || !granted {
		t.Fatalf("consume: %v, %v", granted, err)
	}
	started := mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start)
	startSeq := mustWrite(t, l, sid, epoch, started)[0]
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-settle", Reason: "test"}), AppendOpts{})
	if err := l.HandoffLaunchTicket(ctx, sid, reporter, req.AttemptID, req.LauncherID, "call-1", testForker(6101)); err != nil {
		t.Fatal(err)
	}
	drain, err := l.ConfirmDrained(ctx, sid, reporter, DrainRequest{
		RequestSeq: request, Incarnation: reporter.Incarnation, Generation: 1})
	if err != nil {
		t.Fatal(err)
	}

	unchallenged := mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		Generation:  1, Cutoff: startSeq})
	if _, err := l.AppendEvidence(ctx, sid, reporter, unchallenged); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("a new report with no challenge: %v, want ErrStaleReport", err)
	}
	challenged := mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		Generation:  1, Cutoff: startSeq, RequestSeq: request, DrainID: &drain.DrainID})
	if _, err := l.AppendEvidence(ctx, sid, reporter, challenged); err != nil {
		t.Fatalf("the challenged report: %v", err)
	}
	settled := lastSettlement(t, l, sid)
	if settled.CoveredThrough < ticket.Seq || settled.Basis != event.BasisGenerations ||
		settled.Incarnation.Incarnation != reporter.Incarnation {
		t.Fatalf("evidence_settled = %+v; want the aggregate covering the reservation at %d", settled, ticket.Seq)
	}
	head, err := l.Head(ctx, sid)
	if err != nil || head.AwaitingEvidence {
		t.Fatalf("the settled session still awaits evidence: %v, %v", head.AwaitingEvidence, err)
	}
}

func lastSettlement(t *testing.T, l *PG, sid uuid.UUID) event.EvidenceSettled {
	t.Helper()
	ctx := testwait.Context(t)
	head, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	evs, err := l.Range(ctx, sid, 1, head.HeadSeq)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind != event.KindEvidenceSettled {
			continue
		}
		body, err := event.Decode[event.EvidenceSettled](evs[i].Body)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	t.Fatalf("the session holds no evidence_settled in %d events", len(evs))
	return event.EvidenceSettled{}
}

// A stop's sequence authorizes a revocation only while that stop is pending: a completed
// request reaches no right taken after it.
func TestAPastStopRevokesNoLaterRight(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	reg := testRegistration(Executor{ID: "stale-revoke-exec", URL: "http://127.0.0.1:1", Token: "test"})
	if _, err := l.RegisterExecutor(ctx, reg); err != nil {
		t.Fatal(err)
	}
	reporter := ExecutorCredential{ExecutorID: reg.ID, Incarnation: reg.Incarnation, Token: reg.Token}
	epoch := acquire(t, l, sid, "driver")
	// A reaper right that was never taken owes nothing, so the stop below can complete.
	reaper := reapGeneration(t, l, sid, reporter, epoch, 1, 1)
	if err := l.AbortLaunchTicket(ctx, sid, reporter, reaper.AttemptID, reaper.LauncherID, "never forked"); err != nil {
		t.Fatal(err)
	}
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-1", Reason: "test"}), AppendOpts{})
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-1"}))

	later := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "helper", Generation: 1,
		CgroupID: 1, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, later); err != nil {
		t.Fatalf("a right taken after the stop completed: %v", err)
	}
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`select public.agentsession_revoke_launch_tickets($1, $2)`, sid, request))
		return err
	})
	var db *pgconn.PgError
	if !errors.As(err, &db) || db.Code != "P1020" {
		t.Fatalf("a completed stop revoked a later right: %v; want P1020", err)
	}
	var open int
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select count(*) from public.launch_tickets
			where session_id = $1 and state = 'reserved'`, sid)).Scan(&open)
	}); err != nil || open != 1 {
		t.Fatalf("after the refusal %d rights are open, %v; want the one still owed", open, err)
	}
}

// Loss and retirement move an obligation; they never end it. While a handed-off right has no
// authenticated empty for its own generation, the log settles nothing, the stop cannot complete
// and the workspace stays claimed.
func TestLossAndRetirementDischargeNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, fixtureStart := registeredToolWorkspace(t, l, "loss-exec")
	reg := testRegistration(Executor{ID: "loss-exec-2", URL: "http://127.0.0.1:1", Token: "test"})
	if _, err := l.RegisterExecutor(ctx, reg); err != nil {
		t.Fatal(err)
	}
	reporter := ExecutorCredential{ExecutorID: reg.ID, Incarnation: reg.Incarnation, Token: reg.Token}
	epoch := acquire(t, l, sid, "driver")
	reaper := reapGeneration(t, l, sid, reporter, epoch, 1, 7)
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, reaper.AttemptID, reaper.LauncherID,
		executorForker()); err != nil || !granted {
		t.Fatalf("the executor took its reaper's right: %v, %v", granted, err)
	}
	if err := l.HandoffLaunchTicket(ctx, sid, reporter, reaper.AttemptID, reaper.LauncherID,
		"reaper", reaperForker()); err != nil {
		t.Fatal(err)
	}
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-loss", Reason: "test", ReleaseWorkspace: true}), AppendOpts{})
	lost := mustEvent(t, event.KindProcessesLost, event.AuthorExecutor, event.ProcessesLost{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		Generation:  1, Reason: "restart"})
	if _, err := l.AppendEvidence(ctx, sid, reporter, lost); err != nil {
		t.Fatalf("a loss report: %v", err)
	}
	retired := mustEvent(t, event.KindCgroupRetired, event.AuthorExecutor, event.CgroupRetired{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		CgroupID:    7, RequestSeq: request})
	if _, err := l.AppendEvidence(ctx, sid, reporter, retired); err != nil {
		t.Fatalf("a retirement: %v", err)
	}
	if seen := settlements(t, l, sid); seen != 0 {
		t.Fatalf("loss and retirement alone wrote %d settlements; want none", seen)
	}
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-loss"})); !errors.Is(err, ErrStopNotDone) {
		t.Fatalf("the stop completed over a loss: %v, want ErrStopNotDone", err)
	}
	head, err := l.Head(ctx, sid)
	if err != nil || head.Spec.Workspace == nil {
		t.Fatalf("the workspace after a loss is %+v, %v; want it still claimed", head.Spec.Workspace, err)
	}

	// A revoked reservation of the same instance: its sequence is covered, and it owes nothing.
	revoked := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "helper", Generation: 1,
		CgroupID: 7, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, revoked); !errors.Is(err, ErrStopping) {
		t.Fatalf("a right taken during the stop: %v, want ErrStopping", err)
	}
	drain, err := l.ConfirmDrained(ctx, sid, reporter, DrainRequest{RequestSeq: request,
		Incarnation: reporter.Incarnation, Generation: 1, CgroupID: 7})
	if err != nil {
		t.Fatalf("the drain of the retired instance: %v", err)
	}
	group := mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		Generation:  1, Scope: "session_cgroup", CgroupID: 7, RequestSeq: request,
		Cutoff: drain.Cutoff, DrainID: &drain.DrainID})
	first, err := l.AppendEvidence(ctx, sid, reporter, group)
	if err != nil {
		t.Fatalf("the group report after the loss: %v", err)
	}
	again, err := l.AppendEvidence(ctx, sid, reporter, group)
	if err != nil || (again != first && again != 0) {
		t.Fatalf("a repeat of the group report: %d, %v; want its first sequence %d or nothing written", again, err, first)
	}
	// A different observation under the same challenge is never a new one.
	conflicting := mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		Generation:  1, Scope: "session_cgroup", CgroupID: 7, RequestSeq: request, Cutoff: 1,
		DrainID: &drain.DrainID})
	if _, err := l.AppendEvidence(ctx, sid, reporter, conflicting); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("a different observation under the same drain: %v, want ErrStaleReport", err)
	}
	if seen := settlements(t, l, sid); seen != 1 {
		t.Fatalf("the group report and its retry wrote %d settlements; want exactly one", seen)
	}
	settled := lastSettlement(t, l, sid)
	if settled.Basis != event.BasisSessionCgroup || settled.CoveredThrough < drain.CoversSeq {
		t.Fatalf("the aggregate is %+v; want a session_cgroup basis covering every reservation", settled)
	}
	// The fixture's own instance still owes its evidence, so the stop waits for it.
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-loss"})); !errors.Is(err, ErrStopNotDone) {
		t.Fatalf("the stop completed while another instance owed evidence: %v", err)
	}
	other := reporterOf(t, fixtureStart)
	otherDrain, err := l.ConfirmDrained(ctx, sid, other, DrainRequest{RequestSeq: request,
		Incarnation: other.Incarnation, Generation: 1})
	if err != nil {
		t.Fatalf("the drain of the fixture's instance: %v", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, other, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor,
		event.ProcessesEnded{Incarnation: event.Incarnation{ExecutorID: other.ExecutorID, Incarnation: other.Incarnation},
			Generation: 1, RequestSeq: request, DrainID: &otherDrain.DrainID})); err != nil {
		t.Fatalf("the fixture instance's report: %v", err)
	}
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-loss"})); err != nil {
		t.Fatalf("the stop after the group report: %v", err)
	}
	omitted := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "helper", Generation: 1, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, omitted); !errors.Is(err, ErrCgroupRetired) {
		t.Fatalf("helper omitted the retired group: %v, want ErrCgroupRetired", err)
	}
	after, err := l.Head(ctx, sid)
	if err != nil || after.Spec.Workspace != nil {
		t.Fatalf("the workspace after the completion is %+v, %v; want it released", after.Spec.Workspace, err)
	}
	replacement := testRegistration(reg.Executor)
	replacement.HostRef = "host:test:b2"
	if _, err := l.RegisterExecutor(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	fresh := ExecutorCredential{ExecutorID: replacement.ID, Incarnation: replacement.Incarnation, Token: replacement.Token}
	reapGeneration(t, l, sid, fresh, epoch, 1, 7)
}

// Two instances of one session drain at the same time, and each challenge belongs to the instance
// and scope it names: a report that replays another instance's drain id, or answers its own
// challenge for a different cgroup, is refused before anything is recorded. The answers may arrive
// in either order, and the stop completes once both have arrived.
func TestOverlappingChallengesAnswerOneInstanceEach(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, fixtureStart := registeredToolWorkspace(t, l, "overlap-exec")
	reg := testRegistration(Executor{ID: "overlap-exec-2", URL: "http://127.0.0.1:1", Token: "test"})
	if _, err := l.RegisterExecutor(ctx, reg); err != nil {
		t.Fatal(err)
	}
	second := ExecutorCredential{ExecutorID: reg.ID, Incarnation: reg.Incarnation, Token: reg.Token}
	epoch := acquire(t, l, sid, "driver")
	reaper := reapGeneration(t, l, sid, second, epoch, 1, 9)
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, second, reaper.AttemptID, reaper.LauncherID,
		executorForker()); err != nil || !granted {
		t.Fatalf("the second instance took its reaper's right: %v, %v", granted, err)
	}
	if err := l.HandoffLaunchTicket(ctx, sid, second, reaper.AttemptID, reaper.LauncherID,
		"reaper", reaperForker()); err != nil {
		t.Fatal(err)
	}
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-overlap", Reason: "test"}), AppendOpts{})

	// The second instance retires the cgroup it drains; the first drains its whole generation.
	if _, err := l.AppendEvidence(ctx, sid, second, mustEvent(t, event.KindCgroupRetired, event.AuthorExecutor,
		event.CgroupRetired{Incarnation: event.Incarnation{ExecutorID: second.ExecutorID, Incarnation: second.Incarnation},
			CgroupID: 9, RequestSeq: request})); err != nil {
		t.Fatalf("the second instance retired its cgroup: %v", err)
	}
	first := reporterOf(t, fixtureStart)
	firstDrain, err := l.ConfirmDrained(ctx, sid, first, DrainRequest{RequestSeq: request,
		Incarnation: first.Incarnation, Generation: 1})
	if err != nil {
		t.Fatalf("the first instance's drain: %v", err)
	}
	secondDrain, err := l.ConfirmDrained(ctx, sid, second, DrainRequest{RequestSeq: request,
		Incarnation: second.Incarnation, Generation: 1, CgroupID: 9})
	if err != nil {
		t.Fatalf("the second instance's drain: %v", err)
	}
	if firstDrain.DrainID == secondDrain.DrainID {
		t.Fatalf("both instances drained under one challenge %s", firstDrain.DrainID)
	}
	ended := func(who ExecutorCredential, cgroup uint64, challenge Drain) event.Event {
		body := event.ProcessesEnded{
			Incarnation: event.Incarnation{ExecutorID: who.ExecutorID, Incarnation: who.Incarnation},
			Generation:  1, RequestSeq: request, Cutoff: challenge.Cutoff, DrainID: &challenge.DrainID}
		if cgroup != 0 {
			body.Scope, body.CgroupID = "session_cgroup", cgroup
		}
		return mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, body)
	}
	// The second instance replays the first instance's challenge under its own identity.
	if _, err := l.AppendEvidence(ctx, sid, second, ended(second, 9, firstDrain)); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("one instance answered another's challenge: %v, want ErrStaleReport", err)
	}
	// Its own challenge, reported for a cgroup that challenge does not name.
	if _, err := l.AppendEvidence(ctx, sid, second, ended(second, 11, secondDrain)); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("an instance answered its challenge out of scope: %v, want ErrStaleReport", err)
	}
	if seen := settlements(t, l, sid); seen != 0 {
		t.Fatalf("the refused reports wrote %d settlements; want none", seen)
	}
	// The answers arrive in the opposite order to the challenges, and each lands once.
	if _, err := l.AppendEvidence(ctx, sid, second, ended(second, 9, secondDrain)); err != nil {
		t.Fatalf("the second instance's report: %v", err)
	}
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-overlap"})); !errors.Is(err, ErrStopNotDone) {
		t.Fatalf("the stop completed while the first instance owed evidence: %v", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, first, ended(first, 0, firstDrain)); err != nil {
		t.Fatalf("the first instance's report: %v", err)
	}
	settled := settledIncarnations(t, l, sid)
	if len(settled) != 2 || !slices.Contains(settled, first.Incarnation) || !slices.Contains(settled, second.Incarnation) {
		t.Fatalf("the aggregates name %v; want one for %s and one for %s", settled, first.Incarnation, second.Incarnation)
	}
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-overlap"})); err != nil {
		t.Fatalf("the stop after both instances reported: %v", err)
	}
}

// A restart: the executor comes back on a new boot with a new incarnation. The session continues
// under it at once, every claim made under the incarnation it replaced is refused, and the reaper
// that forked nothing still owes evidence no live process can give - only the fence of that boot
// ends it, and then the stop completes.
func TestARestartContinuesAndItsStaleIncarnationIsRefused(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, started := registeredToolWorkspace(t, l, "restart-exec")
	stale := reporterOf(t, started)
	epoch := acquire(t, l, sid, "driver")

	reg := Registration{Executor: Executor{ID: started.ExecutorID, URL: "http://127.0.0.1:1", Token: "test",
		Incarnation: uuid.New()}, HostRef: "host:test:b2", Evidence: "reaper", RecordDirID: uuid.New()}
	if _, err := l.RegisterExecutor(ctx, reg); err != nil {
		t.Fatalf("the executor registered its restart: %v", err)
	}
	fresh := ExecutorCredential{ExecutorID: reg.ID, Incarnation: reg.Incarnation, Token: reg.Token}

	// Nothing the replaced incarnation claims is taken: not a right, not evidence.
	if _, err := l.ReserveToolAttempt(ctx, sid, stale, epoch, LaunchRequest{AttemptID: uuid.New(),
		LaunchKind: "reaper", Generation: 2, LauncherID: uuid.New()}); !errors.Is(err, ErrFenced) {
		t.Fatalf("the replaced incarnation reserved a right: %v, want ErrFenced", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, stale, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor,
		event.ProcessesEnded{Incarnation: event.Incarnation{ExecutorID: stale.ExecutorID, Incarnation: stale.Incarnation},
			Generation: 1})); !errors.Is(err, ErrFenced) {
		t.Fatalf("the replaced incarnation reported: %v, want ErrFenced", err)
	}

	// The restart works on the session at once: its own generation 1, and a call inside it.
	reaper := reapGeneration(t, l, sid, fresh, epoch, 1, 1)
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, fresh, reaper.AttemptID, reaper.LauncherID,
		executorForker()); err != nil || !granted {
		t.Fatalf("the restart took its reaper's right: %v, %v", granted, err)
	}
	if err := l.HandoffLaunchTicket(ctx, sid, fresh, reaper.AttemptID, reaper.LauncherID,
		"reaper", reaperForker()); err != nil {
		t.Fatal(err)
	}
	start := started
	start.CallID, start.ExecutorIncarnation = "after-restart", fresh.Incarnation.String()
	mustWrite(t, l, sid, epoch,
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: start.CallID,
			Name: "bash", Placement: event.PlacementExecutor}),
		mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start))
	if _, err := l.AppendResult(ctx, sid, mustEvent(t, event.KindToolResult, event.AuthorExecutor,
		event.ToolResult{CallID: start.CallID, Status: event.StatusOK})); err != nil {
		t.Fatalf("a call of the restarted executor: %v", err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnEnded, event.AuthorDriver,
		event.TurnEnded{Turn: 1, Code: event.CodeDone}))

	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-restart", Reason: "test"}), AppendOpts{})
	drain, err := l.ConfirmDrained(ctx, sid, fresh, DrainRequest{RequestSeq: request,
		Incarnation: fresh.Incarnation, Generation: 1})
	if err != nil {
		t.Fatalf("the restart's drain: %v", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, fresh, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor,
		event.ProcessesEnded{Incarnation: event.Incarnation{ExecutorID: fresh.ExecutorID, Incarnation: fresh.Incarnation},
			Generation: 1, RequestSeq: request, Cutoff: drain.Cutoff, DrainID: &drain.DrainID})); err != nil {
		t.Fatalf("the restart's report: %v", err)
	}
	// The boot that is gone owes evidence that no live process can give.
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-restart"})); !errors.Is(err, ErrStopNotDone) {
		t.Fatalf("the stop completed over a boot that owes evidence: %v, want ErrStopNotDone", err)
	}
	fenceID, fenced, err := l.FenceExecutor(ctx, Fence{ExecutorID: stale.ExecutorID, Incarnation: stale.Incarnation,
		HostRef: "host:test:b1", Method: "host_rebooted", Proof: reg.Token})
	if err != nil || fenceID == 0 || !slices.Contains(fenced, sid) {
		t.Fatalf("the fence of the replaced boot: %d, %v, %v; want it to name the session", fenceID, fenced, err)
	}
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-restart"})); err != nil {
		t.Fatalf("the stop after the fence: %v", err)
	}
}

// A generation whose rights were all revoked and never consumed answers with an empty report -
// its cutoff is 0, because it started nothing - and that one answer discharges it. The next
// generation then opens, does the work, and discharges in the other order: its report first, its
// retirement after. Its aggregate's basis counts from the reservation that generation made.
func TestARevokedGenerationAnswersEmptyAndTheNextOneSettles(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	reg := testRegistration(Executor{ID: "revoked-gen-exec", URL: "http://127.0.0.1:1", Token: "test"})
	if _, err := l.RegisterExecutor(ctx, reg); err != nil {
		t.Fatal(err)
	}
	reporter := ExecutorCredential{ExecutorID: reg.ID, Incarnation: reg.Incarnation, Token: reg.Token}
	epoch := acquire(t, l, sid, "driver")

	// Generation 1 reserves a reaper and a helper, and forks neither.
	first := reapGeneration(t, l, sid, reporter, epoch, 1, 5)
	helper := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "helper", Generation: 1,
		CgroupID: 5, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, helper); err != nil {
		t.Fatalf("the helper of generation 1: %v", err)
	}
	if head, err := l.Head(ctx, sid); err != nil || !head.AwaitingEvidence {
		t.Fatalf("two open reservations left awaiting %v, %v; want the session to owe evidence", head.AwaitingEvidence, err)
	}
	firstStop, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-revoked", Reason: "test"}), AppendOpts{})
	// The stop revokes both unconsumed rights; the instance is alive, so it still answers the
	// challenge, and its report carries the cutoff 0 of a generation that started nothing.
	revokedDrain, err := l.ConfirmDrained(ctx, sid, reporter, DrainRequest{RequestSeq: firstStop,
		Incarnation: reporter.Incarnation, Generation: 1})
	if err != nil {
		t.Fatalf("the drain of the revoked generation: %v", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor,
		event.ProcessesEnded{Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
			Generation: 1, RequestSeq: firstStop, DrainID: &revokedDrain.DrainID})); err != nil {
		t.Fatalf("the report of the revoked generation: %v", err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: firstStop, DeliveryID: "stop-revoked"}))
	if seen := settlements(t, l, sid); seen != 1 {
		t.Fatalf("the revoked generation's answer wrote %d aggregates; want exactly one", seen)
	}
	stale := helper
	stale.AttemptID, stale.LauncherID = uuid.New(), uuid.New()
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, stale); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("new helper in drained generation 1: %v, want ErrStaleGeneration", err)
	}
	// The revoked right grants nothing: the executor that asks for it takes no fork right.
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, first.AttemptID, first.LauncherID,
		executorForker()); granted || (err != nil && !errors.Is(err, ErrNoTicket)) {
		t.Fatalf("a revoked right was taken after the stop: %v, %v; want no grant", granted, err)
	}

	// Generation 2 opens after it, and this time the reaper forks.
	second := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "reaper", Generation: 2,
		CgroupID: 6, LauncherID: uuid.New()}
	opened, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, second)
	if err != nil {
		t.Fatalf("generation 2 opened: %v", err)
	}
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, second.AttemptID, second.LauncherID,
		executorForker()); err != nil || !granted {
		t.Fatalf("generation 2's reaper right: %v, %v", granted, err)
	}
	if err := l.HandoffLaunchTicket(ctx, sid, reporter, second.AttemptID, second.LauncherID,
		"reaper", reaperForker()); err != nil {
		t.Fatal(err)
	}
	secondStop, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-second", Reason: "test"}), AppendOpts{})
	drain, err := l.ConfirmDrained(ctx, sid, reporter, DrainRequest{RequestSeq: secondStop,
		Incarnation: reporter.Incarnation, Generation: 2})
	if err != nil {
		t.Fatalf("generation 2's drain: %v", err)
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor,
		event.ProcessesEnded{Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
			Generation: 2, RequestSeq: secondStop, Cutoff: drain.Cutoff, DrainID: &drain.DrainID})); err != nil {
		t.Fatalf("generation 2's report: %v", err)
	}
	// The retirement arrives after the report this time, and settles nothing further.
	if _, err := l.AppendEvidence(ctx, sid, reporter, mustEvent(t, event.KindCgroupRetired, event.AuthorExecutor,
		event.CgroupRetired{Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
			CgroupID: 6, RequestSeq: secondStop})); err != nil {
		t.Fatalf("generation 2's retirement after its report: %v", err)
	}
	if seen := settlements(t, l, sid); seen != 2 {
		t.Fatalf("the two generations wrote %d aggregates; want one each", seen)
	}
	settled := lastSettlement(t, l, sid)
	if settled.Basis != event.BasisGenerations || settled.CoveredThrough < opened.Seq {
		t.Fatalf("the aggregate is %+v; want a generations basis covering generation 2's reservation", settled)
	}
	if head, err := l.Head(ctx, sid); err != nil || head.AwaitingEvidence {
		t.Fatalf("after both generations the session awaits %v, %v; want nothing owed", head.AwaitingEvidence, err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: secondStop, DeliveryID: "stop-second"}))
}

// A helper is forked by the generation's reaper into the session's own instance, so it is an
// inside right: only the reaper's recorded tuple takes it, and the executor's own does not.
func TestAHelperIsAnInsideRightOfItsGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, start := registeredToolWorkspace(t, l, "helper-exec")
	reporter := reporterOf(t, start)
	epoch := acquire(t, l, sid, "driver")
	helper := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "helper", Generation: 1,
		CgroupID: start.CgroupID, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, helper); err != nil {
		t.Fatalf("the helper of generation 1: %v", err)
	}
	var outside bool
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select outside from public.launch_tickets where attempt_id = $1`,
			helper.AttemptID)).Scan(&outside)
	}); err != nil || outside {
		t.Fatalf("the helper is recorded outside=%t, %v; want it inside its generation", outside, err)
	}
	// The executor's own process forks no helper: only the reaper the fixture handed the right to.
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, helper.AttemptID, helper.LauncherID,
		executorForker()); err != nil || granted {
		t.Fatalf("the executor's own tuple took the helper right: %v, %v; want no grant", granted, err)
	}
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, helper.AttemptID, helper.LauncherID,
		reaperForker()); err != nil || !granted {
		t.Fatalf("the generation's reaper took its helper right: %v, %v", granted, err)
	}
}

// settledIncarnations lists the incarnation of every aggregate the log wrote, in log order.
func settledIncarnations(t *testing.T, l *PG, sid uuid.UUID) []uuid.UUID {
	t.Helper()
	ctx := testwait.Context(t)
	head, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	evs, err := l.Range(ctx, sid, 1, head.HeadSeq)
	if err != nil {
		t.Fatal(err)
	}
	var seen []uuid.UUID
	for _, ev := range evs {
		if ev.Kind != event.KindEvidenceSettled {
			continue
		}
		body, err := event.Decode[event.EvidenceSettled](ev.Body)
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, body.Incarnation.Incarnation)
	}
	return seen
}

func settlements(t *testing.T, l *PG, sid uuid.UUID) int {
	t.Helper()
	ctx := testwait.Context(t)
	head, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	evs, err := l.Range(ctx, sid, 1, head.HeadSeq)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, ev := range evs {
		if ev.Kind == event.KindEvidenceSettled {
			seen++
		}
	}
	return seen
}

func TestGroupDrainSettlesBothIncarnations(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	register := func() ExecutorCredential {
		reg := testRegistration(Executor{ID: "shared-instance", URL: "http://127.0.0.1:1", Token: "test"})
		if _, err := l.RegisterExecutor(ctx, reg); err != nil {
			t.Fatal(err)
		}
		return ExecutorCredential{ExecutorID: reg.ID, Incarnation: reg.Incarnation, Token: reg.Token}
	}
	handoff := func() ExecutorCredential {
		reporter := register()
		ticket := reapGeneration(t, l, sid, reporter, epoch, 1, 77)
		if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, ticket.AttemptID, ticket.LauncherID, executorForker()); err != nil || !granted {
			t.Fatalf("consume: %v %v", granted, err)
		}
		if err := l.HandoffLaunchTicket(ctx, sid, reporter, ticket.AttemptID, ticket.LauncherID, "reaper", reaperForker()); err != nil {
			t.Fatal(err)
		}
		return reporter
	}
	prior := handoff()
	current := handoff()
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-shared-instance", Reason: "test"}), AppendOpts{})
	mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "stop-overlap", Reason: "test"}), AppendOpts{})
	if _, err := l.AppendEvidence(ctx, sid, current, mustEvent(t, event.KindCgroupRetired, event.AuthorExecutor, event.CgroupRetired{Incarnation: event.Incarnation{ExecutorID: current.ExecutorID, Incarnation: current.Incarnation}, CgroupID: 77, RequestSeq: request})); err != nil {
		t.Fatal(err)
	}
	drain := DrainRequest{RequestSeq: request, Incarnation: current.Incarnation, Generation: 1, CgroupID: 77}
	status, err := l.StopStatus(ctx, sid)
	if err != nil || len(status.AwaitingEvidence) != 2 {
		t.Fatalf("want two reservation waits, got %+v, %v", status, err)
	}
	d, err := l.ConfirmDrained(ctx, sid, current, drain)
	if err != nil {
		t.Fatal(err)
	}
	report := mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{Incarnation: event.Incarnation{ExecutorID: current.ExecutorID, Incarnation: current.Incarnation}, Generation: 1, Scope: "session_cgroup", CgroupID: 77, RequestSeq: request, Cutoff: d.Cutoff, DrainID: &d.DrainID})
	for attempt := range 2 {
		if _, err := l.AppendEvidence(ctx, sid, current, report); err != nil {
			t.Fatal(err)
		}
		if attempt == 0 {
			stale := mustEvent(t, event.KindProcessesLost, event.AuthorExecutor, event.ProcessesLost{Incarnation: event.Incarnation{ExecutorID: prior.ExecutorID, Incarnation: prior.Incarnation}, Generation: 1, Reason: "restart"})
			if seq, err := l.AppendEvidence(ctx, sid, current, stale); err != nil || seq != 0 {
				t.Fatalf("late loss after group drain: seq %d, %v", seq, err)
			}
		}
	}
	if n := settlements(t, l, sid); n != 2 {
		t.Fatalf("got %d settlements, want one per incarnation", n)
	}
	status, err = l.StopStatus(ctx, sid)
	if err != nil || len(status.AwaitingEvidence) != 0 {
		t.Fatalf("after drain: %+v, %v", status, err)
	}
}

// Each idle release of a shared-scope generation records the generation lost and opens the next
// one. This measures what one such rotation adds to the session: a bounded step on the reapers
// column, one reaper reservation event, one loss event and one closed launch right. A release may
// not let a stop pass for free: after the rotations the stop still owes the incarnation's
// evidence, and only a fence of that incarnation lets it complete.
func TestAnIdleRotationAddsABoundedStepAndTheStopStillOwes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, started := registeredToolWorkspace(t, l, "rotation-exec")
	reporter := reporterOf(t, started)
	epoch := acquire(t, l, sid, "driver")
	incarnation := event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation}
	scan := func(query string, args []any, into ...any) {
		t.Helper()
		if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Read(query, args...)).Scan(into...)
		}); err != nil {
			t.Fatal(err)
		}
	}
	own := []any{sid, reporter.Incarnation.String()}
	const rotations = 12
	var sizes []int
	for g := int64(1); g <= rotations; g++ {
		start := started
		start.CallID, start.Generation = fmt.Sprintf("call-%d", g), g
		mustWrite(t, l, sid, epoch,
			mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: int(g)}),
			mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: int(g), CallID: start.CallID,
				Name: "bash", Placement: event.PlacementExecutor}),
			mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start))
		if _, err := l.AppendResult(ctx, sid, mustEvent(t, event.KindToolResult, event.AuthorExecutor,
			event.ToolResult{CallID: start.CallID, Status: event.StatusOK})); err != nil {
			t.Fatalf("the call of generation %d: %v", g, err)
		}
		mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnEnded, event.AuthorDriver,
			event.TurnEnded{Turn: int(g), Code: event.CodeDone}))
		if _, err := l.AppendEvidence(ctx, sid, reporter, mustEvent(t, event.KindProcessesLost, event.AuthorExecutor,
			event.ProcessesLost{Incarnation: incarnation, Generation: g, Reason: "idle release"})); err != nil {
			t.Fatalf("the idle release of generation %d: %v", g, err)
		}
		next := reapGeneration(t, l, sid, reporter, epoch, g+1, 1)
		if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, next.AttemptID, next.LauncherID,
			executorForker()); err != nil || !granted {
			t.Fatalf("the executor took the right to create the reaper of generation %d: %v, %v", g+1, granted, err)
		}
		if err := l.HandoffLaunchTicket(ctx, sid, reporter, next.AttemptID, next.LauncherID,
			"reaper", reaperForker()); err != nil {
			t.Fatal(err)
		}
		var size int
		scan(`select pg_column_size(reapers) from public.sessions where id = $1`, []any{sid}, &size)
		sizes = append(sizes, size)
	}
	for i := 1; i < len(sizes); i++ {
		if step := sizes[i] - sizes[i-1]; step <= 0 || step > 64 {
			t.Fatalf("the reapers column grew %d bytes in one idle rotation; want 1 to 64 (sizes %v)", step, sizes)
		}
	}
	t.Logf("reapers column after each idle rotation: %v bytes", sizes)
	var reserved, lost, tickets, closed int
	scan(`select count(*) filter (where kind = 'launch_reserved' and body ->> 'launch_kind' = 'reaper'),
		count(*) filter (where kind = 'processes_lost')
		from public.events where session_id = $1 and body ->> 'incarnation' = $2`, own, &reserved, &lost)
	scan(`select count(*), count(*) filter (where state = 'closed')
		from public.launch_tickets where session_id = $1 and incarnation::text = $2`, own, &tickets, &closed)
	if reserved != rotations+1 || lost != rotations || tickets != rotations+1 || closed != tickets {
		t.Fatalf("after %d idle rotations: %d reaper reservations, %d losses, %d launch rights of which %d closed; want %d, %d, %d all closed",
			rotations, reserved, lost, tickets, closed, rotations+1, rotations, rotations+1)
	}

	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-rotation", Reason: "test"}), AppendOpts{})
	complete := mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-rotation"})
	if _, err := l.Write(ctx, sid, epoch, complete); !errors.Is(err, ErrStopNotDone) {
		t.Fatalf("the stop completed over an incarnation with %d lost generations: %v, want ErrStopNotDone", rotations, err)
	}
	replacement := Registration{Executor: Executor{ID: reporter.ExecutorID, URL: "http://127.0.0.1:1", Token: "test",
		Incarnation: uuid.New()}, HostRef: "host:test:b2", Evidence: "reaper", RecordDirID: uuid.New()}
	if _, err := l.RegisterExecutor(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	if _, fenced, err := l.FenceExecutor(ctx, Fence{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation,
		HostRef: "host:test:b1", Method: "host_rebooted", Proof: replacement.Token}); err != nil || !slices.Contains(fenced, sid) {
		t.Fatalf("the fence of the rotated incarnation: %v, %v; want it to name the session", fenced, err)
	}
	if _, err := l.Write(ctx, sid, epoch, complete); err != nil {
		t.Fatalf("the stop after the fence: %v", err)
	}
}

func TestAdoptConsumedLaunchFromSurvivingReaper(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"handoff", "abort", "other-host"} {
		t.Run(mode, func(t *testing.T) {
			ctx := testwait.Context(t)
			l := openLog(t, time.Minute)
			sid, start := registeredToolWorkspace(t, l, "adopt-exec")
			old := reporterOf(t, start)
			epoch := acquire(t, l, sid, "driver")

			req := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "helper", Generation: 1, CgroupID: 1, LauncherID: uuid.New()}
			ticket, err := l.ReserveToolAttempt(ctx, sid, old, epoch, req)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := l.ConsumeLaunchTicket(ctx, sid, old, req.AttemptID, req.LauncherID, reaperForker()); err != nil || !ok {
				t.Fatalf("consume %v, %v", ok, err)
			}
			reg := testRegistration(Executor{ID: old.ExecutorID, URL: "http://127.0.0.1:1", Token: "replacement"})
			if mode == "other-host" {
				reg.HostRef = "host:other:b1"
			}
			if _, err := l.RegisterExecutor(ctx, reg); err != nil {
				t.Fatal(err)
			}
			fresh := ExecutorCredential{ExecutorID: reg.ID, Incarnation: reg.Incarnation, Token: reg.Token}
			handoff := func(reaper, child Forker) error {
				return l.AdoptLaunchTicket(ctx, sid, fresh, old.Incarnation, req.AttemptID, req.LauncherID, "tracked", reaper, child)
			}
			abort := func(proof string) error {
				return l.AdoptAbortLaunchTicket(ctx, sid, fresh, old.Incarnation, req.AttemptID, req.LauncherID, proof, reaperForker())
			}
			child := testForker(6001)
			if err := handoff(executorForker(), child); !errors.Is(err, ErrNoTicket) {
				t.Fatalf("wrong reaper: %v", err)
			}
			if err := abort(""); !errors.Is(err, ErrNoTicket) {
				t.Fatalf("missing proof: %v", err)
			}
			if mode == "other-host" {
				if err := handoff(reaperForker(), child); !errors.Is(err, ErrNoTicket) {
					t.Fatalf("other host: %v", err)
				}
				return
			}
			if mode == "handoff" {
				for range 2 {
					if err := handoff(reaperForker(), child); err != nil {
						t.Fatal(err)
					}
				}
				if err := handoff(reaperForker(), testForker(6002)); !errors.Is(err, ErrNoTicket) {
					t.Fatalf("changed child: %v", err)
				}
				if err := abort("aborted before fork"); !errors.Is(err, ErrNoTicket) {
					t.Fatalf("abort after handoff: %v", err)
				}
				if head, err := l.Head(ctx, sid); err != nil || !head.AwaitingEvidence {
					t.Fatalf("handoff still owes cleanup: %+v, %v", head, err)
				}
			}
			request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway, event.StopRequested{DeliveryID: "adopt-stop", Reason: "test"}), AppendOpts{})
			complete := mustEvent(t, event.KindStopComplete, event.AuthorDriver, event.StopComplete{RequestSeq: request, DeliveryID: "adopt-stop"})
			if _, err := l.Write(ctx, sid, epoch, complete); !errors.Is(err, ErrStopNotDone) {
				t.Fatalf("completion before drain: %v", err)
			}
			drain, err := l.ConfirmDrained(ctx, sid, fresh, DrainRequest{RequestSeq: request, Incarnation: old.Incarnation, Generation: 1})
			if err != nil {
				t.Fatal(err)
			}
			report := mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
				Incarnation: event.Incarnation{ExecutorID: old.ExecutorID, Incarnation: old.Incarnation}, Generation: 1, Cutoff: drain.Cutoff, RequestSeq: request, DrainID: &drain.DrainID})
			if _, err := l.AppendEvidence(ctx, sid, fresh, report); err != nil {
				t.Fatal(err)
			}
			if mode == "abort" {
				if _, err := l.Write(ctx, sid, epoch, complete); !errors.Is(err, ErrStopNotDone) {
					t.Fatalf("unclosed ticket after drain: %v", err)
				}
				if err := abort("aborted before fork"); err != nil {
					t.Fatal(err)
				}
				if err := handoff(reaperForker(), child); !errors.Is(err, ErrNoTicket) {
					t.Fatalf("handoff after abort: %v", err)
				}
			}
			settled := lastSettlement(t, l, sid)
			if settled.Incarnation.Incarnation != old.Incarnation || settled.CoveredThrough < ticket.Seq {
				t.Fatalf("original reservation %d not settled: %+v", ticket.Seq, settled)
			}
			mustWrite(t, l, sid, epoch, complete)
		})
	}
}

func quietCall(t *testing.T, l *PG, sid uuid.UUID, epoch int64, started event.ToolStarted, generation int64) int64 {
	t.Helper()
	start := started
	start.CallID, start.Generation, start.CgroupID = fmt.Sprintf("call-%d", generation), generation, uint64(generation)
	turn := int(generation)
	seqs := mustWrite(t, l, sid, epoch,
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: turn}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: turn, CallID: start.CallID,
			Name: "bash", Placement: event.PlacementExecutor}),
		mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start))
	if _, err := l.AppendResult(testwait.Context(t), sid, mustEvent(t, event.KindToolResult, event.AuthorExecutor,
		event.ToolResult{CallID: start.CallID, Status: event.StatusOK})); err != nil {
		t.Fatalf("the call of generation %d: %v", generation, err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnEnded, event.AuthorDriver,
		event.TurnEnded{Turn: turn, Code: event.CodeDone}))
	return seqs[2]
}

func handedOffReaper(t *testing.T, l *PG, sid uuid.UUID, reporter ExecutorCredential, epoch, generation int64) {
	t.Helper()
	ctx := testwait.Context(t)
	next := reapGeneration(t, l, sid, reporter, epoch, generation, uint64(generation))
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, next.AttemptID, next.LauncherID,
		executorForker()); err != nil || !granted {
		t.Fatalf("the executor took the right to create the reaper of generation %d: %v, %v", generation, granted, err)
	}
	if err := l.HandoffLaunchTicket(ctx, sid, reporter, next.AttemptID, next.LauncherID,
		"reaper", reaperForker()); err != nil {
		t.Fatal(err)
	}
}

func idleReport(t *testing.T, reporter ExecutorCredential, generation int64, drain Drain) event.Event {
	t.Helper()
	return mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor, event.ProcessesEnded{
		Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
		Generation:  generation,
		Cutoff:      drain.Cutoff,
		Scope:       "delegated",
		CgroupID:    uint64(generation),
		DrainID:     &drain.DrainID,
	})
}

func idleChallenges(t *testing.T, l *PG, sid uuid.UUID) int {
	t.Helper()
	var n int
	if err := l.pool.Read(testwait.Context(t), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select count(*) from public.stop_drains
			where session_id = $1 and request_seq = 0`, sid)).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func reaperEntry(t *testing.T, l *PG, sid uuid.UUID, reporter ExecutorCredential) ReaperState {
	t.Helper()
	head, err := l.Head(testwait.Context(t), sid)
	if err != nil {
		t.Fatal(err)
	}
	return head.Reapers[reporter.ExecutorID+"/"+reporter.Incarnation.String()]
}

// An idle drain is a challenge the log issues only to the reporter's own incarnation, under reaper
// evidence, for its recorded generation while no right of that generation is open. Each refusal
// mints nothing. The challenge answers again on a retry with the same drain, refuses every new
// right of its generation, and accepts only a report that echoes its cutoff, the generation's last
// committed start. The accepted report records the generation drained, with nothing lost, and the
// next reaper generation opens. An answered challenge outlives a later stop, and its report
// repeats as a repeat.
func TestAnIdleDrainChallengesOnlyAQuietGenerationOfItsOwn(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, started := registeredToolWorkspace(t, l, "idle-drain-exec")
	reporter := reporterOf(t, started)
	epoch := acquire(t, l, sid, "driver")
	lastStart := quietCall(t, l, sid, epoch, started, 1)

	fenceOnly := testRegistration(Executor{ID: "idle-drain-fence-only", URL: "http://127.0.0.1:1", Token: "test"})
	fenceOnly.Evidence = "fence_only"
	if _, err := l.RegisterExecutor(ctx, fenceOnly); err != nil {
		t.Fatal(err)
	}
	shared := ExecutorCredential{ExecutorID: fenceOnly.ID, Incarnation: fenceOnly.Incarnation, Token: fenceOnly.Token}
	if _, err := l.ConfirmIdle(ctx, sid, shared, 1); !errors.Is(err, ErrNoDrain) {
		t.Fatalf("an idle drain under fence_only evidence: %v, want ErrNoDrain", err)
	}
	if _, err := l.ConfirmIdle(ctx, sid, reporter, 2); !errors.Is(err, ErrNoDrain) {
		t.Fatalf("an idle drain of a generation the log does not record: %v, want ErrNoDrain", err)
	}
	helper := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "helper", Generation: 1, CgroupID: 1, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, helper); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ConfirmIdle(ctx, sid, reporter, 1); !errors.Is(err, ErrNotDrained) {
		t.Fatalf("an idle drain while a right of the generation is open: %v, want ErrNotDrained", err)
	}
	if err := l.AbortLaunchTicket(ctx, sid, reporter, helper.AttemptID, helper.LauncherID, "never forked"); err != nil {
		t.Fatal(err)
	}
	if n := idleChallenges(t, l, sid); n != 0 {
		t.Fatalf("the refused idle drains minted %d challenges; want none", n)
	}

	drain, err := l.ConfirmIdle(ctx, sid, reporter, 1)
	if err != nil || drain.Cutoff != lastStart || drain.RequestSeq != 0 || drain.Generation != 1 {
		t.Fatalf("the idle drain of generation 1: %+v, %v; want request 0 with the cutoff %d of its last start", drain, err, lastStart)
	}
	if again, err := l.ConfirmIdle(ctx, sid, reporter, 1); err != nil || again != drain {
		t.Fatalf("the retried idle drain answered %+v, %v; want the same challenge %+v", again, err, drain)
	}
	if n := idleChallenges(t, l, sid); n != 1 {
		t.Fatalf("the idle drain and its retry hold %d challenges; want one", n)
	}
	late := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "helper", Generation: 1, CgroupID: 1, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, late); !errors.Is(err, ErrStaleGeneration) {
		t.Fatalf("a right reserved in a draining generation: %v, want ErrStaleGeneration", err)
	}
	wrong := drain
	wrong.Cutoff--
	if _, err := l.AppendEvidence(ctx, sid, reporter, idleReport(t, reporter, 1, wrong)); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("an idle report with another cutoff: %v, want ErrStaleReport", err)
	}
	if got := reaperEntry(t, l, sid, reporter); got.DrainedGeneration != 0 {
		t.Fatalf("a refused report recorded generation %d drained", got.DrainedGeneration)
	}
	if seq, err := l.AppendEvidence(ctx, sid, reporter, idleReport(t, reporter, 1, drain)); err != nil || seq == 0 {
		t.Fatalf("the idle report of generation 1: %d, %v", seq, err)
	}
	if got := reaperEntry(t, l, sid, reporter); got.DrainedGeneration != 1 || len(got.Lost) != 0 {
		t.Fatalf("after the idle report the log records %+v; want generation 1 drained and nothing lost", got)
	}
	if _, err := l.ConfirmIdle(ctx, sid, reporter, 1); !errors.Is(err, ErrGenerationDrained) {
		t.Fatalf("an idle drain of a drained generation: %v, want ErrGenerationDrained", err)
	}
	handedOffReaper(t, l, sid, reporter, epoch, 2)
	if got := reaperEntry(t, l, sid, reporter); got.Generation != 2 || len(got.Lost) != 0 {
		t.Fatalf("after the drain the log records %+v; want generation 2 open with nothing lost", got)
	}

	mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-idle-drain", Reason: "test"}), AppendOpts{})
	if n := idleChallenges(t, l, sid); n != 1 {
		t.Fatalf("a stop left %d idle challenges; the answered one stays", n)
	}
	if seq, err := l.AppendEvidence(ctx, sid, reporter, idleReport(t, reporter, 1, drain)); err != nil || seq != 0 {
		t.Fatalf("the accepted idle report again, during a stop: %d, %v; want a repeat", seq, err)
	}
}

// A stop supersedes an idle drain nobody answered: the stop's revocation deletes the challenge,
// the report that answers it is refused, and no new challenge is issued while the stop is
// pending. The stop then drains the generation itself, and once it completes, the idle path reads
// the generation as drained.
func TestAStopSupersedesAnUnansweredIdleDrain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, started := registeredToolWorkspace(t, l, "idle-stop-exec")
	reporter := reporterOf(t, started)
	epoch := acquire(t, l, sid, "driver")
	quietCall(t, l, sid, epoch, started, 1)
	drain, err := l.ConfirmIdle(ctx, sid, reporter, 1)
	if err != nil {
		t.Fatal(err)
	}
	if n := idleChallenges(t, l, sid); n != 1 {
		t.Fatalf("the idle drain holds %d challenges; want one", n)
	}
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-idle-superseded", Reason: "test"}), AppendOpts{})
	if n := idleChallenges(t, l, sid); n != 0 {
		t.Fatalf("the stop left %d unanswered idle challenges; want none", n)
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, idleReport(t, reporter, 1, drain)); !errors.Is(err, ErrStaleReport) {
		t.Fatalf("an idle report after a stop superseded it: %v, want ErrStaleReport", err)
	}
	if _, err := l.ConfirmIdle(ctx, sid, reporter, 1); !errors.Is(err, ErrNoDrain) {
		t.Fatalf("an idle drain while a stop is pending: %v, want ErrNoDrain", err)
	}
	if got := reaperEntry(t, l, sid, reporter); got.DrainedGeneration != 0 {
		t.Fatalf("a superseded idle drain recorded generation %d drained", got.DrainedGeneration)
	}
	stopDrain, err := l.ConfirmDrained(ctx, sid, reporter, DrainRequest{RequestSeq: request,
		Incarnation: reporter.Incarnation, Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, mustEvent(t, event.KindProcessesEnded, event.AuthorExecutor,
		event.ProcessesEnded{Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
			Generation: 1, Cutoff: stopDrain.Cutoff, RequestSeq: request, DrainID: &stopDrain.DrainID})); err != nil {
		t.Fatalf("the stop's report: %v", err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-idle-superseded"}))
	if _, err := l.ConfirmIdle(ctx, sid, reporter, 1); !errors.Is(err, ErrGenerationDrained) {
		t.Fatalf("an idle drain after the stop drained the generation: %v, want ErrGenerationDrained", err)
	}
}

// Each idle drain of a delegated generation opens the next one, and the reaper entry folds what
// no reader needs any more: the starts of earlier generations and the instance of the drained
// one. After the second rotation the reapers column stays within 16 bytes of its size then, room
// for an instance key growing a digit and the padding after it. An entry that kept one more key a
// rotation would pass that bound within a few rotations, as the shared-scope test above does,
// where each generation stays owed as lost.
func TestIdleDrainedRotationsKeepTheReapersColumnBounded(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, started := registeredToolWorkspace(t, l, "idle-rotation-exec")
	reporter := reporterOf(t, started)
	epoch := acquire(t, l, sid, "driver")
	const rotations = 12
	var sizes []int
	for g := int64(1); g <= rotations; g++ {
		quietCall(t, l, sid, epoch, started, g)
		drain, err := l.ConfirmIdle(ctx, sid, reporter, g)
		if err != nil {
			t.Fatalf("the idle drain of generation %d: %v", g, err)
		}
		if _, err := l.AppendEvidence(ctx, sid, reporter, idleReport(t, reporter, g, drain)); err != nil {
			t.Fatalf("the idle report of generation %d: %v", g, err)
		}
		handedOffReaper(t, l, sid, reporter, epoch, g+1)
		var size int
		if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
			return tx.QueryRow(ctx, pg.Read(`select pg_column_size(reapers) from public.sessions where id = $1`, sid)).Scan(&size)
		}); err != nil {
			t.Fatal(err)
		}
		sizes = append(sizes, size)
	}
	t.Logf("reapers column after each idle drain and the next generation's reservation: %v bytes", sizes)
	for i := 2; i < len(sizes); i++ {
		if sizes[i] > sizes[1]+16 {
			t.Fatalf("the reapers column grew to %d bytes after rotation %d, from %d after rotation 2; want at most 16 more (sizes %v)",
				sizes[i], i+1, sizes[1], sizes)
		}
	}
	got := reaperEntry(t, l, sid, reporter)
	if got.Generation != rotations+1 || got.DrainedGeneration != rotations || len(got.Lost) != 0 ||
		len(got.CgroupIDs) != 1 || got.CgroupIDs[rotations+1] != rotations+1 {
		t.Fatalf("after %d idle drains the log records %+v; want generation %d open in its own instance, the last drained, nothing lost",
			rotations, got, rotations+1)
	}
	var ended, lost, settled int
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select count(*) filter (where kind = 'processes_ended'),
			count(*) filter (where kind = 'processes_lost'), count(*) filter (where kind = 'evidence_settled')
			from public.events where session_id = $1 and body ->> 'incarnation' = $2`,
			sid, reporter.Incarnation.String())).Scan(&ended, &lost, &settled)
	}); err != nil {
		t.Fatal(err)
	}
	t.Logf("after %d idle drains: %d processes_ended, %d processes_lost, %d evidence_settled, %d idle challenges",
		rotations, ended, lost, settled, idleChallenges(t, l, sid))
	if ended != rotations || lost != 0 || idleChallenges(t, l, sid) != rotations {
		t.Fatalf("after %d idle drains: %d processes_ended, %d processes_lost, %d idle challenges; want one report and one challenge each and no loss",
			rotations, ended, lost, idleChallenges(t, l, sid))
	}
}

// Folding never drops a debt. A lost generation keeps its entry in lost and its instance, while
// the generation drained after it gives up its instance and every older start is folded. The
// drained generation started nothing, so its cutoff stays below the lost generation's start; its
// drain alone lets the next generation open. The stop still owes the lost generation, and only a
// fence of the incarnation completes it; the fenced incarnation is then refused an idle drain.
func TestIdleDrainFoldingKeepsEveryLostGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, started := registeredToolWorkspace(t, l, "idle-fold-exec")
	reporter := reporterOf(t, started)
	epoch := acquire(t, l, sid, "driver")
	quietCall(t, l, sid, epoch, started, 1)
	if _, err := l.AppendEvidence(ctx, sid, reporter, mustEvent(t, event.KindProcessesLost, event.AuthorExecutor,
		event.ProcessesLost{Incarnation: event.Incarnation{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation},
			Generation: 1, Reason: "restart"})); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ConfirmIdle(ctx, sid, reporter, 1); !errors.Is(err, ErrNoDrain) {
		t.Fatalf("an idle drain of a lost generation: %v, want ErrNoDrain", err)
	}
	handedOffReaper(t, l, sid, reporter, epoch, 2)
	drain, err := l.ConfirmIdle(ctx, sid, reporter, 2)
	if err != nil || drain.Cutoff != 0 {
		t.Fatalf("the idle drain of generation 2, which started nothing: %+v, %v; want cutoff 0", drain, err)
	}
	if _, err := l.AppendEvidence(ctx, sid, reporter, idleReport(t, reporter, 2, drain)); err != nil {
		t.Fatalf("the idle report of generation 2: %v", err)
	}
	if got := reaperEntry(t, l, sid, reporter); got.Cutoff >= got.LastStarted {
		t.Fatalf("the log records %+v; this case needs the lost generation's start above the cutoff", got)
	}
	handedOffReaper(t, l, sid, reporter, epoch, 3)
	got := reaperEntry(t, l, sid, reporter)
	if !slices.Equal(got.Lost, []int64{1}) || got.Generation != 3 || got.DrainedGeneration != 2 {
		t.Fatalf("after folding the log records %+v; want generation 1 still lost, 2 drained, 3 open", got)
	}
	if _, kept := got.CgroupIDs[1]; !kept {
		t.Fatalf("folding dropped the lost generation's instance: %v", got.CgroupIDs)
	}
	if _, kept := got.CgroupIDs[2]; kept {
		t.Fatalf("folding kept the drained generation's instance: %v", got.CgroupIDs)
	}
	var older int
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select count(*) from public.sessions s
			cross join lateral jsonb_object_keys(coalesce(s.reapers -> $2 -> 'starts', '{}'::jsonb)) k
			where s.id = $1 and k::bigint < 3`, sid, reporter.ExecutorID+"/"+reporter.Incarnation.String())).Scan(&older)
	}); err != nil || older != 0 {
		t.Fatalf("the entry keeps %d starts of generations before 3, %v; want none", older, err)
	}

	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-idle-fold", Reason: "test"}), AppendOpts{})
	complete := mustEvent(t, event.KindStopComplete, event.AuthorDriver,
		event.StopComplete{RequestSeq: request, DeliveryID: "stop-idle-fold"})
	if _, err := l.Write(ctx, sid, epoch, complete); !errors.Is(err, ErrStopNotDone) {
		t.Fatalf("the stop completed over the lost generation 1: %v, want ErrStopNotDone", err)
	}
	replacement := Registration{Executor: Executor{ID: reporter.ExecutorID, URL: "http://127.0.0.1:1", Token: "test",
		Incarnation: uuid.New()}, HostRef: "host:test:b2", Evidence: "reaper", RecordDirID: uuid.New()}
	if _, err := l.RegisterExecutor(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	if _, fenced, err := l.FenceExecutor(ctx, Fence{ExecutorID: reporter.ExecutorID, Incarnation: reporter.Incarnation,
		HostRef: "host:test:b1", Method: "host_rebooted", Proof: replacement.Token}); err != nil || !slices.Contains(fenced, sid) {
		t.Fatalf("the fence of the incarnation: %v, %v; want it to name the session", fenced, err)
	}
	if _, err := l.ConfirmIdle(ctx, sid, reporter, 3); !errors.Is(err, ErrFenced) {
		t.Fatalf("an idle drain of a fenced incarnation: %v, want ErrFenced", err)
	}
	if _, err := l.Write(ctx, sid, epoch, complete); err != nil {
		t.Fatalf("the stop after the fence: %v", err)
	}
}
