package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// staleRefreshHoldsMigration is the version of the migration that adds stale_refresh_holds. Its
// triggers call the write fence's function (legion_tree_fence), so a store that withholds the
// fence (treeFenceMigration) withholds it too, and Store.Migrate applies it after the fence.
const staleRefreshHoldsMigration = 20261223114501

// The migration's way back drops each hold's start and its told mark, but not the once-only marks
// of the tellings (processed_events), which nothing deletes. A launch told before the way back, held
// again after the roll forward, starts a hold of its own and is told again past its limit: the
// marks carry the hold's start, so the recreated hold's marks are new.
func TestAHoldToldBeforeTheMigrationsWayBackIsToldAgainAfterTheRollForward(t *testing.T) {
	t.Parallel()
	r := newHeldRig(t)
	worker := tellerClaim(t, tellerRoot, claim.RoleImplementer)
	r.seedRoot(tellerIssue(tellerRoot, "", phase.Implementing, "in_progress"), worker)
	held := supervise.RefreshHeld{Hold: supervise.HoldBackground, Generation: 1}
	r.tell(worker, held)
	r.clock.advance(tellerLimit + time.Second)
	r.tell(worker, held)
	r.soleTelling("before the way back")

	back, err := migrations.WayBack(staleRefreshHoldsMigration)
	if err != nil {
		t.Fatalf("read the migration's way back: %v", err)
	}
	if _, err := r.pool.Exec(r.ctx, back); err != nil {
		t.Fatalf("run the migration's way back: %v", err)
	}
	if n, err := r.st.Migrate(r.ctx); err != nil || n != 1 {
		t.Fatalf("roll forward applied %d migrations, %v; want this migration alone", n, err)
	}
	r.wantNoTelling("after the way back and the roll forward")

	r.s = r.daemon()
	restarted := r.clock.Now()
	r.tell(worker, held)
	r.clock.advance(tellerLimit + time.Second)
	r.tell(worker, held)
	r.soleTelling("past the limit of the hold that began again after the roll forward")
	r.wantHold(worker.Token, 1, restarted, r.clock.Now())
}
