package daemon

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// replayLimits are the deployment's budget limits as a runtime under test took them from its
// supervisor (attach): every failure fact it applies carries them.
var replayLimits = supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2}

// bootReplay is the bounds run's settle gives each read and fact of a boot's replay, with write in
// place of bootTimeout: replayAcquire for a connection, and for the pool's fact turn the handler
// limit that the shipped worker_rpc_timeout_seconds, testConfig's 5 s, derives.
func bootReplay(write time.Duration) replayBounds {
	turn, _ := intake.HandlerLimitFor(5 * time.Second)
	return replayBounds{acquire: replayAcquire, write: write, turn: turn}
}

// terminalClaims is n claims of project, each its own issue's planner at generation 1, every
// other one ready and the rest failed, as a boot reads them. A failed one carries the cause and
// the counters its failure left on it, as the store kept them, so the fact its replay applies
// carries them too.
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

// A boot replays the ready or failure fact of every stored claim in either state, and nearly all
// were applied when they happened. Those duplicates must not queue on the fact lock behind a live
// fact: a boot over hundreds of them, each waiting there in turn on its budget, ran out of it and
// exited with `serialize fact supervise/…: context deadline exceeded`. Here a live fact holds
// the lock for the whole replay; the replay of facts already applied finishes anyway and applies
// nothing again, and a claim's fact no daemon applied is still applied, once the lock is free.
func TestTheBootsReplayOfAppliedTerminalFactsWaitsBehindNoLiveFact(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &outboxFactHandler{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: quietLogger()}
	claims := terminalClaims(t, "legion", 300)
	if err := w.replayTerminal(context.Background(), claims, bootReplay(bootTimeout)); err != nil {
		t.Fatalf("the first replay: %v", err)
	}
	if got := len(handler.facts()); got != len(claims) {
		t.Fatalf("the first replay applied %d facts, want %d", got, len(claims))
	}

	live, err := pool.BeginTx(context.Background(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// A failed assertion below must not leave the lock held: the pool's close at cleanup waits for
	// this connection.
	defer func() { _ = live.Rollback(context.Background()) }()
	if err := intake.SerializeFacts(context.Background(), live); err != nil {
		t.Fatalf("take the fact lock as a live fact does: %v", err)
	}
	started := time.Now()
	err = w.replayTerminal(context.Background(), claims, bootReplay(5*time.Second))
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

	// The next boot's claims mix every state a boot reads: a working claim, a launch the boot left
	// uncertain and the controller's ready, none of them a workflow fact, then the 300 applied, then
	// one ready claim no daemon applied, which alone is applied.
	project := "legion"
	working, _ := claim.NewToken(project, "LEGION-901", claim.RoleImplementer)
	uncertain, _ := claim.NewToken(project, "LEGION-902", claim.RoleTester)
	mixed := []supervise.Claim{
		{Token: working, Project: project, Tree: "LEGION-901", Issue: "LEGION-901", Role: claim.RoleImplementer, Generation: 1, State: supervise.StateWorking},
		{Token: uncertain, Project: project, Tree: "LEGION-902", Issue: "LEGION-902", Role: claim.RoleTester, Generation: 1, State: supervise.StateLaunchUncertain},
		{Token: claim.ControllerToken(project), Project: project, Role: claim.RoleController, Generation: 1, State: supervise.StateReady},
	}
	next := terminalClaims(t, project, len(claims)+1)
	mixed = append(mixed, next...)
	if err := w.replayTerminal(context.Background(), mixed, bootReplay(bootTimeout)); err != nil {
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

// The boot's replay counts each budget from the moment its transaction holds a connection: a
// replay that waits in the pool's queue behind other work is not cut for the wait. Here the pool
// has one connection, which another transaction holds for 1.5 s, three times the replay's 500 ms
// budget, as the restored claims' live failures held a loaded boot's pool. Before, the budget
// counted the wait too, and the replay's first read failed with "read which supervise facts are
// applied: context deadline exceeded" (internal/daemon's
// TestAReplayOfHundredsOfUnappliedFactsBesideLiveFailuresOutlastsItsBudget on main's CI, job
// 137780475678).
func TestTheBootsReplayWaitingInThePoolsQueueIsNotCutForTheWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const budget, held = 500 * time.Millisecond, 1500 * time.Millisecond
	config, err := store.PoolConfig(testpg.ClonePool(t, "legion_replay_queue_test").Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 1
	raw, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	pool := store.NewPool(raw)
	t.Cleanup(pool.Close)
	handler := &outboxFactHandler{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: quietLogger()}
	claims := terminalClaims(t, "legion", 4)

	holding, ended := make(chan time.Time, 1), make(chan error, 1)
	go func() {
		ended <- store.Transact(store.ForConcurrentWorker(ctx), pool, func(ctx context.Context, tx pgx.Tx) error {
			holding <- time.Now()
			_, err := tx.Exec(ctx, "select pg_sleep($1)", held.Seconds())
			return err
		})
	}()
	heldAt := <-holding
	if err := w.replayTerminal(ctx, claims, bootReplay(budget)); err != nil {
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

// turnHoldingHandler is a workflow handler that holds each failure fact in its transaction, and so
// the pool's fact turn (store.Pool.FactTurn), until release closes, as a live fact holds the turn
// while it applies. It sends on holding once it holds one, and counts each fact it applied.
type turnHoldingHandler struct {
	holding chan<- struct{}
	release <-chan struct{}
	mu      sync.Mutex
	seen    map[intake.Fact]int
}

func (h *turnHoldingHandler) Apply(ctx context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, live := fact.(intake.ClaimFailed); live {
		h.holding <- struct{}{}
		select {
		case <-h.release:
		case <-ctx.Done():
			return intake.Result{}, ctx.Err()
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seen[fact]++
	return intake.Result{}, nil
}

func (h *turnHoldingHandler) applied(fact intake.Fact) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seen[fact]
}

// A replayed fact waits for its pool's fact turn behind the live facts ahead of it for as long as
// one of them may hold that turn (replayBounds.turn), not only for as long as its own transaction
// may take: a turn held past the transaction's bounds would end the boot's settle, and with it the
// daemon. Here a live failure holds the turn while the launch replay's one fact waits for it, past
// the end that acquire, write and store.CommitSettleBound would give that fact, and gives it back
// well inside the turn's allowance; the replayed launch then applies, once.
func TestAReplayedLaunchQueuedBehindLiveFactsForTheFactTurnIsNotCutByItsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	bounds := replayBounds{acquire: 500 * time.Millisecond, write: 500 * time.Millisecond, turn: time.Minute}
	// The fact's context is made once the read before it has returned, and that read ends within
	// cut of the replay's start, so a turn held past twice cut outlasts the end cut gives the fact
	// however long the read took.
	cut := bounds.acquire + bounds.write + store.CommitSettleBound
	heldFor := 2*cut + time.Second

	st := testpg.CloneStore(t, "legion_replay_turn_test")
	implementer := mustClaimToken(t, "LEGION-1", claim.RoleImplementer)
	stopped := supervise.Claim{Token: implementer, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, Session: "ses_implementer", SessionFile: "/state/sessions/implementer.jsonl", State: supervise.StateIdle, LaunchProfile: "rebuilt",
		Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: implementer, Incarnation: "31001:900001", Tmux: &runtime.TmuxLocator{Window: "@3", Pane: "%41"}}}
	// The claim's locator write records its launch's row (store.PutClaim), and a stop before the
	// launch's fact leaves the row to the boot's replay.
	if err := st.PutClaim(ctx, stopped); err != nil {
		t.Fatalf("store the launched claim: %v", err)
	}
	holding, release := make(chan struct{}, 1), make(chan struct{})
	handler := &turnHoldingHandler{holding: holding, release: release, seen: map[intake.Fact]int{}}
	w := &workflowRuntime{pool: st.Pool(), projectID: "legion", handlers: []intake.Handler{handler}, log: quietLogger(), failed: make(chan error, 1), limits: replayLimits}
	tester := mustClaimToken(t, "LEGION-2", claim.RoleTester)
	failing := supervise.Claim{Token: tester, Project: "legion", Tree: "LEGION-2", Issue: "LEGION-2", Role: claim.RoleTester, Generation: 1, State: supervise.StateFailed,
		Failure: "pane exited", FailureCause: supervise.CauseNeverRegistered, Budgets: supervise.Budgets{LaunchFailures: 3}}

	var live sync.WaitGroup
	live.Add(1)
	go func() {
		defer live.Done()
		w.terminal(failing, supervise.StateFailed)
	}()
	// The live fact's transaction holds a connection until it commits, which the pool's close at
	// cleanup waits for, so a failed assertion below still lets it go first.
	defer live.Wait()
	var giveBack sync.Once
	letGo := func() { giveBack.Do(func() { close(release) }) }
	defer letGo()
	testwait.Receive(t, "the live failure holding the pool's fact turn", holding)

	started := time.Now()
	replayed := make(chan error, 1)
	go func() { replayed <- w.replayLaunches(ctx, bounds) }()
	select {
	case err := <-replayed:
		t.Fatalf("the launch replay waiting for the turn a live fact holds ended %s after it started = %v; want it still waiting when the live fact gives the turn back, %s after its start",
			time.Since(started).Round(time.Millisecond), err, heldFor)
	case <-time.After(heldFor):
	}
	letGo()
	if err := testwait.Receive(t, "the launch replay's answer once the turn is given back", replayed); err != nil {
		t.Fatalf("the launch replay given the turn %s after it started, within its %s allowance for the turn = %v; want it applied", heldFor, bounds.turn, err)
	}
	if got := handler.applied(intake.ClaimLaunched{Issue: "LEGION-1", Claim: implementer, Generation: 1, Profile: "rebuilt"}); got != 1 {
		t.Fatalf("the replayed launch was applied %d times, want once", got)
	}
	live.Wait()
	select {
	case err := <-w.failed:
		t.Fatalf("the live failure failed to apply: %v", err)
	default:
	}
	if got := handler.applied(intake.ClaimFailed{Issue: failing.Issue, Role: failing.Role, Reason: failing.Failure, Cause: failing.FailureCause, Budgets: failing.Budgets, Limits: replayLimits}); got != 1 {
		t.Fatalf("the live failure was applied %d times, want once", got)
	}
}

// slowFactHandler is a workflow handler each of whose facts takes delay to apply, as a handler's
// reads and writes take time on a loaded database, and that counts the facts it applied.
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

// A boot must not die on the number of terminal facts no daemon applied. Those it replays one at a
// time, each taking the fact lock, and each may wait there behind live facts: here 100 restored
// claims fail while the replay runs, and their failures (terminal) apply beside it. The 800
// replayed facts and the 100 live ones take more than the replay's budget between them (900 ×
// 20 ms at the least); the replay still finishes, since the budget is each fact's own, and every
// fact, replayed or live, is applied exactly once.
//
// One budget has to cover the longest single wait, which is the live burst: the 100 live facts
// start first, and the first replayed fact takes its pool's turn behind all of them
// (store.Pool.FactTurn), so its budget covers the whole burst, 100 facts one after another. The
// read of which facts are applied waits for none of them: they wait for the turn outside the pool,
// and the read takes a free connection. At 15 s a fact of the burst may cost 150 ms, more than
// seven times its 20 ms, and the 900 facts still outlast the budget.
func TestAReplayOfHundredsOfUnappliedFactsBesideLiveFailuresOutlastsItsBudget(t *testing.T) {
	t.Parallel()
	const budget = 15 * time.Second
	pool := isolatedOutboxPool(t)
	handler := &slowFactHandler{delay: 20 * time.Millisecond, seen: map[intake.Fact]int{}}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: quietLogger(), failed: make(chan error, 1), limits: replayLimits}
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
	err := w.replayTerminal(context.Background(), replayed, bootReplay(budget))
	took := time.Since(started)
	live.Wait()
	if err != nil {
		t.Fatalf("the replay of %d unapplied facts beside %d live failures = %v after %s, want it finished", len(replayed), len(failing), err, took)
	}
	if took <= budget {
		t.Fatalf("the replay took %s, within its budget of %s, so it proves nothing about outlasting it", took, budget)
	}
	select {
	case err := <-w.failed:
		t.Fatalf("a live failure failed to apply: %v", err)
	default:
	}
	for _, c := range replayed {
		var fact intake.Fact = intake.ClaimReady{Issue: c.Issue, Role: c.Role, Launch: c.Generation}
		if c.State == supervise.StateFailed {
			fact = intake.ClaimFailed{Issue: c.Issue, Role: c.Role, Reason: c.Failure, Cause: c.FailureCause, Budgets: c.Budgets, Limits: replayLimits}
		}
		if got := handler.applied(fact); got != 1 {
			t.Fatalf("replayed %#v was applied %d times, want once", fact, got)
		}
	}
	for _, c := range failing {
		fact := intake.ClaimFailed{Issue: c.Issue, Role: c.Role, Reason: c.Failure, Cause: c.FailureCause, Budgets: c.Budgets, Limits: replayLimits}
		if handler.applied(fact) != 1 {
			t.Fatalf("live %#v was applied %d times, want once", fact, handler.applied(fact))
		}
	}
}

// bootReconcileHeld is the fake runtime holding the boot's orphan reconciliation, the step of
// supervision.start before the terminal replay and the release of held hellos, until every shim
// the test runs has sent its hello, so no hello arrives only after the boot has settled.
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

// A restart brings every live shim back at once. Each admitted hello costs the database a second
// resolve of its boot token and its machine a claim write, and each machine that then fails applies
// a fact under the fact lock, so a boot whose terminal replay ran after hellos were admitted
// replayed behind all of that, on its 30 s budget, and exited when the budget ran out. The boot
// settles first: no hello is acknowledged until the replay has applied every stored claim's ready
// fact. Here every one of 200 ready claims' shims has sent its hello before the boot's orphan
// reconciliation returns, and each, as its hello_ack arrives, finds all 200 facts applied.
func TestABootReplaysEveryTerminalFactBeforeItAdmitsAnyHello(t *testing.T) {
	t.Parallel()
	const n = 200
	cfg := workflowConfig(t, workflowNATS(t))
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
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

	// The 200 shims count through a few connections of their own: a pool sized by the host's CPUs
	// would open one per shim and can exhaust the test server's max_connections.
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
	type acked struct {
		conn    net.Conn
		applied int
		err     error
	}
	results := make(chan acked, n)
	var said sync.WaitGroup
	said.Add(n)
	go func() {
		said.Wait()
		close(hello)
	}()
	go func() {
		var address string
		for deadline := time.Now().Add(60 * time.Second); address == ""; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				// The daemon never built its runtime; startDaemonLogging fails the test.
				return
			}
			record.mu.Lock()
			address = record.address
			record.mu.Unlock()
		}
		for _, bootToken := range bootTokens {
			go func() {
				conn, applied, err := helloCountingApplied(address, bootToken, &said, reader, events)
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
		got := <-results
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

// helloCountingApplied dials the worker stream at address as a shim does, says hello with
// bootToken, marks said, and waits for the daemon's hello_ack; then it counts how many of events
// the store holds as applied at that moment.
func helloCountingApplied(address, bootToken string, said *sync.WaitGroup, reader *pgxpool.Pool, events []string) (net.Conn, int, error) {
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
	if err := conn.SetReadDeadline(time.Now().Add(45 * time.Second)); err != nil {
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
