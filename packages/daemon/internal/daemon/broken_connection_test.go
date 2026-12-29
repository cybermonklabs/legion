package daemon

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestATurnStartSurvivesABrokenDatabaseConnection(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	application := "legion-daemon-" + strings.ToLower(randomSuffix(t))
	cfg.PostgresDSN = daemonDSN(t, pool, application)

	rt := fake.NewRuntime()
	daemonBuilt := &built{}
	logs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, fakeRuntime(rt, daemonBuilt), slog.New(slog.NewJSONHandler(logs, nil)))

	spawn := architect()
	token := d.spawn(spawn)
	launch := lastLaunch(t, rt, token)
	admitIssue(t, cfg, spawn.Issue, claim.RoleArchitect, token)
	sh := dialShim(t, daemonBuilt.address, launch.BootToken)
	testwait.Eventually(t, "the hello to reach the machine", func() bool {
		return storedClaimState(t, pool, token) == supervise.StateShimConnected
	})
	registerReady(t, d, launch)
	testwait.Eventually(t, "the ready claim to reach its row", func() bool {
		return storedClaimState(t, pool, token) == supervise.StateReady
	})

	ctx := context.Background()
	holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the transaction that holds the claim's row: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, "select 1 from claims where token = $1 for update", string(token)); err != nil {
		t.Fatalf("hold the claim's row: %v", err)
	}

	sh.send(shimwire.AgentStart{})
	testwait.Eventually(t, "the turn start's claim write to wait on the claim's row", func() bool {
		return daemonBackends(t, pool, application, lockwaittest.Waiting) == 1
	})
	if ended := terminateDaemonBackends(t, pool, application); ended != 1 {
		t.Fatalf("ended %d backends of %s, want the daemon's one connection", ended, application)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the claim's row go: %v", err)
	}
	testwait.Eventually(t, "the turn start's claim write to fail on the broken connection", func() bool {
		return strings.Contains(logs.String(), loggedMessage(owedWriteFailedLine))
	})
	if got := storedClaimState(t, pool, token); got != supervise.StateReady {
		t.Fatalf("the row reads %s straight after the broken write, want the ready row it left", got)
	}

	sh.send(shimwire.AgentStart{})
	testwait.Eventually(t, "the claim to read working in the database", func() bool {
		return storedClaimState(t, pool, token) == supervise.StateWorking
	})
	testwait.Eventually(t, "the daemon to log the claim write it made for the broken connection", func() bool {
		return strings.Contains(logs.String(), loggedMessage(owedWriteMadeLine))
	})

	if count, _ := boots(t, cfg); count != 1 {
		t.Fatalf("the project records %d boots, want the one: the claim caught up with no restart", count)
	}
}

func daemonDSN(t *testing.T, pool *store.Pool, application string) string {
	t.Helper()
	dsn, err := url.Parse(pool.Config().ConnString())
	if err != nil {
		t.Fatal("the test database's DSN does not parse")
	}
	query := dsn.Query()
	query.Set("application_name", application)
	query.Set("pool_max_conns", "1")
	query.Set("pool_health_check_period", "1h")
	dsn.RawQuery = query.Encode()
	return dsn.String()
}

func terminateDaemonBackends(t *testing.T, pool *store.Pool, application string) int {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		"select pg_terminate_backend(pid) from pg_stat_activity where application_name = $1", application)
	if err != nil {
		t.Fatalf("end the backends of %s: %v", application, err)
	}
	ended, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil {
		t.Fatalf("read what ending the backends of %s answered: %v", application, err)
	}
	count := 0
	for _, terminated := range ended {
		if terminated {
			count++
		}
	}
	return count
}

func storedClaimState(t *testing.T, pool *store.Pool, token claim.Token) supervise.ClaimState {
	t.Helper()
	var state supervise.ClaimState
	if err := pool.QueryRow(context.Background(), "select state from claims where token = $1", string(token)).Scan(&state); err != nil {
		t.Fatalf("read the stored claim of %s: %v", token, err)
	}
	return state
}
