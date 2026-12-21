package store_test

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type (
	chainRefresh = func(context.Context) ([]byte, error)
	chainDecide  = func(sealed []byte, refreshElsewhere bool) (chainRefresh, error)
)

// leave is a decision that leaves the chain as it read it.
func leave([]byte, bool) (chainRefresh, error) { return nil, nil }

// refreshTo is a decision that refreshes the chain to next.
func refreshTo(next string) chainDecide {
	return func([]byte, bool) (chainRefresh, error) {
		return func(context.Context) ([]byte, error) { return []byte(next), nil }, nil
	}
}

// reading is a decision that puts the chain it read in *read and leaves it.
func reading(read *[]byte) chainDecide {
	return func(sealed []byte, _ bool) (chainRefresh, error) {
		*read = bytes.Clone(sealed)
		return nil, nil
	}
}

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

// endIdleSession ends the one session of st's database that sits idle in a transaction, as the
// server does to a session its idle bound ends, a failover or a restarted proxy, failing t unless
// it ended exactly one.
func endIdleSession(t *testing.T, st *store.Store) {
	t.Helper()
	var ended int
	if err := st.Pool.QueryRow(t.Context(), `select count(pg_terminate_backend(pid)) from pg_stat_activity
		where datname = current_database() and state = 'idle in transaction'`).Scan(&ended); err != nil || ended != 1 {
		t.Fatalf("end the session that holds the chain's row: ended %d, %v; want one", ended, err)
	}
}

// TestASlackLoginChainIsSeededOnceAndReplacedUnderItsLock: the first use of a chain stores its
// seed and reads it; a later use reads the stored chain, whatever seed it brings; what a refresh
// answers replaces the chain, no refresh leaves it, and a decision or a refresh that fails stores
// nothing and its error is the one returned. Another chain, a new sign-in's, is a row of its own.
func TestASlackLoginChainIsSeededOnceAndReplacedUnderItsLock(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	refused := errors.New("Slack refused the refresh")
	use := func(chain string, seed []byte, answer []byte, fail error) []byte {
		t.Helper()
		var got []byte
		err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", chain, seed, func(sealed []byte, _ bool) (chainRefresh, error) {
			got = bytes.Clone(sealed)
			if answer == nil && fail == nil {
				return nil, nil
			}
			return func(context.Context) ([]byte, error) { return answer, fail }, nil
		})
		if !errors.Is(err, fail) {
			t.Fatalf("WithSlackLoginChain(%s) = %v; want %v", chain, err, fail)
		}
		return got
	}
	if got := use("chain-a", []byte("seed-a"), nil, nil); string(got) != "seed-a" {
		t.Fatalf("the first use read %q; want the seed it stored", got)
	}
	if got := use("chain-a", []byte("seed-b"), []byte("refreshed"), nil); string(got) != "seed-a" {
		t.Fatalf("the second use read %q; want the stored chain, not its own seed", got)
	}
	if got := use("chain-a", []byte("seed-a"), []byte("never stored"), refused); string(got) != "refreshed" {
		t.Fatalf("the third use read %q; want what the second stored", got)
	}
	if got := use("chain-a", []byte("seed-a"), nil, nil); string(got) != "refreshed" {
		t.Fatalf("after a failed refresh the chain reads %q; want it as it was", got)
	}
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed-a"), func([]byte, bool) (chainRefresh, error) { return nil, refused }); !errors.Is(err, refused) {
		t.Fatalf("a failed decision = %v; want %v", err, refused)
	}
	if got := use("chain-b", []byte("seed-c"), nil, nil); string(got) != "seed-c" {
		t.Fatalf("another chain read %q; want its own seed", got)
	}
}

