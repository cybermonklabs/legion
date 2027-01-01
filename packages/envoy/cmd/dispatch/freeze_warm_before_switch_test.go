//go:build testhooks

package main

import (
	"context"
	"log/slog"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze/freezetest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The removal locks the deltas as well as the switch before Warm reads, so a read that does not wait
// for the switch waits for the deltas instead, and fails once the commit has taken their table away.
func TestFreezeWarmWaitsForCoverageDeltasBeforeTheSwitch(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `with seeded as (update refs_one_source_seed_cursor set done_at = now()),
			repaired as (update embedding_window_membership_repair set writers_drained_at = now(), seed_kind = 4, completed_at = now())
		insert into text_tree_rebuild (version, through, done) values ($1, now(), true)`, pmdoc.DisplayTreeVersionNow()); err != nil {
		t.Fatalf("record the passes over the empty database: %v", err)
	}
	step := docs.NewDecisionStep(database, "c0ffee", slog.New(slog.DiscardHandler))
	if err := step.Boot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := step.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	p, _, _ := registerFreezeWarmHandler(t, ctx, database, step, "")
	h := freezetest.Harness{DB: database, Record: func(label string, value any) error {
		t.Logf("%s: %+v", label, value)
		return nil
	}}
	if _, err := h.Warm(ctx, p, "before-switch-baseline"); err != nil {
		t.Fatalf("warm the database from before the switch: %v", err)
	}
	requireFreezeWarmDebt(t, ctx, h, p, freezeWarmDebt{
		name:  "coverage_deltas_before_the_switch",
		id:    "waiting",
		probe: "refs_and_search_queues_empty",
		owe:   oweCoverageDelta,
		clear: clearCoverageDelta,
	})

	single := h
	single.DB = storetest.SingleConnection(t, database)
	var backend uint32
	if err := single.DB.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatalf("read the backend of Warm's one connection: %v", err)
	}
	warm := func(label string) <-chan error {
		ended := make(chan error, 1)
		go func() {
			_, err := single.Warm(ctx, p, label)
			ended <- err
		}()
		return ended
	}

	deltas := coverageHold(t, database, "search_coverage_deltas")
	reading := warm("read-ahead-of-the-removal")
	if err, early := storetest.WaitForQueuedBehind(t, deltas, backend, reading); early {
		t.Fatalf("Warm answered %v without reading the deltas of the older upkeep, which stands", err)
	}
	err := pgx.BeginFunc(ctx, database.Pool, func(removal pgx.Tx) error {
		_, err := removal.Exec(ctx, `lock table search_upkeep_switched in exclusive mode nowait`)
		return err
	})
	if !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Errorf("a removal's lock of the switch answered %v while Warm was reading the deltas, want it refused until that read ends", err)
	}
	endHold(t, deltas)
	if err := testwait.Receive(t, "Warm to end once it could read the deltas", reading); err != nil {
		t.Fatalf("Warm ahead of the removal: %v", err)
	}

	removal, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the removal: %v", err)
	}
	t.Cleanup(func() { _ = removal.Rollback(context.Background()) })
	remove := func(sql string) {
		t.Helper()
		if _, err := removal.Exec(ctx, sql); err != nil {
			t.Fatalf("remove the older upkeep: %v", err)
		}
	}
	remove(`lock table search_upkeep_switched in exclusive mode`)
	remove(`lock table search_coverage_deltas in access exclusive mode`)
	waiting := warm("read-behind-the-removal")
	if err, early := storetest.WaitForQueuedBehind(t, removal, backend, waiting); early {
		t.Fatalf("Warm answered %v without waiting for the removal", err)
	}
	remove(`update search_upkeep_state set marking = true, activated_at = now() where id`)
	remove(kepttriggers.DropSQL)
	if err := removal.Commit(ctx); err != nil {
		t.Fatalf("commit the removal: %v", err)
	}
	if err := testwait.Receive(t, "Warm to end once the removal it waited for committed", waiting); err != nil {
		t.Fatalf("Warm behind the removal: %v", err)
	}
	if _, err := h.Warm(ctx, p, "after-the-removal"); err != nil {
		t.Fatalf("Warm after the removal: %v", err)
	}
}
