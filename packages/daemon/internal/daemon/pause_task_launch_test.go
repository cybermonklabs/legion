package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// pauseTaskWork serves, in front of the pause rig's board, what Dispatch serves for an issue whose work
// the task workflow holds: the issue's workflow with a selected task plan whose one task is launch-ready,
// and, for each launch of that task's attempt, its binding, its execution report and its eligibility read.
// The task-synchronized daemon gives a ready phase worker no phase task (workflow/catch_up.go claimReady);
// its work comes by task launch. The rig's board holds no task attempt and answers a task launch's binding
// 404 (dispatch_board_test.go bindRunLaunch).
type pauseTaskWork struct {
	r       *pauseDaemonRig
	mu      sync.Mutex
	runs    map[string]string
	binding map[string][]report.Binding
}

// taskWork puts the front in place. Call it before the rig boots.
func (r *pauseDaemonRig) taskWork() *pauseTaskWork {
	r.t.Helper()
	work := &pauseTaskWork{r: r, runs: map[string]string{}, binding: map[string][]report.Binding{}}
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
	path, execution := strings.CutSuffix(req.URL.Path, "/execution")
	issue, ours := w.launchOf(path)
	switch {
	case !ours:
		w.r.board.ServeHTTP(rw, req)
	case execution && req.Method == http.MethodPut:
		// The launch's execution report (dispatch.PutTaskLaunchExecution) asks no answer.
		rw.WriteHeader(http.StatusNoContent)
	case !execution && req.Method == http.MethodGet:
		// The launch's eligibility read (dispatch.TaskLaunchEligible): the issue's team holds the task.
		writeOutsideTaskTestJSON(w.r.t, rw, map[string]any{"eligible": true})
	case !execution && req.Method == http.MethodPut:
		var binding report.Binding
		if err := json.NewDecoder(req.Body).Decode(&binding); err != nil {
			w.r.t.Errorf("decode the launch binding of %s: %v", issue, err)
			rw.WriteHeader(http.StatusBadRequest)
			return
		}
		w.mu.Lock()
		w.binding[issue] = append(w.binding[issue], binding)
		w.mu.Unlock()
		// The confirmation names the durable report route the daemon asked for (dispatch.ConfirmTaskLaunch).
		writeOutsideTaskTestJSON(w.r.t, rw, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{
			Workspace: "issue", PlaceKey: issue, Repository: liveRepo, Revision: "0123456789abcdef0123456789abcdef01234567",
		}})
	default:
		w.r.board.ServeHTTP(rw, req)
	}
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
	w.runs["/api/v2/issues/"+issue+"/runs/"+attempt+"/launches/"] = issue
	w.mu.Unlock()
}

// bound reports whether Dispatch was asked to bind the session to the issue's task launch.
func (w *pauseTaskWork) bound(issue, session string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.ContainsFunc(w.binding[issue], func(b report.Binding) bool { return b.Session == session })
}

// taskRoot is the issue's implementing root at the revision give shows: the record give asks for.
func (r *pauseDaemonRig) taskRoot(issue string) record.Issue {
	root := r.root(issue, phase.Implementing)
	root.LastDispatchSeq = pauseTaskWorkRevision
	return root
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

// owesLaunch reports whether the pause's stop of the claim ended as stopped with the launch the pause owes
// it at its end (store.OwePauseLaunchTx): the record of a start the pause took while it was under way.
func (r *pauseDaemonRig) owesLaunch(pause int64, token claim.Token) bool {
	r.t.Helper()
	return r.count(`select count(*) from project_pause_stops where pause_id = $1 and claim = $2 and ended_as = 'stopped' and launch_owed`,
		pause, string(token)) == 1
}

// pauseHoldsStartAs reports whether the pause holds the claim's start in the form named: as a held outbox row (a
// start asked for under the pause), or as the launch the claim's stop owes it at the pause's end (a start under way
// when the pause stopped it).
func (r *pauseDaemonRig) pauseHoldsStartAs(paused *api.PausedView, token claim.Token, row bool) bool {
	r.t.Helper()
	if row {
		return slices.ContainsFunc(paused.Held, func(held api.PauseHeldView) bool { return held.Claim == token })
	}
	return r.owesLaunch(paused.ID, token)
}
