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
	first := acquire()
	fault(first, 0)
	fault(first, 0)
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
	fault(second, 0)
	check(1, false) // Neither the stale epoch nor the stale history changed the count.
	fault(second, head)
	check(1, false) // A new head starts a new count at one.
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
	// The first sweep emits before it reads this commit's notification.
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
