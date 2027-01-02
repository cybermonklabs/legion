package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// pauseTaskWork serves, in front of the pause rig's board, what Dispatch serves for an issue whose work
// the task workflow holds: the issue's workflow with a selected task plan whose one task is launch-ready,
// and, for each launch of that task's attempt, its binding, its execution report and its eligibility read.
// The task-synchronized daemon gives a ready phase worker no phase task (workflow/catch_up.go claimReady);
// its work comes by task launch. The rig's board holds no task attempt and answers a task launch's binding
// 404 (dispatch_board_test.go bindRunLaunch).
type pauseTaskWork struct {
	r          *pauseDaemonRig
	mu         sync.Mutex
	runs       map[string]string
	closeIssue string
	binding    map[string][]report.Binding
}

// taskWork puts the front in place. Call it before the rig boots.
func (r *pauseDaemonRig) taskWork() *pauseTaskWork {
	return r.taskWorkForBacklog("")
}

func (r *pauseDaemonRig) taskWorkForBacklog(issue string) *pauseTaskWork {
	r.t.Helper()
	work := &pauseTaskWork{r: r, runs: map[string]string{}, closeIssue: issue, binding: map[string][]report.Binding{}}
	front := httptest.NewServer(http.HandlerFunc(work.serve))
	r.t.Cleanup(front.Close)
	r.cfg.DispatchURL = front.URL
	return work
}

// launchOf names the issue whose attempt's launch the path addresses: <run>/launches/<number>.
func (w *pauseTaskWork) launchOf(path string) (string, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for run, issue := range w.runs {
		if number, ok := strings.CutPrefix(path, run); ok && number != "" && strings.Trim(number, "0123456789") == "" {
			return issue, true
		}
	}
	return "", false
}

func (w *pauseTaskWork) serve(rw http.ResponseWriter, req *http.Request) {
	if w.closeIssue != "" && req.Method == http.MethodPost && req.URL.Path == "/api/internal/issues/"+w.closeIssue+"/tasks/build/release" {
		w.closeBackloggedGrant(rw, req)
		return
	}
	path, ending := strings.CutSuffix(req.URL.Path, "/end")
	read, public := strings.CutPrefix(path, "/api/v2")
	issue, ours := w.launchOf(strings.TrimPrefix(read, "/api/internal"))
	switch {
	case !ours:
		w.r.board.ServeHTTP(rw, req)
	case ending && req.Method == http.MethodPost:
		// The launch's execution report (dispatch.PutTaskLaunchExecution) asks no answer.
		writeOutsideTaskTestJSON(w.r.t, rw, report.LaunchEndAnswer{})
	case public && !ending && req.Method == http.MethodGet:
		// The launch's eligibility read (dispatch.TaskLaunchEligible): the issue's team holds the task.
		writeOutsideTaskTestJSON(w.r.t, rw, map[string]any{"eligible": true})
	case !public && !ending && req.Method == http.MethodPut:
		var put report.LaunchInput
		if err := json.NewDecoder(req.Body).Decode(&put); err != nil {
			w.r.t.Errorf("decode the launch binding of %s: %v", issue, err)
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		if put.ExecutionModel != nil {
			writeOutsideTaskTestJSON(w.r.t, rw, report.Confirmation{})
			return
		}
		w.mu.Lock()
		w.binding[issue] = append(w.binding[issue], put.Binding)
		w.mu.Unlock()
		// The confirmation names the durable report route the daemon asked for (dispatch.ConfirmTaskLaunch).
		writeOutsideTaskTestJSON(w.r.t, rw, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{
			Workspace: "issue", PlaceKey: issue, Repository: liveRepo, Revision: "0123456789abcdef0123456789abcdef01234567",
		}})
	default:
		w.r.board.ServeHTTP(rw, req)
	}
}

func (w *pauseTaskWork) closeBackloggedGrant(rw http.ResponseWriter, req *http.Request) {
	var input report.TaskReleaseInput
	err := json.NewDecoder(req.Body).Decode(&input)
	board := w.r.board
	board.mu.Lock()
	snapshot := board.workflows[w.closeIssue]
	if err != nil || input.State != "closed" || len(snapshot.Tasks) != 1 || board.issues[w.closeIssue].status != "backlog" ||
		snapshot.Tasks[0].TeamRun != input.TeamRun || snapshot.Tasks[0].Attempt != input.Attempt {
		board.mu.Unlock()
		w.r.t.Errorf("close custody of %s: input %+v, error %v, want its exact backlogged task", w.closeIssue, input, err)
		rw.WriteHeader(http.StatusConflict)
		return
	}
	snapshot.Tasks = slices.Clone(snapshot.Tasks)
	slot := &snapshot.Tasks[0]
	if slot.ClosedAt == nil {
		closed := w.r.clock.Now().UTC()
		release := input.ReleaseID
		if release == "" {
			release = uuid.NewString()
		}
		slot.ClosedAt, slot.ReleaseID, slot.LaunchReady = &closed, release, false
		snapshot.Status, snapshot.Admission.Eligible = "backlog", false
		board.workflows[w.closeIssue] = snapshot
	}
	answer := dispatch.TaskRelease{Task: slot.Key, ReleaseID: slot.ReleaseID, ClosedAt: slot.ClosedAt}
	board.mu.Unlock()
	writeOutsideTaskTestJSON(w.r.t, rw, answer)
}

