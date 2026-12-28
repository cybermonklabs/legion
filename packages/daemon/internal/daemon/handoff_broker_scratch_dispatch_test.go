package daemon

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestADaemonOnTheBrokerWritesItsStepsHandoffRecordAsItself(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	var planner *stepClaimant
	for _, c := range r.claims {
		if c.role == claim.RolePlanner && c.issue == r.key {
			planner = c
		}
	}
	if planner == nil {
		t.Fatalf("the walk holds no planner of %s", r.key)
	}
	var latest struct {
		Author struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		} `json:"author"`
		StepSession string `json:"step_session"`
		Version     int    `json:"version"`
	}
	r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/handoffs/plan/latest", nil, http.StatusOK, &latest)
	t.Logf("the plan handoff of %s: version %d, author %s %s, step_session %s", r.key, latest.Version, latest.Author.Kind, latest.Author.ID, latest.StepSession)
	if latest.Author.Kind != "session" || latest.Author.ID != dispatch.DaemonSession(r.cfg.Project) || latest.StepSession != planner.session {
		t.Fatalf("the plan handoff of %s is %s %s's with step_session %q, want session %s's with step_session %s",
			r.key, latest.Author.Kind, latest.Author.ID, latest.StepSession, dispatch.DaemonSession(r.cfg.Project), planner.session)
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	broker, jkt := sharedScratchBroker(), keyThumbprint(t, key)
	for name, token := range map[string]string{
		"a token of the daemon's session without legion-status": broker.mint(dispatch.DaemonSession(r.cfg.Project), r.cfg.Project, false, jkt),
		"a token of the issue's project proving another daemon": broker.mint(dispatch.DaemonSession("SROTHER"), r.cfg.Project, true, jkt),
	} {
		body, err := json.Marshal(map[string]string{"step_session": planner.session, "body": "A record no daemon of " + r.cfg.Project + " wrote."})
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, r.dispatch.base+"/api/v1/issues/"+r.key+"/handoffs/plan", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Authorization", "DPoP "+token)
		response, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}).Do(request)
		if err != nil {
			t.Fatalf("%s: POST the plan handoff: %v", name, err)
		}
		answer, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		t.Logf("%s: POST the plan handoff of %s with step_session %s = %d %s", name, r.key, planner.session, response.StatusCode, answer)
		if response.StatusCode != http.StatusForbidden || !strings.Contains(string(answer), `"HANDOFF_FORBIDDEN"`) {
			t.Errorf("%s: POST the plan handoff = %d %s, want 403 HANDOFF_FORBIDDEN", name, response.StatusCode, answer)
		}
	}
}

