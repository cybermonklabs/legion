package daemon

// The sentence a relaunched process is told of what the last let-go of its process ended
// (dispatch://INFRA-3276 R3), end to end over the real supervision, the real workflow and a real
// Postgres, with a faked runtime: a root architect relaunched holding a task and holding none,
// either one's catch-up, and the catch-up of one whose relaunch also lost its session; the
// daemon-launched controller's start message; a phase worker's resume task behind the daemon's
// own delivery of the sentence; and the phase task the operator's retry gives a phase worker the
// operator stopped in its task's turn.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// relaunchDeliveryPrefix starts the id of the daemon's own delivery of a relaunch's sentence
// (supervise's relaunchTaskPrefix), for the checks that read an id on its own, as a prompt the
// shim was sent carries it; a check of a delivery asks it (supervise.Delivery.Relaunch).
const relaunchDeliveryPrefix = "relaunch:"

// rootArchitectRig is a tree's root architect as the daemon runs one: its root in the workflow,
// its claim started by the outbox's start row and supervised over a real Postgres, its ready
// applied to the real workflow (workflowRuntime.terminal), whose catch-up is queued in the outbox,
// and its session's activity report read from the store as the daemon reads it
// (supervise.Deps.ClaimActivity). rt is the faked runtime the claim's processes run on.
type rootArchitectRig struct {
	t       *testing.T
	pool    *store.Pool
	st      *store.Store
	rt      *fake.Runtime
	machine *supervise.Machine
	tasks   *rigTasks
	token   claim.Token
}

// newRootArchitectRig starts the root architect of a running tree and brings its agent to ready.
func newRootArchitectRig(t *testing.T) *rootArchitectRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}
	putOutboxIssue(t, pool, records, root)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("admit the tree: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = st
	sup.deps.ClaimActivity = st.ClaimActivity
	engine := workflow.New(records, workflow.Config{Project: root.Project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup,
		trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), handlers: []intake.Handler{engine},
		now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	rig := &rootArchitectRig{t: t, pool: pool, st: st, rt: rt, token: mustClaimToken(t, root.Key, claim.RoleArchitect), tasks: tasksOf(sup)}
	sup.deps.Conns.(*fake.Conns).Register(rig.token, fake.NewConn())
	if err := runner.execute(ctx, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree,
		Role: claim.RoleArchitect, Generation: root.Generation}, time.Now())); err != nil {
		t.Fatalf("start the root architect: %v", err)
	}
	machine, found := sup.Machine(rig.token)
	if !found {
		t.Fatalf("the start left no claim for the architect of %s", root.Key)
	}
	rig.machine = machine
	rig.boot()
	return rig
}

func (r *rootArchitectRig) claim() supervise.Claim { return r.machine.Claim() }

// handle hands the machine its events in order and waits for what they set going.
func (r *rootArchitectRig) handle(events ...supervise.Event) {
	r.t.Helper()
	handleAll(r.t, r.machine, events...)
}

