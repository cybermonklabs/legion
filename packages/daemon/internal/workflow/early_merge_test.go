package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestAnIssueReachingMergingWithItsPullRequestMergedWaitsInVerifying(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Retro, Generation: 1, Status: "retro", Rank: "U"}, phase.Retro)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: new(4)})
	implementer := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head",
		MergeSHA: "merge", Failing: []string{}, CheckRuns: []record.AttemptRun{}})

	engine := mergingEngine()
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "retro", intake.HandoffComplete{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, Generation: 1, Summary: "retro done", Commit: "head"}, completion(pool, engine, "retro"), engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("ApplyFact retro = %#v, %v", result, err)
	}
	assertPhase(t, pool, phase.Verifying)
	var lingering bool
	if err := pool.QueryRow(context.Background(), "select linger_until is not null from issues where key = 'LEGION-208'").Scan(&lingering); err != nil || lingering {
		t.Fatalf("the root lingers = %t, %v; want no linger while it waits", lingering, err)
	}
	assertOutboxCount(t, pool, "linger_close", 0)
	if started := superviseRequests(t, pool, "start"); len(started) != 0 {
		t.Fatalf("the move started %v, want nobody: no merger, and no role works verifying", started)
	}
	if check := productionCheck(t, pool, "LEGION-208"); check != nil {
		t.Fatalf("the production check = %+v, want none at the merge", check)
	}
	if got := messageBodies(t, pool); len(got) != 0 {
		t.Fatalf("Dispatch messages = %q, want none: the daemon posts no packet", got)
	}
}

func architectNotices(t *testing.T, pool *pgxpool.Pool) []record.Notice {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload->>'kind', coalesce(payload->>'role', ''), coalesce(payload->>'reason', '') from outbox where kind = 'notice' and payload->>'role' = 'architect' order by id")
	if err != nil {
		t.Fatalf("read notices: %v", err)
	}
	defer rows.Close()
	notices := []record.Notice{}
	for rows.Next() {
		var notice record.Notice
		if err := rows.Scan(&notice.Kind, &notice.Role, &notice.Reason); err != nil {
			t.Fatalf("scan notice: %v", err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate notices: %v", err)
	}
	return notices
}

func TestANonMergingTasksMergeIntoItsJoinBranchSettlesItsReviewRound(t *testing.T) {
	t.Parallel()
	const repo, branch, join = "sjawhar/legion", "legion/LEGION-208.b", "legion/LEGION-208.b.join"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskDone},
		planTask{id: "b", steps: []string{"implementer", "reviewer", "tester"}, agents: []claim.Agent{"implementer-2", "reviewer-2", "tester-2"},
			needs: []string{"a", "c"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-4"}, needs: []string{"b"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208.a")
	seedTaskBranch(t, pool, root.Key, "c", "legion/LEGION-208.c")
	seedTaskBranch(t, pool, root.Key, "b", branch)
	seedTaskBranch(t, pool, root.Key, "z", claim.IssueBranch(root.Key))
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: repo, Number: 45, Branch: branch, Base: join,
		HeadSHA: "head-b", Failing: []string{}, Cancelled: []string{}, CheckRuns: []record.AttemptRun{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked})
	reviewer := agentClaim(t, root.Key, "reviewer-2")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewer, StepTask: "b", StepPlace: 2,
		Decision: &record.ReviewDecision{State: "approved", Head: "head-b"}, HandoffRecord: "review-b", HandoffVersion: 1, Summary: "reviewed"})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}, reviewer,
		record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Task: b. Phase: reviewing. Pull request: #45."}, stepClock, true)
	seedClaimSession(t, pool, reviewer, "ses-reviewer-2")
	if got := tasksOf(t, pool, engine, root.Key)["b"]; got.State != record.TaskRunning || got.Place != stepPlace(2) {
		t.Fatalf("premise: task b is %s at %+v, want running at its review", got.State, got.Place)
	}

	mustTake(t, "the merge of #45 into "+join, applyFacts(t, pool, engine)("merged-45",
		intake.PullRequestMerged{Repo: repo, Number: 45, HeadSHA: "head-b", MergeSHA: "merge-b", Base: join}))

	if got := tasksOf(t, pool, engine, root.Key)["b"]; got.State != record.TaskRunning || got.Place.Kind != record.PlaceStep || got.Place.Position <= 2 {
		t.Errorf("after #45 merged into %s task b is %s at %+v, want it running past its review: the approval of head-b settles the round", join, got.State, got.Place)
	}
	if pr := storedPullRequest(t, pool, repo, 45); pr == nil || pr.State != record.PullRequestMerged || pr.Base != join || !pr.MergedAsOwn {
		t.Errorf("#45 after its merge into %s = %+v, want it merged there as task b's own merge", join, pr)
	}
	if closes := pullRequestCloses(t, pool); len(closes) != 0 {
		t.Errorf("the rows that close pull requests after #45 merged into %s = %+v, want none: b is not the task that merges", join, closes)
	}
	if told := noticesOf(t, pool, root.Key, record.NoticeKind("pr-merged-into-base")); len(told) != 0 {
		t.Errorf("%s holds pr-merged-into-base %+v after #45 merged into %s, want none", root.Key, told, join)
	}
}
