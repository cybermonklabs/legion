package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	backlogStopChild      = "CAPTURE-973"
	backlogStopGrandchild = "CAPTURE-974"
)

// Every production ordering of a child's park and its root's backlog leaves no stopped issue at work:
// an issue a stop marks leaves the workflow in the same step (R36, spec.md:305-307).
func TestBacklogStopNoOrderingLeavesAStoppedIssueAtWork(t *testing.T) {
	t.Parallel()
	const childParkID = 1001
	rootBacklog := func(t *testing.T, rig *backlogStopRig) intake.DispatchIssue {
		return rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
	}
	childPark := func(t *testing.T, rig *backlogStopRig) intake.DispatchIssue {
		return rig.client.moveWithEventID(t, childParkID, backlogStopChild, "status", backlogStopSession, backlogStopTo("backlog"))
	}
	listing := func(t *testing.T, rig *backlogStopRig, key string) {
		t.Helper()
		row, err := rig.client.IssueRow(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		if err := rig.w.applyUnseenListedStatus(t.Context(), intake.ListedIssue(summaryOf(row))); err != nil {
			t.Fatal(err)
		}
		rig.settle(t)
	}
	for _, tc := range []struct {
		name  string
		steps []func(t *testing.T, rig *backlogStopRig)
	}{
		{name: "a session's park of the child, then the root's backlog, both delivered", steps: []func(*testing.T, *backlogStopRig){
			func(t *testing.T, rig *backlogStopRig) { rig.receiveWithEventID(t, childPark(t, rig), childParkID) },
			func(t *testing.T, rig *backlogStopRig) { rig.receive(t, rootBacklog(t, rig)) },
		}},
		{name: "a session's park of the child taken by the give-up's read, then the root's backlog delivered", steps: []func(*testing.T, *backlogStopRig){
			func(t *testing.T, rig *backlogStopRig) { childPark(t, rig); rig.giveUp(t, backlogStopChild) },
			func(t *testing.T, rig *backlogStopRig) { rig.receive(t, rootBacklog(t, rig)) },
		}},
		{name: "the root's backlog taken by the give-up's read, then delivered", steps: []func(*testing.T, *backlogStopRig){
			func(t *testing.T, rig *backlogStopRig) {
				moved := rootBacklog(t, rig)
				rig.giveUp(t, backlogStopRoot)
				rig.receive(t, moved)
			},
		}},
		{name: "the root's backlog taken by the listing pass, then delivered", steps: []func(*testing.T, *backlogStopRig){
			func(t *testing.T, rig *backlogStopRig) {
				moved := rootBacklog(t, rig)
				listing(t, rig, backlogStopRoot)
				rig.receive(t, moved)
			},
		}},
		{name: "the root's backlog taken by the give-up's read, then a later root fact delivered", steps: []func(*testing.T, *backlogStopRig){
			func(t *testing.T, rig *backlogStopRig) { rootBacklog(t, rig); rig.giveUp(t, backlogStopRoot) },
			func(t *testing.T, rig *backlogStopRig) {
				rig.receive(t, rig.client.move(t, backlogStopRoot, "title", backlogStopPerson, func(s *dispatch.IssueSummary) { s.Title = "retitled" }))
			},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, true)
			withBacklogStopChild(t, rig)
			withBacklogStopGrandchild(t, rig)
			stopped := false
			for i, step := range tc.steps {
				step(t, rig)
				for _, key := range []string{backlogStopChild, backlogStopGrandchild} {
					view := backlogStopViewOf(t, rig.w.pool, key)
					if view.StoppedBy != "" && view.Phase != phase.Done {
						t.Fatalf("after step %d, %s stands at %+v: stopped by %s and still at work", i+1, key, view, view.StoppedBy)
					}
					stopped = stopped || view.StoppedBy != ""
				}
			}
			if !stopped {
				t.Fatal("no ordering step stopped the child or the grandchild: the check saw nothing it could fail on")
			}
			root := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
			if root.StoppedBy != backlogStopRoot || root.Phase != phase.Done || root.DispatchStatus != "backlog" || root.Slot {
				t.Fatalf("root %s stands at %+v, want it stopped by its own Backlog with no slot", backlogStopRoot, root)
			}
		})
	}
}

func withBacklogStopGrandchild(t *testing.T, rig *backlogStopRig) {
	t.Helper()
	parent := backlogStopChild
	putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: backlogStopGrandchild, Tree: backlogStopRoot, Parent: &parent, Project: "CAPTURE",
		Title: backlogStopGrandchild, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "D",
		HandedOver: true, LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	rig.client.mu.Lock()
	rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: backlogStopGrandchild, Parent: &parent, ResolvedRepo: "acme/widgets",
		Title: backlogStopGrandchild, Status: "in_progress", Rank: "D", HandedOver: true, LastSeq: 1})
	rig.client.mu.Unlock()
}

// withBacklogStopChild puts a child at work beneath the rig's running root, in the record and in the
// stand-in Dispatch, whose children list names it as Dispatch's does.
func withBacklogStopChild(t *testing.T, rig *backlogStopRig) {
	t.Helper()
	parent := backlogStopRoot
	putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: backlogStopChild, Tree: backlogStopRoot, Parent: &parent, Project: "CAPTURE",
		Title: backlogStopChild, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C",
		HandedOver: true, LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	rig.client.mu.Lock()
	rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: backlogStopChild, Parent: &parent, ResolvedRepo: "acme/widgets",
		Title: backlogStopChild, Status: "in_progress", Rank: "C", HandedOver: true, LastSeq: 1})
	rig.client.mu.Unlock()
	rig.w.dispatch = backlogStopChildren{rig.client}
}

type backlogStopChildren struct {
	*backlogStopDispatch
}

func (d backlogStopChildren) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return childrenIn(d.listed, parent), nil
}
