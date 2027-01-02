package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
