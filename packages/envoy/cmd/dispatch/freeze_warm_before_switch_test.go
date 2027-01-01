//go:build testhooks

package main

import (
	"log/slog"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/hnswfreeze/freezetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
	p := freezeWarmProcess(t, database, step)
	h := freezetest.Harness{DB: database, Record: func(label string, value any) error {
		t.Logf("%s: %+v", label, value)
		return nil
	}}
	if err := h.Warm(ctx, p, "before-switch-baseline"); err != nil {
		t.Fatalf("warm the database from before the switch: %v", err)
	}
	requireFreezeWarmDebt(t, ctx, h, p, freezeWarmDebt{
		name:  "coverage_deltas_before_the_switch",
		id:    "waiting",
		probe: "refs_and_search_queues_empty",
		owe:   oweCoverageDelta,
		clear: clearCoverageDelta,
	})
}
