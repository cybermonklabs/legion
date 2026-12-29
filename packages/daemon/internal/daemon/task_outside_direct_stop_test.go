package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestClosedOutsideTaskPublishesNeverStartedOnlyForItsConfirmedBinding(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"confirmed", "unconfirmed-reservation", "different-confirmed-binding"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			st, take := newOutsideBeforeReservation(t)
			worker, err := claim.NewToken("legion", custodyTestIssue, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.AdmitTaskClaim(ctx, supervise.Claim{Token: worker, Issue: custodyTestIssue, Project: "legion", Tree: custodyTestIssue,
				Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1}); err != nil {
				t.Fatal(err)
			}
			key := claim.TaskLaunch{Issue: take.Issue, Task: take.Task, Attempt: custodyTestAttempt, Launch: 1}
			reserved, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}
			source := outsideBeforeReservationSnapshot(take, true)
			source.Tasks[0].ClosedAt, source.Tasks[0].ReleaseID = new(time.Now().UTC()), uuid.NewString()
			source.Tasks[0].LaunchReady = false
			if mode != "unconfirmed-reservation" {
				binding := reserved.BindingID
				if mode == "different-confirmed-binding" {
					binding = uuid.NewString()
				}
				source.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: key.Launch, BindingID: binding}}
			}
			var writes atomic.Int32
			path := "/api/v2/issues/" + take.Issue + "/runs/" + key.Attempt + "/launches/1/execution"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut || r.URL.Path != path {
					t.Errorf("closed task sent %s %s, want only execution proof", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				writes.Add(1)
				var input report.LaunchExecution
				saved, readErr := st.ReadTaskLaunch(r.Context(), key, take.TeamRun)
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil || readErr != nil || input.TeamRun != take.TeamRun ||
					input.BindingID != reserved.BindingID || input.ScopeEnd == nil || saved.ScopeEnd == nil ||
					input.ScopeEnd.Kind != report.TaskScopeNotStarted || input.ScopeEnd.Session != "" || input.ScopeEnd.Generation != 0 ||
					!input.ScopeEnd.At.Equal(saved.ScopeEnd.At) {
					t.Errorf("scope evidence = %+v (%v), want the saved never-started proof %+v (%v)", input, err, saved.ScopeEnd, readErr)
					w.WriteHeader(http.StatusConflict)
					return
				}
				writeOutsideTaskTestJSON(t, w, report.LaunchExecutionReceipt{ScopeEnd: input.ScopeEnd})
			}))
			defer server.Close()
			client := dispatch.New(server.URL, 1, server.Client().Transport)
			work := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION"}
			if err := work.applyOutsideTasks(ctx, source, client); err != nil {
				t.Fatal(err)
			}
			saved, err := st.ReadTaskLaunch(ctx, key, take.TeamRun)
			if err != nil || saved.ScopeEnd == nil || saved.ScopeEnd.Kind != report.TaskScopeNotStarted {
				t.Fatalf("the reservation did not retain its local scope proof: %+v, %v", saved, err)
			}
			want := int32(0)
			if mode == "confirmed" {
				want = 1
			}
			if got := writes.Load(); got != want {
				t.Fatalf("published %d scope proofs, want %d for %s", got, want, mode)
			}
		})
	}
}
