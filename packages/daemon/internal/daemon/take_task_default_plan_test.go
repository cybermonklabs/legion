package daemon

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// An architect names a task of a default plan by its ID. Dispatch keys the task's slot
// default/<id>, and the definition has no block ID, so the key comes from the slot.
func TestTakeTaskOfADefaultPlanByItsID(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	const (
		source     = "SOURCE-102"
		repository = "acme/original"
		key        = "default/build"
		attempt    = "5f0c2f8e-3c1f-4d0e-9a57-2b7d9e4c8a11"
		head       = "ce9a2e97e6c4cbdb8c0713a21592f62000c42b42"
	)
	// The client escapes the key as one path segment: default%2Fbuild.
	takePath := "/api/v2/issues/" + source + "/tasks/" + url.PathEscape(key) + "/take"
	var takes atomic.Int32
	requests := make(chan dispatch.TaskTake, 1)
	queue, applied := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, false, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case cutoverSnapshot(req, source):
			definition := dispatch.WorkflowTask{ID: "build", Role: "implementer", Needs: []string{}}
			slot := dispatch.WorkflowTaskSlot{ID: "build", Key: key, ReadinessRevision: 7, Ready: true}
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
	const session, secret = "ses_take_architect", "default-plan-take"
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

	answer := post("/legion/v1/tasks/take", api.TaskTakeRequest{GrantID: grant.GrantID, Issue: source, Task: "build"})
	var got api.TaskTakeResponse
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &got) != nil ||
		got != (api.TaskTakeResponse{Issue: source, Task: key, Attempt: attempt}) {
		t.Fatalf("take of task build = %d %s, want 200 with task %s and attempt %s", answer.Code, answer.Body, key, attempt)
	}
	request := testwait.ReceiveWithin(t, taskCutoverObservation, "source take", "the take at "+takePath, requests)
	if request.TeamIssue != team || request.TeamRun != run || request.ReadinessRevision != 7 ||
		request.Capability == nil || request.Capability.Repository != repository || request.Capability.Role != "implementer" {
		t.Fatalf("take write = %+v", request)
	}
	view := testwait.ReceiveWithin(t, taskCutoverObservation, "source issue work", "the taken task is queued", applied)
	if view.Issue != source || len(view.Tasks) != 1 || view.Tasks[0].Key != key || len(view.Attempts) != 1 || view.Attempts[0].ID != attempt {
		t.Fatalf("the scheduler did not get exactly the taken task: %+v", view)
	}
}

// originalTaskKey turns the name an architect gives into the key of a slot that Dispatch sent.
func TestTakeTaskKeyOfTheNamedTask(t *testing.T) {
	t.Parallel()
	closed := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		name, task, want string
		// block is the block ID of the definition of build; the definition of other has block build.
		block string
		slots []dispatch.WorkflowTaskSlot
	}{
		{"block ID", "build", "b1", "b1", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "b1"}}},
		{"default plan", "build", "default/build", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build"}}},
		// An owner's plan gave the task block b1 and kept the slot of the default plan.
		{"key carried from a default plan", "build", "default/build", "b1", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build"}}},
		{"cancelled slot of the same ID before the open one", "build", "b1", "b1", []dispatch.WorkflowTaskSlot{
			{ID: "build", Key: "default/build", Cancelled: true}, {ID: "build", Key: "b1"}}},
		{"only a cancelled slot", "build", "build", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build", Cancelled: true}}},
		// The take then refuses the closed slot.
		{"closed slot", "build", "default/build", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build", ClosedAt: &closed}}},
		{"a key", "default/build", "default/build", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build"}}},
		{"a key before an ID", "build", "build", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build"}, {ID: "other", Key: "build"}}},
		// No slot turns @plan into another key.
		{"the plan", "@plan", "@plan", "", []dispatch.WorkflowTaskSlot{{ID: "@plan", Key: "default/@plan"}}},
		{"unknown name", "missing", "missing", "", []dispatch.WorkflowTaskSlot{{ID: "build", Key: "default/build"}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			definitions := []dispatch.WorkflowTask{{ID: "build", BlockID: test.block}, {ID: "other", BlockID: "build"}}
			source := dispatch.WorkflowSnapshot{Plan: &dispatch.WorkflowPlan{ID: "plan", Tasks: definitions}, Tasks: test.slots}
			if got := originalTaskKey(source, test.task); got != test.want {
				t.Fatalf("originalTaskKey(%q) = %q, want %q", test.task, got, test.want)
			}
		})
	}
}
