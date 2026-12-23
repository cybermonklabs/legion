package admit

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// An ordinary start that keeps failing stays on the outbox's backoff. A sweep reports that it
// cannot recover the claim, but must not add another start beside the one still retrying.
func TestTheUnreachableClaimArchitectWakeIsRaisedForAClaimItsOwnStartKeepsFailingToLaunch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	registerController(t, pool)
	admission := quiet(t, 1)
	reports := recordStallReports(t, pool, admission)
	const root = "LEGION-826"
	fixture := architectWakeRoot(root)
	fixture.state, fixture.task = supervise.StateFailed, false
	seedArchitectWakeRoot(t, pool, fixture)
	token := architectToken(t, root)

	// The start of the root's run, as the outbox holds it after its launches failed: queued, run
	// four times, and recorded on the claim as the last start that ran against it.
	var startRow int64
	inTx(t, pool, func(tx pgx.Tx) {
		row, err := record.NewOutboxRow(root, record.SuperviseRequest{Op: "start", Tree: root, Role: claim.RoleArchitect,
			Generation: architectWakeGeneration, Task: seededArchitectTask(root), Entry: seededEntry}, fixedNow)
		if err != nil {
			t.Fatalf("build the architect start of %s: %v", root, err)
		}
		if err := record.NewStore().Enqueue(ctx, tx, row); err != nil {
			t.Fatalf("queue the architect start of %s: %v", root, err)
		}
		if err := tx.QueryRow(ctx, `select max(id) from outbox where issue = $1 and kind = 'supervise'`, root).Scan(&startRow); err != nil {
			t.Fatalf("read the start row of %s: %v", root, err)
		}
		if _, err := tx.Exec(ctx, `update outbox set attempts = 4 where id = $1`, startRow); err != nil {
			t.Fatalf("record the failed runs of start row %d: %v", startRow, err)
		}
		if _, err := tx.Exec(ctx, `update claims set last_start_row = $1 where token = $2`, startRow, string(token)); err != nil {
			t.Fatalf("record start row %d as the last start that ran against %s: %v", startRow, token, err)
		}
	})

	want := []record.ArchitectStallArm{record.ArchitectClaimUnreachable}
	if arms := architectStallArmsOf(t, pool, admission, root); !slices.Equal(arms, want) {
		t.Errorf("the state's reading of %s names the arms %v, want %v: the claim is failed and the one start queued for it "+
			"is the start that already ran against it and failed", root, arms, want)
	}
	for _, pass := range []string{"launch-failing-1", "launch-failing-2"} {
		applySweep(t, pool, admission, pass)
	}
	reports.assert(root, want, "the ordinary start has already failed against this launch")
	if starts := architectStartsOf(t, pool, root); len(starts) != 1 || starts[0].RecheckFailedLaunch != nil {
		t.Fatalf("starts = %+v, want only the ordinary start that owns the retry", starts)
	}
}
