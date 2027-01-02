package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const hiddenSourceSession, hiddenSourceSessionFile = "outside-worker", "/sessions/outside-worker.jsonl"

var sourceHidden = sourceAnswer{http.StatusNotFound, `{"code":"ISSUE_NOT_FOUND","error":"issue not found"}`}

type sourceAnswer struct {
	status int
	body   string
}

// hiddenSourceRig runs a task of LEGION-209 for another project's issue, whose workflow Dispatch answers
// as shown says. Dispatch lists no grant, as for a hidden source.
type hiddenSourceRig struct {
	st      *store.Store
	sup     *supervisor
	client  *dispatch.HTTPClient
	source  string
	launch  store.SavedTaskLaunch
	shown   atomic.Pointer[sourceAnswer]
	stopped []runtime.Locator
}

func newHiddenSourceRig(t *testing.T) *hiddenSourceRig {
	t.Helper()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r := &hiddenSourceRig{st: st, sup: rig.sup, source: take.Issue}
	rig.sup.deps.Runtime = &outsideScopeFixture{Runtime: rig.rt, prove: func(_ context.Context, loc runtime.Locator, _ uint64) error {
		r.stopped = append(r.stopped, loc)
		return nil
	}}
	source := outsideBeforeReservationSnapshot(take, true)
	source.Repository = new("example/project")
	slot, attempt := source.Tasks[0], source.Attempts[0]
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/api/v2/openapi":
			writeOutsideTaskTestJSON(t, w, json.RawMessage(`{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`))
		case req.Method == http.MethodPut && req.URL.Path == "/api/v2/issues/"+source.Issue+"/runs/"+attempt.ID+"/launches/1":
			writeOutsideTaskTestJSON(t, w, report.Confirmation{Placement: &report.Placement{
				Repository: *source.Repository, Workspace: "issue", PlaceKey: source.Issue,
			}, ReportWriteRoute: report.DurableWriteRoute})
		case req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues":
			writeOutsideTaskTestJSON(t, w, dispatchtest.Page(req.URL.Query(), []any{}))
		case outsideTaskRosterRequest(req, "LEGION"):
			writeOutsideTaskTestJSON(t, w, map[string]any{"grants": []any{}})
		case cutoverSnapshot(req, source.Issue):
			shown := r.shown.Load()
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(shown.status)
			if _, err := w.Write([]byte(shown.body)); err != nil {
				t.Errorf("write the workflow answer: %v", err)
			}
		default:
			t.Errorf("unexpected Dispatch request: %s %s", req.Method, req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	r.client = dispatch.New(server.URL, 1, server.Client().Transport)
	if err := r.daemonOf(t, "LEGION").work.runSelectedTask(ctx, r.client, source, slot, attempt); err != nil {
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
	rig.conns.Register(launch.Claim, fake.NewConn())
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: launch.Claim, Generation: launch.ProcessGeneration, Session: hiddenSourceSession,
			SessionFile: hiddenSourceSessionFile, PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: launch.Claim, Generation: launch.ProcessGeneration, Session: hiddenSourceSession},
	} {
		if err := m.Handle(ctx, ev); err != nil {
			t.Fatalf("register the worker: %v", err)
		}
	}
	if err := st.RecordTaskSession(ctx, launch, hiddenSourceSession); err != nil {
		t.Fatal(err)
	}
	r.launch = launch
	return r
}

// daemonOf is the queue of project's daemon on the rig's database.
func (r *hiddenSourceRig) daemonOf(t *testing.T, project string) *taskIssueQueue {
	t.Helper()
	queue, err := newTaskIssueQueue(&workflowRuntime{pool: r.st.Pool(), bootStore: r.st, dispatch: r.client, dispatchProject: project,
		projectID: strings.ToLower(project), outbox: &outbox{supervisor: r.sup}, log: quietLogger(), now: time.Now}, r.client, nil)
	if err != nil {
		t.Fatal(err)
	}
	return queue
}

