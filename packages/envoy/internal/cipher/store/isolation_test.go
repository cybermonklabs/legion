package store_test

import (
	"context"
	"fmt"
	neturl "net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/oidc"
	"github.com/cybermonklabs/legion/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

func repeatableReadDatabase(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	url := storetest.URL(t)
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `do $$ begin
		execute format('alter database %I set default_transaction_isolation = %L', current_database(), 'repeatable read');
	end $$`); err != nil {
		t.Fatalf("make repeatable read the test database's default: %v", err)
	}
	return url
}

func TestABrokerConnectionRunsAtReadCommittedOnARepeatableReadDatabase(t *testing.T) {
	ctx := context.Background()
	url := repeatableReadDatabase(t)
	read := func(name, want string, query func(ctx context.Context, sql string, args ...any) pgx.Row) {
		t.Helper()
		var isolation string
		if err := query(ctx, `show transaction_isolation`).Scan(&isolation); err != nil {
			t.Fatalf("%s: show transaction_isolation: %v", name, err)
		}
		if isolation != want {
			t.Errorf("%s runs at %q, want %s", name, isolation, want)
		}
	}
	plain, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("control: connect without the broker's settings: %v", err)
	}
	t.Cleanup(func() { plain.Close(context.Background()) })
	read("control: a plain connection to the database", "repeatable read", plain.QueryRow)
	if t.Failed() {
		t.FailNow()
	}

	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("open the broker's store: %v", err)
	}
	t.Cleanup(st.Close)
	read("the broker's pool", "read committed", st.Pool.QueryRow)
	if err := pgx.BeginFunc(ctx, st.Pool, func(tx pgx.Tx) error {
		read("a transaction that names no level", "read committed", tx.QueryRow)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	listener, err := st.Listener(ctx)
	if err != nil {
		t.Fatalf("open the listener connection: %v", err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })
	read("the listener connection", "read committed", listener.QueryRow)
	aside, err := st.Aside()
	if err != nil {
		t.Fatalf("open the pool beside the broker's: %v", err)
	}
	read("the pool beside the broker's", "read committed", aside.QueryRow)

	reused, err := st.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a pooled connection: %v", err)
	}
	if err := pgmigrate.ResetSession(ctx, reused.Conn()); err != nil {
		reused.Release()
		t.Fatalf("reset the session as the migration runner does before it gives the connection back: %v", err)
	}
	read("a pooled connection after discard all", "read committed", reused.QueryRow)
	reused.Release()

	asking, err := neturl.Parse(url)
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	query := asking.Query()
	query.Set("DEFAULT_TRANSACTION_ISOLATION", "repeatable read")
	asking.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	shouting, err := store.Open(ctx, asking.String())
	if err != nil {
		t.Fatalf("open the broker's store from a URL naming the isolation in upper case: %v", err)
	}
	t.Cleanup(shouting.Close)
	if got, ok := shouting.Pool.Config().ConnConfig.RuntimeParams["DEFAULT_TRANSACTION_ISOLATION"]; ok {
		t.Errorf("a URL naming the isolation in upper case leaves %q under that name in the startup parameters, beside the setting's own", got)
	}
	read("the pool of a store whose URL named the isolation in upper case", "read committed", shouting.Pool.QueryRow)
}

func TestABrokerConnectionRunsWithoutJIT(t *testing.T) {
	ctx := context.Background()
	url := storetest.URL(t, "jit=on")
	requireJIT := func(name, want string, conn storetest.Querier) {
		t.Helper()
		var jit string
		if err := conn.QueryRow(ctx, `show jit`).Scan(&jit); err != nil || jit != want {
			t.Errorf("%s runs with jit %q, %v; want %s", name, jit, err, want)
		}
	}
	plain, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("control: connect without the broker's settings: %v", err)
	}
	t.Cleanup(func() { plain.Close(context.Background()) })
	requireJIT("control: a plain connection to the address", "on", plain)
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("open the broker's store: %v", err)
	}
	t.Cleanup(st.Close)
	requireJIT("the broker's pool", "off", st.Pool)
	listener, err := st.Listener(ctx)
	if err != nil {
		t.Fatalf("open the listener connection: %v", err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })
	requireJIT("the listener connection", "off", listener)
}

// Brokers that start for the first time at once on a database whose default isolation is
// repeatable read each record their candidacy and the sign-in status: no write of one fails
// another with SQLSTATE 40001.
func TestBrokersStartingAtOnceOnARepeatableReadDatabaseEachWrite(t *testing.T) {
	const rounds, brokers = 6, 6
	ctx := context.Background()
	for round := range rounds {
		url := repeatableReadDatabase(t)
		stores := make([]*store.Store, brokers)
		for i := range stores {
			st, err := store.Open(ctx, url)
			if err != nil {
				t.Fatalf("round %d: open broker %d's store: %v", round, i, err)
			}
			t.Cleanup(st.Close)
			stores[i] = st
		}
		at := time.Now().Truncate(time.Microsecond)
		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make([][5]error, brokers)
		for i, s := range stores {
			wg.Go(func() {
				<-start
				errs[i] = [5]error{
					s.BeatPolicyReplica(ctx, store.PolicyReplica{Process: fmt.Sprintf("p%d", i), Serves: "https://a",
						ProfileGeneration: 1, ProfileFileDigest: "one", ConfigurationDigest: "configuration", SnapshotDigest: "s", LiveFor: time.Minute}),
					s.RecordClientCheck(ctx, string(oidc.ClientCheckReady), at),
					s.RecordSignIn(ctx, at),
					s.RecordFailedSignIn(ctx, "bad_nonce", at),
					s.RecordDecision(ctx, at),
				}
			})
		}
		close(start)
		wg.Wait()
		for i, written := range errs {
			for w, err := range written {
				if err != nil {
					t.Errorf("round %d, broker %d, write %d: %v", round, i, w, err)
				}
			}
		}
		var addresses, candidates, statuses int
		if err := stores[0].Pool.QueryRow(ctx, `select (select count(*) from policy_addresses where serves = 'https://a'),
			(select count(*) from policy_replicas where serves = 'https://a'), (select count(*) from signin_status)`).
			Scan(&addresses, &candidates, &statuses); err != nil || addresses != 1 || candidates != brokers || statuses != 1 {
			t.Errorf("round %d: %d address rows, %d candidates, %d sign-in status rows (%v); want 1, %d, 1", round, addresses, candidates, statuses, err, brokers)
		}
		for _, s := range stores {
			s.Close()
		}
	}
}
