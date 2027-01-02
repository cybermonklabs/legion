package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const ownerlessAcceptanceRemedy = `set agent="owner" on task "accept"`

func ownerlessAcceptanceReason(who string) string {
	return fmt.Sprintf(`task "accept" gives acceptance, which only the assigned architect gives, and the plan gives it to %s: `, who) + ownerlessAcceptanceRemedy
}

func TestAnAcceptanceTaskThatNamesNoOwnerStartsNothingAndTellsTheArchitect(t *testing.T) {
	t.Parallel()
	const attempt = "00000000-0000-4000-8000-0000000000a1"
	for _, tc := range []struct {
		name, agent, who string
	}{
		{name: "no agent", who: "a fresh agent, because it names no agent"},
		{name: "another agent", agent: "k", who: `the agent "k"`},
		{name: "the owner", agent: "owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			g := newRoleRefusalRig(t, customRoleListed)
			architect := mustClaimToken(t, custodyTestIssue, claim.RoleArchitect)
			if _, err := g.st.OpenTreeLifecycle(ctx, g.r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			builder := g.r.sup.deps.Specs
			g.r.sup.deps.Specs = outboxSpecs{}
			m, _, err := createPinnedForTest(t, g.r.sup, ctx, supervise.Claim{Token: architect, Project: g.r.project,
				Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RoleArchitect, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			g.r.conns.Register(architect, fake.NewConn())
			if err := m.Handle(ctx, supervise.RequestSpawn{Claim: architect}); err != nil {
				t.Fatal(err)
			}
			g.r.sayReady(architect, m)
			g.r.sup.deps.Specs = builder
			before := len(g.r.rt.Calls())

			g.take("accept", attempt, dispatch.WorkflowTask{ID: "accept", Role: "acceptance", Type: "review", Agent: tc.agent}, 5)
			for pass := range 2 {
				if err := g.w.launchSelectedTask(ctx, g.snapshot, g.slots["accept"]); err != nil {
					t.Fatalf("pass %d over the acceptance task: %v", pass+1, err)
				}
			}
			var started []fake.Call
			for _, call := range g.r.rt.Calls()[before:] {
				if call.Method == "Spawn" || call.Method == "Resume" {
					started = append(started, call)
				}
			}
			notices := workerDiedNotices(t, g.st, custodyTestIssue)
			if tc.agent == "owner" {
				launch, found, err := g.st.LatestTaskLaunch(ctx, custodyTestIssue, "accept", attempt)
				if err != nil || !found || launch.Claim != architect || len(notices) != 0 {
					t.Fatalf("the owner's acceptance launch is %+v (found %t, %v) with notices %+v; want it on the architect %s and no notice",
						launch, found, err, notices, architect)
				}
				for _, call := range started {
					if call.Spec.Claim != architect {
						t.Fatalf("the owner's acceptance started %s as %s, want only the architect %s", call.Spec.Claim, call.Spec.Role, architect)
					}
				}
				served := m.View().Claim
				given := served.Pending != nil && served.Pending.TaskLaunch != nil && *served.Pending.TaskLaunch == launch.TaskLaunch
				if served.State == supervise.StateExhausted || served.State == supervise.StateFailed || !given && len(started) == 0 && launch.ProcessGeneration == 0 {
					t.Fatalf("the architect %+v did not get the owner's acceptance launch %+v, starts %+v", served, launch, started)
				}
				return
			}
			if len(started) != 0 {
				t.Fatalf("the acceptance task that names %q started %+v, want nothing started", tc.agent, started)
			}
			requireUnchargedRefusal(t, g.st, custodyTestIssue, "accept", attempt)
			requireOneRoleRefusal(t, notices, "acceptance", "Task accept, attempt "+attempt+", launch 1.", ownerlessAcceptanceReason(tc.who))
			if !strings.HasSuffix(notices[0].Failure.Detail, ownerlessAcceptanceRemedy) {
				t.Fatalf("the architect's reason %q does not end with %q", notices[0].Failure.Detail, ownerlessAcceptanceRemedy)
			}
			if c := m.View().Claim; c.Pending != nil && c.Pending.TaskLaunch != nil {
				t.Fatalf("the refused acceptance reached the architect: %+v", c.Pending.TaskLaunch)
			}
		})
	}
}

func TestATakeOfAnAcceptanceTaskThatNamesNoOwnerIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, agent, who string
	}{
		{name: "no agent", who: "a fresh agent, because it names no agent"},
		{name: "another agent", agent: "k", who: `the agent "k"`},
		{name: "the owner", agent: "owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBusRig(t)
			team, run := seedOutsideTaskQueueTeam(t, r)
			const (
				source     = "SOURCE-102"
				repository = "acme/original"
				key        = "default/accept"
				attempt    = "5f0c2f8e-3c1f-4d0e-9a57-2b7d9e4c8a12"
				head       = "ce9a2e97e6c4cbdb8c0713a21592f62000c42b42"
			)
			takePath := "/api/v2/issues/" + source + "/tasks/" + url.PathEscape(key) + "/take"
			var takes atomic.Int32
			requests := make(chan dispatch.TaskTake, 1)
			definition := dispatch.WorkflowTask{ID: "accept", Role: "acceptance", Type: "review", Agent: tc.agent, Needs: []string{}}
			queue, applied := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, false, func(w http.ResponseWriter, req *http.Request) bool {
				switch {
				case cutoverSnapshot(req, source):
					slot := dispatch.WorkflowTaskSlot{ID: "accept", Key: key, ReadinessRevision: 7, Ready: true}
					view := dispatch.WorkflowSnapshot{Issue: source, Project: "SOURCE", Open: true, Revision: 8, Repository: new(repository),
						Plan:   &dispatch.WorkflowPlan{ID: "default-plan", Source: "default", Tasks: []dispatch.WorkflowTask{definition}},
						People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "backlog"}}}
					if takes.Load() != 0 {
						slot.Attempt, slot.TeamRun, slot.Ready = attempt, run, false
						view.Attempts = []dispatch.WorkflowAttempt{{ID: attempt, Task: slot.ID, TaskKey: key,
							TeamIssue: team, TeamProject: r.cfg.Project, TeamRun: run, Current: true, Definition: definition}}
					}
					view.Tasks = []dispatch.WorkflowTaskSlot{slot}
					writeOutsideTaskTestJSON(t, w, view)
					return true
				case req.Method == http.MethodPost && req.URL.EscapedPath() == takePath:
					var input dispatch.TaskTake
					if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
						t.Errorf("decode Dispatch take: %v", err)
					}
					if takes.Add(1) > 1 {
						t.Error("the daemon submitted another take for the task")
					}
					requests <- input
					writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: key, Attempt: attempt, TeamRun: run})
					return true
				}
				return false
			})
			w := queue.work
			w.taskIssues = queue
			w.apps = bothApps("acme")
			w.repositories = newRepositories(r.cfg.Project, ghrepo.Renames{})
			w.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/repos/" + repository:
					writeOutsideTaskTestJSON(t, w, map[string]any{"full_name": repository, "default_branch": "main", "id": 81})
				case "/repos/" + repository + "/git/ref/heads/main":
					writeOutsideTaskTestJSON(t, w, map[string]any{"object": map[string]string{"sha": head}})
				case "/repos/" + repository + "/contents/.legion/roles":
					writeOutsideTaskTestJSON(t, w, []any{})
				default:
					t.Errorf("unexpected GitHub request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}})
			w.defaultBranches = newDefaultBranches(w.apps, w.repositories, w.githubAPI, time.Minute, time.Now)
			w.roleFiles = newRepositoryRoles(w.apps, w.repositories, w.githubAPI, w.defaultBranches, r.cfg.Project, nil, time.Now, quietLogger())
			sup, rt := newOutboxSupervisor(t, r.project, t.TempDir())
			onTheClaimsStore(sup, r.st, true)
			const session, secret = "ses_take_architect", "acceptance-take"
			token, err := claim.NewToken(r.project, team, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			hash := sha256.Sum256([]byte(secret))
			ctx := t.Context()
			if _, err := r.st.PutClaim(ctx, supervise.Claim{Token: token, Project: r.project, Tree: team, Issue: team,
				Role: claim.RoleArchitect, Generation: 1, State: supervise.StateReady, Session: session,
				CapabilityHash: hash[:], PluginContract: api.DaemonAPIVersion()}); err != nil {
				t.Fatal(err)
			}
			if _, unpin, found, err := sup.MachineOf(ctx, token); err != nil || !found {
				t.Fatalf("load the architect's machine: found=%t, %v", found, err)
			} else {
				defer unpin()
			}
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			s := supervision{cfg: r.cfg, log: quietLogger(), runtime: &takePreflightPod{Runtime: rt, team: team},
				plan: plan{tools: map[string]string{"git": executable, "jj": executable, "gh": executable}}}
			s.plan.repositoryRoles = w.roleFiles.definedRoles
			s.cfg.Runtime.Name = "tmux"
			handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: r.project, DispatchProject: r.cfg.Project,
				Grants: credential.New(nil), TakeTask: s.taskTaker(w), Log: quietLogger()}).Handler
			post := func(route string, body any) *httptest.ResponseRecorder {
				t.Helper()
				encoded, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, route, bytes.NewReader(encoded)))
				return answer
			}
			grantAnswer := post("/legion/v1/grants", api.GrantRequest{SessionID: session, Secret: secret, Tree: team, Issue: team})
			var grant api.GrantResponse
			if grantAnswer.Code != http.StatusOK || json.Unmarshal(grantAnswer.Body.Bytes(), &grant) != nil || grant.GrantID == "" {
				t.Fatalf("grant exchange = %d %s, want a session grant", grantAnswer.Code, grantAnswer.Body)
			}

			answer := post("/legion/v1/tasks/take", api.TaskTakeRequest{GrantID: grant.GrantID, Issue: source, Task: "accept"})
			if tc.agent == "owner" {
				var got api.TaskTakeResponse
				if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &got) != nil ||
					got != (api.TaskTakeResponse{Issue: source, Task: key, Attempt: attempt}) {
					t.Fatalf("take of the owner's acceptance = %d %s, want 200 with task %s and attempt %s", answer.Code, answer.Body, key, attempt)
				}
				request := testwait.ReceiveWithin(t, taskCutoverObservation, "source take", "the take at "+takePath, requests)
				if request.TeamIssue != team || request.TeamRun != run || request.Capability == nil ||
					request.Capability.Repository != repository || request.Capability.Role != "acceptance" {
					t.Fatalf("take write = %+v, want the acceptance of %s for team %s", request, repository, team)
				}
				testwait.ReceiveWithin(t, taskCutoverObservation, "source issue work", "the taken task is queued", applied)
				return
			}
			var failure api.Failure
			if answer.Code != http.StatusConflict || json.Unmarshal(answer.Body.Bytes(), &failure) != nil || failure.Code != "TASK_TAKE_REFUSED" ||
				!strings.Contains(failure.Error, ownerlessAcceptanceReason(tc.who)) || !strings.HasSuffix(failure.Error, ownerlessAcceptanceRemedy) {
				t.Fatalf("take of the acceptance that names %q = %d %s, want 409 TASK_TAKE_REFUSED ending with %q", tc.agent, answer.Code, answer.Body, ownerlessAcceptanceRemedy)
			}
			var reservations int
			if err := r.st.Pool().QueryRow(ctx, `select count(*) from task_take_requests where issue = $1 and task_key = $2`, source, key).Scan(&reservations); err != nil || reservations != 0 {
				t.Fatalf("the refused take reserved %d source takes, error %v", reservations, err)
			}
			if takes.Load() != 0 {
				t.Fatalf("the refused take wrote %d takes to Dispatch, want none", takes.Load())
			}
			select {
			case view := <-applied:
				t.Fatalf("a refused take reached the issue worker: %+v", view)
			default:
			}
		})
	}
}

