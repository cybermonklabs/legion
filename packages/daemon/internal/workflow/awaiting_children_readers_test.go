package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAWaitingParentThatLeavesTheWorkflowTakesItsHeldStartWithIt(t *testing.T) {
	t.Parallel()
	t.Run("a root a person moves to the backlog lingers", func(t *testing.T) {
		pool := migratedPool(t)
		waiting := cwSeedWaiting(t, pool, cwParent, phase.Implementing)

		applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("moved-to-backlog",
			intake.DispatchIssue{Key: cwParent, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "parent", Rank: "U"})

		got := storedIssue(t, pool, cwParent)
		if got.Phase != phase.Done || got.ChildrenWait != nil || got.LingerUntil == nil {
			t.Fatalf("the root on the backlog = phase %s, held start %+v, linger %v; want done, nothing held, lingering", got.Phase, got.ChildrenWait, got.LingerUntil)
		}
		if got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(*waiting.ChildrenWaitedAt) {
			t.Fatalf("the root on the backlog = waited at %v; want it kept from %v", got.ChildrenWaitedAt, waiting.ChildrenWaitedAt)
		}
	})

	t.Run("a child a person closes", func(t *testing.T) {
		pool := migratedPool(t)
		const root = "LEGION-207"
		cwSeedParent(t, pool, root, phase.Implementing, 41)
		waited := cwAt.Add(-time.Hour)
		parent := root
		seedAt(t, pool, record.Issue{Key: cwParent, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root,
			Parent: &parent, Project: "LEGION", Title: "parent", Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress", Rank: "V",
			LastDispatchSeq: 1, ChildrenWait: &record.ChildrenWait{Start: phase.Testing, Task: "Continue parent. Issue: LEGION-208. Phase: testing.",
				Reason: "the implementer completed implementing, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)", Since: waited},
			ChildrenWaitedAt: &waited}, phase.AwaitingChildren)

		applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("closed",
			intake.DispatchIssue{Key: cwParent, Seq: 2, Type: "issue.closed", Status: "done", Title: "parent", Parent: root, Rank: "V"})

		got := storedIssue(t, pool, cwParent)
		if got.Phase != phase.Done || got.ChildrenWait != nil {
			t.Fatalf("the closed child = phase %s, held start %+v; want done with nothing held", got.Phase, got.ChildrenWait)
		}
		if got.ChildrenWaitedAt == nil || !got.ChildrenWaitedAt.Equal(waited) {
			t.Fatalf("the closed child = waited at %v; want it kept from %v", got.ChildrenWaitedAt, waited)
		}
	})
}

func TestDispatchCheckFailureLeavesAWaitingParentsHeldStartAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	waiting := cwSeedWaiting(t, pool, cwParent, phase.Testing)
	seedMirrorChild(t, pool, cwChild, "todo", cwParent)
	pr := recordedPR(t, pool, cwParent)
	fact := intake.DispatchCheckState{
		Key: cwParent, Repo: pr.Repo, Head: pr.HeadSHA, PullRequests: []int{pr.Number},
		Checks: []string{"build"}, Check: "build", State: "no", Reason: "fail", CICase: "failure",
		Results: []string{"ci-run:11"}, FailedCIRunIDs: []int64{11},
		Mark: record.EventMark{Seq: waiting.LastDispatchSeq + 1, At: cwAt},
	}
	engine := testEngine(config.DesignGateRootIssues, nil)
	mustTake(t, "Dispatch's check failure", applyFacts(t, pool, engine)("waiting-check-failure", fact))
	held, _ := heldStates(t, pool, cwParent, pr.HeadSHA, "")
	if state := held.States["build"]; state.Seq != fact.Mark.Seq || state.State != "no" || state.Reason != "fail" {
		t.Fatalf("the failed check was not stored: %+v", state)
	}
	got := storedIssue(t, pool, cwParent)
	if got.Phase != phase.AwaitingChildren || !sameChildrenWait(got.ChildrenWait, waiting.ChildrenWait) {
		t.Fatalf("the check failure moved the waiting parent to %s with held start %+v", got.Phase, got.ChildrenWait)
	}
	if starts := superviseRowsOf(t, pool, cwParent, "start"); len(starts) != 0 {
		t.Fatalf("the failed check queued starts %+v for the waiting parent", starts)
	}
	if messages := roleMessagesOf(t, pool, cwParent); len(messages) != 0 {
		t.Fatalf("the failed check queued role messages %+v for the waiting parent", messages)
	}
}
