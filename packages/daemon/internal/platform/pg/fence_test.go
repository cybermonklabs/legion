package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func beginOn(t *testing.T, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// TryLeaderKey takes the key an epoch take holds exclusively and a gated write holds shared: it
// answers false while either holds the project's key, true for another project's free key, and
// once it took a key a gated write of that project waits for its transaction.
func TestTryLeaderKeyTakesTheKeyOfTheEpochTakeAndTheGatedWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	observer := observerOf(t, testdb.Database(t, "legion_pg_fence_try"))
	taker, writer, prober := beginOn(t, observer), beginOn(t, observer), beginOn(t, observer)
	if err := TakeLock(ctx, taker, KeyLeader, "FENCETAKEN"); err != nil {
		t.Fatalf("take the leader key the way an epoch take does: %v", err)
	}
	if _, err := writer.Exec(ctx, takeLeaderShared, "FENCEWRITTEN"); err != nil {
		t.Fatalf("take the leader key the way a gated write does: %v", err)
	}

	for _, row := range []struct {
		project string
		want    bool
	}{{"FENCETAKEN", false}, {"FENCEWRITTEN", false}, {"FENCEFREE", true}} {
		took, err := TryLeaderKey(ctx, prober, row.project)
		if err != nil || took != row.want {
			t.Errorf("TryLeaderKey of %s = %t, %v; want %t", row.project, took, err, row.want)
		}
	}
	if _, err := writer.Exec(ctx, "set local lock_timeout = '100ms'"); err != nil {
		t.Fatal(err)
	}
	var waited *pgconn.PgError
	if _, err := writer.Exec(ctx, takeLeaderShared, "FENCEFREE"); !errors.As(err, &waited) || waited.Code != "55P03" {
		t.Errorf("a gated write of the key TryLeaderKey took = %v, want it to wait until its lock timeout (55P03)", err)
	}
}

// AdmitLeaderWrites gives a transaction both facts the leader_admission trigger reads: a write of
// leader after it is admitted, while a transaction that holds only the migration lock, or only the
// admission contract, is refused.
func TestAdmitLeaderWritesIsWhatTheLeaderAdmissionTriggerAsksOfAWrite(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	dsn := testdb.Database(t, "legion_pg_fence_admit")
	pool, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Migrate(ctx, all); err != nil {
		t.Fatalf("migrate the database that holds the leader_admission trigger: %v", err)
	}
	observer := observerOf(t, dsn)
	const write = `insert into leader (project, epoch) values ('FENCEADMIT', 1)
		on conflict (project) do update set epoch = leader.epoch + 1, boot = null`

	for _, row := range []struct {
		name    string
		prepare []string
	}{
		{name: "the migration lock alone", prepare: []string{takeMigrate}},
		{name: "the admission contract alone", prepare: []string{"select set_config('legion.leader_admission', '" + LeaderAdmissionContract + "', true)"}},
	} {
		tx := beginOn(t, observer)
		for _, statement := range row.prepare {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", row.name, err)
			}
		}
		var refused *pgconn.PgError
		if _, err := tx.Exec(ctx, write); !errors.As(err, &refused) || refused.Code != "LGA01" {
			t.Errorf("control: a write of leader with %s = %v, want leader_admission's refusal (LGA01)", row.name, err)
		}
	}
	admitted := beginOn(t, observer)
	if err := AdmitLeaderWrites(ctx, admitted); err != nil {
		t.Fatalf("AdmitLeaderWrites: %v", err)
	}
	for range 2 {
		if _, err := admitted.Exec(ctx, write); err != nil {
			t.Fatalf("a write of leader after AdmitLeaderWrites: %v", err)
		}
	}
	if err := admitted.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var epoch int64
	if err := observer.QueryRow(ctx, "select epoch from leader where project = 'FENCEADMIT'").Scan(&epoch); err != nil || epoch != 2 {
		t.Errorf("the admitted insert and update left epoch %d, %v; want 2", epoch, err)
	}
}
