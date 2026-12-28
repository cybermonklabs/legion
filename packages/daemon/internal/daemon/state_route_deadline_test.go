package daemon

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

	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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

func (*heldState) Claim(context.Context, pgx.Tx, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

var stateTargets = []string{"/legion/v1/state", "/legion/v1/state?view=observed"}

const backendIdleInTransaction = "state = 'idle in transaction'"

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

func TestTheStateRouteEndsItsTransactionAtItsDeadline(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Second
	const clientPatience = 20 * time.Second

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

		testwait.Eventually(t, "the state route's transaction to end", func() bool {
			return daemonBackends(t, watcher, application, backendIdleInTransaction) == 0
		})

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
