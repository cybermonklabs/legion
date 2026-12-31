package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const taskWithinOfReady = 2 * time.Minute

const (
	readyWorkerTask           = "test"
	readyWorkerAttempt        = "5d1f7c52-8a43-4f0e-9b61-2c7e3a9d4b10"
	readyWorkerRevisedAttempt = "9e2b6a41-3c7d-4b58-a0f2-71d8c5e6b3a9"
)

type readyWorkerRig struct {
	t       *testing.T
	pool    *store.Pool
	st      *store.Store
	records record.Store
	sup     *supervisor
	rt      *fake.Runtime
	runner  *outbox
	machine *supervise.Machine
	conn    *fake.Conn
	token   claim.Token
	issue   record.Issue
	engine  *workflow.Engine
	logs    *syncBuffer

	client   *readyWorkerDispatch
	tasks    *workflowRuntime
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
}

func newReadyWorkerBase(t *testing.T) *readyWorkerRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "U", HandedOver: true}
	putOutboxIssue(t, pool, records, issue)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", issue.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("admit the tree: %v", err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("give the running tree its admission slot: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = st
	sup.deps.ClaimActivity = st.ClaimActivity
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	logs := &syncBuffer{}
	engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories}, jsonLogger(logs), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}).claimDurableState)
	return &readyWorkerRig{t: t, pool: pool, st: st, records: records, sup: sup, rt: rt, issue: issue, engine: engine, logs: logs, conn: fake.NewConn(),
		runner: &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup,
			trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), handlers: []intake.Handler{engine},
			now: func() time.Time { return time.Now().Add(time.Minute) },
			acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			}},
			owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().Add(time.Minute) },
		},
	}
}

func newReadyWorkerRig(t *testing.T) *readyWorkerRig {
	t.Helper()
	ctx := context.Background()
	rig := newReadyWorkerBase(t)
	var run record.Run
	var agent planwords.AgentID
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, err = recordtest.SeedEntry(ctx, tx, rig.records, rig.issue.Key, claim.RoleTester, record.RunEntry{Entry: 1, Task: "Test it."}, time.Time{})
		if err != nil {
			return err
		}
		stored, err := rig.records.Plan(ctx, tx, rig.issue.Key, run.Ref.Generation())
		if err != nil {
			return err
		}
		step, _ := record.StepAt(stored.Steps[run.Ref.Task().String()], run.Ref.Place().TaskPlace())
		agent = step.PlanAgent().ID()
		return nil
	}); err != nil {
		t.Fatalf("seed the tester's entry: %v", err)
	}
	rig.token = run.Claim
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, rig.conn)
	if err := rig.runner.execute(ctx, mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree,
		Role: claim.RoleTester, Claim: run.Claim, Generation: rig.issue.Generation, Entry: 1, Phase: phase.Testing, Task: "Test it.",
		PlanTask: run.Ref.Task().String(), Agent: agent}, time.Now())); err != nil {
		t.Fatalf("start the tester: %v", err)
	}
	machine, found := rig.sup.Machine(rig.token)
	if !found {
		t.Fatalf("the start left no claim for the tester of %s", rig.issue.Key)
	}
	rig.machine = machine
	rig.boot()
	if held := rig.claim().Pending; held == nil || held.Task != "Test it." {
		t.Fatalf("the started tester holds %+v, want the start's task", held)
	}
	return rig
}

type readyWorkerDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	store     *store.Store
	team      string
	placement report.Placement
	retired   []claim.TaskLaunch
}

func (d *readyWorkerDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	l, err := d.store.ReadTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: readyWorkerTask, Attempt: attempt, Launch: number}, d.team)
	if err != nil || binding.TeamRun != d.team || binding.BindingID != l.BindingID || l.EndedAt != nil {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation of launch %d of %s/%s: binding=%+v launch=%+v err=%v",
			number, issue, attempt, binding, l, err)
	}
	return report.Confirmation{Placement: &d.placement}, nil
}

func (d *readyWorkerDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	key := claim.TaskLaunch{Issue: issue, Task: readyWorkerTask, Attempt: attempt, Launch: number}
	l, err := d.store.ReadTaskLaunch(ctx, key, d.team)
	if err != nil || l.EndedAt == nil {
		return report.Retirement{}, fmt.Errorf("retirement of launch %d of %s/%s has no durable end: launch=%+v err=%v", number, issue, attempt, l, err)
	}
	d.retired = append(d.retired, key)
	return report.Retirement{}, nil
}

func readyWorkerAttemptOf(id, team, text string) dispatch.WorkflowAttempt {
	return dispatch.WorkflowAttempt{ID: id, TaskKey: readyWorkerTask, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: readyWorkerTask, Role: string(claim.RoleTester), Agent: string(claim.RoleTester),
			Repository: "acme/widgets", Text: text}}
}