type architectTakeRuntime struct {
	*fake.Runtime
	scopeStops atomic.Int32
}

func (r *architectTakeRuntime) StopTaskScope(context.Context, runtime.Locator, uint64) error {
	r.scopeStops.Add(1)
	return nil
}

type architectTakePod struct {
	*architectTakeRuntime
	placements atomic.Int32
}

func (p *architectTakePod) TaskPodPlacement(context.Context, string, claim.Agent, claim.Role) (string, runtime.PodLack, error) {
	p.placements.Add(1)
	return "", runtime.PodLack{Slot: true, Role: true}, nil
}

func TestAnOwnerTaskAnotherTeamTookGoesToThatTeamsLiveArchitect(t *testing.T) {
	t.Parallel()
	for _, pod := range []bool{true, false} {
		name := "tmux"
		if pod {
			name = "pod"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			s := newLateEchoScratch(t)
			takingIssue := s.issue
			planIssue := createBlockersIssue(t, s.board.base, "LEGION", "Plan held by another team", "", nil)
			putOutboxIssue(t, s.pool, s.records, record.Issue{
				Key: planIssue, Tree: planIssue, Project: "LEGION", Title: "Plan held by another team",
				Status: "in_progress", DispatchStatus: "in_progress", Phase: phase.Admitted, Generation: 1,
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
			})
			local := openOutboxStore(t, s.pool)
			takingRun, err := local.EnsureAdmittedTaskTeamRun(ctx, "LEGION", takingIssue)
			if err != nil || takingRun == "" {
				t.Fatalf("read the locally admitted taking team: %q, %v", takingRun, err)
			}
			planRun := uuid.NewString()
			const takingSession, planSession = "ses_taking_architect", "ses_plan_architect"
			const repository = "acme/widgets"

			rig := newIssueRig(t)
			wrapped := &architectTakeRuntime{Runtime: rig.rt}
			var placements *atomic.Int32
			rig.sup.deps.Runtime = wrapped
			if pod {
				podRuntime := &architectTakePod{architectTakeRuntime: wrapped}
				placements, rig.sup.deps.Runtime = &podRuntime.placements, podRuntime
			}
			rig.sup.store, rig.sup.deps.Store = local, local
			rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = local.HasTaskClaim, local.TaskProcessHeld
			takingToken := mustClaimToken(t, takingIssue, claim.RoleArchitect)
			architect, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: takingToken, Project: rig.project,
				Tree: takingIssue, Issue: takingIssue, Role: claim.RoleArchitect, State: supervise.StateQueued})
			if err != nil {
				t.Fatal(err)
			}
			rig.conns.Register(takingToken, fake.NewConn())
			if err := architect.Handle(ctx, supervise.RequestSpawn{Claim: takingToken}); err != nil {
				t.Fatal(err)
			}
			generation := architect.Claim().Generation
			for _, ev := range []supervise.Event{
				supervise.RequestRegister{Claim: takingToken, Generation: generation, Session: takingSession,
					SessionFile: "/sessions/architect.jsonl", PluginContract: api.DaemonAPIVersion()},
				supervise.RequestReady{Claim: takingToken, Generation: generation, Session: takingSession},
			} {
				if err := architect.Handle(ctx, ev); err != nil {
					t.Fatalf("handle %T for the taking architect: %v", ev, err)
				}
			}
			live := architect.View().Claim
			if live.State != supervise.StateReady || live.Session != takingSession || live.Locator == nil {
				t.Fatalf("the taking architect is not live in %s: %+v", takingSession, live)
			}
			stateDir := t.TempDir()
			composer, err := prompts.New(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			rig.sup.deps.Specs = specs{stateDir: stateDir, project: rig.project, runtimeName: "tmux", prompts: composer, models: []string{customRoleListed},
				repository: func(context.Context, string) (launchRepository, error) {
					return launchRepository{Repo: ghrepo.MustParse(repository), DefaultBranch: "main"}, nil
				}}
			github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				switch req.URL.Path {
				case "/repos/" + repository:
					writeOutsideTaskTestJSON(t, w, map[string]any{"full_name": repository, "default_branch": "main", "id": 81})
				case "/repos/" + repository + "/git/ref/heads/main":
					writeOutsideTaskTestJSON(t, w, map[string]any{"object": map[string]string{"sha": strings.Repeat("a", 40)}})
				case "/repos/" + repository + "/contents/.legion/roles":
					writeOutsideTaskTestJSON(t, w, []any{})
				default:
					t.Errorf("unexpected GitHub request: %s %s", req.Method, req.URL)
					http.NotFound(w, req)
				}
			}})
			w := &workflowRuntime{
				bootStore: local, pool: s.pool, records: s.records, dispatch: s.client, dispatchProject: "LEGION", projectID: "legion",
				outbox: &outbox{supervisor: rig.sup}, limits: rig.sup.deps.Limits, log: quietLogger(),
			}
			w.apps = bothApps("acme")
			w.repositories = newRepositories(w.dispatchProject, ghrepo.Renames{})
			w.defaultBranches = newDefaultBranches(w.apps, w.repositories, github, time.Minute, time.Now)
			w.roleFiles = newRepositoryRoles(w.apps, w.repositories, github, w.defaultBranches, w.dispatchProject, nil, time.Now, quietLogger())

			var planAttempt string
			for _, team := range []struct{ issue, run, session string }{
				{planIssue, planRun, planSession}, {takingIssue, takingRun, takingSession},
			} {
				setDispatchStatus(t, s.board.base, team.issue, "in_progress")
				if err := s.client.PutRoleHolders(ctx, team.issue, []dispatch.RoleHolder{{Role: "architect", Session: team.session}}); err != nil {
					t.Fatalf("register the architect of %s in Dispatch: %v", team.issue, err)
				}
				snapshot := readTypedPlan(t, s.client, team.issue)
				if snapshot.PlanTask == nil || !snapshot.PlanTask.Ready {
					t.Fatalf("the plan task of %s is not ready: %+v", team.issue, snapshot.PlanTask)
				}
				grant, err := s.client.TakeTask(ctx, team.issue, "@plan", dispatch.TaskTake{
					TeamRun: team.run, RequestID: uuid.NewString(), ReadinessRevision: snapshot.PlanTask.ReadinessRevision,
				})
				if err != nil {
					t.Fatalf("take the team's plan in Dispatch: %v", err)
				}
				if team.issue == planIssue {
					planAttempt = grant.Attempt
				}
			}
			if _, err := s.client.PutTaskPlan(ctx, planIssue, workflow.PlanID(planIssue, 1), dispatch.TaskPlanWrite{
				Generation: 1, Source: "default", Group: "owner", PlanAttempt: planAttempt, ArchitectSession: planSession,
				Tasks: []dispatch.WorkflowTask{{ID: "accept", Role: "acceptance", Agent: "owner"}, {ID: "build", Role: "implementer"}},
			}); err != nil {
				t.Fatalf("the plan holder could not select the plan in Dispatch: %v", err)
			}
			queue, err := newTaskIssueQueue(w, s.client, nil)
			if err != nil {
				t.Fatal(err)
			}
			take := func(key string) (dispatch.WorkflowSnapshot, dispatch.WorkflowTaskSlot, dispatch.WorkflowAttempt) {
				t.Helper()
				source := readTypedPlan(t, s.client, planIssue)
				if slot, _, found := outsideTaskSlot(source, key); !found || !slot.Ready {
					t.Fatalf("Dispatch has no ready task %s in the selected plan: %+v", key, source.Tasks)
				}
				grant, err := queue.takeOutsideTask(ctx, takingIssue, takingRun, takingSession, source, key,
					func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error { return nil }, func() error { return nil })
				if err != nil {
					t.Fatalf("the taking team could not take %s: %v", key, err)
				}
				source = readTypedPlan(t, s.client, planIssue)
				slot, _, found := outsideTaskSlot(source, key)
				attempt, held := taskAttemptOf(source, grant.Attempt)
				if !found || !held || !slot.LaunchReady || attempt.TeamIssue != takingIssue || attempt.TeamRun != takingRun {
					t.Fatalf("Dispatch did not give %s to the taking team: slot %+v, attempt %+v", key, slot, attempt)
				}
				return source, slot, attempt
			}

			before := len(rig.rt.Calls())
			source, slot, attempt := take("default/accept")
			if err := w.runSelectedTask(ctx, s.client, source, slot, attempt); err != nil {
				t.Fatalf("launch the owner's task that the team took: %v", err)
			}
			for _, call := range rig.rt.Calls()[before:] {
				if call.Method == "Spawn" || call.Method == "Resume" || call.Method == "Stop" {
					t.Fatalf("the owner's task made the runtime %s %s as %s, want it given to the live architect", call.Method, call.Spec.Claim, call.Spec.Role)
				}
			}
			launch, found, err := local.LatestTaskLaunch(ctx, planIssue, "default/accept", attempt.ID)
			if err != nil || !found || launch.Claim != takingToken || launch.Session != takingSession || launch.ProcessLocator == nil {
				t.Fatalf("the owner's launch is %+v (found %t, %v), want it in %s of the taking architect %s", launch, found, err, takingSession, takingToken)
			}
			served := architect.View().Claim
			if served.Pending == nil || served.Pending.TaskLaunch == nil || *served.Pending.TaskLaunch != launch.TaskLaunch ||
				served.Generation != live.Generation || served.Session != takingSession {
				t.Fatalf("the taking architect is %+v with pending %+v, want launch %+v given to its live session", served, served.Pending, launch.TaskLaunch)
			}
			if placements != nil && placements.Load() != 0 {
				t.Fatalf("the owner's task asked for %d worker pod places, want none", placements.Load())
			}
			confirmed, held := taskAttemptOf(readTypedPlan(t, s.client, planIssue), attempt.ID)
			if !held || len(confirmed.Launches) != 1 || confirmed.Launches[0].Number != 1 || confirmed.Launches[0].Session != takingSession {
				t.Fatalf("Dispatch holds launches %+v of the owner's task, want launch 1 in %s", confirmed.Launches, takingSession)
			}
			receipt, err := s.client.SubmitRunReport(ctx, planIssue, attempt.ID, report.Submission{Launch: launch.Launch, BindingID: launch.BindingID,
				Session: takingSession, Facts: report.Facts{Summary: "The change does what the plan says.", Verdict: "pass", Commit: strings.Repeat("a", 40), Body: "{}"}})
			if err != nil || !receipt.ForLaunch(planIssue, attempt.ID, launch.Launch, takingSession) {
				t.Fatalf("Dispatch answered the taking architect's report with %+v, %v; want the report of launch 1", receipt, err)
			}

			if err := w.endReleasedTaskLaunch(ctx, launch); err != nil {
				t.Fatalf("end the scope of the owner's task: %v", err)
			}
			ended, err := local.ReadTaskLaunch(ctx, launch.TaskLaunch, launch.TeamRun)
			if err != nil || ended.ScopeEnd == nil {
				t.Fatalf("the ended owner's launch is %+v (%v), want its scope end recorded", ended, err)
			}
			if wrapped.scopeStops.Load() != 0 || len(rig.rt.CallsOf("Stop")) != 0 {
				t.Fatalf("the end of the owner's task made %d scope stops and stopped %+v, want the architect left running",
					wrapped.scopeStops.Load(), rig.rt.CallsOf("Stop"))
			}
			if after := architect.View().Claim; after.State == supervise.StateExhausted || after.State == supervise.StateFailed ||
				after.Generation != live.Generation || after.Session != takingSession {
				t.Fatalf("the end of the owner's task changed the taking architect to %+v", after)
			}
			if pod {
				return
			}

			before = len(rig.rt.Calls())
			source, slot, attempt = take("default/build")
			if err := w.runSelectedTask(ctx, s.client, source, slot, attempt); err != nil {
				t.Fatalf("launch the implementer's task that the team took: %v", err)
			}
			built, found, err := local.LatestTaskLaunch(ctx, planIssue, "default/build", attempt.ID)
			agent, _ := built.Claim.Slot()
			if err != nil || !found || built.Claim == takingToken || !strings.HasPrefix(string(agent), "task-") {
				t.Fatalf("the implementer's launch is %+v (found %t, %v), want a task worker of its own", built, found, err)
			}
			var spawned []fake.Call
			for _, call := range rig.rt.Calls()[before:] {
				if call.Method == "Spawn" {
					spawned = append(spawned, call)
				}
			}
			if len(spawned) != 1 || spawned[0].Spec.Claim != built.Claim || spawned[0].Spec.Role != claim.RoleImplementer {
				t.Fatalf("the implementer's task started %+v, want one implementer process on %s", spawned, built.Claim)
			}
		})
	}
}
