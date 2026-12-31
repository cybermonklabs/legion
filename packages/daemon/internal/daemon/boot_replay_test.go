package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

var replayLimits = supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2}

func terminalClaims(t *testing.T, project string, n int) []supervise.Claim {
	t.Helper()
	claims := make([]supervise.Claim, n)
	for i := range claims {
		issue := fmt.Sprintf("LEGION-%d", i+1)
		token, err := claim.NewToken(project, issue, claim.RolePlanner)
		if err != nil {
			t.Fatal(err)
		}
		state := supervise.StateReady
		if i%2 == 1 {
			state = supervise.StateFailed
		}
		claims[i] = supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RolePlanner, Generation: 1, State: state, Failure: "worker exited"}
		if state == supervise.StateFailed {
			claims[i].FailureCause = supervise.CauseDied
			claims[i].Budgets = supervise.Budgets{LaunchFailures: 2, Deaths: 3}
		}
	}
	return claims
}

func TestTheBootsReplayOfAppliedTerminalFactsWaitsBehindNoLiveFact(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &outboxFactHandler{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: quietLogger()}
	claims := terminalClaims(t, "legion", 300)
	if err := w.replayTerminal(context.Background(), claims, bootTimeout); err != nil {
		t.Fatalf("the first replay: %v", err)
	}
	if got := len(handler.facts()); got != len(claims) {
		t.Fatalf("the first replay applied %d facts, want %d", got, len(claims))
	}

	live, err := pool.BeginTx(pg.InClass(context.Background(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = live.Rollback(context.Background()) }()
	if err := testpg.TakeExclusive(context.Background(), live); err != nil {
		t.Fatalf("take the fact lock as a live fact does: %v", err)
	}
	started := time.Now()
	err = w.replayTerminal(context.Background(), claims, 5*time.Second)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("the replay behind a live fact holding the lock = %v after %s, want it done without the lock", err, took)
	}
	if got := len(handler.facts()); got != len(claims) {
		t.Fatalf("the replay of applied facts applied %d more, want none", got-len(claims))
	}
	if err := live.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}

	project := "legion"
	working, _ := claim.NewToken(project, "LEGION-901", claim.RoleImplementer)
	uncertain, _ := claim.NewToken(project, "LEGION-902", claim.RoleTester)
	mixed := []supervise.Claim{
		{Token: working, Project: project, Tree: "LEGION-901", Issue: "LEGION-901", Role: claim.RoleImplementer, Generation: 1, State: supervise.StateWorking},
		{Token: uncertain, Project: project, Tree: "LEGION-902", Issue: "LEGION-902", Role: claim.RoleTester, Generation: 1, State: supervise.StateLaunching},
		{Token: claim.ControllerToken(project), Project: project, Role: claim.RoleController, Generation: 1, State: supervise.StateReady},
	}
	next := terminalClaims(t, project, len(claims)+1)
	mixed = append(mixed, next...)
	if err := w.replayTerminal(context.Background(), mixed, bootTimeout); err != nil {
		t.Fatalf("the replay with one claim's fact unapplied: %v", err)
	}
	facts := handler.facts()
	if len(facts) != len(claims)+1 {
		t.Fatalf("the replay with one claim's fact unapplied applied %d, want exactly that one", len(facts)-len(claims))
	}
	last := next[len(next)-1]
	if want := (intake.ClaimReady{Issue: last.Issue, Role: last.Role, Launch: last.Generation}); facts[len(facts)-1] != want {
		t.Fatalf("the replay applied %#v, want %#v", facts[len(facts)-1], want)
	}
}

