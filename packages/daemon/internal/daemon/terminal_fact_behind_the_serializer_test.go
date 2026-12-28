package daemon

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/alertline"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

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
		limits: replayLimits}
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
	if err := testpg.TakeExclusive(context.Background(), live); err != nil {
		t.Fatalf("take the project barrier as a long live fact does: %v", err)
	}

	applied := make(chan struct{})
	go func() {
		defer close(applied)
		w.terminal(failed, supervise.StateFailed)
	}()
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
