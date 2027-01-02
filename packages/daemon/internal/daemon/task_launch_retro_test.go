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

func TestGeneratedRetroLaunchDeliversItsExactTaskToItsAuthenticatedWorker(t *testing.T) {
	t.Parallel()
	checkGeneratedRetroDelivery(t)
}

func TestGeneratedRetroCheckoutFollowsTheOriginalInput(t *testing.T) {
	t.Parallel()
	const original = "0123456789abcdef0123456789abcdef01234567"
	const receipt = "original-reviewed-work"
	for _, state := range []string{"open", "merged"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			definition := dispatch.WorkflowTask{ID: generatedRetroTask, BlockID: generatedRetroTask, Role: "retro", Repository: generatedRetroRepository, PullRequest: 5}
			a := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: generatedRetroTask, Definition: definition,
				Inputs: []dispatch.WorkflowInput{{Attempt: "producer"}}}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION",
				Attempts: []dispatch.WorkflowAttempt{a, {ID: "producer", TaskKey: "default/build", Delivered: state == "merged",
					Report: &report.Receipt{ID: receipt, Run: "producer", Launch: 1, Commit: original,
						PullRequest: &report.ResultPullRequest{Repository: generatedRetroRepository, Number: 5}}}},
				PullRequests: []dispatch.WorkflowPull{{Repository: generatedRetroRepository, Number: 5, Head: generatedRetroHead, State: state}}}
			confirmed := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: generatedRetroRepository,
				PullRequest: 5, Revision: generatedRetroHead}
			if state == "merged" {
				confirmed.Revision = strings.Repeat("d", 40)
				snapshot.PullRequests[0].Merge = confirmed.Revision
			}
			w := &workflowRuntime{}
			s, err := w.selectedTaskLaunchSpec(t.Context(), snapshot, a, custodyTestIssue, confirmed)
			if err != nil {
				t.Fatal(err)
			}
			if !s.usesTaskWorktree() {
				t.Fatal("the generated retro would start in the shared issue directory, which can be recreated from main")
			}
			if got := s.taskWorktree(custodyTestIssue); got.Revision != original || got.Name == "" || !got.RequireBase {
				t.Fatalf("the retro would open %+v; want a separate checkout of the reviewed commit %s", got, original)
			}
			if s.Placement != confirmed {
				t.Fatalf("physical checkout changed the confirmed placement: %+v", s.Placement)
			}
			launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: custodyTestIssue, Task: generatedRetroTask, Attempt: a.ID, Launch: 1}}
			brief, err := renderTaskLaunchBrief(snapshot, a, launch, report.Confirmation{Placement: &confirmed}, taskTextOptions{})
			if err != nil {
				t.Fatal(err)
			}
			for _, input := range []string{original, receipt, generatedRetroRepository + "#5"} {
				if !strings.Contains(brief, input) {
					t.Errorf("the worker's brief omits its retrospective input %q", input)
				}
			}
			if strings.Contains(brief, confirmed.Revision) {
				t.Errorf("the worker's brief exposes placement revision %s instead of the reviewed revision %s", confirmed.Revision, original)
			}
		})
	}
}

func TestGeneratedRetroWaitsForItsExistingProcessReceipt(t *testing.T) {
	t.Parallel()
	worker := mustClaimToken(t, custodyTestIssue, claim.RoleRetro)
	loc := &runtime.Locator{Claim: worker, Incarnation: "retro-generation-2"}
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: generatedRetroRepository,
		PullRequest: 5, Revision: generatedRetroHead}
	attempt := dispatch.WorkflowAttempt{
		ID: custodyTestAttempt, TaskKey: generatedRetroTask, TeamRun: "team",
		Definition: dispatch.WorkflowTask{ID: generatedRetroTask, BlockID: generatedRetroTask, Role: "retro"},
		Launches:   []dispatch.WorkflowLaunch{{Number: 1, Session: generatedRetroSession, Placement: &place}},
	}
	s := taskStart{
		snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Attempts: []dispatch.WorkflowAttempt{attempt}},
		attempt:  attempt,
		issue:    custodyTestIssue,
		binding:  report.Binding{Repository: generatedRetroRepository},
		expected: place,
		launch: store.SavedTaskLaunch{
			TaskLaunch:      claim.TaskLaunch{Issue: custodyTestIssue, Task: generatedRetroTask, Attempt: attempt.ID, Launch: 1},
			TaskLaunchProof: claim.TaskLaunchProof{TeamRun: attempt.TeamRun},
			Claim:           worker, Session: generatedRetroSession, ProcessGeneration: 2,
		},
		c: supervise.Claim{
			Token: worker, Role: claim.RoleRetro, State: supervise.StateReady,
			Session: generatedRetroSession, Generation: 2, Locator: loc,
		},
	}
	s.readDispatchLaunch()
	s.facts.Left.Settled = true
	s.facts.Launch = taskgraph.StartLaunch{Number: 1, Generation: 2, Session: generatedRetroSession}
	s.facts.Worker = taskgraph.StartWorker{State: taskgraph.WorkerFree, Process: taskgraph.ProcessRuns, Session: generatedRetroSession}
	s.facts.Message = taskgraph.MessageOfLaunch
	next := func() taskgraph.StartStep {
		t.Helper()
		s.facts.Place = taskgraph.PlaceUnread
		s.facts.Worker.OwnsLaunch = taskSessionOwnsLaunch(s.c, s.launch, attempt.TeamRun)
		if err := s.readPlace(t.Context()); err != nil {
			t.Fatal(err)
		}
		return taskgraph.NextStart(s.facts)
	}
	if step := next(); step.Do != taskgraph.StartWaits || step.Missing != taskgraph.MissingSession || !step.Unbound {
		t.Fatalf("an unproved process should wait for reconciliation before delivery, got %+v", step)
	}
	s.launch.ProcessLocator = loc
	s.held = []store.SavedTaskLaunch{s.launch}
	if step := next(); step.Do != taskgraph.SendMessage {
		t.Fatalf("the recovered process should receive its existing delivery, got %+v", step)
	}

	s.launch.Launch++
	s.launch.Session, s.launch.ProcessGeneration, s.launch.ProcessLocator = "", 0, nil
	s.readDispatchLaunch()
	s.facts.Launch = taskgraph.StartLaunch{Number: 2}
	s.facts.Dispatch = taskgraph.DispatchLaunch{}
	s.facts.Message = taskgraph.MessageNone
	s.facts.Fit.Read = true
	s.facts.Confirmed = true
	if step := next(); step.Do != taskgraph.RestartProcess {
		t.Fatalf("a retry of the same task should reopen the copy without losing its session, got %+v", step)
	}
}

