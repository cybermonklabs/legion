package daemon

import (
	"context"
	"io"
	"log/slog"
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

const unfinishedResumesFailure = "read the unfinished resumes of"

const strandedReadFailure = "read the issue record to report the claims nothing will wake"

// The state route answers over real HTTP while the daemon's pool holds one connection. The route
// reads its whole state in one repeatable-read transaction, the released-claim rule's wakes among
// them, so a read of those wakes that went to the pool would wait on the connection the route's
// own transaction holds and the request would never be answered. The deadline on the request is
// what makes that a failure here rather than a hung package.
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

// The boot's report of the claims nothing will wake finishes, and reads everything it needed,
// while the daemon's pool holds one connection. The report runs its whole judgement in one
// transaction, so a read of the released pods' wakes that went to the pool would wait on that
// transaction's own connection until strandedReportTimeout cancelled it and the boot would log a
// failed read instead of a report. The hook the daemon offers a test (strandedReported) is what
// says the report has finished, and the deadline on waiting for it is the test's own.
func TestTheBootReportAnswersWhenThePoolHasOneConnection(t *testing.T) {
	t.Parallel()
	cfg := oneConnectionDaemonOfAReleasedPod(t)
	var logs syncBuffer
	o := fakeRuntime(fake.NewRuntime(), &built{})
	reported := strandedReportDone(&o)

	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))

	ctx, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, strandedReportTimeout+10*time.Second, time.Second))
	defer cancel()
	select {
	case <-reported:
	case <-ctx.Done():
		t.Fatalf("the boot's stranded report did not finish on a pool of one connection: %v", ctx.Err())
	}
	for _, failure := range []string{unfinishedResumesFailure, strandedReadFailure} {
		if strings.Contains(logs.String(), failure) {
			t.Fatalf("the boot logged %q: %s", failure, logs.String())
		}
	}
}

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

func releaseHeld(c supervise.Claim) supervise.Claim {
	c.SuspendedBy = supervise.SuspendedByReleased
	return c
}
