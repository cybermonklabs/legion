package record

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestRecoveryHeldReadsTheIssueTheRootAndBacklogBetween(t *testing.T) {
	t.Parallel()

	const (
		rootKey    = "LEGION-100"
		middleKey  = "LEGION-101"
		childKey   = "LEGION-102"
		missingKey = "LEGION-103"
	)
	openIssue := func(key, parent string) Issue {
		return Issue{Key: key, Tree: rootKey, Parent: ParentOf(parent), Phase: phase.Implementing,
			Status: "in_progress", DispatchStatus: "in_progress"}
	}
	withStatus := func(issue Issue, status string) Issue {
		issue.Status = status
		return issue
	}
	root := openIssue(rootKey, "")
	child := openIssue(childKey, rootKey)
	middle := openIssue(middleKey, rootKey)
	grandchild := openIssue(childKey, middleKey)
	rootDone := root
	rootDone.Phase = phase.Done
	childDone := child
	childDone.Phase = phase.Done
	middleDone := withStatus(middle, "done")
	middleDone.Phase = phase.Done

	// An imported linger marker on otherwise open work is not a stop.
	lingerDeadline := time.Unix(0, 0)
	rootLingering := root
	rootLingering.LingerUntil = &lingerDeadline
	childLingering := child
	childLingering.LingerUntil = &lingerDeadline

	// The daemon's status can differ from the last Dispatch observation in either direction.
	middleBacklog := withStatus(middle, "backlog")
	middleDispatchBacklog := middle
	middleDispatchBacklog.DispatchStatus = "backlog"

	gappedChild := openIssue(childKey, missingKey)
	loopingMiddle := openIssue(middleKey, childKey)

	for _, tc := range []struct {
		name            string
		issue           Issue
		members         []Issue
		wantHeld        bool
		wantMissingRoot string
	}{
		{
			name: "the subject is the root even without a member row", issue: root,
		},
		{
			name: "the subject is a backlogged root", issue: withStatus(root, "backlog"), wantHeld: true,
		},
		{
			name: "open child directly under its root", issue: child, members: []Issue{child, root},
		},
		{
			name: "the subject is done by status", issue: withStatus(child, "done"),
			members: []Issue{root}, wantHeld: true,
		},
		{
			name: "the subject is done by phase", issue: childDone,
			members: []Issue{root, childDone}, wantHeld: true,
		},
		{
			name: "legacy linger on an open root does not stop its own work", issue: rootLingering, members: []Issue{rootLingering},
		},
		{
			name: "legacy linger does not stop open work", issue: childLingering, members: []Issue{childLingering, root},
		},
		{
			name: "the root is in backlog", issue: child,
			members: []Issue{child, withStatus(root, "backlog")}, wantHeld: true,
		},
		{
			name: "the root being done does not stop open child work", issue: child, members: []Issue{child, rootDone},
		},
		{
			name: "an open child is not held by its open root's legacy linger", issue: child,
			members: []Issue{child, rootLingering},
		},
		{
			name: "middle ancestor in backlog", issue: grandchild, members: []Issue{middleBacklog, root, grandchild}, wantHeld: true,
		},
		{
			name: "middle ancestor only Dispatch shows in backlog", issue: grandchild, members: []Issue{root, middleDispatchBacklog, grandchild},
		},
		{
			name: "middle ancestor in icebox", issue: grandchild, members: []Issue{root, withStatus(middle, "icebox"), grandchild},
		},
		{
			name: "middle ancestor in triage", issue: grandchild, members: []Issue{root, withStatus(middle, "triage"), grandchild},
		},
		{
			name: "middle ancestor done", issue: grandchild, members: []Issue{root, middleDone, grandchild},
		},
		{
			name: "a backlogged member outside the parent chain holds nothing", issue: child,
			members: []Issue{middleBacklog, child, root},
		},
		{
			name: "a gap alone holds nothing", issue: gappedChild, members: []Issue{gappedChild, root},
		},
		{
			name: "a gap does not hide a backlogged root", issue: gappedChild,
			members: []Issue{gappedChild, withStatus(root, "backlog")}, wantHeld: true,
		},
		{
			name: "a loop alone holds nothing", issue: grandchild, members: []Issue{grandchild, loopingMiddle, root},
		},
		{
			name: "a loop does not hide a backlogged root", issue: grandchild,
			members: []Issue{grandchild, loopingMiddle, withStatus(root, "backlog")}, wantHeld: true,
		},
		{
			name: "missing root: recovery not held", issue: child, members: []Issue{child}, wantMissingRoot: rootKey,
		},
		{
			name: "missing root, a middle ancestor in backlog: held", issue: grandchild,
			members: []Issue{middleBacklog, grandchild}, wantHeld: true, wantMissingRoot: rootKey,
		},
		{
			name: "missing root, the issue itself in backlog: held", issue: withStatus(child, "backlog"),
			members: []Issue{withStatus(child, "backlog")}, wantHeld: true, wantMissingRoot: rootKey,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := RecoveryHeld(tc.issue, tc.members)
			if (got.Reason != "") != tc.wantHeld {
				t.Errorf("RecoveryHeld(%s).Reason = %q, want a reason: %t", tc.issue.Key, got.Reason, tc.wantHeld)
			}
			if got.MissingRoot != tc.wantMissingRoot {
				t.Errorf("RecoveryHeld(%s).MissingRoot = %q, want %q", tc.issue.Key, got.MissingRoot, tc.wantMissingRoot)
			}
			if got.Held() != tc.wantHeld {
				t.Errorf("RecoveryHeld(%s).Held() = %t, want %t", tc.issue.Key, got.Held(), tc.wantHeld)
			}
		})
	}
}
