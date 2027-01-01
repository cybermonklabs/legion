package api

import (
	"context"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestRetiredTaskStopLeavesAnIssueWaitingOnAPerson(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()})
	since := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
		Project: testProject, Title: root, Phase: phase.AwaitingPerson, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true,
		LastDispatchSeq: 3, Awaiting: &record.Awaiting{Ask: "ask-1", Since: record.EventMark{Seq: 3, At: since}}})
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	before := planTaskStates(t, h, root)

	response := h.request(http.MethodPost, "/legion/v1/tasks/stop", TaskStopRequest{
		GrantID: architect.grant(t), Issue: root, Task: "default",
	}, nil)
	refused(t, response, http.StatusGone, "ROUTE_REMOVED")

	got := recordedChild(t, h, root)
	if got == nil || got.Phase != phase.AwaitingPerson || got.Hold != nil || got.Awaiting == nil || got.Awaiting.Ask != "ask-1" {
		t.Errorf("%s after the refused stop = %#v, want it still awaiting the person on ask-1 with no hold", root, got)
	}
	if after := planTaskStates(t, h, root); !maps.Equal(after, before) {
		t.Errorf("the plan tasks of %s after the refused stop = %v, want %v", root, after, before)
	}
}

func planTaskStates(t *testing.T, h *harness, key string) map[string]record.TaskState {
	t.Helper()
	states := map[string]record.TaskState{}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(context.Background(), tx, key, 1)
		if err != nil || stored == nil {
			return err
		}
		for _, task := range stored.Tasks {
			states[task.Task] = task.State
		}
		return nil
	}); err != nil {
		t.Fatalf("read the plan of %s: %v", key, err)
	}
	return states
}
