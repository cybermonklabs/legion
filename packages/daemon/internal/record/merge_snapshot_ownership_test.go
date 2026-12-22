package record_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// Only the pull request of a task that merges by itself can supply a planned run's snapshot, even
// when a needed sibling's externally merged row is the only one deleted, is on the issue's own
// branch, or merged later. A missing merge-task row gives no fallback. Where no task has needs,
// each task merges by itself, so a's merged row is a merge of the issue (its control: the release
// before's one-sink reading, under which no task of such a plan merges and the snapshot stays
// empty). Generation clears use the plan they leave, not a
// root's already-written next generation. With no plan tasks the old branch/time ordering still
// applies, and deleting any row still keeps its clock. PutPullRequest of another pull request on
// the target's branch deletes no row: every row stays beside it, the snapshot stays as it was, and
// no clock is kept.
func TestMergeSnapshotOwnershipOnReplacementAndClears(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	a := taskPullRequest(planIssue, "a", "legion/LEGION-208", 7)
	b := taskPullRequest(planIssue, "b", "legion/LEGION-208.b", 8)
	c := taskPullRequest(planIssue, "c", "legion/LEGION-208.c", 9)
	for i, pr := range []*PullRequest{&b, &a, &c} {
		pr.Base, pr.MergeSHA, pr.State = "main", strings.Repeat(pr.Task, 40), PullRequestMerged
		pr.HeadUpdatedAt, pr.MergedAt = at.Add(time.Duration(i)*time.Hour), at.Add(time.Duration(i)*time.Hour)
	}
	mergeOf := func(pr PullRequest) Merge {
		return Merge{Number: pr.Number, Head: pr.HeadSHA, SHA: pr.MergeSHA, Base: pr.Base, Repo: pr.Repo, MergedAt: pr.MergedAt}
	}
	previous := Merge{Number: 6, Head: "previous-head", SHA: "previous-merge", Base: "main", Repo: a.Repo, MergedAt: at.Add(-time.Hour)}
	unknownTime := b
	unknownTime.MergedAt = time.Time{}
	stacked := b
	stacked.Base, stacked.MergedIntoIssueBase = "legion/LEGION-200", true

	for _, action := range []struct {
		name    string
		whole   bool
		inserts bool
		write   func(pgx.Tx, Issue, PullRequest) error
	}{
		{name: "ClearGeneration", whole: true, write: func(tx pgx.Tx, issue Issue, _ PullRequest) error {
			_, err := records.ClearGeneration(ctx, tx, issue, forgetNothing)
			return err
		}},
		{name: "ClearTreeGeneration after readmission", whole: true, write: func(tx pgx.Tx, issue Issue, _ PullRequest) error {
			next := issue
			next.Generation++
			if err := recordtest.WriteIssue(ctx, tx, records, next); err != nil {
				return err
			}
			_, err := records.ClearTreeGeneration(ctx, tx, issue.Tree, issue.Generation, forgetNothing)
			return err
		}},
		{name: "ClearChangeGeneration after the next change", whole: true, write: func(tx pgx.Tx, issue Issue, _ PullRequest) error {
			next := issue
			next.Generation++
			if err := recordtest.WriteIssue(ctx, tx, records, next); err != nil {
				return err
			}
			return records.ClearChangeGeneration(ctx, tx, issue.Key, issue.Generation)
		}},
		{name: "PutPullRequest of another pull request on the branch", inserts: true, write: func(tx pgx.Tx, issue Issue, target PullRequest) error {
			next := taskPullRequest(issue.Key, "not-the-stored-task", target.Branch, 10)
			next.HeadUpdatedAt = at.Add(24 * time.Hour)
			return records.PutPullRequest(ctx, tx, next)
		}},
	} {
		for _, tc := range []struct {
			name         string
			noPlan       bool
			noNeeds      bool
			rows         []PullRequest
			target       PullRequest
			before, want Merge
		}{
			{name: "sole nonmerging row on the issue branch", rows: []PullRequest{a}, target: a},
			{name: "sole nonmerging row on another branch", rows: []PullRequest{c}, target: c},
			{name: "several siblings without the merge task row", rows: []PullRequest{c, a}, target: a},
			{name: "a newer sibling keeps the previous snapshot", rows: []PullRequest{a}, target: a, before: previous, want: previous},
			{name: "only the merge task qualifies beside newer siblings", rows: []PullRequest{c, b, a}, target: b, want: mergeOf(b)},
			{name: "a current merge with unknown time replaces a previous snapshot", rows: []PullRequest{unknownTime}, target: unknownTime,
				before: previous, want: mergeOf(unknownTime)},
			{name: "a merge into another issue branch stays excluded", rows: []PullRequest{stacked}, target: stacked, before: previous, want: previous},
			{name: "plan tasks with no needs each merge by themselves", noNeeds: true, rows: []PullRequest{a}, target: a, want: mergeOf(a)},
			{name: "no plan keeps a sole row on another branch", noPlan: true, rows: []PullRequest{c}, target: c, want: mergeOf(c)},
			{name: "no plan prefers the issue branch to newer rows", noPlan: true, rows: []PullRequest{c, b, a}, target: a, want: mergeOf(a)},
		} {
			t.Run(action.name+"/"+tc.name, func(t *testing.T) {
				st := migratedStore(t)
				issue := issueFixture(planIssue)
				issue.Parent = nil
				inTx(t, st, func(tx pgx.Tx) {
					must(t, recordtest.WriteIssue(ctx, tx, records, issue))
					if !tc.noPlan {
						needs := []string{"a", "c"}
						if tc.noNeeds {
							needs = nil
						}
						putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
							Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, []PlanTask{
							// The started legacy task holds the bare branch, even in a many-task plan.
							{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.",
								State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
							{Issue: issue.Key, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Ship the widget.", Needs: needs,
								Merges: true, State: TaskWaiting},
							{Issue: issue.Key, Generation: issue.Generation, Task: "c", PlanVersion: 1, BlockText: "Test the widget.", State: TaskWaiting},
						}, nil)
						for _, pr := range []PullRequest{a, b, c} {
							branch, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, pr.Task).ID)
							must(t, err)
							if branch != pr.Branch {
								t.Fatalf("task %s holds branch %q, want the observed pull request's branch %q", pr.Task, branch, pr.Branch)
							}
						}
					}
					if tc.before.Merged() {
						written, err := records.PutMergeSnapshot(ctx, tx, issue.Key, tc.before)
						if err != nil || !written {
							t.Fatalf("seed the previous snapshot = %t, %v, want it written", written, err)
						}
					}
					for _, pr := range tc.rows {
						// Ownership comes from the issue's current plan, not the observation's task or
						// its CI-settlement generation counter.
						pr.Task, pr.Generation = "not-the-stored-task", 100
						must(t, records.PutPullRequest(ctx, tx, pr))
					}
				})
				inTx(t, st, func(tx pgx.Tx) { must(t, action.write(tx, issue, tc.target)) })
				want := tc.want
				if action.inserts {
					want = tc.before
				}
				if got := readIssue(t, st, records, issue.Key).Merge; got != want {
					t.Fatalf("the snapshot after %s = %+v, want %+v", action.name, got, want)
				}
				inTx(t, st, func(tx pgx.Tx) {
					var wantRows, wantClocks []string
					for _, pr := range tc.rows {
						removed := !action.inserts && (action.whole || pr.Branch == tc.target.Branch)
						if !removed {
							wantRows = append(wantRows, strconv.Itoa(pr.Number))
						}
						if removed {
							wantClocks = append(wantClocks, strconv.Itoa(pr.Number))
							clear, _, err := records.PullRequestOpening(ctx, tx, pr.Repo, "", pr.Number, pr.Issue, pr.Branch)
							must(t, err)
							if !clear.Clock.Equal(pr.HeadUpdatedAt) {
								t.Fatalf("the kept clock of #%d = %s, want %s", pr.Number, clear.Clock, pr.HeadUpdatedAt)
							}
						}
					}
					if action.inserts {
						wantRows = append(wantRows, "10")
					}
					slices.Sort(wantRows)
					slices.Sort(wantClocks)
					if got := rowsText(t, tx, `select number::text from pull_requests where issue = $1 order by number::text`, issue.Key); !slices.Equal(got, wantRows) {
						t.Fatalf("the retained rows = %v, want %v", got, wantRows)
					}
					if got := rowsText(t, tx, `select number::text from cleared_pull_requests where issue = $1 order by number::text`, issue.Key); !slices.Equal(got, wantClocks) {
						t.Fatalf("the kept clocks = %v, want %v", got, wantClocks)
					}
				})
			})
		}
	}
}

