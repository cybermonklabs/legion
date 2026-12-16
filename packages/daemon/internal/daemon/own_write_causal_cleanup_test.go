package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A status route held at its own fact's preparation whose schedule ends before the schedule lets
// it through prepares nothing on that schedule's rig. A schedule's cleanup waits for such a route,
// and gives that wait up near the test binary's deadline; the next schedule then resets the store
// the route's preparation would read. This test forces that order: the next schedule's reset comes
// while the route is held, and the schedule's cleanup comes after it. Before, the cleanup let the
// route through to the daemon's preparation (prepareObserved), which found the issue no longer
// recorded and read its repository through the rig's workflow runtime, which holds none (the
// merged-new-work rig reads no repository, as each issue it prepares is recorded): a nil
// dereference that ended the whole test binary (scheduled run 49746745356). Each table the reset
// empties is still empty after that cleanup: the route wrote nothing for the next schedule to find.
func TestARouteHeldAtItsPreparationPreparesNothingOnceItsScheduleEnds(t *testing.T) {
	t.Parallel()
	d, client, rootSeq := causalDispatch(t)
	shared := newCausalStore(t)
	t.Run("schedule", func(t *testing.T) {
		shared.reset(t)
		r := newCausalRig(t, d, client, rootSeq, shared.pool)
		call := r.beginCausalRoute(t, claim.RoleArchitect, causalLanded)
		if call.own == nil || call.finished {
			t.Fatalf("the architect's rerun = %+v, want its route held at its own fact's preparation", call)
		}
		// The next schedule's reset, before this schedule's cleanup lets the route go.
		shared.reset(t)
	})
	for _, table := range shared.empty {
		var rows int64
		if err := shared.pool.QueryRow(t.Context(), `select count(*) from `+table).Scan(&rows); err != nil {
			t.Fatalf("count the rows of %s: %v", table, err)
		}
		if rows != 0 {
			t.Errorf("%s holds %d rows after the schedule's cleanup, want none: a route whose schedule ended wrote into the store the next schedule starts from", table, rows)
		}
	}
}
