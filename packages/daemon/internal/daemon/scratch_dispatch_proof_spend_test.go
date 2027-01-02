package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func scratchBrokerTokenGiveUp(t *testing.T) string {
	deadline, bounded := t.Deadline()
	if bounded {
		deadline = deadline.Add(-testwait.Margin())
	}
	return "DISPATCH_TEST_BROKER_TOKEN_GIVE_UP=" + clock.DeadlineAt(deadline, bounded).String()
}

func TestAScratchDispatchWaitsForAProofStoreSlowerThanTheSpendsOwnBound(t *testing.T) {
	t.Parallel()
	const hold = 2500 * time.Millisecond
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	cfg := brokerConfig(board.base)
	dispatchCall(t, board.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": cfg.Project, "name": "Proof spend"}, nil)
	client := typedPlanDispatchClient(t, cfg)
	ctx := testwait.Context(t)
	holder, watcher := scratchDatabaseConn(t, board.database), scratchDatabaseConn(t, board.database)
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the proof table: %v", err)
	}
	t.Cleanup(func() { _ = held.Rollback(context.Background()) })
	if _, err := held.Exec(ctx, "lock table dpop_proofs in exclusive mode"); err != nil {
		t.Fatalf("hold the proof table: %v", err)
	}
	answered := make(chan error, 1)
	go func() {
		_, err := client.Whoami(ctx)
		answered <- err
	}()
	testwait.Eventually(t, "the request's proof spend to queue behind the held proof table", func() bool {
		select {
		case err := <-answered:
			t.Fatalf("the request answered (%v) before its proof's spend queued behind the held proof table", err)
		default:
		}
		var queued bool
		if err := watcher.QueryRow(ctx, `select exists (select from pg_stat_activity
			where datname = current_database() and query like 'insert into dpop_proofs %' and $1::int = any(pg_blocking_pids(pid)))`,
			int32(holder.PgConn().PID())).Scan(&queued); err != nil {
			t.Fatalf("read the sessions the held proof table blocks: %v", err)
		}
		return queued
	})
	select {
	case err := <-answered:
		t.Fatalf("the request answered (%v) within %s while its proof's spend waited behind the held proof table; want the spend to wait to the test's give-up, past its own 2 s bound", err, hold)
	case <-time.After(hold):
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatalf("release the proof table after %s: %v", hold, err)
	}
	if err := testwait.Receive(t, "the request whose proof's spend waited behind the held proof table", answered); err != nil {
		t.Fatalf("the request whose proof's spend waited %s behind the held proof table answered %v; want its answer once the table was free", hold, err)
	}
}

func scratchDatabaseConn(t *testing.T, database string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}
