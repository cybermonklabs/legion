package daemon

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

const relaunchDeliveryPrefix = "relaunch:"

type rootArchitectRig struct {
	t       *testing.T
	pool    *store.Pool
	st      *store.Store
	rt      *fake.Runtime
	machine *supervise.Machine
	conn    *fake.Conn
	token   claim.Token
}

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
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine}, log: quietLogger()}).claimDurableState)
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup,
		trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), handlers: []intake.Handler{engine},
		now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	rig := &rootArchitectRig{t: t, pool: pool, st: st, rt: rt, token: mustClaimToken(t, root.Key, claim.RoleArchitect), conn: fake.NewConn()}
	sup.deps.Conns.(*fake.Conns).Register(rig.token, rig.conn)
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

func (r *rootArchitectRig) handle(events ...supervise.Event) {
	r.t.Helper()
	handleAll(r.t, r.machine, events...)
}

func handleAll(t *testing.T, m *supervise.Machine, events ...supervise.Event) {
	t.Helper()
	for _, ev := range events {
		if err := m.Handle(context.Background(), ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Returns(t, "the machine's decisions in flight to end", m.Wait)
}

func (r *rootArchitectRig) boot() {
	r.t.Helper()
	generation := r.claim().Generation
	r.handle(supervise.StreamHello{Claim: r.token, Generation: generation},
		supervise.RequestRegister{Claim: r.token, Generation: generation, Session: "ses-architect", SessionFile: "/tmp/architect.jsonl"},
		supervise.RequestReady{Claim: r.token, Generation: generation, Session: "ses-architect"})
}

func (r *rootArchitectRig) report() {
	r.t.Helper()
	putActivity(r.t, r.st, r.token, r.claim().Generation, "subagent")
}

func (r *rootArchitectRig) dies() string {
	r.t.Helper()
	observation := runtime.Observation{Locator: *r.claim().Locator, Kind: runtime.Gone, At: time.Now(),
		Detail: "pod legion-legion-208 (uid 8a1f) ended: the node was drained"}
	r.handle(supervise.RuntimeObservation{Observation: observation})
	r.boot()
	return string(observation.Kind) + ": " + observation.Detail
}

func (r *rootArchitectRig) lastPrompt() fake.Prompt {
	r.t.Helper()
	prompts := r.conn.Prompts()
	if len(prompts) == 0 {
		r.t.Fatal("the architect was sent no prompt")
	}
	return prompts[len(prompts)-1]
}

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

func TestARelaunchSentenceReachesARootArchitectRelaunchedHoldingATask(t *testing.T) {
	t.Parallel()
	rig := newRootArchitectRig(t)
	const task = "Decide the acceptance of LEGION-209."
	rig.handle(supervise.RequestDeliver{Claim: rig.token, Task: task, ID: "outbox:7", Generation: 1},
		supervise.StreamTurnStart{Claim: rig.token})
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
	sent := rig.lastPrompt()
	if sent.DeliveryID != held.ID || !strings.HasSuffix(sent.Message, "\n\n"+task) {
		t.Fatalf("the relaunched architect was sent %+v, want its task under %s", sent, held.ID)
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

	rig.handle(supervise.StreamTurnStart{Claim: rig.token})
	stored, found, err := rig.st.ReadClaim(context.Background(), rig.token)
	if err == nil && !found {
		t.Fatalf("the store holds no claim %s", rig.token)
	}
	if err != nil || !stored.EndedWork.Told {
		t.Fatalf("after the task's turn began the store holds the record untold (%v), want it told", err)
	}
}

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
	if sent := rig.lastPrompt(); sent.DeliveryID != held.ID || sent.Message != sentence {
		t.Fatalf("the relaunched architect was sent %+v, want the sentence alone under %s", sent, held.ID)
	}
	if !strings.Contains(sentence, "Each subagent that you started stopped with that process.") {
		t.Errorf("the sentence %q does not name the subagent", sentence)
	}
	wantCatchUpOpensWith(t, rig.pool, sentence)
}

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

func controllerReady(t *testing.T, d *daemon, record *built, launch runtime.SpawnSpec, session string) *shim {
	t.Helper()
	sh, registration := registeredLaunch(t, d, record, launch, session)
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: launch.Claim, SessionID: session, Secret: registration.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready = %d; body %s", status, body)
	}
	return sh
}

func workTurn(sh *shim, prompt shimwire.Prompt) {
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{})
	sh.send(shimwire.AgentEnd{})
	sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
}

