package daemon

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

func TestReadActiveTaskPlacementsDistinguishesFailureFromAnEmptyWorkflow(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	for _, tc := range []struct {
		name   string
		status int
		plan   *dispatch.WorkflowPlan
		mode   sandbox.TaskPlacementMode
	}{
		{name: "unreadable native workflow", status: http.StatusServiceUnavailable},
		{name: "empty native workflow", status: http.StatusOK, plan: &dispatch.WorkflowPlan{}, mode: sandbox.TaskPlacementsNative},
		{name: "legacy workflow", status: http.StatusOK, mode: sandbox.TaskPlacementsLegacy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := placementSnapshotClient(t, tc.status, dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true, Plan: tc.plan})
			w := workflowRuntime{dispatchProject: "LEGION", dispatch: client}
			got, err := w.readActiveTaskPlacements(t.Context(), issue)
			var refused *dispatch.Error
			if tc.status != http.StatusOK {
				if !errors.As(err, &refused) || refused.Status != tc.status {
					t.Errorf("the failed Dispatch read returned %+v, %v; want its read error", got, err)
				}
			} else if err != nil {
				t.Errorf("the successful Dispatch read failed: %v", err)
			}
			if got.Mode != tc.mode || len(got.Places) != 0 {
				t.Errorf("the read returned %+v, want mode %d and no placements", got, tc.mode)
			}
		})
	}
}

func TestReadActiveTaskPlacementsUsesTheSelectedWorkflowAndCurrentCustody(t *testing.T) {
	t.Parallel()
	const issue = custodyTestIssue
	const branch = "legion/" + issue + ".original"
	for _, name := range []string{"active", "rolled back"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue); err != nil {
				t.Fatal(err)
			}
			take, err := st.ReserveTaskTake(ctx, issue, "@plan", 5)
			if err != nil {
				t.Fatal(err)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true, Plan: &dispatch.WorkflowPlan{ID: "selected"}}
			addTask := func(task, kind, branch, holder string) {
				snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: task, Key: "default/" + task, Attempt: task, TeamRun: take.TeamRun})
				snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: task, Task: task, TaskKey: "default/" + task,
					TeamRun: take.TeamRun, TeamIssue: holder, TeamProject: "LEGION", Current: true, Launches: []dispatch.WorkflowLaunch{{
						Number: 1, Session: "imported-session", Placement: &report.Placement{Workspace: kind, PlaceKey: branch, Revision: placedRevision},
					}}})
			}
			addTask("original", "worktree", branch, issue)
			// The mutable plan asks for the issue copy; the saved launch still owns its pin.
			snapshot.Attempts[0].Definition.Workspace = new("issue")
			addTask("pod", "pod", "legion/"+issue+".pod", issue)
			addTask("taken", "worktree", "legion/"+issue+".taken", "LEGION-900")
			addTask("legacy", "worktree", "legion/"+issue+".legacy", issue)
			snapshot.Attempts[3].Launches[0].Placement = nil
			addTask("old-team", "worktree", "legion/"+issue+".old-team", issue)
			snapshot.Tasks[4].TeamRun = "previous-custody"
			snapshot.Attempts[4].TeamRun = "previous-custody"
			addTask("superseded", "worktree", "legion/"+issue+".superseded", issue)
			snapshot.Attempts[5].Current = false
			addTask("cancelled", "worktree", "legion/"+issue+".cancelled", issue)
			snapshot.Tasks[6].Cancelled = true

			wantMode := sandbox.TaskPlacementsNative
			wantPlaces := []runtime.Place{
				{Task: "default/original", Kind: runtime.PlaceWorktree, Branch: branch, At: placedRevision},
				{Task: "default/pod", Kind: runtime.PlacePod, Branch: "legion/" + issue + ".pod", At: placedRevision},
			}
			if name == "rolled back" {
				// An old attempt still appears in the read; the selected workflow does not own it.
				snapshot.Plan = nil
				wantMode, wantPlaces = sandbox.TaskPlacementsLegacy, nil
			}
			w := workflowRuntime{bootStore: st, dispatchProject: "LEGION", dispatch: placementSnapshotClient(t, http.StatusOK, snapshot)}
			got, err := w.readActiveTaskPlacements(ctx, issue)
			if err != nil || got.Mode != wantMode || !slices.Equal(got.Places, wantPlaces) {
				t.Fatalf("placements = %+v, %v; want mode %d and places %+v", got, err, wantMode, wantPlaces)
			}
		})
	}
}

func placementSnapshotClient(t *testing.T, status int, snapshot dispatch.WorkflowSnapshot) *dispatch.HTTPClient {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+snapshot.Issue+"/workflow" {
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			_ = json.NewEncoder(w).Encode(snapshot)
		}
	}))
	t.Cleanup(server.Close)
	return dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
}
