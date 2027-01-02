package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	defaultPlannerAttempt     = "6f0c2a52-6a3f-4c36-9d55-0f6b4bb2f1d1"
	defaultImplementerAttempt = "0f4a1f0d-8d5f-4a5e-9f43-6b1f0c5d7a21"
)

type defaultPlanBoard struct {
	*dispatch.HTTPClient
	mu    sync.Mutex
	shown dispatch.WorkflowSnapshot
	taken []string
}

func (b *defaultPlanBoard) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.shown, nil
}

func (b *defaultPlanBoard) TakeTask(_ context.Context, _, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.taken = append(b.taken, task)
	return dispatch.TaskGrant{Task: task, TeamRun: take.TeamRun, Attempt: defaultImplementerAttempt}, nil
}

func (b *defaultPlanBoard) takes() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.taken)
}

type defaultPlanRig struct {
	t         *testing.T
	st        *store.Store
	w         *workflowRuntime
	board     *defaultPlanBoard
	team      string
	architect supervise.Claim
	mu        sync.Mutex
	clock     time.Time
}

func newDefaultPlanRig(t *testing.T) *defaultPlanRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	recordOutboxWrites(t, st.Pool())
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "default/planner", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, defaultPlannerAttempt); err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken("legion", custodyTestIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
		http.NotFound(w, req)
	}))
	t.Cleanup(server.Close)
	board := &defaultPlanBoard{HTTPClient: dispatch.New(server.URL, 1, server.Client().Transport)}
	r := &defaultPlanRig{t: t, st: st, board: board, team: take.TeamRun, clock: time.Now().UTC().Truncate(time.Microsecond),
		architect: supervise.Claim{Token: token, Project: "legion", Tree: custodyTestIssue, Issue: custodyTestIssue,
			Role: claim.RoleArchitect, Generation: 1, Session: "ses-architect"}}
	r.w = &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: board, dispatchProject: "LEGION",
		projectID: "legion", log: quietLogger(), now: r.now}
	return r
}

func (r *defaultPlanRig) now() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.clock
}

func (r *defaultPlanRig) passes(d time.Duration) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock = r.clock.Add(d)
	return r.clock
}

func (r *defaultPlanRig) putArchitect(state supervise.ClaimState) {
	r.t.Helper()
	r.architect.State = state
	if _, err := r.st.PutClaim(r.t.Context(), r.architect); err != nil {
		r.t.Fatalf("put the architect in state %s: %v", state, err)
	}
}

func (r *defaultPlanRig) turnStarts() {
	r.t.Helper()
	r.architect.LastTurnStart = r.passes(time.Second)
	r.putArchitect(supervise.StateWorking)
}

func (r *defaultPlanRig) turnEnds() {
	r.t.Helper()
	r.architect.LastTurnEnd = r.passes(time.Second)
	r.putArchitect(supervise.StateIdle)
}

func (r *defaultPlanRig) noticesDelivered() {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(r.t.Context(), `delete from outbox where kind = $1`, string(record.OutboxKindNotice)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *defaultPlanRig) snapshot(plan dispatch.WorkflowPlan, slots []dispatch.WorkflowTaskSlot, attempts ...dispatch.WorkflowAttempt) {
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	r.board.shown = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
		Revision: r.board.shown.Revision + 1, Admission: dispatch.WorkflowAdmission{Eligible: true}, Plan: &plan, Tasks: slots, Attempts: attempts}
}

func (r *defaultPlanRig) defaultPlan() dispatch.WorkflowPlan {
	return dispatch.WorkflowPlan{ID: workflow.PlanID(custodyTestIssue, 1), Generation: 1, Source: record.PlanSourceDefault, Group: string(config.PlanGroupOwner),
		Tasks: []dispatch.WorkflowTask{
			{ID: "planner", Role: "planner", Type: "planning", Needs: []string{}},
			{ID: "implementer", Role: "implementer", Type: "implementation", Needs: []string{"planner"}},
			{ID: "reviewer", Role: "reviewer", Type: "review", Needs: []string{"implementer"}, Attests: []string{"implementer"}},
		}}
}

func (r *defaultPlanRig) plannerAttempt(reported bool) dispatch.WorkflowAttempt {
	attempt := dispatch.WorkflowAttempt{ID: defaultPlannerAttempt, Task: "planner", TaskKey: "default/planner", TeamRun: r.team, TeamProject: "LEGION",
		PlanID: workflow.PlanID(custodyTestIssue, 1), Definition: dispatch.WorkflowTask{ID: "planner", Role: "planner", Type: "planning"}, Current: true}
	if reported {
		attempt.PassStands, attempt.Delivered = true, true
		attempt.Report = &report.Receipt{ID: "planner-report", Issue: custodyTestIssue, Run: defaultPlannerAttempt, Launch: 1, Status: report.Accepted}
	}
	return attempt
}

