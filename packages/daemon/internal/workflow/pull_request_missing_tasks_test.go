package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Both sources of recovery instructions must tell the worker of task b, not its architect
// or the same role on task a, which started after b's worker reported.
func TestAMissingPullRequestNamesTheTopicOfItsOwnTasksImplementer(t *testing.T) {
	t.Parallel()
	const repo, branch = "sjawhar/legion", "legion/LEGION-208.b"
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		fact intake.Fact
	}{
		{"no pull request is open on b's branch", intake.PullRequestMissing{Issue: "LEGION-208", Repo: repo, Branch: branch, HandoffCommit: "head-b"}},
		{"b's pull request opens at another head than b's completion", intake.PullRequestOpened{Repo: repo, Number: 46, Branch: branch, Base: "main",
			HeadSHA: "pushed-b", UpdatedAt: at}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			running := func(id string, steps []string, agents []claim.Agent) planTask {
				return planTask{id: id, steps: steps, agents: agents, state: record.TaskRunning, place: stepPlace(1)}
			}
			seedTasks(t, pool, root.Key, root.Generation,
				running("a", []string{"implementer", "tester"}, []claim.Agent{"impl-a", "tester-a"}),
				running("b", []string{"implementer", "reviewer"}, []claim.Agent{"impl-b", "reviewer-b"}),
				planTask{id: "z", steps: []string{"implementer"}, agents: []claim.Agent{"impl-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedTaskBranch(t, pool, root.Key, "a", "legion/LEGION-208.a")
			seedTaskBranch(t, pool, root.Key, "b", branch)
			implA, implB := agentClaim(t, root.Key, "impl-a"), agentClaim(t, root.Key, "impl-b")
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
				implB, record.RunEntry{Entry: 1}, at.Add(-2*time.Minute), true)
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
				implA, record.RunEntry{Entry: 2}, at.Add(-time.Minute), true)
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: implB,
				StepTask: "b", StepPlace: 1, Entry: 1, HandoffCommit: "head-b"})
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: implA,
				StepTask: "a", StepPlace: 1, Entry: 2})

			if result := applyFacts(t, pool, engine)("fact-of-b", tc.fact); result.Refusal != nil || result.Unspent {
				t.Fatalf("%s = %+v (refusal %+v), want it spent with no refusal", tc.name, result, result.Refusal)
			}

			workers := outboxStrings(t, pool, `select payload->>'claim' from outbox where kind = 'cap_prompt'
				and issue = $1 and payload->>'body' like 'pull-request-missing: %' order by id`, root.Key)
			owners := outboxStrings(t, pool, `select payload->>'reason' from outbox where kind = 'notice'
				and issue = $1 and payload->>'kind' = 'pull-request-missing' order by id`, root.Key)
			if len(workers) != 1 || workers[0] != string(implB) || len(owners) != 0 {
				t.Fatalf("%s queued recovery for workers %v and %d architects, want only %s", tc.name, workers, len(owners), implB)
			}
			reasons := pullRequestRecoveryMessages(t, pool, root.Key)
			if len(reasons) != 1 || !strings.Contains(reasons[0], "head-b") || !strings.Contains(reasons[0], branch) {
				t.Fatalf("recovery for %s = %q, want one message naming its branch and report", implB, reasons)
			}
			if strings.Contains(reasons[0], "envoy_publish") || strings.Contains(reasons[0], string(implA)) {
				t.Errorf("the recovery asks a relay or names task a's worker: %q", reasons[0])
			}
		})
	}
}

func pullRequestRecoveryMessages(t *testing.T, pool *pgxpool.Pool, issue string) []string {
	t.Helper()
	return outboxStrings(t, pool, `select payload->>'body' from outbox where kind = 'cap_prompt'
		and issue = $1 and payload->>'body' like 'pull-request-missing: %' order by id`, issue)
}