// TestTwoSecretsHoldingOneSignInShareItsChain: a chain is its sign-in's, whichever stored secret
// holds that sign-in, as one does that a person stored under two names. A secret that uses the
// chain before its first refresh, while its seed is still Slack's live refresh token, joins it, and
// reads what a use under the first name stored after, so the two never refresh one refresh token
// apart.
func TestTwoSecretsHoldingOneSignInShareItsChain(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	var seen []byte
	for _, source := range []string{"SLACK_LOGIN", "COPY_OF_SLACK_LOGIN"} {
		if err := st.WithSlackLoginChain(ctx, source, "chain-a", []byte("seed"), reading(&seen)); err != nil || string(seen) != "seed" {
			t.Fatalf("%s's use before the first refresh read %q, %v; want the seed", source, seen, err)
		}
	}
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), refreshTo("refreshed")); err != nil {
		t.Fatalf("the first secret's refresh: %v", err)
	}
	var got []byte
	if err := st.WithSlackLoginChain(ctx, "COPY_OF_SLACK_LOGIN", "chain-a", []byte("seed"), reading(&got)); err != nil {
		t.Fatalf("the second secret's use: %v", err)
	}
	if string(got) != "refreshed" {
		t.Fatalf("the second secret's use read %q; want the chain the first stored", got)
	}
}

// TestASecretJoinsNoChainOnceItHasBeenRefreshed: a secret not yet on a chain that has been
// refreshed reads no chain, and is not put on it: its value's seed is a refresh token Slack has
// replaced, which proves nothing of holding the chain, so it must not open the chain's live token,
// whatever tier the secret has. Its next use reads none either.
func TestASecretJoinsNoChainOnceItHasBeenRefreshed(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), refreshTo("refreshed")); err != nil {
		t.Fatalf("the first secret's refresh: %v", err)
	}
	for range 2 {
		got := []byte("not read")
		if err := st.WithSlackLoginChain(ctx, "SLACK_COPY", "chain-a", []byte("seed"), reading(&got)); err != nil {
			t.Fatalf("the new secret's use: %v", err)
		}
		if got != nil {
			t.Fatalf("a new secret read %q from a refreshed chain; want no chain", got)
		}
	}
	var got []byte
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), reading(&got)); err != nil || string(got) != "refreshed" {
		t.Fatalf("the first secret's use reads %q, %v; want its chain as it stored it", got, err)
	}
}

// TestASlackLoginChainsUseWaitsForTheOneBeforeIt: while one use of a chain decides under the
// chain's lock, a second use of the same chain, on another connection as another broker process
// holds, waits on the chain's row and reads what the first stored once it ends; a use of another
// chain waits on nothing. Two broker pods therefore make one refresh between them, on a database of
// either default level.
func TestASlackLoginChainsUseWaitsForTheOneBeforeIt(t *testing.T) {
	for name, st := range chainStores(t, storetest.Open(t)) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			chain := "chain-a " + name
			if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", chain, []byte("seed"), leave); err != nil {
				t.Fatalf("seed the chain: %v", err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			first := make(chan error, 1)
			go func() {
				first <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", chain, []byte("seed"), func(sealed []byte, elsewhere bool) (chainRefresh, error) {
					close(entered)
					<-release
					return refreshTo("first's refresh")(sealed, elsewhere)
				})
			}()
			select {
			case <-entered:
			case err := <-first:
				t.Fatalf("the first use ended before it read the chain: %v", err)
			}
			if err := st.WithSlackLoginChain(ctx, "OTHER_LOGIN", "chain-b "+name, []byte("seed-b"), leave); err != nil {
				t.Fatalf("a use of another chain while the first runs: %v", err)
			}
			second, secondEnded := make(chan []byte, 1), make(chan error, 1)
			go func() {
				secondEnded <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", chain, []byte("seed"), func(sealed []byte, _ bool) (chainRefresh, error) {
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
// what the first stored once it ends, on a database of either default level. Each level seeds a
// chain of its own, so the level that runs second finds no row and races the insert too.
func TestTwoUsesSeedingOneChainAtOnceStoreOneSeed(t *testing.T) {
	for name, st := range chainStores(t, storetest.Open(t)) {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			chain := "fresh " + name
			entered, release := make(chan struct{}), make(chan struct{})
			first := make(chan error, 1)
			go func() {
				first <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", chain, []byte("first's seed"), func(sealed []byte, elsewhere bool) (chainRefresh, error) {
					close(entered)
					<-release
					return refreshTo("first's refresh")(sealed, elsewhere)
				})
			}()
			select {
			case <-entered:
			case err := <-first:
				t.Fatalf("the first use ended before it read the chain: %v", err)
			}
			second, secondEnded := make(chan []byte, 1), make(chan error, 1)
			go func() {
				secondEnded <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", chain, []byte("second's seed"), func(sealed []byte, _ bool) (chainRefresh, error) {
					second <- bytes.Clone(sealed)
					return nil, nil
				})
			}()
			waitOnTheChainsRow(t, st)
			var stored int
			counted := st.Pool.QueryRow(ctx, `select count(*) from slack_login_chains where chain = $1`, chain).Scan(&stored)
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

