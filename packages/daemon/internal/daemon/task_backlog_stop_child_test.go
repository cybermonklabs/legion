package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const backlogStopChild = "CAPTURE-973"

// A person's backlog of a root holds the child at work beneath it (R36, spec.md:305-307). Where the
// backlog's notification is lost, the give-up's read takes the stop (recoverTaskStop) and must leave
// the child as the delivered backlog leaves it: stopped by the root and out of the workflow.
func TestBacklogStopTheGiveUpsReadStopsTheRootsChildAsTheDeliveredBacklogDoes(t *testing.T) {
	t.Parallel()
	want, wantActor := backlogStopPath(t, "the control, the backlog delivered", backlogStopChild, true, func(t *testing.T, rig *backlogStopRig) {
		withBacklogStopChild(t, rig)
		rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
		rig.pass(t)
	})
	if want.StoppedBy != backlogStopRoot || want.Phase == phase.Implementing {
		t.Fatalf("the delivered backlog of %s leaves its child %s at %+v, want it stopped by %s and out of the workflow: the control cannot fail",
			backlogStopRoot, backlogStopChild, want, backlogStopRoot)
	}
	got, actor := backlogStopPath(t, "the give-up's read", backlogStopChild, true, func(t *testing.T, rig *backlogStopRig) {
		withBacklogStopChild(t, rig)
		rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
		rig.giveUp(t, backlogStopRoot)
		rig.client.noWrites(t)
	})
	if got != want || actor != wantActor {
		t.Fatalf("the give-up's read of %s's backlog leaves its child %s at %+v stopped by the actor %q, want it as the delivered backlog leaves it, %+v by %q",
			backlogStopRoot, backlogStopChild, got, actor, want, wantActor)
	}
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