func (r *defaultPlanRig) plannerSlot() dispatch.WorkflowTaskSlot {
	return dispatch.WorkflowTaskSlot{ID: "planner", Key: "default/planner", Role: "planner", TeamRun: r.team, Attempt: defaultPlannerAttempt, ReadinessRevision: 2}
}

func (r *defaultPlanRig) showPlannerReported() {
	r.snapshot(r.defaultPlan(), []dispatch.WorkflowTaskSlot{
		r.plannerSlot(),
		{ID: "implementer", Key: "default/implementer", Role: "implementer", Ready: true, ReadinessRevision: 7},
		{ID: "reviewer", Key: "default/reviewer", Role: "reviewer", ReadinessRevision: 7},
	}, r.plannerAttempt(true))
}

func (r *defaultPlanRig) showArchitectsPlan(reported bool) {
	artifact, version := "plan-document", 1
	plan := dispatch.WorkflowPlan{ID: workflow.PlanID(custodyTestIssue, 1), Generation: 1, Source: record.PlanSourceOwner, Group: string(config.PlanGroupOwner),
		ArtifactID: &artifact, Version: &version, Tasks: []dispatch.WorkflowTask{
			{ID: "build", Role: "implementer", Type: "implementation", Needs: []string{}},
			{ID: "check", Role: "reviewer", Type: "review", Needs: []string{"build"}, Attests: []string{"build"}},
		}}
	r.snapshot(plan, []dispatch.WorkflowTaskSlot{
		r.plannerSlot(),
		{ID: "implementer", Key: "default/implementer", Role: "implementer", Cancelled: true, ReadinessRevision: 8},
		{ID: "reviewer", Key: "default/reviewer", Role: "reviewer", Cancelled: true, ReadinessRevision: 8},
		{ID: "build", Key: "build", Role: "implementer", Authored: true, Ready: true, ReadinessRevision: 8},
		{ID: "check", Key: "check", Role: "reviewer", Authored: true, ReadinessRevision: 8},
	}, r.plannerAttempt(reported))
}

func (r *defaultPlanRig) apply() {
	r.t.Helper()
	snapshot, _ := r.board.WorkflowSnapshot(r.t.Context(), custodyTestIssue)
	if err := r.w.applyTaskSnapshot(r.t.Context(), snapshot, r.board, nil); err != nil {
		r.t.Fatal(err)
	}
}

func (r *defaultPlanRig) wantTaken(when string, want ...string) {
	r.t.Helper()
	if got := r.board.takes(); !slices.Equal(got, want) {
		r.t.Fatalf("%s the daemon had taken the tasks %q, want %q", when, got, want)
	}
}

func TestOneImplementerWorksWhenTheDefaultPlannerAndTheArchitectsPlanRace(t *testing.T) {
	t.Parallel()
	t.Run("the plan is registered before the planner's report", func(t *testing.T) {
		t.Parallel()
		r := newDefaultPlanRig(t)
		r.turnStarts()
		r.showArchitectsPlan(false)
		r.apply()
		r.wantTaken("with the architect's plan registered", "build")
		r.showArchitectsPlan(true)
		r.apply()
		r.turnEnds()
		r.apply()
		r.wantTaken("after the planner's report", "build")
	})
	t.Run("the plan is registered after the planner's report", func(t *testing.T) {
		t.Parallel()
		r := newDefaultPlanRig(t)
		r.turnStarts()
		r.showPlannerReported()
		r.apply()
		r.noticesDelivered()
		r.apply()
		r.wantTaken("while the architect still wrote its plan")
		r.showArchitectsPlan(true)
		r.apply()
		r.turnEnds()
		r.apply()
		r.wantTaken("with the architect's plan registered", "build")
	})
	t.Run("no plan is ever registered", func(t *testing.T) {
		t.Parallel()
		r := newDefaultPlanRig(t)
		r.turnStarts()
		r.showPlannerReported()
		r.apply()
		r.noticesDelivered()
		r.apply()
		r.wantTaken("while the architect was in its turn")
		r.turnEnds()
		r.apply()
		r.wantTaken("after the architect's turn", "default/implementer")
		notices := writtenNotices(t, r.st.Pool(), custodyTestIssue, "plan-not-taken")
		if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.Contains(notices[0].Reason, "wait for your decision: implementer.") {
			t.Fatalf("the architect was told of its decision with %+v, want one notice that names the implementer", notices)
		}
	})
}

