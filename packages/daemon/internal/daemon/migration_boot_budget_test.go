package daemon

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestDaemonCompletesAMigrationLongerThanTheOrdinaryBootBudget(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	ctx := testwait.Context(t)
	pool, err := pgxpool.New(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	back, err := migrations.WayBack(20261211095539)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, back, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ('dispatch_message', 'LEGION-1', '{}', 0, now(), '')`); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `lock table outbox in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	bootCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.beforeServingLatched = func(context.Context) { close(ready) }
	o.bootTimeout = 5 * time.Second
	done := make(chan error, 1)
	go func() { done <- run(bootCtx, cfg, quietLogger(), bootEnviron(cfg, o)) }()
	exited := false
	t.Cleanup(func() {
		cancel()
		if !exited {
			select {
			case err := <-done:
				if err != nil {
					t.Logf("the daemon stopped: %v", err)
				}
			case <-time.After(time.Minute):
				t.Error("daemon did not stop")
			}
		}
	})
	testwait.Eventually(t, "migration waiting for the outbox lock", func() bool {
		select {
		case err := <-done:
			exited = true
			t.Fatalf("daemon exited before the migration blocked: %v", err)
		default:
		}
		waiting, err := outboxMigrationWaits(ctx, pool)
		return err == nil && waiting
	})
	start := time.Now()
	select {
	case err := <-done:
		exited = true
		t.Fatalf("daemon exited while the outbox migration was blocked: %v", err)
	case <-ready:
		t.Fatal("daemon served before the outbox migration completed")
	case <-time.After(o.bootTimeout + time.Second):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case err := <-done:
		exited = true
		t.Fatalf("daemon exited after the outbox lock was released: %v", err)
	case <-ctx.Done():
		t.Fatal("daemon did not serve after the migration lock was released")
	}
	resp, err := http.Get("http://127.0.0.1:" + fmt.Sprint(cfg.Port) + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d, want 200", resp.StatusCode)
	}
	var project string
	if err := pool.QueryRow(ctx, `select project from outbox where issue='LEGION-1'`).Scan(&project); err != nil {
		t.Fatal(err)
	}
	if project != "LEGION" {
		t.Fatalf("migrated project = %q, want LEGION", project)
	}
	t.Logf("outbox migration held for %s, longer than the boot budget %s", time.Since(start), o.bootTimeout)
}

func TestDaemonShutdownCancelsABlockedMigration(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	ctx := testwait.Context(t)
	pool, err := pgxpool.New(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	back, err := migrations.WayBack(20261211095539)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, back, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `lock table outbox in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	bootCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(bootCtx, cfg, quietLogger(), bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{})))
	}()
	exited := false
	t.Cleanup(func() {
		cancel()
		if !exited {
			select {
			case err := <-done:
				if err != nil {
					t.Logf("the daemon stopped: %v", err)
				}
			case <-time.After(time.Minute):
				t.Error("daemon did not stop")
			}
		}
	})
	testwait.Eventually(t, "migration waiting for the outbox lock", func() bool {
		select {
		case err := <-done:
			exited = true
			t.Fatalf("daemon exited before the migration blocked: %v", err)
		default:
		}
		waiting, err := outboxMigrationWaits(ctx, pool)
		return err == nil && waiting
	})
	cancel()
	select {
	case err := <-done:
		exited = true
		if err != nil {
			t.Fatalf("daemon shutdown during migration returned %v, want a clean stop", err)
		}
	case <-ctx.Done():
		t.Fatal("daemon did not stop after shutdown canceled its blocked migration")
	}
	testwait.Eventually(t, "migration's server-side lock request ended", func() bool {
		waiting, err := outboxMigrationWaits(ctx, pool)
		return err == nil && !waiting
	})
}

// outboxMigrationWaits is whether a session waits for the access exclusive lock on outbox that the migration takes. It
// reads the locks of its own database alone: pg_locks holds those of every database on the server, and two clones of
// one template give outbox the same oid.
func outboxMigrationWaits(ctx context.Context, pool *pgxpool.Pool) (bool, error) {
	var waiting bool
	err := pool.QueryRow(ctx, `select exists(select 1 from pg_locks where relation='outbox'::regclass and mode='AccessExclusiveLock' and not granted
		and database=(select oid from pg_database where datname=current_database()))`).Scan(&waiting)
	return waiting, err
}

// TestTheOutboxWaitIsReadInItsOwnDatabase: two clones of one template give outbox the same oid, so a wait for outbox in
// one clone is no wait in the other. The control reads the same wait in the clone where it is.
func TestTheOutboxWaitIsReadInItsOwnDatabase(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	var clones [2]*pgxpool.Pool
	var oids [2]uint32
	for i := range clones {
		pool, err := pgxpool.New(ctx, testpg.Clone(t, "legion_daemon_run"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		if err := pool.QueryRow(ctx, `select 'outbox'::regclass::oid`).Scan(&oids[i]); err != nil {
			t.Fatal(err)
		}
		clones[i] = pool
	}
	if oids[0] != oids[1] {
		t.Fatalf("outbox has the oids %d and %d in two clones of one template, want one oid: the two reads must name the same table", oids[0], oids[1])
	}
	waits, quiet := clones[0], clones[1]
	held, err := waits.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Rollback(context.Background()) }()
	if _, err := held.Exec(ctx, `lock table outbox in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- pgx.BeginFunc(ctx, waits, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `lock table outbox in access exclusive mode`)
			return err
		})
	}()
	testwait.Eventually(t, "a second session of the first clone to wait for outbox", func() bool {
		waiting, err := outboxMigrationWaits(ctx, waits)
		return err == nil && waiting
	})
	if waiting, err := outboxMigrationWaits(ctx, quiet); err != nil || waiting {
		t.Errorf("in the clone where nobody waits, a session waits for outbox: %t (%v); want none", waiting, err)
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the waiting session's lock", done); err != nil {
		t.Fatalf("the waiting session: %v", err)
	}
}