func TestABootRequeuesAnAlreadyRecordedFailedChildArchitect(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const root, child = "LEGION-1", "LEGION-2"
	rootIssue := record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Phase: phase.Admitted, Status: "in_progress", Generation: 1, Rank: "U"}
	childIssue := rootIssue
	childIssue.Key, childIssue.Parent, childIssue.Rank = child, new(root), "V"
	rig := newTodoMoveRig(t, rootIssue, childIssue)
	st := openOutboxStore(t, rig.pool)
	failed := supervise.Claim{Token: mustClaimToken(t, child, claim.RoleArchitect), Project: "legion", Tree: root, Issue: child,
		Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 3, Failure: "launches failed",
		FailureCause: supervise.CauseLaunchRefused, FailedAt: time.Now()}
	if _, err := st.PutClaim(ctx, failed); err != nil {
		t.Fatal(err)
	}
	applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State),
		intake.ClaimFailedOf(failed, rig.sup.deps.Limits), &outboxFactHandler{})
	w := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, handlers: []intake.Handler{rig.engine},
		bootStore: st, log: quietLogger(), limits: rig.sup.deps.Limits}
	for range 2 {
		if err := w.replayTerminal(ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
			t.Fatalf("replay the stored failure: %v", err)
		}
	}
	var starts int
	if err := rig.pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, child).Scan(&starts); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatalf("replayed boot queued %d starts for the already-recorded failed child architect, want one", starts)
	}
	if notices := queuedNotices(t, rig.pool); len(notices) != 0 {
		t.Fatalf("replayed boot repeated the recorded failure notice: %v", notices)
	}
}

