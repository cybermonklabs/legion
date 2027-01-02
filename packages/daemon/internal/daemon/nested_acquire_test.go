package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheStateRouteAnswersWhenThePoolHasOneConnection(t *testing.T) {
	t.Parallel()
	cfg := oneConnectionDaemonOfASuspendedWorker(t)
	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))

	ctx, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, 10*time.Second, time.Second))
	defer cancel()
	status, body := untilStateAnswers(t, func() (int, []byte) { return d.requestUnder(ctx, http.MethodGet, "/legion/v1/state", nil, true) })
	if status != http.StatusOK || len(body) == 0 {
		t.Fatalf("GET the state on a pool of one connection = %d with %d bytes, want 200 with a body", status, len(body))
	}
}

func oneConnectionDaemonOfASuspendedWorker(t *testing.T) config.Config {
	t.Helper()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	issue := cfg.Project + "-1"
	putPreviousRun(t, cfg, previousRun{
		issues: []record.Issue{runningRoot(issue, phase.Implementing)},
		slots:  []string{issue},
		claims: []supervise.Claim{previousClaim(t, cfg, issue, issue, claim.RoleImplementer, supervise.StateQueued)},
	})
	cfg.PostgresDSN = daemonDSN(t, pool, "legion-daemon-"+strings.ToLower(randomSuffix(t)))
	return cfg
}