func TestARelaunchSentenceGoesInFrontOfTheDaemonLaunchedControllersStartMessage(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	d := startDaemon(t, cfg, fakeRuntime(rt, &record))
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	first := controllerLaunched(t, rt, token)
	sh := controllerReady(t, d, &record, first, "ses_controller")
	start := sh.prompt()
	if start.Message != ControllerStartMessage {
		t.Fatalf("the controller's first launch was prompted %q, want the start message alone", start.Message)
	}
	workTurn(sh, start)
	testwait.Eventually(t, "the start turn to end", func() bool {
		c := d.claim(token)
		return claimHeldIn(c, supervise.StateIdle, nil) && c.Pending == nil
	})

	sh.conn.Close()
	rt.Emit(runtime.Observation{Locator: *d.claim(token).Locator, Kind: runtime.Gone})
	testwait.Eventually(t, "the controller's relaunch", func() bool {
		return lastLaunch(t, rt, token).Generation > first.Generation
	})
	sh = controllerReady(t, d, &record, lastLaunch(t, rt, token), "ses_controller")

	prompt := sh.prompt()
	if strings.HasPrefix(prompt.DeliveryID, relaunchDeliveryPrefix) {
		t.Fatalf("the relaunched controller was sent the daemon's own delivery %s, want its start message", prompt.DeliveryID)
	}
	if !strings.HasPrefix(prompt.Message, "Your previous process ended because the process died") ||
		!strings.Contains(prompt.Message, "The daemon has no report of the background work of your last turn.") ||
		!strings.HasSuffix(prompt.Message, "\n\n"+ControllerStartMessage) {
		t.Fatalf("the relaunched controller was prompted %q, want its start message behind the relaunch's sentence", prompt.Message)
	}
	if stored := storedClaim(t, cfg, token); stored.Pending == nil || stored.Pending.Task != ControllerStartMessage || !stored.EndedWork.Tells() {
		t.Fatalf("the relaunched controller's claim holds %+v with record %+v, want the start message pending and the record untold",
			stored.Pending, stored.EndedWork)
	}

	workTurn(sh, prompt)
	testwait.Eventually(t, "the start turn to end with nothing left pending", func() bool {
		c := d.claim(token)
		return claimHeldIn(c, supervise.StateIdle, nil) && c.Pending == nil
	})
	if !storedClaim(t, cfg, token).EndedWork.Told {
		t.Fatal("the start turn left the record untold, want it told by the turn that took the start message")
	}
}

func stepGuidanceAfterMarker(t *testing.T, role claim.Role, at phase.Phase, sections int) string {
	t.Helper()
	const issue, task = "LEGION-208", "task-guidance-control"
	sup, _ := newOutboxSupervisor(t, podUpdateProject, t.TempDir())
	token := mustClaimToken(t, issue, role)
	m := launchedClaimAs(t, sup, issue, issue, role, "ses-guidance-control", token)
	registered, ok := sup.deps.Conns.Conn(token)
	conn, fakeConn := registered.(*fake.Conn)
	if !ok || !fakeConn {
		t.Fatal("the task guidance control has no fake connection")
	}
	handleAll(t, m, supervise.RequestDeliver{Claim: token, Task: task, Phase: at,
		Generation: 1, Entry: 1, PhaseAssignment: true, PhaseAssignmentEntry: 1})
	return phasePromptGuidance(t, conn.Prompts(), task, sections)
}

func phasePromptGuidance(t *testing.T, prompts []fake.Prompt, task string, sections int) string {
	t.Helper()
	if len(prompts) != 1 {
		t.Fatalf("the control task was sent %+v, want one prompt", prompts)
	}
	guidance, ok := strings.CutPrefix(prompts[0].Message, task)
	if !ok || !strings.HasPrefix(guidance, "\n\n**") ||
		strings.Count(guidance, "\n\n**") != sections || strings.Count(guidance, "\n") != 2*sections {
		t.Fatalf("the control task was sent as %q, want %q followed by %d guidance sections", prompts[0].Message, task, sections)
	}
	return guidance
}

