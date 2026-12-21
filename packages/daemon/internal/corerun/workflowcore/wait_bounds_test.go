package workflowcore_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The loader gives the core its pending bounds (State.WaitBounds) from the testing_wait_bound rows
// the outbox holds. A tester's report on test record serial 3 whose states the record does not hold
// waits for the fence, so its move writes the row, and the next load holds that report's wait. The
// bound's fact, applied as the daemon's outbox applies it (intake.ApplyFact under the outbox source
// and the row's own event id, record.TestingWaitBoundEventID), marks the row's event processed, and
// the next load leaves the wait out though the row stays queued until its finish.
func TestTheLoaderHoldsAWaitsBoundUntilItsFactIsApplied(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	report := testerFail(t, r)
	report.Serial, report.SerialKnown = 3, true
	r.apply(report.Key, workflow.NewReport(0, report))

	type queued struct {
		id      int64
		payload []byte
	}
	var rows []queued
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		found, err := tx.Query(ctx, `select id, payload from outbox where issue = $1 and kind = $2 order by id`, issueKey, string(record.OutboxKindTestingWaitBound))
		if err != nil {
			return err
		}
		defer found.Close()
		for found.Next() {
			var row queued
			if err := found.Scan(&row.id, &row.payload); err != nil {
				return err
			}
			rows = append(rows, row)
		}
		return found.Err()
	})
	if len(rows) != 1 {
		t.Fatalf("the report that waits for the fence queued %d testing_wait_bound rows, want one", len(rows))
	}
	var bound record.TestingWaitBound
	if err := json.Unmarshal(rows[0].payload, &bound); err != nil {
		t.Fatalf("decode the bound's row: %v", err)
	}
	tester := runOf(t, r.load(workflow.Event{}), "tester")
	want := []workflow.TestingWait{{Task: "default", Entry: tester.Entry, Completed: workflowcore.TimeOf(bound.CompletedAt), Record: "rec-test", Serial: 3,
		Tested: "c3"}}
	if got := r.load(workflow.Event{}).WaitBounds; !reflect.DeepEqual(got, want) {
		t.Fatalf("the load after the report holds the pending bounds %+v, want the report's one wait %+v", got, want)
	}

	records := record.NewStore()
	flow := engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core)
	if result, err := intake.ApplyFact(t.Context(), r.facts, "outbox", record.TestingWaitBoundEventID(issueKey, rows[0].id),
		intake.TestingWaitBound{Issue: issueKey, Row: rows[0].id, Wait: bound.TestingWait}, flow); err != nil || result.Refusal != nil {
		t.Fatalf("apply the bound's fact: %+v, %v", result.Refusal, err)
	}
	if got := r.load(workflow.Event{}).WaitBounds; len(got) != 0 {
		t.Fatalf("the load after the bound's fact holds the pending bounds %+v, want none: the fired bound left the core", got)
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = $2`, issueKey, string(record.OutboxKindTestingWaitBound)); n != 1 {
		t.Fatalf("testing_wait_bound rows after the bound's fact = %d, want the one row still queued until its finish", n)
	}
}