// handleAll hands m its events in order and waits for what they set going.
func handleAll(t *testing.T, m *supervise.Machine, events ...supervise.Event) {
	t.Helper()
	for _, ev := range events {
		if err := m.Handle(context.Background(), ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
}

// boot drives the launched process through its shim's hello, its agent's registration and its
// ready, at the generation the claim is launching.
func (r *rootArchitectRig) boot() {
	r.t.Helper()
	generation := r.claim().Generation
	r.handle(supervise.StreamHello{Claim: r.token, Generation: generation},
		supervise.RequestRegister{Claim: r.token, Generation: generation, Session: "ses-architect", SessionFile: "/tmp/architect.jsonl"},
		supervise.RequestReady{Claim: r.token, Generation: generation, Session: "ses-architect"})
}

// report is the architect's session reporting a goal-red-team subagent running, through the
// store's own write onto the launch it runs now (putActivity).
func (r *rootArchitectRig) report() {
	r.t.Helper()
	putActivity(r.t, r.st, r.token, r.claim().Generation, "subagent")
}

// dies is the runtime finding the architect's process gone, and the relaunch that follows it
// booting the new process to ready. It returns the runtime's account of the death.
func (r *rootArchitectRig) dies() string {
	r.t.Helper()
	observation := runtime.Observation{Locator: *r.claim().Locator, Kind: runtime.Gone, At: time.Now(),
		Detail: "pod legion-legion-208 (uid 8a1f) ended: the node was drained"}
	r.handle(supervise.RuntimeObservation{Observation: observation})
	r.boot()
	return string(observation.Kind) + ": " + observation.Detail
}

// lastTask is the last task the daemon published to the architect's role.
func (r *rootArchitectRig) lastTask() rigTask {
	r.t.Helper()
	sent := r.tasks.to(r.token)
	if len(sent) == 0 {
		r.t.Fatal("the architect was published no task")
	}
	return sent[len(sent)-1]
}

// take is the architect's agent taking the task published under delivery: the card that opens
// its turn and the turn's first run.
func (r *rootArchitectRig) take(delivery string) {
	r.t.Helper()
	r.handle(supervise.StreamCardTaken{Claim: r.token, EventID: r.tasks.eventOf(delivery)}, supervise.StreamTurnStart{Claim: r.token})
}

// catchUpReasons is the reason of every catch-up notice the outbox holds, oldest first: the text
// the architect reads of its catch-up.
func catchUpReasons(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		"select payload->>'reason' from outbox where kind = $1 and payload->>'kind' = 'catch-up' order by id", string(record.OutboxKindNotice))
	if err != nil {
		t.Fatalf("read the catch-ups: %v", err)
	}
	reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the catch-ups: %v", err)
	}
	return reasons
}

// wantCatchUpOpensWith is the one catch-up the relaunch's ready queued, opening with sentence and
// going on with the tree as the daemon records it.
func wantCatchUpOpensWith(t *testing.T, pool *store.Pool, sentence string) {
	t.Helper()
	reasons := catchUpReasons(t, pool)
	if len(reasons) != 1 {
		t.Fatalf("the outbox holds catch-ups %q, want the relaunch's one", reasons)
	}
	if !strings.HasPrefix(reasons[0], sentence+"\n\n") || !strings.Contains(reasons[0], "the tree of LEGION-208 at generation 1") {
		t.Fatalf("the relaunched architect's catch-up reads %q, want it to open with the relaunch's sentence %q and then state the tree",
			reasons[0], sentence)
	}
}

// A root architect relaunched holding a task is sent that task behind the sentence of what the
// relaunch ended — the turn of the task interrupted, the death in the runtime's own words, the
// goal-red-team subagent its report named — and no delivery of the daemon's own. The catch-up its
// ready queued opens with the same record's sentence. The turn that takes the task tells the
// record; the catch-up's copy tells nothing.
func TestARelaunchSentenceReachesARootArchitectRelaunchedHoldingATask(t *testing.T) {
	t.Parallel()
	rig := newRootArchitectRig(t)
	const task = "Decide the acceptance of LEGION-209."
	rig.handle(supervise.RequestDeliver{Claim: rig.token, Task: task, ID: "outbox:7", Generation: 1})
	rig.take("outbox:7")
	rig.report()

	death := rig.dies()

	ended := rig.claim().EndedWork
	if !ended.Tells() || !ended.TaskTurn || len(ended.Kinds) != 1 || ended.Kinds[0] != "subagent" {
		t.Fatalf("the relaunch recorded %+v, want an untold record of the task's turn and the subagent", ended)
	}
	held := rig.claim().Pending
	if held == nil || held.Task != task || held.Relaunch() {
		t.Fatalf("the relaunched architect holds %+v, want its task and no delivery of the daemon's own", held)
	}
	sent := rig.lastTask()
	if sent.DeliveryID != held.ID || !strings.HasSuffix(sent.Message, "\n\n"+task) {
		t.Fatalf("the relaunched architect was published %+v, want its task under %s", sent, held.ID)
	}
	if !strings.HasPrefix(sent.Message, "Your previous turn on this task was interrupted.") {
		t.Errorf("the task was sent as %q, want it to open with the relaunch's sentence", sent.Message)
	}
	for _, says := range []string{
		"Your process ended because the process died: " + strconv.Quote(death) + ".",
		"Each subagent that you started stopped with that process.",
		"No result of that work will come to you.",
		"Your transcript does not say so.",
	} {
		if !strings.Contains(sent.Message, says) {
			t.Errorf("the task was sent as %q, want it to say %q", sent.Message, says)
		}
	}
	wantCatchUpOpensWith(t, rig.pool, supervise.RelaunchSentence(ended))

	rig.take(held.ID)
	stored, found, err := rig.st.ReadClaim(context.Background(), rig.token)
	if err == nil && !found {
		t.Fatalf("the store holds no claim %s", rig.token)
	}
	if err != nil || !stored.EndedWork.Told {
		t.Fatalf("after the task's take the store holds the record untold (%v), want it told", err)
	}
}