// TestAUseThatLostItsLockSendsNothing: a use that decided to refresh under the chain's lock and
// lost that lock before its claim was stored, as the server ending its session does, never runs
// its refresh: another use has taken the row and may have refreshed with the token it read.
func TestAUseThatLostItsLockSendsNothing(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), leave); err != nil {
		t.Fatalf("seed the chain: %v", err)
	}
	decided, resume := make(chan struct{}), make(chan struct{})
	var sent bool
	first := make(chan error, 1)
	go func() {
		first <- st.WithSlackLoginChain(context.WithoutCancel(ctx), "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
			close(decided)
			<-resume
			return func(context.Context) ([]byte, error) {
				sent = true
				return []byte("first's refresh"), nil
			}, nil
		})
	}()
	<-decided
	endIdleSession(t, st)
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), refreshTo("second's refresh")); err != nil {
		t.Fatalf("the second use: %v", err)
	}
	close(resume)
	if err := <-first; err == nil {
		t.Error("the use whose lock was lost ended with no error; want its claim refused")
	}
	if sent {
		t.Fatal("the first use sent its refresh after it lost the chain's lock and another use refreshed")
	}
	var got []byte
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), reading(&got)); err != nil || string(got) != "second's refresh" {
		t.Fatalf("the chain reads %q, %v; want the second use's answer", got, err)
	}
}

// TestAWriteOnADeadConnectionIsMadeAgain: the server ends every session of the pool while a
// refresh is at Slack, as a failover or a restarted database proxy does, so the write of Slack's
// answer first meets a dead connection. The write is made once more on a new one, and the answer
// is stored: Slack has rotated the chain, and its new pair would otherwise be lost.
//
// The named revert: one try of the write (endSlackLoginRefresh's for range 2 made 1).
func TestAWriteOnADeadConnectionIsMadeAgain(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), leave); err != nil {
		t.Fatalf("seed the chain: %v", err)
	}
	err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
		return func(context.Context) ([]byte, error) {
			conn, err := pgx.ConnectConfig(ctx, st.Pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Errorf("connect beside the pool: %v", err)
				return []byte("refreshed"), nil
			}
			defer conn.Close(ctx)
			var ended int
			if err := conn.QueryRow(ctx, `select count(pg_terminate_backend(pid)) from pg_stat_activity
				where datname = current_database() and pid <> pg_backend_pid()`).Scan(&ended); err != nil {
				t.Errorf("end the pool's sessions: %v", err)
			}
			return []byte("refreshed"), nil
		}, nil
	})
	if err != nil {
		t.Fatalf("a refresh whose pool lost its sessions at Slack = %v; want its answer stored", err)
	}
	var got []byte
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), reading(&got)); err != nil || string(got) != "refreshed" {
		t.Fatalf("the chain reads %q, %v; want the refresh's answer", got, err)
	}
}