// pauseTaskWorkRevision is the Dispatch revision of the task workflow that give shows.
const pauseTaskWorkRevision = 6

// give shows the issue's work as one launch-ready task of the role, taken by the issue's team. The issue's
// root must hold LastDispatchSeq pauseTaskWorkRevision: the board keeps no history of the issue, and the
// task reconcile reads the history from that mark to the workflow's revision
// (task_reconcile.go catchUpTaskClosedPeriod and ReadTaskMissedStops).
func (w *pauseTaskWork) give(issue string, role claim.Role) {
	r := w.r
	r.t.Helper()
	task, attempt := "build", uuid.NewString()
	take, err := r.st.ReserveTaskTake(r.ctx, issue, task, 5)
	if err != nil {
		r.t.Fatalf("take %s's task: %v", issue, err)
	}
	if err := r.st.RecordTaskTake(r.ctx, take, attempt); err != nil {
		r.t.Fatalf("record %s's take: %v", issue, err)
	}
	definition := dispatch.WorkflowTask{ID: task, Role: string(role), Type: "implementation", Agent: string(role)}
	r.board.showWorkflow(issue, dispatch.WorkflowSnapshot{
		Issue: issue, Project: r.cfg.Project, Open: true, Labeled: true, Status: "in_progress", Revision: pauseTaskWorkRevision,
		Repository: new(liveRepo), Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan:  &dispatch.WorkflowPlan{ID: "selected-" + issue, Generation: 1, Source: "owner", Tasks: []dispatch.WorkflowTask{definition}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: attempt, ReadinessRevision: pauseTaskWorkRevision, LaunchReady: true}},
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: task, Task: task, Definition: definition,
			TeamRun: take.TeamRun, TeamProject: r.cfg.Project, PlanID: "selected-" + issue, Current: true}},
	})
	w.mu.Lock()
	w.runs[taskFakeRun(issue, attempt)] = issue
	w.mu.Unlock()
}

// bound reports whether Dispatch was asked to bind the session to the issue's task launch.
func (w *pauseTaskWork) bound(issue, session string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.ContainsFunc(w.binding[issue], func(b report.Binding) bool { return b.Session == session })
}

// awaitGiven waits for the boot to give each issue's worker of the role its task's launch.
func (w *pauseTaskWork) awaitGiven(role claim.Role, issues ...string) {
	r := w.r
	r.t.Helper()
	for _, issue := range issues {
		token := r.token(issue, role)
		testwait.WithinPolling(r.t, time.Minute, 100*time.Millisecond, "the boot to give "+string(token)+" its task's launch", func() bool {
			c := r.claim(token)
			return w.bound(issue, c.Session) && c.Pending != nil && c.Pending.TaskLaunch != nil
		})
	}
}

// taskRoot is the root of an issue whose work give shows, standing at the revision the task reconcile reads from.
func (r *pauseDaemonRig) taskRoot(issue string) record.Issue {
	root := r.root(issue, phase.Implementing)
	root.LastDispatchSeq = pauseTaskWorkRevision
	return root
}

// bootTaskImplementers boots over an idle implementer of each issue whose work came by task launch, and
// waits for the boot to give it: the task-synchronized engine resumes no positional step by rule
// (workflow/resume.go).
func (r *pauseDaemonRig) bootTaskImplementers(issues ...string) {
	r.bootTaskImplementersForBacklog("", issues...)
}

func (r *pauseDaemonRig) bootTaskImplementersForBacklog(backlog string, issues ...string) {
	r.t.Helper()
	for _, issue := range issues {
		r.seed(r.taskRoot(issue), inIssueWorkspace(r.running(issue, claim.RoleImplementer, supervise.StateIdle)))
	}
	work := r.taskWorkForBacklog(backlog)
	for _, issue := range issues {
		work.give(issue, claim.RoleImplementer)
	}
	r.boot()
	work.awaitGiven(claim.RoleImplementer, issues...)
}

// readyInIssueWorkspace is a role ready in its issue pod whose session works in the issue's repository.
func (r *pauseDaemonRig) readyInIssueWorkspace(issue string, role claim.Role) supervise.Claim {
	return inIssueWorkspace(r.running(issue, role, supervise.StateReady))
}

// inIssueWorkspace gives a live role's session the issue's repository as its workspace, as a session an
// earlier release left in the issue workspace has: the task launch binds that session
// (task_launch.go taskSessionPlacementMatches) instead of replacing it.
func inIssueWorkspace(c supervise.Claim) supervise.Claim {
	repository := ghrepo.MustParse(liveRepo)
	c.WorkingRepository = &repository
	return c
}
