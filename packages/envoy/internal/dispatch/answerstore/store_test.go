package answerstore

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// TestOneAnswerPerDelivery runs the answer store on a database that carries every migration. A grant's route and origin
// never change. A stored answer replays to each writer that the grant admits, with no expiry. A revoked binding or grant
// admits nobody. Of two grants that race for one delivery, exactly one stands. A reservation that rolls back leaves
// nothing. Of two writers that race with one key, exactly one posts. answer_fixture.fixture_posts, in the test's own
// schema, stands for the posts that a reply makes.
func TestOneAnswerPerDelivery(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `create schema answer_fixture;
		create table answer_fixture.fixture_posts (id uuid primary key, body text, deleted bool default false)`); err != nil {
		t.Fatal(err)
	}
	with := func(t *testing.T, fn func(pgx.Tx)) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		fn(tx)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	a := Grant{Recipient: "role:reviewer", Delivery: "first-delivery", Route: "dispatch.comment_reply", Origin: uuid.NewString()}
	first := Binding{Session: "original-session", Principal: "person:alice"}
	second := Binding{Session: "replacement-session", Principal: "person:bob"}
	const key = "0123456789abcdef0123456789abcdef"
	original := uuid.NewString()
	with(t, func(tx pgx.Tx) {
		if err := Issue(ctx, tx, a, first); err != nil {
			t.Fatal(err)
		}
		got, err := Authorize(ctx, tx, a, first)
		if err != nil || got != a {
			t.Fatalf("first grant: %+v %v", got, err)
		}
		if post, err := Reserve(ctx, tx, a, key, original); err != nil || post != "" {
			t.Fatalf("first reservation: %s %v", post, err)
		}
		if _, err := tx.Exec(ctx, "insert into answer_fixture.fixture_posts(id,body) values($1,'the first answer')", original); err != nil {
			t.Fatal(err)
		}
	})
	with(t, func(tx pgx.Tx) {
		if _, err := Authorize(ctx, tx, a, second); !errors.Is(err, ErrForbidden) {
			t.Fatalf("unbound credential authorized: %v", err)
		}
		other := a
		other.Origin = uuid.NewString()
		if err := Issue(ctx, tx, other, first); !errors.Is(err, ErrForbidden) {
			t.Fatalf("same delivery acquired another origin: %v", err)
		}
		other = a
		other.Route = "dispatch.message_reply"
		if err := Issue(ctx, tx, other, first); !errors.Is(err, ErrForbidden) {
			t.Fatalf("same delivery acquired another route: %v", err)
		}
		if err := Bind(ctx, tx, a, second); err != nil {
			t.Fatal(err)
		}
		// A reservation a day and more old still replays: it has no expiry.
		if _, err := tx.Exec(ctx, "update answer_post_keys set created_at=now()-interval '25 hours'"); err != nil {
			t.Fatal(err)
		}
	})
	with(t, func(tx pgx.Tx) {
		if _, err := Authorize(ctx, tx, a, second); err != nil {
			t.Fatal(err)
		}
		got, err := Reserve(ctx, tx, a, key, uuid.NewString())
		if err != nil || got != original {
			t.Fatalf("cross-login permanent replay = %s %v, want %s", got, err, original)
		}
		var n int
		if err := tx.QueryRow(ctx, "select count(*) from answer_fixture.fixture_posts").Scan(&n); err != nil || n != 1 {
			t.Fatalf("first result count %d %v", n, err)
		}
		if err := RevokeBinding(ctx, tx, a, second); err != nil {
			t.Fatal(err)
		}
		if _, err := Authorize(ctx, tx, a, second); !errors.Is(err, ErrForbidden) {
			t.Fatalf("revoked binding authorized: %v", err)
		}
		if _, err := Authorize(ctx, tx, a, first); err != nil {
			t.Fatal(err)
		}
		if err := Revoke(ctx, tx, a); err != nil {
			t.Fatal(err)
		}
		if err := Issue(ctx, tx, a, first); !errors.Is(err, ErrForbidden) {
			t.Fatalf("revoked grant was recreated: %v", err)
		}
		if _, err := Authorize(ctx, tx, a, first); !errors.Is(err, ErrForbidden) {
			t.Fatalf("revoked grant authorized: %v", err)
		}
	})
	for _, change := range []struct {
		name string
		vary func(Grant) Grant
	}{
		{"different_origin", func(g Grant) Grant { g.Origin = uuid.NewString(); return g }},
		{"different_route", func(g Grant) Grant { g.Route = "dispatch.message_reply"; return g }},
	} {
		t.Run(change.name, func(t *testing.T) {
			g := Grant{Recipient: "role:reviewer", Delivery: uuid.NewString(), Route: "dispatch.comment_reply", Origin: uuid.NewString()}
			start := make(chan struct{})
			type result struct {
				value Grant
				err   error
			}
			done := make(chan result, 2)
			for _, candidate := range []Grant{g, change.vary(g)} {
				go func() {
					<-start
					err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
						return Issue(ctx, tx, candidate, first)
					})
					done <- result{candidate, err}
				}()
			}
			close(start)
			x, y := <-done, <-done
			if x.err != nil {
				x, y = y, x
			}
			if x.err != nil || !errors.Is(y.err, ErrForbidden) {
				t.Fatalf("grant race winners: %+v / %+v", x, y)
			}
			with(t, func(tx pgx.Tx) {
				found, err := Authorize(ctx, tx, x.value, first)
				if err != nil || found != x.value {
					t.Fatalf("immutable race winner: %+v %v", found, err)
				}
			})
		})
	}
	rollbackGrant := Grant{Recipient: "session:rollback", Delivery: "transaction-control", Route: "dispatch.comment_reply", Origin: uuid.NewString()}
	with(t, func(tx pgx.Tx) {
		if err := Issue(ctx, tx, rollbackGrant, first); err != nil {
			t.Fatal(err)
		}
	})
	const rollbackKey = "11111111111111111111111111111111"
	revert := errors.New("abort reply insert")
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := Reserve(ctx, tx, rollbackGrant, rollbackKey, uuid.NewString()); err != nil {
			return err
		}
		return revert
	})
	if !errors.Is(err, revert) {
		t.Fatal(err)
	}
	with(t, func(tx pgx.Tx) {
		if id, err := Replay(ctx, tx, rollbackGrant, rollbackKey); err != nil || id != "" {
			t.Fatalf("reservation survived rollback: %q %v", id, err)
		}
	})

	t.Run("concurrent_reservation", func(t *testing.T) {
		g := Grant{Recipient: "role:reviewer", Delivery: "concurrent-reply", Route: "dispatch.comment_reply", Origin: uuid.NewString()}
		with(t, func(tx pgx.Tx) {
			if err := Issue(ctx, tx, g, first); err != nil {
				t.Fatal(err)
			}
			if err := Bind(ctx, tx, g, second); err != nil {
				t.Fatal(err)
			}
		})
		const raceKey = "22222222222222222222222222222222"
		type result struct {
			id     string
			posted bool
			err    error
		}
		ready := make(chan struct{}, 2)
		start := make(chan struct{})
		done := make(chan result, 2)
		for _, caller := range []Binding{first, second} {
			go func() {
				r := result{id: uuid.NewString()}
				r.err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					_, err := Authorize(ctx, tx, g, caller)
					ready <- struct{}{}
					<-start
					if err != nil {
						return err
					}
					existing, err := Reserve(ctx, tx, g, raceKey, r.id)
					if err != nil {
						return err
					}
					if existing != "" {
						r.id = existing
						return nil
					}
					r.posted = true
					_, err = tx.Exec(ctx, "insert into answer_fixture.fixture_posts(id,body) values($1,'concurrent answer')", r.id)
					return err
				})
				done <- r
			}()
		}
		for range 2 {
			select {
			case <-ready:
			case r := <-done:
				close(start)
				t.Fatalf("concurrent reservation setup: %v", r.err)
			}
		}
		close(start)
		x, y := <-done, <-done
		if x.err != nil || y.err != nil || x.posted == y.posted || x.id != y.id {
			t.Fatalf("concurrent reservation did not select exactly one post: %+v / %+v", x, y)
		}
		with(t, func(tx pgx.Tx) {
			var count int
			if err := tx.QueryRow(ctx, "select count(*) from answer_fixture.fixture_posts where body='concurrent answer'").Scan(&count); err != nil || count != 1 {
				t.Fatalf("concurrent reservation stored %d posts: %v", count, err)
			}
		})
	})
}