// TestARefreshNeedsNoSecondConnection: a refresh is claimed on the connection that holds the
// chain's lock and runs holding none, so a store whose pool holds one connection still refreshes,
// and a pool's every connection holding a chain cannot wait on itself.
func TestARefreshNeedsNoSecondConnection(t *testing.T) {
	config := storetest.Open(t).Pool.Config()
	config.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	one := &store.Store{Pool: pool}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := one.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
		return func(ctx context.Context) ([]byte, error) {
			var read []byte
			if err := one.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-b", []byte("seed-b"), reading(&read)); err != nil {
				t.Errorf("another chain's use while this one's refresh runs, on a pool of one connection: %v", err)
			}
			return []byte("refreshed"), nil
		}, nil
	}); err != nil {
		t.Fatalf("a refresh on a pool of one connection: %v", err)
	}
}

// TestAUseWaitsForARefreshInFlightAndReadsItsAnswer: a use that finds another use's claimed
// refresh in flight sends none of its own: it waits for that refresh to end and reads the chain it
// stored, which it does not find due.
func TestAUseWaitsForARefreshInFlightAndReadsItsAnswer(t *testing.T) {
	waits := make(chan struct{}, 1)
	store.OnSlackLoginWait(t, func() {
		select {
		case waits <- struct{}{}:
		default:
		}
	})
	st := storetest.Open(t)
	ctx := t.Context()
	atSlack, answer := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
			return func(context.Context) ([]byte, error) {
				close(atSlack)
				<-answer
				return []byte("first's refresh"), nil
			}, nil
		})
	}()
	<-atSlack
	var got []byte
	var elsewhere bool
	second := make(chan error, 1)
	go func() {
		second <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func(sealed []byte, refreshElsewhere bool) (chainRefresh, error) {
			got, elsewhere = bytes.Clone(sealed), refreshElsewhere
			return nil, nil
		})
	}()
	testwait.Receive(t, "the second use's wait for the first's refresh", waits)
	close(answer)
	if err := <-first; err != nil {
		t.Fatalf("the first use: %v", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("the second use: %v", err)
	}
	if string(got) != "first's refresh" || elsewhere {
		t.Fatalf("the second use read %q with a refresh elsewhere %v; want the first's answer and none in flight", got, elsewhere)
	}
}

// TestAUseStopsWaitingAtHalfItsTime: a use whose wait for another use's refresh in flight has taken
// half of its time decides with that refresh still in flight, and its decision may not refresh.
func TestAUseStopsWaitingAtHalfItsTime(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	atSlack, answer := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
			return func(context.Context) ([]byte, error) {
				close(atSlack)
				<-answer
				return nil, nil
			}, nil
		})
	}()
	<-atSlack
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var elsewhere bool
	err := st.WithSlackLoginChain(short, "SLACK_LOGIN", "chain-a", []byte("seed"), func(_ []byte, refreshElsewhere bool) (chainRefresh, error) {
		elsewhere = refreshElsewhere
		return nil, nil
	})
	if err != nil || !elsewhere {
		t.Errorf("the waiting use = %v, deciding with a refresh in flight %v; want it to decide with the refresh in flight", err, elsewhere)
	}
	if err := st.WithSlackLoginChain(short, "SLACK_LOGIN", "chain-a", []byte("seed"), refreshTo("second's refresh")); err == nil {
		t.Error("a decision to refresh while another use's refresh is in flight was run; want it refused")
	}
	close(answer)
	if err := <-first; err != nil {
		t.Fatalf("the first use: %v", err)
	}
}

// TestARefreshEndsBeforeItsClaimCanBeTakenOver: the refresh runs under a deadline before its claim
// counts as no longer in flight, so no refresh is still sending once another use may claim the
// chain.
func TestARefreshEndsBeforeItsClaimCanBeTakenOver(t *testing.T) {
	st := storetest.Open(t)
	before := time.Now()
	err := st.WithSlackLoginChain(context.WithoutCancel(t.Context()), "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
		return func(ctx context.Context) ([]byte, error) {
			deadline, bounded := ctx.Deadline()
			if !bounded || !deadline.Before(before.Add(store.SlackLoginRefreshInFlight())) {
				t.Errorf("the refresh runs to %v (bounded %v); want before %v, when its claim lapses", deadline, bounded, before.Add(store.SlackLoginRefreshInFlight()))
			}
			return nil, nil
		}, nil
	})
	if err != nil {
		t.Fatalf("the use: %v", err)
	}
}

