package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// queuedOpenAttestationsLine is the boot's line for the attestations of open runs it queued onto
// Dispatch (workflowRuntime.openUncountedRuns).
const queuedOpenAttestationsLine = "queued the attestations of open runs onto Dispatch"

// The boot sends Dispatch an attestation an earlier release wrote: that release wrote
// task_attestations and queued no attestation_record row, and the boot's step that opens the runs
// an earlier release began (openUncountedRuns) queues one row of that attestation's key and logs
// the count, 1. A second boot, the first boot's row still queued, queues nothing more and logs no
// count. With the boot's call to record.Store.QueueOpenAttestations removed, the first boot queues
// no row and this test fails.
func TestTheBootQueuesTheAttestationAnEarlierReleaseWrote(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, attestationIssue)
	key, generation := attestationIssue.Key, attestationIssue.Generation
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: key, Generation: generation, Source: record.PlanSourceDefault, GivenAt: time.Now().UTC()}
		tasks := []record.PlanTask{
			{Issue: key, Generation: generation, Task: "a", BlockText: "Build the widget.", State: record.TaskPassed},
			{Issue: key, Generation: generation, Task: "c", BlockText: "Test the widget.", Needs: []string{"a"}, State: record.TaskRunning,
				Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: key, Generation: generation, Task: "c", Position: 1, Role: "tester", Type: "testing"},
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		// What an earlier release wrote: the attestation, and no outbox row of it.
		_, err := tx.Exec(ctx, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report)
			values ($1, $2, 'a', 'c', 1, 2, 1, 'implementation-a', 'joined-a', 'pass', '')`, key, int64(generation))
		return err
	}); err != nil {
		t.Fatalf("seed the attestation an earlier release wrote: %v", err)
	}

	logged := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logged, nil))
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, log, workflowtest.Core)
	boot := func(what string) []record.AttestationRecord {
		t.Helper()
		w := &workflowRuntime{pool: pool, records: records, engine: engine, dispatchProject: "LEGION", log: log}
		if err := w.openUncountedRuns(ctx); err != nil {
			t.Fatalf("the %s boot: %v", what, err)
		}
		rows, err := pool.Query(ctx, `select payload from outbox where kind = $1 and issue = $2 order by id`,
			string(record.OutboxKindAttestationRecord), key)
		if err != nil {
			t.Fatalf("read the attestation rows after the %s boot: %v", what, err)
		}
		queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.AttestationRecord, error) {
			var payload []byte
			if err := row.Scan(&payload); err != nil {
				return record.AttestationRecord{}, err
			}
			var queued record.AttestationRecord
			err := json.Unmarshal(payload, &queued)
			return queued, err
		})
		if err != nil {
			t.Fatalf("read the attestation rows after the %s boot: %v", what, err)
		}
		return queued
	}

	first := boot("first")
	if len(first) != 1 || first[0].Generation != generation || first[0].Task != "a" || first[0].Attester != "c" ||
		first[0].Place != 1 || first[0].Verdict != "pass" || first[0].SourceHead != "implementation-a" {
		t.Fatalf("the first boot queued %+v, want the one attestation of a by c's step 1, pass", first)
	}
	lines := loggedMessages(t, logged.String(), queuedOpenAttestationsLine)
	if len(lines) != 1 || lines[0]["count"] != float64(1) {
		t.Fatalf("the first boot logged %v, want one line with count 1", lines)
	}
	if again := boot("second"); len(again) != 1 {
		t.Fatalf("the second boot left %d attestation rows, want the first boot's one alone", len(again))
	}
	if lines := loggedMessages(t, logged.String(), queuedOpenAttestationsLine); len(lines) != 1 {
		t.Fatalf("the two boots logged %d lines, want the first boot's one alone: %v", len(lines), lines)
	}
}
