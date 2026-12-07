// The whole-daemon test of an issue of the release before this slice, in reviewing on a plan of one
// task (check p9-upgrade-tasks, v-upgrade-tasks; plan row 7 of part P9), on the rig of an issue the
// release before left (leftIssueRig, tasks_release_rig_test.go).
package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// leftInReviewing is the issue of check p9-upgrade-tasks as the release before left it: one task, a,
// `implementer reviewer`, standing at its review, its owner's plan at version 1. tasks.sh's joined
// case continues the same issue on its run (joined-old-one-task, tasks_joined_live_test.go).
var leftInReviewing = leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "reviewer"}, place: 2}

// Check p9-upgrade-tasks (v-upgrade-tasks). This release boots on a store the release before the
// slice wrote, with plain SQL in that release's columns, holding an issue in reviewing on a plan
// of one task, a, `implementer reviewer`, standing at its review, with its branch legion/<KEY>, its
// open pull request at the head its implementer pushed, and the claims of its architect and its
// reviewer, each with the session that release recorded.
//
// The daemon resumes both claims in their sessions: the boot's first launch of each is a Resume
// of the session file the release before recorded, and the daemon holds each claim in that
// session, at the boot and at the walk's end (resumedInItsSession). The one task works on the
// branch of the issue: the task's row holds no branch of its own and reads legion/<KEY>
// (branchOfTheTaskIsTheIssues), in the working copy of the issue: each step's task names
// legion/<KEY> and the issue's working copy for its role, no adoption names a branch and the pod
// makes no working copy of a task (onTheIssuesCopy), with the same pull request: the reviewer
// reviews it, it is the one pull request GitHub holds, and the walk merges it. The approval of the
// reviewer moves the issue on, to the retro of task a, and the merge ends its walk at done.
//
// Its control (the check's own): a task with no branch row gets a branch of its own,
// legion/<KEY>.<slug>, record.PlanTask.BranchOf's `return claim.IssueBranch(issueKey)` read as
// `return claim.TaskBranch(issueKey, t.Task)`. The test fails on its check of the branch of the
// task (branchOfTheTaskIsTheIssues), since the task's row then reads legion/<KEY>.a.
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

// branchOfTheTaskIsTheIssues fails the test unless the left task's row, as the store holds it
// after the migration, holds no branch of its own and so works on the issue's, legion/<KEY>
// (record.PlanTask.BranchOf).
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