// newTaskReadyWorkerRig starts a native task tester on launch 1 of its task, bound and delivered. The first roster
// pass admits the tester's claim itself (AdmitTaskClaim), so the claim is bound to no epoch of its tree's lifecycle.
// Each configure changes the supervisor's Deps before the tester's machine is made.
func newTaskReadyWorkerRig(t *testing.T, configure ...func(*supervise.Deps)) *readyWorkerRig {
	t.Helper()
	return newTaskReadyWorkerRigOf(t, false, configure...)
}

// newSeededTaskReadyWorkerRig is newTaskReadyWorkerRig whose tester's claim a workflow start seeded before the first
// roster pass: the supervisor admitted it (Store.AdmitClaim), bound to its tree's lifecycle epoch, and the task
// launches that claim (runSelectedTask), as it launches the idle rig's seeded workers.
func newSeededTaskReadyWorkerRig(t *testing.T, configure ...func(*supervise.Deps)) *readyWorkerRig {
	t.Helper()
	return newTaskReadyWorkerRigOf(t, true, configure...)
}

func newTaskReadyWorkerRigOf(t *testing.T, seeded bool, configure ...func(*supervise.Deps)) *readyWorkerRig {
	t.Helper()
	ctx := context.Background()
	rig := newReadyWorkerBase(t)
	rig.token = mustClaimToken(t, rig.issue.Key, claim.RoleTester)
	onTheClaimsStore(rig.sup, rig.st, false)
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = rig.st.HasTaskClaim, rig.st.TaskProcessHeld
	for _, change := range configure {
		change(&rig.sup.deps)
	}
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, rig.conn)
	rig.rt.ScriptPodRepository(rig.token, rig.issue.Repo)
	if seeded {
		seed, err := rig.st.AdmitClaim(ctx, supervise.Claim{Token: rig.token, Project: "legion", Issue: rig.issue.Key, Tree: rig.issue.Tree,
			Role: claim.RoleTester, State: supervise.StateQueued})
		if err != nil || seed.TreeEpoch == 0 {
			t.Fatalf("seed the tester's claim: bound to epoch %d, %v; want a bound epoch", seed.TreeEpoch, err)
		}
	}
	take, err := rig.st.ReserveTaskTake(ctx, rig.issue.Key, readyWorkerTask, 5)
	if err != nil {
		t.Fatalf("reserve the tester's task: %v", err)
	}
	if err := rig.st.RecordTaskTake(ctx, take, readyWorkerAttempt); err != nil {
		t.Fatalf("record the taken task: %v", err)
	}
	rig.client = &readyWorkerDispatch{store: rig.st, team: take.TeamRun,
		placement: report.Placement{Workspace: "issue", PlaceKey: rig.issue.Key, Repository: rig.issue.Repo}}
	rig.tasks = &workflowRuntime{pool: rig.pool, bootStore: rig.st, dispatch: rig.client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: rig.sup}}
	rig.snapshot = dispatch.WorkflowSnapshot{Issue: rig.issue.Key, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{readyWorkerAttemptOf(readyWorkerAttempt, take.TeamRun, "Test it.")}}
	rig.slot = dispatch.WorkflowTaskSlot{Key: readyWorkerTask, TeamRun: take.TeamRun, Attempt: readyWorkerAttempt, LaunchReady: true, ReadinessRevision: 6}

	rig.reconcile("start the tester's first process")
	if l := rig.latest(); l.Launch != 1 || l.Claim != rig.token || l.ProcessGeneration == 0 || rig.starts() != 1 {
		t.Fatalf("the first launch is %+v after %d starts, want launch 1 with the tester's one process", l, rig.starts())
	}
	_, unpin, found, err := rig.sup.MachineOf(ctx, rig.token)
	if err != nil || !found {
		t.Fatalf("load the tester's machine: found=%t err=%v", found, err)
	}
	t.Cleanup(unpin)
	rig.boot()
	rig.given(1)
	return rig
}

func (r *readyWorkerRig) reconcile(stage string) {
	r.t.Helper()
	ctx := context.Background()
	// The roster pass reads the issue's whole workflow, whose task slots hold the tester's (applyTaskSnapshot).
	snapshot := r.snapshot
	if len(snapshot.Tasks) == 0 {
		snapshot.Tasks = []dispatch.WorkflowTaskSlot{r.slot}
	}
	if err := r.tasks.settleTaskDeliveries(ctx, snapshot); err != nil {
		r.t.Fatalf("%s: settle the task deliveries: %v", stage, err)
	}
	if err := r.tasks.launchSelectedTask(ctx, snapshot, r.slot); err != nil {
		r.t.Fatalf("%s: %v", stage, err)
	}
	r.follow()
	if r.machine != nil {
		testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
	}
}