// TestAnAnswerIsNotStoredOnceItsClaimIsTakenOver: a refresh whose claim another use took over, as
// one does once the claim has lapsed, stores nothing of its answer, and its use fails; the chain
// stays as the other use left it.
func TestAnAnswerIsNotStoredOnceItsClaimIsTakenOver(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
		return func(context.Context) ([]byte, error) {
			if _, err := st.Pool.Exec(ctx, `update slack_login_refreshes set holder = 'another use' where chain = 'chain-a'`); err != nil {
				t.Errorf("take the claim over: %v", err)
			}
			return []byte("first's refresh"), nil
		}, nil
	})
	if err == nil {
		t.Fatal("a refresh whose claim was taken over stored its answer; want it dropped and the use failed")
	}
	if _, err := st.Pool.Exec(ctx, `delete from slack_login_refreshes where chain = 'chain-a'`); err != nil {
		t.Fatal(err)
	}
	var got []byte
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), reading(&got)); err != nil || string(got) != "seed" {
		t.Fatalf("the chain reads %q, %v; want the seed", got, err)
	}
}

// TestAClaimWhoseUseStoppedLapses: a claim whose use never ended it, as one whose broker pod
// stopped at Slack leaves, holds off every other refresh while it may still be in flight, and
// lapses past the store's bound, when the next use may refresh.
func TestAClaimWhoseUseStoppedLapses(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), leave); err != nil {
		t.Fatalf("seed the chain: %v", err)
	}
	if _, err := st.Pool.Exec(ctx, `insert into slack_login_refreshes (chain, holder) values ('chain-a', 'a stopped use')`); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var elsewhere bool
	if err := st.WithSlackLoginChain(short, "SLACK_LOGIN", "chain-a", []byte("seed"), func(_ []byte, refreshElsewhere bool) (chainRefresh, error) {
		elsewhere = refreshElsewhere
		return nil, nil
	}); err != nil || !elsewhere {
		t.Fatalf("a use beside a live claim = %v, deciding with a refresh in flight %v; want it in flight", err, elsewhere)
	}
	if _, err := st.Pool.Exec(ctx, `update slack_login_refreshes set started_at = now() - make_interval(secs => $1)`, store.SlackLoginRefreshInFlight().Seconds()+1); err != nil {
		t.Fatal(err)
	}
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), refreshTo("refreshed")); err != nil {
		t.Fatalf("a refresh once the claim lapsed: %v", err)
	}
	var got []byte
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), reading(&got)); err != nil || string(got) != "refreshed" {
		t.Fatalf("the chain reads %q, %v; want the refresh made once the claim lapsed", got, err)
	}
}

// TestARefreshThatEndsWithoutAnAnswerEndsItsClaim: a refresh that failed, as one Slack refused
// does, ends its claim, so the next use finds no refresh in flight.
func TestARefreshThatEndsWithoutAnAnswerEndsItsClaim(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	refused := errors.New("Slack refused the refresh")
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
		return func(context.Context) ([]byte, error) { return nil, refused }, nil
	}); !errors.Is(err, refused) {
		t.Fatalf("the refused use = %v; want %v", err, refused)
	}
	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := st.WithSlackLoginChain(short, "SLACK_LOGIN", "chain-a", []byte("seed"), func(_ []byte, elsewhere bool) (chainRefresh, error) {
		if elsewhere {
			t.Error("the next use found the refused use's refresh in flight; want its claim ended")
		}
		return nil, nil
	}); err != nil {
		t.Fatalf("the next use: %v", err)
	}
}

