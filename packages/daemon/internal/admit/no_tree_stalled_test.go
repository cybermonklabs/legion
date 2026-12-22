package admit

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestNoTreeStalledNoticeIsQueued(t *testing.T) {
	t.Parallel()
	const root = "LEGION-401"
	pool := migratedPool(t)
	admission := quiet(t, 4)
	registerController(t, pool)
	seedQuietRoot(t, pool, root, "A", phase.Implementing)
	claims := claimStore(t, pool)
	seedClaim(t, claims, root, root, claim.RoleArchitect, supervise.StateIdle)
	seedClaim(t, claims, root, root, claim.RoleImplementer, supervise.StateIdle)
	settled := settleMovements(t, pool, root)
	admission.now = func() time.Time { return settled.Add(3 * time.Minute) }

	tick(t, pool, admission, "quiet-root")
	var retired, tickRows int
	err := pool.QueryRow(t.Context(), `select count(*) filter (where payload->>'kind' = 'tree-stalled'),
		count(*) filter (where payload->>'kind' = 'tick') from outbox where kind = 'controller_notice'`).Scan(&retired, &tickRows)
	if err != nil {
		t.Fatal(err)
	}
	if retired != 0 || tickRows != 1 {
		t.Fatalf("controller notices from the pass: %d quiet-tree notices and %d ticks, want only one tick", retired, tickRows)
	}
}