// A root architect relaunched holding nothing — its goal-red-team subagent reported running, its
// process gone — is given a delivery of the daemon's own that carries the sentence alone, with no
// phase, no run and no entry, and is published it at once. Its catch-up opens with the same sentence.
func TestARelaunchSentenceReachesARootArchitectRelaunchedHoldingNothing(t *testing.T) {
	t.Parallel()
	rig := newRootArchitectRig(t)
	if held := rig.claim().Pending; held != nil {
		t.Fatalf("the started architect holds %+v, want nothing", held)
	}
	rig.report()

	rig.dies()

	ended := rig.claim().EndedWork
	if !ended.Tells() || ended.Turn || len(ended.Kinds) != 1 {
		t.Fatalf("the relaunch recorded %+v, want an untold record of the subagent alone", ended)
	}
	sentence := supervise.RelaunchSentence(ended)
	held := rig.claim().Pending
	if held == nil || !held.Relaunch() || held.Task != sentence ||
		held.Phase != "" || held.Generation != 0 || held.Entry != 0 {
		t.Fatalf("the relaunched architect holds %+v, want the daemon's own delivery of the sentence, of no phase, run or entry", held)
	}
	if sent := rig.lastTask(); sent.DeliveryID != held.ID || sent.Message != sentence {
		t.Fatalf("the relaunched architect was published %+v, want the sentence alone under %s", sent, held.ID)
	}
	if !strings.Contains(sentence, "Each subagent that you started stopped with that process.") {
		t.Errorf("the sentence %q does not name the subagent", sentence)
	}
	wantCatchUpOpensWith(t, rig.pool, sentence)
}

// A root architect whose relaunch also lost its session — the resume found the session in no
// store, so a fresh agent runs in its place (supervise's startFresh) — is not told the old
// session's record of what the relaunch ended: the forget of that session ends the record, told by
// no delivery (supervise's forgetStored), since the abandoned session's sentence says that
// everything of the old session is gone and the fresh session has no transcript of the work the
// record describes. So the catch-up its ready queues states the tree with no relaunch sentence in
// front of it, and the claim is given no delivery of the daemon's own.
func TestARelaunchSentenceGivesWayToTheAbandonedSessionInTheCatchUp(t *testing.T) {
	t.Parallel()
	rig := newRootArchitectRig(t)
	rig.report()
	rig.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: the session table holds no such session",
		rig.token, runtime.ErrSessionFileMissing)})

	rig.handle(supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *rig.claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	generation := rig.claim().Generation
	rig.handle(supervise.StreamHello{Claim: rig.token, Generation: generation},
		supervise.RequestRegister{Claim: rig.token, Generation: generation, Session: "ses-fresh", SessionFile: "/tmp/fresh.jsonl"},
		supervise.RequestReady{Claim: rig.token, Generation: generation, Session: "ses-fresh"})

	c := rig.claim()
	if c.EndedWork.Cause == "" || !c.EndedWork.Told || c.EndedWork.ToldBy != "" || !c.Abandoned.Tells() {
		t.Fatalf("the relaunch left the record %+v and the abandoned session %+v, want the record ended by the forget, told by no delivery, and the abandoned session still to tell", c.EndedWork, c.Abandoned)
	}
	stored, found, err := rig.st.ReadClaim(context.Background(), rig.token)
	if err != nil {
		t.Fatalf("read the claims: %v", err)
	}
	if !found {
		t.Fatalf("the store holds no claim %s", rig.token)
	}
	if ended := stored.EndedWork; !ended.Told || ended.ToldBy != "" {
		t.Fatalf("the store holds the record %+v, want it ended by the forget, told by no delivery", ended)
	}
	if c.Pending != nil {
		t.Fatalf("the fresh architect holds %+v, want no delivery of the daemon's own: the old session's record is ended and the abandoned session's sentence waits for its first task", c.Pending)
	}
	reasons := catchUpReasons(t, rig.pool)
	if len(reasons) != 1 {
		t.Fatalf("the outbox holds catch-ups %q, want the relaunch's one", reasons)
	}
	if strings.Contains(reasons[0], supervise.RelaunchSentence(c.EndedWork)) || !strings.Contains(reasons[0], "the tree of LEGION-208 at generation 1") {
		t.Fatalf("the fresh architect's catch-up reads %q, want the tree with no sentence of what the relaunch ended", reasons[0])
	}
}

