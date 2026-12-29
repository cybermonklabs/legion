package daemon

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
	"github.com/jackc/pgx/v5"
)

func TestReadyzIsFalseUntilTheDaemonServes(t *testing.T) {
	t.Parallel()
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

	committed, cancelCommitted := replyContext(t)
	defer cancelCommitted()
	if err := tx.Commit(committed); err != nil {
		t.Fatalf("commit the locking transaction: %v", err)
	}
	if answered := testwait.Receive(t, "the state request's answer once the lock was released", state); answered != http.StatusOK {
		t.Fatalf("GET the state once the lock was released = %d, want 200", answered)
	}
}

func getStatus(ctx context.Context, d *daemon, path string) int {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+path, nil)
	if err != nil {
		return 0
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response, err := d.client.Do(request)
	if err != nil {
		return 0
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
	return response.StatusCode
}

const readyzBound = 10 * time.Second

func readyz(t *testing.T, d *daemon) (int, []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, readyzBound, time.Second))
	defer cancel()
	return d.requestUnder(ctx, http.MethodGet, "/readyz", nil, false)
}
