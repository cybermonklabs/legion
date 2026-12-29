package daemon

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// An outside team's task start that the wake pacing held launches at its turn. The worker's claim belongs to the
// team's issue, and only a read of the task's source issue starts it (applyOutsideTasks), since a reload of the
// team's issue wakes no source (task_reconcile.go taskIssueQueue.reconcile): the turn reads the source.
func TestAPacedOutsideTeamTaskStartLaunchesAtItsTurn(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.ControllerLaunch = config.ControllerLaunchOperator
		cfg.AdmissionCap = 4
	})
	team, source, other := r.issue(1), r.issue(2), r.issue(3)
	work := r.taskWork()
	r.seed(r.taskRoot(team))
	run := work.giveTeam(team)
	r.seed(r.taskRoot(source))
	work.giveOutside(source, team, run, claim.RoleImplementer)
	control := r.token(other, claim.RoleImplementer)
	r.seed(r.root(other, phase.Implementing), r.unfinished(other, claim.RoleImplementer))

	// The source's first read is refused, so the read the reconcile loop retries comes after the control's
	// launch has spent the burst, and the pacing holds the outside task's start.
	var refused atomic.Int32
	var open atomic.Bool
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+source+"/workflow" && !open.Load() {
			refused.Add(1)
			http.Error(w, "the source's workflow is held", http.StatusServiceUnavailable)
			return
		}
		work.serve(w, req)
	}))
	t.Cleanup(gate.Close)
	r.cfg.DispatchURL = gate.URL
	r.boot()
	r.parkRelaunch(control)
	testwait.WithinPolling(t, time.Minute, 100*time.Millisecond, "the source's first read to be refused", func() bool { return refused.Load() > 0 })
	open.Store(true)

	var outside claim.Token
	if !testwait.Holds(3*time.Minute, 200*time.Millisecond, func() bool {
		for _, waiting := range r.state().WakesWaiting {
			if issue, _ := waiting.Claim.Issue(); issue == team {
				outside = waiting.Claim
				return true
			}
		}
		return false
	}) {
		var about []string
		for _, line := range strings.Split(r.logs.String(), "\n") {
			if (strings.Contains(line, source) || strings.Contains(line, team)) && !strings.Contains(line, `"msg":"admission:`) {
				about = append(about, line)
			}
		}
		t.Fatalf("the outside task's start did not wait for its turn in the pacing; launches %+v; the source's workflow was refused %d times; the daemon's lines about %s and %s:\n%s",
			r.rt.launches(), refused.Load(), source, team, strings.Join(about, "\n"))
	}
	if launched := r.rt.launchesOf(outside); len(launched) != 0 {
		t.Fatalf("%s launched %d times before its turn, want its start held by the pacing", outside, len(launched))
	}

	for range 4 {
		waiting := r.state().WakesWaiting
		if len(waiting) == 0 {
			t.Fatalf("no wake waits in the pacing, and the outside task's worker %s has not launched", outside)
		}
		slices.SortStableFunc(waiting, func(a, b api.WakeWaiting) int { return a.DueAt.Compare(b.DueAt) })
		next := waiting[0]
		before := len(r.rt.launchesOf(next.Claim))
		r.clock.advanceTo(next.DueAt)
		turn := time.Now()
		if !testwait.Holds(taskStartTurnBound, 100*time.Millisecond, func() bool { return len(r.rt.launchesOf(next.Claim)) > before }) {
			t.Fatalf("%s did not launch within %s of wall time after its turn at %s", next.Claim, taskStartTurnBound, next.DueAt)
		}
		t.Logf("%s launched %s of wall time after its turn", next.Claim, time.Since(turn).Round(100*time.Millisecond))
		if next.Claim == outside {
			break
		}
	}
	if launched := r.rt.launchesOf(outside); len(launched) != 1 {
		t.Fatalf("the outside task's worker %s launched %d times, want once at its turn", outside, len(launched))
	}
	if !work.boundAny(source) {
		t.Fatalf("Dispatch was asked for no launch binding of %s's task, want the outside worker's", source)
	}
}

// giveTeam shows the team issue's workflow holding its own plan task on a team run, as an executing team's
// workflow does (holdsOwnPlan), and returns that run. Its plan is in place, so the plan task asks for no launch.
func (w *pauseTaskWork) giveTeam(team string) string {
	r := w.r
	r.t.Helper()
	plan := uuid.NewString()
	take, err := r.st.ReserveTaskTake(r.ctx, team, "@plan", 1)
	if err != nil {
		r.t.Fatalf("take %s's plan task: %v", team, err)
	}
	if err := r.st.RecordTaskTake(r.ctx, take, plan); err != nil {
		r.t.Fatalf("record %s's plan take: %v", team, err)
	}
	r.board.showWorkflow(team, dispatch.WorkflowSnapshot{
		Issue: team, Project: r.cfg.Project, Open: true, Labeled: true, Status: "in_progress", Revision: pauseTaskWorkRevision,
		Repository: new(liveRepo), Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan:     &dispatch.WorkflowPlan{ID: "selected-" + team, Generation: 1, Source: "owner"},
		PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Attempt: plan, TeamRun: take.TeamRun},
		Attempts: []dispatch.WorkflowAttempt{{ID: plan, Task: "@plan", TaskKey: "@plan", TeamRun: take.TeamRun,
			TeamProject: r.cfg.Project, Current: true}},
	})
	return take.TeamRun
}

// giveOutside shows the source issue's work as one launch-ready task of the role that the team issue's run took:
// an outside team's task, whose worker's claim belongs to the team's issue.
func (w *pauseTaskWork) giveOutside(source, team, run string, role claim.Role) {
	r := w.r
	r.t.Helper()
	task, attempt := "build", uuid.NewString()
	definition := dispatch.WorkflowTask{ID: task, Role: string(role), Type: "implementation", Agent: string(role)}
	r.board.showWorkflow(source, dispatch.WorkflowSnapshot{
		Issue: source, Project: r.cfg.Project, Open: true, Labeled: true, Status: "in_progress", Revision: pauseTaskWorkRevision,
		Repository: new(liveRepo), Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan:  &dispatch.WorkflowPlan{ID: "selected-" + source, Generation: 1, Source: "owner", Tasks: []dispatch.WorkflowTask{definition}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: task, Key: task, TeamRun: run, Attempt: attempt, ReadinessRevision: pauseTaskWorkRevision, LaunchReady: true}},
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: task, Task: task, Definition: definition,
			TeamRun: run, TeamIssue: team, TeamProject: r.cfg.Project, PlanID: "selected-" + source, Current: true}},
	})
	w.mu.Lock()
	w.runs["/api/v2/issues/"+source+"/runs/"+attempt+"/launches/"] = source
	w.mu.Unlock()
}

// boundAny reports whether Dispatch was asked for any launch binding of the issue's task.
func (w *pauseTaskWork) boundAny(issue string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.binding[issue]) != 0
}
