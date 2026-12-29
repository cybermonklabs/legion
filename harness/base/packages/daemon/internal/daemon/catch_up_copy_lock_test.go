package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type longPass func(context.Context, store.TxPool, func(context.Context, pgx.Tx) error) error

var longPasses = map[string]longPass{
	"under the tree lock": func(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error {
		return store.TransactScoped(ctx, pool, "a long pass", treelock.Exclusive(), write)
	},
	"of admission": store.TransactAdmission,
}

// duringAPass starts write while pass holds its lock and no row, and answers how write ended after the pass. A write that
// ends during the pass fails the test: it took no lock that the pass holds.
func duringAPass(t *testing.T, pool *store.Pool, pass longPass, write func() error) error {
	t.Helper()
	ended := make(chan error, 1)
	if err := pass(t.Context(), pool, func(context.Context, pgx.Tx) error {
		go func() { ended <- write() }()
		testwait.Eventually(t, "the write to wait for the pass, or to end", func() bool {
			var waiting int
			err := pool.QueryRow(t.Context(), "select count(*) from pg_stat_activity where datname = current_database() and "+lockwaittest.Waiting).Scan(&waiting)
			return len(ended) == 1 || err == nil && waiting+pool.FactGateWaiting() == 1
		})
		if len(ended) == 1 {
			t.Error("the write ended during the pass")
		}
		return nil
	}); err != nil {
		t.Fatalf("run the pass: %v", err)
	}
	return testwait.Receive(t, "the write to end", ended)
}

func TestAWriteOfWhatACatchUpNamesWaitsForAPassBeforeItsFirstRow(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]func(c *publishedCatchUp) func() error{
		"the copy that the listener's report asks for": func(c *publishedCatchUp) func() error {
			report := laneReport{"evt-late", "delivery_failed", c.sent.topic, c.sent.message, c.sent.payload, c.sent.key, "ses_infra_architect"}.envelope(c.t)
			return func() error { return c.runner.rehold(c.t.Context(), report) }
		},
		"the answer that nobody read it": func(c *publishedCatchUp) func() error {
			row, notice := leaseCatchUp(c.t, c.pool, c.runner.records, "INFRA-12", c.clock)
			c.runner.notices = &answeredSend{answer: func(outboxPublish) (notify.Published, error) {
				return notify.Published{}, &notify.EndedError{Reason: listenerwire.ReasonExpired}
			}}
			return func() error { return c.runner.notice(c.t.Context(), row, notice) }
		},
	} {
		for held, pass := range longPasses {
			t.Run(name+", during a pass "+held, func(t *testing.T) {
				t.Parallel()
				c := publishCatchUp(t, record.DecisionDesignApproved)
				c.losesTheAnswer()
				run := write(c)
				if err := duringAPass(t, c.pool, pass, run); err != nil {
					t.Fatalf("write what the catch-up names: %v", err)
				}
			})
		}
	}
}
