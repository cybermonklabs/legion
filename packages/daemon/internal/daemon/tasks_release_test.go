package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var leftInReviewing = leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "reviewer"}, place: 2}

// The release before left task a at its review, step 2, and the issue's branch and its pull request
// moved on after the implementer handed off. The review the import keeps starts at the head the
// implementer handed off, never at the branch's tip.
func TestALeftReviewStartsAtTheHandoffHeadAfterTheBranchMovedOn(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), leftInReviewing)
	branch := claim.IssueBranch(r.key)
	handoff := r.repo.Head(t, branch)
	tip := r.repo.Commit(t, branch, map[string]string{r.key + "-later.txt": "pushed after the handoff\n"}, r.key+": a commit after the handoff")
	if tip == handoff {
		t.Fatalf("the commit after the handoff of %s is the handoff head %s", r.key, handoff)
	}
	for _, statement := range []string{
		`update pull_requests set head_sha = $2 where issue = $1`,
		`update task_workflow_imports set legacy = jsonb_set(legacy, '{pull_requests,0,head_sha}', to_jsonb($2::text)) where issue = $1`,
	} {
		if tag, err := r.st.Pool().Exec(context.Background(), statement, r.key, tip); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("move the pull request of %s to %s: %d rows, %v", r.key, tip, tag.RowsAffected(), err)
		}
	}
	r.boot()
	r.meet(claim.RoleArchitect)
	r.resumedInItsSession(claim.RoleArchitect)
	r.meet(claim.RoleReviewer)
	r.resumedInItsSession(claim.RoleReviewer)
	r.resumedStep("the review of " + r.key)
	r.wentOnFromItsStep(r.token(claim.RoleReviewer))
	if text := r.walked[0].text; !strings.Contains(text, "Use "+liveRepo+" at revision "+handoff+".") || strings.Contains(text, tip) {
		t.Fatalf("the review of %s is told %q, want the revision %s that the implementer handed off and not the branch's tip %s", r.key, text, handoff, tip)
	}
}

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
