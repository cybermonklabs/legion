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

// pendingBounds is a rig whose tester reported on test record serial 3, whose states the record does
// not hold, so the report waits for the fence and its move queued a testing_wait_bound row; two more
// such rows, written straight to the outbox, follow it. It gives the report, the report's row and
// its decoded payload, and the wait of each row as the core reads it, in row order.
func pendingBounds(t *testing.T) (*rig, workflow.Report, int64, record.TestingWaitBound, []workflow.TestingWait) {
	t.Helper()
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
	waits := []workflow.TestingWait{{Task: "default", Entry: tester.Entry, Completed: workflowcore.TimeOf(bound.CompletedAt), Record: "rec-test",
		Serial: 3, Tested: "c3"}}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		for serial := int64(4); serial <= 5; serial++ {
			stored := bound.TestingWait
			stored.Serial = serial
			row, err := record.NewOutboxRow(issueKey, record.TestingWaitBound{TestingWait: stored}, epoch.Add(time.Hour))
			if err != nil {
				return err
			}
			if _, err := record.NewStore().EnqueueID(ctx, tx, row); err != nil {
				return err
			}
			wait := waits[0]
			wait.Serial = serial
			waits = append(waits, wait)
		}
		return nil
	})
	return r, report, rows[0].id, bound, waits
}

// The loader gives the core its pending bounds (State.WaitBounds) from the testing_wait_bound rows
// the outbox holds, at a report and at a testing event, the events that ask and drop a bound: each
// load holds the wait of every row in row order. The report's bound fact, applied as the daemon's
// outbox applies it (intake.ApplyFact under the outbox source and the row's own event id,
// record.TestingWaitBoundEventID), marks its row's event processed, and the next loads leave that
// wait out, though its row stays queued until its finish, and keep the other two.
func TestTheLoaderHoldsAWaitsBoundUntilItsFactIsApplied(t *testing.T) {
	t.Parallel()
	r, report, id, bound, waits := pendingBounds(t)
	events := []workflow.Event{workflow.NewReport(0, report), workflow.NewTesting(0, workflow.CauseWaitBound, waits[0])}
	for _, e := range events {
		if got := r.load(e).WaitBounds; !reflect.DeepEqual(got, waits) {
			t.Fatalf("the load for a %s event holds the pending bounds %+v, want the wait of each of the three rows in row order %+v", e.Kind, got, waits)
		}
	}

	records := record.NewStore()
	flow := engine.New(records, engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core)
	if result, err := intake.ApplyFact(t.Context(), r.facts, "outbox", record.TestingWaitBoundEventID(issueKey, id),
		intake.TestingWaitBound{Issue: issueKey, Row: id, Wait: bound.TestingWait}, flow); err != nil || result.Refusal != nil {
		t.Fatalf("apply the bound's fact: %+v, %v", result.Refusal, err)
	}
	for _, e := range events {
		if got := r.load(e).WaitBounds; !reflect.DeepEqual(got, waits[1:]) {
			t.Fatalf("the load for a %s event after the report's bound fact holds the pending bounds %+v, want the other two rows' %+v: the fired bound left the core",
				e.Kind, got, waits[1:])
		}
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = $2`, issueKey, string(record.OutboxKindTestingWaitBound)); n != 3 {
		t.Fatalf("testing_wait_bound rows after the bound's fact = %d, want all three still queued until their finish", n)
	}
}

// Only a report asks a bound and only a testing event drops one, so the load for any other event
// holds no pending bound while three rows are pending. The control is the load for a testing event,
// which holds all three.
func TestTheLoaderReadsNoPendingBoundForAnEventThatNeitherAsksNorDropsOne(t *testing.T) {
	t.Parallel()
	r, _, _, _, waits := pendingBounds(t)
	if got := r.load(workflow.NewTesting(0, workflow.CauseWaitBound, waits[0])).WaitBounds; !reflect.DeepEqual(got, waits) {
		t.Fatalf("the load for a testing event holds the pending bounds %+v, want the three rows' %+v: the case's control", got, waits)
	}
	for _, kind := range []workflow.EventKind{workflow.EventDelivered, workflow.EventWorkPoint, workflow.EventSettle, workflow.EventSettleStart,
		workflow.EventAgentAvailable, workflow.EventAwaitAgent, workflow.EventPullRequest} {
		if got := r.load(workflow.Event{Kind: kind}).WaitBounds; len(got) != 0 {
			t.Errorf("the load for a %s event holds the pending bounds %+v, want none", kind, got)
		}
	}
}
