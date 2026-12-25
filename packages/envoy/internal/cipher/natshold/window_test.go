package natshold_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func releasedRow(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into nats_hold (id, gen, phase, hold_id, reason, updated_at, updated_by, signed_at, sig)
		values (1, 1, 'released', '', 'r', now(), 'operator', now(), 'c2ln')`); err != nil {
		t.Fatal(err)
	}
}

func awaitRowLock(t *testing.T, pool *pgxpool.Pool, returned <-chan error) {
	t.Helper()
	testwait.Until(t, "the second write to wait for the hold row's lock", func() (int, bool) {
		select {
		case err := <-returned:
			t.Fatalf("the second write returned %v while the first held the hold row", err)
		default:
		}
		var waiting int
		if err := pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and query like '%nats_hold%for update%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
}

func TestAnOpenOfTheWindowAndAHoldsStartThatRaceDoNotBothSucceed(t *testing.T) {
	open := func(store natshold.Store, locked func()) error {
		_, err := store.OpenWindow(context.Background(), 0, natshold.Window{WrittenBy: "operator", SignedAt: time.Now(), Sig: "c2ln"}, natshold.WindowJudge{
			Admit:    func(*natshold.Row, *natshold.Window, time.Time) error { locked(); return nil },
			Verified: func(natshold.LogEntry) bool { return true },
		})
		return err
	}
	start := func(store natshold.Store, locked func()) error {
		_, err := store.Move(context.Background(), 1, natshold.Row{Phase: "prepare", HoldID: "h-1", UpdatedBy: "operator", SignedAt: time.Now(), Sig: "c2ln"},
			func(natshold.Row, []natshold.LogEntry) error { locked(); return nil })
		return err
	}
	for _, order := range []struct {
		name          string
		first, second func(natshold.Store, func()) error
		refused       error
		opened, held  int
	}{
		{"the open first", open, start, natshold.ErrWindowBlocks, 1, 0},
		{"the hold's start first", start, open, natshold.ErrNotReleased, 0, 1},
	} {
		t.Run(order.name, func(t *testing.T) {
			pool, schema := testPool(t)
			store := natshold.Store{Pool: pool, Schema: schema}
			releasedRow(t, pool)
			holding, released := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			t.Cleanup(release)
			first, second := make(chan error, 1), make(chan error, 1)
			go func() { first <- order.first(store, func() { close(holding); <-released }) }()
			testwait.Receive(t, "the first write to hold the hold row", holding)
			go func() { second <- order.second(store, func() {}) }()
			awaitRowLock(t, pool, second)
			release()
			if err := testwait.Receive(t, "the first write", first); err != nil {
				t.Fatalf("the first write = %v, want it to land", err)
			}
			if err := testwait.Receive(t, "the second write", second); !errors.Is(err, order.refused) {
				t.Fatalf("the second write = %v, want %v", err, order.refused)
			}
			var opened, held int
			if err := pool.QueryRow(context.Background(), `select (select count(*) from nats_retirement_window), (select count(*) from nats_hold where phase = 'prepare')`).Scan(&opened, &held); err != nil {
				t.Fatal(err)
			}
			if opened != order.opened || held != order.held {
				t.Fatalf("after the race %d windows are open and %d holds prepared, want %d and %d", opened, held, order.opened, order.held)
			}
		})
	}
}

func TestTheWindowReadIsJudgedByTheDatabasesClock(t *testing.T) {
	pool, schema := testPool(t)
	ctx := context.Background()
	if _, found, err := natshold.ReadWindow(ctx, pool, schema); err != nil || found {
		t.Fatalf("a read of no window = found %v, %v", found, err)
	}
	for _, row := range []struct {
		name, state, lapses, closed string
		open                        bool
	}{
		{"open, before its lapse", "open", `now() + interval '30 seconds'`, `null`, true},
		{"open, past its lapse", "open", `now()`, `null`, false},
		{"closed before its lapse", "closed", `now() + interval '30 seconds'`, `now()`, false},
		{"disconnected before its lapse", "disconnected", `now() + interval '30 seconds'`, `now()`, false},
	} {
		if _, err := pool.Exec(ctx, `delete from nats_retirement_window`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into nats_retirement_window (id, gen, state, hold_gen, opened_at, lapses_at, closed_at, written_by, signed_at, sig)
			values (1, 7, $1, 3, now() - interval '1 minute', `+row.lapses+`, `+row.closed+`, 'operator', now(), 'c2ln')`, row.state); err != nil {
			t.Fatal(err)
		}
		got, found, err := natshold.ReadWindow(ctx, pool, schema)
		if err != nil || !found || got.Gen != 7 || got.HoldGen != 3 || got.State != row.state || got.Sig != "c2ln" {
			t.Fatalf("%s: ReadWindow = %+v, found %v, %v", row.name, got, found, err)
		}
		if got.Open() != row.open {
			t.Errorf("%s: the window reads open %v at %s with its lapse at %s, want %v", row.name, got.Open(), got.Now, got.LapsesAt, row.open)
		}
	}
	for name, values := range map[string]string{
		"a second row":          `(2, 1, 'open', 1, now(), now() + interval '2 minutes', null, 'o', now(), 's')`,
		"a state it has not":    `(1, 1, 'ajar', 1, now(), now() + interval '2 minutes', now(), 'o', now(), 's')`,
		"a close with no time":  `(1, 1, 'closed', 1, now(), now() + interval '2 minutes', null, 'o', now(), 's')`,
		"an open that is ended": `(1, 1, 'open', 1, now(), now() + interval '2 minutes', now(), 'o', now(), 's')`,
	} {
		if _, err := pool.Exec(ctx, `delete from nats_retirement_window`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into nats_retirement_window (id, gen, state, hold_gen, opened_at, lapses_at, closed_at, written_by, signed_at, sig) values `+values); err == nil {
			t.Errorf("the table took %s", name)
		}
	}
}

func TestTheWindowReadEndsAtItsDeadline(t *testing.T) {
	pool, schema := testPool(t)
	ctx := context.Background()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table nats_retirement_window in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, _, err := natshold.ReadWindow(ctx, pool, schema)
		done <- err
	}()
	if err := testwait.Receive(t, "a read held behind an exclusive lock", done); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a read held behind an exclusive lock answered %v, want its deadline's error", err)
	}
}
