package daemon

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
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

func TestTheBootsReplayWaitingInThePoolsQueueIsNotCutForTheWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const budget, held = 500 * time.Millisecond, 1500 * time.Millisecond
	diagnostic := newReplayBoundaryDiagnostic(t)
	if deadline, ok := t.Deadline(); ok {
		diagnostic.record(ctx, nil, "test.deadline", "", nil, map[string]any{"test_deadline": deadline.UTC().Format(time.RFC3339Nano)})
	}
	config, err := pg.PoolConfig(testpg.ClonePool(t, "legion_replay_queue_test").Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 1
	diagnostic.configure(config)
	raw, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	pool := testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(pool.Close)
	handler := &outboxFactHandler{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: quietLogger()}
	claims := terminalClaims(t, "legion", 4)
	ids := make([]string, len(claims))
	for i, c := range claims {
		ids[i] = terminalEventID(c, c.State)
	}
	diagnostic.record(ctx, nil, "setup.complete", "", nil, map[string]any{"claims": claims, "event_ids": ids, "max_conns": config.MaxConns})

	t.Run("queued replay", func(t *testing.T) {
		heldAt, finish := diagnostic.hold(t, diagnostic.context(ctx, "queued-holder"), pool, held)
		replay := diagnostic.context(ctx, "queued-replay")
		diagnostic.record(replay, nil, "replay.call", "", nil, nil)
		err := w.replayTerminal(replay, claims, budget)
		returned := time.Now()
		diagnostic.record(replay, nil, "replay.return", "", err, map[string]any{
			"returned_at": returned.UTC().Format(time.RFC3339Nano), "since_held_ns": returned.Sub(heldAt).Nanoseconds(),
			"facts": handler.facts(), "fact_count": len(handler.facts()),
		})
		if err != nil {
			t.Fatalf("a replay waiting %s behind the pool's one connection, on a %s budget = %v, want it done: the wait is not the budget's", held, budget, err)
		}
		if waited := returned.Sub(heldAt); waited < held {
			t.Fatalf("the replay finished %s after the connection was taken, want after the %s it was held: it did not queue, so this proves nothing", waited, held)
		}
		if got := len(handler.facts()); got != len(claims) {
			t.Fatalf("the replay applied %d facts, want %d", got, len(claims))
		}
		if err := finish(); err != nil {
			t.Fatalf("the transaction that held the connection: %v", err)
		}
	})

	t.Run("slow read-only work still reaches the 500ms deadline", func(t *testing.T) {
		control := diagnostic.context(ctx, "slow-read-only-control")
		bounded, cancel := pg.BoundAfterAcquire(control, replayAcquire, budget)
		defer cancel()
		entered := false
		var callbackErr error
		var callbackElapsed time.Duration
		diagnostic.record(bounded, nil, "slow_read.call", "", nil, nil)
		err := store.TransactWith(bounded, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(work context.Context, tx pgx.Tx) error {
			entered = true
			diagnostic.record(work, tx.Conn(), "slow_read.callback.start", "", nil, nil)
			started := time.Now()
			_, callbackErr = tx.Exec(work, "select pg_sleep($1)", held.Seconds())
			callbackElapsed = time.Since(started)
			diagnostic.record(work, tx.Conn(), "slow_read.callback.end", "", callbackErr, map[string]any{"work_elapsed_ns": callbackElapsed.Nanoseconds()})
			return callbackErr
		})
		diagnostic.record(bounded, nil, "slow_read.return", "", err, nil)
		var begun pg.BegunWriteError
		if !entered || callbackErr == nil || !errors.Is(err, context.DeadlineExceeded) || !errors.As(err, &begun) || !begun.WriteBegun() {
			t.Fatalf("a no-holder read-only sleep of %s with a %s work deadline = %v (callback entered %v, query %v), want a begun transaction cut by its work deadline", held, budget, err, entered, callbackErr)
		}
		if errors.Is(err, pg.ErrAcquireBound) {
			t.Fatalf("a read-only query cut after BEGIN = %v, want a work timeout, not ErrAcquireBound", err)
		}
		if callbackElapsed >= held {
			t.Fatalf("the read-only sleep returned after %s, want the %s work deadline before its %s sleep", callbackElapsed, budget, held)
		}
	})

	t.Run("short acquire bound has no BEGIN", func(t *testing.T) {
		_, finish := diagnostic.hold(t, diagnostic.context(ctx, "short-acquire-holder"), pool, held)
		control := diagnostic.context(ctx, "short-acquire-control")
		bounded, cancel := pg.BoundAfterAcquire(control, 300*time.Millisecond, budget)
		defer cancel()
		diagnostic.record(bounded, nil, "short_acquire.applied.call", "", nil, nil)
		applied, err := intake.Applied(bounded, pool, terminalSource, ids)
		diagnostic.record(bounded, nil, "short_acquire.applied.return", "", err, map[string]any{"applied": applied})
		if !errors.Is(err, pg.ErrAcquireBound) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a read queued behind the one connection with a 300ms acquire bound = %v, want ErrAcquireBound naming the deadline", err)
		}
		var begun pg.BegunWriteError
		begins, handouts := diagnostic.counts("short-acquire-control")
		if (errors.As(err, &begun) && begun.WriteBegun()) || begins != 0 || handouts != 0 {
			t.Fatalf("a read cut in acquisition = %v, BEGIN starts %d, handouts %d; want no begun transaction, BEGIN, or handout", err, begins, handouts)
		}
		if err := finish(); err != nil {
			t.Fatalf("the transaction that held the connection: %v", err)
		}
	})

	t.Run("unbounded no-holder Applied read is diagnostic only", func(t *testing.T) {
		control := diagnostic.context(ctx, "unbounded-no-holder-read")
		diagnostic.record(control, nil, "unbounded_no_holder.applied.call", "", nil, nil)
		started := time.Now()
		applied, err := intake.Applied(control, pool, terminalSource, ids)
		elapsed := time.Since(started)
		diagnostic.record(control, nil, "unbounded_no_holder.applied.return", "", err, map[string]any{"elapsed_read_ns": elapsed.Nanoseconds(), "applied": applied})
		t.Logf("diagnostic only: unbounded no-holder Applied read in %s: applied=%v error=%v", elapsed, applied, err)
	})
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
		for ; address == ""; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(answerBy) {
				return
			}
			record.mu.Lock()
			address = record.address
			record.mu.Unlock()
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
