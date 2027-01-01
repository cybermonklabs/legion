package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestLegionSeedKeepsTheLastChangeThroughLateAndRepeatedRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `drop trigger if exists legion_observations_current on legion_observations`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ALPHA', 'Alpha', 'alice@d.example')`); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	phase := func(minute int, value string) legionseed.Observation {
		return legionseed.Observation{Issue: "ALPHA-1", Field: legion.FieldPhase, Value: value, At: start.Add(time.Duration(minute) * time.Minute)}
	}
	for _, rows := range [][]legionseed.Observation{
		{phase(3, `"reviewing"`), phase(1, `"testing"`), phase(2, `"reviewing"`)},
		{phase(4, `"reviewing"`)},
		{phase(0, `"planning"`)},
	} {
		if err := writeLegionBatch(ctx, tx, "ALPHA", rows); err != nil {
			t.Fatal(err)
		}
	}
	var value string
	var observed, changed time.Time
	var history int
	if err := tx.QueryRow(ctx, `
		select value::text, observed_at, changed_at,
			(select count(*) from legion_observations where issue_key = 'ALPHA-1')
		from legion_current where issue_key = 'ALPHA-1' and field = 'phase'
	`).Scan(&value, &observed, &changed, &history); err != nil {
		t.Fatal(err)
	}
	if history != 5 || value != `"reviewing"` || !observed.Equal(start.Add(4*time.Minute)) || !changed.Equal(start.Add(2*time.Minute)) {
		t.Errorf("got %d rows, phase %s observed %s and changed %s, want 5 rows and reviewing at minutes 4 and 2", history, value, observed, changed)
	}
}
