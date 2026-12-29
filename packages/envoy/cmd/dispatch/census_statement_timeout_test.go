package main

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const censusRunnerPIDQuery = `select pid from pg_stat_activity where datname = current_database() and application_name = $1`

// The decisions snapshot is the second connection of census --store. It keeps the
// command's unbounded statement timeout after the first store snapshot closes. The test reads and
// holds on a pool that keeps the role's normal default, so of the statements that do not wait only
// the census's own connect, begin and set local run at the short one.
//
//nolint:paralleltest // the census starts under the 200 ms role default storetest.SetRoleDefault sets (storetest.LockWaitRoleDefault), a wall-clock bound parallel tests' load could reach before the census lifts it.
func TestTheDecisionsCensusRunsWithNoStatementTimeout(t *testing.T) {
	ctx := context.Background()
	staleDatabase := storetest.Open(t)
	config, err := pgx.ParseConfig(staleDatabase.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("parse the stale census connection: %v", err)
	}
	config.RuntimeParams["application_name"] = decisionsCensusApplicationName
	stale, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the stale census backend: %v", err)
	}
	t.Cleanup(func() { _ = stale.Close(context.Background()) })
	database := storetest.Open(t)
	own := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["statement_timeout"] = strconv.FormatInt(store.RoleStatementTimeout.Milliseconds(), 10) + "ms"
	})
	storetest.SetRoleDefault(t, database, storetest.LockWaitRoleDefault)
	var unrelatedPID uint32
	err = storetest.WithoutStatementTimeout(ctx, own.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, censusRunnerPIDQuery, decisionsCensusApplicationName).Scan(&unrelatedPID)
	})
	if err == nil {
		t.Fatalf("the census lookup sees unrelated backend %d (stale backend %d), want no backend before this census starts", unrelatedPID, stale.PgConn().PID())
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("check for an unrelated census backend: %v", err)
	}
	holder, err := own.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds artifact_versions: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `set local statement_timeout = 0`); err != nil {
		t.Fatalf("lift the holder's statement_timeout: %v", err)
	}
	if _, err := holder.Exec(ctx, `lock table artifact_versions in access exclusive mode`); err != nil {
		t.Fatalf("hold artifact_versions: %v", err)
	}
	type answer struct {
		census graphcensus.DecisionsCensus
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		census, err := readDecisionsCensus(ctx, database.Pool.Config().ConnString())
		answered <- answer{census, err}
	}()
	pid := testwait.Until(t, "the decisions census's backend to connect, or the census to answer", func() (uint32, bool) {
		select {
		case early := <-answered:
			t.Fatalf("the decisions census answered %v before its backend was seen", early.err)
		default:
		}
		var pid uint32
		err := storetest.WithoutStatementTimeout(ctx, own.Pool, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, censusRunnerPIDQuery, decisionsCensusApplicationName).Scan(&pid)
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatalf("read the decisions census's backend: %v", err)
		}
		return pid, true
	})
	if early, answeredFirst := storetest.WaitForQueuedBehind(t, holder, pid, answered); answeredFirst {
		t.Fatalf("the decisions census answered %v before it queued behind artifact_versions", early.err)
	}
	storetest.HoldPastTheDefault(t)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let artifact_versions go: %v", err)
	}
	got := testwait.Receive(t, "the decisions census to answer once the lock was let go", answered)
	if got.err != nil {
		t.Fatalf("the decisions census failed after waiting past the role's default: %v", got.err)
	}
	if got.census.Documents != 0 || got.census.UnconvertedSections != 0 || len(got.census.SpecsWithMovedAnswers) != 0 {
		t.Fatalf("the empty database's decisions census = %+v, want no documents, sections or moved answers", got.census)
	}
}
