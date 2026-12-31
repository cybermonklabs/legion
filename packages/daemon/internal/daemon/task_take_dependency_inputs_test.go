package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestTaskTakeReplaysTheSavedDependencyEvidenceAfterLosingItsReply(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	const dependencies = `[{"issue":"LEGION-210","evidence":"0f938921-1b8c-4973-9da3-27469dc5c8a0"},
		{"issue":"OTHER-17","task_key":"OTHER-17/plan-md#build@1","attempt":"999b672b-3410-4054-890a-91b3d7e22bac",
		 "repository":"acme/widgets","revision":"afc27ea4919b09d87d4eded8c9fd40ff2636f666","evidence":"805abf9b-883d-4947-9997-e977c71b72e6"}]`
	const updated = `[{"issue":"LEGION-210","evidence":"48173642-dec7-4ac6-8fa8-5772a5cec25e"}]`
	type takeWire struct {
		TeamRun           string              `json:"team_run"`
		RequestID         string              `json:"request_id"`
		ReadinessRevision int64               `json:"readiness_revision"`
		DependencyInputs  []map[string]string `json:"dependency_inputs"`
	}
	var wantInputs []map[string]string
	if err := json.Unmarshal([]byte(dependencies), &wantInputs); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var takes []takeWire
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/LEGION-209/workflow":
			if len(takes) == 0 {
				fmt.Fprintf(w, `{"issue":"LEGION-209","project":"LEGION","revision":7,"open":true,
					"tasks":[{"key":"build","ready":true,"readiness_revision":7,"dependency_inputs":%s}]}`, dependencies)
				return
			}
			fmt.Fprintf(w, `{"issue":"LEGION-209","project":"LEGION","revision":8,"open":true,
				"tasks":[{"key":"build","team_run":%q,"attempt":%q,"launch_ready":true,"readiness_revision":8,"dependency_inputs":%s}]}`,
				takes[0].TeamRun, custodyTestAttempt, updated)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/issues/LEGION-209/tasks/build/take":
			var take takeWire
			if err := json.NewDecoder(r.Body).Decode(&take); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			takes = append(takes, take)
			if take.RequestID == "" || take.TeamRun == "" || take.ReadinessRevision != 7 ||
				!reflect.DeepEqual(take.DependencyInputs, wantInputs) || !reflect.DeepEqual(take, takes[0]) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			_ = json.NewEncoder(w).Encode(dispatch.TaskGrant{Task: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	readClient := dispatch.New(server.URL, 1, server.Client().Transport)
	snapshot, err := readClient.WorkflowSnapshot(ctx, custodyTestIssue)
	if err != nil || len(snapshot.Tasks) != 1 {
		t.Fatalf("read the initial dependency snapshot: %+v, %v", snapshot.Tasks, err)
	}
	lost := &lostTakeResponse{RoundTripper: server.Client().Transport}
	w := &workflowRuntime{bootStore: st, dispatch: dispatch.New(server.URL, 1, lost), dispatchProject: "LEGION", projectID: "legion"}
	firstErr := w.launchSelectedTask(ctx, snapshot, snapshot.Tasks[0])
	mu.Lock()
	firstTakes := append([]takeWire{}, takes...)
	mu.Unlock()
	if len(firstTakes) != 1 || !reflect.DeepEqual(firstTakes[0].DependencyInputs, wantInputs) {
		t.Fatalf("the first take sent %+v, want the exact verified dependency evidence %v", firstTakes, wantInputs)
	}
	if !lost.lost || firstErr == nil {
		t.Fatalf("the committed take's successful reply was not lost: %v", firstErr)
	}
	reopened, err := store.Open(ctx, st.Pool().Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Close)
	pending, found, err := reopened.PendingTaskTake(ctx, custodyTestIssue, "build")
	if err != nil || !found || pending.RequestID != firstTakes[0].RequestID || pending.ReadinessRevision != 7 || pending.TakeBasis == "" {
		t.Fatalf("take after restarting = %+v, %t, %v, want the first request at revision 7 with its dependency evidence", pending, found, err)
	}
	fresh, err := readClient.WorkflowSnapshot(ctx, custodyTestIssue)
	if err != nil || len(fresh.Tasks) != 1 || fresh.Tasks[0].ReadinessRevision != 8 {
		t.Fatalf("read the changed dependency snapshot: %+v, %v", fresh.Tasks, err)
	}
	restarted := &workflowRuntime{bootStore: reopened, dispatch: readClient, dispatchProject: "LEGION", projectID: "legion"}
	if err := restarted.launchSelectedTask(ctx, fresh, fresh.Tasks[0]); err != nil {
		t.Fatal(err)
	}
	// An answered take is reused only for its exact readiness revision and input basis.
	saved, err := reopened.ReserveTaskTakeWithBasis(ctx, custodyTestIssue, "build", 7, pending.TakeBasis)
	if err != nil || saved.Attempt != custodyTestAttempt || saved.RequestID != pending.RequestID || saved.TakeBasis != pending.TakeBasis {
		t.Fatalf("replayed take = %+v, %v, want the original grant for request %s", saved, err, pending.RequestID)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(takes) != 2 || !reflect.DeepEqual(takes[0], takes[1]) {
		t.Fatalf("Dispatch received %+v, want identical takes across the restart", takes)
	}
}
