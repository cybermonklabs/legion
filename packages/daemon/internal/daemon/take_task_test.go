package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/credential"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTakeTaskProvesSourceAccessBeforeThePersistedTake(t *testing.T) {
	t.Parallel()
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
			definition := dispatch.WorkflowTask{ID: "build", BlockID: key, Role: "implementer", Agent: "borrowed-runner", Needs: []string{}}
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
	pod := &takePreflightPod{Runtime: rt, team: team}
	s := supervision{cfg: r.cfg, log: quietLogger(), runtime: pod, plan: plan{tools: map[string]string{"git": executable, "jj": executable, "gh": executable}}}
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
