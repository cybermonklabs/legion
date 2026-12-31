package daemon

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const manyAttempts = 7

type midwayPublisher struct {
	*holderPublisher
	once   sync.Once
	midway func()
}

func (p *midwayPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	taken, err := p.holderPublisher.Publish(ctx, topic, message, payload, key)
	p.once.Do(p.midway)
	return taken, err
}

func TestANoticeInAnAttemptWhileItsArchitectBecomesReadyIsTriedAgainAtOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	noticeTree(t, pool, record.NewStore(), false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architect := architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	clock := microClock()
	publisher := &midwayPublisher{holderPublisher: &holderPublisher{}}
	publisher.setAbsent(architectTopic(t, "LEGION-1"))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runner.records = wakingRecords(runner)
	publisher.midway = func() {
		publisher.setAbsent()
		if err := runner.releaseWaiting(context.Background(), architect); err != nil {
			t.Errorf("release the architect's notices: %v", err)
		}
	}
	runLanes(t, runner, clock)

	row := mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, clock.Now())
	row.Attempts = manyAttempts
	commitRows(t, pool, runner.records, "in-flight-notice", row)
	late := func() bool {
		live, _ := clock.armed(fault.Backoff(manyAttempts))
		return live == 1
	}
	testwait.Eventually(t, "the notice arrived or waits", func() bool { return outboxRows(t, pool) == 0 || late() })
	if late() {
		t.Fatalf("the notice looks again after %s, its own count of attempts, want at once: its architect became ready during the attempt", fault.Backoff(manyAttempts))
	}
	if attempts, delivered := publisher.snapshot(); attempts != 2 || len(delivered) != 1 {
		t.Fatalf("the notice was published %d times and delivered %+v, want the refused publish and the one its architect took", attempts, delivered)
	}
}

func TestTheReleaseAfterAnAttemptLeavesACopyInItsWait(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	noticeTree(t, pool, record.NewStore(), false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architect := architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	clock := microClock()
	publisher := &midwayPublisher{holderPublisher: &holderPublisher{}}
	publisher.setAbsent(architectTopic(t, "LEGION-1"))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runner.records = wakingRecords(runner)
	lastCopy := mustOutboxRow(t, "LEGION-3", record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning,
		Resends: len(noticeReholdDelays), ResendOf: 1}, clock.Now().Add(noticeReholdDelays[len(noticeReholdDelays)-1]))
	publisher.midway = func() {
		publisher.setAbsent()
		if err := runner.releaseWaiting(context.Background(), architect); err != nil {
			t.Errorf("release the architect's notices: %v", err)
		}
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return runner.records.Enqueue(ctx, tx, lastCopy)
		}); err != nil {
			t.Errorf("queue the copy: %v", err)
		}
	}
	runLanes(t, runner, clock)

	row := mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, clock.Now())
	row.Attempts = manyAttempts
	commitRows(t, pool, runner.records, "in-flight-notice", row)
	testwait.Eventually(t, "the notice arrived in its second attempt", func() bool { return outboxRowsOf(t, pool, "LEGION-2") == 0 })
	left := outboxIDs(t, pool)
	if len(left) != 1 {
		t.Fatalf("rows %v are left, want the last copy still waiting: it was queued after its architect became ready", left)
	}
	if due := rowStateOf(t, pool, left[0]).nextAt; !due.Equal(lastCopy.NextAt) {
		t.Fatalf("the last copy is due at %s, want %s: the release after another notice's attempt spent its wait", due, lastCopy.NextAt)
	}
}

func TestANoticeBehindOneThatIsBeingSentLooksAgainWithinASecond(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	noticeTree(t, pool, record.NewStore(), false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	clock := microClock()
	gate := newGate()
	publisher := &holderPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", notices: &gatedPublisher{holderPublisher: publisher, gate: gate}, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runner.records = wakingRecords(runner)
	runLanes(t, runner, clock, gate.open)

	commitRows(t, pool, runner.records, "first-notice", mustOutboxRow(t, "LEGION-2",
		record.Notice{Kind: "phase-finished", Role: claim.RolePlanner, Phase: phase.Planning}, clock.Now()))
	testwait.Eventually(t, "the first notice is being sent", func() bool { return gate.entries() == 1 })
	second := mustOutboxRow(t, "LEGION-3", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, clock.Now())
	second.Attempts = manyAttempts
	commitRows(t, pool, runner.records, "second-notice", second)
	testwait.Eventually(t, "the second notice waits behind the first", func() bool {
		soon, _ := clock.armed(noticeBehindRecheck)
		late, _ := clock.armed(fault.Backoff(manyAttempts))
		return soon+late == 1
	})
	if soon, _ := clock.armed(noticeBehindRecheck); soon != 1 {
		t.Fatalf("the second notice looks again after %s, its own count of attempts, want %s", fault.Backoff(manyAttempts), noticeBehindRecheck)
	}

	gate.open()
	testwait.Eventually(t, "the first notice arrived", func() bool { return outboxRowsOf(t, pool, "LEGION-2") == 0 })
	clock.advance(noticeBehindRecheck)
	if fired := clock.fire(noticeBehindRecheck); fired != 1 {
		t.Fatalf("recheck timers fired = %d, want the second notice's lane", fired)
	}
	testwait.Eventually(t, "the second notice arrived", func() bool { return outboxRows(t, pool) == 0 })
	_, delivered := publisher.snapshot()
	if got := deliveredKinds(t, delivered); fmt.Sprint(got) != "[phase-finished to LEGION-1 pull-request-missing to LEGION-1]" {
		t.Fatalf("delivered %v, want both notices once and in the order written", got)
	}
}
