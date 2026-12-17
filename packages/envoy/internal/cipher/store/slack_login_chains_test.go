package store_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// chainStores is st, on the server's default isolation level, and a store on st's database whose
// transactions begin at REPEATABLE READ unless they name a level: WithSlackLoginChain names READ
// COMMITTED, and without the name a use that waited on another reads in a snapshot from before the
// wait and fails with a serialization error.
func chainStores(t *testing.T, st *store.Store) map[string]*store.Store {
	t.Helper()
	return map[string]*store.Store{
		"server default":             st,
		"repeatable read by default": {Pool: storetest.RepeatableReadByDefault(t, st)},
	}
}

// waitOnTheChainsRow waits until one session of st's database waits on another's transaction.
func waitOnTheChainsRow(t *testing.T, st *store.Store) {
	t.Helper()
	testwait.Until(t, "the second use to wait on the chain's row", func() (int, bool) {
		var waiting int
		if err := st.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("transactionid")).Scan(&waiting); err != nil {
			t.Fatalf("read the lock waiters: %v", err)
		}
		return waiting, waiting == 1
	})
}

// TestASlackLoginChainIsSeededOnceAndReplacedUnderItsLock: the first use of a chain stores its
// seed and reads it; a later use reads the stored chain, whatever seed it brings; what a use
// answers replaces the chain, nil leaves it, and a use that fails stores nothing and its error is
// the one returned. Another chain of the same source, a new sign-in's, and the same chain of another
// source are rows of their own.
func TestASlackLoginChainIsSeededOnceAndReplacedUnderItsLock(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	read := func(source, chain string, seed []byte, answer []byte, fail error) []byte {
		t.Helper()
		var got []byte
		err := st.WithSlackLoginChain(ctx, source, chain, seed, func(sealed []byte) ([]byte, error) {
			got = bytes.Clone(sealed)
			return answer, fail
		})
		if !errors.Is(err, fail) {
			t.Fatalf("WithSlackLoginChain(%s, %s) = %v; want %v", source, chain, err, fail)
		}
		return got
	}
	if got := read("SLACK_LOGIN", "chain-a", []byte("seed-a"), nil, nil); string(got) != "seed-a" {
		t.Fatalf("the first use read %q; want the seed it stored", got)
	}
	if got := read("SLACK_LOGIN", "chain-a", []byte("seed-b"), []byte("refreshed"), nil); string(got) != "seed-a" {
		t.Fatalf("the second use read %q; want the stored chain, not its own seed", got)
	}
	refused := errors.New("Slack refused the refresh")
	if got := read("SLACK_LOGIN", "chain-a", []byte("seed-a"), []byte("never stored"), refused); string(got) != "refreshed" {
		t.Fatalf("the third use read %q; want what the second stored", got)
	}
	if got := read("SLACK_LOGIN", "chain-a", []byte("seed-a"), nil, nil); string(got) != "refreshed" {
		t.Fatalf("after a failed use the chain reads %q; want it as it was", got)
	}
	if got := read("SLACK_LOGIN", "chain-b", []byte("seed-c"), nil, nil); string(got) != "seed-c" {
		t.Fatalf("another chain of the source read %q; want its own seed", got)
	}
	if got := read("OTHER_LOGIN", "chain-a", []byte("seed-d"), nil, nil); string(got) != "seed-d" {
		t.Fatalf("the chain under another source read %q; want its own seed", got)
	}
}

// TestASlackLoginChainsUseWaitsForTheOneBeforeIt: while one use of a chain runs - as a refresh at
// Slack does - a second use of the same chain, on another connection as another broker process
// holds, waits on the chain's row and reads what the first stored once it commits; a use of another
// secret's chain waits on nothing. Two broker pods therefore make one refresh between them, on a
// database of either default level.
func TestASlackLoginChainsUseWaitsForTheOneBeforeIt(t *testing.T) {
	for name, st := range chainStores(t, storetest.Open(t)) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte) ([]byte, error) { return nil, nil }); err != nil {
				t.Fatalf("seed the chain: %v", err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			first := make(chan error, 1)
			go func() {
				first <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte) ([]byte, error) {
					close(entered)
					<-release
					return []byte("first's refresh"), nil
				})
			}()
			select {
			case <-entered:
			case err := <-first:
				t.Fatalf("the first use ended before it read the chain: %v", err)
			}
			if err := st.WithSlackLoginChain(ctx, "OTHER_LOGIN", "chain-b", []byte("seed-b"), func([]byte) ([]byte, error) { return nil, nil }); err != nil {
				t.Fatalf("a use of another secret's chain while the first runs: %v", err)
			}
			second, secondEnded := make(chan []byte, 1), make(chan error, 1)
			go func() {
				secondEnded <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func(sealed []byte) ([]byte, error) {
					second <- bytes.Clone(sealed)
					return nil, nil
				})
			}()
			waitOnTheChainsRow(t, st)
			select {
			case got := <-second:
				t.Fatalf("the second use read %q while the first still ran; want it to wait", got)
			default:
			}
			close(release)
			if err := <-first; err != nil {
				t.Fatalf("the first use: %v", err)
			}
			if err := <-secondEnded; err != nil {
				t.Fatalf("the second use: %v", err)
			}
			if got := <-second; string(got) != "first's refresh" {
				t.Fatalf("the second use read %q; want what the first stored", got)
			}
		})
	}
}

