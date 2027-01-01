package record_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	. "github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

// commitIDWidths are the two whole commit ids a repository names: 40 hex digits in a SHA-1
// repository and 64 in a SHA-256 one.
var commitIDWidths = []int{40, 64}

// A merged pull request's confirmed final head, and the issue's merge snapshot that a confirmed
// head completes, are kept whole at either width: the record compares them whole, a head of the
// other width is another head, and nothing cuts a 64-digit head to 40.
func TestCommitIDFormsMergeConfirmationKeepsTheWholeHead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	records := NewStore()
	st := migratedStore(t)
	for _, width := range commitIDWidths {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			legacy, final, sha := strings.Repeat("a", width), strings.Repeat("b", width), strings.Repeat("c", width)
			other := 104 - width
			// Each width has its own pull requests: a pull request is one per repository and number,
			// and a confirmed head keeps it for the issue that confirmed it.
			number, snapshotNumber := 1000+width, 2000+width
			issue := issueFixture(fmt.Sprintf("LEGION-%d", 700+width))
			issue.Parent = nil
			pr := PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: number, Branch: "legion/" + issue.Key,
				State: PullRequestMerged, HeadSHA: legacy}
			inTx(t, st, func(tx pgx.Tx) {
				must(t, recordtest.WriteIssue(ctx, tx, records, issue))
				must(t, records.PutPullRequest(ctx, tx, pr))
			})
			assertPull := func(tx pgx.Tx, head string, confirmed bool) {
				t.Helper()
				got, err := records.PullRequestByNumber(ctx, tx, pr.Repo, pr.Number)
				must(t, err)
				if got == nil || got.HeadSHA != head || got.HeadConfirmed != confirmed || got.MergeSHA != sha {
					t.Fatalf("the stored pull request = %+v, want head %q confirmed=%t and merge commit %q", got, head, confirmed, sha)
				}
			}
			inTx(t, st, func(tx pgx.Tx) {
				commitOnly := Merge{Number: pr.Number, Repo: pr.Repo, SHA: sha}
				must(t, records.CompletePullRequestMerge(ctx, tx, issue.Key, issue.Generation, commitOnly))
				assertPull(tx, legacy, false)
				confirmed := Merge{Number: pr.Number, Repo: pr.Repo, SHA: sha, Head: final, HeadConfirmed: true}
				must(t, records.CompletePullRequestMerge(ctx, tx, issue.Key, issue.Generation, confirmed))
				must(t, records.CompletePullRequestMerge(ctx, tx, issue.Key, issue.Generation, confirmed))
				assertPull(tx, final, true)
				for _, conflict := range []Merge{
					{Number: pr.Number, Repo: pr.Repo, SHA: strings.Repeat("d", width)},
					{Number: pr.Number, Repo: pr.Repo, SHA: sha, Head: legacy, HeadConfirmed: true},
					{Number: pr.Number, Repo: pr.Repo, SHA: strings.Repeat("c", other)},
					{Number: pr.Number, Repo: pr.Repo, SHA: sha, Head: strings.Repeat("b", other), HeadConfirmed: true},
				} {
					if err := records.CompletePullRequestMerge(ctx, tx, issue.Key, issue.Generation, conflict); err == nil {
						t.Fatalf("complete the merge with %+v succeeded, want a conflict with the confirmed %d-digit head", conflict, width)
					}
					assertPull(tx, final, true)
				}
			})

			snapshot := issueFixture(fmt.Sprintf("LEGION-%d", 800+width))
			snapshot.Parent = nil
			at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
			inTx(t, st, func(tx pgx.Tx) {
				must(t, recordtest.WriteIssue(ctx, tx, records, snapshot))
				before := Merge{Number: snapshotNumber, Repo: snapshot.Repo, Head: legacy, SHA: sha, Base: "main", MergedAt: at}
				if written, err := records.PutMergeSnapshot(ctx, tx, snapshot.Key, before); err != nil || !written {
					t.Fatalf("seed the merge snapshot = %t, %v, want it written", written, err)
				}
				must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: snapshot.Key, Repo: snapshot.Repo, Number: snapshotNumber,
					Branch: "legion/" + snapshot.Key, HeadSHA: final, HeadConfirmed: true, MergeSHA: sha, State: PullRequestMerged}))
				merged, err := records.PullRequestByNumber(ctx, tx, snapshot.Repo, snapshotNumber)
				must(t, err)
				if merged == nil || merged.HeadSHA != final {
					t.Fatalf("the merged pull request = %+v, want its whole head %q", merged, final)
				}
				got, written, err := records.CompleteMergeSnapshot(ctx, tx, snapshot.Key, merged.MergeSnapshot())
				want := Merge{Number: snapshotNumber, Repo: snapshot.Repo, Head: final, HeadConfirmed: true, SHA: sha, Base: "main", MergedAt: at}
				if err != nil || !written || got != want {
					t.Fatalf("complete the merge snapshot = %+v, %t, %v, want %+v written", got, written, err, want)
				}
			})
			if got := readIssue(t, st, records, snapshot.Key).Merge; got.Head != final || !got.HeadConfirmed || got.SHA != sha {
				t.Fatalf("the stored merge = %+v, want the confirmed %d-digit head %q and merge commit %q", got, width, final, sha)
			}
		})
	}
}
