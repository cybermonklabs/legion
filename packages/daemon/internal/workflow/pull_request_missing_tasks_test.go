package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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

			reasons := outboxStrings(t, pool, `select payload->>'reason' from outbox where kind = 'notice' and issue = $1
				and payload->>'kind' = 'pull-request-missing' order by id`, root.Key)
			if len(reasons) != 1 {
				t.Fatalf("%s told the architect pull-request-missing %d times, want once: %q", tc.name, len(reasons), reasons)
			}
			if want := "`" + notify.RoleTopicPrefix + string(implB) + "`"; !strings.Contains(reasons[0], want) {
				t.Errorf("the notice names no topic %q, b's implementer: %q", want, reasons[0])
			}
			if strings.Contains(reasons[0], string(implA)) {
				t.Errorf("the notice names %s, the agent the implementer's row now names, though b's step is another agent's: %q", implA, reasons[0])
			}
		})
	}
}