// TestARelaunchSentenceDeliveryLeavesAPhaseWorkerItsResumeTask keeps, under the task workflow, the claim that the
// relaunch's sentence goes to the relaunched worker alone, in a delivery of its own that the worker's owed work
// does not displace before its turn, and that the work then comes on its own with no copy of the sentence. The
// task workflow queues no start row and gives no resume task: the sentence goes in the standalone recovery notice,
// and the task of the come-back's launch is the work that waits behind it.
func TestARelaunchSentenceDeliveryLeavesAPhaseWorkerItsResumeTask(t *testing.T) {
	t.Parallel()
	const (
		opens = "Your previous process ended because the process died"
		ended = "ended because the process died"
	)
	f := newTaskReadyRig(t)
	f.work("")
	f.die(false)
	before := f.prompts()
	f.comeBack(readyTaskSession)

	notice := f.notice()
	prompts := f.conn.Prompts()
	if sent := prompts[len(prompts)-1]; len(prompts) != before+1 || sent.DeliveryID != notice.ID ||
		!strings.HasPrefix(sent.Message, opens) || !strings.HasPrefix(sent.Message, supervise.RelaunchSentence(f.m.Claim().EndedWork)) ||
		strings.Contains(sent.Message, readyTaskText) {
		t.Fatalf("the relaunched tester was sent %+v, want the sentence alone under its recovery notice %s", prompts[before:], notice.ID)
	}

	launch := f.latest()
	f.pass("reconcile the come-back while its notice waits for its turn")
	if held := f.m.Claim().Pending; held == nil || held.ID != notice.ID || held.TaskLaunch != nil || held.DeliveredAt.IsZero() {
		t.Fatalf("the tester holds %+v after the pass, want the acknowledged recovery notice %s still", held, notice.ID)
	}
	if got := f.prompts(); got != before+1 {
		t.Fatalf("the pass sent the tester %d prompts while its notice waited for its turn, want none", got-before-1)
	}
	if l := f.latest(); l.TaskLaunch != launch.TaskLaunch || l.EndedAt != nil {
		t.Fatalf("while the notice waits for its turn the task's launch is %+v, want its live launch %+v", l, launch.TaskLaunch)
	}

	f.work("completed")
	if c := f.m.Claim(); c.Pending != nil || !c.EndedWork.Told || c.EndedWork.ToldBy != notice.ID {
		t.Fatalf("after the sentence's turn the tester holds %+v with record %+v, want nothing pending and the record told by %s", c.Pending, c.EndedWork, notice.ID)
	}

	f.pass("deliver the come-back's task after the sentence's turn")
	held := f.launchTask("after the sentence's turn", readyTaskText)
	prompts = f.conn.Prompts()
	if sent := prompts[len(prompts)-1]; len(prompts) != before+2 || sent.DeliveryID != held.ID || sent.Message != held.Task ||
		strings.Contains(sent.Message, ended) {
		t.Fatalf("the come-back's task was sent as %+v, want it alone under %s with no relaunch sentence", prompts[before+1:], held.ID)
	}
}

// TestARelaunchSentenceDeliveryGivesWayToAPhaseWorkersResumeTask keeps, under the task workflow, the guarantee
// behind the old flow's give-way: a busy answer to the relaunch's sentence tells the agent nothing and loses
// nothing, nothing is sent while the agent's own turn runs, and the sentence reaches the worker when that turn
// ends, before its work and only once. The task workflow does not hand the sentence to the work in the notice's
// place: the task of the come-back's launch waits behind the untaken notice (task_launch.go:422-424 while the
// claim is working, :432-434 after), and the notice goes again, alone, when the agent's turn ends.
func TestARelaunchSentenceDeliveryGivesWayToAPhaseWorkersResumeTask(t *testing.T) {
	t.Parallel()
	const (
		opens = "Your previous process ended because the process died"
		ended = "ended because the process died"
	)
	f := newTaskReadyRig(t)
	f.work("")
	f.die(false)
	f.conn.FailPrompt(keptBusy)
	f.comeBack(readyTaskSession)
	f.conn.FailPrompt(nil)

	relaunch := f.m.Claim()
	if p := relaunch.Pending; p == nil || !p.Relaunch() || p.TaskLaunch != nil || !p.ConfirmedAt.IsZero() || relaunch.EndedWork.Told {
		t.Fatalf("after the busy answer to its notice the relaunched tester holds %+v with record %+v, want the untaken notice kept and the record not told", p, relaunch.EndedWork)
	}
	notice := *relaunch.Pending

	sentBefore, launch := f.prompts(), f.latest()
	f.pass("reconcile the come-back while the agent's own turn runs")
	if held := f.m.Claim().Pending; held == nil || held.ID != notice.ID || held.TaskLaunch != nil {
		t.Fatalf("while the agent's own turn runs the tester holds %+v, want its untaken recovery notice %s still", held, notice.ID)
	}
	if sent := f.conn.Prompts(); len(sent) != sentBefore {
		t.Fatalf("the tester was sent %+v while the turn the busy answer named ran, want nothing more", sent[sentBefore:])
	}
	if l := f.latest(); l.TaskLaunch != launch.TaskLaunch || l.EndedAt != nil {
		t.Fatalf("while the agent's own turn runs the task's launch is %+v, want its live launch %+v", l, launch.TaskLaunch)
	}

	f.handle(supervise.StreamTurnEnd{Claim: f.worker})
	prompts := f.conn.Prompts()
	if len(prompts) != sentBefore+1 || prompts[sentBefore].DeliveryID != notice.ID ||
		!strings.HasPrefix(prompts[sentBefore].Message, opens) || strings.Contains(prompts[sentBefore].Message, readyTaskText) {
		t.Fatalf("once the agent's own turn ended the tester was sent %+v, want the relaunch's sentence alone under its notice %s", prompts[sentBefore:], notice.ID)
	}

	held := f.owedTask(readyTaskText)
	if c := f.m.Claim(); !c.EndedWork.Told || c.EndedWork.ToldBy != notice.ID {
		t.Fatalf("after the notice's turn and the task's delivery the record is %+v, want it told by the notice %s", c.EndedWork, notice.ID)
	}
	prompts = f.conn.Prompts()
	if sent := prompts[len(prompts)-1]; len(prompts) != sentBefore+2 || sent.DeliveryID != held.ID || sent.Message != held.Task ||
		strings.Contains(sent.Message, ended) {
		t.Fatalf("after the notice's turn the tester was sent %+v, want the task of its launch alone under %s with no second copy of the sentence", prompts[sentBefore+1:], held.ID)
	}
}