// TestASecretsStaleChainsAreRetired: a use of a chain takes its secret off the other chains it used
// that no use has seeded or refreshed for a day, as an older sign-in's chain is once a new sign-in
// replaced it, and retires each that no secret holds any more, so its live refresh token does not
// stay in the database: the row keeps no chain. A chain only another secret used, a chain seeded
// within the day, and one seeded before it but refreshed within it stay, as an older sign-in's chain
// does while a pod that has not yet read the new value still uses it.
func TestASecretsStaleChainsAreRetired(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	seed := func(source, chain string) {
		t.Helper()
		if err := st.WithSlackLoginChain(ctx, source, chain, []byte("seed"), leave); err != nil {
			t.Fatalf("seed %s %s: %v", source, chain, err)
		}
	}
	seed("SLACK_LOGIN", "old")
	seed("SLACK_LOGIN", "recent")
	seed("SLACK_LOGIN", "refreshed")
	seed("OTHER_LOGIN", "other-old")
	if _, err := st.Pool.Exec(ctx, `update slack_login_chains set created_at = now() - interval '25 hours' where chain in ('old', 'refreshed', 'other-old')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool.Exec(ctx, `update slack_login_chains set refreshed_at = now() - interval '1 hour' where chain = 'refreshed'`); err != nil {
		t.Fatal(err)
	}
	seed("SLACK_LOGIN", "new")
	rows, err := st.Pool.Query(ctx, `select chain from slack_login_chains where sealed is not null order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for rows.Next() {
		var chain string
		if err := rows.Scan(&chain); err != nil {
			t.Fatal(err)
		}
		left = append(left, chain)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"new", "other-old", "recent", "refreshed"}; !slices.Equal(left, want) {
		t.Fatalf("the chains left are %v; want %v", left, want)
	}
}

// TestAChainAnotherSecretStillUsesIsNotRetired: two secrets that hold one sign-in share its chain.
// When one of them moves to a new sign-in, its sweep does not retire the shared chain while the
// other secret still holds that sign-in, even one that has not used it for a day; once the other
// moves on too, the chain is retired.
func TestAChainAnotherSecretStillUsesIsNotRetired(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	use := func(source, chain string) []byte {
		t.Helper()
		read := []byte("not read")
		if err := st.WithSlackLoginChain(ctx, source, chain, []byte("seed"), reading(&read)); err != nil {
			t.Fatalf("a use of %s by %s: %v", chain, source, err)
		}
		return read
	}
	use("SLACK_LOGIN", "shared")
	use("COPY_OF_SLACK_LOGIN", "shared")
	use("SLACK_LOGIN", "shared")
	age := func() {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, `update slack_login_chains set created_at = now() - interval '25 hours' where chain = 'shared'`); err != nil {
			t.Fatal(err)
		}
	}
	age()
	use("SLACK_LOGIN", "new")
	if got := use("COPY_OF_SLACK_LOGIN", "shared"); string(got) != "seed" {
		t.Fatalf("the shared chain reads %q for the secret that still holds its sign-in; want it kept", got)
	}
	age()
	use("COPY_OF_SLACK_LOGIN", "newer")
	if got := use("COPY_OF_SLACK_LOGIN", "shared"); got != nil {
		t.Fatalf("the shared chain reads %q once both secrets moved on; want it retired", got)
	}
}

// TestASweepDoesNotRetireAChainAnotherUseIsTaking: a secret's use of a stale chain registers the
// secret on it under the chain's lock. A sweep by another secret that moved on, made while that use
// has not committed, must not retire the chain from a read taken before the registration: the
// chain is in use, and the secret that is using it would need a new sign-in.
func TestASweepDoesNotRetireAChainAnotherUseIsTaking(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "shared", []byte("seed"), leave); err != nil {
		t.Fatalf("the first secret's use: %v", err)
	}
	if _, err := st.Pool.Exec(ctx, `update slack_login_chains set created_at = now() - interval '25 hours' where chain = 'shared'`); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	taking := make(chan error, 1)
	go func() {
		taking <- st.WithSlackLoginChain(ctx, "COPY_OF_SLACK_LOGIN", "shared", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
			close(entered)
			<-release
			return nil, nil
		})
	}()
	<-entered
	sweep := make(chan error, 1)
	go func() { sweep <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "new", []byte("new seed"), leave) }()
	testwait.Until(t, "the sweep to end, or to wait on the chain the other use holds", func() (bool, bool) {
		var waiting int
		if err := st.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("transactionid")).Scan(&waiting); err != nil {
			t.Fatalf("read the lock waiters: %v", err)
		}
		return true, waiting == 1 || len(sweep) == 1
	})
	close(release)
	if err := <-taking; err != nil {
		t.Fatalf("the use that takes the chain: %v", err)
	}
	if err := <-sweep; err != nil {
		t.Fatalf("the sweep: %v", err)
	}
	var got []byte
	if err := st.WithSlackLoginChain(ctx, "COPY_OF_SLACK_LOGIN", "shared", []byte("seed"), reading(&got)); err != nil || string(got) != "seed" {
		t.Fatalf("the chain reads %q, %v for the secret that took it; want it kept", got, err)
	}
}

