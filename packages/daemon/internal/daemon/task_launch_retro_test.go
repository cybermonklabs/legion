package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestGeneratedRetroLaunchDeliversItsExactTaskToItsAuthenticatedWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	const task = "generated/retro/1/default/build"
	const repository = "acme/widgets"
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	const session = "retro-session"
	const revision = 7
	const attemptID = custodyTestAttempt
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, revision)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attemptID); err != nil {
		t.Fatal(err)
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var selectedApp appauth.AppRole
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	rig.sup.deps.Specs = specs{project: rig.project, stateDir: t.TempDir(), prompts: composer,
		identity: func(_ context.Context, app appauth.AppRole, role claim.Role, _ ghrepo.Repository) (runtime.GitIdentity, error) {
			if role == "retro" {
				selectedApp = app
			}
			return runtime.GitIdentity{}, nil
		},
	}
	client := &retroLaunchAuthority{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: revision}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: rig.project, outbox: &outbox{supervisor: rig.sup}}
	attempt := dispatch.WorkflowAttempt{ID: attemptID, TaskKey: task, TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: task, BlockID: task, Role: "retro", Repository: repository, PullRequest: 5}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{attempt}, PullRequests: []dispatch.WorkflowPull{{Repository: repository, Number: 5, Head: head}}}
	slot := dispatch.WorkflowTaskSlot{Key: task, Role: "retro", TeamRun: take.TeamRun, Attempt: attemptID, LaunchReady: true, ReadinessRevision: revision}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("launch the confirmed generated retro: %v", err)
	}
	spawns := rig.rt.CallsOf("Spawn")
	if len(spawns) != 1 {
		t.Fatalf("the supervisor launched %d processes, want one retro", len(spawns))
	}
	spec := spawns[0].Spec
	if spec.Role != "retro" || spec.Issue != custodyTestIssue || spec.Tree != custodyTestIssue || spec.Repository.String() != repository ||
		spec.ReviewHead != head || spec.TaskScope || spec.ResumeSessionID != "" || spec.Claim == mustClaimToken(t, custodyTestIssue, claim.RoleImplementer) {
		t.Fatal("the retro launch did not keep its role, original issue checkout, and distinct fresh claim")
	}
	if selectedApp != appauth.Review || !spec.PhaseCommits.Known || spec.PhaseCommits.Commits {
		t.Fatalf("retro selected app %s and commit permissions %+v, want the read-side app and no commits", selectedApp, spec.PhaseCommits)
	}
	if app, err := roleApps(nil).Of(ctx, spec.Issue, spec.Role); err != nil || app != appauth.Review {
		t.Fatalf("retro credential refresh selected app %s, %v, want the review app outside launch context", app, err)
	}
	var guidance bool
	for _, path := range spec.Prompt.RolePromptPaths {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		guidance = guidance || strings.Contains(string(text), "skill://legion-retro")
	}
	if !guidance {
		t.Fatal("the generated retro's launch omitted its retro skill guidance")
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, attemptID)
	if err != nil || !found || launch.Claim != spec.Claim || launch.ProcessGeneration != spec.Generation {
		t.Fatalf("the spawned retro did not retain its exact process custody: found %t, %v", found, err)
	}

	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: rig.sup, BootTokens: api.NewBootTokens(st), Project: rig.project,
		DispatchProject: "LEGION", Pool: st.Pool(), Record: record.NewStore(), Trees: st, Dispatch: client, Pause: retroLaunchPause{store: st}, Log: quietLogger()}).Handler
	post := func(path string, payload any, want int) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data)))
		if response.Code != want {
			t.Fatalf("POST %s = %d %s, want %d", path, response.Code, response.Body.String(), want)
		}
		return response
	}
	rig.conns.Register(spec.Claim, fake.NewConn())
	post("/legion/v1/claims/register", claim.RegisterRequest{BootToken: spec.BootToken, SessionID: session, AgentID: session,
		OmpSessionFile: "/sessions/retro.jsonl", PluginContract: api.DaemonAPIVersion()}, http.StatusOK)
	machine, unpin, found, err := rig.sup.MachineOf(ctx, spec.Claim)
	if err != nil || !found {
		t.Fatalf("read the registered retro claim: found %t, %v", found, err)
	}
	defer unpin()
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: spec.Claim, Generation: spec.Generation, Session: session}); err != nil {
		t.Fatal(err)
	}
	if client.placement == nil {
		t.Fatal("the authenticated retro launch produced no confirmed placement")
	}
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, Placement: client.placement}}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("bind the registered retro session: %v", err)
	}
	pending := machine.View().Claim.Pending
	if pending == nil || pending.TaskLaunch == nil || *pending.TaskLaunch != launch.TaskLaunch || pending.ID != launch.BindingID ||
		!strings.Contains(pending.Task, " as retro.") || !strings.Contains(pending.Task, head) {
		t.Fatal("the registered worker's task did not carry the exact generated retro attempt and revision")
	}
	client.launch = launch.TaskLaunch
	request := claim.TaskDeliveryRequest{BootCaller: claim.BootCaller{BootToken: spec.BootToken}, Generation: spec.Generation,
		DeliveryID: pending.ID, TaskLaunch: launch.TaskLaunch}
	response := post("/legion/v1/claims/task", request, http.StatusOK)
	var authorized api.ClaimTaskResponse
	if err := json.Unmarshal(response.Body.Bytes(), &authorized); err != nil || authorized.DeliveryID != launch.BindingID {
		t.Fatalf("exact retro delivery authorization = %+v, %v", authorized, err)
	}
	request.TaskLaunch.Launch++
	post("/legion/v1/claims/task", request, http.StatusConflict)
}

type retroLaunchAuthority struct {
	taskConfirmationTestClient
	launch    claim.TaskLaunch
	binding   report.Binding
	placement *report.Placement
}

func (c *retroLaunchAuthority) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	answer, err := c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	if err == nil {
		c.placement = answer.Placement
		if binding.Session != "" {
			c.binding = binding
		}
	}
	return answer, err
}

func (c *retroLaunchAuthority) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	return launch == c.launch && session == c.binding.Session && session != "" && proof.TeamRun == c.binding.TeamRun && proof.BindingID == c.binding.BindingID, nil
}

type retroLaunchPause struct {
	api.PauseService
	store *store.Store
}

func (p retroLaunchPause) OpenPause(ctx context.Context) (store.Pause, bool, error) {
	return p.store.OpenPause(ctx, "LEGION")
}