// controllerReady connects launch's shim, registers its agent as session, makes that session the
// holder of the controller's role for its tasks on tasks, and says it is ready, as the
// controller's pod does. It returns the shim and the queue of the tasks the session is handed.
func controllerReady(t *testing.T, d *daemon, record *built, tasks *noticeListener, launch runtime.SpawnSpec, session string) (*shim, <-chan rigTask) {
	t.Helper()
	sh, registration := registeredLaunch(t, d, record, launch, session)
	queue := tasks.takeTasks(launch.Claim, session)
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: launch.Claim, SessionID: session, Secret: registration.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready = %d; body %s", status, body)
	}
	return sh, queue
}

// workTurn is the controller's agent taking task: its card, the turn's start, the model's answer
// and the run's end, the last of the turn.
func workTurn(sh *shim, task rigTask) {
	sh.send(envoyCard(task.EventID))
	sh.send(shimwire.AgentStart{})
	sh.send(workedAnswer())
	sh.send(shimwire.AgentEnd{})
}

// The daemon-launched controller is given no delivery of the daemon's own at a relaunch: its
// keeper sends the start message at every ready and only logs a refusal of it, so a delivery
// queued first would make the start procedure wait behind a sentence. The start message is the
// delivery that carries the sentence, in front of it, and the turn that takes it tells the record.
func TestARelaunchSentenceGoesInFrontOfTheDaemonLaunchedControllersStartMessage(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	tasks := taskListenerFor(t, &cfg)
	rt := fake.NewRuntime()
	var record built
	d := startDaemon(t, cfg, fakeRuntime(rt, &record))
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	first := controllerLaunched(t, rt, token)
	sh, queue := controllerReady(t, d, &record, tasks, first, "ses_controller")
	start := sh.task(queue)
	if start.Message != ControllerStartMessage {
		t.Fatalf("the controller's first launch was published %q, want the start message alone", start.Message)
	}
	workTurn(sh, start)
	testwait.Eventually(t, "the start turn to end", func() bool {
		c := d.claim(token)
		return c.State == string(supervise.StateIdle) && c.Pending == nil
	})

	// The controller's process dies while it is idle. Its session left no report the daemon holds,
	// so what background work it ended is unknown, which the relaunch records.
	// Its shim goes with it.
	sh.conn.Close()
	rt.Emit(runtime.Observation{Locator: *d.claim(token).Locator, Kind: runtime.Gone})
	testwait.Eventually(t, "the controller's relaunch", func() bool {
		return lastLaunch(t, rt, token).Generation > first.Generation
	})
	sh, queue = controllerReady(t, d, &record, tasks, lastLaunch(t, rt, token), "ses_controller")

	task := sh.task(queue)
	if strings.HasPrefix(task.DeliveryID, relaunchDeliveryPrefix) {
		t.Fatalf("the relaunched controller was published the daemon's own delivery %s, want its start message", task.DeliveryID)
	}
	if !strings.HasPrefix(task.Message, "Your previous process ended because the process died") ||
		!strings.Contains(task.Message, "The daemon has no report of the background work of your last turn.") ||
		!strings.HasSuffix(task.Message, "\n\n"+ControllerStartMessage) {
		t.Fatalf("the relaunched controller was published %q, want its start message behind the relaunch's sentence", task.Message)
	}
	if stored := storedClaim(t, cfg, token); stored.Pending == nil || stored.Pending.Task != ControllerStartMessage || !stored.EndedWork.Tells() {
		t.Fatalf("the relaunched controller's claim holds %+v with record %+v, want the start message pending and the record untold",
			stored.Pending, stored.EndedWork)
	}

	workTurn(sh, task)
	testwait.Eventually(t, "the start turn to end with nothing left pending", func() bool {
		c := d.claim(token)
		return c.State == string(supervise.StateIdle) && c.Pending == nil
	})
	// The record is told by the confirmation's own write, at the take, before the end that leaves
	// the claim idle (supervise's confirmCarrying), so it is read once the turn is over.
	if !storedClaim(t, cfg, token).EndedWork.Told {
		t.Fatal("the start turn left the record untold, want it told by the turn that took the start message")
	}
}

