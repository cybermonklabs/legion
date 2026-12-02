package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// TestStoredPullRequestIsTheStoresReadBack writes each record with PutPullRequest, reads it back
// with PullRequest, and requires the record read to be the one StoredPullRequest answers without
// a database, by reflect's equality: so the round trip a test that starts no database applies
// (classify's stored) is the store's. The records hold nil lists and empty ones at every level,
// times to the nanosecond, before the Unix epoch and Go's zero time, and every field of the record.
func TestStoredPullRequestIsTheStoresReadBack(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	at := time.Date(2026, 10, 1, 12, 30, 45, 123456789, time.UTC)
	before1970 := time.Date(1969, 12, 31, 23, 59, 59, 999999999, time.UTC)
	one := 1
	run := func(lists bool) *HeadRun {
		r := &HeadRun{Anchor: Judgement{HeadSHA: "h0", CheckedHead: "h0", Generation: 2, Snapshot: "s2", StateReadAt: at,
			NullMergeableSince: before1970, ReviewsRequested: &one}, Since: at.Add(time.Nanosecond),
			Steps: []RunStep{{Head: "h1", Before: "h0", Sender: "dev", SyncedAt: at.Add(3 * time.Nanosecond)},
				{Settlement: &Settlement{Head: "h1", Generation: 3, Snapshot: "s3"}}, {Reopened: true}}}
		if lists {
			r.Anchor.Failing, r.Anchor.Cancelled, r.Anchor.CheckRuns, r.Anchor.Statuses, r.Anchor.Moves = []string{}, []string{}, []AttemptRun{}, []CommitStatus{}, []Move{}
			r.Pushes, r.Names, r.Settled = []ClassifiedPush{}, []Named{}, []Settlement{}
			r.Steps[1].Settlement.CheckRuns, r.Steps[1].Settlement.Failing = []AttemptRun{}, []string{}
			r.Steps[1].Settlement.Cancelled, r.Steps[1].Settlement.Statuses = []string{}, []CommitStatus{}
		}
		return r
	}
	full := PullRequest{Repo: "acme/widgets", Number: 7, Branch: "legion/full", Base: "main", BaseMoved: "b1", HeadSHA: "h1",
		HeadUpdatedAt: at, CheckedHead: "h1", Failing: []string{"ci", "agg"}, Cancelled: []string{"e2e"},
		CheckRuns: []AttemptRun{{Name: "ci", ID: 9, Head: "h1", Conclusion: RunFailed, GitHubConclusion: "failure"},
			{Name: "lint", ID: 4, Head: "h0", Conclusion: RunSkipped}, {Name: "old", ID: 1}},
		Generation: 5, Snapshot: "s5",
		Statuses: []CommitStatus{{Context: "deploy", State: CommitStatusSuccess, CreatedAt: at.Add(7 * time.Nanosecond), Head: "h1"}},
		SettledHeads: []Settlement{{Head: "h0", CheckRuns: []AttemptRun{{Name: "ci", ID: 8, Head: "h0", Conclusion: RunSucceeded}, {Name: "x", ID: 2, Head: ""}}, Generation: 4, Snapshot: "s4", Failing: []string{}, Cancelled: nil,
			Statuses: []CommitStatus{{Context: "deploy", State: CommitStatusFailure, CreatedAt: before1970, Head: "h9"}}}},
		Pushes: []ClassifiedPush{{SHA: "h2", Before: "h1", Sender: "dev"}, {SHA: "h3", ByReviewApp: true}},
		Moves: []Move{{Before: "h0", SHA: "h1", Pushed: true, Repeats: []ClassifiedPush{{SHA: "h1", Before: "h0"}}},
			{Before: "h1", SHA: "h0", Repeats: []ClassifiedPush{}}},
		Run:        run(false),
		ReviewSeen: ReviewOrder{ID: 77, SubmittedAt: at.Add(11 * time.Nanosecond)}, State: PullRequestClosed,
		Mergeability: MergeabilityMergeable, MergeState: MergeStateBlocked, ReviewsRequested: &one, HeadChecks: HeadChecksConcluded,
		NullMergeableReads: 2, NullMergeableSince: before1970, EvidenceReadAt: at.Add(999 * time.Nanosecond), StateReadAt: at.Add(1001 * time.Nanosecond),
		ConflictingHead: "h1", ConflictRead: &ConflictRead{Head: "h1", Base: "main", At: at.Add(5 * time.Nanosecond)},
		MergeForward: &MergeForward{Head: "h1", Base: "main", Role: claim.RoleImplementer, Phase: phase.Reviewing, Why: ConflictMergeNext,
			AskedAt: at.Add(13 * time.Nanosecond), Earlier: []LandedMergeForward{{Head: "h0", Landed: "h1"}}},
		ConflictNotice: &ConflictNoticeState{Head: "h1", Generation: 3, Phase: phase.Reviewing, Delivered: true},
		MergeSHA:       "m1"}
	// Several remembered fences of each kind, in an order neither lexical nor by generation, so a
	// read that sorted or reversed them would differ from the store's: the order decides which
	// fence the fold lets go at its bound.
	full.SettledHeads = append(full.SettledHeads, Settlement{Head: "h7", Generation: 9, Snapshot: "s9"},
		Settlement{Head: "h2", Generation: 1, Snapshot: "s1", Failing: []string{"lint"}})
	full.Run.Settled = []Settlement{{Head: "h5", Generation: 1, Snapshot: "s1", CheckRuns: []AttemptRun{{Name: "ci", ID: 1, Head: "h5"}}},
		{Head: "h0", Generation: 3, Snapshot: "s3"}, {Head: "h3", Generation: 2, Snapshot: "s2", Statuses: []CommitStatus{}}}
	empty := PullRequest{Repo: "acme/widgets", Number: 8, Branch: "legion/empty", HeadSHA: "h0", State: PullRequestOpen,
		Failing: []string{}, Cancelled: []string{}, CheckRuns: []AttemptRun{}, Statuses: []CommitStatus{}, SettledHeads: []Settlement{},
		Pushes: []ClassifiedPush{}, Moves: []Move{}, Run: run(true)}
	// StoredPullRequest copies each column outside JSON by name, so a field PullRequest gains passes
	// the round trip below however StoredPullRequest drops it while this record leaves it zero. It
	// leaves none zero but Issue, which each case sets, and this holds without a database.
	for i, v := 0, reflect.ValueOf(full); i < v.NumField(); i++ {
		if f := v.Type().Field(i); f.IsExported() && f.Name != "Issue" && v.Field(i).IsZero() {
			t.Errorf("the record of every field leaves %s zero", f.Name)
		}
	}
	st := migratedStore(t)
	cases := map[string]PullRequest{
		"nil lists and zero times": {Repo: "acme/widgets", Number: 9, Branch: "legion/nil", HeadSHA: "h0", State: PullRequestOpen},
		"empty lists":              empty,
		"every field":              full,
	}
	n := 0
	for name, pr := range cases {
		n++
		key := "LEGION-" + string(rune('0'+n)) + "70"
		pr.Issue = key
		want, err := StoredPullRequest(pr)
		if err != nil {
			t.Fatalf("%s: StoredPullRequest: %v", name, err)
		}
		var got *PullRequest
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.PutIssue(ctx, tx, issueFixture(key)))
			must(t, records.PutPullRequest(ctx, tx, pr))
		})
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			got, err = records.PullRequest(ctx, tx, key)
			must(t, err)
		})
		if got == nil {
			t.Fatalf("%s: the store read back no pull request", name)
		}
		if !reflect.DeepEqual(*got, want) {
			t.Errorf("%s: the store read back\n%#v\nand StoredPullRequest answered\n%#v", name, *got, want)
		}
	}
	// Two remembered fences of one head are refused by both.
	twice := PullRequest{Issue: "LEGION-999", SettledHeads: []Settlement{{Head: "h0"}, {Head: "h0"}}}
	if _, err := StoredPullRequest(twice); err == nil {
		t.Error("StoredPullRequest took two remembered fences of one head")
	}
}