// TestTwoUsesSeedingOneChainAtOnceStoreOneSeed: two pods' first uses of one chain at once both
// bring a seed. The second's insert waits on the first's, then stores nothing, and the second reads
// what the first stored once it commits, on a database of either default level. Each level seeds a
// chain of its own, so the level that runs second finds no row and races the insert too.
func TestTwoUsesSeedingOneChainAtOnceStoreOneSeed(t *testing.T) {
	for name, st := range chainStores(t, storetest.Open(t)) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			chain := "fresh " + name
			entered, release := make(chan struct{}), make(chan struct{})
			first := make(chan error, 1)
			go func() {
				first <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", chain, []byte("first's seed"), func([]byte) ([]byte, error) {
					close(entered)
					<-release
					return []byte("first's refresh"), nil
				})
			}()
			select {
			case <-entered:
			case err := <-first:
				t.Fatalf("the first use ended before it read the chain: %v", err)
			}
			second, secondEnded := make(chan []byte, 1), make(chan error, 1)
			go func() {
				secondEnded <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", chain, []byte("second's seed"), func(sealed []byte) ([]byte, error) {
					second <- bytes.Clone(sealed)
					return nil, nil
				})
			}()
			waitOnTheChainsRow(t, st)
			var stored int
			counted := st.Pool.QueryRow(ctx, `select count(*) from slack_login_chains where source = 'SLACK_LOGIN' and chain = $1`, chain).Scan(&stored)
			close(release)
			if counted != nil {
				t.Fatalf("count the chain's stored rows: %v", counted)
			}
			if stored != 0 {
				t.Fatalf("the chain had a stored row while the second use waited; want the second waiting on the first's uncommitted insert")
			}
			if err := <-first; err != nil {
				t.Fatalf("the first use: %v", err)
			}
			if err := <-secondEnded; err != nil {
				t.Fatalf("the second use: %v", err)
			}
			if got := <-second; string(got) != "first's refresh" {
				t.Fatalf("the second use read %q; want what the first stored", got)
			}
		})
	}
}

// TestASecretsStaleChainsAreDeleted: a use of a chain deletes the secret's other chains that no
// use has seeded or refreshed for a day, as an older sign-in's chain is once a new sign-in replaced
// it, so its live refresh token does not stay in the database; another secret's chain, a chain
// seeded within the day, and one seeded before it but refreshed within it stay, as an older
// sign-in's chain does while a pod that has not yet read the new value still uses it.
func TestASecretsStaleChainsAreDeleted(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	seed := func(source, chain string) {
		t.Helper()
		if err := st.WithSlackLoginChain(ctx, source, chain, []byte("seed"), func([]byte) ([]byte, error) { return nil, nil }); err != nil {
			t.Fatalf("seed %s %s: %v", source, chain, err)
		}
	}
	seed("SLACK_LOGIN", "old")
	seed("SLACK_LOGIN", "recent")
	seed("SLACK_LOGIN", "refreshed")
	seed("OTHER_LOGIN", "old")
	if _, err := st.Pool.Exec(ctx, `update slack_login_chains set created_at = now() - interval '25 hours' where chain in ('old', 'refreshed')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `update slack_login_chains set refreshed_at = now() - interval '1 hour' where chain = 'refreshed'`); err != nil {
		t.Fatal(err)
	}
	seed("SLACK_LOGIN", "new")
	rows, err := st.Pool.Query(ctx, `select source || '/' || chain from slack_login_chains order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		left = append(left, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"OTHER_LOGIN/old", "SLACK_LOGIN/new", "SLACK_LOGIN/recent", "SLACK_LOGIN/refreshed"}; !slices.Equal(left, want) {
		t.Fatalf("the chains left are %v; want %v", left, want)
	}
}

// TestAChainsTransactionEndsWhenItsConnectionIdlesPastItsBound: a use whose transaction holds the
// chain's row and does nothing on its connection past the idle bound is ended by the server, which
// frees the row for the other pods, and stores nothing; a connection that went half-open would
// otherwise hold the row until TCP noticed. Not parallel: it changes the bound every use reads.
func TestAChainsTransactionEndsWhenItsConnectionIdlesPastItsBound(t *testing.T) {
	store.SetSlackLoginChainIdleBound(t, time.Second)
	st := storetest.Open(t)
	ctx := t.Context()
	err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "idle", []byte("seed"), func([]byte) ([]byte, error) {
		time.Sleep(3 * time.Second)
		return []byte("never stored"), nil
	})
	if err == nil {
		t.Fatal("a use that idled past the bound stored its answer; want its transaction ended")
	}
	err = st.WithSlackLoginChain(context.WithoutCancel(ctx), "SLACK_LOGIN", "idle", []byte("seed"), func(sealed []byte) ([]byte, error) {
		if string(sealed) != "seed" {
			t.Errorf("after the ended use the chain reads %q; want the seed", sealed)
		}
		return nil, nil
	})
	if err != nil {
		t.Fatalf("the next use: %v", err)
	}
}