// A tree's clear uses each child's own current generation, not the root's generation it leaves.
// Both children have a -> b plans at later generations than the root's. One holds only a's
// externally merged row, which cannot supply a snapshot; the other holds only b's, which can.
func TestMergeSnapshotOwnershipUsesEachClearedIssuesGeneration(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	root := issueFixture(planIssue)
	root.Parent = nil
	children := []Issue{issueFixture("LEGION-209"), issueFixture("LEGION-210")}
	for i := range children {
		children[i].Tree, children[i].Parent, children[i].Generation = root.Key, &root.Key, uint64(7+i)
	}
	var requests []PullRequest
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, root))
		for i, child := range children {
			must(t, recordtest.WriteIssue(ctx, tx, records, child))
			putPlan(t, tx, PlanVersion{Issue: child.Key, Generation: child.Generation, Version: 1, ArtifactID: planAuthor,
				Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, []PlanTask{
				{Issue: child.Key, Generation: child.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskWaiting},
				{Issue: child.Key, Generation: child.Generation, Task: "b", PlanVersion: 1, BlockText: "Ship the widget.",
					Needs: []string{"a"}, Merges: true, State: TaskWaiting},
			}, nil)
			for position, task := range []string{"a", "b"} {
				branch, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, child.Key, child.Generation, task).ID)
				must(t, err)
				if position != i {
					continue
				}
				pr := taskPullRequest(child.Key, task, branch, 41+i)
				pr.State, pr.Base, pr.MergeSHA = PullRequestMerged, "main", "merge-"+task
				pr.HeadUpdatedAt, pr.MergedAt = at, at
				must(t, records.PutPullRequest(ctx, tx, pr))
				requests = append(requests, pr)
			}
		}
		next := root
		next.Generation++
		must(t, recordtest.WriteIssue(ctx, tx, records, next))
		_, err := records.ClearTreeGeneration(ctx, tx, root.Key, root.Generation, forgetNothing)
		must(t, err)
	})
	for i, child := range children {
		want := Merge{}
		if i == 1 {
			pr := requests[i]
			want = Merge{Number: pr.Number, Head: pr.HeadSHA, SHA: pr.MergeSHA, Base: pr.Base, Repo: pr.Repo, MergedAt: pr.MergedAt}
		}
		if got := readIssue(t, st, records, child.Key).Merge; got != want {
			t.Fatalf("the snapshot of %s after its tree's clear = %+v, want %+v from generation %d", child.Key, got, want, child.Generation)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, pr := range requests {
			left, err := records.PullRequestRowOnBranch(ctx, tx, pr.Issue, pr.Branch)
			must(t, err)
			clear, _, err := records.PullRequestOpening(ctx, tx, pr.Repo, "", pr.Number, pr.Issue, pr.Branch)
			must(t, err)
			if left != nil || !clear.Clock.Equal(pr.HeadUpdatedAt) {
				t.Fatalf("the clear of %s's #%d kept row %+v and clock %s, want no row and clock %s", pr.Issue, pr.Number, left, clear.Clock, pr.HeadUpdatedAt)
			}
		}
	})
}
