package sessionlog

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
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
		Generation: 1, CgroupID: 77, LauncherID: uuid.New()}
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

	// The executor's own process is not the reaper the generation registered, even with the
	// bound launcher and a live credential: an inside right stays unconsumed.
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, req.AttemptID, req.LauncherID, testForker(4242)); err != nil || granted {
		t.Fatalf("the executor's own tuple took the reaper's right: %v, %v", granted, err)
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
		Generation: 1, CgroupID: 77, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, req); err != nil {
		t.Fatal(err)
	}
	mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-revoke", Reason: "test"}), AppendOpts{})

	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, req.AttemptID, req.LauncherID, testForker(4242)); err != nil || granted {
		t.Fatalf("a revoked right was granted: %v, %v", granted, err)
	}
	later := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "call", CallID: "call-1",
		Generation: 1, CgroupID: 77, LauncherID: uuid.New()}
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
	helper := LaunchRequest{AttemptID: uuid.New(), LaunchKind: "helper", Generation: 1,
		CgroupID: 77, LauncherID: uuid.New()}
	if _, err := l.ReserveToolAttempt(ctx, sid, reporter, epoch, helper); err != nil {
		t.Fatal(err)
	}
	if granted, err := l.ConsumeLaunchTicket(ctx, sid, reporter, helper.AttemptID, helper.LauncherID, testForker(5150)); err != nil || !granted {
		t.Fatalf("consume the helper's right: %v, %v", granted, err)
	}
	request, _ := mustAppend(t, l, sid, mustEvent(t, event.KindStopRequested, event.AuthorGateway,
		event.StopRequested{DeliveryID: "stop-drain", Reason: "test"}), AppendOpts{})
	drain := DrainRequest{RequestSeq: request, Incarnation: reporter.Incarnation, Generation: 1}

	if _, err := l.ConfirmDrained(ctx, sid, reporter, drain); !errors.Is(err, ErrNotDrained) {
		t.Fatalf("a drain while an outside right can fork: %v, want ErrNotDrained", err)
	}
	fixtureReaper := fixtureReaperRequest(sid, reporter.ExecutorID)
	if err := l.AbortLaunchTicket(ctx, sid, reporter, fixtureReaper.AttemptID, fixtureReaper.LauncherID, "the fixture's reaper ended"); err != nil {
		t.Fatalf("close the fixture's reaper right: %v", err)
	}
	if err := l.HandoffLaunchTicket(ctx, sid, reporter, helper.AttemptID, helper.LauncherID, "child-1"); err != nil {
		t.Fatalf("handoff: %v", err)
	}
	first, err := l.ConfirmDrained(ctx, sid, reporter, drain)
	if err != nil || first.DrainID == uuid.Nil || first.Cutoff <= 0 || first.CoversSeq <= 0 {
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
		Generation: 1, CgroupID: 77, LauncherID: uuid.New()}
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
	fixtureReaper := fixtureReaperRequest(sid, reporter.ExecutorID)
	if err := l.AbortLaunchTicket(ctx, sid, reporter, fixtureReaper.AttemptID, fixtureReaper.LauncherID, "the fixture's reaper ended"); err != nil {
		t.Fatalf("close the fixture's reaper right: %v", err)
	}
	if err := l.HandoffLaunchTicket(ctx, sid, reporter, req.AttemptID, req.LauncherID, "call-1"); err != nil {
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
