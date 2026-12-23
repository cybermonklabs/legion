package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A implements; B, the task that merges, needs A and implements nothing (its one step is the
// tester's), and B keeps its own open pull request #45 throughout. A's implementer passes A, and a
// person merges A's pull request into main, so A stands on main and B's join ends without A's
// ancestry read. That read is still unanswered when the read of B's head answers. B's tester
// passes A, and the read of B's head stands, so B moves into its merge with a merger owed.
//
// The settle of that answer asks A's read again (read_attestations) before it owes B's merger
// (owe_task, with the obligation that names it), and it saves the obligation table, B's merger
// obligation in it, before it carries any effect. The carrier of A's read runs the move Save left
// for B's merger (runStarts, then writeMove), and the engine's start of the retro beside the merge
// loads the issue again (startStep, settleStart): that load must find B's merger obligation with
// its owed task kept, which the runner stores before the first carrier runs (corerun's apply).
// Where it kept each effect only after carrying it, the load found the obligation with no kept
// detail and the whole fact failed. The move into a merge must apply whatever another carried
// effect of the same step comes first: B stands at its merge with one merger start queued.
//
// Each step goes through the engine; A's read is the outbox row the test leaves unrun, as a read on
// its retry backoff after a GitHub error stays while another task's read answers. The read of B's
// head is answered with B's own head and A's merged head.
func TestAMergeOwedAfterAnotherCarriedEffectOfItsStepStartsItsMerger(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester"}, agents: []claim.Agent{"test-b"}, needs: []string{"a"}, state: record.TaskWaiting})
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