func TestABootLeavesAnUnfinishedChildArchitectRetryToItsOutboxRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const root, child = "LEGION-1", "LEGION-2"
	const workflowGeneration = 7
	rootIssue := record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Phase: phase.Admitted, Status: "in_progress", Generation: 1, Rank: "U"}
	childIssue := rootIssue
	childIssue.Key, childIssue.Parent, childIssue.Rank = child, new(root), "V"
	childIssue.Generation = workflowGeneration
	rig := newTodoMoveRig(t, rootIssue, childIssue)
	clock := microClock()
	rig.runner.now = clock.Now
	wire := func(sup *supervisor, st *store.Store) {
		onTheClaimsStore(sup, st, false)
		sup.deps.Clock = clock
		sup.deps.ChildArchitectRetryHolds = func(ctx context.Context, c supervise.Claim, generation uint64) error {
			return childArchitectRetryHolds(ctx, st, c, generation)
		}
		rig.runner.supervisor, rig.runner.trees = sup, st
	}
	st := openOutboxStore(t, rig.pool)
	wire(rig.sup, st)
	failed := supervise.Claim{Token: mustClaimToken(t, child, claim.RoleArchitect), Project: "legion", Tree: root, Issue: child,
		Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 3, Failure: "launches failed",
		FailureCause: supervise.CauseLaunchRefused, FailedAt: clock.Now().Add(-time.Hour),
		Session: "ses_child_architect", SessionFile: "/sessions/child-architect.jsonl"}
	if _, err := st.AdmitClaim(ctx, failed); err != nil {
		t.Fatalf("store the failed child architect: %v", err)
	}
	payload := record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect,
		Generation: workflowGeneration, RetryFailedLaunch: new(failed.Generation)}
	var id int64
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = rig.records.EnqueueID(ctx, tx, mustOutboxRow(t, child, payload, clock.Now()))
		return err
	}); err != nil {
		t.Fatalf("queue the marked child architect retry: %v", err)
	}
	original := claimedRow(t, rig.runner, id)
	interrupted, cancel := context.WithCancel(ctx)
	defer cancel()
	rig.sup.deps.CheckProcessStart = func(context.Context, supervise.Claim) error {
		cancel()
		return context.Canceled
	}
	if err := rig.runner.execute(interrupted, original); !errors.Is(err, context.Canceled) {
		t.Fatalf("the first execution of retry row %d returned %v, want it interrupted before the process starts", id, err)
	}
	if calls := launchesSince(rig.rt, failed.Token, 0); len(calls) != 0 {
		t.Fatalf("the interrupted retry reached the runtime with %+v, want no launch", calls)
	}
	rig.sup.stop()

	reopened := openOutboxStore(t, rig.pool)
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	wire(sup, reopened)
	saved, err := sup.LiveClaims(ctx)
	if err != nil || len(saved) != 1 || saved[0].Token != failed.Token {
		t.Fatalf("read the reopened claim store: %+v, %v, want only %s", saved, err, failed.Token)
	}
	before := saved[0]
	if before.State != supervise.StateLaunching || before.Locator != nil || before.Generation != failed.Generation+1 ||
		before.LastStartRow != id || before.Start.Generation != workflowGeneration || before.Start.Phase != "" ||
		before.Tree != root || before.Session != failed.Session || before.SessionFile != failed.SessionFile {
		t.Fatalf("the interrupted retry saved %+v, want launch %d without a process for row %d, workflow generation %d and session %q",
			before, failed.Generation+1, id, workflowGeneration, failed.Session)
	}
	unfinished, err := sup.restore(ctx, saved)
	if err != nil || len(unfinished) != 1 || unfinished[0] != failed.Token {
		t.Fatalf("restore the claims: unfinished %v, %v, want only %s", unfinished, err, failed.Token)
	}
	boot := &supervision{supervisor: sup, runtime: rt, log: quietLogger()}
	if waiting := boot.launchUnfinished(ctx, waitingLaunches(unfinished)); len(waiting) != 0 {
		t.Fatalf("boot kept relaunches to retry: %v, want the outbox to own row %d", waiting, id)
	}
	released, found, err := reopened.ReadClaim(ctx, failed.Token)
	if err != nil || !found || released.State != supervise.StateQueued || released.Locator != nil ||
		released.Generation != before.Generation || released.LastStartRow != id || released.Start.Generation != workflowGeneration ||
		released.Session != failed.Session || released.SessionFile != failed.SessionFile {
		t.Fatalf("boot left %+v (found=%t, error=%v), want it queued for retry row %d in the saved session", released, found, err, id)
	}
	if calls := launchesSince(rt, failed.Token, 0); len(calls) != 0 {
		t.Fatalf("boot relaunch reached the runtime with %+v before retry row %d ran", calls, id)
	}
	listed, found := outboxRowOf(t, rig.pool, id)
	if count := outboxRowsOfKind(t, rig.pool, child, record.OutboxKindSupervise); !found || count != 1 {
		t.Fatalf("after boot retry row %d exists=%t among %d supervise rows, want only the original row", id, found, count)
	}
	clock.advance(outboxLease + time.Microsecond)
	if err := rig.runner.runRow(ctx, listed); err != nil {
		t.Fatalf("drain the original retry row %d: %v", id, err)
	}
	if _, found := outboxRowOf(t, rig.pool, id); found {
		t.Fatalf("retry row %d did not settle after recovery", id)
	}
	if calls := launchesSince(rt, failed.Token, 0); len(calls) != 1 || calls[0].Method != "Resume" ||
		calls[0].Spec.ResumeSessionID != failed.Session || calls[0].Spec.ResumeSessionFile != failed.SessionFile {
		t.Fatalf("retry row %d reached the runtime with %+v, want one resume of %q from %s", id, calls, failed.Session, failed.SessionFile)
	}
	if err := rig.runner.execute(ctx, original); err != nil {
		t.Fatalf("replay the original retry row %d: %v", id, err)
	}
	if calls := launchesSince(rt, failed.Token, 0); len(calls) != 1 {
		t.Fatalf("after replay of retry row %d the runtime saw %+v, want only the first resume", id, calls)
	}
	after, found, err := reopened.ReadClaim(ctx, failed.Token)
	if err != nil || !found || after.Locator == nil || after.LastStartRow != id || after.Generation != before.Generation+1 ||
		after.Session != failed.Session || after.SessionFile != failed.SessionFile {
		t.Fatalf("after replay the store holds %+v (found=%t, error=%v), want one recorded launch from row %d in the saved session",
			after, found, err, id)
	}
}

