package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const backlogStopChild = "CAPTURE-973"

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
