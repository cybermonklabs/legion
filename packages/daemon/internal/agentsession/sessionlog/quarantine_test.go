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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestQuarantineCountsOnlyDistinctLeasesOnUnchangedHistoryAndStopsTools(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, 30*time.Second)
	const execID = "executor"
	sid, start := registeredToolWorkspace(t, l, execID)
	start.CallID = "running"
	inc := uuid.MustParse(start.ExecutorIncarnation)
	acquire := func() int64 {
		t.Helper()
		epoch, err := l.Acquire(ctx, sid, "driver")
		if err != nil {
			t.Fatal(err)
		}
		return epoch
	}
	release := func(epoch int64) {
		t.Helper()
		if err := l.Release(ctx, sid, epoch); err != nil {
			t.Fatal(err)
		}
	}
	fault := func(epoch, revision int64) {
		t.Helper()
		if err := l.RecordSessionFault(ctx, sid, epoch, revision, revision, false, "invalid replay"); err != nil {
			t.Fatal(err)
		}
	}
	check := func(count int, setAside bool) {
		t.Helper()
		h, err := l.Head(ctx, sid)
		if err != nil || h.FaultCount != count || (h.QuarantineReason != "") != setAside {
			t.Fatalf("count=%d reason=%q error=%v; want count=%d setAside=%v", h.FaultCount, h.QuarantineReason, err, count, setAside)
		}
	}
	// The fixture's reaper reservation already sits in the log, so the unchanged history these
	// faults share is the head the bootstrap left, not an empty session.
	setup, err := l.Head(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	first := acquire()
	fault(first, setup.HeadSeq)
	fault(first, setup.HeadSeq)
	check(1, false)
	release(first)
	second := acquire()
	seq, err := l.Write(ctx, sid, second,
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: "running", Turn: 1, Placement: event.PlacementExecutor}),
		mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start),
	)
	if err != nil {
		t.Fatal(err)
	}
	head := seq[len(seq)-1]
	fault(first, head)
	fault(second, setup.HeadSeq)
	check(1, false)
	fault(second, head)
	check(1, false)
	release(second)
	third := acquire()
	fault(third, head)
	check(2, false)
	release(third)
	fourth := acquire()
	fault(fourth, head)
	check(3, true)
	stops, err := l.ExecutorStops(ctx, execID, inc)
	if err != nil || len(stops) != 1 || stops[0] != (ExecutorStop{Session: sid, Call: "running", Epoch: fourth}) {
		t.Fatalf("set-aside tool stops = %+v, %v", stops, err)
	}
	if _, err := l.Acquire(ctx, sid, "other"); !errors.Is(err, ErrHeld) {
		t.Fatalf("could acquire a quarantined session: %v", err)
	}
	healthy, err := l.Create(ctx, testOwner, SessionSpec{Agent: "healthy"})
	if err != nil {
		t.Fatal(err)
	}
	wakes, err := l.Wake(ctx)
	if err != nil {
		t.Fatal(err)
	}
	marker, _, err := l.AppendInput(ctx, healthy, testOwner, mustEvent(t, event.KindInput, event.AuthorGateway,
		event.Input{DeliveryID: "marker", Wake: true}), AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	for {
		n := testwait.Receive(t, "the sweep's completion marker", wakes)
		if n.Session == sid {
			t.Fatal("Wake yielded the quarantined session")
		}
		if n.Session == healthy && n.Seq == marker {
			break
		}
	}
	if err := l.ClearQuarantine(ctx, sid, testOwner, "repair completed"); err != nil {
		t.Fatal(err)
	}
	var actor string
	var released time.Time
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select actor, released_at from session_quarantine_releases where session_id = $1`,
			sid)).Scan(&actor, &released)
	}); err != nil || actor != testOwner.String() || released.IsZero() {
		t.Fatalf("operator release audit: actor=%q at=%v error=%v", actor, released, err)
	}
	check(0, false)
	if got := acquire(); got <= fourth {
		t.Fatalf("released session got epoch %d, want an epoch newer than %d", got, fourth)
	}
}

func TestUncleanDriverLeasesExhaustOnlyTheirBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	for _, clean := range []bool{false, true} {
		sid, err := l.Create(ctx, testOwner, SessionSpec{Agent: "test"})
		if err != nil {
			t.Fatal(err)
		}
		for i := range 5 {
			epoch, err := l.Acquire(ctx, sid, "driver")
			if err != nil {
				t.Fatalf("lease %d: %v", i+1, err)
			}
			if clean && i == 4 {
				err = l.Release(ctx, sid, epoch)
			} else {
				err = l.fencedUpdate(ctx, "expire test lease without release", sid, epoch, "lease_expires_at = clock_timestamp()")
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		_, err = l.Acquire(ctx, sid, "driver")
		if clean {
			if err != nil {
				t.Fatalf("a clean release did not reset the budget: %v", err)
			}
			continue
		}
		if !errors.Is(err, ErrHeld) {
			t.Fatalf("five unclean leases did not set the session aside: %v", err)
		}
		entries, err := l.ListQuarantined(ctx)
		if err != nil || len(entries) != 1 || entries[0].Session != sid || len(entries[0].Builds) != 1 || entries[0].Builds[0] != l.revision {
			t.Fatalf("unclean lease quarantine is not inspectable: %+v, %v", entries, err)
		}
		next := *l
		next.revision = "fixed"
		if _, err := next.Acquire(ctx, sid, "updated"); err != nil {
			t.Fatalf("different build could not try the session: %v", err)
		}
	}
}

func crashesOf(t *testing.T, l *PG, sid uuid.UUID, build string) int {
	t.Helper()
	var crashes int
	if err := l.pool.Read(testwait.Context(t), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select coalesce((fault_builds -> $2::text ->> 'crashes')::int, 0) from sessions where id = $1`,
			sid, build)).Scan(&crashes)
	}); err != nil {
		t.Fatal(err)
	}
	return crashes
}

