package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestAClearKeepsTheNewestMergeOfTheSetAsTheSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	const key = "LEGION-208"
	nine := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	ten, eight := nine.Add(time.Hour), nine.Add(-time.Hour)
	own := PullRequest{Issue: key, Repo: "Acme/Widgets", Number: 42, Branch: "legion/" + key, Base: "main", HeadSHA: "head-own",
		MergeSHA: "merge-own", Failing: []string{}, State: PullRequestMerged, MergedAt: nine, HeadUpdatedAt: nine}
	deploy := func(at time.Time) PullRequest {
		return PullRequest{Issue: key, Repo: "acme/deploy", Number: 42, Branch: "fix/deploy", Base: "main", HeadSHA: "head-deploy",
			MergeSHA: "merge-deploy", Failing: []string{}, State: PullRequestMerged, MergedAt: at, HeadUpdatedAt: at}
	}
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
		want     Merge
	}{
		{name: "a linked merge made later than the task's own", other: new(deploy(ten)), linked: true, want: mergeOf(deploy(ten))},
		{name: "a linked merge made at the moment of the task's own", other: new(deploy(nine)), linked: true, want: mergeOf(own)},
		{name: "a later merge of a pull request the issue no longer links", other: new(deploy(ten)), want: mergeOf(own)},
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
					must(t, records.PutPullRequest(ctx, tx, own))
					if tc.other != nil {
						must(t, records.PutPullRequest(ctx, tx, *tc.other))
					}
					if tc.linked {
						_, err := tx.Exec(ctx, `insert into pull_request_links (issue, repo, number) values ($1, $2, $3)`,
							key, tc.other.Repo, tc.other.Number)
						must(t, err)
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