func checkGeneratedRetroDelivery(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	r := launchGeneratedRetro(t, nil)
	spec := r.spec
	if spec.Role != "retro" || spec.Issue != custodyTestIssue || spec.Tree != custodyTestIssue || spec.Repository.String() != generatedRetroRepository ||
		spec.ReviewHead != generatedRetroHead || spec.TaskScope || spec.ResumeSessionID != "" || spec.Claim == mustClaimToken(t, custodyTestIssue, claim.RoleImplementer) {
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
		t.Fatal("the generated retro's launch omitted its retro skill guidance")
	}
	pending := r.machine.View().Claim.Pending
	if pending == nil || pending.TaskLaunch == nil || *pending.TaskLaunch != r.launch.TaskLaunch || pending.ID != r.launch.BindingID ||
		!strings.Contains(pending.Task, " as retro.") || !strings.Contains(pending.Task, generatedRetroHead) {
		t.Fatal("the registered worker's task did not carry the exact generated retro attempt and revision")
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
	generatedRetroTask       = "generated/retro/1/default/build"
	generatedRetroRepository = "acme/widgets"
	generatedRetroHead       = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	generatedRetroSession    = "retro-session"
)

type generatedRetroLaunch struct {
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

func launchGeneratedRetro(t *testing.T, handlers []intake.Handler) *generatedRetroLaunch {
	t.Helper()
	ctx := t.Context()
	const revision = 7
	r := &generatedRetroLaunch{st: taskCustodyTestStore(t), rig: newIssueRig(t)}
	st, rig := r.st, r.rig
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, generatedRetroTask, revision)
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
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: generatedRetroTask, TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: generatedRetroTask, BlockID: generatedRetroTask, Role: "retro", Repository: generatedRetroRepository, PullRequest: 5}}
	r.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{attempt}, PullRequests: []dispatch.WorkflowPull{{Repository: generatedRetroRepository, Number: 5, Head: generatedRetroHead}}}
	r.slot = dispatch.WorkflowTaskSlot{Key: generatedRetroTask, Role: "retro", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: revision}
	if err := r.w.launchSelectedTask(ctx, r.snapshot, r.slot); err != nil {
		t.Fatalf("launch the confirmed generated retro: %v", err)
	}
	spawns := rig.rt.CallsOf("Spawn")
	if len(spawns) != 1 {
		t.Fatalf("the supervisor launched %d processes, want one retro", len(spawns))
	}
	r.spec = spawns[0].Spec
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, generatedRetroTask, custodyTestAttempt)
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
	registered := r.post("/legion/v1/claims/register", claim.RegisterRequest{BootToken: r.spec.BootToken, SessionID: generatedRetroSession, AgentID: generatedRetroSession,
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
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: r.spec.Claim, Generation: r.spec.Generation, Session: generatedRetroSession}); err != nil {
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
	ended     []report.TaskWaitEnd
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

func (c *retroLaunchAuthority) EndTaskWait(_ context.Context, issue, id string, end report.TaskWaitEnd) (report.TaskWait, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range c.waits {
		wait := &c.waits[i]
		if c.workflow == nil || issue != c.workflow.Issue || wait.ID != id {
			continue
		}
		c.ended = append(c.ended, end)
		if wait.Current {
			at := time.Now().UTC().Truncate(time.Microsecond)
			wait.EndedAt, wait.EndReason, wait.Current = &at, end.EndReason, false
		}
		return *wait, nil
	}
	return report.TaskWait{}, &dispatch.Error{Status: http.StatusNotFound}
}

func (c *retroLaunchAuthority) waitWrites() ([]report.TaskWaitDeclaration, []report.TaskWaitEnd) {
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
