package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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
	outbox    *outbox
	listener  *holderPublisher
	team      string
	architect supervise.Claim
	clock     *clocktest.Fake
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
	r := &defaultPlanRig{t: t, st: st, board: board, team: take.TeamRun, clock: clocktest.New(time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Microsecond)),
		architect: supervise.Claim{Token: token, Project: "legion", Tree: custodyTestIssue, Issue: custodyTestIssue,
			Role: claim.RoleArchitect, Generation: 1, Session: "ses-architect"}}
	r.w = &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: board, dispatchProject: "LEGION",
		projectID: "legion", log: quietLogger(), now: r.clock.Now, refreshClock: r.clock}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, st, false)
	r.listener = &holderPublisher{}
	r.outbox = &outbox{log: quietLogger(), pool: st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", notices: r.listener, supervisor: sup,
		project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now, now: r.clock.Now,
		wakeFoldTasks: func(string) { r.apply() }}
	return r
}

func (r *defaultPlanRig) passes(d time.Duration) time.Time {
	r.clock.Advance(d)
	return r.clock.Now()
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

func (r *defaultPlanRig) sendsNotices() {
	r.t.Helper()
	runDue(r.t, r.outbox, r.passes(time.Second))
}

func (r *defaultPlanRig) leasesNotice() record.OutboxRow {
	r.t.Helper()
	now := r.passes(outboxLease + time.Second)
	rows, err := r.outbox.listDue(r.t.Context(), "", nil, now)
	if err != nil || len(rows) != 1 {
		r.t.Fatalf("the outbox holds the due rows %+v, %v, want the question about the default plan alone", rows, err)
	}
	var row record.OutboxRow
	var claimed bool
	if err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		row, claimed, err = r.outbox.records.ClaimRow(ctx, tx, rows[0].ID, now, outboxLease)
		return err
	}); err != nil || !claimed {
		r.t.Fatalf("lease the question about the default plan: %t, %v", claimed, err)
	}
	return row
}

func (r *defaultPlanRig) runs(row record.OutboxRow) {
	r.t.Helper()
	r.outbox.settle(r.t.Context(), row, r.outbox.execute(r.t.Context(), row))
}

func (r *defaultPlanRig) wantTold(times int) {
	r.t.Helper()
	_, delivered := r.listener.snapshot()
	for _, sent := range delivered {
		notice, ok := sent.payload.(record.Notice)
		if !ok || sent.topic != architectTopic(r.t, custodyTestIssue) || notice.Kind != "plan-not-taken" || notice.Version != 1 ||
			sent.key != delivered[0].key {
			r.t.Fatalf("the architect was sent %+v, want only the question about the default plan", sent)
		}
	}
	if len(delivered) != times {
		r.t.Fatalf("the question about the default plan went out %d times, want %d: %+v", len(delivered), times, delivered)
	}
}

