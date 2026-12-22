package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// S5 (INFRA-3570, s5-plan.md:74): a version of the plan that cancels the last unfinished task asks
// the workflow core's issue-final decision itself. Task a takes its own merge early, while b, which
// never started (s5UnstartedB), is unfinished; the owner stops b and gives version 2 of the plan,
// which holds a alone. No link holds the close and no boot is awaited, so the version enters the
// issue into verifying once, with no second take, no merger and no second taken merge: no later
// link or boot is there to ask. b holds no implementation work: Legion refuses a version that
// removes a task that holds some (removalRefusal), and the owner stops b before a's merge, since a
// waiting b that needs nothing would start at a's take.
//
// Controls: the same version while a link holds the close, which holds the issue out of verifying
// (the link's door then clears it: TestLinkOrBootClearsAnIssueWithNoMergeCandidate); and a version
// that keeps b, still at work at its first step, and changes only its text, so the issue still has
// unfinished work.
//
// The fault it catches: a version that asks no issue-final decision (afterVersion before
// recheckMerges), under which a, the plan's last selected task, stands done with its merge taken and
// the issue does not enter verifying until a link or the boot happens to recheck it.
func TestAVersionThatCancelsTheLastUnfinishedTaskEntersVerifying(t *testing.T) {
	t.Parallel()
	aOnly := plan.Task{ID: "a", Text: "Do a.", Steps: []plan.Step{{Role: "implementer"}}}
	for _, tc := range []struct {
		name     string
		link     bool
		cancel   bool
		version  []plan.Task
		verifies bool
	}{
		{name: "drops b, no hold", cancel: true, version: []plan.Task{aOnly}, verifies: true},
		{name: "drops b, a link holds the close", link: true, cancel: true, version: []plan.Task{aOnly}},
		{name: "keeps b, its text changed", version: []plan.Task{aOnly, {ID: "b", Text: "Do b. Again.", Steps: []plan.Step{{Role: "implementer"}}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), noCheckEngine()
			root := stepRoot(t, pool, phase.Implementing)
			sibling, b := s5Siblings()[0], record.TaskRunning
			if tc.cancel {
				sibling, b = s5UnstartedB(), record.TaskStopped
			}
			pulls := s5Merges(t, pool, root, s5TaskA(record.TaskRunning, s5AtMergePlace), sibling)
			if tc.cancel {
				stopTasks(t, pool, root.Key, root.Generation, "b")
			}
			apply := applyFacts(t, pool, engine)
			if tc.link {
				linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
			}
			own := pulls["a"]
			mustSpend(t, "GitHub's merge of a's own pull request", apply("s5-version-final-a-merged", intake.PullRequestMerged{Repo: own.Repo,
				Number: own.Number, MergeSHA: "merge-a", HeadSHA: "head-a", MergedAt: stepClock.Add(30 * time.Minute)}))
			if gotA, gotB := mergeTaskState(t, pool, root, "a"), mergeTaskState(t, pool, root, "b"); gotA != record.TaskDone || gotB != b {
				t.Fatalf("premise: after a's merge a stands %q and b %q, want a done early and b %q", gotA, gotB, b)
			}
			s5NotVerifying(t, pool, root, "a's early merge")
			mark := lastOutboxID(t, pool)
			mustTake(t, "version 2", apply("s5-version-final-version-2", laterVersion(t, root.Key, root.Generation, 2, tc.version...)))
			if want := len(tc.version) - 1; s5PlanTasks(t, pool, root, "b") != want {
				t.Fatalf("premise: version 2 left %d rows of b, want %d", s5PlanTasks(t, pool, root, "b"), want)
			}
			if !tc.verifies {
				s5NotVerifying(t, pool, root, "version 2, while the issue still has a hold or unfinished work")
				return
			}
			s5VerifiesOnce(t, pool, root, mark, "version 2, which cancels the last unfinished task")
			if n := s5TakenMerges(t, pool, root); n != 1 {
				t.Fatalf("%s holds %d taken merges, want a's alone: the move into verifying takes no merge", root.Key, n)
			}
			for _, start := range supervisesSince(t, pool, root.Key, mark) {
				if start.Op == "start" && start.Role == claim.RoleMerger {
					t.Fatalf("the move into verifying started a merger: %+v; want none", start)
				}
			}
		})
	}
}
