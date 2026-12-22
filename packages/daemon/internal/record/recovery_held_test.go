package record

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestRecoveryHeldReadsTheIssueTheRootAndBacklogBetween(t *testing.T) {
	t.Parallel()

	const (
		rootKey     = "LEGION-100"
		middleKey   = "LEGION-101"
		childKey    = "LEGION-102"
		missingKey  = "LEGION-103"
		externalKey = "OTHER-1"
	)
	openIssue := func(key, parent string) Issue {
		return Issue{Key: key, Tree: rootKey, Parent: ParentOf(parent), Phase: phase.Implementing,
			Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true}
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
	middleDone := middle
	middleDone.Phase = phase.Done
	middleWithoutLabel := middle
	middleWithoutLabel.HandedOver = false

	// Part B can see a Dispatch ancestor above the local tree even though
	// the tree's member list does not contain the ancestor's record.
	external := Issue{Key: externalKey, Status: "backlog"}
	rootUnderExternal := root
	rootUnderExternal.Parent = ParentOf(external.Key)
	partBBacklogStop := &RecoveryStops{Backlog: func(issue Issue) (bool, bool) {
		return issue.Parent != nil && *issue.Parent == external.Key && external.Status == "backlog", true
	}}
	partBLabelStop := &RecoveryStops{
		Backlog: func(Issue) (bool, bool) { return false, true },
		Label: func(issue Issue) (bool, bool) {
			return issue.Key == middleKey && !issue.HandedOver, true
		},
	}
	unknownBacklog := &RecoveryStops{Backlog: func(Issue) (bool, bool) { return true, false }}
	knownNotBacklog := &RecoveryStops{Backlog: func(Issue) (bool, bool) { return false, true }}
	knownNoLabelStop := &RecoveryStops{Label: func(Issue) (bool, bool) { return false, true }}
	unknownLabel := &RecoveryStops{Label: func(Issue) (bool, bool) { return true, false }}

	// An imported linger marker on otherwise open work is not a stop.
	now := time.Now()
	lingerDeadline := now.Add(time.Hour)
	expiredDeadline := now.Add(-time.Hour)
	rootLingering := root
	rootLingering.LingerUntil = &lingerDeadline
	rootExpiredLinger := root
	rootExpiredLinger.LingerUntil = &expiredDeadline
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
		stops           *RecoveryStops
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
			name: "the subject is in triage", issue: withStatus(child, "triage"),
			members: []Issue{root}, wantHeld: true,
		},
		{
			name: "the subject is in icebox", issue: withStatus(child, "icebox"),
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
			name: "the root outside the workflow by phase does not stop open child work", issue: child,
			members: []Issue{child, rootDone},
		},
		{
			name: "the root in done does not stop open child work", issue: child,
			members: []Issue{child, withStatus(root, "done")},
		},
		{
			name: "the root in triage does not stop open child work", issue: child,
			members: []Issue{child, withStatus(root, "triage")},
		},
		{
			name: "the root in icebox does not stop open child work", issue: child,
			members: []Issue{child, withStatus(root, "icebox")},
		},
		{
			name: "an open child is not held by its open root's active legacy linger", issue: child,
			members: []Issue{child, rootLingering},
		},
		{
			name: "an open child is not held by its open root's expired legacy linger", issue: child,
			members: []Issue{child, rootExpiredLinger},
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
			name: "middle ancestor in done", issue: grandchild, members: []Issue{root, withStatus(middle, "done"), grandchild},
		},
		{
			name: "middle ancestor outside the workflow by phase", issue: grandchild,
			members: []Issue{root, middleDone, grandchild},
		},
		{
			name: "middle ancestor never carried the legion label and has no stop", issue: grandchild,
			members: []Issue{root, middleWithoutLabel, grandchild},
		},
		{
			name: "Part B knows the unlabelled middle ancestor has no stop", issue: grandchild,
			members: []Issue{root, middleWithoutLabel, grandchild}, stops: knownNoLabelStop,
		},
		{
			name: "unknown label decision does not stop", issue: grandchild,
			members: []Issue{root, middle, grandchild}, stops: unknownLabel,
		},
		{
			name: "Part B marks the middle ancestor's label removal as a stop", issue: grandchild,
			members: []Issue{root, middleWithoutLabel, grandchild}, stops: partBLabelStop, wantHeld: true,
		},
		{
			name: "Part B marks backlog above the local tree as a stop", issue: child,
			members: []Issue{child, rootUnderExternal}, stops: partBBacklogStop, wantHeld: true,
		},
		{
			name: "unknown backlog decision does not stop open work", issue: child,
			members: []Issue{root}, stops: unknownBacklog,
		},
		{
			name: "unknown backlog decision reads the subject's stored backlog", issue: withStatus(child, "backlog"),
			members: []Issue{root}, stops: unknownBacklog, wantHeld: true,
		},
		{
			name: "unknown backlog decision reads the root's stored backlog", issue: child,
			members: []Issue{withStatus(root, "backlog")}, stops: unknownBacklog, wantHeld: true,
		},
		{
			name: "unknown backlog decision reads the middle ancestor's stored backlog", issue: grandchild,
			members: []Issue{root, middleBacklog}, stops: unknownBacklog, wantHeld: true,
		},
		{
			name: "known negative backlog decision overrides the stored backlog", issue: withStatus(child, "backlog"),
			members: []Issue{root}, stops: knownNotBacklog,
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
			name: "missing root does not hide a known label stop on a middle ancestor", issue: grandchild,
			members: []Issue{middleWithoutLabel, grandchild}, stops: partBLabelStop, wantHeld: true, wantMissingRoot: rootKey,
		},
		{
			name: "missing root, the issue itself in backlog: held", issue: withStatus(child, "backlog"),
			members: []Issue{withStatus(child, "backlog")}, wantHeld: true, wantMissingRoot: rootKey,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := RecoveryHeld
			if tc.stops != nil {
				check = func(issue Issue, members []Issue) RecoveryHold {
					return RecoveryHeldWithStops(issue, members, *tc.stops)
				}
			}
			got := check(tc.issue, tc.members)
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
