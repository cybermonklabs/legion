package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestRootStatusAndStartFailureShareLockOrder(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"serial", "overlap"} {
		t.Run(mode, func(t *testing.T) {
			ctx := testwait.Context(t)
			root := ownerRoot(phase.Admitted, "in_progress")
			fixture := newOwnerBase(t, root)
			native := outboxTreeStore(t, fixture.pool, root.Key)
			token := mustClaimToken(t, root.Key, claim.RoleArchitect)
			putOwnerClaim(t, native, token, root.Tree, root.Key, supervise.StateIdle, "trigger-order-owner")
			if _, err := fixture.pool.Exec(ctx, `insert into core_obligation_tables (core, project, state) values ('workflow', $1, '{}')`, root.Project); err != nil {
				t.Fatal(err)
			}
			identity := supervise.StartObligation{Project: root.Project, Issue: root.Key, Generation: root.Generation, Kind: "step", Subject: root.Key + "/default/5/architect/1", Episode: 1}
			engine := workflow.New(fixture.records, workflow.Config{Project: root.Project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return fixture.at }}, quietLogger(), func(records record.Store, engine *workflow.Engine) workflow.CoreEvents {
				adapter := workflowcore.New(records, engine)
				return workflowcore.NewEvents(workflowcore.Runner(fixture.pool, adapter).WithClock(engine), adapter)
			})
			closeRoot := func() error {
				result, err := intake.ApplyFact(ctx, fixture.pool, "api", "trigger-order-close", intake.CloseRoot{Issue: root.Key, Reason: "synthetic owner close"}, engine)
				if err == nil && result.Refusal != nil {
					return fmt.Errorf("close-root was refused: %+v", result.Refusal)
				}
				return err
			}
			runFailure := func(gate func(pgx.Tx)) error {
				return store.Transact(ctx, native.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					wrote, err := fixture.records.RecordLiveStartFailure(ctx, triggerFailureGate{Tx: tx, beforeClaim: gate}, token, identity, 1, "stale synthetic start observation")
					if err == nil && wrote {
						return errors.New("stale observation wrote a failure to an idle claim")
					}
					return err
				})
			}
			assertClosed := func() {
				t.Helper()
				var status string
				if err := fixture.pool.QueryRow(ctx, `select status from issues where key = $1`, root.Key).Scan(&status); err != nil || status != "done" {
					t.Fatalf("status=%q error=%v, want the native close committed", status, err)
				}
				t.Logf("native close committed status=%s", status)
			}
			if mode == "serial" {
				if err := runFailure(func(pgx.Tx) {}); err != nil {
					t.Fatal(err)
				}
				if err := closeRoot(); err != nil {
					t.Fatal(err)
				}
				assertClosed()
				return
			}
			holder, allowClaim := make(chan uint32, 1), make(chan struct{})
			resume := sync.OnceFunc(func() { close(allowClaim) })
			defer resume()
			failure, closed := make(chan error, 1), make(chan error, 1)
			go func() { failure <- runFailure(func(tx pgx.Tx) { holder <- tx.Conn().PgConn().PID(); <-allowClaim }) }()
			pid := testwait.Receive(t, "actual start-failure writer to hold the composition before its claim lock", holder)
			go func() { closed <- closeRoot() }()
			testwait.Until(t, "native close_root to wait on start-failure writer's workflow composition row", func() (bool, bool) {
				select {
				case err := <-closed:
					t.Fatalf("close returned before observing the required lock edge: %v", err)
				default:
				}
				var blocked bool
				// pg_stat_activity reports the outer issue write while its trigger waits.
				if err := fixture.pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where datname = current_database()
					and wait_event_type = 'Lock' and $1::int = any(pg_blocking_pids(pid))
					and (query like '%core_obligation_tables%' or query like '%insert into issues%' or query like '%update issues%'))`, int(pid)).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				return blocked, blocked
			})
			lockProbe := store.Transact(ctx, native.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var found string
				return tx.QueryRow(ctx, `select token from claims where token = $1 for update nowait`, string(token)).Scan(&found)
			})
			if lockProbe != nil && triggerSQLState(lockProbe) != "55P03" {
				t.Fatalf("claim lock probe could not measure the row: %v", lockProbe)
			}
			t.Logf("actual close is waiting on the start-failure composition lock; claim already locked=%t", lockProbe != nil)
			resume()
			failureErr := testwait.Receive(t, "start-failure writer to return after allowing its claim lock", failure)
			closeErr := testwait.Receive(t, "native close to return after resolving the overlap", closed)
			if triggerSQLState(failureErr) == "40P01" || triggerSQLState(closeErr) == "40P01" {
				t.Fatalf("matched native deadlock SQLSTATE 40P01: close=%v, start-failure=%v", closeErr, failureErr)
			}
			if failureErr != nil || closeErr != nil {
				t.Fatalf("unexpected failure: close=%v, start-failure=%v", closeErr, failureErr)
			}
			if lockProbe != nil {
				t.Fatal("close acquired the claim before the workflow composition")
			}
			assertClosed()
		})
	}
}

func triggerSQLState(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return ""
}

type triggerFailureGate struct {
	pgx.Tx
	beforeClaim func(pgx.Tx)
}

func (tx triggerFailureGate) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "from claims") {
		tx.beforeClaim(tx.Tx)
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}
