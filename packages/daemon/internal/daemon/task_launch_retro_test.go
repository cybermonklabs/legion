package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTaskReconcileStartsOnlyThePlannedRetro(t *testing.T) {
	t.Parallel()
	const planned = "retrospective"
	snapshot := dispatch.WorkflowSnapshot{
		Issue: custodyTestIssue, Open: true, Status: "in_progress", Labeled: true,
		Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: planned, Role: "retro"}}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "generated/retro/1/default/build", Key: "generated/retro/1/default/build", Role: "retro", Ready: true, Serves: new("default/build")},
			{ID: planned, Key: "plan/" + planned, Role: "retro", Ready: true},
		},
	}
	facts, _, _ := taskGraphInputs(snapshot, taskIssueFacts{admitted: true}, "", time.Now())
	want := []taskgraph.Action{{Kind: taskgraph.Launch, Task: "plan/" + planned}}
	if got := taskgraph.Decide(facts); !slices.Equal(got, want) {
		t.Fatalf("the daemon scheduled %+v, want only the planned retro %+v", got, want)
	}
	t.Log("the daemon ignored the generated retro offered by an older Dispatch and scheduled the planned one")
}

func TestPlannedRetroBindingUsesItsDeclaredReview(t *testing.T) {
	t.Parallel()
	other := dispatch.WorkflowAttempt{ID: "unrelated-review", Report: &report.Receipt{Facts: report.Facts{
		Commit: strings.Repeat("c", 40), PullRequest: &report.ResultPullRequest{Repository: plannedRetroRepository, Number: 9},
	}}}
	review := dispatch.WorkflowAttempt{ID: "declared-review", Report: &report.Receipt{
		Launch: 1, Facts: report.Facts{Commit: plannedRetroHead},
	}, Launches: []dispatch.WorkflowLaunch{{Number: 1, Placement: &report.Placement{Repository: plannedRetroRepository, PullRequest: 5}}}}
	snapshot := dispatch.WorkflowSnapshot{Attempts: []dispatch.WorkflowAttempt{other, review}}
	retro := dispatch.WorkflowAttempt{Definition: dispatch.WorkflowTask{Role: "retro"}, Inputs: []dispatch.WorkflowInput{{Attempt: review.ID}}}
	binding := taskLaunchBinding(snapshot, retro, dispatch.WorkflowTaskSlot{Key: plannedRetroTask}, store.SavedTaskLaunch{}, "retro")
	if binding.Repository != plannedRetroRepository || binding.PullRequest != 5 || binding.Revision != plannedRetroHead {
		t.Fatalf("retro binding = %+v, want pull 5 and its declared review revision %s", binding, plannedRetroHead)
	}
	movedHead := strings.Repeat("d", 40)
	snapshot.PullRequests = []dispatch.WorkflowPull{{Repository: plannedRetroRepository, Number: 5, Head: movedHead}}
	binding = taskLaunchBinding(snapshot, retro, dispatch.WorkflowTaskSlot{Key: plannedRetroTask}, store.SavedTaskLaunch{}, "retro")
	if binding.PullRequest != 5 || binding.Revision != movedHead {
		t.Fatalf("retro binding after merger moved pull 5 = %+v, want revision %s", binding, movedHead)
	}
	retro.Inputs = append(retro.Inputs, dispatch.WorkflowInput{Attempt: other.ID})
	binding = taskLaunchBinding(snapshot, retro, dispatch.WorkflowTaskSlot{Key: plannedRetroTask}, store.SavedTaskLaunch{}, "retro")
	if binding.PullRequest != 0 || binding.Revision != "" {
		t.Fatalf("retro binding chose one of two conflicting declared subjects: %+v", binding)
	}
}

