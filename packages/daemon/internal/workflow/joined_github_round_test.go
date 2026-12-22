package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// GitHub's clean answer on the reviewer's approval moves a review step that runs alone (serial
// reviewer, to place 4), and moves no step of a join of the tester and the reviewer, whichever of
// the two leads it: the join stands at its lead's place and phase, and GitHub's answer reports no
// member of it. The plan is task a alone, its last step acceptance:owner so that no role stands at
// two steps (plan.Supported). Task a beside today's default task would be two tasks with no needs
// recorded, which holds the issue for its plan's unrecorded needs (record.SinksHold): the workflow
// core refuses to load it, and no case moves whatever the engine does. Each case checks that
// premise before GitHub answers.
func TestGitHubMergeStateDoesNotReportAJoinedReviewStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                            string
		at, reviewer, joined, wantPlace int
		stands                          phase.Phase
	}{
		{"tester first", 2, 3, 3, 2, phase.Testing},
		{"reviewer first", 2, 2, 3, 2, phase.Reviewing},
		{"serial reviewer", 3, 3, 0, 4, phase.Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			pool := migratedPool(t)
			roles := []string{"implementer", "tester", "reviewer", "acceptance:owner"}
			if tc.reviewer == 2 {
				roles[1], roles[2] = roles[2], roles[1]
			}
			root := reviewRoot()
			root.Phase, root.Status = tc.stands, PhaseStatus(tc.stands)
			seedIssue(t, pool, root)
			seedStepsPlan(t, pool, key, root.Generation, roles...)
			if tc.joined > 0 {
				if _, err := pool.Exec(t.Context(), `update plan_steps set together=true where issue=$1 and task='a' and position=$2`, key, tc.joined); err != nil {
					t.Fatal(err)
				}
			}
			seedAt(t, pool, root, tc.stands)
			seedMergeStatePullRequest(t, pool, record.MergeStateBlocked)
			pr := recordedPR(t, pool, key)
			if _, err := pool.Exec(t.Context(), `update plan_tasks set branch=$2 where issue=$1 and task='a'`, key, pr.Branch); err != nil {
				t.Fatal(err)
			}
			pr.Approval = &record.Approval{Yes: true, Head: pr.HeadSHA}
			seedPR(t, pool, pr)
			seedPhase(t, pool, record.PhaseRow{Issue: key, StepTask: "a", StepPlace: tc.reviewer,
				Role: claim.RoleReviewer, Claim: reviewClaim, CompletedAt: reviewTestedAt,
				HandoffCommit: pr.HeadSHA, HandoffRecord: "review", HandoffVersion: 1, Verdict: "pass",
				Decision: &record.ReviewDecision{State: "approved", Head: pr.HeadSHA, Entry: 1}})
			engine := testEngine(config.DesignGateRootIssues, nil)
			issue, tasks := issueOf(t, pool, engine, key), tasksOf(t, pool, engine, key)
			before, ok := tasks["a"]
			if len(tasks) != 1 || !ok || issue.Phase != tc.stands || issue.Hold != nil ||
				before.State != record.TaskRunning || before.Place != stepPlace(tc.at) || len(before.JoinReported) != 0 {
				t.Fatalf("UNKNOWN: before GitHub's answer the plan holds %d tasks, task a %s at %v with joined reports %v, and the issue stands in %s with hold %+v; "+
					"want task a alone, running at place %d with no joined report, and the issue in %s with no hold: the case's premise",
					len(tasks), before.State, before.Place, before.JoinReported, issue.Phase, issue.Hold, tc.at, tc.stands)
			}
			mustSpend(t, "GitHub's clean merge-state answer", applyFacts(t, pool, engine)("clean", intake.PullRequestMergeability{
				Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Base: pr.Base,
				MergeState: record.MergeStateClean, Mergeable: record.MergeabilityMergeable}))
			if got := recordedPR(t, pool, key); got.MergeState != record.MergeStateClean {
				t.Fatalf("GitHub's answer did not apply: %+v", got)
			}
			after := tasksOf(t, pool, engine, key)["a"]
			if after.Place != stepPlace(tc.wantPlace) || len(after.JoinReported) != 0 {
				t.Errorf("GitHub's answer left the task at %v with joined reports %v; want place %d and no joined report",
					after.Place, after.JoinReported, tc.wantPlace)
			}
		})
	}
}
