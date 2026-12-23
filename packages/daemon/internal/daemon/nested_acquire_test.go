package daemon

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The state route answers over real HTTP while the daemon's pool holds one connection. The route
// reads its whole state in one repeatable-read transaction, the released-claim rule's wakes among
// them, so a read of those wakes that went to the pool would wait on the connection the route's
// own transaction holds and the request would never be answered. The deadline on the request is
// what makes that a failure here rather than a hung package.
func TestTheStateRouteAnswersWhenThePoolHasOneConnection(t *testing.T) {
	t.Parallel()
	cfg := oneConnectionDaemonOfASuspendedWorker(t)
	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))

	ctx, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, 10*time.Second, time.Second))
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+"/legion/v1/state", nil)
	if err != nil {
		t.Fatalf("build the state request: %v", err)
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response, err := d.client.Do(request)
	if err != nil {
		t.Fatalf("GET the state on a pool of one connection: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the state's body: %v", err)
	}
	if response.StatusCode != http.StatusOK || len(body) == 0 {
		t.Fatalf("GET the state = %d with %d bytes, want 200 with a body", response.StatusCode, len(body))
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
