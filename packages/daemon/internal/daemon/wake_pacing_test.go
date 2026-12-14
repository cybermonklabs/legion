package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The pace these tests hold the daemon to: eight wakes a minute in bursts of one, the rate these
// tests chose (config.Config.WorkerWakesPerMinute, WorkerWakeBurst), whose interval is what one
// wake costs.
const (
	testWakeRate     = 8
	testWakeBurst    = 1
	testWakeInterval = time.Minute / testWakeRate
)

// wakeOrigin is the one instant these tests reserve and run from, so every moment reads as an
// offset from it and no test needs a wall clock.
var wakeOrigin = time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)

// pacedWakes is the daemon's own wake limiter at the pace these tests chose.
func pacedWakes() *wakepace.Limiter {
	return wakepace.New(testWakeRate, testWakeBurst)
}

// wakePaceOf is the supervise pacing the daemon hands its machines from limiter at the pace these
// tests chose: a pacer over that one limiter on the machines' clock, and its Interval, as run and
// openSupervision build them.
func wakePaceOf(limiter *wakepace.Limiter, clock supervise.Clock) supervise.WakePace {
	pacer := supervise.NewPacer(limiter, clock)
	return supervise.WakePace{Pacer: pacer, Interval: limiter.Interval(), Rate: testWakeRate, Burst: testWakeBurst}
}

// parkedFor is a wake pacing on clock that lets the first paced launch out wait after the clock's
// now, wherever before that its place is joined, for a test that needs a launch held to a known
// moment: a pacer over a limiter of one wake a minute whose bucket one reservation a minute before
// that moment has spent. A place joined later than the first waits a further minute behind the one
// before it. The rate and the burst the wake lines name are that limiter's.
func parkedFor(clock supervise.Clock, wait time.Duration) supervise.WakePace {
	limiter := wakepace.New(1, 1)
	limiter.Reserve(clock.Now().Add(wait - time.Minute))
	pace := wakePaceOf(limiter, clock)
	pace.Rate, pace.Burst = 1, 1
	return pace
}

// lettingOutAtOnce is a wake pacing on clock that lets every paced launch out at its join: a pacer
// over a limiter that paces nothing. The pacing is on all the same, so each launch is paced, as
// the wake lines it writes say, and its let-out is told the daemon (supervise.Deps.WakeLetOut).
func lettingOutAtOnce(clock supervise.Clock) supervise.WakePace {
	pace := wakePaceOf(wakepace.New(0, 1), clock)
	pace.Interval, pace.Rate, pace.Burst = time.Minute, 1, 1
	return pace
}

// wakeEngine is the workflow engine as the daemon builds it, on the clock now.
func wakeEngine(records record.Store, now func() time.Time) *workflow.Engine {
	return workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Clock: now}, quietLogger())
}

// runningArchitect records a root of its own tree, in_progress at generation 1, with an architect
// claim already working: the state an outbox start row finds when a re-admission reaches a tree
// whose session lived on.
func runningArchitect(t *testing.T, pool *store.Pool, records record.Store, sup *supervisor, key string) {
	t.Helper()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: "Root " + key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
	if _, _, err := sup.Create(context.Background(), supervise.Claim{
		Token: mustClaimToken(t, key, claim.RoleArchitect), Project: "legion", Tree: key, Issue: key,
		Role: claim.RoleArchitect, State: supervise.StateWorking,
	}, ""); err != nil {
		t.Fatalf("create the running architect claim of %s: %v", key, err)
	}
}

// startRow is the start an outbox runs for key's root architect at its current generation.
func startRow(t *testing.T, key string, now time.Time) record.OutboxRow {
	t.Helper()
	return mustOutboxRow(t, key, record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleArchitect, Generation: 1}, now)
}

// stampCreated rewrites row id's created_at, which is the database's own clock at the start of
// the transaction that wrote the row. A test of what a wake's line says it waited moves that
// moment away from the test's own clock, because the two are different clocks read at different
// points of one transaction, and a line that read the wait from created_at would report the
// distance between them.
func stampCreated(t *testing.T, pool *store.Pool, id int64, at time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "update outbox set created_at = $2 where id = $1", id, at); err != nil {
		t.Fatalf("stamp row %d as written at %s: %v", id, at, err)
	}
}
