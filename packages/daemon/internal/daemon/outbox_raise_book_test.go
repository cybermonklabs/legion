package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/raises"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// An outbox built by hand with a pool and no book runs the raises of its pool's database, as one
// newOutbox builds does: what the carrier holds is its database's, whoever built the outbox. The
// controls: the raise's words are in the book of the pool's database once its transaction
// commits, and the outbox's architect claim, which the notice reaches once it runs.
func TestAnOutboxBuiltWithAPoolAndNoBookRunsTheRaisesOfItsDatabase(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, issue.Key, supervise.StateWorking)
	listener := &holderPublisher{}
	listener.holdBy(func() string { return "ses_arch" })
	clock := time.Now().UTC().Truncate(time.Millisecond)
	now := func() time.Time { return clock }
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: listener,
		supervisor: sup, project: "legion", now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
	row := mustOutboxRow(t, issue.Key, record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Reason: "Testing passed."}, clock)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("raise the notice: %v", err)
	}
	if held := raises.BookOf(pool).Entries(nil); len(held) != 1 || held[0].Kind != string(record.OutboxKindNotice) {
		t.Fatalf("control: the book of the pool's database holds %+v after the commit, want the raised notice", held)
	}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	attempts, delivered := listener.snapshot()
	if attempts != 1 || len(delivered) != 1 || delivered[0].topic != architectTopic(t, issue.Key) {
		t.Fatalf("the outbox built with a pool and no book made %d publishes and delivered %+v; want the raised notice delivered once to %s",
			attempts, delivered, architectTopic(t, issue.Key))
	}
	if notice, ok := delivered[0].payload.(record.Notice); !ok || notice.Kind != "phase-finished" {
		t.Fatalf("delivered %+v; want the phase-finished notice the transaction raised", delivered[0].payload)
	}
}
