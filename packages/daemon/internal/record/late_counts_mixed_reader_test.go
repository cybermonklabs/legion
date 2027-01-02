package record_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const retiredLateCountReader = "d658a5ab9084272531925cda889ef6e3919fbc56:packages/daemon/internal/record/late_counts.go"
const retiredLateCountBound = 10 * time.Minute

const retiredLateCountExpirySQL = `delete from step_late_counts where project = $1 and kept_at < now() - make_interval(secs => $2) returning count`

const retiredLateCountReadySQL = `select pending.count from step_late_counts pending
		where pending.project = $1 and exists (
			select 1 from claim_launches launch where launch.claim = pending.agent
			and launch.generation = any(pending.awaits) and launch.final is not null
		) order by pending.id for update`

const retiredLateCountDeleteSQL = `delete from step_late_counts where id = $1`

func TestBoundaryLateCountSurvivesRetiredReader(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		clockAdvance time.Duration
	}{
		{name: "matching_final"},
		{name: "past_retired_expiry", clockAdvance: 11 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := migratedStore(t)
			records := record.NewStore()
			count, _, _ := mixedReaderLateCount()

			inTx(t, st, func(tx pgx.Tx) {
			})
			inTx(t, st, func(tx pgx.Tx) {
			})
			assertMixedReaderCountState(t, st, count, true, 0)

			inTx(t, st, func(tx pgx.Tx) {
				must(t, sweepRetiredLateCounts(ctx, tx, count.Project, tc.clockAdvance))
			})
			assertMixedReaderCountState(t, st, count, true, 0)

			_ = workflow.New(records, workflow.Config{Project: count.Project}, nil,
				func(record.Store, *workflow.Engine) workflow.CoreEvents { return nil })
			for range 2 {
				assertMixedReaderCountState(t, st, count, false, 1)
			}
		})
	}
}

func TestRetiredLateCountQueriesFindLegacyRows(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	_ = record.NewStore()
	count, _, _ := mixedReaderLateCount()
	count.EndBoundary = time.Time{}
	inTx(t, st, func(tx pgx.Tx) {
	})
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := tx.Query(ctx, retiredLateCountReadySQL, count.Project)
		must(t, err)
		decoded, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
		must(t, err)
		if len(decoded) != 0 {
			t.Fatalf("%s ready query returned %d legacy rows before the final committed", retiredLateCountReader, len(decoded))
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := tx.Query(ctx, retiredLateCountReadySQL, count.Project)
		must(t, err)
		checkRetiredQueriesFindLegacyCount(t, rows, count.Record.ID)
	})
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := tx.Query(ctx, retiredLateCountExpirySQL, count.Project, (retiredLateCountBound - 11*time.Minute).Seconds())
		must(t, err)
		checkRetiredQueriesFindLegacyCount(t, rows, count.Record.ID)
	})
	assertMixedReaderCountState(t, st, count, false, 0)
}

func TestUpgradeCountsOnlyAFinalCoveredByTheRetainedStepEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		keepEnd      bool
		otherRun     bool
		conflict     bool
		laterCalls   bool
		afterEnd     bool
		otherLaunch  bool
		missingFinal bool
		wantWrites   int
	}{
		{name: "exact prior step end and launch", keepEnd: true, wantWrites: 1},
		{name: "end record missing"},
		{name: "end record from another run", keepEnd: true, otherRun: true},
		{name: "conflicting ends for the same step", keepEnd: true, conflict: true},
		{name: "final contains later calls", keepEnd: true, laterCalls: true},
		{name: "final arrives a nanosecond after the boundary without coverage", keepEnd: true, afterEnd: true},
		{name: "only the replacement has a final", keepEnd: true, otherLaunch: true},
		{name: "no launch has a final", keepEnd: true, missingFinal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, st := t.Context(), migratedStore(t)
			records := record.NewStore()
			count, key, final := mixedReaderLateCount()
			end := count.EndBoundary
			end = end.Add(600 * time.Nanosecond)
			final.At, final.StableSince = end.Add(-time.Nanosecond), time.Time{}
			count.EndBoundary = time.Time{}
			count.StartedAt = end.Add(-10 * time.Second)
			inTx(t, st, func(tx pgx.Tx) {
				if tc.keepEnd {
					ended := count.Record
					ended.StartedAt, ended.EndedAt = &count.StartedAt, &end
					if tc.otherRun {
						ended.Generation++
					}
					row, err := record.NewOutboxRow(count.Issue, ended, end)
					must(t, err)
					must(t, records.Enqueue(ctx, tx, row))
					if tc.conflict {
						ended.EndedAt = new(end.Add(time.Second))
						other, err := record.NewOutboxRow(count.Issue, ended, end)
						must(t, err)
						must(t, records.Enqueue(ctx, tx, other))
					}
				}
			})
			if tc.laterCalls {
				final.StableSince = end.Add(time.Second)
				final.At = end.Add(2 * time.Second)
				final.Totals.Counts[0].Calls++
			}
			if tc.afterEnd {
				final.At = end.Add(time.Nanosecond)
				final.Totals.Counts[0].Calls++
			}
			if tc.otherLaunch {
				key.Generation++
			}
			if !tc.missingFinal {
				inTx(t, st, func(tx pgx.Tx) {
				})
			}
			assertMixedReaderCountState(t, st, count, true, 0)
			for range 2 {
				_ = workflow.New(records, workflow.Config{Project: count.Project}, nil,
					func(record.Store, *workflow.Engine) workflow.CoreEvents { return nil })
				assertMixedReaderCountState(t, st, count, tc.otherLaunch || tc.missingFinal, tc.wantWrites)
			}
		})
	}
}

type retiredLateCount struct {
	Record record.StepRecord `json:"record"`
	Awaits []struct {
		Span       int    `json:"span"`
		Generation uint64 `json:"generation"`
	} `json:"awaits"`
}

func checkRetiredQueriesFindLegacyCount(t *testing.T, rows pgx.Rows, id string) {
	t.Helper()
	counts, err := pgx.CollectRows(rows, pgx.RowTo[retiredLateCount])
	must(t, err)
	if len(counts) != 1 || counts[0].Record.ID != id || len(counts[0].Awaits) != 1 || counts[0].Awaits[0].Generation != 2 {
		t.Fatalf("%s returned %+v, want one legacy row %s awaiting generation 2", retiredLateCountReader, counts, id)
	}
}

func sweepRetiredLateCounts(ctx context.Context, tx pgx.Tx, project string, clockAdvance time.Duration) error {
	rows, err := tx.Query(ctx, retiredLateCountExpirySQL, project, (retiredLateCountBound - clockAdvance).Seconds())
	if err != nil {
		return err
	}
	if _, err := pgx.CollectRows(rows, pgx.RowTo[retiredLateCount]); err != nil {
		return err
	}
	rows, err = tx.Query(ctx, retiredLateCountReadySQL, project)
	if err != nil {
		return err
	}
	counts, err := pgx.CollectRows(rows, pgx.RowTo[retiredLateCount])
	if err != nil {
		return err
	}
	for _, count := range counts {
		if len(count.Awaits) != 0 || len(count.Spans) != 1 || count.Spans[0].End != nil {
			return fmt.Errorf("retired reader fixture must have no decoded awaits and one open span: %+v", count)
		}
		if _, err := tx.Exec(ctx, retiredLateCountDeleteSQL, count.Record.ID); err != nil {
			return err
		}
	}
	return nil
}