func TestTheBootsReplayWaitingInThePoolsQueueIsNotCutForTheWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const budget, held = 500 * time.Millisecond, 1500 * time.Millisecond
	config, err := pg.PoolConfig(testpg.ClonePool(t, "legion_replay_queue_test").Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 1
	raw, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	pool := testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(pool.Close)
	handler := &outboxFactHandler{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: quietLogger()}
	claims := terminalClaims(t, "legion", 4)

	holding, ended := make(chan time.Time, 1), make(chan error, 1)
	go func() {
		ended <- store.Transact(pg.Worker(ctx, pg.ClassSupervise), pool, func(ctx context.Context, tx pgx.Tx) error {
			holding <- time.Now()
			_, err := tx.Exec(ctx, "select pg_sleep($1)", held.Seconds())
			return err
		})
	}()
	heldAt := testwait.Receive(t, "the transaction to hold the pool's connection", holding)
	if err := w.replayTerminal(ctx, claims, budget); err != nil {
		t.Fatalf("a replay waiting %s behind the pool's one connection, on a %s budget = %v, want it done: the wait is not the budget's", held, budget, err)
	}
	if waited := time.Since(heldAt); waited < held {
		t.Fatalf("the replay finished %s after the connection was taken, want after the %s it was held: it did not queue, so this proves nothing", waited, held)
	}
	if got := len(handler.facts()); got != len(claims) {
		t.Fatalf("the replay applied %d facts, want %d", got, len(claims))
	}
	if err := <-ended; err != nil {
		t.Fatalf("the transaction that held the connection: %v", err)
	}
}

type slowFactHandler struct {
	delay time.Duration
	mu    sync.Mutex
	seen  map[intake.Fact]int
}

func (h *slowFactHandler) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	select {
	case <-time.After(h.delay):
	case <-ctx.Done():
		return intake.Result{}, ctx.Err()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen[fact]++
	return intake.Result{}, nil
}

func (h *slowFactHandler) applied(fact intake.Fact) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seen[fact]
}

func TestAReplayOfHundredsOfUnappliedFactsBesideLiveFailuresOutlastsItsBudget(t *testing.T) {
	t.Parallel()
	const budget = 15 * time.Second
	pool := isolatedOutboxPool(t)
	handler := &slowFactHandler{delay: 20 * time.Millisecond, seen: map[intake.Fact]int{}}
	logged := &testlog.Buffer{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: slog.New(slog.NewJSONHandler(logged, nil)), limits: replayLimits}
	replayed := terminalClaims(t, "legion", 800)
	failing := make([]supervise.Claim, 100)
	for i := range failing {
		issue := fmt.Sprintf("LEGION-%d", 1001+i)
		token, err := claim.NewToken("legion", issue, claim.RoleTester)
		if err != nil {
			t.Fatal(err)
		}
		failing[i] = supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleTester, Generation: 1, State: supervise.StateFailed,
			Failure: "pane exited", FailureCause: supervise.CauseNeverRegistered, Budgets: supervise.Budgets{LaunchFailures: 3}}
	}

	var live sync.WaitGroup
	live.Add(len(failing))
	started := time.Now()
	for _, c := range failing {
		go func() {
			defer live.Done()
			w.terminal(c, supervise.StateFailed)
		}()
	}
	err := w.replayTerminal(context.Background(), replayed, budget)
	took := time.Since(started)
	testwait.Returns(t, "the live failures' terminal facts to be applied", live.Wait)
	if err != nil {
		t.Fatalf("the replay of %d unapplied facts beside %d live failures = %v after %s, want it finished", len(replayed), len(failing), err, took)
	}
	if took <= budget {
		t.Fatalf("the replay took %s, within its budget of %s, so it proves nothing about outlasting it", took, budget)
	}
	if unapplied := jsonLines(t, logged, terminalUnappliedLine); len(unapplied) != 0 {
		t.Fatalf("live failures left unapplied: %+v", unapplied)
	}
	for _, c := range replayed {
		var fact intake.Fact = intake.ClaimReady{Issue: c.Issue, Role: c.Role, Launch: c.Generation}
		if c.State == supervise.StateFailed {
			fact = intake.ClaimFailed{Issue: c.Issue, Role: c.Role, Reason: c.Failure, Cause: c.FailureCause,
				Budgets: c.Budgets, Limits: replayLimits, Launch: c.Generation}
		}
		if got := handler.applied(fact); got != 1 {
			t.Fatalf("replayed %#v was applied %d times, want once", fact, got)
		}
	}
	for _, c := range failing {
		fact := intake.ClaimFailed{Issue: c.Issue, Role: c.Role, Reason: c.Failure, Cause: c.FailureCause,
			Budgets: c.Budgets, Limits: replayLimits, Launch: c.Generation}
		if handler.applied(fact) != 1 {
			t.Fatalf("live %#v was applied %d times, want once", fact, handler.applied(fact))
		}
	}
}

