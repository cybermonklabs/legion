package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAMergeOwedAfterAnotherCarriedEffectOfItsStepStartsItsMerger(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"test-b"}, needs: []string{"a"}, state: record.TaskWaiting})
	ranBefore(t, f.pool, f.issue.Key, f.issue.Generation, "b", "test-b")
	mustTake(t, "A's implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
	pullA := f.pulls["a"]
	pullA.State, pullA.MergeSHA, pullA.Base, pullA.MergedAt = record.PullRequestMerged, "merge-a", "main", stepClock.Add(time.Hour)
	seedPR(t, f.pool, pullA)
	settleOnce(t, f.pool, f.engine, f.issue.Key)
	deliverStart(t, f.pool, f.issue.Key, "b", claim.RoleTester)
	tested := completedBy(t, f.issue.Key, claim.RoleTester, "test-b", "b", "pass")
	tested.Commit, tested.HandoffRecord = "head-b", "b-tested"
	tested.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "b", claim.RoleTester).Entry.Entry
	mustTake(t, "B's tester passing A", applyFactsRaw(t, f.pool, f.engine)("b-tested", tested))
	b := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
	at := issueAt(t, f.pool, f.issue.Key)
	mergers := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "b"))
	if at != phase.Merging || b.State != record.TaskRunning || b.Place.Kind != record.PlaceMerge || mergers != 1 {
		t.Fatalf("after B's tester passed A: issue in %s, B = state %s, place %+v, wait %q, %d merger starts of B queued; "+
			"want merging, B running at its merge, 1 merger start", at, b.State, b.Place, b.StepWait, mergers)
	}
}
