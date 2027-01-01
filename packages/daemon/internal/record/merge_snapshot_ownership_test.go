package record_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	. "github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

func TestMergeSnapshotOwnershipOnReplacementAndClears(t *testing.T) {
	t.Parallel()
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
	stacked.Base = "legion/LEGION-200"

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
			noMergeTask  bool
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
			{name: "a merge into another issue's branch is the snapshot", rows: []PullRequest{stacked}, target: stacked, before: previous, want: mergeOf(stacked)},
			{name: "plan tasks with no merging task give no fallback", noMergeTask: true, rows: []PullRequest{a}, target: a},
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
						if tc.noMergeTask {
							needs = nil
						}
						putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
							Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, []PlanTask{
							{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.",
								DoesNotMerge: tc.noMergeTask, State: TaskWaiting},
							{Issue: issue.Key, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Ship the widget.", Needs: needs,
								Merges: !tc.noMergeTask, DoesNotMerge: tc.noMergeTask, State: TaskWaiting},
							{Issue: issue.Key, Generation: issue.Generation, Task: "c", PlanVersion: 1, BlockText: "Test the widget.",
								DoesNotMerge: tc.noMergeTask, State: TaskWaiting},
						}, nil)
						for _, task := range []string{"a", "b", "c"} {
							_, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, task).ID)
							must(t, err)
						}
					}
					if tc.before.Merged() {
						written, err := records.PutMergeSnapshot(ctx, tx, issue.Key, tc.before)
						if err != nil || !written {
							t.Fatalf("seed the previous snapshot = %t, %v, want it written", written, err)
						}
					}
					for _, pr := range tc.rows {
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
							clock, err := records.ClearedPullRequestClock(ctx, tx, pr.Repo, pr.Number)
							must(t, err)
							if !clock.Equal(pr.HeadUpdatedAt) {
								t.Fatalf("the kept clock of #%d = %s, want %s", pr.Number, clock, pr.HeadUpdatedAt)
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

func TestMergeSnapshotOwnershipUsesEachClearedIssuesGeneration(t *testing.T) {
	t.Parallel()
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
				pr.HeadSHA, pr.HeadConfirmed = strings.Repeat(task, 40), true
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
			want = Merge{Number: pr.Number, Head: pr.HeadSHA, HeadConfirmed: true, SHA: pr.MergeSHA, Base: pr.Base, Repo: pr.Repo, MergedAt: pr.MergedAt}
		}
		if got := readIssue(t, st, records, child.Key).Merge; got != want {
			t.Fatalf("the snapshot of %s after its tree's clear = %+v, want %+v from generation %d", child.Key, got, want, child.Generation)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, pr := range requests {
			left, err := records.PullRequestRowOnBranch(ctx, tx, pr.Issue, pr.Branch)
			must(t, err)
			clock, err := records.ClearedPullRequestClock(ctx, tx, pr.Repo, pr.Number)
			must(t, err)
			if left != nil || !clock.Equal(pr.HeadUpdatedAt) {
				t.Fatalf("the clear of %s's #%d kept row %+v and clock %s, want no row and clock %s", pr.Issue, pr.Number, left, clock, pr.HeadUpdatedAt)
			}
		}
	})
}

