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

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestGeneratedRetroLaunchDeliversItsExactTaskToItsAuthenticatedWorker(t *testing.T) {
	t.Parallel()
	checkGeneratedRetroDelivery(t)
}

func TestRetainedRetroLaunchIgnoresACollidingRepositoryRole(t *testing.T) {
	t.Parallel()
	r := launchRetro(t, nil, "converted-original-retrospective", true)
	checkRetroDelivery(t, r)
	for _, kind := range r.client.roleTypes {
		if kind != "" {
			t.Fatalf("a retrospective launch conveyed task type %q to Dispatch", kind)
		}
	}
}

func TestSealedRetroKeepsItsLiveProcessAndForwardsTheOriginalReport(t *testing.T) {
	t.Parallel()
	for _, early := range []bool{true, false} {
		t.Run(map[bool]string{true: "before adoption", false: "after adoption"}[early], func(t *testing.T) {
			ctx := t.Context()
			st, rig := taskCustodyTestStore(t), newIssueRig(t)
			rig.sup.store, rig.sup.deps.Store = st, st
			lifecycle, err := st.OpenTreeLifecycle(ctx, rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			worker, m, conn := readyExecutionWorker(t, rig, lifecycle.Epoch, "positional-retro")
			const delivery = "outbox:70"
			for _, event := range []supervise.Event{
				supervise.RequestDeliver{Claim: worker, ID: delivery, Generation: 1, RetroRun: 1, PlanTask: "work", Task: "Review the plan."},
				supervise.StreamTurnStart{Claim: worker, DeliveryID: delivery},
			} {
				if err := m.Handle(ctx, event); err != nil {
					t.Fatal(err)
				}
			}
			c := m.View().Claim
			team, err := store.ReserveImportedTaskTeam(ctx, st.Pool(), custodyTestIssue)
			if err != nil {
				t.Fatal(err)
			}
			importID := uuid.NewString()
			alias := "converted-" + importUUID(importID, "retro/work")
			task := "default/" + alias
			run := store.LegacyTaskRun{Task: "work", Kind: "retro", Role: "implementer", Generation: 1, Starts: 1,
				State: "open", Claim: string(worker), StartCommit: generatedRetroHead}
			run.Record.ID = custodyTestAttempt
			payload := dispatch.TaskWorkflowImport{ID: importID, Attempts: []dispatch.TaskImportAttempt{
				{ID: custodyTestAttempt, Task: alias, TeamRun: team, Current: true, LegacyTask: "work"},
			}}
			if _, err := st.Pool().Exec(ctx, `insert into task_workflow_imports
				(issue, project, import_id, generation, tasks, legacy, payload, imported_at)
				values ($1, 'LEGION', $2::uuid, 1, '[]', jsonb_build_object('runs', $3::jsonb,
					'claims', (select jsonb_agg(to_jsonb(c)) from claims c where c.token = $4),
					'deliveries', (select jsonb_agg(to_jsonb(d)) from pending_task_deliveries d where d.claim_token = $4)),
					$5::jsonb, now())`, custodyTestIssue, importID, []store.LegacyTaskRun{run}, worker, payload); err != nil {
				t.Fatal(err)
			}
			view := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Status: record.DoneStatus,
				Tasks: []dispatch.WorkflowTaskSlot{{ID: alias, Key: task, Role: "retro", Attempt: custodyTestAttempt, TeamRun: team,
					Serves: new("default/work"), MergeOccurrence: new("original-merge"), LaunchReady: true, ReadinessRevision: 7}},
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, Task: alias, TaskKey: task, TeamRun: team, Current: true,
					Definition: dispatch.WorkflowTask{ID: alias, Role: "retro"}}},
			}
			client := &sealedRetroAuthority{retroLaunchAuthority: retroLaunchAuthority{
				taskConfirmationTestClient: taskConfirmationTestClient{team: team, acceptedRevision: 7}, workflow: &view,
			}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION",
				projectID: rig.project, outbox: &outbox{supervisor: rig.sup}}
			if !early {
				if err := w.launchSelectedTask(ctx, view, view.Tasks[0]); err != nil {
					t.Fatal(err)
				}
			}
			facts := report.Facts{Summary: "The original retrospective.", Rating: new(4), RatingReason: new("The plan fitted the work."),
				Commit: strings.Repeat("a", 40)}
			if scoped, err := store.StageLegacyRetrospectiveReport(ctx, st.Pool(), custodyTestIssue, worker, c.Session, c.Generation, 1, facts); err != nil || !scoped {
				t.Fatalf("the legacy completion did not keep its scope: %t, %v", scoped, err)
			}
			for range 2 {
				if err := w.prepareTaskWorkflow(ctx, custodyTestIssue); err != nil {
					t.Fatal(err)
				}
			}
			if client.confirmations != 1 || client.binding.Session != c.Session || client.binding.AgentKey != string(worker) ||
				len(client.submitted) != 1 || client.submitted[0].BindingID != client.binding.BindingID ||
				client.submitted[0].Commit != "" || client.submitted[0].Rating == nil || *client.submitted[0].Rating != 4 {
				t.Fatalf("the original worker did not use one exact binding and rated report: %d confirmations, %+v reports",
					client.confirmations, client.submitted)
			}
			if current := m.View().Claim; current.Generation != c.Generation || current.Session != c.Session ||
				len(rig.rt.CallsOf("Spawn")) != 1 || len(conn.Prompts()) != 1 {
				t.Fatal("adoption restarted the original process or sent its work again")
			}
		})
	}
}

