package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheArchitectSweepSendsNoEntryWhileAWakesStartIsQueued(t *testing.T) {
	t.Parallel()
	const root = "LEGION-840"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedArchitectSweepRoot(t, pool, architectSweepRoot(root))
	inTx(t, pool, func(tx pgx.Tx) {
		row, err := record.NewOutboxRow(root, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect,
			Generation: architectSweepGeneration, Task: "Your pod was released and has come back."}, fixedNow)
		if err != nil {
			t.Fatalf("build the start of %s's architect: %v", root, err)
		}
		if err := record.NewStore().Enqueue(context.Background(), tx, row); err != nil {
			t.Fatalf("queue the start of %s's architect: %v", root, err)
		}
	})

	applySweep(t, pool, admission, "architect-wake-queued")

	var sent []convergeStart
	for _, start := range architectSweepStarts(t, pool, root) {
		if start.entry == seededEntry {
			sent = append(sent, start)
		}
	}
	if len(sent) != 0 {
		t.Fatalf("the sweep wrote %+v for %s, want nothing: a start that brings the architect work is on its way, and the claim sends it first",
			sent, root)
	}
}
