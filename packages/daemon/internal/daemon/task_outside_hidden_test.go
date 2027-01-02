package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestOnlyDispatchsOwnAnswerThatASourceIsMissingEndsItsOutsideWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	var stopped []runtime.Locator
	rig.sup.deps.Runtime = &outsideScopeFixture{Runtime: rig.rt, prove: func(_ context.Context, loc runtime.Locator, _ uint64) error {
		stopped = append(stopped, loc)
		return nil
	}}
	source := outsideBeforeReservationSnapshot(take, true)
	source.Repository = new("example/project")
	slot, attempt := source.Tasks[0], source.Attempts[0]
	type answer struct {
		status int
		body   string
	}
	var workflow atomic.Pointer[answer]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/openapi":
			writeOutsideTaskTestJSON(t, w, json.RawMessage(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/v2/issues/"+source.Issue+"/runs/"+attempt.ID+"/launches/1":
			writeOutsideTaskTestJSON(t, w, report.Confirmation{Placement: &report.Placement{
				Repository: *source.Repository, Workspace: "issue", PlaceKey: source.Issue,
			}, ReportWriteRoute: report.DurableWriteRoute})
		case cutoverSnapshot(r, source.Issue):
			shown := workflow.Load()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(shown.status)
			if _, err := w.Write([]byte(shown.body)); err != nil {
				t.Errorf("write the workflow answer: %v", err)
			}
		default:
			t.Errorf("unexpected Dispatch request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION",
		projectID: rig.project, outbox: &outbox{supervisor: rig.sup}, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(work, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := work.runSelectedTask(ctx, client, source, slot, attempt); err != nil {
		t.Fatal(err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, source.Issue, slot.Key, attempt.ID)
	if err != nil || !found || launch.ProcessLocator == nil {
		t.Fatalf("the outside task did not start: launch %+v, found %t, error %v", launch, found, err)
	}
	m, unpin, found, err := rig.sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("read the worker's claim: found %t, error %v", found, err)
	}
	defer unpin()
	const session, sessionFile = "outside-worker", "/sessions/outside-worker.jsonl"
	rig.conns.Register(launch.Claim, fake.NewConn())
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: launch.Claim, Generation: launch.ProcessGeneration, Session: session,
			SessionFile: sessionFile, PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: launch.Claim, Generation: launch.ProcessGeneration, Session: session},
	} {
		if err := m.Handle(ctx, ev); err != nil {
			t.Fatalf("register the worker: %v", err)
		}
	}
	if err := st.RecordTaskSession(ctx, launch, session); err != nil {
		t.Fatal(err)
	}

	for _, row := range []struct {
		name string
		answer
		failed, ended bool
	}{
		{"a 404 without the code", answer{http.StatusNotFound, `{"error":"not found"}`}, false, false},
		{"Dispatch cannot answer", answer{http.StatusServiceUnavailable, `{"code":"UNAVAILABLE","error":"try again"}`}, true, false},
		{"Dispatch does not show the issue", answer{http.StatusNotFound, `{"code":"ISSUE_NOT_FOUND","error":"issue not found"}`}, false, true},
	} {
		workflow.Store(&row.answer)
		if err := queue.reconcile(ctx, intake.IssueHint{Issue: source.Issue, Reload: true}); (err != nil) != row.failed {
			t.Fatalf("%s: the source's reconcile ended with %v, want an error: %t", row.name, err, row.failed)
		}
		if launch, err = st.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun); err != nil {
			t.Fatal(err)
		}
		if ended := launch.EndedAt != nil && launch.ScopeEnd != nil; ended != row.ended || (len(stopped) == 1) != row.ended {
			t.Fatalf("%s: the launch is ended %t after the stops %v, want ended %t", row.name, ended, stopped, row.ended)
		}
	}
	if stopped[0].Incarnation != launch.ProcessLocator.Incarnation {
		t.Errorf("the daemon stopped %+v, want the task's own process %+v", stopped[0], *launch.ProcessLocator)
	}
	worker, found, err := st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found || worker.Session != session || worker.SessionFile != sessionFile || launch.Session != session {
		t.Errorf("the worker's claim holds session %q in %q and its launch %q (found %t, error %v), want the session kept for when the source is shown again",
			worker.Session, worker.SessionFile, launch.Session, found, err)
	}
}