func (r *hiddenSourceRig) assertEnded(t *testing.T, when string, want bool) {
	t.Helper()
	launch, err := r.st.ReadTaskLaunch(t.Context(), r.launch.TaskLaunch, r.launch.TeamRun)
	if err != nil {
		t.Fatal(err)
	}
	if ended := launch.EndedAt != nil && launch.ScopeEnd != nil; ended != want || (len(r.stopped) == 1) != want {
		t.Fatalf("%s: the launch is ended %t after the stops %v, want ended %t", when, ended, r.stopped, want)
	}
	r.launch = launch
}

func TestOnlyDispatchsOwnAnswerThatASourceIsMissingEndsItsOutsideWork(t *testing.T) {
	t.Parallel()
	r := newHiddenSourceRig(t)
	queue := r.daemonOf(t, "LEGION")
	for _, row := range []struct {
		name          string
		answer        sourceAnswer
		failed, ended bool
	}{
		{"a 404 without the code", sourceAnswer{http.StatusNotFound, `{"error":"not found"}`}, false, false},
		{"Dispatch cannot answer", sourceAnswer{http.StatusServiceUnavailable, `{"code":"UNAVAILABLE","error":"try again"}`}, true, false},
		{"Dispatch does not show the issue", sourceHidden, false, true},
	} {
		r.shown.Store(&row.answer)
		if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: r.source, Reload: true}); (err != nil) != row.failed {
			t.Fatalf("%s: the source's reconcile ended with %v, want an error: %t", row.name, err, row.failed)
		}
		r.assertEnded(t, row.name, row.ended)
	}
	if r.stopped[0].Incarnation != r.launch.ProcessLocator.Incarnation {
		t.Errorf("the daemon stopped %+v, want the task's own process %+v", r.stopped[0], *r.launch.ProcessLocator)
	}
	worker, found, err := r.st.ReadClaim(t.Context(), r.launch.Claim)
	if err != nil || !found || worker.Session != hiddenSourceSession || worker.SessionFile != hiddenSourceSessionFile || r.launch.Session != hiddenSourceSession {
		t.Errorf("the worker's claim holds session %q in %q and its launch %q (found %t, error %v), want the session kept for when the source is shown again",
			worker.Session, worker.SessionFile, r.launch.Session, found, err)
	}
}

func TestAHiddenSourceEndsNoWorkOfAnotherProjectOnTheSameDatabase(t *testing.T) {
	t.Parallel()
	r := newHiddenSourceRig(t)
	r.shown.Store(&sourceHidden)
	if err := r.daemonOf(t, "OTHER").reconcile(t.Context(), intake.IssueHint{Issue: r.source, Reload: true}); err != nil {
		t.Fatal(err)
	}
	r.assertEnded(t, "the daemon of project OTHER may not see the source", false)
}

func TestTheHourlyPassEndsTheWorkForASourceThatBecameHidden(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ended bool
	}{
		{"the launch runs", false},
		{"the launch ended, and nothing proved the end of its child processes", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newHiddenSourceRig(t)
			if row.ended {
				if _, err := r.st.Pool().Exec(t.Context(), `update task_agent_launches set ended_at = now() where binding_id = $1::uuid`, r.launch.BindingID); err != nil {
					t.Fatal(err)
				}
			}
			r.shown.Store(&sourceHidden)
			queue := r.daemonOf(t, "LEGION")
			queue.mu.Lock()
			read := queue.room
			queue.mu.Unlock()
			if err := queue.readRoster(t.Context()); err != nil {
				t.Fatal(err)
			}
			testwait.ReceiveWithin(t, taskCutoverObservation, "the hourly pass's read of the hidden source",
				"no wake tells the daemon that a source became hidden, so the pass must read each source that its work is for", read)
			r.assertEnded(t, "the hourly pass read the hidden source", true)
		})
	}
}