func (r *defaultPlanRig) queueReads() {
	r.t.Helper()
	queue, err := newTaskIssueQueue(r.w, r.board, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return r.w.applyTaskSnapshot(ctx, snapshot, r.board, nil)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.w.life, queue.life, r.w.taskIssues = r.t.Context(), r.t.Context(), queue
}

func (r *defaultPlanRig) reportsBackgroundWork(running bool) {
	r.t.Helper()
	known, err := architectActivity{Store: r.st, workflow: r.w}.PutClaimActivity(r.t.Context(), r.architect.Token, r.architect.Generation,
		claim.SessionActivity{At: r.passes(time.Second), BackgroundWork: claim.BackgroundWork{Running: running, Kinds: []string{"claude-background-task"}}})
	if err != nil || !known {
		r.t.Fatalf("report the architect's background work: known %t, %v", known, err)
	}
}

func (r *defaultPlanRig) launcherRunsTheArchitect() *fake.Runtime {
	launcher := fake.NewRuntime()
	r.w.idleRuntime, r.w.agentRuns = &releaseRuntime{Runtime: launcher}, launcherRuns([]supervise.Claim{r.architect})
	return launcher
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
		r.sendsNotices()
		r.wantTold(1)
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
		r.sendsNotices()
		r.wantTold(1)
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
	ownTurn := func(r *defaultPlanRig) {
		r.turnStarts()
		r.turnEnds()
	}
	offered := func(t *testing.T) *defaultPlanRig {
		r := newDefaultPlanRig(t)
		r.turnStarts()
		r.showPlannerReported()
		r.apply()
		r.turnEnds()
		r.apply()
		r.wantTaken("after a turn that ended before the notice was sent")
		return r
	}
	t.Run("the old turn ends before the notice is sent", func(t *testing.T) {
		t.Parallel()
		r := offered(t)
		r.sendsNotices()
		r.wantTold(1)
		r.wantTaken("before the turn that the notice starts")
		r.turnStarts()
		r.apply()
		r.wantTaken("in the turn that the notice started")
		r.turnEnds()
		r.apply()
		r.wantTaken("after the turn that the notice started", "default/implementer")
	})
	t.Run("the old turn ends between the delivery and its record", func(t *testing.T) {
		t.Parallel()
		r := newDefaultPlanRig(t)
		r.turnStarts()
		r.showPlannerReported()
		r.apply()
		r.outbox.failFinish = func(record.OutboxRow) error {
			r.turnEnds()
			r.apply()
			r.passes(time.Second)
			return nil
		}
		r.sendsNotices()
		r.wantTold(1)
		r.wantTaken("once the daemon had recorded the delivery")
		ownTurn(r)
		r.apply()
		r.wantTaken("after the turn that the notice started", "default/implementer")
	})
	t.Run("the daemon stops between the delivery and its record", func(t *testing.T) {
		t.Parallel()
		r := offered(t)
		r.queueReads()
		r.outbox.failFinish = func(record.OutboxRow) error { return errors.New("the daemon stopped before the record") }
		r.sendsNotices()
		r.outbox.failFinish = nil
		ownTurn(r)
		r.apply()
		r.wantTaken("while the notice was still in the outbox")
		r.passes(outboxLease)
		r.sendsNotices()
		r.wantTold(2)
		r.wantTaken("once the next daemon had recorded the delivery")
		r.passes(10*time.Minute - time.Second)
		r.apply()
		r.wantTaken("a second before the ten minutes were over")
		r.passes(time.Second)
		testwait.Eventually(t, "the daemon to take the default implementer ten minutes after the delivery", func() bool {
			return slices.Equal(r.board.takes(), []string{"default/implementer"})
		})
	})
	t.Run("another attempt takes the notice before it is sent", func(t *testing.T) {
		t.Parallel()
		r := newDefaultPlanRig(t)
		r.turnStarts()
		r.showPlannerReported()
		r.apply()
		late, next := r.leasesNotice(), r.leasesNotice()
		r.runs(late)
		r.turnEnds()
		r.apply()
		r.wantTold(0)
		r.wantTaken("after the turn that had no notice")
		r.runs(next)
		r.wantTold(1)
		r.wantTaken("before the turn that the notice starts")
		ownTurn(r)
		r.apply()
		r.wantTaken("after the turn that the notice started", "default/implementer")
	})
	t.Run("the first send finds no session", func(t *testing.T) {
		t.Parallel()
		r := offered(t)
		r.listener.setAbsent(architectTopic(t, custodyTestIssue))
		r.sendsNotices()
		ownTurn(r)
		r.apply()
		r.wantTold(0)
		r.wantTaken("after a turn that had no notice")
		r.listener.setAbsent()
		r.passes(time.Hour)
		r.sendsNotices()
		r.wantTold(1)
		r.wantTaken("before the turn that the notice starts")
		ownTurn(r)
		r.apply()
		r.wantTaken("after the turn that the notice started", "default/implementer")
	})
	t.Run("the architect's session takes no notice", func(t *testing.T) {
		t.Parallel()
		r := offered(t)
		r.outbox.notices = &outboxPublisher{err: notify.ErrRefusedByHolder{Holder: r.architect.Session}}
		r.sendsNotices()
		r.wantTaken("once the notice was refused for good")
		ownTurn(r)
		r.apply()
		r.wantTaken("after the architect's next turn", "default/implementer")
	})
}

func TestAnArchitectWithAHelperAtWorkStillDecidesOnTheDefaultPlan(t *testing.T) {
	t.Parallel()
	asked := func(t *testing.T) *defaultPlanRig {
		r := newDefaultPlanRig(t)
		r.queueReads()
		r.turnStarts()
		r.showPlannerReported()
		r.apply()
		r.sendsNotices()
		return r
	}
	started := func(t *testing.T, r *defaultPlanRig) {
		testwait.Eventually(t, "the daemon to take the default implementer once the helper was done", func() bool {
			return slices.Equal(r.board.takes(), []string{"default/implementer"})
		})
	}
	t.Run("its session reports the helper", func(t *testing.T) {
		t.Parallel()
		r := asked(t)
		r.reportsBackgroundWork(true)
		r.turnEnds()
		r.apply()
		r.wantTaken("while the helper was at work")
		r.turnStarts()
		r.turnEnds()
		r.apply()
		r.wantTaken("after a second turn with no new report")
		r.reportsBackgroundWork(false)
		started(t, r)
	})
	t.Run("its process ended with the helper", func(t *testing.T) {
		t.Parallel()
		r := asked(t)
		r.reportsBackgroundWork(true)
		r.turnEnds()
		r.architect.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: r.architect.Token, Incarnation: "pane-1"}
		r.architect.ProcessEnded = supervise.EndedProcess{At: r.passes(time.Second), Generation: 1, Incarnation: "pane-1"}
		r.putArchitect(supervise.StateIdle)
		r.apply()
		r.wantTaken("after the end of the process", "default/implementer")
	})
	t.Run("its launcher says what still runs", func(t *testing.T) {
		t.Parallel()
		r := asked(t)
		launcher := r.launcherRunsTheArchitect()
		r.turnEnds()
		launcher.ScriptAgentAdmission(r.architect.Token, shimwire.LauncherAdmissionStatus{JobsRunning: true})
		r.apply()
		r.wantTaken("while the helper was at work")
		if !r.w.taskIssues.owesRetry() {
			t.Fatal("the daemon owes no further read of the issue, so it does not ask the launcher again")
		}
		launcher.FailAgentAdmission(errors.New("the launcher did not answer"))
		r.apply()
		r.wantTaken("while the launcher did not answer")
		launcher.FailAgentAdmission(nil)
		launcher.ScriptAgentAdmission(r.architect.Token, shimwire.LauncherAdmissionStatus{})
		r.apply()
		started(t, r)
	})
}

