package workflowcore_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// Reload owes what the issue's obligation table holds open, not what core_effects keeps: the kept
// owe_task is only the owed task's detail (its claim). An obligation the table no longer holds is
// owed by nobody, even with its detail still kept.
func TestReloadOwesOnlyWhatTheObligationTableHolds(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	first := workflowEffects(r.apply(report.Key, workflow.NewReport(0, report)).Effects)
	if len(first) == 0 || first[0].Kind != workflow.EffectOweTask {
		t.Fatalf("the report's effects = %+v, want an owed task first", first)
	}
	owe := first[0]
	want := []workflow.Owed{{Effect: owe.ID, Claim: owe.Owe.Claim, Task: "default", Place: 2, Role: "implementer", Entry: 1}}
	if owed := r.load(workflow.NewRestart(0)).Owed; !reflect.DeepEqual(owed, want) {
		t.Fatalf("with the obligation open the issue owes %+v, want %+v", owed, want)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update core_issue_tables set state = jsonb_set(state, '{Entries}', '[]'::jsonb)
			where core = 'workflow' and project = 'LEGION' and issue = $1`, issueKey)
		return err
	})
	if kept := r.keptIDs(); len(kept) != 1 || kept[0] != owe.ID {
		t.Fatalf("kept effects = %v, want the owed task's detail %d still kept: the case's premise", kept, owe.ID)
	}
	if owed := r.load(workflow.NewRestart(0)).Owed; owed != nil {
		t.Fatalf("with the obligation gone from the table the issue owes %+v, want nothing", owed)
	}
}
