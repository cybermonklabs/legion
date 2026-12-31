package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
	if err := pass(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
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
		for _, table := range []string{"outbox", "parked_decisions", "readmitted_approvals"} {
			if _, err := tx.Exec(ctx, "select from "+table+" for update nowait"); err != nil {
				return fmt.Errorf("the write holds a row of %s while it waits for the pass: %w", table, err)
			}
		}
		var own int
		if err := tx.QueryRow(ctx, "select pg_backend_pid()").Scan(&own); err != nil {
			return err
		}
		held, err := pool.Query(t.Context(), `select pid, relation::regclass::text, mode, state, left(query, 160) from pg_locks join pg_stat_activity using (pid)
			where datname = current_database() and backend_type = 'client backend' and mode in ('RowShareLock', 'RowExclusiveLock')`)
		if err != nil {
			return err
		}
		for held.Next() {
			var pid int
			var relation, mode, state, query string
			if err := held.Scan(&pid, &relation, &mode, &state, &query); err != nil {
				return err
			}
			t.Logf("PROBE the pass's own transaction=%t %s on %s, %s, its last query: %s", pid == own, mode, relation, state, query)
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
