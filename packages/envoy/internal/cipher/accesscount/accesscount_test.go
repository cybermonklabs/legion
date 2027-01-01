package accesscount_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/accesscount"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func raise(t *testing.T, pool *pgxpool.Pool, names ...accesscount.Name) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error { return accesscount.Raise(t.Context(), tx, names) }); err != nil {
		t.Fatalf("raise %v: %v", names, err)
	}
}

func wantCount(t *testing.T, pool *pgxpool.Pool, name accesscount.Name, want int64) {
	t.Helper()
	if got, err := accesscount.Read(t.Context(), pool, name); err != nil || got[name] != want {
		t.Errorf("the count of %v is %d (%v), want %d", name, got[name], err, want)
	}
}

func TestANameWithoutARowHasTheCountZeroAndEachRaiseAddsOne(t *testing.T) {
	pool := storetest.Open(t).Pool
	ada, acme := accesscount.Person("ada@example.com"), accesscount.Project("ACME")
	wantCount(t, pool, ada, 0)
	raise(t, pool, ada, acme, accesscount.Person(" Ada@Example.com"))
	wantCount(t, pool, ada, 1)
	wantCount(t, pool, acme, 1)
	raise(t, pool, ada)
	wantCount(t, pool, ada, 2)
	wantCount(t, pool, acme, 1)
	wantCount(t, pool, accesscount.Project("ada@example.com"), 0)
}

func TestADecisionKnowsThatAccessWasLostSinceItReadTheCounts(t *testing.T) {
	pool := storetest.Open(t).Pool
	ada, acme, other := accesscount.Person("ada@example.com"), accesscount.Project("ACME"), accesscount.Project("OTHER")
	moved := func(ctx context.Context) (moved bool) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			now, err := accesscount.Share(t.Context(), tx, []accesscount.Name{ada, acme})
			moved = accesscount.From(ctx).Moved(now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return moved
	}
	reads := func(ctx context.Context, names ...accesscount.Name) (read []accesscount.Name) {
		t.Helper()
		if _, err := accesscount.From(ctx).Counts(names, func(names []accesscount.Name) (accesscount.Counts, error) {
			read = names
			return accesscount.Read(t.Context(), pool, names...)
		}); err != nil {
			t.Fatal(err)
		}
		return read
	}
	want := func(when string, ctx context.Context, want bool) {
		t.Helper()
		if got := moved(ctx); got != want {
			t.Errorf("%s: access was lost = %t, want %t", when, got, want)
		}
	}

	decision := accesscount.Track(t.Context())
	reads(decision, ada)
	want("no count has a row", decision, false)
	raise(t, pool, acme, other)
	want("a project was lost that the decision has not read", decision, false)
	raise(t, pool, ada)
	want("the person that the decision has read lost access", decision, true)
	reads(decision, ada)
	want("the decision has read the person again", decision, true)

	fresh := accesscount.Track(t.Context())
	accesscount.From(fresh).Expect(acme, other)
	if read := reads(fresh, ada); !slices.Equal(read, []accesscount.Name{ada, acme, other}) {
		t.Errorf("the first read of a decision that expects two projects is of %v, want of the person and both", read)
	}
	if read := reads(fresh, acme, ada); read != nil {
		t.Errorf("the decision reads %v again, want nothing", read)
	}
	want("the next decision", fresh, false)
	accesscount.From(fresh).Move()
	want("the decision uses an answer of another count", fresh, true)
	if !accesscount.From(fresh).Moved(nil) {
		t.Error("a marked decision has not moved where no count is given, want moved")
	}
	want("outside a decision", t.Context(), false)
}

type side struct {
	name string
	take func(context.Context, pgx.Tx, []accesscount.Name) error
}

var sides = []side{
	{"a trade", func(ctx context.Context, tx pgx.Tx, names []accesscount.Name) error {
		_, err := accesscount.Share(ctx, tx, names)
		return err
	}},
	{"a loss", accesscount.Raise},
}

func twenty(prefix string) []accesscount.Name {
	var names []accesscount.Name
	for i := range 10 {
		names = append(names, accesscount.Project(fmt.Sprintf("%s%d", prefix, i)), accesscount.Person(fmt.Sprintf("%s%d@example.com", prefix, i)))
	}
	return names
}

func backwards(names []accesscount.Name) []accesscount.Name {
	turned := slices.Clone(names)
	slices.Reverse(turned)
	return turned
}