func TestAPlannerTaskWaitsForDispatchToConfirmDurableReportBinding(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	clock := &heldClock{at: time.Now()}
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.Clock = clock
	rig.sup.deps.Specs = reuseModelSpecs{specs{models: []string{stepRecordsModel}}}
	const issue, task, attempt, agent = custodyTestIssue, "@plan", custodyTestAttempt, "report-planner"
	lifecycle, err := st.OpenTreeLifecycle(ctx, rig.project, issue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, issue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(rig.project, issue, agent)
	if err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{
		Token: worker, Project: rig.project, Issue: issue, Tree: issue, TreeEpoch: lifecycle.Epoch,
		Role: claim.RolePlanner, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	rig.conns.Register(worker, conn)
	placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: liveRepo}
	definition := dispatch.WorkflowTask{ID: task, Role: string(claim.RolePlanner), Agent: agent, Model: stepRecordsModel, Repository: liveRepo}
	previous := definition
	previous.ID = "previous"
	initial := withTaskLaunch(ctx, taskLaunchSpec{Definition: previous, Placement: placement})
	if err := machine.Handle(initial, supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	rig.sayReady(worker, machine)
	session := machine.Claim().Session
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, Role: string(claim.RolePlanner), TeamRun: take.TeamRun,
		Attempt: attempt, ReadinessRevision: 6, LaunchReady: true}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Repository: new(liveRepo), Open: true, PlanTask: &slot,
		Attempts: []dispatch.WorkflowAttempt{
			{ID: attempt, Task: task, TaskKey: task, TeamRun: take.TeamRun, Definition: definition, Current: true},
			recordReadyTaskLaunch(t, st, machine.Claim(), previous, &placement),
		}}
	var advertiseDurable, acceptMarkedBind, confirmDurable atomic.Bool
	var binds atomic.Int32
	var confirmed atomic.Pointer[report.Binding]
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch req.Method + " " + req.URL.Path {
		case "GET /api/v2/openapi":
			route := "/api/v2/issues/{key}/runs/{run}/report"
			if advertiseDurable.Load() {
				route = "/api/v2/issues/{key}/runs/{run}/reports"
			}
			_, _ = fmt.Fprintf(w, `{"paths":{%q:{"put":{}}}}`, route)
		case "PUT /api/v2/issues/" + issue + "/runs/" + attempt + "/launches/1":
			binds.Add(1)
			if req.URL.RawQuery != "report_write_route=reports" {
				t.Errorf("the task confirmation did not request durable reports: %s", req.URL)
				answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "missing report_write_route=reports")
				return
			}
			if !acceptMarkedBind.Load() {
				answerRefusal(w, http.StatusBadRequest, "QUERY_KEY_UNKNOWN", "unknown query key report_write_route")
				return
			}
			var binding report.Binding
			if err := json.NewDecoder(req.Body).Decode(&binding); err != nil || binding.BindingID == "" ||
				binding.TeamRun != take.TeamRun || binding.ReadinessRevision != slot.ReadinessRevision || binding.Session != session {
				t.Errorf("invalid planner binding %+v: %v", binding, err)
				answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "invalid planner binding")
				return
			}
			answer := report.Confirmation{Placement: &placement}
			if confirmDurable.Load() {
				answer.ReportWriteRoute = report.DurableWriteRoute
				confirmed.Store(&binding)
			}
			_ = json.NewEncoder(w).Encode(answer)
		default:
			t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL)
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(front.Close)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: dispatch.New(front.URL, 1, front.Client().Transport),
		dispatchProject: "LEGION", projectID: rig.project, outbox: &outbox{supervisor: rig.sup}, log: quietLogger()}

	checkRefused := func(want string, wantBinds int32) {
		t.Helper()
		if err := work.launchSelectedTask(ctx, snapshot, slot); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the planner's launch returned %v, want %q", err, want)
		}
		testwait.Returns(t, "the planner's delivery attempt to settle", machine.Wait)
		if prompts := conn.Prompts(); len(prompts) != 0 {
			t.Fatalf("the planner received %d prompts before Dispatch confirmed the report route", len(prompts))
		}
		if got := binds.Load(); got != wantBinds {
			t.Fatalf("the daemon sent %d bindings, want %d", got, wantBinds)
		}
	}
	checkRefused("Dispatch does not advertise durable run reports", 0)
	advertiseDurable.Store(true)
	checkRefused("QUERY_KEY_UNKNOWN", 1)
	acceptMarkedBind.Store(true)
	checkRefused("Dispatch did not confirm the durable report binding", 2)

	confirmDurable.Store(true)
	if err := work.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("launch the planner after the durable confirmation: %v", err)
	}
	testwait.Returns(t, "the confirmed planner prompt to reach its worker", machine.Wait)
	prompts := conn.Prompts()
	accepted := confirmed.Load()
	if got := binds.Load(); got != 3 || accepted == nil || len(prompts) != 1 || prompts[0].DeliveryID != accepted.BindingID {
		t.Fatalf("got %d binding requests, confirmation %+v and prompts %+v, want one prompt for the confirmed binding", got, accepted, prompts)
	}
	_, raw, marked := strings.Cut(prompts[0].Message, "\n\nTask report identity: ")
	var identity reportTaskIdentity
	if err := json.Unmarshal([]byte(raw), &identity); !marked || err != nil ||
		identity.Run != attempt || identity.Launch != 1 || identity.BindingID != accepted.BindingID ||
		identity.Phase != phase.Planning || identity.ReportWriteRoute != report.DurableWriteRoute {
		t.Fatalf("the planner's prompt has wrong report identity %q: %v", raw, err)
	}
}
