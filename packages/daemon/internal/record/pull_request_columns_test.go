package record

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestStoredPullRequestIsTheStoresReadBack(t *testing.T) {
	ctx := context.Background()
	records := NewStore()
	at := time.Date(2026, 10, 1, 12, 30, 45, 123456789, time.UTC)
	before1970 := time.Date(1969, 12, 31, 23, 59, 59, 999999999, time.UTC)
	one := 1
	concluded := []AttemptRun{{Name: "ci", ID: 7, Head: "h0", Conclusion: RunFailed, GitHubConclusion: "failure", AppID: 12,
		Verdict: RunVerdict{ID: 6, Conclusion: RunFailed, GitHubConclusion: "failure"}}}
	review := &ReviewDecision{State: "approved", Head: "h1", ReviewID: 78,
		PullRequest: &StepPullRequest{Repo: "acme/widgets", Number: 7}}
	full := PullRequest{Issue: "LEGION-170", Task: "not-stored-by-put", Linked: true,
		Repo: "acme/widgets", Number: 7, Branch: "legion/full", Base: "main", BaseMoved: "b1", HeadSHA: "h1",
		HeadUpdatedAt: at.In(time.FixedZone("ahead", 3600)), Draft: true, DraftAt: at, DraftChangedAt: at,
		CheckedHead: "h1", Failing: []string{"ci", "agg"}, Cancelled: []string{"e2e"},
		CheckRuns: []AttemptRun{{Name: "ci", ID: 9, Head: "h1", Conclusion: RunFailed, GitHubConclusion: "failure", AppID: 12,
			Verdict: RunVerdict{ID: 8, Conclusion: RunFailed, GitHubConclusion: "failure"}},
			{Name: "lint", ID: 4, Head: "h0", Conclusion: RunSkipped}, {Name: "old", ID: 1}},
		Generation: 5, Snapshot: "s5",
		Statuses: []CommitStatus{{Context: "deploy", State: CommitStatusSuccess, CreatedAt: at, Head: "h1"}},
		SettledHeads: []Settlement{
			{Head: "h0", Generation: 4, Snapshot: "s4", Failing: []string{}, Concluded: concluded,
				CheckRuns: []AttemptRun{{Name: "ci", ID: 8, Head: "h0", Conclusion: RunSucceeded}, {Name: "x", ID: 2}},
				Statuses:  []CommitStatus{{Context: "deploy", State: CommitStatusFailure, CreatedAt: before1970, Head: "h9"}}},
			{Head: "h7", Generation: 9, Snapshot: "s9"}, {Head: "h2", Generation: 1, Snapshot: "s1", Failing: []string{"lint"}},
		},
		Pushes: []ClassifiedPush{{SHA: "h2", Before: "h1", Sender: "dev"}, {SHA: "h3", ByReviewApp: true}},
		Moves: []Move{{Before: "h0", SHA: "h1", Pushed: true, Repeats: []ClassifiedPush{{SHA: "h1", Before: "h0"}}},
			{Before: "h1", SHA: "h0", Repeats: []ClassifiedPush{}}},
		Run: &HeadRun{
			Anchor: Judgement{HeadSHA: "h0", CheckedHead: "h0", Generation: 2, Snapshot: "s2", StateReadAt: at,
				NullMergeableSince: before1970, ReviewsRequested: &one}, Since: at.Add(time.Nanosecond),
			Pushes: []ClassifiedPush{{SHA: "h1", Before: "h0", Sender: "dev"}},
			Names:  []Named{{Before: "h0", SHA: "h1", Sender: "dev", At: at}},
			Steps: []RunStep{{Head: "h1", Before: "h0", Sender: "dev", SyncedAt: at.Add(3 * time.Nanosecond)},
				{Settlement: &Settlement{Head: "h1", Generation: 3, Snapshot: "s3", Concluded: concluded}}, {Reopened: true}},
			Settled: []Settlement{{Head: "h5", Generation: 1, Snapshot: "s1", Concluded: concluded,
				CheckRuns: []AttemptRun{{Name: "ci", ID: 1, Head: "h5"}}},
				{Head: "h0", Generation: 3, Snapshot: "s3"}, {Head: "h3", Generation: 2, Snapshot: "s2", Statuses: []CommitStatus{}}},
		},
		ReviewSeen: ReviewOrder{ID: 77, SubmittedAt: at.Add(11 * time.Nanosecond)}, DismissedReviewIDs: []int64{31, 22},
		ReviewApplied: ReviewOrder{ID: 78, SubmittedAt: at.Add(2 * time.Microsecond)}, ReviewAppliedHead: "h1",
		ReviewFences: map[string]ReviewOrder{"h0": {ID: 65, SubmittedAt: before1970}},
		DirectReview: &DirectReview{Order: ReviewOrder{ID: 79, SubmittedAt: at}, Head: "h1", Decision: review}, ReviewDecision: review,
		State: PullRequestMerged, Mergeability: MergeabilityMergeable, MergeState: MergeStateBlocked,
		ReviewsRequested: &one, HeadChecks: HeadChecksConcluded, NullMergeableReads: 2, NullMergeableSince: before1970,
		EvidenceReadAt: at.Add(999 * time.Nanosecond), StateReadAt: at.Add(1001 * time.Nanosecond), MergeReadFence: at,
		ConflictingHead: "h1", ConflictRead: &ConflictRead{Head: "h1", Base: "main", At: at.Add(5 * time.Nanosecond)},
		ForwardRead: &ForwardRead{
			ForwardMergeRead: ForwardMergeRead{ID: "read-7", Generation: 5, Task: "not-stored-by-put",
				Repo: "acme/widgets", Number: 7, BaseBranch: "main", From: "h0", Head: "h1", Carry: true},
			Answer: &dispatch.ForwardMergeAnswer{Read: true, Base: "b1", From: "h0", To: "h1",
				ForwardMergeOnly: true, BaseMergesOnly: new(true), ConflictMerges: []string{}},
			Clean: true,
		},
		ConflictNotice: &ConflictNoticeState{Head: "h1", Generation: 3, Phase: phase.Reviewing, Delivered: true},
		MergeSHA:       "m1", MergedAt: at.Add(31 * time.Nanosecond), MergedAsOwn: true,
	}
	v := reflect.ValueOf(full)
	for i := range v.NumField() {
		if f := v.Type().Field(i); f.IsExported() && v.Field(i).IsZero() {
			t.Errorf("the full record leaves %s zero", f.Name)
		}
	}
	empty := PullRequest{Issue: "LEGION-270", Repo: "acme/widgets", Number: 8, Branch: "legion/empty",
		Base: "main", HeadSHA: "h0", State: PullRequestOpen, Generation: 1,
		Failing: []string{}, Cancelled: []string{}, CheckRuns: []AttemptRun{}, Statuses: []CommitStatus{}, SettledHeads: []Settlement{},
		Pushes: []ClassifiedPush{}, Moves: []Move{}, DismissedReviewIDs: []int64{}, ReviewFences: map[string]ReviewOrder{},
		ForwardRead: &ForwardRead{ForwardMergeRead: ForwardMergeRead{ID: "pending-8", Generation: 1,
			Repo: "acme/widgets", Number: 8, BaseBranch: "main", From: "approved", Head: "h0"}},
		Run: &HeadRun{Anchor: Judgement{Failing: []string{}, Cancelled: []string{}, CheckRuns: []AttemptRun{}, Statuses: []CommitStatus{}, Moves: []Move{}},
			Pushes: []ClassifiedPush{}, Names: []Named{}, Settled: []Settlement{},
			Steps: []RunStep{{Settlement: &Settlement{CheckRuns: []AttemptRun{}, Failing: []string{}, Cancelled: []string{},
				Concluded: []AttemptRun{}, Statuses: []CommitStatus{}}}}}}
	nilLists := PullRequest{Issue: "LEGION-370", Repo: "acme/widgets", Number: 9, Branch: "legion/nil", HeadSHA: "h0", State: PullRequestOpen}
	wantNil := nilLists
	wantNil.Cancelled, wantNil.Statuses, wantNil.Pushes, wantNil.Moves = []string{}, []CommitStatus{}, []ClassifiedPush{}, []Move{}

	wantEmpty := empty
	wantEmpty.DismissedReviewIDs, wantEmpty.ReviewFences, wantEmpty.SettledHeads = nil, nil, nil
	emptyRun := *empty.Run
	emptyRun.Anchor.Statuses, emptyRun.Anchor.Moves, emptyRun.Names, emptyRun.Settled = nil, nil, nil, nil
	emptyFence := *empty.Run.Steps[0].Settlement
	emptyFence.Concluded, emptyFence.Statuses = nil, nil
	emptyRun.Steps = []RunStep{{Settlement: &emptyFence}}
	wantEmpty.Run = &emptyRun

	wantFull := full
	wantFull.Task, wantFull.Linked, wantFull.Draft = "", false, false
	wantFull.DraftAt, wantFull.DraftChangedAt = time.Time{}, time.Time{}
	wantFull.HeadUpdatedAt = at.Truncate(time.Microsecond).Local()
	wantFull.ReviewSeen.SubmittedAt = full.ReviewSeen.SubmittedAt.Truncate(time.Microsecond).Local()
	wantFull.ReviewApplied.SubmittedAt = full.ReviewApplied.SubmittedAt.Truncate(time.Microsecond).Local()
	wantFull.NullMergeableSince = before1970.Truncate(time.Microsecond).Local()
	wantFull.EvidenceReadAt = full.EvidenceReadAt.Truncate(time.Microsecond).Local()
	wantFull.StateReadAt = full.StateReadAt.Truncate(time.Microsecond).Local()
	wantFull.MergedAt = full.MergedAt.Truncate(time.Microsecond).Local()
	wantFull.Moves = slices.Clone(full.Moves)
	wantFull.Moves[1].Repeats = nil

	zero := time.Time{}.Local()
	for _, want := range []*PullRequest{&wantNil, &wantEmpty} {
		want.HeadUpdatedAt, want.ReviewSeen.SubmittedAt, want.ReviewApplied.SubmittedAt = zero, zero, zero
		want.NullMergeableSince, want.EvidenceReadAt, want.StateReadAt = zero, zero, zero
	}
	for _, want := range []*PullRequest{&wantNil, &wantEmpty, &wantFull} {
		want.MergeReadFence = zero
	}

	st := migratedStore(t)
	for _, tc := range []struct {
		name     string
		pr, want PullRequest
	}{
		{"nil lists and zero times", nilLists, wantNil},
		{"empty lists and pending forward read", empty, wantEmpty},
		{"every field", full, wantFull},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read, err := StoredPullRequest(tc.pr)
			must(t, err)
			compareStoredPullRequests(t, "StoredPullRequest", read, tc.want)
			inTx(t, st, func(tx pgx.Tx) {
				must(t, writeIssue(ctx, tx, records, issueFixture(tc.pr.Issue)))
				must(t, records.PutPullRequest(ctx, tx, tc.pr))
			})
			inTx(t, st, func(tx pgx.Tx) {
				got, err := records.PullRequestByNumber(ctx, tx, tc.pr.Repo, tc.pr.Number)
				must(t, err)
				if got == nil {
					t.Fatal("the store read back no pull request")
				}
				compareStoredPullRequests(t, "Postgres", *got, tc.want)
			})
		})
	}
}

func compareStoredPullRequests(t *testing.T, via string, got, want PullRequest) {
	t.Helper()
	if got.readBy != want.readBy {
		t.Errorf("%s read source = %q, want %q", via, got.readBy, want.readBy)
	}
	a, b := reflect.ValueOf(got), reflect.ValueOf(want)
	for i := range a.NumField() {
		if field := a.Type().Field(i); field.IsExported() {
			got, want := a.Field(i).Interface(), b.Field(i).Interface()
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s read %s = %#v, want %#v", via, field.Name, got, want)
			}
		}
	}
}

func TestStoredPullRequestRefusesDuplicateSettledHeads(t *testing.T) {
	twice := []Settlement{{Head: "h0"}, {Head: "h0"}}
	for _, pr := range []PullRequest{{SettledHeads: twice}, {Run: &HeadRun{Settled: twice}}} {
		if _, err := StoredPullRequest(pr); err == nil {
			t.Error("StoredPullRequest took two remembered fences of one head")
		}
	}
}
