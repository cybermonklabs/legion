package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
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
	mustTake(t, "a person's merge of A's pull request into main", applyFactsRaw(t, f.pool, f.engine)("merged-a", intake.PullRequestMerged{
		Repo: pullA.Repo, Number: pullA.Number, HeadSHA: "head-a", MergeSHA: "merge-a", Base: "main", MergedAt: stepClock.Add(time.Hour)}))
	deliverStart(t, f.pool, f.issue.Key, "b", claim.RoleTester)
	tested := completedBy(t, f.issue.Key, claim.RoleTester, "test-b", "b", "pass")
	tested.Commit, tested.HandoffRecord = "head-b", "b-tested"
	tested.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "b", claim.RoleTester).Entry.Entry
	tested.AttestationRead = &intake.AttestationRead{Task: "b", Position: 1, Entry: tested.Entry,
		Head: "head-b", Inputs: map[string]string{"a": "head-a"}}
	mustTake(t, "B's tester passing A", applyFactsRaw(t, f.pool, f.engine)("b-tested", tested))
	if _, queued := f.queuedRead("a"); !queued {
		t.Fatal("A's ancestry read is not queued: the settle that moves B would not ask it again before B's merger")
	}
	read, queued := f.queuedRead("b")
	if !queued {
		t.Fatal("no ancestry read of B's head was queued after B's tester passed A")
	}
	f.answerRead(read, "head-b", map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", record.HeadReadKey("b"): "head-b"})
	b := tasksOf(t, f.pool, f.engine, f.issue.Key)["b"]
	at := issueAt(t, f.pool, f.issue.Key)
	mergers := len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "b"))
	if at != phase.Merging || b.State != record.TaskRunning || b.Place.Kind != record.PlaceMerge || mergers != 1 {
		t.Fatalf("after the read of B's head: issue in %s, B = state %s, place %+v, wait %q, %d merger starts of B queued; "+
			"want merging, B running at its merge, 1 merger start", at, b.State, b.Place, b.StepWait, mergers)
	}
}
