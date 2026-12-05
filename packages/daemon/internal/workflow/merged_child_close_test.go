package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merged issue's close waits for the issues beneath it and comes at the read after the last of
// them leaves, and for each Dispatch child of it that is not done (R24 of dispatch://INFRA-3320).
// The wait is no tree root's alone: the close's Beneath term reads the issues under it on the
// Dispatch chain (record.OpenBeneath). So an intermediate parent stands in verifying after its
// merge, waiting for a grandchild, and what must follow is the close's write at the read after
// that grandchild goes, and the parent's done once Dispatch shows it.
//
// It matters beyond the one issue: a merged issue in verifying is in the workflow, so while it
// stands there its tree's root cannot be closed. The issue itself holds no admission slot, since
// verifying keeps none (record.KeepsSlot), and stands in no part of the waiting line. No role works
// verifying, so nothing but the judge of its close moves it on.
func TestAMergedChildClosesWhenTheIssueBeneathItIsDone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 10, 19, 4, 0, 0, 0, time.UTC)
	engine := New(record.NewStore(), Config{Project: "LEGION", ProductionCheckBound: 48 * time.Hour,
		Clock: func() time.Time { return now }}, nil)
	root, child, grandchild := "LEGION-208", "LEGION-209", "LEGION-210"
	seedIssue(t, pool, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress",
		Rank: "U", LastDispatchSeq: 1})
	seedSlot(t, pool, record.Slot{Issue: root, Index: 0})
	rootKey, childKey := root, child
	seedIssue(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: root, Parent: &rootKey, Project: "LEGION", Title: "child", Phase: phase.Merging, Generation: 3,
		Status: "retro", Rank: "V1", LastDispatchSeq: 1})
	seedIssue(t, pool, record.Issue{Key: grandchild, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: root, Parent: &childKey, Project: "LEGION", Title: "grandchild", Phase: phase.Implementing, Generation: 3,
		Status: "in_progress", Rank: "V2", LastDispatchSeq: 1})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: child, Repo: "sjawhar/legion", Number: 43,
		Branch: "legion/LEGION-209", HeadSHA: "head", Failing: []string{}})

	apply := applyFacts(t, pool, engine)
	apply("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge"})
	if at := issueAt(t, pool, child); at != phase.Verifying {
		t.Fatalf("%s stands at %s after its merge, want verifying while %s is still in the workflow", child, at, grandchild)
	}
	// The move into verifying writes its status, testing; no close is written while the grandchild
	// is in the workflow.
	if got := statusWritesOf(t, pool, child); slices.Contains(got, "done") || storedIssue(t, pool, child).PendingClose != nil {
		t.Fatalf("%s's status writes after its merge = %v with close %+v, want no close queued", child, got, storedIssue(t, pool, child).PendingClose)
	}

	// The grandchild is done, as a person's move of it to done makes it; its phase stays (R20).
	landClose(t, pool, engine, grandchild)
	if at := issueAt(t, pool, child); at != phase.Verifying || storedIssue(t, pool, child).PendingClose != nil {
		t.Fatalf("%s stands at %s with close %+v once its last child is done, want verifying with no close before a read of its checks", child, at, storedIssue(t, pool, child).PendingClose)
	}
	if got := len(issueOutboxOf(t, pool, child, "close_read")); got != 1 {
		t.Fatalf("%s's close_read rows after the last issue beneath it left = %d, want one", child, got)
	}
	apply("child-read", intake.CloseChecksRead{Issue: child, Generation: 3, ReadAt: now.Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child}, Children: []dispatch.IssueChild{{Key: grandchild, Status: "done"}}}})
	if pending := storedIssue(t, pool, child).PendingClose; pending == nil || pending.Kind != closeKindChecks {
		t.Fatalf("%s's close after the read that followed the last issue beneath it = %+v, want the close on its checks queued", child, pending)
	}
	landClose(t, pool, engine, child)
	if at := issueAt(t, pool, child); at != phase.Done {
		t.Fatalf("%s stands at %s after the read that followed the last issue beneath it and the landing of its close, want done", child, at)
	}
}
