package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTakeHoldOfAnOwedMergeForwardEndsOnEntryToTesting(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Merging, "retro", settledGreen("lint"))
	confirmsConflict(t, pool, requiresCurrent)
	wantTakeMergeOwed(t, pool, claim.RoleMerger)

	var ended []string
	e := endingEngineAt(2*time.Minute, &ended)
	applyInTx(t, pool, e, func(ctx context.Context, tx pgx.Tx) error {
		result, err := e.Apply(ctx, tx, intake.BackwardMove{Issue: entryIssue, Requester: claim.RoleMerger,
			To: phase.Testing, Reason: "the tests need another round"})
		if result.Refusal != nil {
			t.Fatalf("the move was refused: %+v", result.Refusal)
		}
		if len(ended) != 0 {
			t.Errorf("the hold end was reported before commit: %v", ended)
		}
		return err
	})
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("the backward move left the issue in %s, want testing", got)
	}
	// The merger's ask stays open on the pull request, but it is no longer owed in testing.
	if ask, open := record.OpenMergeForward(recordedPR(t, pool, entryIssue)); !open || ask.Withdrawn || ask.Asked() != claim.RoleMerger {
		t.Fatalf("the move did not leave the merger's ask open on the pull request: %+v", ask)
	}
	wantTakeMergeOwed(t, pool, "")
	wantMergeEnd(t, ended)
}