func expire(t *testing.T, l *PG, sid uuid.UUID, epoch int64) {
	t.Helper()
	if err := l.fencedUpdate(testwait.Context(t), "expire a dead holder's lease", sid, epoch, "lease_expires_at = clock_timestamp()"); err != nil {
		t.Fatal(err)
	}
}

// An expired lease counts as a death of its holder only if the holder had not marked the session
// resumed and no live driver took the lease back. A session whose last lease so counts, or whose
// build holds a death on this history, is a suspect, which a driver with another unmarked lease
// does not take.
func TestOnlyAnUnmarkedLeaseOfADeadHolderCounts(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	take := func(sid uuid.UUID, alone bool) Taken {
		t.Helper()
		taken, err := l.AcquireLease(ctx, sid, "driver", alone)
		if err != nil {
			t.Fatal(err)
		}
		return taken
	}
	t.Run("marked", func(t *testing.T) {
		for _, resumed := range []bool{true, false} {
			sid := newSession(t, l)
			first := take(sid, true)
			if fenced, err := l.Renew(ctx, Held{Session: sid, Epoch: first.Epoch, Resumed: resumed}); err != nil || len(fenced) != 0 {
				t.Fatalf("renew: %v, %v", fenced, err)
			}
			expire(t, l, sid, first.Epoch)
			second := take(sid, true)
			if got := crashesOf(t, l, sid, l.revision); second.Suspect == resumed || got != map[bool]int{true: 0, false: 1}[resumed] {
				t.Fatalf("resumed %v: the next lease is a suspect %v with %d deaths", resumed, second.Suspect, got)
			}
		}
	})
	t.Run("suspect not alone", func(t *testing.T) {
		sid := newSession(t, l)
		expire(t, l, sid, take(sid, true).Epoch)
		if _, err := l.AcquireLease(ctx, sid, "driver", false); !errors.Is(err, ErrSuspect) {
			t.Fatalf("a driver with another unmarked lease took a suspect: %v", err)
		}
		if h, err := l.Head(ctx, sid); err != nil || h.Epoch != 1 || crashesOf(t, l, sid, l.revision) != 0 {
			t.Fatalf("the refused acquire changed the session: %+v, %v", h, err)
		}
		if taken := take(sid, true); !taken.Suspect || taken.Epoch != 2 || crashesOf(t, l, sid, l.revision) != 1 {
			t.Fatalf("a driver alone took %+v with %d deaths", taken, crashesOf(t, l, sid, l.revision))
		}
	})
	t.Run("forgotten before a takeover", func(t *testing.T) {
		sid := newSession(t, l)
		first := take(sid, true)
		if err := l.ForgetLostLease(ctx, sid, first.Epoch); err != nil {
			t.Fatal(err)
		}
		expire(t, l, sid, first.Epoch)
		if taken := take(sid, false); taken.Suspect || crashesOf(t, l, sid, l.revision) != 0 {
			t.Fatalf("a lease its live driver lost was charged: %+v", taken)
		}
	})
	t.Run("forgotten after a takeover", func(t *testing.T) {
		sid := newSession(t, l)
		first := take(sid, true)
		expire(t, l, sid, first.Epoch)
		second := take(sid, true)
		expire(t, l, sid, second.Epoch)
		take(sid, true)
		if got := crashesOf(t, l, sid, l.revision); got != 2 {
			t.Fatalf("two unmarked deaths counted %d", got)
		}
		if err := l.ForgetLostLease(ctx, sid, first.Epoch); err != nil {
			t.Fatal(err)
		}
		if got := crashesOf(t, l, sid, l.revision); got != 2 {
			t.Fatalf("forgetting a lease whose charge moved on changed the count to %d", got)
		}
		if err := l.ForgetLostLease(ctx, sid, second.Epoch); err != nil {
			t.Fatal(err)
		}
		if got := crashesOf(t, l, sid, l.revision); got != 1 {
			t.Fatalf("forgetting the last charged lease left %d deaths, want 1", got)
		}
	})
}