type bootReconcileHeld struct {
	*fake.Runtime
	once  sync.Once
	hello <-chan struct{}
}

func (r *bootReconcileHeld) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	r.once.Do(func() {
		select {
		case <-r.hello:
		case <-ctx.Done():
		}
	})
	return r.Runtime.ReconcileOrphans(ctx, known, grace)
}

func TestABootReplaysEveryTerminalFactBeforeItAdmitsAnyHello(t *testing.T) {
	t.Parallel()
	const n = 200
	cfg := workflowConfig(t, workflowNATS(t))
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	migrateTestStore(t, ctx, cfg.PostgresDSN, st)
	bootTokens := make([]string, n)
	events := make([]string, n)
	for i := range n {
		issue := fmt.Sprintf("%s-%d", cfg.Project, i+1)
		token, err := claim.NewToken(project, issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		bootTokens[i] = "live-" + randomSuffix(t)
		c := supervise.Claim{
			Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer, Generation: 1,
			State: supervise.StateReady, Session: "ses_" + string(token), SessionFile: "/sessions/" + string(token) + ".jsonl",
			PluginContract: api.DaemonAPIVersion(), BootTokenHash: supervise.HashBootToken(bootTokens[i]),
			Locator: &runtime.Locator{
				Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: fmt.Sprintf("4242:%d", i+1),
				Tmux: &runtime.TmuxLocator{Window: fmt.Sprintf("@%d", i+1), Pane: fmt.Sprintf("%%%d", i+1)},
			},
		}
		if _, err := st.OpenTreeLifecycle(ctx, project, issue, treelifecycle.AuthorityOperator); err != nil {
			t.Fatalf("open the tree of %s: %v", token, err)
		}
		if _, err := st.AdmitClaim(ctx, c); err != nil {
			t.Fatalf("put %s: %v", token, err)
		}
		events[i] = terminalEventID(c, c.State)
	}

	counting, err := pgxpool.ParseConfig(cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	counting.MaxConns = 4
	reader, err := pgxpool.NewWithConfig(ctx, counting)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()

	hello := make(chan struct{})
	var record built
	o := fakeRuntime(&bootReconcileHeld{Runtime: fake.NewRuntime(), hello: hello}, &record)
	o.workflowTokens = &workflowTokenRecorder{}
	streamBuilt := make(chan string, 1)
	build := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		rt, err := build(ctx, listener, address, apps, roleApps, repository, st, cached, held)
		streamBuilt <- address
		return rt, err
	}
	type acked struct {
		conn    net.Conn
		applied int
		err     error
	}
	results := make(chan acked, n)
	rem := testwait.Remaining(t)
	answerBy := time.Now().Add(rem / 2)
	var said sync.WaitGroup
	said.Add(n)
	go func() {
		said.Wait()
		close(hello)
	}()
	go func() {
		var address string
		select {
		case address = <-streamBuilt:
		case <-time.After(time.Until(answerBy)):
			return
		}
		for _, bootToken := range bootTokens {
			go func() {
				conn, applied, err := helloCountingApplied(address, bootToken, &said, reader, events, answerBy)
				results <- acked{conn: conn, applied: applied, err: err}
			}()
		}
	}()

	startDaemonLogging(t, cfg, o, quietLogger())

	var conns []net.Conn
	t.Cleanup(func() {
		for _, conn := range conns {
			conn.Close()
		}
	})
	var early []int
	for range n {
		got := testwait.Receive(t, "a shim's hello answered", results)
		if got.conn != nil {
			conns = append(conns, got.conn)
		}
		if got.err != nil {
			t.Fatalf("a shim's hello: %v", got.err)
		}
		if got.applied != n {
			early = append(early, got.applied)
		}
	}
	if len(early) != 0 {
		t.Fatalf("%d of %d hellos were acknowledged before the boot replayed every terminal fact (facts applied at each of those acks: %v), want none",
			len(early), n, early)
	}
}

func helloCountingApplied(address, bootToken string, said *sync.WaitGroup, reader *pgxpool.Pool, events []string, answerBy time.Time) (net.Conn, int, error) {
	conn, err := net.Dial("unix", strings.TrimPrefix(address, "unix://"))
	if err != nil {
		said.Done()
		return nil, 0, fmt.Errorf("dial the worker stream %s: %w", address, err)
	}
	err = shimwire.NewWriter(conn).WriteFrame(shimwire.Hello2{BootToken: bootToken})
	said.Done()
	if err != nil {
		return conn, 0, fmt.Errorf("say hello: %w", err)
	}
	if err := conn.SetReadDeadline(answerBy); err != nil {
		return conn, 0, err
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		return conn, 0, fmt.Errorf("read the hello's answer: %w", err)
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		return conn, 0, fmt.Errorf("decode %q: %w", line, err)
	}
	if frame.FrameType() != shimwire.TypeHelloAck {
		return conn, 0, fmt.Errorf("the daemon answered the hello with %#v, want hello_ack", frame)
	}
	var applied int
	if err := reader.QueryRow(context.Background(), `select count(*) from processed_events where source = $1 and event_id = any($2::text[])`,
		terminalSource, events).Scan(&applied); err != nil {
		return conn, 0, fmt.Errorf("count the applied terminal facts: %w", err)
	}
	return conn, applied, nil
}

func TestAFailedChildArchitectClaimAnEarlierDaemonWroteInTheChildsOwnTreeIsRetried(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		ownTree  bool
		liveFact bool
	}{
		{name: "the parent's tree, a failure an earlier daemon applied"},
		{name: "the child's own tree, a failure an earlier daemon applied", ownTree: true},
		{name: "the parent's tree, a failure this daemon applies", liveFact: true},
		{name: "the child's own tree, a failure this daemon applies", ownTree: true, liveFact: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			const root, child = "LEGION-1", "LEGION-2"
			rootIssue := record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Phase: phase.Admitted, Status: "in_progress", Generation: 1, Rank: "U"}
			childIssue := rootIssue
			childIssue.Key, childIssue.Parent, childIssue.Rank = child, new(root), "V"
			rig := newTodoMoveRig(t, rootIssue, childIssue)
			architectClaimOn(t, rig.sup, root, supervise.StateReady, "ses_root")
			st := openOutboxStore(t, rig.pool)
			rig.sup.store = st
			tree := root
			if tc.ownTree {
				tree = child
			}
			failed := supervise.Claim{Token: mustClaimToken(t, child, claim.RoleArchitect), Project: "legion", Tree: tree, Issue: child,
				Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 3, Failure: "launches failed",
				FailureCause: supervise.CauseLaunchRefused, FailedAt: time.Now()}
			if _, err := st.PutClaim(ctx, failed); err != nil {
				t.Fatal(err)
			}
			var handler intake.Handler = &outboxFactHandler{}
			if tc.liveFact {
				handler = rig.engine
			}
			applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State),
				intake.ClaimFailedOf(failed, rig.sup.deps.Limits), handler)
			w := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, handlers: []intake.Handler{rig.engine},
				bootStore: st, log: quietLogger(), limits: rig.sup.deps.Limits}
			for range 2 {
				if err := w.replayTerminal(ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
					t.Fatalf("replay the stored failure: %v", err)
				}
			}
			starts := roleStartRows(t, rig.pool, child, claim.RoleArchitect)
			if len(starts) != 1 || starts[0].request.Tree != root || starts[0].request.RetryFailedLaunch == nil ||
				*starts[0].request.RetryFailedLaunch != failed.Generation {
				t.Fatalf("the failed child architect whose claim names tree %s queued the starts %+v, want one retry of launch %d in tree %s",
					tree, starts, failed.Generation, root)
			}
			if !tc.liveFact {
				return
			}
			publisher := &outboxPublisher{}
			rig.runner.notices = publisher
			if drained, _ := rig.runner.drain(ctx, child, record.LaneKinds(record.LaneBoard)); !drained {
				t.Fatal("the child's notice lane did not drain")
			}
			if got, want := publisher.topics(), []string{architectTopic(t, root)}; !slices.Equal(got, want) {
				t.Fatalf("the failure of the child architect whose claim names tree %s was sent to %v, want its parent's architect %v", tree, got, want)
			}
		})
	}
}