// TestAClaimThatCouldNotBeEndedIsNamed: a refresh that failed, and whose claim the store could not
// end either, answers both failures, so the failure of the store, which leaves the claim to lapse
// and holds off the chain's refreshes meanwhile, is not hidden behind the refresh's.
func TestAClaimThatCouldNotBeEndedIsNamed(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	refused := errors.New("Slack refused the refresh")
	err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "chain-a", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
		return func(context.Context) ([]byte, error) {
			if _, err := st.Pool.Exec(ctx, `alter table slack_login_refreshes rename to slack_login_refreshes_away`); err != nil {
				t.Errorf("take the claims' table away: %v", err)
			}
			return nil, refused
		}, nil
	})
	if !errors.Is(err, refused) || !strings.Contains(err.Error(), "store the Slack login chain: ") {
		t.Fatalf("WithSlackLoginChain = %v; want the refusal and the claim that could not be ended", err)
	}
}

// TestASweepTakesOffOnlyASourceUnusedForADay: RetireSlackLoginSources reads the policy of the
// broker pod that runs it, which can lag another pod's: a secret created a moment ago is in one
// pod's policy and not yet in another's. So the sweep takes a source the policy does not list off
// its chain only once that source has gone a day without a use, and leaves alone a chain whose
// refresh is in flight, sources included. A source used within the day keeps its chain whatever
// the policy says; one unused for a day and unlisted, as a deleted secret's, is taken off, and its
// chain, which no source is left on, is retired.
func TestASweepTakesOffOnlyASourceUnusedForADay(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	// retire runs the sweep with a policy that lists nothing, in a transaction of its own, as the
	// broker's fenced sweep runs it in its own.
	retire := func() (int, error) {
		tx, err := st.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			return 0, err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		retired, err := st.RetireSlackLoginSources(ctx, tx, func(string) bool { return false })
		if err != nil {
			return 0, err
		}
		return retired, tx.Commit(ctx)
	}
	if err := st.WithSlackLoginChain(ctx, "NEW_SECRET", "fresh", []byte("seed"), refreshTo("refreshed")); err != nil {
		t.Fatalf("a use of the new secret's chain: %v", err)
	}
	if retired, err := retire(); err != nil || retired != 0 {
		t.Fatalf("a sweep that lists nothing, beside a source used a moment ago = %d retired, %v; want none", retired, err)
	}
	var got []byte
	if err := st.WithSlackLoginChain(ctx, "NEW_SECRET", "fresh", []byte("seed"), reading(&got)); err != nil || string(got) != "refreshed" {
		t.Fatalf("the new secret's chain reads %q, %v after the sweep; want it kept, and the secret still on it", got, err)
	}
	atSlack, answer := make(chan struct{}), make(chan struct{})
	refreshing := make(chan error, 1)
	go func() {
		refreshing <- st.WithSlackLoginChain(ctx, "BUSY_SECRET", "busy", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
			return func(context.Context) ([]byte, error) {
				close(atSlack)
				<-answer
				return []byte("busy refreshed"), nil
			}, nil
		})
	}()
	<-atSlack
	if _, err := st.Pool.Exec(ctx, `update slack_login_chain_sources set used_at = now() - interval '25 hours'`); err != nil {
		t.Fatal(err)
	}
	if retired, err := retire(); err != nil || retired != 1 {
		t.Fatalf("a sweep that lists nothing, beside two sources unused for a day = %d retired, %v; want the one chain with no refresh in flight", retired, err)
	}
	close(answer)
	if err := <-refreshing; err != nil {
		t.Fatalf("the refresh in flight during the sweep: %v", err)
	}
	if err := st.WithSlackLoginChain(ctx, "BUSY_SECRET", "busy", []byte("seed"), reading(&got)); err != nil || string(got) != "busy refreshed" {
		t.Fatalf("the chain whose refresh was in flight reads %q, %v; want its answer, and its secret still on it", got, err)
	}
	got = []byte("not read")
	if err := st.WithSlackLoginChain(ctx, "NEW_SECRET", "fresh", []byte("seed"), reading(&got)); err != nil || got != nil {
		t.Fatalf("the chain of a source unused for a day and unlisted reads %q, %v; want it retired", got, err)
	}
}

