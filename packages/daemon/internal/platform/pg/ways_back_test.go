package pg

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestAWaysBackStatementRunsAsOneStatementOrNotAtAll(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := classPool(t, 2)
	err := pool.WaysBack(ctx, func(ctx context.Context, tx *MigrationTx) error {
		_, err := tx.ExecStatement(ctx, "create table ways_back_one (id int); create table ways_back_two (id int)")
		return err
	})
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != "42601" {
		t.Fatalf("two statements sent as one = %v, want PostgreSQL's refusal 42601", err)
	}
	var one, two bool
	if err := pool.pool.QueryRow(ctx, `select to_regclass('ways_back_one') is not null, to_regclass('ways_back_two') is not null`).Scan(&one, &two); err != nil {
		t.Fatal(err)
	}
	if one || two {
		t.Fatalf("after the refusal ways_back_one exists %t and ways_back_two %t, want neither", one, two)
	}
	if err := pool.WaysBack(ctx, func(ctx context.Context, tx *MigrationTx) error {
		_, err := tx.ExecStatement(ctx, "create table ways_back_one (id int);")
		return err
	}); err != nil {
		t.Fatalf("one statement = %v, want it run", err)
	}
	if err := pool.pool.QueryRow(ctx, `select to_regclass('ways_back_one') is not null`).Scan(&one); err != nil || !one {
		t.Fatalf("ways_back_one exists %t (%v) after its statement ran, want true", one, err)
	}
}

func TestTheWaysBackSayWhetherACommitWhoseReplyWasLostLanded(t *testing.T) {
	t.Parallel()
	write := func(ctx context.Context, tx *MigrationTx) error {
		_, err := tx.Exec(ctx, "insert into commit_probe values (1)")
		return err
	}
	t.Run("unknown where the store cannot be read", func(t *testing.T) {
		t.Parallel()
		rig := newCommitRig(t)
		fired := rig.fault.Cut(commitMatch, testdb.CutAfterCommitRefusing)
		err := rig.pool.WaysBack(context.Background(), write)
		testdb.Met(t, fired)
		if !errors.Is(err, ErrCommitOutcomeUnknown) {
			t.Fatalf("WaysBack = %v, want %v: the reply was lost and no read of the outcome could connect", err, ErrCommitOutcomeUnknown)
		}
		rig.waitVisible(t)
	})
	t.Run("committed where the store says so", func(t *testing.T) {
		t.Parallel()
		rig := newCommitRig(t)
		fired := rig.fault.Cut(commitMatch, testdb.CutAfterCommit)
		err := rig.pool.WaysBack(context.Background(), write)
		testdb.Met(t, fired)
		if err != nil {
			t.Fatalf("WaysBack = %v, want nil: the reply was lost and the store says the transaction committed", err)
		}
		rig.waitVisible(t)
	})
	// A transaction that took no transaction ID wrote nothing, so whether its commit landed changes
	// nothing: WaysBack reads no outcome, and the runner exits 0 where its reply is lost.
	t.Run("nil where the transaction took no ID", func(t *testing.T) {
		t.Parallel()
		rig := newCommitRig(t)
		const match = "as ways_back_took_no_id"
		var xid *string
		fired := rig.fault.Cut(match, testdb.CutAfterCommitRefusing)
		err := rig.pool.WaysBack(context.Background(), func(ctx context.Context, tx *MigrationTx) error {
			return tx.QueryRow(ctx, "select pg_current_xact_id_if_assigned()::text "+match).Scan(&xid)
		})
		testdb.Met(t, fired)
		if xid != nil {
			t.Fatalf("the transaction took the ID %s: the test's premise, a transaction with no ID, does not hold", *xid)
		}
		if err != nil {
			t.Fatalf("WaysBack = %v, want nil: the reply was lost, and a transaction that took no ID wrote nothing", err)
		}
	})
}

func TestWithNoticesHandsOverEachNoticeOfTheServer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var mu sync.Mutex
	var notices []string
	pool, err := Open(ctx, testdb.Database(t, "legion_pg_notices"), WithNotices(func(notice *pgconn.Notice) {
		mu.Lock()
		defer mu.Unlock()
		notices = append(notices, notice.Severity+": "+notice.Message)
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := pool.WaysBack(ctx, func(ctx context.Context, tx *MigrationTx) error {
		_, err := tx.ExecStatement(ctx, `do $$ begin raise notice 'kept requests: %', 'LEGION-7'; end $$;`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(notices, "NOTICE: kept requests: LEGION-7") {
		t.Fatalf("the notices handed over are %q, want the DO block's notice", notices)
	}
}
