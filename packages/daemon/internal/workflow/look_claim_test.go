package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestALooksRetirementReachesTheClaimItsStartReached(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	seedMergingChild(t, rig.pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	second := walkSecondAgent(t, "LEGION-209", claim.RoleTester)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleTester, Claim: second,
		StepTask: "test", StepPlace: 2, Entry: 2, EntryTask: "Test the change."})
	takeMergeOf(t, rig, "LEGION-209", 43, "merge-43")
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		child, err := rig.engine.store.Issue(ctx, tx, "LEGION-209")
		if err != nil || child == nil {
			return fmt.Errorf("read LEGION-209: %v", err)
		}
		return rig.engine.openLook(ctx, tx, *child, record.Merge{Repo: "sjawhar/legion", Number: 43, SHA: "merge-43"})
	})

	var started []claim.Token
	for _, start := range superviseRowsOf(t, rig.pool, "LEGION-209", "start") {
		if start.CheckLook != 1 {
			continue
		}
		token, err := start.ClaimOf("legion", "LEGION-209")
		if err != nil {
			t.Fatalf("the claim of look 1's start: %v", err)
		}
		started = append(started, token)
	}
	if len(started) != 1 {
		t.Fatalf("look 1's starts reach %v, want one start: the case's premise", started)
	}

	if res := rig.apply("tester-failed", failedClaim("LEGION-209", claim.RoleTester)); res.Refusal != nil {
		t.Fatalf("failed claim refused: %+v", res.Refusal)
	}
	retires := superviseRowsOf(t, rig.pool, "LEGION-209", "retire_look")
	if len(retires) != 1 {
		t.Fatalf("the look's end queued %d retire_look rows, want one", len(retires))
	}
	retired, err := retires[0].ClaimOf("legion", "LEGION-209")
	if err != nil {
		t.Fatalf("the claim of the retire_look row: %v", err)
	}
	if retired != started[0] {
		t.Fatalf("look 1 started on %s and its retirement reaches %s: the retirement must end the look's task on the claim that runs it", started[0], retired)
	}
}
