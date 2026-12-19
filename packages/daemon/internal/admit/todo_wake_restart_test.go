package admit

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A stop after an unlabelled todo event commits, but before its paying pass, must not replace
// that event's wake with a later periodic tick. Boot keeps the first event's issue and due time,
// and ordinary events still take no whole-project read. This proof uses no held-intent API.
func TestAnUnlabelledTodoWakeKeepsItsOriginalDueAcrossAStop(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	registerController(t, pool)
	stopped, reads := passCounted(t, 1)
	now := fixedNow
	stopped.now = func() time.Time { return now }
	applyUnsettled(t, pool, "dispatch", "first-todo", unlabelledTodo("LEGION-FIRST"), engineStub{}, stopped)
	now = fixedNow.Add(5 * time.Second)
	applyUnsettled(t, pool, "dispatch", "second-todo", unlabelledTodo("LEGION-SECOND"), engineStub{}, stopped)
	if reads.live != 0 {
		t.Fatalf("ordinary todo events read the project %d times, want zero", reads.live)
	}

	// The old admission is discarded without settling its pass. Only the database survives.
	booted := quiet(t, 1)
	booted.now = func() time.Time { return fixedNow.Add(10 * time.Second) }
	if owed, paid, _ := booted.OwedPasses(); owed != 0 || paid != 0 {
		t.Fatalf("new admission has owed=%d paid=%d, want 0, 0", owed, paid)
	}
	reconcile(t, pool, booted, nil)
	settleAdmission(t, pool, booted)
	assertControllerNotices(t, pool, []effect{{kind: record.OutboxKindControllerNotice, issue: "LEGION-FIRST",
		payload: record.ControllerNotice{Kind: record.TodoNotice}}})
	var due time.Time
	if err := pool.QueryRow(context.Background(), `select next_at from outbox
		where kind = 'controller_notice' and payload->>'kind' = 'todo'`).Scan(&due); err != nil {
		t.Fatal(err)
	}
	wantDue := fixedNow.Add(30 * time.Second)
	if !due.Equal(wantDue) {
		t.Fatalf("original event's wake is due %s, want %s", due, wantDue)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		for _, at := range []time.Time{wantDue.Add(-time.Microsecond), wantDue} {
			rows, err := record.NewStore().DueRows(context.Background(), tx, testProject, "", record.LaneBoard, nil, at)
			if err != nil {
				t.Fatal(err)
			}
			rows = slices.DeleteFunc(rows, func(row record.OutboxRow) bool { return row.Kind != record.OutboxKindControllerNotice })
			want := 0
			if at.Equal(wantDue) {
				want = 1
			}
			if len(rows) != want {
				t.Fatalf("%d controller wakes are publishable at %s, want %d", len(rows), at, want)
			}
		}
	})
}
