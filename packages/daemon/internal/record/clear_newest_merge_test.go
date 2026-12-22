package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// A clear keeps, of the merged rows of an issue it deletes, the newest merge of the issue's set as
// its snapshot, by the moment GitHub made each (clearPullRequests, CompareMergeTimes;
// dispatch://INFRA-5910 D6), and it never moves a snapshot of a later merge back to an earlier one.
// LEGION-208, with no plan rows, holds its own Acme/Widgets#42 on legion/LEGION-208, merged at
// 09:00, and in each case:
//   - the linked acme/deploy#42, merged at 10:00: the clear keeps acme/deploy#42, the newer, though
//     #42 of its own repository is the task's own;
//   - the linked acme/deploy#42, merged at 09:00 too: the task's own breaks the tie;
//   - acme/deploy#42 merged at 10:00 with no link, the row of a link a person removed: it is no
//     merge of the set, so the task's own is kept;
//   - no other row, and a snapshot of acme/deploy#7 merged at 10:00, whose row an earlier clear
//     deleted: the snapshot stands, and the own merge, older, does not replace it;
//   - the control of that case, the snapshot of acme/deploy#7 merged at 08:00: the own merge, the
//     newer, replaces it.
//
// Each case runs through the clear of a generation and through the clear of a next change.
//
// The faults it catches: a clear that keeps the task's own row first, the rule before this
// release, under which the first case keeps #42; one that weighs each merged row alike, under
// which the third keeps acme/deploy#42; and a save that lets the deleted row's merge replace a
// snapshot of another pull request whatever its time (PutMergeSnapshot's one case), under which
// the fourth moves the snapshot back to #42.
func TestAClearKeepsTheNewestMergeOfTheSetAsTheSnapshot(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	const key = "LEGION-208"
	nine := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	ten, eight := nine.Add(time.Hour), nine.Add(-time.Hour)
	own := PullRequest{Issue: key, Repo: "Acme/Widgets", Number: 42, Branch: "legion/" + key, Base: "main", HeadSHA: "head-own",
		MergeSHA: "merge-own", Failing: []string{}, State: PullRequestMerged, MergedAt: nine, HeadUpdatedAt: nine}
	deploy := func(at time.Time) PullRequest {
		return PullRequest{Issue: key, Repo: "acme/deploy", Number: 42, Branch: "legion/" + key, Base: "main", HeadSHA: "head-deploy",
			MergeSHA: "merge-deploy", Failing: []string{}, State: PullRequestMerged, MergedAt: at, HeadUpdatedAt: at}
	}
	person := deploy(ten)
	person.Branch = "fix/person"
	mergeOf := func(pr PullRequest) Merge {
		return Merge{Number: pr.Number, Head: pr.HeadSHA, SHA: pr.MergeSHA, Base: pr.Base, Repo: pr.Repo, MergedAt: pr.MergedAt}
	}
	earlier := func(at time.Time) Merge {
		return Merge{Number: 7, Head: "head-7", SHA: "merge-7", Base: "main", Repo: "acme/deploy", MergedAt: at}
	}
	for _, tc := range []struct {
		name     string
		snapshot *Merge
		other    *PullRequest
		linked   bool
		noOwn    bool
		want     Merge
	}{
		{name: "a linked merge made later than the task's own", other: new(deploy(ten)), linked: true, want: mergeOf(deploy(ten))},
		{name: "a linked merge made at the moment of the task's own", other: new(deploy(nine)), linked: true, want: mergeOf(own)},
		{name: "a later merge of a pull request the issue no longer links", other: new(deploy(ten)), want: mergeOf(own)},
		{name: "a person's linked pull request merged later", other: &person, linked: true, want: mergeOf(own)},
		{name: "the only merged row is a person's linked pull request", other: &person, linked: true, noOwn: true},
		{name: "a snapshot of a later merge whose row is gone", snapshot: new(earlier(ten)), want: earlier(ten)},
		{name: "control: a snapshot of an earlier merge whose row is gone", snapshot: new(earlier(eight)), want: mergeOf(own)},
	} {
		for _, clear := range []struct {
			name  string
			clear func(tx pgx.Tx, issue Issue) error
		}{
			{"the clear of a generation", func(tx pgx.Tx, issue Issue) error {
				_, err := records.ClearGeneration(ctx, tx, issue, forgetNothing)
				return err
			}},
			{"the clear of a next change", func(tx pgx.Tx, issue Issue) error {
				return records.ClearChangeGeneration(ctx, tx, issue.Key, issue.Generation)
			}},
		} {
			t.Run(tc.name+", "+clear.name, func(t *testing.T) {
				st := migratedStore(t)
				issue := issueFixture(key)
				inTx(t, st, func(tx pgx.Tx) {
					must(t, writeIssue(ctx, tx, records, issue))
					if tc.snapshot != nil {
						if written, err := records.PutMergeSnapshot(ctx, tx, key, *tc.snapshot); err != nil || !written {
							t.Fatalf("seed the snapshot %+v = %t, %v; want it written", *tc.snapshot, written, err)
						}
					}
					if !tc.noOwn {
						must(t, records.PutPullRequest(ctx, tx, own))
					}
					if tc.other != nil {
						must(t, records.PutPullRequest(ctx, tx, *tc.other))
					}
					if tc.linked {
						must(t, records.ReplacePullRequestLinks(ctx, tx, key, []PullRequestLink{{Repo: tc.other.Repo, Number: tc.other.Number}}))
					}
				})
				inTx(t, st, func(tx pgx.Tx) { must(t, clear.clear(tx, issue)) })
				inTx(t, st, func(tx pgx.Tx) {
					got, err := records.Issue(ctx, tx, key)
					must(t, err)
					if got.Merge != tc.want {
						t.Fatalf("the snapshot of %s after %s = %+v, want %+v", key, clear.name, got.Merge, tc.want)
					}
					if left := rowsText(t, tx, `select repo || '#' || number from pull_requests where issue = $1`, key); len(left) != 0 {
						t.Fatalf("the pull requests of %s after %s = %v, want none: each merged row is the clear's", key, clear.name, left)
					}
				})
			})
		}
	}
}