func TestATaskAfterTheArchitectsOwnTaskWaitsForItsDecisionToo(t *testing.T) {
	t.Parallel()
	for _, reversed := range []bool{false, true} {
		t.Run(fmt.Sprintf("definitions reversed %t", reversed), func(t *testing.T) {
			t.Parallel()
			r := newDefaultPlanRig(t)
			r.turnStarts()
			r.showPlannerReported()
			plan := r.defaultPlan()
			plan.Tasks = []dispatch.WorkflowTask{
				{ID: "implementer", Role: "implementer", Type: "implementation", Needs: []string{}},
				{ID: "reviewer", Role: "reviewer", Type: "review", Needs: []string{"implementer"}, Attests: []string{"implementer"}},
				{ID: "planner", Role: "planner", Type: "planning", Needs: []string{"reviewer"}},
				{ID: "acceptance", Role: "acceptance", Agent: "owner", Needs: []string{"planner"}},
				{ID: "tester", Role: "tester", Type: "test", Needs: []string{"acceptance"}, Attests: []string{"implementer"}},
			}
			slots := []dispatch.WorkflowTaskSlot{r.plannerSlot()}
			attempts := []dispatch.WorkflowAttempt{r.plannerAttempt(true)}
			for i, task := range plan.Tasks {
				switch task.ID {
				case "planner":
				case "tester":
					slots = append(slots, dispatch.WorkflowTaskSlot{ID: task.ID, Key: "default/tester", Role: task.Role, Ready: true, ReadinessRevision: 7})
				default:
					done := r.plannerAttempt(true)
					done.ID, done.Task, done.TaskKey = fmt.Sprintf("0f4a1f0d-8d5f-4a5e-9f43-6b1f0c5d7a3%d", i), task.ID, "default/"+task.ID
					done.Definition = task
					attempts = append(attempts, done)
					slots = append(slots, dispatch.WorkflowTaskSlot{ID: task.ID, Key: done.TaskKey, Role: task.Role, TeamRun: r.team, Attempt: done.ID, ReadinessRevision: 7})
				}
			}
			if reversed {
				slices.Reverse(plan.Tasks)
			}
			r.snapshot(plan, slots, attempts...)
			r.apply()
			r.sendsNotices()
			r.wantTold(1)
			r.wantTaken("while the architect still decided")
			r.turnEnds()
			r.apply()
			r.wantTaken("after the architect's turn", "default/tester")
		})
	}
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
			r.queueReads()
			r.turnStarts()
			r.showPlannerReported()
			r.apply()
			r.sendsNotices()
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