type sealedRetroAuthority struct {
	retroLaunchAuthority
	dispatch.RunReports
	submitted []report.Submission
}

func (c *sealedRetroAuthority) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, b report.Binding) (report.Confirmation, error) {
	answer, err := c.retroLaunchAuthority.ConfirmTaskLaunch(ctx, issue, attempt, number, b)
	if err == nil {
		c.workflow.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: number, BindingID: b.BindingID, Session: b.Session,
			Agent: b.AgentKey, Placement: answer.Placement}}
	}
	return answer, err
}

func (c *sealedRetroAuthority) SubmitRunReport(_ context.Context, issue, attempt string, in report.Submission) (report.Receipt, error) {
	c.submitted = append(c.submitted, in)
	return report.Receipt{ID: uuid.NewString(), Issue: issue, Run: attempt, Launch: in.Launch, Session: in.Session,
		Status: report.Accepted, Facts: in.Facts}, nil
}

func TestRetainedAliasNeedsDispatchRetrospectiveAuthorityAfterClose(t *testing.T) {
	t.Parallel()
	const issue, task, team = "LEGION-209", "converted-original-retrospective", "original-team-run"
	attempt := dispatch.WorkflowAttempt{
		ID: "original-retrospective", Task: task, TaskKey: "default/" + task, TeamRun: team,
		TeamIssue: issue, Current: true, Definition: dispatch.WorkflowTask{ID: task, Role: "retro"},
	}
	valid := dispatch.WorkflowTaskSlot{
		ID: task, Key: attempt.TaskKey, Role: "retro", Attempt: attempt.ID, TeamRun: team,
		Serves: new("default/work"), MergeOccurrence: new("original-merge-occurrence"),
	}
	for _, tc := range []struct {
		name   string
		update func(*dispatch.WorkflowTaskSlot)
		want   bool
	}{
		{"original duty", func(*dispatch.WorkflowTaskSlot) {}, true},
		{"role alone", func(s *dispatch.WorkflowTaskSlot) { s.Serves, s.MergeOccurrence = nil, nil }, false},
		{"release only", func(s *dispatch.WorkflowTaskSlot) { s.MergeOccurrence, s.ReleaseRequired = nil, true }, false},
		{"other attempt", func(s *dispatch.WorkflowTaskSlot) { s.Attempt = "different-retrospective" }, false},
		{"other team", func(s *dispatch.WorkflowTaskSlot) { s.TeamRun = "different-team-run" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			slot := valid
			tc.update(&slot)
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Status: record.DoneStatus, Tasks: []dispatch.WorkflowTaskSlot{slot}}
			if got := ownRetro(snapshot, slot, attempt); got != tc.want {
				t.Fatalf("original retrospective can finish after Close: %t; want %t", got, tc.want)
			}
			spec := taskLaunchSpec{Definition: attempt.Definition, RetainedRetro: retainedRetroForLaunch(snapshot, attempt)}
			if got := spec.generatedRetro(claim.RoleRetro); got != tc.want {
				t.Fatalf("launch has the built-in retrospective role: %t; want %t", got, tc.want)
			}
		})
	}
}

func checkGeneratedRetroDelivery(t *testing.T) {
	t.Helper()
	checkRetroDelivery(t, launchGeneratedRetro(t, nil))
}

func checkRetroDelivery(t *testing.T, r *generatedRetroLaunch) {
	t.Helper()
	ctx := t.Context()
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
	return launchRetro(t, handlers, generatedRetroTask, false)
}

func launchRetro(t *testing.T, handlers []intake.Handler, task string, retained bool) *generatedRetroLaunch {
	t.Helper()
	ctx := t.Context()
	const revision = 7
	key, block := task, task
	if retained {
		key, block = "default/"+task, ""
	}
	r := &generatedRetroLaunch{st: taskCustodyTestStore(t), rig: newIssueRig(t)}
	st, rig := r.st, r.rig
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, key, revision)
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
		repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
			return []stepplan.PlanRole{{Name: "retro", Type: stepplan.TypeTesting, Prompt: "Run the repository checks."}}, nil
		},
	}
	r.client = &retroLaunchAuthority{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: revision}}
	r.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: r.client, dispatchProject: "LEGION", projectID: rig.project, outbox: &outbox{supervisor: rig.sup}}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, Task: task, TaskKey: key, TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: task, BlockID: block, Role: "retro", Repository: generatedRetroRepository, PullRequest: 5}}
	r.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{attempt}, PullRequests: []dispatch.WorkflowPull{{Repository: generatedRetroRepository, Number: 5, Head: generatedRetroHead}}}
	r.slot = dispatch.WorkflowTaskSlot{ID: task, Key: key, Role: "retro", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: revision}
	if retained {
		r.slot.Serves, r.slot.MergeOccurrence = new("default/build"), new("the-original-merge")
		r.snapshot.Tasks = []dispatch.WorkflowTaskSlot{r.slot}
	}
	if err := r.w.launchSelectedTask(ctx, r.snapshot, r.slot); err != nil {
		t.Fatalf("launch the confirmed generated retro: %v", err)
	}
	spawns := rig.rt.CallsOf("Spawn")
	if len(spawns) != 1 {
		t.Fatalf("the supervisor launched %d processes, want one retro", len(spawns))
	}
	r.spec = spawns[0].Spec
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, key, custodyTestAttempt)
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
	roleTypes []string
}

func (c *retroLaunchAuthority) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.roleTypes = append(c.roleTypes, binding.RoleType)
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
