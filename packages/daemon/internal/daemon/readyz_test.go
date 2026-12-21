package daemon

// The daemon saying when it is serving (INFRA-3169, R5): a whole daemon over a pool of one
// connection, read on real HTTP at the two moments that decide the probe — while it serves HTTP
// and has not latched, and once it has.

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// GET /readyz is 503 while the daemon has not reached serving and 200 from the moment it has, and
// it reads no database on the way.
//
// The daemon is held at the moment that decides it: the seam the boot offers a test
// (overrides.beforeServingLatched) runs once the goroutine that serves the API has begun and
// before the readiness latch is set, so the daemon answers HTTP — /healthz is 200, which is what
// startDaemon waited for — while /readyz must still refuse, naming what it waits for. Released,
// the latch is set and the same read is 200.
//
// That 200 is answered while the daemon's pool has no free connection, which is what proves the
// route reads no database. The daemon's DSN gives its pool one connection (daemonDSN), the test's
// own transaction holds an access exclusive lock on `claims` — a table the state projection reads
// (source.State's ShownClaimsTx) — and a GET /legion/v1/state sent from a goroutine waits
// for that lock inside the transaction the route holds that connection with. That request waits
// under a replyContext of its own, which ends replySpare past testwait's default span from the
// request, or replySpare before the test binary's deadline where that is sooner: after the wait
// for the lock and the readiness read have ended, so an answer before the readiness read is the
// daemon's and never the client giving up. The build of the indexes of claims
// (store.Store.BuildClaimIndexes) dials a connection of its own under the same application name,
// and its read of the catalog would wait on that lock too, so
// the test locks `claims` only once the daemon has logged that build's end: from then on the
// daemon's pool connection is the only backend of that name that can wait on the lock. The test
// reads pg_locks on its own pool to see the daemon's one backend's lock request queued before it
// asks, and again after, and checks that the state request is still unanswered, so the connection
// was busy for the whole of the readiness read (lockwaittest.Waiting, whose package comment says
// why not from the wait event). A route that touched the pool would wait there with everything
// else, and each readiness read carries a context of its own that ends readyzBound after the read
// is sent (readyz), so such a regression fails this test rather than hanging the package.
//
// On this change's base the same read answers 404 with the catch-all body that names no route
// (`{"error":"no route"}`): the mux has no /readyz at all.
func TestReadyzIsFalseUntilTheDaemonServes(t *testing.T) {
	t.Parallel()
	// A database of this test's own and a pool of its own on it: the lock below and the reads of
	// pg_stat_activity go over a connection the daemon neither owns nor can wait for.
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	application := "legion-daemon-" + strings.ToLower(randomSuffix(t))
	cfg.PostgresDSN = daemonDSN(t, pool, application)

	o := fakeRuntime(fake.NewRuntime(), &built{})
	serving, release := make(chan struct{}), make(chan struct{})
	o.beforeServingLatched = func(ctx context.Context) {
		close(serving)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	logged := &syncBuffer{}
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logged, nil)))

	testwait.Receive(t, "the daemon to reach the seam before its latch", serving)
	if status, body := readyz(t, d); status != http.StatusServiceUnavailable || !strings.Contains(string(body), "the daemon to serve") {
		t.Fatalf("GET /readyz while the daemon has not latched = %d %s, want 503 naming the serving it waits for", status, body)
	}

	// The build of the indexes of claims ends before the lock is taken: its own connection would
	// otherwise wait on the lock as well, and be counted with the daemon's one connection below.
	// Its first line after the start is its end, a retry or a refusal; only the end lets the test
	// go on, and any other names what the build hit.
	built := testwait.Until(t, "the daemon's build of the indexes of claims to end", func() (map[string]any, bool) {
		for _, message := range []string{claimIndexBuildEnded, claimIndexBuildRetried, claimIndexBuildRefused} {
			if lines := loggedMessages(t, logged.String(), message); len(lines) != 0 {
				return lines[len(lines)-1], true
			}
		}
		return nil, false
	})
	if built["msg"] != claimIndexBuildEnded || built["level"] != "INFO" {
		t.Fatalf("the daemon's build of the indexes of claims did not end before the test's lock: %v", built)
	}

	// The daemon's one connection is made busy and held there, before the latch is released: the
	// lock is taken first, then the state request, which the lock stops inside the route's own
	// transaction. The begin, the lock, the state request and the commit each wait for their reply
	// under a replyContext of their own: pgx's begin reads its context for the begin alone, so the
	// transaction outlives it.
	begun, cancelBegun := replyContext(t)
	defer cancelBegun()
	tx, err := pool.BeginTx(begun, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the locking transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	locked, cancelLocked := replyContext(t)
	defer cancelLocked()
	if _, err := tx.Exec(locked, "lock table claims in access exclusive mode"); err != nil {
		t.Fatalf("lock the claims table against the daemon: %v", err)
	}
	asked, cancelAsked := replyContext(t)
	defer cancelAsked()
	state := make(chan int, 1)
	go func() { state <- getStatus(asked, d, "/legion/v1/state") }()
	testwait.Eventually(t, "the daemon's one connection to wait on the test's lock", func() bool {
		return daemonBackends(t, pool, application, lockwaittest.Waiting) == 1
	})

	close(release)
	var status int
	var body []byte
	if !testwait.Holds(testwait.Bounded(t, readyzBound, time.Second), 20*time.Millisecond, func() bool {
		status, body = readyz(t, d)
		return status == http.StatusOK
	}) {
		t.Fatalf("GET /readyz once the daemon serves = %d %s, want 200", status, body)
	}
	select {
	case answered := <-state:
		t.Fatalf("the state request answered %d before the readiness read, so the daemon's connection was free for it", answered)
	default:
	}
	if waiting := daemonBackends(t, pool, application, lockwaittest.Waiting); waiting != 1 {
		t.Fatalf("%d of the daemon's backends wait on the test's lock after the readiness read, want its one connection still held", waiting)
	}

	// The lock goes, and the request that held the connection finishes: nothing of this test is
	// left waiting on the daemon when it stops.
	committed, cancelCommitted := replyContext(t)
	defer cancelCommitted()
	if err := tx.Commit(committed); err != nil {
		t.Fatalf("commit the locking transaction: %v", err)
	}
	if answered := testwait.Receive(t, "the state request's answer once the lock was released", state); answered != http.StatusOK {
		t.Fatalf("GET the state once the lock was released = %d, want 200", answered)
	}
}

// getStatus is the status of one GET of path, and 0 for a request that never answered: it runs on
// a goroutine of the test's, which may fail nothing itself, and what the caller reads is whether
// the request is still in flight at all.
func getStatus(ctx context.Context, d *daemon, path string) int {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+path, nil)
	if err != nil {
		return 0
	}
	// The operator's bearer, which a state read needs and the readiness route ignores.
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response, err := d.client.Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

// readyzBound is how long the test waits for /readyz to answer 200 once the latch is released, and
// how long one read of it may take. The route reads only the latch, so a correct daemon answers at
// once; a route that read the pool would wait on the test's lock until the test ends, and the bound
// fails it by name instead.
const readyzBound = 10 * time.Second

// readyz is one GET /readyz, its status and its body, under a context of its own that ends
// readyzBound after the read is sent. Each read takes a fresh one, so no earlier wait of the test
// spends it, and a read the route holds on the daemon's pool fails the test by its error.
func readyz(t *testing.T, d *daemon) (int, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, readyzBound, time.Second))
	defer cancel()
	return d.requestUnder(ctx, http.MethodGet, "/readyz", nil, false)
}
