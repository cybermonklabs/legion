package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// A pull request opened on a branch is recorded for the task whose branch it is
// (record.StoredPlan.PullRequestTask): each of two tasks that started on a branch of its own keeps its
// pull request beside the other's, the one task of a plan, which waits with no branch and so takes
// the issue's branch at its first start, takes the pull request on the issue's branch, and an issue
// with no plan rows records its pull request under the task "". A reopen of a task's pull request
// is that task's again and leaves the other task's row as it was. A pull request opened on a
// branch of a task's shape that no task holds, legion/LEGION-210.wip beside x's, records nothing.
//
// The fault it catches is a write keyed by the issue alone (its control: PutPullRequest replaces
// each row of the issue, so b's #42 takes the place of a's #41), and a pull request recorded on a
// branch no task holds (its control: pullRequestOpened records a pull request on every branch of
// the issue's shape, so LEGION-210 holds #45 beside #43).
func TestAPullRequestOpenedIsRecordedForTheTaskWhoseBranchItIsOn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	openTree(t, pool)
	parent := "LEGION-208"
	// Each child stands at admitted, where its rows put it: no task of it has left its wait.
	for _, key := range []string{"LEGION-209", "LEGION-210", "LEGION-211"} {
		seedIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: parent,
			Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1})
	}
	records := record.NewStore()
	given := time.Date(2026, 10, 16, 11, 0, 0, 0, time.UTC)
	// LEGION-209's plan holds tasks a and b, each started on a branch of its own; LEGION-210's holds
	// default, which waits with no branch and cannot receive a pull request until assigned;
	// LEGION-211 has no plan rows.
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for key, ids := range map[string][]string{"LEGION-209": {"a", "b"}, "LEGION-210": {"default"}} {
			version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "artifact-" + key, Source: record.PlanSourceOwner,
				GivenBy: claim.Token("legion-legion-legion-208-architect"), GivenAt: given}
			var tasks []record.PlanTask
			for _, id := range ids {
				tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: id, PlanVersion: 1, BlockText: "Do " + id + ".", State: record.TaskWaiting})
			}
			if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
				return err
			}
		}
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, "LEGION-209", 1, task)); err != nil {
				return err
			}
		}
		return nil
	})
	engine := testEngine(config.DesignGateRootIssues, nil)
	open := func(id string, number int, branch string, at time.Time, reopened bool) {
		t.Helper()
		if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "github", id, intake.PullRequestOpened{Repo: "acme/widgets", Number: number, Branch: branch,
			Base: "main", HeadSHA: "head-" + id, UpdatedAt: at, Reopened: reopened}, engine, admissionStub{}); err != nil {
			t.Fatalf("apply the pull request %s: %v", id, err)
		}
	}
	at := time.Date(2026, 10, 16, 12, 0, 0, 0, time.UTC)
	open("a-opened", 41, "legion/LEGION-209.a", at, false)
	open("b-opened", 42, "legion/LEGION-209.b", at.Add(time.Minute), false)
	open("unassigned-default", 46, "legion/LEGION-210", at, false)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, "LEGION-210", 1, "default"))
		return err
	})
	open("default-opened", 43, "legion/LEGION-210", at, false)
	open("alone-opened", 44, "legion/LEGION-211", at, false)
	open("wip-opened", 45, "legion/LEGION-210.wip", at.Add(time.Minute), false)
	open("a-reopened", 41, "legion/LEGION-209.a", at.Add(2*time.Minute), true)

	for _, want := range []struct {
		issue, task, head string
		number            int
	}{
		{"LEGION-209", "a", "head-a-reopened", 41}, {"LEGION-209", "b", "head-b-opened", 42},
		{"LEGION-210", "default", "head-default-opened", 43}, {"LEGION-211", "", "head-alone-opened", 44},
	} {
		var pr *record.PullRequest
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var err error
			if want.task == "" {
				pr, err = records.PullRequestOnBranch(ctx, tx, want.issue, claim.IssueBranch(want.issue))
			} else {
				pr, err = records.PullRequestOfTask(ctx, tx, storedTaskID(t, tx, records, want.issue, 1, want.task))
			}
			return err
		})
		if pr == nil || pr.Number != want.number || pr.HeadSHA != want.head {
			t.Fatalf("the pull request of task %q of %s = %+v, want #%d at %s: a pull request is its branch's task's", want.task, want.issue, pr, want.number, want.head)
		}
	}
	for _, want := range []struct {
		issue, why string
		count      int
	}{
		{"LEGION-209", "a's and b's alone", 2},
		{"LEGION-210", "default's #43 alone: the pull request on legion/LEGION-210.wip, a branch no task holds, records nothing", 1},
	} {
		var every []record.PullRequest
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var err error
			every, err = records.TaskPullRequests(ctx, tx, want.issue)
			return err
		})
		if len(every) != want.count {
			t.Fatalf("the pull requests of %s = %+v, want %s", want.issue, every, want.why)
		}
	}
}