func TestMergeSnapshotCompletionConfirmsOnlyTheSuppliedHead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	records := NewStore()
	st := migratedStore(t)
	legacy, final, sha := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		issue     string
		github    bool
		priorHead string
		priorSHA  string
		confirmed bool
		head      string
		explicit  bool
		wantHead  string
		wantProof bool
	}{
		{name: "GitHub replaces a legacy head with known merge commit", issue: "LEGION-201", github: true,
			priorHead: legacy, priorSHA: sha, head: final, explicit: true, wantHead: final, wantProof: true},
		{name: "a merged row replaces a legacy head with known merge commit", issue: "LEGION-202",
			priorHead: legacy, priorSHA: sha, head: final, explicit: true, wantHead: final, wantProof: true},
		{name: "a commit-only answer keeps the confirmed head", issue: "LEGION-203", github: true,
			priorHead: final, confirmed: true, wantHead: final, wantProof: true},
		{name: "a commit-only answer leaves a legacy head unconfirmed", issue: "LEGION-204", github: true,
			priorHead: legacy, wantHead: legacy},
		{name: "a supplied head without confirmation stays unconfirmed", issue: "LEGION-205", github: true,
			priorHead: legacy, head: final, wantHead: legacy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := issueFixture(tc.issue)
			issue.Parent = nil
			inTx(t, st, func(tx pgx.Tx) {
				must(t, recordtest.WriteIssue(ctx, tx, records, issue))
				before := Merge{Number: 41, Repo: issue.Repo, Head: tc.priorHead, HeadConfirmed: tc.confirmed,
					SHA: tc.priorSHA, Base: "main", MergedAt: at}
				written, err := records.PutMergeSnapshot(ctx, tx, issue.Key, before)
				if err != nil || !written {
					t.Fatalf("seed the snapshot = %t, %v, want it written", written, err)
				}
				answer := Merge{Number: 41, Repo: issue.Repo, Head: tc.head, HeadConfirmed: tc.explicit, SHA: sha}
				complete := records.CompleteMergeSnapshot
				if tc.github {
					complete = records.CompleteMergeSnapshotFromGitHub
				} else {
					must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 41,
						Branch: "legion/" + issue.Key, HeadSHA: tc.head, HeadConfirmed: true, MergeSHA: sha, State: PullRequestMerged}))
					pr, err := records.PullRequestByNumber(ctx, tx, issue.Repo, 41)
					must(t, err)
					if pr == nil {
						t.Fatal("the merged pull request was not recorded")
					}
					answer = pr.MergeSnapshot()
				}
				got, written, err := complete(ctx, tx, issue.Key, answer)
				want := Merge{Number: 41, Repo: issue.Repo, Head: tc.wantHead, HeadConfirmed: tc.wantProof, SHA: sha, Base: "main", MergedAt: at}
				if err != nil || !written || got != want {
					t.Fatalf("complete the snapshot = %+v, %t, %v, want %+v written", got, written, err, want)
				}
				if _, written, err := complete(ctx, tx, issue.Key, answer); err != nil || written {
					t.Fatalf("replay the completion = %t, %v, want no write", written, err)
				}
			})
			got := readIssue(t, st, records, issue.Key).Merge
			if got.Head != tc.wantHead || got.HeadConfirmed != tc.wantProof || got.SHA != sha {
				t.Fatalf("stored merge = %+v, want head %q confirmed=%t and commit %q", got, tc.wantHead, tc.wantProof, sha)
			}
		})
	}
}

