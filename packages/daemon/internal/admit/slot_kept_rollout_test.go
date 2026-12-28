package admit

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func earlierSlotAdmission(cap int) *Admission {
	rule := ruleWith(record.MainRule.Name, func(rule *record.SlotRule) {
		rule.KeepsSlotIn = slices.DeleteFunc(rule.KeepsSlotIn, record.PastReviewSlotPhase)
		rule.BindsPastReview = false
	})
	clock := func() time.Time { return fixedNow }
	log := silent()
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: clock, SlotRule: rule}, log, workflowtest.Core)
	admission := New(records, engine, cap, testProject, log)
	admission.now = clock
	return admission
}

func retryKeptStart(t *testing.T, pool *pgxpool.Pool, id int64) {
	t.Helper()
	row, claimed := keptClaim(t, pool, id)
	if !claimed {
		t.Fatalf("could not claim start %d to schedule its retry", id)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().RetryOutbox(t.Context(), tx, id, row.LeaseToken, fixedNow, "retry the delivery", nil); err != nil {
			t.Fatalf("schedule the retry of start %d: %v", id, err)
		}
	})
}

type slotRollbackRow struct {
	id                             int64
	issue, kind, task, phase, mark string
	attempts                       int
	nextAt                         time.Time
	lastError                      string
}

func slotRollbackRows(t *testing.T, pool *pgxpool.Pool) []slotRollbackRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select id, issue, kind, coalesce(payload->>'task', ''),
		coalesce(payload->>'phase', ''), coalesce(payload->>'needsSlot', ''), attempts, next_at, last_error
		from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []slotRollbackRow
	for rows.Next() {
		var row slotRollbackRow
		if err := rows.Scan(&row.id, &row.issue, &row.kind, &row.task, &row.phase, &row.mark, &row.attempts, &row.nextAt, &row.lastError); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}
