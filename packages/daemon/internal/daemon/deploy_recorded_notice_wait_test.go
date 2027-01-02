package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A deploy notice whose architect will not hold its role again waits for the next architect while
// the tree runs: it is not dropped, and it starts no session.
func TestARecordedDeployNoticeWaitsForAnArchitect(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		name        string
		failedClaim bool
	}{
		{name: "missing claim"},
		{name: "failed claim", failedClaim: true},
	} {
		t.Run(state.name, func(t *testing.T) {
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			issue := noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			if state.failedClaim {
				architectClaim(t, sup, issue.Key, supervise.StateFailed)
			}
			now := time.Now().UTC()
			runner := &outbox{
				log: quietLogger(), pool: pool, records: records, supervisor: sup,
				dispatchProject: "LEGION", project: "legion", notices: &outboxPublisher{err: notify.ErrNoHolder},
				now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
			}
			notice := record.Notice{Kind: record.DeployRecordedNotice, Role: claim.RoleArchitect, Reason: "Dispatch recorded a deploy of widgets-api."}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, issue.Key, notice, now))

			err := runner.execute(ctx, row)
			if !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, errNoticeWaits) {
				t.Errorf("execute returned %v, want a wait for the architect", err)
			}
			runner.settle(ctx, row, err)

			var retained, startQueued bool
			err = pool.QueryRow(ctx, `select
				exists (select from outbox where id = $1 and kind = 'notice' and lease_token = '' and next_at > $2),
				exists (select from outbox where kind = 'supervise')`, row.ID, now).Scan(&retained, &startQueued)
			if err != nil {
				t.Fatalf("read the outbox after settlement: %v", err)
			}
			if !retained || startQueued {
				t.Errorf("after settlement the notice was queued for retry = %t, a supervise row was queued = %t, want true and false", retained, startQueued)
			}
		})
	}
}