func (r *readyWorkerRig) current() *dispatch.WorkflowAttempt {
	r.t.Helper()
	for i := range r.snapshot.Attempts {
		if r.snapshot.Attempts[i].ID == r.slot.Attempt {
			return &r.snapshot.Attempts[i]
		}
	}
	r.t.Fatalf("the snapshot holds no attempt %s", r.slot.Attempt)
	return nil
}

func (r *readyWorkerRig) latest() store.SavedTaskLaunch {
	r.t.Helper()
	l, found, err := r.st.LatestTaskLaunch(context.Background(), r.issue.Key, readyWorkerTask, r.slot.Attempt)
	if err != nil || !found {
		r.t.Fatalf("read the task's latest launch: found=%t err=%v", found, err)
	}
	return l
}

func (r *readyWorkerRig) starts() int {
	return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))
}

func (r *readyWorkerRig) handle(events ...supervise.Event) {
	r.t.Helper()
	for _, ev := range events {
		if err := r.machine.Handle(context.Background(), ev); err != nil {
			r.t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
}

func (r *readyWorkerRig) given(number uint64) *supervise.Delivery {
	r.t.Helper()
	attempt := r.current()
	for i := range attempt.Launches {
		attempt.Launches[i].Retired = attempt.Launches[i].Number < number
	}
	attempt.Launches = append(attempt.Launches, dispatch.WorkflowLaunch{Number: number, Placement: &r.client.placement})
	r.reconcile(fmt.Sprintf("bind launch %d to the tester's ready process", number))
	var held supervise.Claim
	testwait.Eventually(r.t, fmt.Sprintf("the task of launch %d to be acknowledged", number), func() bool {
		held = r.claim()
		return held.Pending != nil && !held.Pending.DeliveredAt.IsZero()
	})
	if l := r.latest(); l.Launch != number || l.EndedAt != nil || l.ProcessGeneration != held.Generation || l.Session != held.Session ||
		held.Pending.ID != l.BindingID || held.Pending.TaskLaunch == nil || *held.Pending.TaskLaunch != l.TaskLaunch {
		r.t.Fatalf("the tester of session %q at generation %d holds %+v, want the task of launch %d under its binding: %+v",
			held.Session, held.Generation, held.Pending, number, l)
	}
	return held.Pending
}

func (r *readyWorkerRig) workTheLaunch(status string) store.SavedTaskLaunch {
	r.t.Helper()
	l := r.latest()
	pending := r.claim().Pending
	if pending == nil || pending.ID != l.BindingID {
		r.t.Fatalf("the tester holds %+v, want the task of launch %d to work", pending, l.Launch)
	}
	r.handle(
		supervise.StreamTurnStart{Claim: r.token, DeliveryID: pending.ID},
		supervise.StreamTurnEnd{Claim: r.token},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: pending.ID, AgentInvoked: true, Status: status},
	)
	testwait.Eventually(r.t, fmt.Sprintf("the turn's end to leave the task of launch %d owed", l.Launch), func() bool {
		c := r.claim()
		return c.State != supervise.StateWorking && c.Pending != nil && c.Pending.ID == l.BindingID
	})
	r.report()
	return l
}

func (r *readyWorkerRig) reportTheLaunch() {
	r.t.Helper()
	l := r.latest()
	r.current().Report = &report.Receipt{ID: "report-" + l.BindingID, Issue: r.issue.Key, Run: l.Attempt, Launch: l.Launch,
		Session: l.Session, Status: report.Accepted}
	r.reconcile("settle the reported task")
	if held := r.claim().Pending; held != nil {
		r.t.Fatalf("after its report the tester holds %+v, want the reported task settled", held)
	}
}

func (r *readyWorkerRig) retireNotice() {
	r.t.Helper()
	notice := r.claim().Pending
	if notice == nil || notice.TaskLaunch != nil {
		return
	}
	if !notice.Relaunch() {
		r.t.Fatalf("the relaunched tester holds %+v, want no delivery but its relaunch notice or a task", notice)
	}
	testwait.Eventually(r.t, "the new process to be sent the notice of its relaunch", func() bool {
		return slices.ContainsFunc(r.conn.Prompts(), func(p fake.Prompt) bool { return p.DeliveryID == notice.ID })
	})
	r.handle(
		supervise.StreamTurnStart{Claim: r.token, DeliveryID: notice.ID},
		supervise.StreamTurnEnd{Claim: r.token},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: notice.ID, AgentInvoked: true, Status: "completed"},
	)
	testwait.Eventually(r.t, "the notice of the relaunch to retire", func() bool { return r.claim().Pending == nil })
}

