package workflow

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge event that names no head (an empty head_sha) records the merge at the head the record
// holds, never at no head (merged). So the task's own pull request stands merged at that head: the
// implementer's completion at another commit is refused HANDOFF_NO_PULL_REQUEST with words that name
// the recorded head, and its completion at the recorded head is taken and moves the issue to
// testing. Merged at no head, the pull request could hold no completion at all, and the task would
// stay in implementing. The control is the same merge naming the recorded head.
func TestAMergeThatNamesNoHeadMergesAtTheHeadTheRecordHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		head string
	}{
		{name: "the merge names no head", head: ""},
		{name: "the merge names the head", head: "merged-0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION",
				Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208",
				HeadSHA: "merged-0", Failing: []string{}})
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := applyFacts(t, pool, engine)
			mustTake(t, "the merge", apply("the merge", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-0", HeadSHA: tc.head, Base: "main"}))
			if pr := recordedPR(t, pool, "LEGION-208"); pr.State != record.PullRequestMerged || pr.HeadSHA != "merged-0" {
				t.Fatalf("the pull request = %s at head %q, want merged at the recorded head merged-0", pr.State, pr.HeadSHA)
			}
			implementer := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
			other, err := intake.ApplyFact(ctx, countedFixturePool(pool), "api", "implement-0", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer,
				Claim: implementer, Commit: "handoff-0", HandoffRecord: "implement-record-0", HandoffVersion: 1}, completion(pool, engine, "implement-0"), engine, admissionStub{})
			if err != nil {
				t.Fatalf("ApplyFact the completion at another commit: %v", err)
			}
			if other.Refusal == nil || other.Refusal.Code != "HANDOFF_NO_PULL_REQUEST" ||
				!strings.Contains(other.Refusal.Message, "is merged at head merged-0, not at this completion's commit handoff-0") {
				t.Fatalf("the completion at another commit answered %+v, want 409 HANDOFF_NO_PULL_REQUEST naming the merged head merged-0", other.Refusal)
			}
			assertPhase(t, pool, phase.Implementing)
			if result := complete(t, pool, engine, "implement-1", intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer,
				Claim: implementer, Commit: "merged-0", HandoffRecord: "implement-record-1", HandoffVersion: 1}); result.Refusal != nil {
				t.Fatalf("the completion at the merged head merged-0 is refused: %+v", result.Refusal)
			}
			assertPhase(t, pool, phase.Testing)
		})
	}
}