// A phase worker relaunched holding nothing is published the daemon's own delivery of the
// sentence, and still gets its phase's resume task: the ready read the claim holding nothing
// before that delivery was queued (finishReady), so the workflow queued the task's row. The agent
// takes the sentence first, which tells the record, so the resume task takes the place of the
// taken delivery as it was queued, published into the turn that took the sentence, naming the
// delivery it replaces and carrying no sentence of the told record.
func TestARelaunchSentenceDeliveryLeavesAPhaseWorkerItsResumeTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	tasks := tasksOf(rig.sup)
	rig.workTheTask()
	rig.report("subagent")

	rig.observe(runtime.Gone, false)
	rig.noCompletedPhase()
	rig.boot()

	relaunch := rig.claim().Pending
	if relaunch == nil || !relaunch.Relaunch() {
		t.Fatalf("the relaunched tester holds %+v, want the daemon's own delivery of the relaunch's sentence", relaunch)
	}
	if rows := outboxRows(t, rig.pool); rows != 1 {
		t.Fatalf("the relaunch left %d outbox rows, want the one start that carries the phase's resume task", rows)
	}
	sentence := supervise.RelaunchSentence(rig.claim().EndedWork)
	published := tasks.to(rig.token)
	if sent := published[len(published)-1]; sent.DeliveryID != relaunch.ID || sent.Message != sentence {
		t.Fatalf("the relaunched tester was published %+v, want the sentence alone under %s", sent, relaunch.ID)
	}

	// The agent takes the sentence: its take tells the record.
	handleAll(t, rig.machine, supervise.StreamCardTaken{Claim: rig.token, EventID: tasks.eventOf(relaunch.ID)},
		supervise.StreamTurnStart{Claim: rig.token})
	if c := rig.claim(); !c.EndedWork.Told {
		t.Fatalf("after the sentence's take the tester holds the record %+v, want it told", c.EndedWork)
	}
	before := len(tasks.to(rig.token))

	rig.run()
	held := rig.claim().Pending
	resume := resumeTaskOf(t, rig.pool, rig.engine, rig.issue.Key)
	if held == nil || held.Phase != phase.Testing || held.Replaces != relaunch.ID || !strings.HasSuffix(held.Task, resume) {
		t.Fatalf("after the resume task's row the tester holds %+v, want the testing phase's resume task in the place of the taken sentence %s", held, relaunch.ID)
	}
	rig.machine.Wait()
	sent := tasks.to(rig.token)
	if len(sent) != before+1 || sent[before].DeliveryID != held.ID || !strings.HasSuffix(sent[before].Message, "\n\n"+resume) ||
		strings.Contains(sent[before].Message, sentence) {
		t.Fatalf("the resume task was published as %+v, want it once into the running turn, naming the delivery it replaces and not the told sentence", sent[before:])
	}
}

