package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A completion that names no task is of the task whose step the entry it carries runs
// (record.ClaimTaskOf over intake.HandoffComplete.Entry), never of the step its claim's agent name
// runs. Tasks a and b each stand at their implementer's step with the names record.NameAgents
// gives them: a's agent is named for the role, `implementer`, and b's, the second agent of the
// role, has no name, so both run on the role's own claim, whose token ends in the name of a's
// agent. The implementer's row of a's step stands on entry 1 and the row of b's on entry 2. The
// completion of the role's own claim at entry 2 moves b to its review and leaves a implementing;
// the one at entry 1 then moves a.
//
// The fault it catches is the completion's task read from its claim's agent name (its control:
// completionScope reading record.Issue.StepOfAgent of the fact's agent, a's, under which the
// completion at b's entry is read on a, whose row stands on entry 1, and is refused as of an entry
// the row does not stand on, so b does not move).
func TestACompletionOfTheRolesOwnClaimIsOfTheTaskItsEntryRuns(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"", ""}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "a", "b")
	own := agentClaim(t, root.Key, claim.Agent(claim.RoleImplementer))
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: own, Entry: 1, StepTask: "a", StepPlace: 1, EntryRaisedAt: stepClock})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: own, Entry: 2, StepTask: "b", StepPlace: 1, EntryRaisedAt: stepClock})
	completion := func(task string, entry int64) intake.HandoffComplete {
		return intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleImplementer, Claim: own, Entry: entry,
			Summary: "done", Commit: "head-" + task, HandoffRecord: "implementer-" + task, HandoffVersion: 1}
	}
	apply := applyFacts(t, pool, engine)

	mustTake(t, "the completion at b's entry", apply("b-implemented", completion("b", 2)))
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))

	mustTake(t, "the completion at a's entry", apply("a-implemented", completion("a", 1)))
	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))
}
