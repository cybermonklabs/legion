package api

import (
	"context"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// An old client's request to the removed task-stop route leaves an awaiting-person root, its ask
// and its plan unchanged, whether or not the architect registered a plan while it waited.
func TestTheRemovedTaskStopLeavesAnAwaitingRootAndItsPlanAlone(t *testing.T) {
	const root, task = "LEGION-208", "a"
	for _, tc := range []struct {
		name  string
		gives bool
	}{
		{name: "with no plan given"},
		{name: "with the owner's plan", gives: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps()})
			since := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
			h.recordIssue(record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
				Project: testProject, Title: root, Phase: phase.AwaitingPerson, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true,
				LastDispatchSeq: 3, Awaiting: &record.Awaiting{Ask: "ask-1", Since: record.EventMark{Seq: 3, At: since}}})
			requestTask := "default"
			if tc.gives {
				architect := newLiveClaim(t, h, root, claim.RoleArchitect)
				requestTask = task
				h.handoffs.documents = map[string]string{planDoc: root}
				h.handoffs.approvals = map[string]dispatch.Approval{planDoc: {State: "none", LatestVersion: 1}}
				h.handoffs.plans = map[string]dispatch.DocumentVersion{}
				h.handoffs.givePlan(planDoc, 1, taskBlock(task, "implementer reviewer"))
				if given := registerPlan(h, architect.grant(t), root, planDoc, 1); given.Code != http.StatusOK {
					t.Fatalf("the owner's plan for %s while it waits on a person = %d %s, want 200", root, given.Code, given.Body)
				}
			}
			before := planTaskStates(t, h, root)
			if (tc.gives && (len(before) != 1 || before[task] != record.TaskWaiting)) || (!tc.gives && len(before) != 0) {
				t.Fatalf("before the old stop request, %s has tasks %v; given plan = %t, want only its waiting task if given", root, before, tc.gives)
			}
			response := h.requestUnsettled(http.MethodPost, "/legion/v1/tasks/stop",
				map[string]string{"grantId": "not-a-grant", "issue": root, "task": requestTask}, nil)
			refused(t, response, http.StatusGone, "ROUTE_REMOVED")

			got := recordedChild(t, h, root)
			if got == nil || got.Phase != phase.AwaitingPerson || got.Hold != nil || got.Awaiting == nil || got.Awaiting.Ask != "ask-1" {
				t.Fatalf("%s once its stop was refused = %#v, want it still awaiting the person on ask-1 with no hold", root, got)
			}
			if after := planTaskStates(t, h, root); !maps.Equal(after, before) {
				t.Fatalf("the plan tasks of %s once its stop was refused = %v, want them as they stood before it, %v", root, after, before)
			}
		})
	}
}

// planTaskStates is the state of each task of key's plan at generation 1, by task, as the
// daemon's store holds them: empty where it holds no plan rows.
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