// TestARelaunchSentenceDeliveryWhoseResultIsStillToComeHandsItsSentenceToAPhaseWorkersResumeTask keeps,
// under the task workflow, the claim that the sentence telling a relaunched worker what its process's end
// cost reaches the worker once, also when the sentence's turn has ended and its result is still to come.
// The task workflow gives a ready worker no resume task to hand the sentence to: the sentence goes in the
// standalone recovery notice the claim keeps across the come-back, and the task of the come-back's launch
// waits behind that notice while its result is in doubt. When the late result lands, the record stays told
// by the notice, and the launch's task comes with no second copy of the sentence.
func TestARelaunchSentenceDeliveryWhoseResultIsStillToComeHandsItsSentenceToAPhaseWorkersResumeTask(t *testing.T) {
	t.Parallel()
	const (
		opens = "Your previous process ended because the process died"
		ended = "ended because the process died"
	)
	f := newTaskReadyRig(t)
	f.work("")
	f.die(false)
	before := f.prompts()
	f.comeBack(readyTaskSession)

	notice := f.notice()
	prompts := f.conn.Prompts()
	if sent := prompts[len(prompts)-1]; sent.DeliveryID != notice.ID || !strings.HasPrefix(sent.Message, opens) ||
		!strings.HasPrefix(sent.Message, supervise.RelaunchSentence(f.m.Claim().EndedWork)) {
		t.Fatalf("the come-back was sent %+v, want the relaunch's sentence under its recovery notice %s", sent, notice.ID)
	}
	f.handle(supervise.StreamTurnStart{Claim: f.worker, DeliveryID: notice.ID})
	f.handle(supervise.StreamTurnEnd{Claim: f.worker})
	if c := f.m.Claim(); c.Pending == nil || c.Pending.ID != notice.ID || c.Pending.ConfirmedAt.IsZero() ||
		!c.EndedWork.Told || c.EndedWork.ToldBy != notice.ID {
		t.Fatalf("after the sentence's turn ended without its result the tester holds %+v with record %+v, want the taken notice still pending and the record told by it", c.Pending, c.EndedWork)
	}

	sentBefore, launch := f.prompts(), f.latest()
	f.pass("reconcile the come-back while the notice's result is still to come")
	if held := f.m.Claim().Pending; held == nil || held.ID != notice.ID || held.TaskLaunch != nil {
		t.Fatalf("while the sentence's result is still to come the tester holds %+v, want its recovery notice %s still in place", held, notice.ID)
	}
	if got := f.conn.Prompts(); len(got) != sentBefore {
		t.Fatalf("the tester was sent %+v while the sentence's result was still to come, want nothing more", got[sentBefore:])
	}
	if l := f.latest(); l.TaskLaunch != launch.TaskLaunch || l.EndedAt != nil {
		t.Fatalf("while the sentence's result is still to come the task's launch is %+v, want its live launch %+v", l, launch.TaskLaunch)
	}

	f.handle(supervise.StreamPromptResult{Claim: f.worker, DeliveryID: notice.ID, AgentInvoked: true, Status: "completed"})
	if c := f.m.Claim(); c.Pending != nil || !c.EndedWork.Told || c.EndedWork.ToldBy != notice.ID {
		t.Fatalf("after the late result of the sentence's delivery the tester holds %+v with record %+v, want nothing pending and the record told by %s", c.Pending, c.EndedWork, notice.ID)
	}

	f.pass("deliver the come-back's task after the notice's late result")
	held := f.m.Claim().Pending
	if held == nil || held.Relaunch() || held.TaskLaunch == nil || *held.TaskLaunch != launch.TaskLaunch ||
		!strings.Contains(held.Task, readyTaskText) || held.DeliveredAt.IsZero() {
		t.Fatalf("after the late result the tester holds %+v, want the acknowledged task of its launch %+v", held, launch.TaskLaunch)
	}
	after := f.conn.Prompts()
	if len(after) != sentBefore+1 || after[sentBefore].DeliveryID != held.ID {
		t.Fatalf("the tester was sent %+v after the late result, want the task of its launch alone under %s", after[sentBefore:], held.ID)
	}
	if sent := after[sentBefore]; strings.Contains(sent.Message, ended) || !strings.Contains(sent.Message, readyTaskText) {
		t.Fatalf("the come-back's task was sent as %q, want its task with no second copy of the relaunch's sentence", sent.Message)
	}
	told, said := 0, 0
	for _, prompt := range after[before:] {
		if prompt.DeliveryID == notice.ID {
			told++
		}
		said += strings.Count(prompt.Message, ended)
	}
	if told != 1 || said != 1 || len(after) != before+2 {
		t.Fatalf("since the death the tester was sent the notice %d times and the sentence %d times in %+v, want the notice and then the task, the sentence once", told, said, after[before:])
	}
	if c := f.m.Claim(); !c.EndedWork.Told || c.EndedWork.ToldBy != notice.ID {
		t.Fatalf("after the task of the come-back's launch the record is %+v, want it still told by the notice %s", c.EndedWork, notice.ID)
	}
}

