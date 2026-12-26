package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTakeTaskProvesSourceAccessBeforeThePersistedTake(t *testing.T) {
	t.Parallel()
	checkTakeTaskPlacement(t, "tmux", "", false, false)
}

func TestTakeTaskChecksTheExecutingTeamsPlacement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		deployment, workspace string
		teamSlotBusy          bool
		failProvisioning      bool
	}{
		{deployment: "tmux", workspace: "pod"},
		{deployment: "tmux", workspace: "worktree"},
		{deployment: "kubernetes", workspace: "pod"},
		{deployment: "kubernetes", workspace: "pod", teamSlotBusy: true},
		{deployment: "kubernetes", workspace: "pod", failProvisioning: true},
	} {
		name := tc.deployment + "/" + tc.workspace
		if tc.teamSlotBusy {
			name += "/busy-team-slot"
		}
		if tc.failProvisioning {
			name += "/provisioning-failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkTakeTaskPlacement(t, tc.deployment, tc.workspace, tc.teamSlotBusy, tc.failProvisioning)
		})
	}
}

func checkTakeTaskPlacement(t *testing.T, deployment, workspace string, teamSlotBusy, failProvisioning bool) {
	t.Helper()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	const (
		source     = "SOURCE-102"
		repository = "acme/original"
		key        = "original-block"
		attempt    = "24ba7cc0-9418-4c22-9ce0-52148a4bd885"
	)
	var takes, recoveries, sourceStatus, githubStatus, githubReads atomic.Int32
	var modelUnavailable, roleUnavailable atomic.Bool
	requests := make(chan dispatch.TaskTake, 2)
	queue, applied := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, false, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case cutoverSnapshot(req, source):
			if status := sourceStatus.Load(); status != 0 {
				w.WriteHeader(int(status))
				return true
			}
			definition := dispatch.WorkflowTask{ID: "build", BlockID: key, Role: "implementer", Needs: []string{}}
			if workspace == "" {
				definition.Agent = "borrowed-runner"
			} else {
				definition.Workspace = &workspace
			}
			if roleUnavailable.Load() {
				definition.Role = "missing/source-role"
			}
			if modelUnavailable.Load() {
				definition.Model = "unavailable-model"
			}
			slot := dispatch.WorkflowTaskSlot{ID: "build", Key: key, ReadinessRevision: 7, Ready: true}
			view := dispatch.WorkflowSnapshot{Issue: source, Project: "SOURCE", Open: true, Revision: 8,
				Repository: new(repository), Plan: &dispatch.WorkflowPlan{ID: "original-plan", Tasks: []dispatch.WorkflowTask{definition}},
				People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "backlog"}}}
			if takes.Load() != 0 {
				slot.Attempt, slot.TeamRun, slot.Ready = attempt, run, false
				slot.LaunchReady = true
				view.Attempts = []dispatch.WorkflowAttempt{{ID: attempt, Task: slot.ID, TaskKey: key,
					TeamIssue: team, TeamProject: r.cfg.Project, TeamRun: run, Current: true, Definition: definition}}
			}
			view.Tasks = []dispatch.WorkflowTaskSlot{slot, {ID: "unrelated", Key: "untaken", Ready: true}}
			writeOutsideTaskTestJSON(t, w, view)
			return true
		case req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+source+"/tasks/"+key+"/take":
			var input dispatch.TaskTake
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
				t.Errorf("decode Dispatch take: %v", err)
			}
			if input.HeldAttempt != "" {
				if input.HeldAttempt != attempt || input.TeamIssue != team || input.TeamRun != run || input.ArchitectSession != "ses_take_architect" || input.RequestID == "" || takes.Load() != 1 {
					t.Errorf("the held receipt observation changed custody or retried a write: %+v", input)
					w.WriteHeader(http.StatusConflict)
					return true
				}
				recoveries.Add(1)
				writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: key, Attempt: attempt, TeamRun: run})
				return true
			}
			if takes.Add(1) > 1 {
				t.Error("the daemon submitted another take for the already held task")
			}
			requests <- input
			writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: key, Attempt: attempt, TeamRun: run})
			return true
		case req.Method == http.MethodPut && req.URL.Path == "/api/v2/issues/"+source+"/runs/"+attempt+"/launches/1":
			writeOutsideTaskTestJSON(t, w, report.Confirmation{Placement: &report.Placement{
				Workspace: workspace, PlaceKey: source + "/" + key, Repository: repository, Revision: placedRevision,
			}})
			return true
		}
		return false
	})
	w := queue.work
	w.life = t.Context()
	w.taskIssues = queue
	w.apps = bothApps("acme")
	w.repositories = newRepositories(r.cfg.Project, ghrepo.Renames{})
	w.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/repos/"+repository || req.Header.Get("Authorization") != "Bearer ghs_implement_acme" {
			t.Errorf("unexpected repository credential or target for %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		githubReads.Add(1)
		if status := githubStatus.Load(); status != 0 {
			w.WriteHeader(int(status))
			return
		}
		writeOutsideTaskTestJSON(t, w, map[string]string{"full_name": repository, "default_branch": "main"})
	}})
	sup, rt := newOutboxSupervisor(t, r.project, t.TempDir())
	onTheClaimsStore(sup, r.st, true)
	const session, secret = "ses_take_architect", "outside-task-tests"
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
	pod := &takePreflightPod{Runtime: rt, team: team, outsideWorkerMissing: teamSlotBusy}
	var preflight runtime.Runtime = rt
	if workspace == "" || deployment == "kubernetes" {
		preflight = pod
	}
	s := supervision{cfg: r.cfg, log: quietLogger(), runtime: preflight, plan: plan{tools: map[string]string{"git": executable, "jj": executable, "gh": executable}}}
	s.cfg.Runtime.Name = deployment
	if deployment == "kubernetes" {
		s.cfg.Runtime.Kubernetes = &config.Kubernetes{}
		rt.InPod = true
	}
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
	if workspace != "" {
		answer := post("/legion/v1/tasks/take", api.TaskTakeRequest{GrantID: grant.GrantID, Issue: source, Task: "build"})
		var saved int
		if err := r.st.Pool().QueryRow(ctx, `select count(*) from task_take_requests where issue = $1`, source).Scan(&saved); err != nil {
			t.Fatal(err)
		}
		refuse := workspace == "pod" && deployment == "tmux"
		if refuse && answer.Code == http.StatusConflict {
			if !strings.Contains(answer.Body.String(), "task build asks for a pod") {
				t.Fatalf("refusal = %s, want the task and the unsupported placement", answer.Body)
			}
			if saved != 0 || takes.Load() != 0 || githubReads.Load() != 0 {
				t.Fatalf("refused task: %d local takes, %d upstream takes, %d GitHub reads", saved, takes.Load(), githubReads.Load())
			}
			return
		}
		if answer.Code != http.StatusOK || saved != 1 || takes.Load() != 1 {
			t.Fatalf("take = %d %s, local takes %d, upstream takes %d", answer.Code, answer.Body, saved, takes.Load())
		}
		view := testwait.ReceiveWithin(t, taskCutoverObservation, "source issue work", "the granted task is queued", applied)
		composer, err := prompts.New(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		branches := newNamedGitHub(t, map[string]string{repository: repository + "@main"})
		w.defaultBranches = newDefaultBranches(roleTokens{}, nil, branches.url, defaultBranchTTL, time.Now)
		sup.deps.TaskClaim = r.st.HasTaskClaim
		sup.deps.Specs = specs{stateDir: t.TempDir(), project: r.project, prompts: composer, appOwners: noAppOwners, runtimeName: deployment}
		w.outbox = &outbox{supervisor: sup}
		var observed, issueDir string
		var teamWorker claim.Token
		if deployment == "tmux" {
			var actual *tmux.Runtime
			actual, observed, issueDir = tmuxForTakenPlacement(t, r.project, team, ghrepo.MustParse(repository), sup.deps.Conns)
			sup.deps.Runtime = actual
		} else if deployment == "kubernetes" {
			sup.deps.Runtime = pod
			teamWorker, err = claim.NewToken(r.project, team, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
		}
		if teamSlotBusy {
			pod.outsideWorkerMissing = false
			loc := runtime.Locator{
				Runtime: runtime.RuntimeSandbox, Claim: teamWorker, Incarnation: runtime.SandboxIncarnation("team-pod", 1),
				Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "team-sandbox", PodUID: "team-pod", Container: runtime.IssuePodContainer, Generation: 1},
			}
			if _, err := r.st.PutClaim(ctx, supervise.Claim{Token: teamWorker, Project: r.project, Tree: team, Issue: team,
				Role: claim.RoleImplementer, Generation: 1, State: supervise.StateReady, Session: "ses_team_implementer", Locator: &loc}); err != nil {
				t.Fatal(err)
			}
		}
		if failProvisioning {
			pod.provisionErr = errors.New("test pod provisioning failed")
		}
		launchErr := w.runSelectedTask(ctx, queue.client, view, view.Tasks[0], view.Attempts[0])
		if failProvisioning {
			if !errors.Is(launchErr, pod.provisionErr) {
				t.Fatalf("launch returned %v, want %v", launchErr, pod.provisionErr)
			}
			saved, found, err := r.st.LatestTaskLaunch(ctx, source, key, attempt)
			if err != nil || !found || saved.ProcessGeneration != 0 || saved.ProcessLocator != nil {
				t.Fatalf("saved outside launch = %+v, found %t, error %v; provisioning must not bind a process", saved, found, err)
			}
			return
		}
		if launchErr != nil {
			t.Fatal(launchErr)
		}
		if deployment == "kubernetes" {
			starts := rt.CallsOf("Spawn")
			if len(starts) != 1 || starts[0].Spec.Place.Kind != runtime.PlacePod || starts[0].Spec.TaskPodUID != "" ||
				!starts[0].Spec.TaskScope || starts[0].Spec.PrepareTaskPodStart == nil || starts[0].Spec.Claim == teamWorker {
				t.Fatalf("starts = %+v, want one scoped launch in its own pod without the team's pod UID or claim", starts)
			}
			saved, found, err := r.st.LatestTaskLaunch(ctx, source, key, attempt)
			if err != nil || !found || saved.Claim != starts[0].Spec.Claim || saved.ProcessGeneration != starts[0].Spec.Generation ||
				saved.ProcessLocator == nil || saved.ProcessLocator.Sandbox == nil || saved.ProcessLocator.Sandbox.PodUID != "task-pod" {
				t.Fatalf("saved outside launch = %+v, found %t, error %v; want the launched claim and its own pod's locator", saved, found, err)
			}
			return
		}
		cwd := testwait.Until(t, "the taken task's pane directory", func() (string, bool) {
			got, err := os.ReadFile(observed)
			return strings.TrimSpace(string(got)), err == nil && len(got) > 0
		})
		if refuse {
			t.Fatalf("tmux accepted the other project's pod task and started a pane in %s (issue copy: %s); want refusal before custody", cwd, issueDir)
		}
		if cwd != issueDir+".task" {
			t.Fatalf("the accepted worktree task started in %s, want %s.task", cwd, issueDir)
		}
		return
	}
	call := func(want int) *httptest.ResponseRecorder {
		t.Helper()
		answer := post("/legion/v1/tasks/take", api.TaskTakeRequest{GrantID: grant.GrantID, Issue: source, Task: "build"})
		if answer.Code != want {
			t.Fatalf("take = %d %s, want %d", answer.Code, answer.Body, want)
		}
		return answer
	}
	roleUnavailable.Store(true)
	call(http.StatusConflict)
	roleUnavailable.Store(false)
	modelUnavailable.Store(true)
	call(http.StatusConflict)
	modelUnavailable.Store(false)
	delete(s.plan.tools, "git")
	call(http.StatusConflict)
	s.plan.tools["git"] = executable
	pod.outsideWorkerMissing = true
	call(http.StatusConflict)
	pod.outsideWorkerMissing = false
	var reservations int
	if err := r.st.Pool().QueryRow(ctx, `select count(*) from task_take_requests where issue = $1 and task_key = $2`, source, key).Scan(&reservations); err != nil || reservations != 0 {
		t.Fatalf("refused work reserved %d source takes, error %v", reservations, err)
	}
	if githubReads.Load() != 0 {
		t.Fatal("a task with an unavailable role, model, tool or worker slot reached the repository credential read")
	}
	sourceStatus.Store(http.StatusServiceUnavailable)
	call(http.StatusServiceUnavailable)
	sourceStatus.Store(0)
	githubStatus.Store(http.StatusForbidden)
	call(http.StatusConflict)
	githubStatus.Store(http.StatusServiceUnavailable)
	call(http.StatusServiceUnavailable)
	if githubReads.Load() != 2 || takes.Load() != 0 || slices.ContainsFunc(rt.Calls(), func(call fake.Call) bool {
		return call.Method == "Spawn" || call.Method == "Resume"
	}) {
		t.Fatalf("negative controls: GitHub reads=%d, Dispatch take writes=%d, process calls=%v", githubReads.Load(), takes.Load(), rt.Calls())
	}
	select {
	case view := <-applied:
		t.Fatalf("a refused take reached the issue worker: %+v", view)
	default:
	}
	githubStatus.Store(0)
	for range 2 {
		answer := call(http.StatusOK)
		var got api.TaskTakeResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &got); err != nil || got != (api.TaskTakeResponse{Issue: source, Task: key, Attempt: attempt}) {
			t.Fatalf("take receipt = %s, %v", answer.Body, err)
		}
	}
	request := testwait.ReceiveWithin(t, taskCutoverObservation, "source take", "the one upstream grant", requests)
	if request.TeamIssue != team || request.TeamRun != run || request.RequestID == "" || request.ReadinessRevision != 7 ||
		request.Capability == nil || request.Capability.Repository != repository || request.Capability.Role != "implementer" || takes.Load() != 1 || recoveries.Load() != 1 {
		t.Fatalf("take write = %+v, total writes = %d, held receipt reads = %d", request, takes.Load(), recoveries.Load())
	}
	view := testwait.ReceiveWithin(t, taskCutoverObservation, "source issue work", "the granted original task is queued", applied)
	if view.Issue != source || view.People == nil || view.People.Status.Value != "backlog" || len(view.Tasks) != 1 || view.Tasks[0].Key != key ||
		len(view.Attempts) != 1 || view.Attempts[0].ID != attempt {
		t.Fatalf("the scheduler did not get exactly the granted source task: %+v", view)
	}
	var saved int
	if err := r.st.Pool().QueryRow(ctx, `select count(*) from task_take_requests where issue = $1 and task_key = $2 and attempt::text = $3`, source, key, attempt).Scan(&saved); err != nil || saved != 1 {
		t.Fatalf("saved source takes = %d, %v", saved, err)
	}
	assertOutsideTaskQueueAdmission(t, r, team)
}

