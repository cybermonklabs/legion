package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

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
		for held, pass := range map[string]func(context.Context, store.TxPool, func(context.Context, pgx.Tx) error) error{
			"under the tree lock": func(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error {
				return store.TransactScoped(ctx, pool, "a long pass", treelock.Exclusive(), write)
			},
			"of admission": store.TransactAdmission,
		} {
			t.Run(name+", during a pass "+held, func(t *testing.T) {
				t.Parallel()
				c := publishCatchUp(t, record.DecisionDesignApproved)
				c.losesTheAnswer()
				run := write(c)
				ended := make(chan error, 1)
				if err := pass(t.Context(), c.pool, func(ctx context.Context, _ pgx.Tx) error {
					go func() { ended <- run() }()
					c.awaitBlocked(ctx, "the write waiting for the pass", 1, ended)
					return nil
				}); err != nil {
					t.Fatalf("run the pass: %v", err)
				}
				if err := testwait.Receive(t, "the write to end", ended); err != nil {
					t.Fatalf("write what the catch-up names: %v", err)
				}
			})
		}
	}
}
