package admit

import (
	"context"
	"testing"
	"time"
)

func TestAnArchitectWithNoTurnPastTheOldBoundsGetsNoNoticeAndNoReplacement(t *testing.T) {
	t.Parallel()
	const root = "LEGION-880"
	pool := migratedPool(t)
	registerController(t, pool)
	quietRoot := architectWakeRoot(root)
	quietRoot.confirmed = false
	seedArchitectWakeRoot(t, pool, quietRoot)
	admission := quiet(t, 2)
	for i, after := range []time.Duration{11 * time.Minute, 91 * time.Minute, 6 * time.Hour, 30 * time.Hour} {
		at := fixedNow.Add(after)
		admission.now = func() time.Time { return at }
		tick(t, pool, admission, "quiet-architect-"+after.String())
		var notices, starts int
		if err := pool.QueryRow(context.Background(), `select
			count(*) filter (where kind in ('notice', 'controller_notice') and issue = $1),
			count(*) filter (where kind = 'supervise' and issue = $1 and payload->>'op' = 'start')
			from outbox`, root).Scan(&notices, &starts); err != nil {
			t.Fatalf("read the outbox of %s: %v", root, err)
		}
		if notices != 0 || starts != 0 {
			t.Fatalf("pass %d, %s after the architect of %s last took work: %d notices and %d starts queued for it, want none: the daemon reads no time without a turn as a stall, so it reminds no one and sends nothing again",
				i+1, after, root, notices, starts)
		}
	}
}
