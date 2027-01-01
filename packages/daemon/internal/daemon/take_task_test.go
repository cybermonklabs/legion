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
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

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
		head       = "ce9a2e97e6c4cbdb8c0713a21592f62000c42b42"
		customRole = "source-builder"
	)
	var takes, recoveries, sourceStatus, githubStatus, githubReads atomic.Int32
	var wrongRepository atomic.Bool
	var wrongRepositoryID atomic.Bool
	var modelUnavailable, roleUnavailable, rolePublished atomic.Bool
	var rateLimitRemaining atomic.Pointer[string]
	var roleListingStatus, roleFileStatus, roleListings, roleFiles, headStatus atomic.Int32
	var roleOverride atomic.Pointer[dispatch.WorkflowTask]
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
			if role := roleOverride.Load(); role != nil {
				definition.Role, definition.Type, definition.RolePrompt = role.Role, role.Type, role.RolePrompt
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
		if req.Method != http.MethodGet || req.Header.Get("Authorization") != "Bearer ghs_implement_acme" {
			t.Errorf("unexpected repository credential or target for %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch req.URL.Path {
		case "/repos/" + repository + "/git/ref/heads/main":
			if status := headStatus.Load(); status != 0 {
				http.Error(w, `{"message":"Resource not accessible by integration"}`, int(status))
				return
			}
			writeOutsideTaskTestJSON(t, w, map[string]any{"object": map[string]string{"sha": head}})
			return
		case "/repos/" + repository + "/contents/.legion/roles":
			roleListings.Add(1)
			if req.URL.Query().Get("ref") != head {
				t.Errorf("role listing has ref %q, want %s", req.URL.Query().Get("ref"), head)
			}
			if status := roleListingStatus.Load(); status != 0 {
				http.Error(w, `{"message":"Role listing temporarily unavailable"}`, int(status))
			} else if rolePublished.Load() {
				writeOutsideTaskTestJSON(t, w, []map[string]any{{"name": customRole + ".md", "type": "file", "size": 56}})
			} else {
				writeOutsideTaskTestJSON(t, w, []any{})
			}
			return
		case "/repos/" + repository + "/contents/.legion/roles/" + customRole + ".md":
			roleFiles.Add(1)
			if req.URL.Query().Get("ref") != head {
				t.Errorf("role file has ref %q, want %s", req.URL.Query().Get("ref"), head)
			}
			if status := roleFileStatus.Load(); status != 0 {
				http.Error(w, `{"message":"Role contents temporarily unavailable"}`, int(status))
			} else {
				_, _ = w.Write([]byte("---\ntype: implementation\n---\nBuild the original task.\n"))
			}
			return
		case "/repos/" + repository:
		default:
			t.Errorf("unexpected repository target %s", req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		githubReads.Add(1)
		if status := githubStatus.Load(); status != 0 {
			if remaining := rateLimitRemaining.Load(); remaining != nil {
				w.Header().Set("X-RateLimit-Remaining", *remaining)
				if *remaining != "0" {
					http.Error(w, `{"message":"API rate limit exceeded for installation ID 7."}`, int(status))
					return
				}
			}
			w.WriteHeader(int(status))
			return
		}
		if wrongRepository.Load() {
			writeOutsideTaskTestJSON(t, w, map[string]string{"full_name": "acme/other", "default_branch": "unexpected-branch"})
			return
		}
		id := 81
		if wrongRepositoryID.Load() {
			id = 181
		}
		writeOutsideTaskTestJSON(t, w, map[string]any{"full_name": repository, "default_branch": "main", "id": id})
	}})
	w.defaultBranches = newDefaultBranches(w.apps, w.repositories, w.githubAPI, time.Minute, time.Now)
	w.roleFiles = newRepositoryRoles(w.apps, w.repositories, w.githubAPI, w.defaultBranches, r.cfg.Project, nil, time.Now, quietLogger())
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
	call := func(want int) *httptest.ResponseRecorder {
		t.Helper()
		answer := post("/legion/v1/tasks/take", api.TaskTakeRequest{GrantID: grant.GrantID, Issue: source, Task: "build"})
		if answer.Code != want {
			t.Fatalf("take = %d %s, want %d", answer.Code, answer.Body, want)
		}
		return answer
	}
	requireFailure := func(name string, status int, code string, wantRepositoryReads int32) {
		t.Helper()
		previousRepositoryReads := githubReads.Load()
		answer := post("/legion/v1/tasks/take", api.TaskTakeRequest{GrantID: grant.GrantID, Issue: source, Task: "build"})
		if got := githubReads.Load() - previousRepositoryReads; got != wantRepositoryReads {
			t.Errorf("%s: %d default branch reads, want %d", name, got, wantRepositoryReads)
		}
		var failure api.Failure
		if answer.Code != status || json.Unmarshal(answer.Body.Bytes(), &failure) != nil || failure.Code != code {
			t.Errorf("%s: Take answered HTTP %d %s, want HTTP %d %s", name, answer.Code, answer.Body, status, code)
		}
	}
	roleUnavailable.Store(true)
	requireFailure("unavailable role", http.StatusConflict, "TASK_TAKE_REFUSED", 0)
	roleUnavailable.Store(false)
	modelUnavailable.Store(true)
	requireFailure("unavailable model", http.StatusConflict, "TASK_TAKE_REFUSED", 0)
	modelUnavailable.Store(false)
	delete(s.plan.tools, "git")
	requireFailure("unavailable tool", http.StatusConflict, "TASK_TAKE_REFUSED", 0)
	s.plan.tools["git"] = executable
	pod.outsideWorkerMissing = true
	requireFailure("unavailable worker slot", http.StatusConflict, "TASK_TAKE_REFUSED", 0)
	pod.outsideWorkerMissing = false
	if githubReads.Load() != 0 {
		t.Fatal("a task with an unavailable role, model, tool or worker slot reached the repository credential read")
	}
	sourceStatus.Store(http.StatusServiceUnavailable)
	requireFailure("unavailable source workflow", http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE", 0)
	sourceStatus.Store(0)
	for _, role := range []struct {
		name       string
		definition *dispatch.WorkflowTask
	}{
		{name: "implementer"},
		{name: "defined custom role", definition: &dispatch.WorkflowTask{
			Role: "source-builder", Type: "implementation", RolePrompt: new("Build the original task."),
		}},
	} {
		roleOverride.Store(role.definition)
		for _, check := range []struct {
			name      string
			github    int
			remaining *string
			status    int
			code      string
		}{
			{"denied repository", http.StatusForbidden, nil, http.StatusConflict, "TASK_TAKE_REFUSED"},
			{"hidden repository", http.StatusNotFound, nil, http.StatusConflict, "TASK_TAKE_REFUSED"},
			{"temporary outage", http.StatusServiceUnavailable, nil, http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE"},
			{"header reports rate limit", http.StatusForbidden, new("0"), http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE"},
			{"body reports rate limit with positive budget header", http.StatusForbidden, new("14671"), http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE"},
		} {
			githubStatus.Store(int32(check.github))
			rateLimitRemaining.Store(check.remaining)
			requireFailure(role.name+" with "+check.name, check.status, check.code, 1)
		}
	}
	githubStatus.Store(0)
	rateLimitRemaining.Store(nil)
	roleOverride.Store(&dispatch.WorkflowTask{Role: customRole})
	requireFailure("undefined custom role on a readable repository", http.StatusConflict, "TASK_TAKE_REFUSED", 1)
	wrongRepository.Store(true)
	requireFailure("a repository read answers for another target", http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE", 1)
	wrongRepository.Store(false)
	repo, err := ghrepo.Parse("the source fixture", repository)
	if err != nil {
		t.Fatal(err)
	}
	if cached, err := w.defaultBranches.Named(ctx, repo); err != nil || cached.DefaultBranch != "main" {
		t.Fatalf("the wrong source answer must not supply the cached branch: %+v (%v)", cached, err)
	}
	if roles, err := w.roleFiles.definedRoles(ctx, repo, "main"); err != nil || len(roles) != 0 {
		t.Fatalf("prime the ordinary launch role listing before the outage: %v (%v)", roles, err)
	}
	rolePublished.Store(true)
	roleListingStatus.Store(http.StatusServiceUnavailable)
	requireFailure("role added after the cached listing, then GitHub becomes unavailable", http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE", 1)
	roleListingStatus.Store(http.StatusNotFound)
	requireFailure("uncertain role listing 404", http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE", 1)
	roleListingStatus.Store(0)
	roleFileStatus.Store(http.StatusNotFound)
	requireFailure("uncertain role file 404", http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE", 1)
	roleFileStatus.Store(0)
	headStatus.Store(http.StatusForbidden)
	requireFailure("denied default branch head", http.StatusConflict, "TASK_TAKE_REFUSED", 1)
	headStatus.Store(0)
	if roleListings.Load() != 5 || roleFiles.Load() != 1 {
		t.Errorf("refusal fixture: %d role listings and %d role files, want five listings and one file", roleListings.Load(), roleFiles.Load())
	}
	var reservations int
	if err := r.st.Pool().QueryRow(ctx, `select count(*) from task_take_requests where issue = $1 and task_key = $2`, source, key).Scan(&reservations); err != nil || reservations != 0 {
		t.Fatalf("refused work reserved %d source takes, error %v", reservations, err)
	}
	if takes.Load() != 0 || slices.ContainsFunc(rt.Calls(), func(call fake.Call) bool {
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
		request.Capability == nil || request.Capability.Repository != repository || request.Capability.Role != customRole || takes.Load() != 1 || recoveries.Load() != 1 {
		t.Fatalf("take write = %+v, total writes = %d, held receipt reads = %d", request, takes.Load(), recoveries.Load())
	}
	view := testwait.ReceiveWithin(t, taskCutoverObservation, "source issue work", "the granted original task is queued", applied)
	if view.Issue != source || view.People == nil || view.People.Status.Value != "backlog" || len(view.Tasks) != 1 || view.Tasks[0].Key != key ||
		len(view.Attempts) != 1 || view.Attempts[0].ID != attempt {
		t.Fatalf("the scheduler did not get exactly the granted source task: %+v", view)
	}
	place := report.Placement{Repository: repository, Revision: head, RepositoryID: 81}
	spawn, err := w.selectedTaskLaunchSpec(ctx, view, view.Attempts[0], team, place)
	if err != nil {
		t.Fatal(err)
	}
	worker := supervise.Claim{Issue: team, Role: customRole}
	resolved, err := launchSpecs(s.cfg, &s.plan, s.log, false, nil, nil, nil).resolveTaskRole(ctx, worker, spawn, repo, spawn.DefaultBranch)
	if err != nil || resolved.prompt != "Build the original task.\n" {
		t.Fatalf("the granted task must launch using the newly published role instead of the earlier cached listing: prompt %q (%v)", resolved.prompt, err)
	}
	wrongRepositoryID.Store(true)
	listed := roleListings.Load()
	if _, err := w.selectedTaskLaunchSpec(ctx, view, view.Attempts[0], team, place); err == nil || roleListings.Load() != listed {
		t.Fatalf("launch must refuse a replaced repository ID before reading a role from it: %v", err)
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
