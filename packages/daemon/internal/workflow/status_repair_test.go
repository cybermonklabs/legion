package workflow

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheStatusRepairQueuesTheStatusWriteTheDaemonLost(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, repairIssue("LEGION-208", "LEGION-208", phase.Implementing, "todo", "todo"), phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})

	applyRefusingNothing(t, pool, testEngine(nil), intake.ControllerTick{})

	assertQueuedStatusWrites(t, pool, statusRow{"LEGION-208", "in_progress", "todo"})
	got := issueRecord(t, pool, "LEGION-208")
	if got.Status != "in_progress" || got.DispatchStatus != "todo" {
		t.Fatalf("the repaired record = %+v, want status in_progress and the todo Dispatch last showed", got)
	}
}

func TestTheStatusRepairWritesThePhasesStatusAndNotTheRecords(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, repairIssue("LEGION-208", "LEGION-208", phase.Reviewing, "in_progress", "in_progress"), phase.Reviewing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})

	applyRefusingNothing(t, pool, testEngine(nil), intake.ControllerTick{})

	assertQueuedStatusWrites(t, pool, statusRow{"LEGION-208", "needs_review", "in_progress"})
}

func TestTheStatusRepairSkipsEveryIssueItsRulesExclude(t *testing.T) {
	t.Parallel()
	lingerUntil := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		seed func(*testing.T, *pgxpool.Pool)
		want []statusRow
	}{
		{name: "an issue of another project", seed: func(t *testing.T, pool *pgxpool.Pool) {
			other := repairIssue("OTHER-1", "OTHER-1", phase.Implementing, "todo", "todo")
			other.Project = "OTHER"
			seedAt(t, pool, other, phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: "OTHER-1", Index: 0})
		}},
		{name: "an issue a person parked, which the daemon no longer works", seed: func(t *testing.T, pool *pgxpool.Pool) {
			seedAt(t, pool, repairIssue("LEGION-208", "LEGION-208", phase.Implementing, "backlog", "backlog"), phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
		}},
		{name: "an issue a merge closed", seed: func(t *testing.T, pool *pgxpool.Pool) {
			seedAt(t, pool, repairIssue("LEGION-208", "LEGION-208", phase.Done, "done", "done"), phase.Done)
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
		}},
		{name: "an issue waiting at admitted", seed: func(t *testing.T, pool *pgxpool.Pool) {
			seedIssue(t, pool, repairIssue("LEGION-208", "LEGION-208", phase.Admitted, "todo", "todo"))
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
		}},
		{name: "an issue held", seed: func(t *testing.T, pool *pgxpool.Pool) {
			held := repairIssue("LEGION-208", "LEGION-208", phase.Held, "in_progress", "todo")
			held.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}
			seedAt(t, pool, held, phase.Held)
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
		}},
		{name: "an issue reopened under a closed record, its root slotted", seed: func(t *testing.T, pool *pgxpool.Pool) {
			seedAt(t, pool, repairIssue("LEGION-208", "LEGION-208", phase.Done, "in_progress", "in_progress"), phase.Done)
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
		}},
		{name: "an issue whose tree the daemon is not running", seed: func(t *testing.T, pool *pgxpool.Pool) {
			seedAt(t, pool, repairIssue("LEGION-208", "LEGION-208", phase.Implementing, "in_progress", "todo"), phase.Implementing)
		}},
		{name: "an issue whose tree's root lingers", seed: func(t *testing.T, pool *pgxpool.Pool) {
			root := repairIssue("LEGION-208", "LEGION-208", phase.Done, "done", "done")
			root.LingerUntil = &lingerUntil
			seedAt(t, pool, root, phase.Done)
			seedAt(t, pool, repairIssue("LEGION-209", "LEGION-208", phase.Implementing, "in_progress", "todo"), phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
		}},
		{name: "an issue whose status write is already queued", seed: func(t *testing.T, pool *pgxpool.Pool) {
			seedAt(t, pool, repairIssue("LEGION-208", "LEGION-208", phase.Implementing, "in_progress", "todo"), phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
			seedOutboxRow(t, pool, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""))
		}, want: []statusRow{{"LEGION-208", "in_progress", "todo"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			tc.seed(t, pool)

			applyRefusingNothing(t, pool, testEngine(nil), intake.ControllerTick{})

			assertQueuedStatusWrites(t, pool, tc.want...)
		})
	}
}

