package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

// If this test fails because it is brittle, delete it.
func TestAChangeACrashLeftPendingWakesASubscribedViewOnceTheBootDrains(t *testing.T) {
	t.Parallel()
	rig := newHubRig(t, nil)
	seedLegionProjects(t, rig.handler, "HUB")
	nameLegionDaemon(t, rig.handler, "HUB", "http://legion-hub.internal:13370")
	seedLegionBoard(t, rig.database, "HUB", rig.clock.Now())
	frame := legionView("HUB")
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("b", frame))
	conn.snapshot(t, "b")
	rig.settleConnected(t)

	mark := rig.mark()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into delivery_changes_pending (kind, repo, ref) values ('issue_facts', 'HUB', 'HUB-1')
	`); err != nil {
		t.Fatalf("leave a pending change as a crash between commit and drain leaves it: %v", err)
	}
	time.Sleep(4 * viewQuiet)
	if woken := rig.count(mark, recomputeOfView(t, frame)); woken != 0 {
		t.Fatalf("the Legion board was recomputed %d times before any drain, so this test cannot tell what woke it", woken)
	}

	drained := time.Now()
	moved, err := delivery.DrainPending(t.Context(), rig.database.Pool)
	if err != nil || moved != 1 {
		t.Fatalf("the boot's drain moved %d, %v; want the one pending change", moved, err)
	}
	rig.waitFor(t, mark, "recompute of the Legion board after the boot's drain", recomputeOfView(t, frame))
	woke := time.Since(drained)
	var left int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from delivery_changes_pending`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d changes are still pending after the boot's drain", left)
	}
	t.Logf("the pending change woke nothing until the boot's drain moved it; the board's recompute began %s after the drain (the hub waits %s of quiet before a recompute)",
		woke.Round(time.Millisecond), viewQuiet)
}

func TestTheHubDrainsBeforeItReadsTheLog(t *testing.T) {
	t.Parallel()
	rig := newHubRig(t, func(hub *deliveryHub) {
		hub.dial = func(context.Context) (*pgx.Conn, error) { return nil, context.DeadlineExceeded }
	})
	seedLegionProjects(t, rig.handler, "HUB")
	nameLegionDaemon(t, rig.handler, "HUB", "http://legion-hub.internal:13370")
	now := rig.clock.Now()
	seedLegionBoard(t, rig.database, "HUB", now)

	frame := legionView("HUB")
	conn := newFakeLiveConn()
	rig.hub.Subscribe(conn, subscribeFrame("b", frame))
	conn.snapshot(t, "b")
	rig.settle(t)

	workedAt := now.Add(-5 * time.Hour)
	writeIssueFacts(t, rig.database, "HUB", "HUB-4", "HUB-3", workedAt, workedAt.Add(time.Hour), nil)
	var pending, logged int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select (select count(*) from delivery_changes_pending where kind = 'issue_facts' and repo = 'HUB' and ref = 'HUB-4'),
		       (select count(*) from delivery_changes where kind = 'issue_facts' and repo = 'HUB' and ref = 'HUB-4')
	`).Scan(&pending, &logged); err != nil {
		t.Fatalf("count pending and logged changes before the hub wakes: %v", err)
	}
	if pending != 1 || logged != 0 {
		t.Fatalf("before the hub wakes: %d pending and %d logged for HUB-4, want 1 pending and 0 logged", pending, logged)
	}

	mark := rig.mark()
	rig.hub.catchUpNow()

	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from delivery_changes_pending`).Scan(&pending); err != nil {
		t.Fatalf("count pending changes after the hub woke: %v", err)
	}
	if pending != 0 {
		t.Fatalf("%d changes are still pending after the hub woke to read the log: the hub did not drain the outbox first", pending)
	}
	rig.waitFor(t, mark, "recompute of the Legion board after the hub drained the outbox", recomputeOfView(t, frame))
	t.Log("the hub drained the pending issue_facts change before reading the log and recomputed the subscribed legion view")
}
