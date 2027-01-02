package daemon

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const reportedTaskReserveStatement = "from task_agent_launches where issue = $1 and attempt = $2::uuid and team_run = $3::uuid order by launch desc limit 1 for update"

type reportedTaskReserves struct {
	*sqlcheck.Tracer
	calls atomic.Int64
}

func (r *reportedTaskReserves) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, reportedTaskReserveStatement) {
		r.calls.Add(1)
	}
	return r.Tracer.TraceQueryStart(ctx, conn, data)
}

const reportedTaskRepository = "acme/widgets"

type reportedTaskDispatch struct {
	taskConfirmationTestClient
	mu    sync.Mutex
	asked []string
}

func (c *reportedTaskDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	c.asked = append(c.asked, fmt.Sprintf("%s/%s/%d/%s", issue, attempt, number, binding.BindingID))
	c.mu.Unlock()
	return c.taskConfirmationTestClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
}

func (c *reportedTaskDispatch) confirmationsAsked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.asked...)
}

type reportedTaskRig struct {
	t        *testing.T
	ctx      context.Context
	st       *store.Store
	r        *issueRig
	sup      *supervisor
	client   *reportedTaskDispatch
	w        *workflowRuntime
	worker   claim.Token
	machine  *supervise.Machine
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
	launch   store.SavedTaskLaunch
	reserves *reportedTaskReserves
}

func newReportedTaskRig(t *testing.T) *reportedTaskRig {
	t.Helper()
	ctx := t.Context()
	reserves := &reportedTaskReserves{Tracer: sqlcheck.Process}
	st, err := store.OpenGated(context.Background(), taskCustodyTestStore(t).Pool().Config().ConnString(), pg.Gate{}, reserves)
	if err != nil {
		t.Fatalf("open the counted store on the test database: %v", err)
	}
	testpg.ForProject(st.Pool())
	t.Cleanup(st.Close)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim = st.HasTaskClaim
	worker, err := claim.NewToken(r.project, custodyTestIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	machine, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleArchitect, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	r.conns.Register(worker, fake.NewConn())
	r.rt.ScriptPodRepository(worker, reportedTaskRepository)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(worker, machine)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &reportedTaskDispatch{taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
	rig := &reportedTaskRig{t: t, ctx: ctx, st: st, r: r, sup: r.sup, client: client, worker: worker, machine: machine, reserves: reserves,
		snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Repository: new(reportedTaskRepository), Open: true,
			Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
				Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner", Repository: reportedTaskRepository}, Current: true}}},
		slot: dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}}
	rig.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	if err := rig.w.launchSelectedTask(ctx, rig.snapshot, rig.slot); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the worker's machine to settle the launch", machine.Wait)
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
	if err != nil || !found || launch.Launch != 1 || launch.Claim != worker || launch.Session == "" || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		t.Fatalf("premise: launch 1 was not bound to the ready worker: %+v, found %t, %v", launch, found, err)
	}
	rig.launch = launch
	rig.wantOneLaunch("the launch")
	return rig
}

func (rig *reportedTaskRig) handle(ev supervise.Event) {
	rig.t.Helper()
	if err := rig.machine.Handle(rig.ctx, ev); err != nil {
		rig.t.Fatalf("handle %T: %v", ev, err)
	}
	testwait.Returns(rig.t, fmt.Sprintf("the worker's machine to settle %T", ev), rig.machine.Wait)
}

func (rig *reportedTaskRig) restart() {
	rig.t.Helper()
	t, ctx := rig.t, rig.ctx
	saved, found, err := rig.st.ReadClaim(ctx, rig.worker)
	if err != nil || !found {
		t.Fatalf("premise: before the restart the store holds the worker's claim %t (%v), want it", found, err)
	}
	rig.sup.stop()
	conns := fake.NewConns()
	sup := newSupervisor(context.Background(), rig.st, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = rig.sup.deps
	sup.deps.Conns = conns
	t.Cleanup(sup.stop)
	if _, err := sup.restore(ctx, []supervise.Claim{saved}); err != nil {
		t.Fatalf("restore the worker's claim: %v", err)
	}
	m, held := sup.Machine(rig.worker)
	if !held {
		t.Fatal("the restarted daemon holds no machine for the worker")
	}
	rig.sup, rig.machine = sup, m
	rig.w.outbox = &outbox{supervisor: sup}
	conns.Register(rig.worker, fake.NewConn())
	rig.handle(supervise.StreamHello{Claim: rig.worker, Generation: saved.Generation})
	if c := rig.machine.Claim(); c.State != supervise.StateIdle {
		t.Fatalf("premise: after the worker reconnected the second daemon holds it %s, want idle", c.State)
	}
}

func (rig *reportedTaskRig) readAgain(when string) {
	rig.t.Helper()
	if err := rig.w.launchSelectedTask(rig.ctx, rig.snapshot, rig.slot); err != nil {
		rig.t.Fatalf("the roster pass %s: %v", when, err)
	}
	testwait.Returns(rig.t, "the worker's machine to settle the roster pass", rig.machine.Wait)
	rig.wantOneLaunch("the roster pass " + when)
}

func (rig *reportedTaskRig) wantOneLaunch(after string) {
	rig.t.Helper()
	rows, err := rig.st.TaskLaunches(rig.ctx, custodyTestIssue, "build")
	if err != nil {
		rig.t.Fatal(err)
	}
	if len(rows) != 1 {
		rig.t.Fatalf("after %s the task has %d launches %+v, want only launch 1", after, len(rows), rows)
	}
	got := rows[0]
	if got.Attempt != rig.launch.Attempt || got.Launch != 1 || got.BindingID != rig.launch.BindingID || got.Claim != rig.worker ||
		got.Session != rig.launch.Session || got.ProcessGeneration != rig.launch.ProcessGeneration {
		rig.t.Fatalf("after %s launch 1 is %+v, want the launch that the worker reported, %+v", after, got, rig.launch)
	}
	if calls := rig.reserves.calls.Load(); calls != 1 {
		rig.t.Fatalf("after %s the daemon reserved a launch %d times, want once", after, calls)
	}
	if asked := rig.client.confirmationsAsked(); len(asked) != 1 {
		rig.t.Fatalf("after %s the daemon asked Dispatch for the confirmations %v, want only the first", after, asked)
	}
}

func TestAReportedTaskIsLaunchedOnce(t *testing.T) {
	t.Parallel()
	for _, restarts := range []bool{false, true} {
		t.Run(map[bool]string{false: "in the same daemon", true: "across a restart"}[restarts], func(t *testing.T) {
			t.Parallel()
			rig := newReportedTaskRig(t)
			rig.handle(supervise.StreamTurnStart{Claim: rig.worker})
			rig.snapshot.Attempts[0].Report = &report.Receipt{ID: "5b8f6d0e-2c1a-4f3e-9d7b-1a2b3c4d5e6f", Issue: custodyTestIssue, Run: rig.launch.Attempt,
				Launch: rig.launch.Launch, Session: rig.launch.Session, Status: report.Accepted}
			rig.readAgain("in the turn that reported")
			if restarts {
				rig.restart()
			} else {
				rig.handle(supervise.StreamTurnEnd{Claim: rig.worker})
			}
			rig.readAgain("after the turn that reported")
			rig.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if err := rig.machine.StopTaskProcess(rig.ctx, rig.launch.ProcessGeneration); err != nil {
				t.Fatal(err)
			}
			testwait.Returns(t, "the worker's machine to settle the process end", rig.machine.Wait)
			rig.readAgain("after the worker's process ended")
		})
	}
}