func TestEachSideTakesItsLocksInOneOrder(t *testing.T) {
	names := twenty("P")
	held := names[9]
	for _, taker := range sides {
		t.Run(taker.name, func(t *testing.T) {
			ctx, pool := testwait.Context(t), storetest.Open(t).Pool
			before := func(asked []accesscount.Name) (granted int) {
				blocker, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = blocker.Rollback(context.WithoutCancel(ctx)) }()
				if err := accesscount.Raise(ctx, blocker, []accesscount.Name{held}); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() {
					done <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return taker.take(ctx, tx, asked) })
				}()
				testwait.UntilBeforeAnswer(t, taker.name+" to wait for the held lock", taker.name, done, func() (bool, bool) {
					var waits bool
					if err := pool.QueryRow(ctx, `select count(*) filter (where not granted) > 0, count(*) filter (where granted) from pg_locks
						where locktype = 'advisory' and database = (select oid from pg_database where datname = current_database()) and pid <> $1`,
						blocker.Conn().PgConn().PID()).Scan(&waits, &granted); err != nil {
						t.Fatal(err)
					}
					return waits, waits
				})
				if err := blocker.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, taker.name, done); err != nil {
					t.Error(err)
				}
				return granted
			}
			if one, other := before(names), before(backwards(names)); one != other {
				t.Errorf("%s holds %d locks when it waits for one of its names, and %d where it names the same backwards; want the same order both times", taker.name, one, other)
			}
		})
	}
}

func TestASideThatStopsGivesItsLocksUp(t *testing.T) {
	pool := storetest.Open(t).Pool
	for _, taker := range sides {
		for own, want := range map[string]string{"0": "5s", "1min": "5s", "2s": "2s"} {
			t.Run(taker.name+" with a limit of "+own, func(t *testing.T) {
				tx, err := pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
				var got string
				if _, err := tx.Exec(t.Context(), `set local idle_in_transaction_session_timeout = '`+own+`'`); err != nil {
					t.Fatal(err)
				}
				if err := taker.take(t.Context(), tx, []accesscount.Name{accesscount.Project("ACME")}); err != nil {
					t.Fatal(err)
				}
				if err := tx.QueryRow(t.Context(), `show idle_in_transaction_session_timeout`).Scan(&got); err != nil || got != want {
					t.Errorf("%s holds its locks with an idle limit of %s (%v), want %s", taker.name, got, err, want)
				}
			})
		}
	}
}

func TestSidesThatNameTheSameCountsNeverBlockEachOther(t *testing.T) {
	ctx, pool := testwait.Context(t), storetest.Open(t).Pool
	for round := range 25 {
		names := twenty(fmt.Sprintf("R%d-", round))
		raise(t, pool, names[:10]...)
		start := make(chan struct{})
		done := make(chan error, 6)
		for i := range cap(done) {
			taker, asked := sides[i%2], names
			if i >= 3 {
				asked = backwards(names)
			}
			go func() {
				<-start
				done <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return taker.take(ctx, tx, asked) })
			}()
		}
		close(start)
		for range cap(done) {
			if err := testwait.Receive(t, "a side's answer", done); err != nil {
				t.Errorf("round %d: %v", round, err)
			}
		}
		wantCount(t, pool, names[0], 4)
		wantCount(t, pool, names[19], 3)
	}
}

func TestANoteIsNotStarvedByTrades(t *testing.T) {
	ctx, pool := testwait.Context(t), storetest.Open(t).Pool
	names := []accesscount.Name{accesscount.Project("ACME")}
	raise(t, pool, names...)
	before, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = before.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := accesscount.Share(ctx, before, names); err != nil {
		t.Fatal(err)
	}
	waits := func(side, what string, sides int, answered <-chan error) {
		t.Helper()
		testwait.UntilBeforeAnswer(t, what, side, answered, func() (int, bool) {
			var waiting int
			if err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting, waiting == sides
		})
	}
	raised, next := make(chan error, 1), make(chan error, 1)
	go func() {
		raised <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return accesscount.Raise(ctx, tx, names) })
	}()
	waits("the loss", "it waited for the trade before it", 1, raised)
	var counts accesscount.Counts
	go func() {
		next <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
			counts, err = accesscount.Share(ctx, tx, names)
			return err
		})
	}()
	waits("the next trade", "it waited behind the loss", 2, next)
	if err := before.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for side, answered := range map[string]chan error{"the loss": raised, "the next trade": next} {
		if err := testwait.Receive(t, side, answered); err != nil {
			t.Errorf("%s: %v", side, err)
		}
	}
	if counts[names[0]] != 2 {
		t.Errorf("the next trade reads the count %d, want 2: the loss went before it", counts[names[0]])
	}
}
