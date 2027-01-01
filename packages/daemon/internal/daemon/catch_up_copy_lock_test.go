package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

type longPass func(context.Context, store.TxPool, func(context.Context, pgx.Tx) error) error

var longPasses = map[string]longPass{
	"under the tree lock": func(ctx context.Context, pool store.TxPool, write func(context.Context, pgx.Tx) error) error {
		return store.TransactScoped(ctx, pool, "a long pass", treelock.Exclusive(), write)
	},
	"of admission": store.TransactAdmission,
}

func settledRows(t *testing.T, pool *store.Pool) (rows [2]int64) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select count(*), coalesce(max(written::text::bigint), 0) from (
		select xmin from parked_decisions union all select xmin from readmitted_approvals union all select xmin from processed_events
		where source <> 'outbox-notice-published') settled (written)`).Scan(&rows[0], &rows[1]); err != nil {
		t.Fatalf("read which transactions wrote what a settlement writes: %v", err)
	}
	return rows
}

func duringAPass(t *testing.T, pool *store.Pool, pass longPass, write func() error) error {
	t.Helper()
	ended := make(chan error, 1)
	before := settledRows(t, pool)
	if err := pass(t.Context(), pool, func(context.Context, pgx.Tx) error {
		go func() { ended <- write() }()
		testwait.Eventually(t, "the write to wait for the pass, or to end", func() bool {
			var waiting int
			err := pool.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&waiting)
			return len(ended) == 1 || err == nil && waiting+pool.FactGateWaiting() == 1
		})
		if len(ended) == 1 {
			t.Error("the write ended during the pass")
			return nil
		}
		var writers int
		if err := pool.QueryRow(t.Context(), `select count(distinct pid) from pg_locks join pg_stat_activity using (pid)
			where datname = current_database() and backend_type = 'client backend' and mode in ('RowShareLock', 'RowExclusiveLock')`).Scan(&writers); err != nil || writers != 0 {
			t.Errorf("%d transactions had written or locked a row while the write waited for the pass (%v), want none", writers, err)
		}
		if after := settledRows(t, pool); after != before {
			t.Errorf("the rows a settlement writes and their newest writer went from %v to %v before the write waited for the pass, want no write", before, after)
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
		"the end of a catch-up whose holder takes no message of its kind": func(c *publishedCatchUp) func() error {
			row, notice := leaseCatchUp(c.t, c.pool, c.runner.records, "INFRA-12", c.clock)
			c.runner.notices = &answeredSend{answer: func(outboxPublish) (notify.Published, error) {
				return notify.Published{}, notify.ErrRefusedByHolder{Holder: "ses_infra_architect"}
			}}
			if err := c.runner.notice(c.t.Context(), row, notice); err != nil {
				c.t.Fatalf("send the catch-up to a holder that takes none: %v", err)
			}
			return func() error { return c.runner.finish(c.t.Context(), row, nil) }
		},
		"the end of a catch-up that is refused for what it holds": func(c *publishedCatchUp) func() error {
			row, _ := leaseCatchUp(c.t, c.pool, c.runner.records, "INFRA-12", c.clock)
			return func() error {
				return c.runner.finishRefused(c.t.Context(), row, notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "too_large"})
			}
		},
		"the end of a start that names the decisions": func(c *publishedCatchUp) func() error {
			kept := &record.KeptDecisions{Decisions: []record.DecisionMark{c.answer.Mark()}}
			var start int64
			c.write("hand what the catch-up names to a start", func(ctx context.Context, tx pgx.Tx) error {
				if _, err := c.runner.records.ReleaseKeptClaims(ctx, tx, c.row.ID); err != nil {
					return err
				}
				if err := c.runner.engine.EnqueueNaming(ctx, tx, "INFRA-12", "INFRA-12", record.SuperviseRequest{Op: "start", Tree: "INFRA-12",
					Role: claim.RoleArchitect, Generation: 1, Task: "a person decided", Kept: kept}, kept, c.clock); err != nil {
					return err
				}
				return tx.QueryRow(ctx, "select max(id) from outbox where kind = 'supervise'").Scan(&start)
			})
			row := claimedRow(c.t, c.runner, start)
			return func() error { return c.runner.finish(c.t.Context(), row, nil) }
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
	for name, end := range map[string]func(context.Context, *outbox, record.OutboxRow) error{
		"the end of a catch-up that names only an approval": func(ctx context.Context, r *outbox, row record.OutboxRow) error { return r.finish(ctx, row, nil) },
		"the end of a catch-up that names only an approval and is refused for what it holds": func(ctx context.Context, r *outbox, row record.OutboxRow) error {
			return r.finishRefused(ctx, row, notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "too_large"})
		},
	} {
		for held, pass := range longPasses {
			t.Run(name+", during a pass "+held, func(t *testing.T) {
				t.Parallel()
				c := &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t), review: record.ParkedDecision{Artifact: "artifact-spec"}}
				c.root(phase.Implementing, "in_progress")
				c.gates(record.DesignStepSpec)
				c.approve(7)
				c.write("keep only an approval, and queue the catch-up that names it", func(ctx context.Context, tx pgx.Tx) error {
					if err := c.runner.records.KeepReadmittedApproval(ctx, tx, "INFRA-12", record.KeptApproval{
						Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: 7, Latest: 8}); err != nil {
						return err
					}
					return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
				})
				row, notice := leaseCatchUp(t, c.pool, c.runner.records, "INFRA-12", c.clock)
				if kept := notice.CatchUp.Kept; kept == nil || len(kept.Decisions) != 0 || kept.Approved != 7 {
					t.Fatalf("UNKNOWN: the catch-up names %+v, want the approval alone", kept)
				}
				if err := duringAPass(t, c.pool, pass, func() error { return end(t.Context(), c.runner, row) }); err != nil {
					t.Fatalf("end the catch-up: %v", err)
				}
			})
		}
	}
}

func TestTheEndOfARowThatNamesNoDecisionWaitsForNoPass(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(context.Context, *outbox, record.OutboxRow) error{
		"a finish": func(ctx context.Context, r *outbox, row record.OutboxRow) error { return r.finish(ctx, row, nil) },
		"a refusal for what it holds": func(ctx context.Context, r *outbox, row record.OutboxRow) error {
			return r.finishRefused(ctx, row, notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "too_large"})
		},
	} {
		for held, pass := range longPasses {
			t.Run(name+", during a pass "+held, func(t *testing.T) {
				t.Parallel()
				runner, id, _ := queueWorkingArchitectsNotice(t, newListenerStandIn(t, 0, ""))
				row := claimedRow(t, runner, id)
				if err := pass(t.Context(), runner.pool, func(context.Context, pgx.Tx) error {
					ctx, cancel := context.WithTimeout(t.Context(), testwait.Bounded(t, 30*time.Second, time.Second))
					defer cancel()
					return end(ctx, runner, row)
				}); err != nil {
					t.Fatalf("end a notice that names no decision: %v", err)
				}
				if _, waits := outboxRowOf(t, runner.pool, id); waits {
					t.Fatal("the row is still in the outbox")
				}
			})
		}
	}
}
