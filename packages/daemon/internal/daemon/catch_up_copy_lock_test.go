package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

func duringAPass(t *testing.T, pool *store.Pool, pass longPass, write func() error) error {
	t.Helper()
	ended := make(chan error, 1)
	if err := pass(t.Context(), pool, func(context.Context, pgx.Tx) error {
		go func() { ended <- write() }()
		testwait.Eventually(t, "the write to wait for the pass, or to end", func() bool {
			var waiting int
			err := pool.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&waiting)
			return len(ended) == 1 || err == nil && waiting+pool.FactGateWaiting() == 1
		})
		if len(ended) == 1 {
			t.Error("the write ended during the pass")
		}
		var writers int
		if err := pool.QueryRow(t.Context(), `select count(distinct pid) from pg_locks join pg_stat_activity using (pid)
			where datname = current_database() and backend_type = 'client backend' and mode in ('RowShareLock', 'RowExclusiveLock')`).Scan(&writers); err != nil || writers != 0 {
			t.Errorf("%d transactions had written or locked a row while the write waited for the pass (%v), want none", writers, err)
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
		"the copy that a receipt timeout asks for": func(c *publishedCatchUp) func() error {
			row, notice := leaseCatchUp(c.t, c.pool, c.runner.records, "INFRA-12", c.clock)
			return func() error {
				return c.runner.noticeAnswered(c.t.Context(), row, notice, treeSnapshot{}, storedArchitect(c.t, "INFRA-12"), c.sent.key,
					notify.Published{}, confirmedAnswer(notify.ReasonReceiptTimeout, "ses_infra_architect"))
			}
		},
		"the answer that nobody read it": func(c *publishedCatchUp) func() error {
			row, notice := leaseCatchUp(c.t, c.pool, c.runner.records, "INFRA-12", c.clock)
			c.runner.notices = &answeredSend{answer: func(outboxPublish) (notify.Published, error) {
				return notify.Published{}, &notify.EndedError{Reason: listenerwire.ReasonExpired}
			}}
			return func() error { return c.runner.notice(c.t.Context(), row, notice) }
		},
		"the narrowing of a start's task": func(c *publishedCatchUp) func() error {
			named, err := json.Marshal(record.KeptDecisions{Decisions: []record.DecisionMark{c.answer.Mark()}})
			if err != nil {
				c.t.Fatal(err)
			}
			w := &workflowRuntime{pool: c.pool, records: c.runner.records, engine: c.runner.engine}
			architect := supervise.Claim{Token: storedArchitect(c.t, "INFRA-12"), Tree: "INFRA-12", Issue: "INFRA-12", Role: claim.RoleArchitect}
			return func() error {
				_, _, _, err := w.rootTask(c.t.Context(), architect, supervise.Delivery{ID: "outbox:1", Task: "a person decided", Kept: named})
				return err
			}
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
