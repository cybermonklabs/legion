package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

var leftInReviewing = leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "reviewer"}, place: 2}

func (r *leftIssueRig) branchOfTheTaskIsTheIssues() {
	r.t.Helper()
	var stored *record.StoredPlan
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = r.records.Plan(ctx, tx, r.key, 1)
		return err
	}); err != nil {
		r.t.Fatalf("read the plan of %s: %v", r.key, err)
	}
	if stored == nil {
		r.t.Fatalf("the store holds no plan of %s after the migration", r.key)
	}
	task, ok := stored.TaskOf(r.left.task)
	if !ok {
		r.t.Fatalf("the plan of %s holds no task %s after the migration", r.key, r.left.task)
	}
	if task.Branch != "" || task.BranchOf(r.key) != claim.IssueBranch(r.key) {
		r.t.Fatalf("task %s of %s holds the branch %q and works on %s, want no branch of its own and the issue's, %s",
			r.left.task, r.key, task.Branch, task.BranchOf(r.key), claim.IssueBranch(r.key))
	}
}
