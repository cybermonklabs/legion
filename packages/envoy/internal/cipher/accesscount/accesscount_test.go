package accesscount_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func inTx(ctx context.Context, pool *pgxpool.Pool, do func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, pool, do)
}

func raise(t *testing.T, pool *pgxpool.Pool, names ...accesscount.Name) {
	t.Helper()
	if err := inTx(t.Context(), pool, func(tx pgx.Tx) error { return accesscount.Raise(t.Context(), tx, names) }); err != nil {
		t.Fatalf("raise %v: %v", names, err)
	}
}

func wantCount(t *testing.T, pool *pgxpool.Pool, name accesscount.Name, want int64) {
	t.Helper()
	if got, err := accesscount.Read(t.Context(), pool, name); err != nil || got != want {
		t.Errorf("the count of %v is %d (%v), want %d", name, got, err, want)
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

func TestAHoldAnswersThatAccessWasLostSinceTheDecisionReadIt(t *testing.T) {
	pool := storetest.Open(t).Pool
	ada, acme, other := accesscount.Person("ada@example.com"), accesscount.Project("ACME"), accesscount.Project("OTHER")
	names := []accesscount.Name{ada, acme}
	hold := func(ctx context.Context) error {
		return inTx(t.Context(), pool, func(tx pgx.Tx) error {
			return accesscount.Hold(t.Context(), tx, names, accesscount.From(ctx))
		})
	}
	reads := func(ctx context.Context, name accesscount.Name) {
		t.Helper()
		if _, err := accesscount.From(ctx).Count(name, func() (int64, error) { return accesscount.Read(t.Context(), pool, name) }); err != nil {
			t.Fatal(err)
		}
	}
	want := func(when string, ctx context.Context, want error) {
		t.Helper()
		if err := hold(ctx); !errors.Is(err, want) {
			t.Errorf("a hold %s = %v, want %v", when, err, want)
		}
	}

	decision := accesscount.Track(t.Context())
	reads(decision, ada)
	want("of counts that have no row", decision, nil)
	raise(t, pool, acme, other)
	want("after a loss of a project that the decision has not read", decision, nil)
	raise(t, pool, ada)
	want("after a loss of the person that the decision has read", decision, accesscount.ErrMoved)
	reads(decision, ada)
	want("after the decision has read the person again", decision, accesscount.ErrMoved)

	fresh := accesscount.Track(t.Context())
	reads(fresh, ada)
	reads(fresh, acme)
	want("of the next decision", fresh, nil)
	accesscount.From(fresh).Move()
	want("of a decision that uses an answer of another count", fresh, accesscount.ErrMoved)
	names = nil
	want("of no name for that decision", fresh, accesscount.ErrMoved)
	want("outside a decision", t.Context(), nil)
}

type side struct {
	name string
	take func(context.Context, pgx.Tx, []accesscount.Name) error
}

var sides = []side{
	{"hold", func(ctx context.Context, tx pgx.Tx, names []accesscount.Name) error {
		return accesscount.Hold(ctx, tx, names, nil)
	}},
	{"raise", accesscount.Raise},
}

func twenty(prefix string) []accesscount.Name {
	var names []accesscount.Name
	for i := range 10 {
		names = append(names, accesscount.Project(fmt.Sprintf("%s%d", prefix, i)), accesscount.Person(fmt.Sprintf("%s%d@example.com", prefix, i)))
	}
	return names
}

func TestEachSideTakesItsCountsInOneOrder(t *testing.T) {
	for _, taker := range sides {
		t.Run(taker.name, func(t *testing.T) {
			ctx, pool := testwait.Context(t), storetest.Open(t).Pool
			names := twenty("P")
			raise(t, pool, names...)
			held := accesscount.Project("P4")
			var after []string
			for i := 5; i < 10; i++ {
				after = append(after, fmt.Sprintf("P%d", i))
			}
			blocker, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = blocker.Rollback(context.WithoutCancel(ctx)) }()
			if err := accesscount.Raise(ctx, blocker, []accesscount.Name{held}); err != nil {
				t.Fatal(err)
			}
			backwards := slices.Clone(names)
			slices.Reverse(backwards)
			done := make(chan error, 1)
			go func() {
				done <- inTx(ctx, pool, func(tx pgx.Tx) error { return taker.take(ctx, tx, backwards) })
			}()
			testwait.UntilBeforeAnswer(t, "the side to wait for the held count", "the side", done, func() (int, bool) {
				var waiting int
				if err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting, waiting > 0
			})
			rows, err := pool.Query(ctx, `select name from (select name from access_counts for update skip locked) free order by name`)
			if err != nil {
				t.Fatal(err)
			}
			if free, err := pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(free, after) {
				t.Errorf("while the side waits for %s, the counts %v are free (%v); want %v, since it takes them in the order of kind and name", held.Name, free, err, after)
			}
			if err := blocker.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the side's answer", done); err != nil {
				t.Errorf("the side after the count is free: %v", err)
			}
		})
	}
}

func TestSidesThatNameTheSameCountsNeverBlockEachOther(t *testing.T) {
	ctx, pool := testwait.Context(t), storetest.Open(t).Pool
	for round := range 25 {
		names := twenty(fmt.Sprintf("R%d-", round))
		var there []accesscount.Name
		for i := 0; i < len(names); i += 3 {
			there = append(there, names[i])
		}
		raise(t, pool, there...)
		backwards := slices.Clone(names)
		slices.Reverse(backwards)
		start := make(chan struct{})
		done := make(chan error, 6)
		for i := range cap(done) {
			taker, asked := sides[i%2], names
			if i >= 3 {
				asked = backwards
			}
			go func() {
				<-start
				done <- inTx(ctx, pool, func(tx pgx.Tx) error { return taker.take(ctx, tx, asked) })
			}()
		}
		close(start)
		for range cap(done) {
			if err := testwait.Receive(t, "a side's answer", done); err != nil {
				t.Errorf("round %d: %v", round, err)
			}
		}
	}
}