func newStoredChildArchitectRig(t *testing.T) (*todoMoveRig, record.Issue, record.Issue, *heldClock, *store.Store) {
	t.Helper()
	root := record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION",
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Admitted, Status: "in_progress", Rank: "U", Generation: 1}
	child := root
	child.Key, child.Parent, child.Rank = "LEGION-2", new(root.Key), "V"
	rig := newTodoMoveRig(t, root, child).onTheStore()
	outboxTreeStore(t, rig.pool, child.Key)
	clock := &heldClock{at: time.Now().UTC().Add(10 * time.Second).Truncate(time.Microsecond)}
	rig.runner.now, rig.sup.deps.Clock = clock.Now, clock
	rig.sup.deps.Timeouts.LaunchBackoff = 2 * time.Second
	holds := openOutboxStore(t, rig.pool)
	rig.sup.deps.ChildArchitectRetryHolds = func(ctx context.Context, c supervise.Claim, generation uint64) error {
		return childArchitectRetryHolds(ctx, holds, c, generation)
	}
	rig.sup.deps.TaskClaim = func(ctx context.Context, token claim.Token) (bool, error) {
		return store.TaskClaimHeld(ctx, rig.pool, token)
	}
	return rig, root, child, clock, holds
}

func failedChildArchitectClaim(t *testing.T, child, tree string, at time.Time) supervise.Claim {
	return supervise.Claim{Token: mustClaimToken(t, child, claim.RoleArchitect), Project: "legion", Tree: tree,
		Issue: child, Role: claim.RoleArchitect, State: supervise.StateFailed, Generation: 2,
		Failure: "launch refused", FailureCause: supervise.CauseLaunchRefused, FailedAt: at,
		Session: "ses_child_architect", SessionFile: "/sessions/child-architect.jsonl"}
}

