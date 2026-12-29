package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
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
	t        *testing.T
	pool     *store.Pool
	st       *store.Store
	rt       *fake.Runtime
	machine  *supervise.Machine
	conn     *fake.Conn
	token    claim.Token
	runner   *outbox
	listener *noticeListener
	sup      *supervisor
}

func newRootArchitectRig(t *testing.T) *rootArchitectRig {
	t.Helper()
	return newRootArchitectRigAt(t, false, phase.Implementing)
}

func newRootArchitectRigAt(t *testing.T, queued bool, standing phase.Phase) *rootArchitectRig {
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
	if queued {
		root.Phase, root.Status, root.DispatchStatus, root.HandedOver = phase.Admitted, "todo", "todo", true
	}
	if standing == phase.Accepting {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := seedIssueAt(ctx, tx, records, root, standing)
			return err
		}); err != nil {
			t.Fatalf("seed the owner's standing acceptance: %v", err)
		}
	} else {
		putOutboxIssue(t, pool, records, root)
	}
	if queued {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutSlot(ctx, tx, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Now()})
		}); err != nil {
			t.Fatalf("reserve the queued root's slot: %v", err)
		}
	}
	if _, err := st.OpenTreeLifecycle(ctx, "legion", root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("admit the tree: %v", err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = st
	sup.deps.ClaimActivity = st.ClaimActivity
	engine := workflow.New(records, workflow.Config{Project: root.Project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	sup.OnDurableState((&workflowRuntime{pool: pool, records: records, bootStore: st, life: ctx, limits: sup.deps.Limits, handlers: []intake.Handler{engine}, log: quietLogger()}).claimDurableState)
	listener := newNoticeListener()
	listener.refuseUnheldRoles()
	envoy := httptest.NewServer(listener)
	t.Cleanup(envoy.Close)
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup,
		trees: st, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), handlers: []intake.Handler{engine},
		notices: notify.New(envoy.URL, "envoy-token"), now: time.Now,
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	rig := &rootArchitectRig{t: t, pool: pool, st: st, rt: rt, token: mustClaimToken(t, root.Key, claim.RoleArchitect), conn: fake.NewConn(),
		runner: runner, listener: listener, sup: sup}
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

func (r *rootArchitectRig) runDueRows() {
	r.t.Helper()
	due, err := r.runner.listDue(context.Background(), "", nil, time.Now().UTC())
	if err != nil {
		r.t.Fatalf("list the due outbox rows: %v", err)
	}
	for _, row := range due {
		if err := r.runner.runRow(context.Background(), row); err != nil {
			r.t.Fatalf("run due row %d: %v", row.ID, err)
		}
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
}

func TestAFailedRootArchitectsNextSessionHearsItsFailure(t *testing.T) {
	t.Parallel()
	rootArchitectFailureReachesNextSession(t, false)
}

func TestAFailedRootArchitectHearsItsFailureAfterAdmissionRestartsIt(t *testing.T) {
	t.Parallel()
	rootArchitectFailureReachesNextSession(t, true)
}

func rootArchitectFailureReachesNextSession(t *testing.T, laterAdmission bool) {
	t.Helper()
	standing := phase.Accepting
	if laterAdmission {
		standing = phase.Admitted
	}
	rig := newRootArchitectRigAt(t, laterAdmission, standing)
	ctx := t.Context()
	const issue = "LEGION-208"
	written := readIssue(t, rig.pool, issue)
	if written.Phase != standing || written.Hold != nil || written.Tree != issue {
		t.Fatalf("root stands at %s with hold %+v in %s, want %s unheld in %s", written.Phase, written.Hold, written.Tree, standing, issue)
	}
	if laterAdmission {
		var slot int
		if err := rig.pool.QueryRow(ctx, `select index from slots where issue = $1`, issue).Scan(&slot); err != nil || slot != 0 {
			t.Fatalf("the admitted root has no exact slot 0: read %d, error %v", slot, err)
		}
	}
	topic, died := notify.RoleTopicPrefix+string(rig.token), "worker-died on LEGION-208"
	onTopic := func(published []listenerPublish) []listenerPublish {
		var matched []listenerPublish
		for _, p := range published {
			if p.Message == died {
				matched = append(matched, p)
			}
		}
		return matched
	}
	if !laterAdmission {
		rig.handle(supervise.RequestDeliver{Claim: rig.token, ID: "outbox:390", Task: "Keep the original architect task.",
			Generation: 1}, supervise.StreamTurnStart{Claim: rig.token})
	}
	if held := supervise.HoldsTask(rig.claim().Pending); held == laterAdmission {
		t.Fatalf("the original root architect holds a task=%t, want %t", held, !laterAdmission)
	}
	if exact, err := rig.st.HasTaskClaim(ctx, rig.token); exact || err != nil {
		t.Fatalf("the positional predecessor unexpectedly has native task custody: %t (%v)", exact, err)
	}
	rig.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	gone := runtime.Observation{Locator: *rig.claim().Locator, Kind: runtime.Gone, At: time.Now(),
		Detail: "pod legion-legion-208 (uid 8a1f) ended: the node was drained",
		PodEnd: "the original eviction"}
	if err := rig.machine.Handle(context.Background(), supervise.RuntimeObservation{Observation: gone}); err == nil {
		t.Fatal("the death whose relaunch the runtime refused answered nil, want the refusal")
	}
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
	failed := rig.claim()
	if failed.State != supervise.StateFailed {
		t.Fatalf("the root architect after its refused relaunch = %s, want failed", failed.State)
	}
	const startFailure = "the pod did not start"
	if failed.PodEnd != "" || failed.LastStartFailure != startFailure ||
		!strings.Contains(failed.LastDeathCause, gone.Detail) || !strings.Contains(failed.Failure, startFailure) {
		t.Fatalf("the terminal start error should have its own reason and keep the earlier death detail: terminal=%q previous=%q start=%q pod_end=%q",
			failed.Failure, failed.LastDeathCause, failed.LastStartFailure, failed.PodEnd)
	}

	waiting := func() int {
		t.Helper()
		var rows int
		if err := rig.pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'notice' and payload->>'kind' = 'worker-died'`).Scan(&rows); err != nil {
			t.Fatalf("count the worker-died rows: %v", err)
		}
		return rows
	}
	starts := func() int {
		t.Helper()
		var rows int
		if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
			and payload->>'role' = 'architect' and payload->>'op' = 'start'`, issue).Scan(&rows); err != nil {
			t.Fatalf("count the architect's starts: %v", err)
		}
		return rows
	}
	controllerClaim := claim.ControllerToken("legion")
	controller := notify.RoleTopicPrefix + string(controllerClaim)
	rig.listener.holds(string(controllerClaim), "ses-controller-other-role")
	queuedCopies := func() int {
		t.Helper()
		var rows int
		if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'controller_notice'
			and payload->>'kind' = 'worker-died'`, issue).Scan(&rows); err != nil {
			t.Fatalf("count controller copies: %v", err)
		}
		return rows
	}
	if copies := queuedCopies(); copies != 0 {
		t.Errorf("the original failure queued %d controller copies, want zero", copies)
	}
	phaseAtFailure := readIssue(t, rig.pool, issue).Phase
	wantStarts := 1
	if laterAdmission {
		wantStarts = 0
	}
	if queued := starts(); queued != wantStarts {
		t.Fatalf("the failure queued %d architect starts before admission, want %d at %s", queued, wantStarts, standing)
	}
	if rows := waiting(); rows != 1 {
		t.Fatalf("the failure recorded %d worker-died rows, want one", rows)
	}

	readNotice := func() (id int64, created time.Time, refusals int) {
		t.Helper()
		if err := rig.pool.QueryRow(ctx, `select id, created_at, refusals from outbox
			where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'`, issue).Scan(&id, &created, &refusals); err != nil {
			t.Fatalf("read the original worker-died row: %v", err)
		}
		return
	}
	originalID, originalCreated, initialRefusals := readNotice()
	var originalPayload string
	if err := rig.pool.QueryRow(ctx, `select payload::text from outbox where id = $1`, originalID).Scan(&originalPayload); err != nil {
		t.Fatalf("read the original durable notice payload: %v", err)
	}
	var original record.Notice
	if err := json.Unmarshal([]byte(originalPayload), &original); err != nil {
		t.Fatalf("decode the original durable notice %q: %v", originalPayload, err)
	}
	if initialRefusals != 0 {
		t.Fatalf("the original row starts with %d refusals", initialRefusals)
	}
	rig.runDueRows()
	refused := onTopic(rig.listener.refusedOn(topic))
	var wantRefusals int
	if laterAdmission {
		wantRefusals = 1
	}
	if rows := waiting(); rows != 1 || len(refused) != int(wantRefusals) || len(onTopic(rig.listener.acceptedOn(topic))) != 0 {
		t.Fatalf("the original notice did not wait for the architect: waiting=%d, refusals=%d, want one row and %d refusals", rows, len(refused), wantRefusals)
	}
	id, created, refusals := readNotice()
	if id != originalID || !created.Equal(originalCreated) || refusals != int(wantRefusals) {
		t.Fatalf("waiting changed the original notice: original=%d/%s retained=%d/%s/%d", originalID, originalCreated, id, created, refusals)
	}
	if laterAdmission {
		wireID, wireCreated, ordinal, ok := record.ParseOutboxKey(refused[0].DedupeKey)
		if !ok || wireID != id || !wireCreated.Equal(created) || ordinal != 0 {
			t.Fatalf("vacancy did not refuse the original notice: %s", refused[0].DedupeKey)
		}
		if count := starts(); count != 0 {
			t.Fatalf("the outbox queued %d starts of the failed architect before admission, want none", count)
		}
		engine := rig.runner.handlers[0].(*workflow.Engine)
		admission := admit.New(rig.runner.records, engine, 1, "LEGION", quietLogger())
		if _, err := intake.ApplyFact(ctx, rig.pool, "daemon-boot", "restart-failed-root", intake.DaemonBooted{}, engine, admission); err != nil {
			t.Fatalf("run admission after a daemon boot: %v", err)
		}
		if count := starts(); count != 1 {
			t.Fatalf("admission queued %d starts of the failed architect, want one", count)
		}
		if _, err := intake.ApplyFact(ctx, rig.pool, "daemon-boot", "repeat-restart-failed-root", intake.DaemonBooted{}, engine, admission); err != nil {
			t.Fatalf("repeat boot with the same failed architect and owed start: %v", err)
		}
		if count := starts(); count != 1 {
			t.Fatalf("repeat boot changed the number of queued architect starts to %d", count)
		}
		rig.runDueRows()
	}
	held := rig.machine.View().WakeWaiting
	if held == nil || held.Kind != supervise.WakeLaunchHeld {
		t.Fatalf("the failed root architect's start left the wait %+v, want its launch held", held)
	}
	const nextSession = "ses-architect-next"
	if failed.Session == "" || failed.Session == nextSession {
		t.Fatalf("the predecessor session cannot prove a distinct successor: %q", failed.Session)
	}
	rig.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	rig.sup.deps.Clock.(*hourClock).passTheHold(held.At)
	testwait.Returns(t, "the machine's decisions in flight to end", rig.machine.Wait)
	rig.runDueRows()
	if relaunched := rig.claim(); relaunched.Generation <= failed.Generation || relaunched.Locator == nil || reflect.DeepEqual(*relaunched.Locator, gone.Locator) {
		t.Fatalf("the failed root architect = %+v once its launch hold passed, want a distinct process", relaunched)
	}
	generation := rig.claim().Generation
	rig.handle(supervise.StreamHello{Claim: rig.token, Generation: generation},
		supervise.RequestRegister{Claim: rig.token, Generation: generation, Session: nextSession, SessionFile: "/tmp/architect-next.jsonl"},
		supervise.RequestReady{Claim: rig.token, Generation: generation, Session: nextSession})
	if held, found, err := rig.st.ReadClaim(ctx, rig.token); err != nil || !found || held.Session != nextSession || held.Generation != generation || !supervise.HoldsRole(held.State) {
		t.Fatalf("the new session does not durably hold the architect role: %+v, found=%t, error=%v", held, found, err)
	}
	rig.listener.holds(string(rig.token), nextSession)
	if err := rig.runner.releaseWaiting(ctx, rig.token); err != nil {
		t.Fatalf("release notices for the ready architect: %v", err)
	}
	rig.runDueRows()

	taken := onTopic(rig.listener.acceptedOn(topic))
	if len(taken) != 1 || len(onTopic(rig.listener.refusedOn(topic))) != int(wantRefusals) {
		t.Fatalf("the next session of %s took %d worker-died notices, want its predecessor's failure once", rig.token, len(taken))
	}
	deliveredID, deliveredAt, deliveredOrdinal, ok := record.ParseOutboxKey(taken[0].DedupeKey)
	if !ok || deliveredID != originalID || !deliveredAt.Equal(originalCreated) || deliveredOrdinal != wantRefusals ||
		(laterAdmission && (taken[0].DedupeKey != refused[0].DedupeKey+":r1" || taken[0].Payload != refused[0].Payload)) {
		t.Fatalf("the recovered architect did not receive the original failure notice: refused=%+v, accepted=%+v", refused, taken)
	}
	var notice record.Notice
	if err := json.Unmarshal([]byte(taken[0].Payload), &notice); err != nil {
		t.Fatalf("decode the worker-died %q: %v", taken[0].Payload, err)
	}
	limits := rig.sup.deps.Limits
	want := record.NoticeFailure{Cause: string(failed.FailureCause), Detail: failed.Failure, Death: failed.LastDeathCause,
		StartFailure:   startFailure,
		LaunchFailures: record.FailureBudget{Count: failed.Budgets.LaunchFailures, Limit: limits.LaunchFailures},
		Deaths:         record.FailureBudget{Count: failed.Budgets.Deaths, Limit: limits.LaunchFailures},
		PromptFailures: record.FailureBudget{Count: failed.Budgets.PromptFailures, Limit: limits.PromptFailures},
		PromptRetires:  record.FailureBudget{Count: failed.Budgets.PromptRetires, Limit: limits.PromptRetires}}
	if want.Cause == "" || want.Detail == "" || !strings.Contains(want.Death, gone.Detail) ||
		notice.Kind != "worker-died" || notice.Role != claim.RoleArchitect || notice.Phase != phaseAtFailure ||
		strings.Contains(notice.Reason, "the pod ended: "+gone.PodEnd) || !reflect.DeepEqual(notice.Failure, &want) ||
		!reflect.DeepEqual(notice, original) {
		t.Errorf("the successor's payload = %s, want role architect, phase %s and structured start failure %+v from original row %s",
			taken[0].Payload, phaseAtFailure, want, originalPayload)
	}
	if waiting() != 0 || queuedCopies() != 0 || len(onTopic(rig.listener.acceptedOn(controller))) != 0 || len(onTopic(rig.listener.refusedOn(controller))) != 0 {
		t.Fatal("the original failure did not drain once to the architect with zero queued, accepted or refused controller copies")
	}
	t.Logf("SUCCESSOR_FAULT issue=%s original=%s generation=%d successor=%s generation=%d held_task=%t queue=0 controller=0 payload=%s",
		issue, failed.Session, failed.Generation, nextSession, generation, !laterAdmission, taken[0].Payload)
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

func TestARelaunchSentenceDeliveryLeavesAPhaseWorkerItsResumeTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	guidance := phasePromptGuidance(t, rig.conn.Prompts(), "Test it.", 7)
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
	prompts := rig.conn.Prompts()
	if sent := prompts[len(prompts)-1]; sent.DeliveryID != relaunch.ID || sent.Message != supervise.RelaunchSentence(rig.claim().EndedWork) {
		t.Fatalf("the relaunched tester was sent %+v, want the sentence alone under %s", sent, relaunch.ID)
	}

	rig.run()
	if held := rig.claim().Pending; held == nil || held.ID != relaunch.ID {
		t.Fatalf("the tester holds %+v after the resume task's row ran, want the acknowledged delivery of the sentence still", held)
	}

	handleAll(t, rig.machine, supervise.StreamTurnStart{Claim: rig.token}, supervise.StreamTurnEnd{Claim: rig.token},
		supervise.StreamPromptResult{Claim: rig.token, DeliveryID: relaunch.ID, AgentInvoked: true})
	if c := rig.claim(); c.Pending != nil || !c.EndedWork.Told {
		t.Fatalf("after the sentence's turn the tester holds %+v with record %+v, want nothing pending and the record told", c.Pending, c.EndedWork)
	}

	rig.dueNow()
	rig.run()
	held := rig.claim().Pending
	resume := resumeTaskOf(t, rig.pool, rig.engine, rig.issue.Key)
	if held == nil || held.Task != resume || held.Phase != phase.Testing {
		t.Fatalf("after the sentence's turn the tester holds %+v, want the testing phase's resume task", held)
	}
	prompts = rig.conn.Prompts()
	if sent := prompts[len(prompts)-1]; sent.DeliveryID != held.ID || sent.Message != resume+guidance {
		t.Fatalf("the resume task was sent as %+v, want it under %s with testing guidance and no relaunch sentence", sent, held.ID)
	}
}

func TestARelaunchSentenceDeliveryGivesWayToAPhaseWorkersResumeTask(t *testing.T) {
	t.Parallel()
	rig := newReadyWorkerRig(t)
	guidance := phasePromptGuidance(t, rig.conn.Prompts(), "Test it.", 7)
	rig.workTheTask()
	rig.report("subagent")

	rig.observe(runtime.Gone, false)
	rig.noCompletedPhase()
	rig.conn.FailPrompt(keptBusy)
	rig.boot()
	rig.conn.FailPrompt(nil)

	relaunch := rig.claim().Pending
	if relaunch == nil || !relaunch.Relaunch() {
		t.Fatalf("the relaunched tester holds %+v, want the daemon's own delivery of the relaunch's sentence", relaunch)
	}

	sentBefore := len(rig.conn.Prompts())
	rig.run()
	held := rig.claim().Pending
	resume := resumeTaskOf(t, rig.pool, rig.engine, rig.issue.Key)
	if held == nil || held.Task != resume || held.Relaunch() {
		t.Fatalf("after the resume task's row the tester holds %+v, want the resume task in the place of the sentence's delivery", held)
	}
	if sent := rig.conn.Prompts(); len(sent) != sentBefore {
		t.Fatalf("the tester was sent %+v while the turn the busy answer named ran, want nothing more", sent[sentBefore:])
	}

	handleAll(t, rig.machine, supervise.StreamTurnEnd{Claim: rig.token})
	prompts := rig.conn.Prompts()
	if len(prompts) != sentBefore+1 {
		t.Fatalf("the tester was sent %+v once the turn ended, want the resume task alone", prompts[sentBefore:])
	}
	sent := prompts[sentBefore]
	body, guided := strings.CutSuffix(sent.Message, guidance)
	notice, task, separated := strings.Cut(body, "\n\n")
	if sent.DeliveryID != held.ID || !guided || !separated || task != resume ||
		!strings.HasPrefix(notice, "Your previous process ended because the process died") ||
		!strings.Contains(notice, "Each subagent that you started stopped with that process.") {
		t.Fatalf("the resume task was sent as %+v, want it under %s behind the relaunch's sentence", sent, held.ID)
	}
}

func TestARelaunchSentenceDeliveryWhoseResultIsStillToComeHandsItsSentenceToAPhaseWorkersResumeTask(t *testing.T) {
	t.Parallel()
	const ended = "Your previous process ended because the process died"
	rig := newReadyWorkerRig(t)
	guidance := phasePromptGuidance(t, rig.conn.Prompts(), "Test it.", 7)
	rig.workTheTask()
	rig.report("subagent")

	rig.observe(runtime.Gone, false)
	rig.noCompletedPhase()
	rig.boot()

	relaunch := rig.claim().Pending
	if relaunch == nil || !relaunch.Relaunch() {
		t.Fatalf("the relaunched tester holds %+v, want the daemon's own delivery of the relaunch's sentence", relaunch)
	}
	handleAll(t, rig.machine, supervise.StreamTurnStart{Claim: rig.token}, supervise.StreamTurnEnd{Claim: rig.token})
	if c := rig.claim(); c.Pending == nil || c.Pending.ID != relaunch.ID || c.Pending.ConfirmedAt.IsZero() || !c.EndedWork.Told {
		t.Fatalf("after the sentence's turn ended without its result the tester holds %+v with record %+v, want the taken delivery still pending and the record told", c.Pending, c.EndedWork)
	}

	sentBefore := len(rig.conn.Prompts())
	rig.dueNow()
	rig.run()
	held := rig.claim().Pending
	resume := resumeTaskOf(t, rig.pool, rig.engine, rig.issue.Key)
	if held == nil || held.Task != resume || held.Relaunch() {
		t.Fatalf("after the resume task's row the tester holds %+v, want the resume task in the place of the sentence's delivery", held)
	}
	prompts := rig.conn.Prompts()
	if len(prompts) != sentBefore+1 {
		t.Fatalf("the tester was sent %+v after the resume task's row, want the resume task alone", prompts[sentBefore:])
	}
	sent := prompts[sentBefore]
	body, guided := strings.CutSuffix(sent.Message, guidance)
	notice, task, separated := strings.Cut(body, "\n\n")
	if sent.DeliveryID != held.ID || !guided || !separated || task != resume ||
		!strings.HasPrefix(notice, ended) || strings.Count(sent.Message, ended) != 1 ||
		!strings.Contains(notice, "Each subagent that you started stopped with that process.") {
		t.Fatalf("the resume task was sent as %+v, want it under %s behind the relaunch's sentence", sent, held.ID)
	}

	handleAll(t, rig.machine, supervise.StreamPromptResult{Claim: rig.token, DeliveryID: relaunch.ID, AgentInvoked: true, Status: "completed"})
	if c := rig.claim(); c.Pending == nil || c.Pending.ID != held.ID || !c.Pending.ConfirmedAt.IsZero() || c.EndedWork.Told {
		t.Fatalf("after the late result of the sentence's delivery the tester holds %+v with record %+v, want the resume task still waiting for its turn and the record not told", c.Pending, c.EndedWork)
	}
	handleAll(t, rig.machine, supervise.StreamTurnStart{Claim: rig.token}, supervise.StreamTurnEnd{Claim: rig.token},
		supervise.StreamPromptResult{Claim: rig.token, DeliveryID: held.ID, AgentInvoked: true, Status: "completed"})
	if c := rig.claim(); c.Pending != nil || !c.EndedWork.Told || c.EndedWork.ToldBy != held.ID {
		t.Fatalf("after the resume task's turn the tester holds %+v with record %+v, want nothing pending and the record told by %s", c.Pending, c.EndedWork, held.ID)
	}
	told := 0
	after := rig.conn.Prompts()
	for _, prompt := range after {
		if prompt.DeliveryID == relaunch.ID {
			told++
		}
	}
	if told != 1 || len(after) != sentBefore+1 {
		t.Fatalf("the tester was sent the sentence's own delivery %d times and %+v after it, want it once and then the resume task alone", told, after[sentBefore:])
	}
}

func (r *readyWorkerRig) dueNow() {
	r.t.Helper()
	if _, err := r.pool.Exec(context.Background(), "update outbox set next_at = now() - interval '1 second'"); err != nil {
		r.t.Fatalf("bring the waiting rows forward: %v", err)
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
