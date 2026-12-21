package workflow

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A return from Dispatch backlog sends Dispatch what the stop left unsaid. The stop drops the
// issue's queued status writes (stopForBacklog), and a version of the plan taken during backlog
// publishes no plan node (afterVersion). The child LEGION-209 stands at testing, its own status
// testing, in a running tree, and its backlog stop has finished. The return (ReturnFromBacklog)
// writes testing over the status Dispatch shows where that is another status of the workflow: the
// in_progress of the write the stop dropped, and a person's todo. Where Dispatch already shows
// testing, it writes no status. In each case it queues one plan node of the child's run.
//
// The faults it catches: a return that writes a status only over todo (the dropped write's case
// then queues none), and a return that queues no plan node (every case then queues none). Both are
// what the workflow did at d47d0a06.
func TestAReturnFromBacklogWritesTheStatusAndThePlanTheStopLeftUnsaid(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, dispatch string
		want           []record.StatusWrite
	}{
		{"the stop dropped the write of testing", "in_progress", []record.StatusWrite{record.OrdinaryStatusWrite("testing", "in_progress", "")}},
		{"a person moved the child to todo", "todo", []record.StatusWrite{record.OrdinaryStatusWrite("testing", "todo", "")}},
		{"Dispatch shows the child's own status", "testing", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := stepEngine(nil)
			stepRoot(t, pool, phase.Implementing)
			child := stepChildRecord("LEGION-209", phase.Testing, nil)
			child.Status, child.DispatchStatus = "testing", tc.dispatch
			seedAt(t, pool, child, phase.Testing)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(t.Context(), `update issues set backlog_at = $2, backlog_stopped = true where key = $1`, child.Key, stepClock)
				return err
			})
			writes, nodes := statusWrites(t, pool, child.Key), planNodeRows(t, pool, child.Key)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				stored, err := record.NewStore().Issue(t.Context(), tx, child.Key)
				if err != nil {
					return err
				}
				if stored == nil || !stored.ReturnsFromBacklog() || stored.Status != "testing" || stored.DispatchStatus != tc.dispatch {
					return fmt.Errorf("premise: %s = %+v, want it at testing, Dispatch showing %s, returning from a finished backlog stop", child.Key, stored, tc.dispatch)
				}
				return engine.ReturnFromBacklog(t.Context(), tx, *stored)
			})

			if got := statusWrites(t, pool, child.Key)[len(writes):]; !reflect.DeepEqual(got, tc.want) && (len(got) != 0 || len(tc.want) != 0) {
				t.Fatalf("the return of %s queued the status writes %+v, want %+v", child.Key, got, tc.want)
			}
			if got := planNodeRows(t, pool, child.Key) - nodes; got != 1 {
				t.Fatalf("the return of %s queued %d plan nodes of its run, want one", child.Key, got)
			}
			if returned := issueOf(t, pool, engine, child.Key); returned.BacklogAt != nil || returned.BacklogStopped {
				t.Fatalf("%s still records its backlog episode after the return: %+v", child.Key, returned)
			}
		})
	}
}

// planNodeRows is how many plan nodes (record.PlanRecord) the outbox holds for issue.
func planNodeRows(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), "select count(*) from outbox where kind = $1 and issue = $2",
		string(record.OutboxKindPlanRecord), issue).Scan(&count); err != nil {
		t.Fatalf("count the plan nodes of %s: %v", issue, err)
	}
	return count
}
