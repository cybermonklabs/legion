package daemon

// A whole daemon over a pool of one connection (INFRA-3169): the state route reads its whole state
// from inside a transaction it already holds, so it never asks the pool for a second connection
// while holding its only one. On the deployment where this was measured all 32
// connections sat `idle in transaction`, and a pool of one is that deployment in miniature: a
// path that acquires twice waits for a connection its own transaction holds, for ever.
//
// The test bounds the operation it drives with a deadline of its own, so a daemon that goes back
// to acquiring twice fails the test where it is measured instead of hanging the package's run
// until the binary's timeout kills it.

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
// reads its whole state in one repeatable-read transaction, so a read that went to the pool would
// wait on the connection the route's own transaction holds and the request would never be
// answered. The deadline on the request is what makes that a failure here rather than a hung
// package.
func TestTheStateRouteAnswersWhenThePoolHasOneConnection(t *testing.T) {
	t.Parallel()
	cfg := oneConnectionDaemonOfAReleasedPod(t)
	d := startDaemon(t, cfg, fakeRuntime(fake.NewRuntime(), &built{}))

	ctx, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, 10*time.Second, time.Second))
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, d.base+"/legion/v1/state", nil)
	if err != nil {
		t.Fatalf("build the state request: %v", err)
	}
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

// oneConnectionDaemonOfAReleasedPod is a configuration for a daemon with a database of its own
// whose pool holds one connection (daemonDSN), already carrying an issue at work whose implementer
// a release left released.
//
// The fixture is written over the test's own pool, before the one-connection DSN becomes the
// daemon's: a seeding that shared that single connection would say nothing about the route this
// file measures, and the daemon migrates the database on its boot either way.
func oneConnectionDaemonOfAReleasedPod(t *testing.T) config.Config {
	t.Helper()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	issue := cfg.Project + "-1"
	putPreviousRun(t, cfg, previousRun{
		issues: []record.Issue{runningRoot(issue, phase.Implementing)},
		slots:  []string{issue},
		claims: []supervise.Claim{releaseHeld(previousClaim(t, cfg, issue, issue, claim.RoleImplementer, supervise.StateSuspended))},
	})
	cfg.PostgresDSN = daemonDSN(t, pool, "legion-daemon-"+strings.ToLower(randomSuffix(t)))
	return cfg
}

// releaseHeld is c as the idle rule's release of its pod leaves it: suspended, recorded as the
// release's, which is what supervise.Claim.Released answers to.
func releaseHeld(c supervise.Claim) supervise.Claim {
	c.SuspendedBy = supervise.SuspendedByReleased
	return c
}