type takePreflightPod struct {
	*fake.Runtime
	team                 string
	outsideWorkerMissing bool
	provisionErr         error
}

func (p *takePreflightPod) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if p.provisionErr != nil {
		return runtime.Locator{}, p.provisionErr
	}
	loc := runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: spec.Claim, Incarnation: runtime.SandboxIncarnation("task-pod", spec.Generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "task-sandbox", PodUID: "task-pod", Container: runtime.IssuePodContainer, Generation: spec.Generation},
	}
	if spec.PrepareTaskPodStart != nil {
		if err := spec.PrepareTaskPodStart(ctx, loc); err != nil {
			return runtime.Locator{}, err
		}
	}
	p.Runtime.ScriptSpawn(fake.SpawnResult{Locator: loc})
	return p.Runtime.Spawn(ctx, spec)
}

func (p *takePreflightPod) TaskPodPlacement(_ context.Context, issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack, error) {
	_, lack := p.PodLacks(issue, slot, role)
	return "team-pod", lack, nil
}

func (p *takePreflightPod) PodLacks(issue string, slot claim.Agent, role claim.Role) (string, runtime.PodLack) {
	// The team's role slot is unavailable even though the source's named agent is available.
	if p.outsideWorkerMissing && issue == p.team && slot == claim.Agent(claim.RoleImplementer) && role == claim.RoleImplementer {
		return "team-pod", runtime.PodLack{Slot: true}
	}
	return "", runtime.PodLack{}
}

