package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A later version that makes a task that passed its steps merge by itself takes that task's merge
// through the merge's gate, as the engine's own move into a merge does (mergeAttested, the core's
// MergeGateJudgement). The plan attests: b, `implementer:b`, passed; a, `implementer:a`, which needs
// b, passed; c, `tester:c`, which needs b and attests it, runs its step; d, `implementer:d`, which
// needs a, waits. Version 2 gives d b in place of a, so no task needs a and a merges by itself. a's
// merge reads b, whose attester c has not reported, so the version is taken and a waits at its
// merge's gate: running at its last step, its wait the attestation (core/workflow's
// WaitsAtMergeGate), the read of its head queued, and no merger started.
//
// The fault it catches is an owed merge that skips the gate (its control: oweVersionMerges moving a
// into its merge and starting its merger directly, under which the merger starts at once, before
// c's report).
func TestAVersionThatMakesAPassedTaskMergeWaitsAtItsMergesGate(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, needs: []string{"b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester:c"}, agents: []claim.Agent{"test-c"}, needs: []string{"b"}, attests: []string{"b"},
			state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskWaiting})
	key := f.issue.Key
	c := keyed(t, "c", "", []string{"tester:c"}, "b")
	c.Attests = []string{"b"}
	mustTake(t, "version 2, in which d needs b in place of a", applyFactsRaw(t, f.pool, f.engine)("version-2", laterVersion(t, key, 1, 2,
		keyed(t, "b", "", []string{"implementer:b"}),
		keyed(t, "a", "", []string{"implementer:a"}, "b"),
		c,
		keyed(t, "d", "", []string{"implementer:d"}, "b"))))
	if starts := roleStartsOf(t, f.pool, key, claim.RoleMerger); len(starts) != 0 {
		t.Fatalf("the merger started %d times before c's report (%+v), want none while a waits at its merge's gate", len(starts), starts)
	}
	if a := tasksOf(t, f.pool, f.engine, key)["a"]; a.State != record.TaskRunning || a.Place != stepPlace(1) || a.StepWait != record.StepWaitAttestation {
		t.Fatalf("a after version 2 stands %s at %+v waiting %q, want running at its last step waiting for its attestation", a.State, a.Place, a.StepWait)
	}
	if _, queued := f.queuedRead("a"); !queued {
		t.Fatal("a at its merge's gate queued no read of its head")
	}
}