func (r *readyWorkerRig) taskComeBack(displaced bool, session string) (ended, next store.SavedTaskLaunch) {
	r.t.Helper()
	ended = r.latest()
	r.observe(runtime.Gone, displaced)
	r.reconcile("retire the ended launch and start the next")
	next = r.latest()
	if next.Launch != ended.Launch+1 || next.Claim != r.token || next.ProcessGeneration <= ended.ProcessGeneration ||
		!slices.Contains(r.client.retired, ended.TaskLaunch) {
		r.t.Fatalf("after the come-back the launch is %+v and the retired launches %v, want launch %d with a new process and launch %d retired",
			next, r.client.retired, ended.Launch+1, ended.Launch)
	}
	r.bootSession(session)
	r.retireNotice()
	r.given(next.Launch)
	return ended, r.latest()
}

func (r *readyWorkerRig) outboxText() string {
	r.t.Helper()
	rows, err := r.pool.Query(context.Background(), "select kind, payload::text from outbox where "+notStateRows+" order by id")
	if err != nil {
		r.t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	var text []string
	for rows.Next() {
		var kind, payload string
		if err := rows.Scan(&kind, &payload); err != nil {
			r.t.Fatalf("read an outbox row: %v", err)
		}
		text = append(text, kind+" "+payload)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the outbox: %v", err)
	}
	return fmt.Sprint(text)
}

func (r *readyWorkerRig) rowsBesideExecutionEnd(ended claim.TaskLaunch) int {
	r.t.Helper()
	var rows int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where `+notStateRows+`
		and not (kind = $1 and payload->>'attempt' = $2 and (payload->>'launch')::bigint = $3)`,
		string(record.OutboxKindTaskLaunchExecution), ended.Attempt, int64(ended.Launch)).Scan(&rows); err != nil {
		r.t.Fatalf("count the outbox rows: %v", err)
	}
	return rows
}

var taskComeBacks = map[string]bool{
	"a relaunch after a death":         false,
	"a resume after a pod replacement": true,
}

func (r *readyWorkerRig) boot() { r.bootSession("ses-tester") }

func (r *readyWorkerRig) bootSession(session string) {
	r.t.Helper()
	ctx := context.Background()
	r.follow()
	generation := r.claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: r.token, Generation: generation},
		supervise.RequestRegister{Claim: r.token, Generation: generation, Session: session, SessionFile: "/tmp/tester.jsonl"},
		supervise.RequestReady{Claim: r.token, Generation: generation, Session: session},
	} {
		if err := r.machine.Handle(ctx, ev); err != nil {
			r.t.Fatalf("boot the tester: handle %T: %v", ev, err)
		}
	}
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
}

func (r *readyWorkerRig) workTheTask() { r.workTheTaskWithStatus("completed") }

func (r *readyWorkerRig) workTheTaskWithStatus(status string) {
	r.t.Helper()
	ctx := context.Background()
	pending := r.claim().Pending
	if pending == nil {
		r.t.Fatal("the tester holds no task to work")
	}
	for _, ev := range []supervise.Event{
		supervise.StreamTurnStart{Claim: r.token},
		supervise.StreamTurnEnd{Claim: r.token},
		supervise.StreamPromptResult{Claim: r.token, DeliveryID: pending.ID, AgentInvoked: true, Status: status},
	} {
		if err := r.machine.Handle(ctx, ev); err != nil {
			r.t.Fatalf("work the task: handle %T: %v", ev, err)
		}
	}
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
	if held := r.claim().Pending; held != nil {
		r.t.Fatalf("after its turn the tester still holds %+v, want the task retired with the turn", held)
	}
	r.report()
}

func (r *readyWorkerRig) report(kinds ...string) {
	r.t.Helper()
	putActivity(r.t, r.st, r.token, r.claim().Generation, kinds...)
}

func putActivity(t *testing.T, st *store.Store, token claim.Token, launch uint64, kinds ...string) {
	t.Helper()
	known, err := st.PutClaimActivity(context.Background(), token, launch, claim.SessionActivity{
		At: time.Now(), BackgroundWork: claim.BackgroundWork{Running: len(kinds) > 0, Kinds: kinds}})
	if err != nil || !known {
		t.Fatalf("report the activity of %s: known=%v, %v", token, known, err)
	}
}

func (r *readyWorkerRig) run() {
	r.t.Helper()
	if err := r.runner.RunOnce(context.Background()); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
	r.follow()
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
}

func (r *readyWorkerRig) follow() {
	if machine, found := r.sup.Machine(r.token); found {
		r.machine = machine
	}
}

func (r *readyWorkerRig) claim() supervise.Claim {
	r.follow()
	return r.machine.Claim()
}

func (r *readyWorkerRig) noCompletedPhase() {
	r.t.Helper()
	stored, found, err := r.st.ReadClaim(context.Background(), r.token)
	if err != nil || !found {
		r.t.Fatalf("read the tester's claim: found %v, error %v", found, err)
	}
	if stored.CompletedPhase.Session != "" || r.claim().CompletedPhase.Session != "" {
		r.t.Fatalf("the tester has completion records in store %+v and memory %+v, want neither",
			stored.CompletedPhase, r.claim().CompletedPhase)
	}
}

func (r *readyWorkerRig) gaveNoTask(reason string) {
	r.t.Helper()
	launch := r.claim().Generation
	lines := linesOf(r.t, r.logs, workflow.ReadyNoTaskLine)
	for _, line := range lines {
		if line["reason"] == reason && line["launch"] == float64(launch) {
			return
		}
	}
	r.t.Fatalf("the ready of launch %d logged no line %q with reason %q; its lines of that message: %v",
		launch, workflow.ReadyNoTaskLine, reason, lines)
}

func (r *readyWorkerRig) relaunched() int { return len(resumesOf(r.rt, r.token)) }

func (r *readyWorkerRig) observe(kind runtime.ObservationKind, displaced bool) {
	r.t.Helper()
	if err := r.machine.Handle(context.Background(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *r.claim().Locator, Kind: kind, Displaced: displaced, At: time.Now()}}); err != nil {
		r.t.Fatalf("observe the tester's process as %s: %v", kind, err)
	}
	testwait.Returns(r.t, "the tester's machine's decisions in flight to end", r.machine.Wait)
}

var comeBacks = map[string]func(*readyWorkerRig){
	"a relaunch after a death": func(r *readyWorkerRig) {
		r.t.Helper()
		r.observe(runtime.Gone, false)
		r.boot()
	},
	"a resume after a pod replacement": func(r *readyWorkerRig) {
		r.t.Helper()
		r.observe(runtime.Gone, true)
		r.boot()
	},
}

func TestACompletedPhaseTaskIsNotRepeatedOnTheSameSession(t *testing.T) {
	t.Parallel()
	for name, displaced := range taskComeBacks {
		t.Run(name, func(t *testing.T) {
			rig := newTaskReadyWorkerRig(t)
			rig.workTheLaunch("completed")
			rig.reportTheLaunch()
			if rows := outboxRows(t, rig.pool); rows != 0 {
				t.Fatalf("the tester that worked its task was queued %d outbox rows, want none before it comes back", rows)
			}
			prompts, starts := len(rig.conn.Prompts()), rig.starts()

			rig.observe(runtime.Gone, displaced)
			rig.reconcile("the pass after the reported tester's process ended")
			rig.run()

			if l, got := rig.latest(), rig.starts(); l.Launch != 1 || got != starts {
				t.Fatalf("after the come-back the latest launch is %d and the tester was started %d times, want launch 1 and %d starts: the reported task owes nothing",
					l.Launch, got, starts)
			}
			if held := rig.claim().Pending; held != nil {
				t.Fatalf("after the come-back the tester holds %+v, want no repeated task", held)
			}
			if got := len(rig.conn.Prompts()); got != prompts {
				t.Fatalf("the tester received %d prompts, want %d without a repeated task", got, prompts)
			}
		})
	}
}

func TestEveryComeBackDeliversOwedWorkWithinTwoMinutes(t *testing.T) {
	t.Parallel()
	for name, displaced := range taskComeBacks {
		t.Run(name, func(t *testing.T) {
			rig := newTaskReadyWorkerRig(t)
			rig.workTheLaunch("")
			_, next := rig.taskComeBack(displaced, "ses-tester")
			got := rig.claim()
			if got.Pending == nil || got.Pending.ID != next.BindingID || got.Pending.DeliveredAt.IsZero() || got.LastReady.IsZero() {
				t.Fatalf("the returned worker has ready %v and pending %+v, want its acknowledged owed task under launch %d", got.LastReady, got.Pending, next.Launch)
			}
			if elapsed := got.Pending.DeliveredAt.Sub(got.LastReady); elapsed < 0 || elapsed > taskWithinOfReady {
				t.Fatalf("the task was acknowledged %s after ready, want within %s", elapsed, taskWithinOfReady)
			}
		})
	}
}

func TestAComeBackWithATaskStillPendingGivesNoSecondCopy(t *testing.T) {
	t.Parallel()
	for name, displaced := range taskComeBacks {
		t.Run(name, func(t *testing.T) {
			rig := newTaskReadyWorkerRig(t)
			if rows := outboxRows(t, rig.pool); rows != 0 {
				t.Fatalf("the first ready of a tester that holds its task left %d outbox rows, want none", rows)
			}

			first, second := rig.taskComeBack(displaced, "ses-tester")

			if rows, relaunched := rig.rowsBesideExecutionEnd(first.TaskLaunch), rig.relaunched(); rows != 0 || relaunched != 1 {
				t.Fatalf("the come-back of a tester that holds its task relaunched the session %d times and left %d outbox rows beside launch %d's execution end, want one relaunch and no other row: %s",
					relaunched, rows, first.Launch, rig.outboxText())
			}
			var given []string
			for _, prompt := range rig.conn.Prompts() {
				if strings.Contains(prompt.Message, "Test it.") {
					given = append(given, prompt.DeliveryID)
				}
			}
			if want := []string{first.BindingID, second.BindingID}; !slices.Equal(given, want) {
				t.Fatalf("the task was sent under %v, want once to each launch, under %v: %+v", given, want, rig.conn.Prompts())
			}
			rig.gaveNoTask(workflow.ReadyNoTaskTaskSynchronized)
		})
	}
}

func TestAReplacementWithAMissingSessionReceivesThePhaseTask(t *testing.T) {
	t.Parallel()
	rig := newTaskReadyWorkerRig(t)
	rig.workTheLaunch("completed")
	prompts := len(rig.conn.Prompts())
	rig.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	_, next := rig.taskComeBack(true, "ses-replacement")
	if held := rig.claim(); held.Session != "ses-replacement" || next.Session != "ses-replacement" {
		t.Fatalf("the replacement is session %q and launch %d records session %q, want both the replacement session", held.Session, next.Launch, next.Session)
	}
	if got := len(rig.conn.Prompts()); got <= prompts {
		t.Fatalf("the replacement received no task: %d prompts before and %d after", prompts, got)
	}
}

func TestAnInterruptedPhaseTaskIsDeliveredAfterReplacement(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	ctx := context.Background()
	pending := rig.claim().Pending
	if err := rig.machine.Handle(ctx, supervise.StreamTurnStart{Claim: rig.token}); err != nil {
		t.Fatalf("start the task's turn: %v", err)
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	before := len(rig.conn.Prompts())
	comeBacks["a resume after a pod replacement"](rig)
	rig.run()
	rig.noCompletedPhase()
	if held := rig.claim().Pending; held == nil || held.Task != pending.Task || !held.Interrupted {
		t.Fatalf("after replacement the claim holds %+v, want interrupted task %q", held, pending.Task)
	}
	if got := len(rig.conn.Prompts()); got <= before {
		t.Fatalf("the interrupted task was not redelivered: %d prompts before and %d after", before, got)
	}
}

func TestAProviderErrorKeepsAndRedeliversThePhaseTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	ctx := context.Background()
	pending := rig.claim().Pending
	for _, event := range []supervise.Event{
		supervise.StreamTurnStart{Claim: rig.token},
		supervise.StreamTurnEnd{Claim: rig.token},
		supervise.StreamPromptResult{Claim: rig.token, DeliveryID: pending.ID, AgentInvoked: true, Status: "completed", Error: "overloaded_error", HTTPStatus: 529},
	} {
		if err := rig.machine.Handle(ctx, event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	rig.noCompletedPhase()
	held := rig.claim().Pending
	if held == nil || held.Task != pending.Task || held.ProviderErrorRetries != 1 {
		t.Fatalf("after the provider error the claim holds %+v, want the phase task waiting for retry", held)
	}
	before := len(rig.conn.Prompts())
	clock := rig.sup.deps.Clock.(*hourClock)
	now := clock.Now()
	var due time.Time
	clock.mu.Lock()
	for _, timer := range clock.timers {
		if !timer.stopped && timer.due.After(now.Add(20*time.Second)) && timer.due.Before(now.Add(40*time.Second)) {
			due = timer.due
			break
		}
	}
	clock.mu.Unlock()
	if due.IsZero() {
		t.Fatal("the provider error armed no retry timer")
	}
	clock.passTheHold(due)
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	if got := len(rig.conn.Prompts()); got <= before {
		t.Fatalf("the provider-error task was not redelivered: %d prompts before and %d after", before, got)
	}
}

func TestANewerPhaseEntryIsDeliveredAfterACompletedTask(t *testing.T) {
	t.Parallel()
	rig := newTaskReadyWorkerRig(t)
	rig.workTheLaunch("completed")
	rig.reportTheLaunch()
	const newTask = "Test the revised entry."
	rig.current().Current = false
	revised := readyWorkerAttemptOf(readyWorkerRevisedAttempt, rig.slot.TeamRun, newTask)
	revised.Previous = readyWorkerAttempt
	rig.snapshot.Attempts = append(rig.snapshot.Attempts, revised)
	rig.slot.Attempt = readyWorkerRevisedAttempt
	before, starts := len(rig.conn.Prompts()), rig.starts()
	rig.observe(runtime.Gone, false)
	rig.reconcile("start the tester for the revised attempt")
	if l := rig.latest(); l.Launch != 1 || l.ProcessGeneration == 0 || rig.starts() != starts+1 {
		t.Fatalf("the revised attempt's launch is %+v after %d starts, want launch 1 with one new process", l, rig.starts()-starts)
	}
	rig.boot()
	rig.retireNotice()
	held := rig.given(1)
	rig.noCompletedPhase()
	if !strings.Contains(held.Task, newTask) || held.TaskLaunch.Attempt != readyWorkerRevisedAttempt {
		t.Fatalf("the tester holds %+v, want the revised attempt's task", held)
	}
	if got := len(rig.conn.Prompts()); got <= before {
		t.Fatalf("the revised task was not delivered: %d prompts before and %d after", before, got)
	}
}

// A plan version that changes the running task moves the task's readiness revision and leaves
// its attempt as granted: the working process keeps its launch and the brief it was given, and
// the task's next attempt brings the changed definition.
func TestAPlanEditOfTheRunningTaskStartsNoSecondProcess(t *testing.T) {
	t.Parallel()
	rig := newTaskReadyWorkerRig(t)
	const editedTask = "Test it, and test its manual."
	edited := readyWorkerAttemptOf(readyWorkerRevisedAttempt, rig.slot.TeamRun, editedTask)
	changed := edited.Definition
	changed.BlockID = readyWorkerTask
	rig.snapshot.Plan = &dispatch.WorkflowPlan{ID: "selected", Generation: 1, Source: "owner", Tasks: []dispatch.WorkflowTask{changed}}
	rig.slot.ReadinessRevision++
	working, prompts, starts := rig.latest(), len(rig.conn.Prompts()), rig.starts()

	rig.reconcile("read the edited plan while the tester works")

	if l := rig.latest(); l.Launch != working.Launch || l.BindingID != working.BindingID || l.EndedAt != nil || rig.starts() != starts {
		t.Fatalf("after the edit the latest launch is %+v after %d more starts, want launch %d under binding %s still open and no start",
			l, rig.starts()-starts, working.Launch, working.BindingID)
	}
	if held := rig.claim().Pending; held == nil || held.ID != working.BindingID || strings.Contains(held.Task, editedTask) {
		t.Fatalf("after the edit the tester holds %+v, want the task of launch %d as it was granted", held, working.Launch)
	}
	if got := len(rig.conn.Prompts()); got != prompts {
		t.Fatalf("the edit sent the tester %d prompts, want none", got-prompts)
	}

	rig.workTheLaunch("completed")
	rig.reportTheLaunch()
	rig.current().Current = false
	edited.Previous = readyWorkerAttempt
	rig.snapshot.Attempts = append(rig.snapshot.Attempts, edited)
	rig.slot.Attempt = readyWorkerRevisedAttempt
	rig.observe(runtime.Gone, false)
	rig.reconcile("start the tester for the next attempt")
	rig.boot()
	rig.retireNotice()
	if held := rig.given(1); !strings.Contains(held.Task, editedTask) || held.TaskLaunch.Attempt != readyWorkerRevisedAttempt {
		t.Fatalf("the next attempt's tester holds %+v, want the edited task of attempt %s", held, readyWorkerRevisedAttempt)
	}
}

func bootAfterTask(t *testing.T, reported, missing, legacy bool) (rig *readyWorkerRig, prompts, starts int) {
	t.Helper()
	rig = newTaskReadyWorkerRig(t)
	ctx := context.Background()
	rig.workTheLaunch("completed")
	if reported {
		rig.reportTheLaunch()
	}
	rig.handle(supervise.RequestEnd{Claim: rig.token})
	if legacy {
		tag, err := rig.pool.Exec(ctx, `update claims set completed_phase_session = 'ses-tester', completed_phase_generation = 1,
			completed_phase_name = 'testing', completed_phase_task = 'default', completed_phase_entry = 1, completed_phase_revision = 0
			where token = $1`, string(rig.token))
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("give the tester a legacy completion: rows %d, error %v", tag.RowsAffected(), err)
		}
	}
	saved, found, err := rig.st.ReadClaim(ctx, rig.token)
	if err != nil || !found || saved.State != supervise.StateQueued {
		t.Fatalf("stored claim = %+v, found %v, err %v; want the suspended tester", saved, found, err)
	}
	rig.restart(saved)
	if missing {
		rig.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	}
	prompts, starts = len(rig.conn.Prompts()), rig.starts()
	if _, err := intake.ApplyFact(ctx, rig.pool, "daemon", "resume-proof-boot", intake.DaemonBooted{Boot: 1}, rig.engine); err != nil {
		t.Fatalf("apply the daemon boot: %v", err)
	}
	rig.run()
	rig.reconcile("the boot's pass over the tester's task")
	return rig, prompts, starts
}

func (r *readyWorkerRig) restart(saved supervise.Claim) {
	r.t.Helper()
	ctx := context.Background()
	r.sup.stop()
	sup, _ := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	sup.deps.Runtime = r.rt
	onTheClaimsStore(sup, r.st, false)
	sup.deps.ClaimActivity = r.st.ClaimActivity
	sup.deps.TaskClaim, sup.deps.TaskProcessHeld = r.st.HasTaskClaim, r.st.TaskProcessHeld
	sup.deps.StepStands = (&workflowRuntime{pool: r.pool, records: r.records}).stepStands
	sup.deps.Conns.(*fake.Conns).Register(r.token, r.conn)
	sup.OnDurableState((&workflowRuntime{pool: r.pool, records: r.records, handlers: []intake.Handler{r.engine}, log: quietLogger()}).claimDurableState)
	if _, err := sup.restore(ctx, []supervise.Claim{saved}); err != nil {
		r.t.Fatalf("restore the tester: %v", err)
	}
	r.sup, r.runner.supervisor, r.tasks.outbox.supervisor = sup, sup, sup
	_, unpin, found, err := sup.MachineOf(ctx, r.token)
	if err != nil || !found {
		r.t.Fatalf("load the restored tester: found=%t err=%v", found, err)
	}
	r.t.Cleanup(unpin)
	r.machine, _ = sup.Machine(r.token)
}

func TestDaemonBootRestoresTheWorkerWithoutRepeatingItsCompletedTask(t *testing.T) {
	t.Parallel()
	rig, prompts, starts := bootAfterTask(t, true, false, false)
	held := rig.claim()
	if held.State != supervise.StateQueued || held.Session != "ses-tester" || held.Pending != nil {
		t.Fatalf("the restored tester is %s in session %q holding %+v, want it queued in its session with no repeated task", held.State, held.Session, held.Pending)
	}
	if l, got := rig.latest(), rig.starts(); l.Launch != 1 || got != starts {
		t.Fatalf("daemon boot left launch %d and started the tester %d times, want launch 1 and no start", l.Launch, got-starts)
	}
	if got := len(rig.conn.Prompts()); got != prompts {
		t.Fatalf("daemon boot sent %d prompts, want %d without a repeated task", got, prompts)
	}
}

func TestDaemonBootDeliversWorkWhenTheSavedSessionIsMissing(t *testing.T) {
	t.Parallel()
	rig, prompts, starts := bootAfterTask(t, false, true, false)
	if l := rig.latest(); l.Launch != 2 || l.ProcessGeneration == 0 || rig.starts() <= starts {
		t.Fatalf("daemon boot left launch %+v after %d starts, want launch 2 with a new process for the owed task", l, rig.starts()-starts)
	}
	rig.bootSession("ses-boot-replacement")
	rig.retireNotice()
	rig.given(2)
	if held := rig.claim(); held.Session != "ses-boot-replacement" {
		t.Fatalf("the owed task went to session %q, want the replacement session", held.Session)
	}
	if got := len(rig.conn.Prompts()); got <= prompts {
		t.Fatalf("the replacement received no task after boot: %d prompts before and %d after", prompts, got)
	}
}

func TestDaemonBootRecoversACompletionWithNoWorkRevision(t *testing.T) {
	t.Parallel()
	rig, prompts, starts := bootAfterTask(t, false, false, true)
	if l := rig.latest(); l.Launch != 2 || l.ProcessGeneration == 0 || rig.starts() <= starts {
		t.Fatalf("daemon boot left launch %+v after %d starts, want launch 2 with a new process for the owed task", l, rig.starts()-starts)
	}
	rig.boot()
	rig.retireNotice()
	rig.given(2)
	if got := len(rig.conn.Prompts()); got <= prompts {
		t.Fatalf("the legacy completion suppressed the task: %d prompts before and %d after", prompts, got)
	}
}

func TestAPromptThatRanNoTurnKeepsItsPhaseTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	before := len(rig.conn.Prompts())
	pending := rig.claim().Pending
	if err := rig.machine.Handle(context.Background(), supervise.StreamPromptResult{
		Claim: rig.token, DeliveryID: pending.ID, Status: "completed", Outcome: runtime.OutcomeNoTurnRun,
	}); err != nil {
		t.Fatalf("report the prompt that ran no turn: %v", err)
	}
	testwait.Returns(t, "the tester's machine's decisions in flight to end", rig.machine.Wait)
	rig.noCompletedPhase()
	comeBacks["a relaunch after a death"](rig)
	rig.run()
	if held := rig.claim().Pending; held == nil || held.Task != pending.Task {
		t.Fatalf("the claim holds %+v, want the phase task that ran no turn", held)
	}
	if got := len(rig.conn.Prompts()); got <= before {
		t.Fatalf("the phase task was not delivered after no turn: %d prompts before and %d after", before, got)
	}
}

func TestAnUnprovenResultDoesNotSuppressTheNextPhaseTask(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"aborted", "error", ""} {
		t.Run(status, func(t *testing.T) {
			rig := newTaskReadyWorkerRig(t)
			rig.workTheLaunch(status)
			rig.noCompletedPhase()
			before := len(rig.conn.Prompts())
			rig.taskComeBack(false, "ses-tester")
			if got := len(rig.conn.Prompts()); got <= before {
				t.Fatalf("after %q the task was not delivered: %d prompts before and %d after", status, before, got)
			}
		})
	}
}
