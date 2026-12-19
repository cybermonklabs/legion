package daemon

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A claim's failure that queues on the fact serializer for longer than the boot's budget is
// applied: the fact waits its turn and is applied once the serializer is free, as every fact of
// the intake does (intake.HandlerLimitFor gives a message at least ten minutes for the same wait).
// The serializer is a queue behind every fact of the project, so a wait of tens of seconds is load
// and not a fault, and INFRA-3169 measured `pg_advisory_xact_lock` as the costliest statement of
// its window. A live terminal fact the daemon gives up on is left unapplied until the next boot,
// logged at ERROR and alerted (terminalUnapplied): a slow fact would then cost the claim's fact
// until a restart, and a person's alert, for load and no fault.
//
// The test holds the serializer until Postgres shows the terminal fact waiting on it (pg_locks,
// lockwaittest), then frees it, and reads the context the fact was applied under and its
// transaction's lock_timeout, statement_timeout and transaction_timeout. A context that cannot be
// cancelled (no Done channel: no deadline, no timer, no caller that cancels it), in a transaction
// with none of those timeouts, is one that no wait on the serializer can end, however long the
// facts queued ahead of it take. The bound a live terminal fact had at 52f51bd6, bootTimeout (the
// bound the boot's replay gives each fact), is a deadline on that context, and a timer that cancels
// it after bootTimeout is a Done channel: the test fails on either. It does not read a bound that
// intake.SerializeFacts would put on its own lock statement alone, which that function's own code
// is the place to see.
func TestALiveTerminalFactQueuedPastTheBootBudgetIsApplied(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &deadlineReadingFactHandler{}
	logged := &testlog.Buffer{}
	log := slog.New(slog.NewJSONHandler(logged, nil))
	alerts, err := alertline.NewRoute(context.Background(), log, "LEGION", "")
	if err != nil {
		t.Fatal(err)
	}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: log, alerts: alerts, dispatchProject: "LEGION",
		failed: make(chan error, 1), limits: replayLimits}
	token, err := claim.NewToken("legion", "LEGION-1001", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	failed := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1001", Issue: "LEGION-1001", Role: claim.RoleTester, Generation: 1,
		State: supervise.StateFailed, Failure: "pane exited", FailureCause: supervise.CauseNeverRegistered, Budgets: supervise.Budgets{LaunchFailures: 3}}

	live, err := pool.BeginTx(pg.InClass(context.Background(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = live.Rollback(context.Background()) }()
	if err := intake.SerializeFacts(context.Background(), live); err != nil {
		t.Fatalf("take the fact lock as a long live fact does: %v", err)
	}

	applied := make(chan struct{})
	go func() {
		defer close(applied)
		w.terminal(failed, supervise.StateFailed)
	}()
	// The test's database is its own (isolatedOutboxPool), so a backend of it waiting on an
	// advisory lock is the terminal fact queued on the serializer the test holds.
	testwait.Eventually(t, "the terminal fact to wait on the fact serializer", func() bool {
		var waiting int
		if err := pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting); err != nil {
			t.Fatalf("count the backends waiting on the fact serializer: %v", err)
		}
		return waiting == 1
	})
	if err := live.Rollback(context.Background()); err != nil {
		t.Fatalf("free the fact lock: %v", err)
	}

	held, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, 30*time.Second, time.Second))
	defer cancel()
	select {
	case <-applied:
	case <-held.Done():
		t.Fatalf("the terminal fact had not returned %s after the serializer was freed", 30*time.Second)
	}
	if unapplied, alerted := jsonLines(t, logged, terminalUnappliedLine), jsonLines(t, logged, alertline.Message); len(unapplied) != 0 || len(alerted) != 0 {
		t.Fatalf("a failure fact that waited on the serializer was left unapplied (%+v) and alerted (%+v), want it applied", unapplied, alerted)
	}
	want := intake.ClaimFailed{Issue: failed.Issue, Role: failed.Role, Reason: failed.Failure, Cause: failed.FailureCause, Budgets: failed.Budgets, Limits: replayLimits}
	if facts := handler.facts(); len(facts) != 1 || facts[0] != want {
		t.Fatalf("facts applied = %#v, want the one failure once the serializer was free", facts)
	}
	if deadlines := handler.deadlinesSeen(); len(deadlines) != 0 {
		t.Fatalf("the terminal fact was applied under a context with the deadlines %v, want none: a fact queued on the serializer past its "+
			"deadline is given up and left unapplied, as one bounded by bootTimeout (%s) was at 52f51bd6", deadlines, bootTimeout)
	}
	if cancellable := handler.cancellableSeen(); cancellable != 0 {
		t.Fatalf("the terminal fact was applied under a context that can be cancelled (%d of %d facts), want one that carries no "+
			"cancellation (workflowRuntime.terminal): a timer or a caller that cancels it gives the fact up queued on the serializer, "+
			"and that leaves it unapplied as a deadline would", cancellable, len(handler.facts()))
	}
	if limits := handler.timeoutsSeen(); len(limits) != 0 {
		t.Fatalf("the terminal fact's transaction carried %v, want no lock_timeout, statement_timeout or transaction_timeout: Postgres "+
			"ends a wait on the serializer past any of them, which gives the fact up as a deadline on its context would", limits)
	}
}

// deadlineReadingFactHandler is outboxFactHandler that also records, for each fact it applies, how
// far ahead the deadline of the context it applies the fact under lies, where that context has
// one; whether that context can be cancelled at all (a Done channel), which a timer can do with no
// deadline; and each lock_timeout, statement_timeout or transaction_timeout its transaction carries
// other than 0 (none): Postgres ends the transaction's wait on the serializer past any of them, as
// a deadline would.
type deadlineReadingFactHandler struct {
	outboxFactHandler
	deadlineMu  sync.Mutex
	deadlines   []time.Duration
	cancellable int
	timeouts    []string
}

func (h *deadlineReadingFactHandler) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	settings := []string{"lock_timeout", "statement_timeout", "transaction_timeout"}
	values := make([]string, len(settings))
	if err := tx.QueryRow(ctx, "select current_setting($1), current_setting($2), current_setting($3)", settings[0], settings[1], settings[2]).
		Scan(&values[0], &values[1], &values[2]); err != nil {
		return intake.Result{}, err
	}
	h.deadlineMu.Lock()
	if deadline, ok := ctx.Deadline(); ok {
		h.deadlines = append(h.deadlines, time.Until(deadline).Round(time.Second))
	}
	if ctx.Done() != nil {
		h.cancellable++
	}
	for at, value := range values {
		if value != "0" {
			h.timeouts = append(h.timeouts, settings[at]+" "+value)
		}
	}
	h.deadlineMu.Unlock()
	return h.outboxFactHandler.Apply(ctx, tx, fact)
}

func (h *deadlineReadingFactHandler) deadlinesSeen() []time.Duration {
	h.deadlineMu.Lock()
	defer h.deadlineMu.Unlock()
	return append([]time.Duration(nil), h.deadlines...)
}

func (h *deadlineReadingFactHandler) cancellableSeen() int {
	h.deadlineMu.Lock()
	defer h.deadlineMu.Unlock()
	return h.cancellable
}

func (h *deadlineReadingFactHandler) timeoutsSeen() []string {
	h.deadlineMu.Lock()
	defer h.deadlineMu.Unlock()
	return append([]string(nil), h.timeouts...)
}
