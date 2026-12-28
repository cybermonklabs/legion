package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

var leftInReviewing = leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "reviewer"}, place: 2}

func TestAnIssueOfTheReleaseBeforeKeepsItsBranchAndItsCopy(t *testing.T) {
	t.Parallel()
	r := newLeftIssueRig(t, leftInReviewing)
	reviewer := r.meet(claim.RoleReviewer)
	r.meet(claim.RoleArchitect)
	r.resumedInItsSession(claim.RoleArchitect)
	r.resumedInItsSession(claim.RoleReviewer)
	r.branchOfTheTaskIsTheIssues()
	pull := r.number

	r.walkOn(nil)

	var phases []string
	for _, step := range r.walked {
		phases = append(phases, step.phase)
	}
	if want := []string{string(phase.Reviewing), string(phase.Retro), string(phase.Merging)}; !slices.Equal(phases, want) {
		t.Fatalf("the walk took the steps %v of task a after the boot, want %v: the review it stood at, which its approval moved on to the retro, and the merge", phases, want)
	}
	if review := r.walked[0]; review.token != reviewer.token || review.session != r.sessions[claim.RoleReviewer] || review.place != 2 {
		t.Fatalf("the review of task a, step %d, was taken by %s in session %s, want step 2 by %s in the session the release before recorded, %s",
			review.place, review.token, review.session, reviewer.token, r.sessions[claim.RoleReviewer])
	}
	r.onTheIssuesCopy()
	pulls := r.repo.PullRequests()
	if len(pulls) != 1 || pulls[0].Number != pull || pulls[0].Head != claim.IssueBranch(r.key) {
		t.Fatalf("GitHub holds the pull requests %+v, want the one the release before opened, #%d on %s", pulls, pull, claim.IssueBranch(r.key))
	}
	r.githubMu.Lock()
	_, merged := r.merged[pull]
	r.githubMu.Unlock()
	if !merged {
		t.Fatalf("the walk merged no pull request #%d, the one the release before opened", pull)
	}
	r.resumedInItsSession(claim.RoleArchitect)
	r.resumedInItsSession(claim.RoleReviewer)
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