func TestAFailedChildArchitectClaimStoredInTheChildsOwnTreeIsRelaunchedInItsParentsTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		ownTree, live bool
	}{
		{name: "the parent's tree, a failure an earlier daemon applied"},
		{name: "the child's own tree, a failure an earlier daemon applied", ownTree: true},
		{name: "the parent's tree, a failure this daemon applies", live: true},
		{name: "the child's own tree, a failure this daemon applies", ownTree: true, live: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, root, child, clock, holds := newStoredChildArchitectRig(t)
			rig.sup.store = holds
			tree := root.Key
			if tc.ownTree {
				tree = child.Key
			}
			failedAt := clock.Now()
			failed := failedChildArchitectClaim(t, child.Key, tree, failedAt)
			if _, err := holds.PutClaim(rig.ctx, failed); err != nil {
				t.Fatal(err)
			}
			machine, release, found, err := rig.sup.MachineOf(rig.ctx, failed.Token)
			if release != nil {
				t.Cleanup(release)
			}
			if err != nil || !found {
				t.Fatalf("load the stored claim: found %t, %v", found, err)
			}
			if got := machine.Claim(); got.Tree != tree || got.State != supervise.StateFailed {
				t.Fatalf("the loaded claim is %s in tree %s, want failed in tree %s", got.State, got.Tree, tree)
			}
			fact := intake.ClaimFailedOf(failed, rig.sup.deps.Limits)
			if tc.live {
				applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), fact, rig.engine)
			} else {
				applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), fact, &outboxFactHandler{})
				w := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, handlers: []intake.Handler{rig.engine},
					bootStore: holds, log: quietLogger(), limits: rig.sup.deps.Limits}
				if err := w.replayTerminal(rig.ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
					t.Fatalf("replay the stored failure: %v", err)
				}
			}
			drain := func(at time.Time) {
				t.Helper()
				clock.advance(at.Sub(clock.Now()))
				if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
					t.Fatalf("the child's lifecycle lane did not drain at %s", at)
				}
				testwait.Returns(t, "the architect's decisions", machine.Wait)
			}
			due := failedAt.Add(rig.sup.deps.Timeouts.LaunchBackoff)
			drain(due.Add(-time.Microsecond))
			if got := machine.Claim(); got.State != supervise.StateFailed || len(launchesSince(rig.rt, failed.Token, 0)) != 0 {
				t.Fatalf("before its delay the architect is %s with launches %+v, want still failed", got.State, launchesSince(rig.rt, failed.Token, 0))
			}
			drain(due)
			if got := machine.Claim(); got.State != supervise.StateLaunching || got.Tree != root.Key || got.Generation != failed.Generation+1 ||
				got.Locator == nil || len(launchesSince(rig.rt, failed.Token, 0)) != 1 {
				t.Fatalf("after its delay the architect stored in tree %s = %+v with launches %+v, want one launch in tree %s at generation %d",
					tree, got, launchesSince(rig.rt, failed.Token, 0), root.Key, failed.Generation+1)
			}
		})
	}
}