func TestTheArchitectDecidesOnTheDefaultPlanInATurnThatHadTheNotice(t *testing.T) {
	t.Parallel()
	r := newDefaultPlanRig(t)
	r.turnStarts()
	r.showPlannerReported()
	r.apply()
	r.turnEnds()
	r.apply()
	r.wantTaken("after a turn that ended before the notice was delivered")
	r.noticesDelivered()
	r.apply()
	r.wantTaken("before the turn that the notice starts")
	r.turnStarts()
	r.apply()
	r.wantTaken("in the turn that the notice started")
	r.turnEnds()
	r.apply()
	r.wantTaken("after the turn that the notice started", "default/implementer")
}

func TestTheEndOfTheArchitectsTurnStartsTheWaitingDefaultTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		after supervise.ClaimState
	}{
		{name: "the turn ends", after: supervise.StateIdle},
		{name: "the architect's program fails for good", after: supervise.StateFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newDefaultPlanRig(t)
			queue, err := newTaskIssueQueue(r.w, r.board, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
				return r.w.applyTaskSnapshot(ctx, snapshot, r.board, nil)
			})
			if err != nil {
				t.Fatal(err)
			}
			r.w.life, queue.life, r.w.taskIssues = t.Context(), t.Context(), queue
			r.turnStarts()
			r.showPlannerReported()
			r.apply()
			r.noticesDelivered()
			r.wantTaken("while the architect was in its turn")
			r.architect.LastTurnEnd = r.passes(time.Second)
			r.putArchitect(tc.after)
			r.w.claimDurableState(r.architect, tc.after)
			testwait.Eventually(t, "the daemon to take the default implementer with no other event on the issue", func() bool {
				return slices.Equal(r.board.takes(), []string{"default/implementer"})
			})
		})
	}
}

func TestDefaultTasksWithNothingToDecideStartAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		show func(r *defaultPlanRig)
		want string
	}{
		{name: "the issue has no architect", want: "default/implementer", show: (*defaultPlanRig).showPlannerReported},
		{name: "the architect failed for good", want: "default/implementer", show: func(r *defaultPlanRig) {
			r.putArchitect(supervise.StateFailed)
			r.showPlannerReported()
		}},
		{name: "the plan group leaves the architect no plan of its own", want: "default/implementer", show: func(r *defaultPlanRig) {
			r.turnStarts()
			r.showPlannerReported()
			r.board.shown.Plan.Group = string(config.PlanGroupDefault)
		}},
		{name: "the default plan has no planner", want: "default/implementer", show: func(r *defaultPlanRig) {
			r.turnStarts()
			r.showPlannerReported()
			r.board.shown.Plan.Tasks = r.board.shown.Plan.Tasks[1:]
			r.board.shown.Plan.Tasks[0].Needs = nil
			r.board.shown.Tasks, r.board.shown.Attempts = r.board.shown.Tasks[1:], nil
		}},
		{name: "the next task is the architect's own", want: "default/implementer", show: func(r *defaultPlanRig) {
			r.turnStarts()
			r.showPlannerReported()
			r.board.shown.Plan.Tasks = r.board.shown.Plan.Tasks[:2]
			r.board.shown.Plan.Tasks[1].Role, r.board.shown.Plan.Tasks[1].Type, r.board.shown.Plan.Tasks[1].Agent = "acceptance", "", "owner"
			r.board.shown.Tasks = r.board.shown.Tasks[:2]
			r.board.shown.Tasks[1].Role = "acceptance"
		}},
		{name: "the default implementer has worked before", want: "default/reviewer", show: func(r *defaultPlanRig) {
			r.turnStarts()
			r.showPlannerReported()
			implementer := r.plannerAttempt(true)
			implementer.ID, implementer.Task, implementer.TaskKey = defaultImplementerAttempt, "implementer", "default/implementer"
			implementer.Definition = r.board.shown.Plan.Tasks[1]
			r.board.shown.Attempts = append(r.board.shown.Attempts, implementer)
			r.board.shown.Tasks[1].Ready, r.board.shown.Tasks[1].TeamRun, r.board.shown.Tasks[1].Attempt = false, r.team, implementer.ID
			r.board.shown.Tasks[2].Ready = true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newDefaultPlanRig(t)
			tc.show(r)
			r.apply()
			r.wantTaken("in the first pass", tc.want)
			if notices := writtenNotices(t, r.st.Pool(), custodyTestIssue, "plan-not-taken"); len(notices) != 0 {
				t.Fatalf("the architect was asked for a decision it does not have: %+v", notices)
			}
		})
	}
}