func TestARelaunchSentenceTellsTheOperatorsRetryOfAStoppedWorkerWhatTheStopEnded(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	guidance := phasePromptGuidance(t, rig.conn.Prompts(), "Test it.", 7)
	ctx := context.Background()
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

	handleAll(t, rig.machine, supervise.StreamTurnStart{Claim: rig.token})
	rig.report("subagent")
	working := rig.claim()
	if working.State != supervise.StateWorking || working.Pending == nil || working.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the tester is %s holding %+v, want it working the task its turn confirmed", working.State, working.Pending)
	}
	before, resumes := len(rig.conn.Prompts()), rig.relaunched()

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
	if retired.State != supervise.StateQueued || retired.Pending != nil {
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
	for range 3 {
		rig.run()
	}
	if got := rig.relaunched(); got != resumes+1 {
		t.Fatalf("the retry resumed the tester's session %d times, want once", got-resumes)
	}
	rig.boot()

	prompts := rig.conn.Prompts()
	if len(prompts) != before+1 {
		t.Fatalf("the resumed tester was sent %+v, want the phase's task alone", prompts[before:])
	}
	held, sent := rig.claim().Pending, prompts[before]
	body, guided := strings.CutSuffix(sent.Message, guidance)
	notice, task, separated := strings.Cut(body, "\n\n")
	if held == nil || held.Relaunch() || held.Interrupted || held.Phase != phase.Testing || held.ID != sent.DeliveryID ||
		held.Task == "" || !guided || !separated || task != held.Task {
		t.Fatalf("the resumed tester was sent %+v holding %+v, want the testing phase's task behind the stop's sentence", sent, held)
	}
	for _, says := range []string{
		"Your previous process ended because its claim was stopped.",
		"The turn you were in was interrupted.",
		"Each subagent that you started stopped with that process.",
		"Then continue the task.",
	} {
		if !strings.Contains(notice, says) {
			t.Errorf("the phase's task was sent as %q, want it to say %q", sent.Message, says)
		}
	}
	if strings.Contains(sent.Message, "Your previous turn on this task was interrupted.") {
		t.Errorf("the phase's task was sent as %q, which says its own turn was interrupted: it was in no turn of the stopped process", sent.Message)
	}
}
