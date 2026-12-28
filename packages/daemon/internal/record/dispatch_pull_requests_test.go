package record_test

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestDispatchsPullRequestsAreWrittenWithTheirProtectionAndOnlyAChangeIsReturned(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	other := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-209", Title: "other", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	at := time.Date(2026, 12, 27, 7, 0, 0, 0, time.UTC)
	open := record.DispatchPull{Repo: "acme/widgets", Number: 42, Head: "h1", State: record.PullRequestOpen, Base: "main"}
	merged := record.DispatchPull{Repo: "acme/widgets", Number: 42, Head: "h1", Merge: "m1", State: record.PullRequestMerged, Base: "main", Protected: true}
	numbers := func(prs []record.PullRequest) []int {
		var got []int
		for _, pr := range prs {
			got = append(got, pr.Number)
		}
		return got
	}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, phase.Implementing)
		seedAt(t, tx, other, phase.Implementing)
		must(t, records.PutPullRequest(t.Context(), tx, record.PullRequest{Issue: other.Key, Repo: "acme/widgets", Number: 50,
			Branch: "legion/LEGION-209", HeadSHA: "o1", Failing: []string{}, State: record.PullRequestOpen}))
		legacy, err := record.DispatchPullRequestRows(t.Context(), tx, other.Key)
		must(t, err)
		if len(legacy) != 0 {
			t.Fatalf("a row Dispatch never answered for is read as Dispatch's: %+v", legacy)
		}

		changed, err := record.PutDispatchPullRequests(t.Context(), tx, issue.Key, []record.DispatchPull{open,
			{Repo: "acme/widgets", Number: 50, Head: "stolen", State: record.PullRequestOpen, Base: "main"}}, at)
		must(t, err)
		if got := numbers(changed); !slices.Equal(got, []int{42}) {
			t.Fatalf("the first write changed %v, want #42 alone: #50 is another issue's", got)
		}
		if pr := changed[0]; pr.Issue != issue.Key || pr.HeadSHA != "h1" || pr.State != record.PullRequestOpen ||
			pr.DispatchProtected == nil || *pr.DispatchProtected {
			t.Fatalf("#42 reads %+v, want LEGION-208's open row at h1 that Dispatch answered unprotected", pr)
		}
		kept, err := records.PullRequestByNumber(t.Context(), tx, "acme/widgets", 50)
		must(t, err)
		if kept == nil || kept.Issue != other.Key || kept.HeadSHA != "o1" || kept.DispatchProtected != nil {
			t.Fatalf("another issue's #50 reads %+v after the write, want it as it was", kept)
		}

		again, err := record.PutDispatchPullRequests(t.Context(), tx, issue.Key, []record.DispatchPull{open}, at.Add(time.Minute))
		must(t, err)
		if len(again) != 0 {
			t.Fatalf("the same snapshot written again changed %v, want nothing", numbers(again))
		}

		changed, err = record.PutDispatchPullRequests(t.Context(), tx, issue.Key, []record.DispatchPull{merged}, at.Add(2*time.Minute))
		must(t, err)
		if len(changed) != 1 || changed[0].State != record.PullRequestMerged || changed[0].MergeSHA != "m1" ||
			changed[0].DispatchProtected == nil || !*changed[0].DispatchProtected {
			t.Fatalf("the merge changed %+v, want #42 merged at m1, protected", changed)
		}

		withdrawn := merged
		withdrawn.Protected = false
		changed, err = record.PutDispatchPullRequests(t.Context(), tx, issue.Key, []record.DispatchPull{withdrawn}, at.Add(3*time.Minute))
		must(t, err)
		if len(changed) != 1 || changed[0].DispatchProtected == nil || *changed[0].DispatchProtected {
			t.Fatalf("Dispatch's later reading of #42 as not protected changed %+v, want the row to hold Dispatch's current answer", changed)
		}
		moved := open
		moved.Head = "h2"
		changed, err = record.PutDispatchPullRequests(t.Context(), tx, issue.Key, []record.DispatchPull{moved}, at.Add(4*time.Minute))
		must(t, err)
		rows, err := record.DispatchPullRequestRows(t.Context(), tx, issue.Key)
		must(t, err)
		if len(changed) != 1 || len(rows) != 1 || rows[0].State != record.PullRequestOpen || rows[0].HeadSHA != "h2" {
			t.Fatalf("Dispatch's later reading of #42 open at h2 changed %v and left %+v, want the row to hold Dispatch's current reading", numbers(changed), rows)
		}
	})
}

// TestADispatchMergeThatNamesNoHeadKeepsTheRecordedHead: Dispatch's snapshot is the only writer of
// a merge. A merged pull request that names no head writes nothing, so the row keeps its recorded
// head, unconfirmed, and an implementer's completion at that head is not refused as "merged at
// head , not at this commit".
func TestADispatchMergeThatNamesNoHeadKeepsTheRecordedHead(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	at := time.Date(2026, 12, 27, 7, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, phase.Implementing)
		open := record.DispatchPull{Repo: "acme/widgets", Number: 42, Head: "h1", State: record.PullRequestOpen, Base: "main"}
		_, err := record.PutDispatchPullRequests(t.Context(), tx, issue.Key, []record.DispatchPull{open}, at)
		must(t, err)

		for _, head := range []string{"", "  "} {
			headless := record.DispatchPull{Repo: "acme/widgets", Number: 42, Head: head, Merge: "m1", State: record.PullRequestMerged, Base: "main", Protected: true}
			changed, err := record.PutDispatchPullRequests(t.Context(), tx, issue.Key, []record.DispatchPull{headless}, at.Add(time.Minute))
			must(t, err)
			if len(changed) != 0 {
				t.Fatalf("a merge that names head %q changed %+v, want nothing", head, changed)
			}
			rows, err := record.DispatchPullRequestRows(t.Context(), tx, issue.Key)
			must(t, err)
			if len(rows) != 1 || rows[0].HeadSHA != "h1" || rows[0].HeadConfirmed || rows[0].State != record.PullRequestOpen {
				t.Fatalf("after a merge that names head %q the row reads %+v, want #42 open at h1, unconfirmed", head, rows)
			}
		}
	})
}
