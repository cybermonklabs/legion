package record_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// An issue keeps a row for each branch of its tasks, so where the new name would hold one branch
// twice, only that branch's row is deleted. LEGION-208's plan holds task a, on legion/LEGION-208,
// and task b, on legion/LEGION-208.b (AssignTaskBranch), each with its pull request on the old
// name, and LEGION-2's pull request on the new name is on legion/LEGION-208.b. After the rename
// b's row is gone, and the deletion names it, LEGION-2's row and the new name; a's row stands under
// the new name, still a's, and is counted as written; LEGION-2's row stays as it was. b's row goes
// by a clear of its branch alone (clearPullRequests), so its clock stands under the new name, and
// a's merged row, which stays, saves no snapshot. Control: the delete of every row of the issue on
// the old name, which takes a's row with b's.
func TestARepositoryRenameDropsOnlyTheCollidingBranchsRow(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const from, to = "sjawhar/legion", "cybermonklabs/legion"
	inTx(t, st, func(tx pgx.Tx) {
		renameFixture(t, ctx, tx, planIssue, "LEGION", from, from, "legion/LEGION-208", 7)
		generation := issueFixture(planIssue).Generation
		seedPlan(t, tx, PlanVersion{Issue: planIssue, Generation: generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}, []PlanTask{
			{Issue: planIssue, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskRunning, Place: atFirstStep},
			{Issue: planIssue, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a"},
				Merges: true, State: TaskWaiting},
		}, implementerSteps(planIssue, generation, "a"))
		for _, task := range []string{"a", "b"} {
			if _, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, planIssue, generation, task).ID); err != nil {
				t.Fatalf("give task %s its branch: %v", task, err)
			}
		}
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: planIssue, Repo: from, Number: 8, Branch: "legion/LEGION-208.b",
			HeadSHA: "head-b", State: PullRequestOpen}))
		holder := issueFixture("LEGION-2")
		holder.Project, holder.Tree, holder.Parent, holder.Repo, holder.GitHubRepo = "LEGION", "LEGION-2", nil, to, to
		must(t, recordtest.WriteIssue(ctx, tx, records, holder))
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: "LEGION-2", Repo: to, Number: 8, Branch: "legion/LEGION-208.b",
			HeadSHA: "head-holder", State: PullRequestOpen}))
	})
	var written RenameWrite
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		written, err = RenameIssueRepository(ctx, tx, planIssue, from, to)
		must(t, err)
	})
	want := []RenameCollision{{Issue: planIssue, Holder: "LEGION-2", Repo: from, To: to, Branch: "legion/LEGION-208.b", Number: 8}}
	if !reflect.DeepEqual(written.Deleted, want) {
		t.Fatalf("deleted = %+v, want %+v: b's row alone", written.Deleted, want)
	}
	inTx(t, st, func(tx pgx.Tx) {
		every, err := records.TaskPullRequests(ctx, tx, planIssue)
		must(t, err)
		if len(every) != 1 || every[0].Task != "a" || every[0].Branch != "legion/LEGION-208" || every[0].Repo != to || every[0].Number != 7 {
			t.Fatalf("the pull requests of %s after the rename = %+v, want a's #7 alone, on legion/LEGION-208 under %s", planIssue, every, to)
		}
		var kept string
		must(t, tx.QueryRow(ctx, `select repo || ' ' || number || ' ' || branch from pull_requests where issue = 'LEGION-2'`).Scan(&kept))
		if want := to + " 8 legion/LEGION-208.b"; kept != want {
			t.Fatalf("LEGION-2's pull request after the rename = %q, want %q as it was", kept, want)
		}
		if got := rowsText(t, tx, `select repo || ' ' || number from cleared_pull_requests where issue = $1`, planIssue); !reflect.DeepEqual(got, []string{to + " 8"}) {
			t.Fatalf("the clocks of %s after the rename = %v, want b's #8 alone, under %s", planIssue, got, to)
		}
		issue, err := records.Issue(ctx, tx, planIssue)
		must(t, err)
		if issue.Merge.Merged() {
			t.Fatalf("the snapshot of %s after the rename = %+v, want none: a's merged row stays", planIssue, issue.Merge)
		}
	})
	if rows := written.Rows; rows[RenameTableIssues] != 1 || rows[RenameTablePullRequests] != 1 || rows[RenameTableProductionChecks] != 1 ||
		rows[RenameTableRepoNotes] != 1 || rows[RenameTableClearedPullRequests] != 1 || rows[RenameTableMergeSnapshot] != 0 {
		t.Fatalf("rows written = %v, want the record, a's pull request, the check, the note and b's kept clock", rows)
	}
}