// When no publication of the relaunch sentence stands, the worker's resume task replaces that
// delivery and carries the sentence in front of itself. The worker gets its work and the record
// in one message.
func TestARelaunchSentenceDeliveryGivesWayToAPhaseWorkersResumeTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	tasks := tasksOf(rig.sup)
	rig.workTheTask()
	rig.report("subagent")

	rig.observe(runtime.Gone, false)
	rig.noCompletedPhase()
	// The role is not held at ready, so the listener stores no card of the standalone sentence.
	tasks.refuseAsUnheld()
	rig.boot()

	relaunch := rig.claim().Pending
	if relaunch == nil || !relaunch.Relaunch() || !relaunch.DeliveredAt.IsZero() || relaunch.EventID != "" {
		t.Fatalf("the relaunched tester holds %+v, want a relaunch sentence with no standing publication", relaunch)
	}

	// The start may try the sentence again before it hands over the resume task. Let that
	// attempt finish without a holder, so no card stands at the actual handover.
	rig.runner.beforeStartTask = func(context.Context, record.OutboxRow, record.SuperviseRequest) {
		rig.machine.Wait()
		tasks.answerWith(nil)
	}
	sentBefore := len(tasks.to(rig.token))
	rig.run()
	held := rig.claim().Pending
	resume := resumeTaskOf(t, rig.pool, rig.engine, rig.issue.Key)
	if held == nil || held.Task != resume || held.Relaunch() {
		t.Fatalf("after the resume task's row the tester holds %+v, want the resume task in the place of the sentence's delivery", held)
	}
	rig.machine.Wait()
	published := tasks.to(rig.token)[sentBefore:]
	var sent rigTask
	for _, attempt := range published {
		if attempt.DeliveryID == relaunch.ID && attempt.EventID == "" {
			continue
		}
		if sent.EventID != "" || attempt.EventID == "" {
			t.Fatalf("publish attempts after the resume row = %+v, want only the resume task stored", published)
		}
		sent = attempt
	}
	if sent.DeliveryID != held.ID || !strings.HasPrefix(sent.Message, "Your previous process ended because the process died") ||
		!strings.Contains(sent.Message, "Each subagent that you started stopped with that process.") ||
		!strings.HasSuffix(sent.Message, "\n\n"+resume) {
		t.Fatalf("the resume task was published as %+v, want it under %s behind the relaunch's sentence", sent, held.ID)
	}
}

// dueNow brings every outbox row's next attempt to now, so the next pass runs a row that waited.
func (r *readyWorkerRig) dueNow() {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), "update outbox set next_at = now() - interval '1 second'"); err != nil {
		r.t.Fatalf("bring the waiting rows forward: %v", err)
	}
}