func TestABootRetriesAFailedTaskCustodyChildArchitectInEitherTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		ownTree, applied bool
	}{
		{name: "the parent's tree, a failure no daemon applied"},
		{name: "the child's own tree, a failure no daemon applied", ownTree: true},
		{name: "the parent's tree, a failure an earlier daemon applied", applied: true},
		{name: "the child's own tree, a failure an earlier daemon applied", ownTree: true, applied: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, root, child, clock, holds := newStoredChildArchitectRig(t)
			tree := root.Key
			if tc.ownTree {
				tree = child.Key
			}
			failed := failedChildArchitectClaim(t, child.Key, tree, clock.Now())
			if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `insert into task_issue_custody (issue) values ($1) on conflict (issue) do nothing`, child.Key); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, team_run, ended_at)
					select $1, 'owner', gen_random_uuid(), 1, $2, team_run, now() from task_issue_custody where issue = $1`, child.Key, string(failed.Token))
				return err
			}); err != nil {
				t.Fatalf("seed the ended task launch: %v", err)
			}
			if held, err := holds.TaskClaimsHeld(rig.ctx, []claim.Token{failed.Token}); err != nil || !held[failed.Token] {
				t.Fatalf("the claim's task custody is %v, %v; want held", held, err)
			}
			machine, _, err := createPinnedForTest(t, rig.sup, rig.ctx, failed)
			if err != nil {
				t.Fatal(err)
			}
			if tc.applied {
				applyFact(t, rig.pool, terminalSource, terminalEventID(failed, failed.State), intake.ClaimFailedOf(failed, rig.sup.deps.Limits), &outboxFactHandler{})
			}
			w := &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, handlers: []intake.Handler{rig.engine},
				bootStore: holds, log: quietLogger(), limits: rig.sup.deps.Limits}
			for range 2 {
				if err := w.replayTerminal(rig.ctx, []supervise.Claim{failed}, bootTimeout); err != nil {
					t.Fatalf("replay the stored failure: %v", err)
				}
			}
			starts := roleStartRows(t, rig.pool, child.Key, claim.RoleArchitect)
			if len(starts) != 1 || starts[0].request.RetryFailedLaunch == nil || starts[0].request.Tree != root.Key {
				t.Fatalf("the boot queued the architect starts %+v for the failed task-custody child architect in tree %s, want one retry in tree %s",
					starts, tree, root.Key)
			}
			clock.advance(time.Minute)
			if drained, _ := rig.runner.drain(rig.ctx, child.Key, record.LaneKinds(record.LaneLifecycle)); !drained {
				t.Fatal("the child's lifecycle lane did not drain")
			}
			testwait.Returns(t, "the architect's decisions", machine.Wait)
			if got := machine.Claim(); got.State != supervise.StateLaunching || got.Tree != root.Key || got.Generation != failed.Generation+1 ||
				len(launchesSince(rig.rt, failed.Token, 0)) != 1 {
				t.Fatalf("after its delay the task-custody architect = %+v with launches %+v, want one launch in tree %s",
					got, launchesSince(rig.rt, failed.Token, 0), root.Key)
			}
		})
	}
}