// TestARetiredChainIsNotSeededAgain: the chain a stale-chain sweep took out is not seeded again
// from the sign-in's value, whose refresh token Slack replaced when the chain was refreshed: a use
// reads no chain, so the minter refuses it as a login that needs a new sign-in and sends Slack
// nothing.
func TestARetiredChainIsNotSeededAgain(t *testing.T) {
	st := storetest.Open(t)
	ctx := t.Context()
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "old", []byte("seed"), refreshTo("refreshed")); err != nil {
		t.Fatalf("refresh the old chain: %v", err)
	}
	if _, err := st.Pool.Exec(ctx, `update slack_login_chains set refreshed_at = now() - interval '25 hours' where chain = 'old'`); err != nil {
		t.Fatal(err)
	}
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "new", []byte("new seed"), leave); err != nil {
		t.Fatalf("a use of the new sign-in's chain: %v", err)
	}
	got := []byte("not read")
	if err := st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "old", []byte("seed"), reading(&got)); err != nil {
		t.Fatalf("a use of the old chain: %v", err)
	}
	if got != nil {
		t.Fatalf("the retired chain's use read %q; want no chain", got)
	}
}

// TestAChainsTransactionEndsWhenItsConnectionIdlesPastItsBound: a use whose transaction holds the
// chain's row and does nothing on its connection past the idle bound is ended by the server, which
// frees the row for the other pods: a second use takes it while the first still decides. A
// connection that went half-open would otherwise hold the row until TCP noticed. The first use then
// fails and runs no refresh. Not parallel: it changes the bound every use reads.
func TestAChainsTransactionEndsWhenItsConnectionIdlesPastItsBound(t *testing.T) {
	store.SetSlackLoginChainIdleBound(t, time.Second)
	st := storetest.Open(t)
	ctx := t.Context()
	entered, resume := make(chan struct{}), make(chan struct{})
	var sent bool
	first := make(chan error, 1)
	go func() {
		first <- st.WithSlackLoginChain(context.WithoutCancel(ctx), "SLACK_LOGIN", "idle", []byte("seed"), func([]byte, bool) (chainRefresh, error) {
			close(entered)
			<-resume
			return func(context.Context) ([]byte, error) {
				sent = true
				return []byte("first's refresh"), nil
			}, nil
		})
	}()
	<-entered
	var got []byte
	second := make(chan error, 1)
	go func() { second <- st.WithSlackLoginChain(ctx, "SLACK_LOGIN", "idle", []byte("seed"), reading(&got)) }()
	if err := testwait.Receive(t, "the second use, once the server ended the first's idle transaction", second); err != nil || string(got) != "seed" {
		t.Fatalf("the second use read %q, %v; want the seed", got, err)
	}
	close(resume)
	if err := <-first; err == nil || sent {
		t.Fatalf("the first use = %v, its refresh run %v; want it failed and nothing sent", err, sent)
	}
}
