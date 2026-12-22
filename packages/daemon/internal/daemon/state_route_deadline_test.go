package daemon

// The state route's own bound (INFRA-3169 R3), over a real pool on a real database: a read that
// does not finish ends at the route's deadline instead of holding its transaction for as long as
// the client holds its socket, and the connection it was holding is back in the pool afterwards.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldState is a state projection that does not finish while it is held: its read waits for the
// context it was given to end and reports that ending, which is what the daemon's own projection
// does when a query of it is cut short, and what the production failure looked like from the
// route — a read inside an open transaction that never came back. Released, it answers an empty
// state, which is all the second read of the test needs. api.StateSource is an interface, so the
// route takes this in the daemon's own source's place (daemon_state.go's source). Its observed view
// is held and released the same way.
type heldState struct {
	held atomic.Bool
}

func (s *heldState) State(ctx context.Context, _ pgx.Tx) (api.State, []supervise.Claim, error) {
	if !s.held.Load() {
		return api.State{}, nil, nil
	}
	<-ctx.Done()
	return api.State{}, nil, ctx.Err()
}

// Record is the state's record of one issue, answered as State answers the whole state.
func (s *heldState) Record(ctx context.Context, tx pgx.Tx, _ string, _ *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	return s.State(ctx, tx)
}

func (s *heldState) ObservedState(ctx context.Context, _ pgx.Tx) (api.State, []supervise.Claim, error) {
	if !s.held.Load() {
		return api.State{}, nil, nil
	}
	<-ctx.Done()
	return api.State{}, nil, ctx.Err()
}

// Claim answers no claim: the state this source answers holds none.
func (*heldState) Claim(context.Context, pgx.Tx, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

// stateTargets is the state route's two answers, the whole state and the observed view, which
// read through one transaction under one bound (api's stateRoute).
var stateTargets = []string{"/legion/v1/state", "/legion/v1/state?view=observed"}

// backendIdleInTransaction is one of the two conditions this package's tests count the daemon's
// backends under: a backend inside an open transaction with no statement running, which is the
// state the production failure left all 32 production connections in (store's idleBound). The
// other is a backend waiting on a lock, read from pg_locks (lockwaittest.Waiting, whose package
// comment says why not from the wait event), which for a pool of one connection is a pool with no
// free connection — a read the daemon makes from then on waits for the test's transaction to end
// (readyz_test.go).
const backendIdleInTransaction = "state = 'idle in transaction'"

// daemonBackends counts the backends of application that condition holds of now, read on the
// test's own connection. It selects on the application name alone, the way this package's other
// census of the daemon's backends does (terminateDaemonBackends): the name is the test's, where
// the database and the login are shared with every other test running against the same
// PostgreSQL.
func daemonBackends(t *testing.T, pool *store.Pool, application, condition string) int {
	t.Helper()
	var count int
	err := pool.QueryRow(context.Background(),
		"select count(*) from pg_stat_activity where application_name = $1 and "+condition,
		application,
	).Scan(&count)
	if err != nil {
		t.Fatalf("count the backends of %s that are %s: %v", application, condition, err)
	}
	return count
}

// awaitOneLockWaiter waits until one backend of pool's own database waits on a lock, read from
// pg_locks (lockwaittest.Waiting): a statement the test started is blocked on a transaction the
// test holds.
// It counts by database rather than by application name, since each test clones a database of its
// own (isolatedOutboxPool), so the count reads that test's backends alone.
func awaitOneLockWaiter(t *testing.T, pool *store.Pool, what string) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		var waiting int
		if err := pool.QueryRow(context.Background(),
			"select count(*) from pg_stat_activity where datname = current_database() and "+lockwaittest.Waiting).Scan(&waiting); err != nil {
			t.Fatalf("count the backends waiting on a lock: %v", err)
		}
		return waiting == 1
	})
}

