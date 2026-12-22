package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func personApprovalAt(head string, submitted time.Time) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: head, HeadSHA: head,
		Author: "a-writer", AuthorCanWrite: true, Body: "Approved on a maintainer account.", SubmittedAt: submitted}
}

func TestAPersonsApprovalDoesNotDecideAnOpenOrMergedPullRequestsRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, verdict string
		merged        bool
		want          phase.Phase
	}{
		{name: "the reviewer approves", verdict: "pass", want: phase.Accepting},
		{name: "the reviewer requests changes", verdict: "fail", want: phase.Implementing},
		{name: "the pull request merges before the reviewer approves", verdict: "pass", want: phase.Accepting, merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReview(t, pool, "green")
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
			mustTake(t, "a person's approval", apply("person-approval", personApprovalAt(headOne, reviewTestedAt)))
			assertPhase(t, pool, phase.Reviewing)
			mustTake(t, "merge state", apply("clean", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42,
				HeadSHA: headOne, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
			assertPhase(t, pool, phase.Reviewing)
			if tc.merged {
				mustTake(t, "the pull request merges", apply("merged", intake.PullRequestMerged{Repo: "sjawhar/legion",
					Number: 42, HeadSHA: headOne, MergeSHA: "merge"}))
				assertPhase(t, pool, phase.Reviewing)
			}
			if got := reviewerDecision(t, pool); got != nil {
				t.Fatalf("a person's GitHub approval recorded a decision: %+v", got)
			}
			mustTake(t, "the reviewer completes", apply("review-completion", reviewCompletion(t, pool, "LEGION-208", headOne, tc.verdict)))
			assertPhase(t, pool, tc.want)
		})
	}
}

func TestAPersonsApprovalCannotSubstituteForTheReviewersCommit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedReview(t, pool, "green")
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	mustTake(t, "push", apply("push", intake.Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208",
		Before: headOne, After: headTwo, Pusher: "legion-implementer[bot]"}))
	mustTake(t, "new head", apply("sync", intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: headTwo, Before: headOne}))
	mustTake(t, "a person's approval", apply("person-approval", personApprovalAt(headTwo, reviewTestedAt)))
	mustTake(t, "merge state", apply("clean", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42,
		HeadSHA: headTwo, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
	for _, tc := range []struct{ id, commit, code string }{
		{id: "old-head", commit: headOne, code: "REVIEW_HEAD_MOVED"},
		{id: "no-head", code: "VERDICT_COMMIT_REQUIRED"},
	} {
		result := apply(tc.id, reviewCompletion(t, pool, "LEGION-208", tc.commit, "pass"))
		if refusalCode(result) != tc.code {
			t.Fatalf("completion at %q = %+v, want %s", tc.commit, result.Refusal, tc.code)
		}
		assertPhase(t, pool, phase.Reviewing)
		if row := reviewerRow(t, pool); row.Completed() || row.Decision != nil {
			t.Fatalf("the person-approved head and invalid completion changed the reviewer row: %+v", row)
		}
	}
	mustTake(t, "reviewer approval of the current head", apply("current", reviewCompletion(t, pool, "LEGION-208", headTwo, "pass")))
	assertPhase(t, pool, phase.Accepting)
}

func TestAPersonsApprovalAfterCompletionCannotReplaceTheMergeState(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateUnread)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	mustTake(t, "reviewer approval", apply("reviewer", reviewCompletion(t, pool, "LEGION-208", headOne, "pass")))
	before := reviewerDecision(t, pool)
	if before == nil || before.State != "approved" || before.Head != headOne || before.Person {
		t.Fatalf("reviewer's decision = %+v, want its completion's approval", before)
	}
	mustTake(t, "person's approval", apply("person", personApprovalAt(headOne, reviewTestedAt)))
	assertPhase(t, pool, phase.Reviewing)
	if got := reviewerDecision(t, pool); !reflect.DeepEqual(got, before) {
		t.Fatalf("person's GitHub review changed the decision from %+v to %+v", before, got)
	}
	mustTake(t, "behind read", apply("behind", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42,
		HeadSHA: headOne, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBehind}))
	assertPhase(t, pool, phase.Reviewing)
	mustTake(t, "clean read", apply("clean", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42,
		HeadSHA: headOne, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean}))
	assertPhase(t, pool, phase.Accepting)
}