func TestPlannedRetroLaunchDeliversItsExactTaskToItsAuthenticatedWorker(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := launchPlannedRetro(t, nil)
	spec := r.spec
	if spec.Role != "retro" || spec.Issue != custodyTestIssue || spec.Tree != custodyTestIssue || spec.Repository.String() != plannedRetroRepository ||
		spec.ReviewHead != plannedRetroHead || spec.TaskScope || spec.ResumeSessionID != "" || spec.Claim == mustClaimToken(t, custodyTestIssue, claim.RoleImplementer) {
		t.Fatal("the retro launch did not keep its role, original issue checkout, and distinct fresh claim")
	}
	if r.app != appauth.Review || !spec.PhaseCommits.Known || spec.PhaseCommits.Commits {
		t.Fatalf("retro selected app %s and commit permissions %+v, want the read-side app and no commits", r.app, spec.PhaseCommits)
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
		t.Fatal("the planned retro's launch omitted its retro skill guidance")
	}
	pending := r.machine.View().Claim.Pending
	if pending == nil || pending.TaskLaunch == nil || *pending.TaskLaunch != r.launch.TaskLaunch || pending.ID != r.launch.BindingID ||
		!strings.Contains(pending.Task, " as retro.") || !strings.Contains(pending.Task, plannedRetroHead) {
		t.Fatal("the registered worker's task did not carry the exact planned retro attempt and revision")
	}
	r.client.launch = r.launch.TaskLaunch
	request := claim.TaskDeliveryRequest{BootCaller: claim.BootCaller{BootToken: spec.BootToken}, Generation: spec.Generation,
		DeliveryID: pending.ID, TaskLaunch: r.launch.TaskLaunch}
	response := r.post("/legion/v1/claims/task", request, http.StatusOK)
	var authorized api.ClaimTaskResponse
	if err := json.Unmarshal(response.Body.Bytes(), &authorized); err != nil || authorized.DeliveryID != r.launch.BindingID {
		t.Fatalf("exact retro delivery authorization = %+v, %v", authorized, err)
	}
	request.TaskLaunch.Launch++
	r.post("/legion/v1/claims/task", request, http.StatusConflict)
}

const (
	plannedRetroTask       = "default/look-back"
	plannedRetroID         = "look-back"
	plannedRetroRepository = "acme/widgets"
	plannedRetroHead       = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	plannedRetroSession    = "retro-session"
)

type plannedRetroLaunch struct {
	st       *store.Store
	rig      *issueRig
	client   *retroLaunchAuthority
	w        *workflowRuntime
	team     string
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
	spec     runtime.SpawnSpec
	launch   store.SavedTaskLaunch
	machine  *supervise.Machine
	app      appauth.AppRole
	secret   string
	post     func(path string, payload any, want int) *httptest.ResponseRecorder
}

func launchPlannedRetro(t *testing.T, handlers []intake.Handler) *plannedRetroLaunch {
	t.Helper()
	ctx := t.Context()
	const revision = 7
	r := &plannedRetroLaunch{st: taskCustodyTestStore(t), rig: newIssueRig(t)}
	st, rig := r.st, r.rig
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, plannedRetroTask, revision)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	r.team = take.TeamRun
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rig.sup.store, rig.sup.deps.Store = st, st
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	rig.sup.deps.Specs = specs{project: rig.project, stateDir: t.TempDir(), prompts: composer,
		identity: func(_ context.Context, app appauth.AppRole, role claim.Role, _ ghrepo.Repository) (runtime.GitIdentity, error) {
			if role == "retro" {
				r.app = app
			}
			return runtime.GitIdentity{}, nil
		},
	}
	r.client = &retroLaunchAuthority{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: revision}}
	r.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: r.client, dispatchProject: "LEGION", projectID: rig.project, outbox: &outbox{supervisor: rig.sup}}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: plannedRetroTask, TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: plannedRetroID, Role: "retro", Repository: plannedRetroRepository, PullRequest: 5}}
	r.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Plan:     &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{attempt.Definition}},
		Attempts: []dispatch.WorkflowAttempt{attempt}, PullRequests: []dispatch.WorkflowPull{{Repository: plannedRetroRepository, Number: 5, Head: plannedRetroHead}}}
	r.slot = dispatch.WorkflowTaskSlot{ID: plannedRetroID, Key: plannedRetroTask, Role: "retro", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: revision}
	if err := r.w.launchSelectedTask(ctx, r.snapshot, r.slot); err != nil {
		t.Fatalf("launch the confirmed planned retro: %v", err)
	}
	spawns := rig.rt.CallsOf("Spawn")
	if len(spawns) != 1 {
		t.Fatalf("the supervisor launched %d processes, want one retro", len(spawns))
	}
	r.spec = spawns[0].Spec
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, plannedRetroTask, custodyTestAttempt)
	if err != nil || !found || launch.Claim != r.spec.Claim || launch.ProcessGeneration != r.spec.Generation {
		t.Fatalf("the spawned retro did not retain its exact process custody: found %t, %v", found, err)
	}
	r.launch = launch

	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: rig.sup, BootTokens: api.NewBootTokens(st), Project: rig.project,
		DispatchProject: "LEGION", Pool: st.Pool(), Record: record.NewStore(), Trees: st, Dispatch: r.client, Pause: retroLaunchPause{store: st},
		Handlers: handlers, Log: quietLogger()}).Handler
	r.post = func(path string, payload any, want int) *httptest.ResponseRecorder {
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
	rig.conns.Register(r.spec.Claim, fake.NewConn())
	registered := r.post("/legion/v1/claims/register", claim.RegisterRequest{BootToken: r.spec.BootToken, SessionID: plannedRetroSession, AgentID: plannedRetroSession,
		OmpSessionFile: "/sessions/retro.jsonl", PluginContract: api.DaemonAPIVersion()}, http.StatusOK)
	var answer claim.RegisterResponse
	if err := json.Unmarshal(registered.Body.Bytes(), &answer); err != nil || answer.Secret == "" {
		t.Fatalf("read the registered retro's secret from %s: %v", registered.Body, err)
	}
	r.secret = answer.Secret
	machine, unpin, found, err := rig.sup.MachineOf(ctx, r.spec.Claim)
	if err != nil || !found {
		t.Fatalf("read the registered retro claim: found %t, %v", found, err)
	}
	t.Cleanup(unpin)
	r.machine = machine
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: r.spec.Claim, Generation: r.spec.Generation, Session: plannedRetroSession}); err != nil {
		t.Fatal(err)
	}
	if r.client.placement == nil {
		t.Fatal("the authenticated retro launch produced no confirmed placement")
	}
	r.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, Placement: r.client.placement}}
	if err := r.w.launchSelectedTask(ctx, r.snapshot, r.slot); err != nil {
		t.Fatalf("bind the registered retro session: %v", err)
	}
	return r
}