func TestMergedPullRequestCompletionKeepsTheConfirmedHead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	records := NewStore()
	st := migratedStore(t)
	issue := issueFixture(planIssue)
	issue.Parent = nil
	legacy, final, sha := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	pr := PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 41, Branch: "legion/" + issue.Key,
		State: PullRequestMerged, HeadSHA: legacy}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, pr))
		open := pr
		open.Number++
		open.State = PullRequestOpen
		must(t, records.PutPullRequest(ctx, tx, open))
	})

	assertMerge := func(tx pgx.Tx, head string, confirmed bool) {
		t.Helper()
		got, err := records.PullRequestByNumber(ctx, tx, pr.Repo, pr.Number)
		must(t, err)
		if got == nil || got.HeadSHA != head || got.HeadConfirmed != confirmed || got.MergeSHA != sha {
			t.Fatalf("the stored pull request = %+v, want head %q confirmed=%t and commit %q", got, head, confirmed, sha)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		commitOnly := Merge{Number: pr.Number, Repo: pr.Repo, SHA: sha}
		must(t, records.CompletePullRequestMerge(ctx, tx, issue.Key, issue.Generation, commitOnly))
		assertMerge(tx, legacy, false)
		confirmed := Merge{Number: pr.Number, Repo: pr.Repo, SHA: sha, Head: final, HeadConfirmed: true}
		must(t, records.CompletePullRequestMerge(ctx, tx, issue.Key, issue.Generation, confirmed))
		must(t, records.CompletePullRequestMerge(ctx, tx, issue.Key, issue.Generation, confirmed))
		must(t, records.CompletePullRequestMerge(ctx, tx, issue.Key, issue.Generation, commitOnly))
		assertMerge(tx, final, true)

		for _, conflict := range []Merge{
			{Number: pr.Number, Repo: pr.Repo, SHA: strings.Repeat("d", 40)},
			{Number: pr.Number, Repo: pr.Repo, SHA: sha, Head: legacy, HeadConfirmed: true},
			{Number: pr.Number, Repo: "acme/another", SHA: sha, Head: final, HeadConfirmed: true},
			{Number: pr.Number + 1, Repo: pr.Repo, SHA: sha, Head: final, HeadConfirmed: true},
			{Number: pr.Number + 2, Repo: pr.Repo, SHA: sha, Head: final, HeadConfirmed: true},
		} {
			if err := records.CompletePullRequestMerge(ctx, tx, issue.Key, issue.Generation, conflict); err == nil {
				t.Fatalf("complete the pull request with %+v succeeded, want a conflict", conflict)
			}
			assertMerge(tx, final, true)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		for _, late := range []PullRequest{
			pr,
			{Issue: issue.Key, Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, State: PullRequestMerged, HeadSHA: final},
			{Issue: issue.Key, Repo: strings.ToUpper(pr.Repo), Number: pr.Number, Branch: pr.Branch,
				State: PullRequestMerged, HeadSHA: legacy, MergeSHA: sha},
			{Issue: issue.Key, Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch,
				State: PullRequestMerged, HeadSHA: legacy, HeadConfirmed: true, MergeSHA: strings.Repeat("d", 40)},
		} {
			must(t, records.PutPullRequest(ctx, tx, late))
			assertMerge(tx, final, true)
		}
		must(t, records.MarkPullRequestEndedWhileLeft(ctx, tx, pr.Repo, pr.Number))
		changed, err := records.ReopenPullRequestEndedWhileLeft(ctx, tx, pr.Repo, pr.Number, nil)
		must(t, err)
		if !changed {
			t.Fatal("the pull request ended while left did not reopen")
		}
		got, err := records.PullRequestByNumber(ctx, tx, pr.Repo, pr.Number)
		must(t, err)
		if got == nil || got.State != PullRequestOpen || got.HeadConfirmed || got.MergeSHA != "" {
			t.Fatalf("the reopened pull request = %+v, want open and no merge evidence", got)
		}
	})
}

func TestMergedPullRequestCompletionRejectsAnOvertakenRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	records := NewStore()
	st := migratedStore(t)
	issue := issueFixture(planIssue)
	issue.Parent = nil
	pr := PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 41, Branch: "legion/" + issue.Key,
		State: PullRequestMerged, HeadSHA: strings.Repeat("a", 40)}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, pr))
	})

	answer := Merge{Number: pr.Number, Repo: pr.Repo, SHA: strings.Repeat("c", 40), Head: strings.Repeat("b", 40), HeadConfirmed: true}
	prior := readIssue(t, st, records, issue.Key)
	next := *prior
	next.Generation++
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, next))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if err := records.CompletePullRequestMerge(ctx, tx, issue.Key, prior.Generation, answer); err == nil {
			t.Fatal("the old generation completed the merge of a row still present in the new generation")
		}
		got, err := records.PullRequestByNumber(ctx, tx, pr.Repo, pr.Number)
		must(t, err)
		if got == nil || got.HeadSHA != pr.HeadSHA || got.HeadConfirmed || got.MergeSHA != "" {
			t.Fatalf("the pull request after the overtaken read = %+v, want its original unconfirmed head %q and no merge commit", got, pr.HeadSHA)
		}
		must(t, records.CompletePullRequestMerge(ctx, tx, issue.Key, next.Generation, answer))
	})
}