// The operator's stop of a phase worker in the turn of its phase's task, its session reporting a
// subagent, and the operator's plain retry after it (dispatch://INFRA-3276 R3, an operator's
// retry), each through the operator's own routes, as `legion claims stop` and `legion claims
// retry` send them. The stop records on the claim's row what it ended, under its own cause: the
// turn, that turn's task, and the subagent. The retry starts the worker's phase again (api's
// retryStart), whose rows relaunch the stopped claim on the session it recorded and hand it the
// phase's task, and the resumed process's first task is that task behind the sentence naming
// the stop and the subagent. The stop retired the task its take confirmed, so the phase's task
// was in no turn of the stopped process, and the sentence says that the turn the agent was in
// was interrupted, never its previous turn on this task (supervise's EndedWork.inFrontOf).
func TestARelaunchSentenceTellsTheOperatorsRetryOfAStoppedWorkerWhatTheStopEnded(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	ctx := context.Background()
	// The operator's own routes over this rig's supervisor and workflow, wired as the daemon wires
	// them (newFreshSessionRig). The answer of a claim route carries the claim's step record,
	// which the supervisor reads from the store itself (supervisor.Step), so the supervisor holds
	// the rig's store for it.
	rig.sup.store = rig.st
	operatorAPI := api.NewServer("127.0.0.1", 8437, api.Options{
		Supervisor: rig.sup, BootTokens: api.NewBootTokens(rig.st), Project: "legion", DispatchProject: "LEGION",
		OperatorToken: freshSessionOperatorToken, Controller: rig.st, Trees: rig.st, Releaser: rig.rt, Pool: rig.pool,
		Record: rig.runner.records, Handlers: rig.runner.handlers, Log: quietLogger(),
	}).Handler
	operator := func(request string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.token)+"/"+request, nil)
		r.Header.Set("Authorization", "Bearer "+freshSessionOperatorToken)
		recorder := httptest.NewRecorder()
		operatorAPI.ServeHTTP(recorder, r)
		return recorder
	}

	// The tester is in the turn of its phase's task, which its card took, and its session reports
	// a subagent running.
	tasks := tasksOf(rig.sup)
	pending := rig.claim().Pending
	if pending == nil {
		t.Fatal("the ready tester holds no task to take")
	}
	handleAll(t, rig.machine, supervise.StreamCardTaken{Claim: rig.token, EventID: tasks.eventOf(pending.ID)},
		supervise.StreamTurnStart{Claim: rig.token})
	rig.report("subagent")
	working := rig.claim()
	if working.State != supervise.StateWorking || working.Pending == nil || working.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the tester is %s holding %+v, want it working the task its take confirmed", working.State, working.Pending)
	}
	before, resumes := len(tasks.to(rig.token)), rig.relaunched()

	if recorder := operator("stop"); recorder.Code != http.StatusOK {
		t.Fatalf("the operator's stop = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	retired, found, err := rig.st.ReadClaim(ctx, rig.token)
	if err != nil {
		t.Fatalf("read the claims: %v", err)
	}
	if !found {
		t.Fatalf("the store holds no claim %s", rig.token)
	}
	if retired.State != supervise.StateRetired || retired.Pending != nil {
		t.Fatalf("after the stop the store holds the tester %s holding %+v, want it retired with the task its turn confirmed retired",
			retired.State, retired.Pending)
	}
	ended := retired.EndedWork
	if ended.At.IsZero() {
		t.Errorf("the stop recorded %+v, want the moment of its let-go", ended)
	}
	ended.At = time.Time{}
	if want := (supervise.EndedWork{Cause: "its claim was stopped", Generation: working.Generation, Turn: true, TaskTurn: true,
		Background: true, Kinds: []string{"subagent"}, Reported: true}); !reflect.DeepEqual(ended, want) {
		t.Fatalf("the stop recorded %+v on the claim's row, want %+v", ended, want)
	}

	if recorder := operator("retry"); recorder.Code != http.StatusAccepted {
		t.Fatalf("the operator's retry of the stopped tester = %d, want 202; body %s", recorder.Code, recorder.Body)
	}
	// A start is two rows (workflow.StartOrOwe): the relaunch leaves a retired claim to the row
	// that carries the task, so the drain runs until both have run.
	for range 3 {
		rig.run()
	}
	if got := rig.relaunched(); got != resumes+1 {
		t.Fatalf("the retry resumed the tester's session %d times, want once", got-resumes)
	}
	rig.boot()

	prompts := tasks.to(rig.token)
	if len(prompts) != before+1 {
		t.Fatalf("the resumed tester was published %+v, want the phase's task alone", prompts[before:])
	}
	held, sent := rig.claim().Pending, prompts[before]
	if held == nil || held.Relaunch() || held.Interrupted || held.Phase != phase.Testing || held.ID != sent.DeliveryID ||
		!strings.HasSuffix(sent.Message, "\n\n"+held.Task) {
		t.Fatalf("the resumed tester was published %+v holding %+v, want the testing phase's task behind the stop's sentence", sent, held)
	}
	for _, says := range []string{
		"Your previous process ended because its claim was stopped.",
		"The turn you were in was interrupted.",
		"Each subagent that you started stopped with that process.",
		"Then continue the task.",
	} {
		if !strings.Contains(sent.Message, says) {
			t.Errorf("the phase's task was sent as %q, want it to say %q", sent.Message, says)
		}
	}
	if strings.Contains(sent.Message, "Your previous turn on this task was interrupted.") {
		t.Errorf("the phase's task was sent as %q, which says its own turn was interrupted: it was in no turn of the stopped process", sent.Message)
	}
}