type retroLaunchAuthority struct {
	taskConfirmationTestClient
	launch    claim.TaskLaunch
	binding   report.Binding
	placement *report.Placement
	mu        sync.Mutex
	workflow  *dispatch.WorkflowSnapshot
	waits     []report.TaskWait
	declared  []report.TaskWaitDeclaration
	ended     []report.TaskWaitProof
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

func (c *retroLaunchAuthority) show(snapshot dispatch.WorkflowSnapshot) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.workflow = &snapshot
}

func (c *retroLaunchAuthority) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.workflow == nil || issue != c.workflow.Issue {
		return c.taskConfirmationTestClient.WorkflowSnapshot(ctx, issue)
	}
	snapshot := *c.workflow
	snapshot.People = &dispatch.WorkflowPeople{}
	for _, wait := range c.waits {
		snapshot.People.Waits = append(snapshot.People.Waits, dispatch.WorkflowWait{ID: wait.ID, TaskKey: &wait.Task, Attempt: &wait.Attempt,
			Current: wait.Current, TaskWait: &wait})
	}
	return snapshot, nil
}

func (c *retroLaunchAuthority) DeclareTaskWait(_ context.Context, issue, id string, in report.TaskWaitDeclaration) (report.TaskWait, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.workflow == nil || issue != c.workflow.Issue {
		return report.TaskWait{}, &dispatch.Error{Status: http.StatusNotFound}
	}
	c.declared = append(c.declared, in)
	wait := report.TaskWait{ID: id, Task: in.Task, Attempt: in.Attempt, Launch: in.Launch, Session: in.Session,
		WaitingOn: in.WaitingOn, WakeAt: in.WakeAt, DeclaredAt: time.Now().UTC().Truncate(time.Microsecond), Current: true}
	c.waits = append(c.waits, wait)
	return wait, nil
}

func (c *retroLaunchAuthority) EndTaskWait(_ context.Context, issue, id string, proof report.TaskWaitProof) (report.TaskWait, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.waits {
		wait := &c.waits[i]
		if c.workflow == nil || issue != c.workflow.Issue || wait.ID != id {
			continue
		}
		c.ended = append(c.ended, proof)
		if wait.Current {
			at := time.Now().UTC().Truncate(time.Microsecond)
			wait.EndedAt, wait.Current = &at, false
		}
		return *wait, nil
	}
	return report.TaskWait{}, &dispatch.Error{Status: http.StatusNotFound}
}

func (c *retroLaunchAuthority) waitWrites() ([]report.TaskWaitDeclaration, []report.TaskWaitProof) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.declared), slices.Clone(c.ended)
}

type retroLaunchPause struct {
	api.PauseService
	store *store.Store
}

func (p retroLaunchPause) OpenPause(ctx context.Context) (store.Pause, bool, error) {
	return p.store.OpenPause(ctx, "LEGION")
}
