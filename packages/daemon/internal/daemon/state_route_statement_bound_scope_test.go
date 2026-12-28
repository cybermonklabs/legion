package daemon

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

type settingState struct {
	bound   string
	backend int
}

func (s *settingState) State(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	return api.State{}, nil, s.read(ctx, tx)
}

func (s *settingState) Record(ctx context.Context, tx pgx.Tx, _ string, _ *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	return s.State(ctx, tx)
}

func (s *settingState) ObservedState(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	return api.State{}, nil, s.read(ctx, tx)
}

func (*settingState) Claim(context.Context, pgx.Tx, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

func (s *settingState) read(ctx context.Context, tx pgx.Tx) error {
	return tx.QueryRow(ctx, "select current_setting('statement_timeout'), pg_backend_pid()").Scan(&s.bound, &s.backend)
}

func TestTheStateRoutesStatementBoundEndsWithItsTransaction(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Second
	watcher := isolatedOutboxPool(t)
	application := "legion-daemon-" + strings.ToLower(randomSuffix(t))
	st, err := testpg.OpenStore(context.Background(), daemonDSN(t, watcher, application))
	if err != nil {
		t.Fatalf("open the daemon's store: %v", err)
	}
	t.Cleanup(st.Close)

	state := &settingState{}
	server := httptest.NewServer(api.NewServer("127.0.0.1", 0, api.Options{
		State: state, StateTransactions: st.Pool(), StateReadBound: bound, OperatorToken: testOperatorToken, Log: quietLogger(),
	}).Handler)
	t.Cleanup(server.Close)
	for _, target := range stateTargets {
		state.bound, state.backend = "", 0
		response, err := operatorGet(context.Background(), &http.Client{Timeout: 20 * time.Second}, server.URL+target)
		if err != nil {
			t.Fatalf("GET %s: %v", target, err)
		}
		body, _ := io.ReadAll(response.Body)
		response.Body.Close()
		if response.StatusCode != http.StatusOK {
			t.Fatalf("GET %s = %d %s, want 200", target, response.StatusCode, strings.TrimSpace(string(body)))
		}
		if state.bound != "2s" {
			t.Fatalf("the route's own transaction for %s runs under statement_timeout %q, want the route's bound, 2s", target, state.bound)
		}

		var after string
		var backend int
		if err := st.Pool().QueryRow(context.Background(), "select current_setting('statement_timeout'), pg_backend_pid()").Scan(&after, &backend); err != nil {
			t.Fatalf("read the statement bound after the route's read of %s: %v", target, err)
		}
		if backend != state.backend {
			t.Fatalf("the read after the route's read of %s ran on backend %d, the route on %d: the test needs the same connection", target, backend, state.backend)
		}
		if after != "0" {
			t.Fatalf("the connection the route gave back after %s runs under statement_timeout %q, want the server's default 0: the route's bound outlived its transaction", target, after)
		}
	}
}
