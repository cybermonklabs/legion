package daemon

import (
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// queuedOpenAttestationsLine is the boot's line for the attestations of open runs it queued onto
// Dispatch (workflowRuntime.openUncountedRuns).
const queuedOpenAttestationsLine = "queued the attestations of open runs onto Dispatch"

// The boot sends Dispatch again an attestation whose queued row has gone: the boot's step that
// opens the runs an earlier release began (openUncountedRuns) queues one row of that attestation's
// key and logs the count, 1. A row that names no step record, as an earlier release wrote it, stays
// local, since Dispatch cannot take it. A second boot, the first boot's row still queued, queues
// nothing more and logs no count. With the boot's call to record.Store.QueueOpenAttestations
// removed, the first boot queues no row and this test fails.
func TestTheBootQueuesAgainAnAttestationThatNamesItsRun(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, attestationIssue)
	key, generation := attestationIssue.Key, attestationIssue.Generation
	// Two attestations on the issue's default plan, which putOutboxIssue stored, its task's steps 3
	// and 4 attesting the task, and no outbox row of either: step 3's names its run, step 4's none.
	if _, err := pool.Exec(ctx, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report, step_id)
		values ($1, $2, 'default', 'default', 3, 2, 1, 'implementation-a', 'joined-a', 'pass', '', '0b5e5a3e-8a43-4d2c-9a4e-3f1d1d2a7b10'),
			($1, $2, 'default', 'default', 4, 2, 1, 'implementation-a', 'joined-a', 'pass', '', '')`, key, int64(generation)); err != nil {
		t.Fatalf("seed the attestations: %v", err)
	}

	logged := &logtest.Buffer{}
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
	if len(first) != 1 || first[0].Generation != generation || first[0].Task != "default" || first[0].Attester != "default" ||
		first[0].Place != 3 || first[0].Verdict != "pass" || first[0].SourceHead != "implementation-a" {
		t.Fatalf("the first boot queued %+v, want the one attestation of default by its step 3, pass", first)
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