// Build 1 uses up its tries; build 2 takes the session, commits a decision and lets go. Build 1
// stays out until an operator releases the session, while a build whose tries were not used up
// starts over on the new history.
func TestAnExhaustedBuildStaysOutAfterAnotherBuildsDecision(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	b1 := openLog(t, time.Minute)
	b1.revision = "build-1"
	b2, b3 := *b1, *b1
	b2.revision, b3.revision = "build-2", "build-3"
	sid := newSession(t, b1)
	die := func(l *PG) error {
		t.Helper()
		epoch, err := l.Acquire(ctx, sid, l.revision)
		if err == nil {
			expire(t, l, sid, epoch)
		}
		return err
	}
	for i := range 5 {
		if err := die(b1); err != nil {
			t.Fatalf("build 1 death %d: %v", i+1, err)
		}
	}
	if _, err := b1.Acquire(ctx, sid, "build-1"); !errors.Is(err, ErrHeld) {
		t.Fatalf("five build-1 deaths did not set the session aside: %v", err)
	}
	for range 2 {
		if err := die(&b3); err != nil {
			t.Fatal(err)
		}
	}
	e2, err := b2.Acquire(ctx, sid, "build-2")
	if err != nil {
		t.Fatalf("build 2 could not take the session: %v", err)
	}
	if got := crashesOf(t, &b3, sid, "build-3"); got != 2 {
		t.Fatalf("build 3 has %d deaths before build 2's decision, want 2", got)
	}
	mustWrite(t, &b2, sid, e2, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	if err := b2.Release(ctx, sid, e2); err != nil {
		t.Fatal(err)
	}
	if _, err := b1.Acquire(ctx, sid, "build-1"); !errors.Is(err, ErrHeld) {
		t.Fatalf("an exhausted build took the session after another build's decision: %v", err)
	}
	for i := range 5 {
		if err := die(&b3); err != nil {
			t.Fatalf("build 3 death %d on the new history: %v", i+1, err)
		}
	}
	if got := crashesOf(t, &b3, sid, "build-3"); got != 4 {
		t.Fatalf("build 3 has %d deaths on the new history, want 4: its old count must start over", got)
	}
	if _, err := b3.Acquire(ctx, sid, "build-3"); !errors.Is(err, ErrHeld) {
		t.Fatalf("build 3's fifth death on the new history did not exhaust it: %v", err)
	}
	listed, err := b1.ListQuarantined(ctx)
	if err != nil || len(listed) != 1 || listed[0].Session != sid || !slices.Equal(listed[0].Builds, []string{"build-1", "build-3"}) {
		t.Fatalf("the exhausted builds are not listed: %+v, %v", listed, err)
	}
	if err := b1.ClearQuarantine(ctx, sid, testOwner, "build 1 fixed"); err != nil {
		t.Fatal(err)
	}
	if _, err := b1.Acquire(ctx, sid, "build-1"); err != nil {
		t.Fatalf("the operator's release did not readmit build 1: %v", err)
	}
}

// A build that found a layout of a later release gives the lease up and stays out of the session,
// with nothing counted, until a reader of that layout commits a driver decision or an operator
// releases the session. Another build, and a fixture's lease, are not kept out.
func TestABuildThatCannotReadStaysOutUntilTheHistoryChanges(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	old := openLog(t, time.Minute)
	old.revision = "old"
	newer := *old
	newer.revision = "newer"
	sid := newSession(t, old)
	meet := func() {
		t.Helper()
		taken, err := old.AcquireLease(ctx, sid, "old", true)
		if err != nil {
			t.Fatalf("the old build could not take the session: %v", err)
		}
		if err := old.ReleaseUnreadable(ctx, sid, taken.Epoch, "seq 2 (future_event): unknown log kind"); err != nil {
			t.Fatal(err)
		}
		if _, err := old.AcquireLease(ctx, sid, "old", true); !errors.Is(err, ErrHeld) {
			t.Fatalf("the old build took again a history it could not read: %v", err)
		}
		h, err := old.Head(ctx, sid)
		if err != nil || h.LeaseOwner != "" || h.FaultCount != 0 || h.QuarantineReason != "" || crashesOf(t, old, sid, "old") != 0 {
			t.Fatalf("an unreadable layout kept the lease or was counted: %+v, %v", h, err)
		}
	}
	meet()
	listed, err := old.ListQuarantined(ctx)
	if err != nil || len(listed) != 1 || !slices.Equal(listed[0].Builds, []string{"old"}) || !strings.Contains(listed[0].Reason, "unknown log kind") {
		t.Fatalf("the build kept out is not listed: %+v, %v", listed, err)
	}
	reader, err := newer.AcquireLease(ctx, sid, "newer", true)
	if err != nil {
		t.Fatalf("a newer build could not take the session: %v", err)
	}
	mustWrite(t, &newer, sid, reader.Epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	if err := newer.Release(ctx, sid, reader.Epoch); err != nil {
		t.Fatal(err)
	}
	meet()
	if err := old.ClearQuarantine(ctx, sid, testOwner, "old build retired"); err != nil {
		t.Fatal(err)
	}
	readmitted, err := old.AcquireLease(ctx, sid, "old", true)
	if err != nil {
		t.Fatalf("the operator's release did not readmit the old build: %v", err)
	}
	if err := old.Release(ctx, sid, readmitted.Epoch); err != nil {
		t.Fatal(err)
	}
	meet()
	if _, err := old.Acquire(ctx, sid, "fixture"); err != nil {
		t.Fatalf("a fixture's lease was kept out: %v", err)
	}
}

func TestLiveLossRetractsFifthExpiryWithoutStoppingTools(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	const execID = "executor"
	sid, start := registeredToolWorkspace(t, l, execID)
	start.CallID = "running"
	acquire := func() int64 {
		t.Helper()
		epoch, err := l.Acquire(ctx, sid, "driver")
		if err != nil {
			t.Fatal(err)
		}
		return epoch
	}
	setup := acquire()
	if _, err := l.Write(ctx, sid, setup,
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{CallID: "running", Turn: 1, Placement: event.PlacementExecutor}),
		mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start)); err != nil {
		t.Fatal(err)
	}
	if err := l.Release(ctx, sid, setup); err != nil {
		t.Fatal(err)
	}
	var last int64
	for range sessionCrashLimit {
		last = acquire()
		expire(t, l, sid, last)
	}
	if _, err := l.Acquire(ctx, sid, "driver"); !errors.Is(err, ErrHeld) {
		t.Fatalf("fifth expiry: %v", err)
	}
	if h, err := l.Head(ctx, sid); err != nil || h.QuarantineReason == "" {
		t.Fatalf("missing hold: %q, %v", h.QuarantineReason, err)
	}
	_, _, promptErr := l.AppendInput(ctx, sid, testOwner, mustEvent(t, event.KindInput, event.AuthorGateway, event.Input{DeliveryID: "held", Wake: true}), AppendOpts{RequireRunnable: true})
	var held *Quarantined
	if !errors.As(promptErr, &held) {
		t.Fatalf("prompt during expiry hold: %v", promptErr)
	}
	if ok, err := l.CanStopToolSession(ctx, sid, last+1); err != nil || ok {
		t.Fatalf("expiry authorized cleanup: %v, %v", ok, err)
	}
	if stops, err := l.ExecutorStops(ctx, execID, uuid.MustParse(start.ExecutorIncarnation)); err != nil || len(stops) != 0 {
		t.Fatalf("unconfirmed expiry stopped tools: %v, %v", stops, err)
	}
	if err := l.ForgetLostLease(ctx, sid, last); err != nil {
		t.Fatal(err)
	}
	if h, err := l.Head(ctx, sid); err != nil || h.QuarantineReason != "" || h.FaultCount != sessionCrashLimit-1 {
		t.Fatalf("retracted hold: %q, count %d, %v", h.QuarantineReason, h.FaultCount, err)
	}
	if err := l.Release(ctx, sid, acquire()); err != nil {
		t.Fatal(err)
	}
}

