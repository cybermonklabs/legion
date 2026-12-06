package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// An earlier release's child-status notice of a re-parented root (workflow/adopt.go:tellReparented)
// was queued on root.Key, the root of the live tree whose architect reads it, and its reason named
// the re-parented root first: "%s is now a child of %s in Dispatch, and it stays a tree of its own
// in Legion: %s, so the tree of %s cannot take it in and no architect of that tree can release
// it", with issue.Key, fact.Parent, the reason and root.Key. The branch's ReparentedNotice keeps
// the tree's root in `issue` and names the re-parented root in `child`. INFRA-3686's R2: "The
// fields are those of the kind, the issue, the act, ..."; each field of the notice states its
// fact for an input the kind can have.
func TestAReparentedChildNoticeNamesTheTreesRootInIssueAndTheChildInChild(t *testing.T) {
	t.Parallel()
	notice := workflow.ReparentedNotice("LEGION-1", "LEGION-7", "LEGION-3", texts.StaysOwnRan)
	if notice.Issue != "LEGION-1" || notice.Child != "LEGION-7" {
		t.Fatalf("the re-parented child-status notice is issue %q child %q; want issue LEGION-1 (the tree's root) and child LEGION-7", notice.Issue, notice.Child)
	}
}