// A state read that does not finish is ended by the route's own deadline: the client is answered
// a failure while it is still connected, the transaction is ended rather than left open, and the
// connection goes back to the pool for the next caller. The observed view is read the same way.
//
// Without the route's deadline this same test hangs: the only thing that would end the read is
// the client giving up, so nothing answers and the test fails when its client runs out of
// patience. That is the measured failure — 32 connections of the production pool held by reads
// nobody ended — in one request.
func TestTheStateRouteEndsItsTransactionAtItsDeadline(t *testing.T) {
	t.Parallel()
	// The route's bound as this test sets it (api.Options.StateReadBound), seconds rather than
	// the daemon's own 60, which is what api's default pins. Nothing in this test is slow but
	// the hold, so two seconds cuts nothing legitimate here.
	const bound = 2 * time.Second
	// The client waits far longer than that, because what this measures is the route answering
	// of its own accord: a client that gave up first would prove nothing at all.
	const clientPatience = 20 * time.Second

	// A database of this test's own and a pool of its own on it, to watch the daemon's
	// connections from outside; the daemon's store is opened on that database with one
	// connection, the application name the census selects on, and a health check that never
	// replaces that connection behind the test's back (daemonDSN).
	watcher := isolatedOutboxPool(t)
	application := "legion-daemon-" + strings.ToLower(randomSuffix(t))
	st, err := testpg.OpenStore(context.Background(), daemonDSN(t, watcher, application))
	if err != nil {
		t.Fatalf("open the daemon's store: %v", err)
	}
	t.Cleanup(st.Close)

	state := &heldState{}
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		State: state, StateTransactions: st.Pool(), StateReadBound: bound, OperatorToken: testOperatorToken, Log: quietLogger(),
	}).Handler
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := &http.Client{Timeout: clientPatience}

	for _, target := range stateTargets {
		state.held.Store(true)
		started := time.Now()
		response, err := operatorGet(context.Background(), client, server.URL+target)
		if err != nil {
			t.Fatalf("the held read of %s did not answer within the client's %s: %v", target, clientPatience, err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatalf("read what the held read of %s answered: %v", target, err)
		}
		if response.StatusCode != http.StatusInternalServerError {
			t.Fatalf("the held read of %s answered %d (%s), want 500 at the route's own deadline",
				target, response.StatusCode, strings.TrimSpace(string(body)))
		}
		if took := time.Since(started); took < bound {
			t.Fatalf("the held read of %s answered after %s, want it held to the route's %s bound", target, took, bound)
		}

		// The transaction is ended, not merely abandoned by a handler that returned: no backend of
		// the daemon's pool sits inside one.
		testwait.Eventually(t, "the state route's transaction to end", func() bool {
			return daemonBackends(t, watcher, application, backendIdleInTransaction) == 0
		})

		// And the connection is back: the daemon's pool has exactly one, so a read that is served
		// at all is served on the connection the held read gave up.
		state.held.Store(false)
		next, err := operatorGet(context.Background(), client, server.URL+target)
		if err != nil {
			t.Fatalf("the read of %s after the held one: %v", target, err)
		}
		served, err := io.ReadAll(next.Body)
		next.Body.Close()
		if err != nil {
			t.Fatalf("read what the next read of %s answered: %v", target, err)
		}
		if next.StatusCode != http.StatusOK {
			t.Fatalf("the read of %s after the held one answered %d (%s), want the connection back and the state served",
				target, next.StatusCode, strings.TrimSpace(string(served)))
		}
	}
}

func TestComposedTreesWaitIgnoresAnUnrelatedBackend(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	const tree = "TEST-1"
	const takeKey = `select pg_advisory_xact_lock(1208003, hashtext('tree/' || $1))`
	holder := holdLock(t, pool.Config(), "the tree key of "+tree, takeKey, tree)
	reader := holdLock(t, pool.Config(), "an ordinary read of issues", `select count(*) from issues`)
	unrelated := holdLock(t, pool.Config(), "the unrelated writer's connection", `select 1`)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	done := make(chan error, 1)
	go func() {
		defer close(done)
		_, err := unrelated.tx.Exec(ctx, takeKey, tree)
		done <- err
	}()
	defer func() {
		cancel()
		<-done
	}()

	// First establish that a real waiter would satisfy a probe that checks only the holder.
	var waiting composedTreesLockWait
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the unrelated backend to queue behind the tree key holder", func() bool {
		select {
		case err := <-done:
			t.Fatalf("the unrelated backend answered while the tree key was held: %v", err)
		default:
		}
		waiting = composedTreesWaitsOn(t, ctx, pool, holder.pid, unrelated.pid, tree)
		return waiting.treeKey
	})
	if got := composedTreesWaitsOn(t, ctx, pool, holder.pid, reader.pid, tree); got != (composedTreesLockWait{}) {
		t.Fatalf("attributed the unrelated backend %d's wait to reader backend %d: %s", unrelated.pid, reader.pid, got.description)
	}
	t.Logf("backend %d waited behind %d on the tree key; reader backend %d did not", unrelated.pid, holder.pid, reader.pid)

	holder.commit(t)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the unrelated backend did not take the tree key after release: %v", err)
		}
	case <-ctx.Done():
		t.Fatalf("the unrelated backend did not answer after release: %v", ctx.Err())
	}
}

const composedTreesKeyLock = `locktype = 'advisory' and classid = 1208003 and objsubid = 2
	and objid::bigint = (hashtext('tree/' || $2)::bigint & 4294967295)`

type composedTreesLockWait struct {
	description string
	query       string
	treeKey     bool
}

func composedTreesWaitsOn(t *testing.T, ctx context.Context, pool *store.Pool, holder, waiter int, tree string) composedTreesLockWait {
	t.Helper()
	var wait composedTreesLockWait
	err := pool.QueryRow(ctx, `select format('backend %s waits on %s %s in %L', l.pid, l.locktype,
		coalesce(c.relname, l.transactionid::text, l.classid::text || '/' || l.objid::text, ''), a.query),
		a.query, coalesce(`+composedTreesKeyLock+`, false)
		from pg_locks l join pg_stat_activity a on a.pid = l.pid left join pg_class c on c.oid = l.relation
		where a.datname = current_database() and not l.granted and l.pid = $3 and $1 = any(pg_blocking_pids(l.pid))`, holder, tree, waiter).
		Scan(&wait.description, &wait.query, &wait.treeKey)
	if err == pgx.ErrNoRows {
		return composedTreesLockWait{}
	}
	if err != nil {
		t.Fatalf("read whether backend %d waits behind backend %d: %v", waiter, holder, err)
	}
	return wait
}