func TestOldDriverChargeCanBeRetracted(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	for _, stale := range []bool{false, true} {
		sid := newSession(t, l)
		var epoch int64
		for range sessionCrashLimit {
			var err error
			epoch, err = l.Acquire(ctx, sid, "driver")
			if err != nil {
				t.Fatal(err)
			}
			expire(t, l, sid, epoch)
		}
		if _, err := l.Acquire(ctx, sid, "driver"); !errors.Is(err, ErrHeld) {
			t.Fatalf("expiry: %v", err)
		}
		// A prior writer updated crashes and carried forward any earlier marker unchanged.
		if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, pg.Write(`update sessions set quarantined=true, quarantined_at=clock_timestamp(),
 fault_builds=case when $3::boolean then jsonb_set(fault_builds,array[$2::text,'charged_epoch'], '1'::jsonb)
 else fault_builds #- array[$2::text,'charged_epoch'] end where id=$1`, sid, l.revision, stale))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if err := l.ForgetLostLease(ctx, sid, epoch); err != nil {
			t.Fatal(err)
		}
		if h, err := l.Head(ctx, sid); err != nil || h.QuarantineReason != "" || h.FaultCount != sessionCrashLimit-1 {
			t.Fatalf("stale marker %v: %q, count %d, %v", stale, h.QuarantineReason, h.FaultCount, err)
		}
	}
}