func tmuxForTakenPlacement(t *testing.T, project, issue string, repo ghrepo.Repository, conns runtime.Conns) (*tmux.Runtime, string, string) {
	t.Helper()
	socket := "legion-" + project
	root := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), socket))
	state := t.TempDir()
	env := tmuxBootEnviron(state, "HOME="+t.TempDir(), "TMUX_TMPDIR="+root)
	path, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd := exec.Command(path, "-L", socket, "kill-server")
		cmd.Env = env
		_, _ = cmd.CombinedOutput()
	})
	observed := filepath.Join(root, "worker-dir")
	shim := filepath.Join(root, "legion")
	if err := execfile.Write(shim, []byte("#!/bin/sh\n"+
		"while [ \"$#\" -gt 1 ] && [ \"$1\" != --dir ]; do shift; done\n"+
		"[ \"$1\" = --dir ] && cd \"$2\" || exit 1\n"+
		"pwd -P > "+shellprefix.Literal(observed)+"\n"+
		"exec /bin/sleep 60\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	issueDir, err := tmux.WorkspaceDir(state, repo, issue)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(issueDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rt, err := tmux.New(tmux.Options{
		Project: project, StateDir: state, StreamAddress: "tcp://127.0.0.1:1",
		DaemonURL: "http://127.0.0.1:1", EnvoyURL: "http://127.0.0.1:1",
		Launchers: map[runtime.Backend]tmux.Launcher{runtime.BackendOmp: tmux.NewOmpLauncher(nil, shim)},
		StopGrace: time.Second, ProbeInterval: time.Second, Conns: conns, TmuxPath: path, Environ: env, Log: quietLogger(),
		Executable: func() (string, error) { return shim, nil },
		ProvisionTask: func(_ context.Context, dir string, _ runtime.Place) (string, error) {
			return dir + ".task", os.MkdirAll(dir+".task", 0o700)
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return rt, observed, resolved(t, issueDir)
}