func TestTheStatusRepairSkipsARecordedStatusOutOfTheWorkflow(t *testing.T) {
	t.Parallel()
	for _, shown := range []string{"backlog", "icebox", "triage", "done"} {
		t.Run(shown, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, repairIssue("LEGION-208", "LEGION-208", phase.Implementing, "in_progress", shown), phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})

			applyRefusingNothing(t, pool, testEngine(nil), intake.ControllerTick{})

			assertQueuedStatusWrites(t, pool)
		})
	}
}

func TestTheBootQueuesTheStatusWriteTheDaemonLost(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, repairIssue("LEGION-208", "LEGION-208", phase.Testing, "testing", "in_progress"), phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})

	applyRefusingNothing(t, pool, testEngine(nil), intake.DaemonBooted{Boot: 1})

	assertQueuedStatusWrites(t, pool, statusRow{"LEGION-208", "testing", "in_progress"})
}

// If this test fails because it is brittle, delete it.
func TestTheStatusRepairLeavesAnIssueWhoseAcceptanceIsUnderWay(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, repairIssue("LEGION-208", "LEGION-208", phase.Accepting, "needs_review", "retro"), phase.Accepting)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0})
	var logged bytes.Buffer
	engine := testEngine(slog.New(slog.NewTextHandler(&logged, nil)))
	engine.cfg.IssueLocks = &issuelock.Locks{}

	accepted := engine.cfg.IssueLocks.Accept("LEGION-208")
	applyRefusingNothing(t, pool, engine, intake.ControllerTick{})
	assertQueuedStatusWrites(t, pool)
	if want := `msg="workflow: the status repair ran" trigger=tick queued=0 passedOver=[] pending=[] accepting=[LEGION-208]`; !strings.Contains(logged.String(), want) {
		t.Fatalf("the run under the acceptance logged %q, want a line with %q", logged.String(), want)
	}

	accepted()
	applyRefusingNothing(t, pool, engine, intake.ControllerTick{})
	assertQueuedStatusWrites(t, pool, statusRow{"LEGION-208", "needs_review", "retro"})
}

func repairIssue(key, tree string, at phase.Phase, status, shown string) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree,
		Project: "LEGION", Title: key, Phase: at, Generation: 1, Status: status, DispatchStatus: shown,
		Rank: "U", HandedOver: true, LastDispatchSeq: 1}
}

type statusRow struct{ issue, status, observed string }

func seedOutboxRow(t *testing.T, pool *pgxpool.Pool, issue string, payload record.OutboxPayload) {
	t.Helper()
	row, err := record.NewOutboxRow(issue, payload, time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("build the queued %s row of %s: %v", payload.OutboxKind(), issue, err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().Enqueue(t.Context(), tx, row) })
}

func assertQueuedStatusWrites(t *testing.T, pool *pgxpool.Pool, want ...statusRow) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select issue, payload->>'status', payload->>'observedStatus'
		from outbox where kind = $1 order by id`, string(record.OutboxKindDispatchStatus))
	if err != nil {
		t.Fatalf("read the queued status writes: %v", err)
	}
	defer rows.Close()
	got := []statusRow{}
	for rows.Next() {
		var row statusRow
		if err := rows.Scan(&row.issue, &row.status, &row.observed); err != nil {
			t.Fatalf("scan a queued status write: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the queued status writes: %v", err)
	}
	if !reflect.DeepEqual(got, append([]statusRow{}, want...)) {
		t.Fatalf("queued status writes = %+v, want %+v", got, want)
	}
}

func statusWrites(t *testing.T, pool *pgxpool.Pool, issue string) []record.StatusWrite {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload from outbox where kind = 'dispatch_status' and issue = $1 order by id", issue)
	if err != nil {
		t.Fatalf("read status writes: %v", err)
	}
	defer rows.Close()
	var writes []record.StatusWrite
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan status write: %v", err)
		}
		var write record.StatusWrite
		if err := json.Unmarshal(payload, &write); err != nil {
			t.Fatalf("decode status write %s: %v", payload, err)
		}
		writes = append(writes, write)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate status writes: %v", err)
	}
	return writes
}
