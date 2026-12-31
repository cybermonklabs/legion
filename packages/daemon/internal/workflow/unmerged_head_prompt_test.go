package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// TestTheNextChangesStartInstructionsNameNoUnprovableUnmergedHead states the rule the removal of the
// daemon's GitHub reads (INFRA-3570 DEL-4 part 3) owes the rows that removal strands. A live
// unmerged_head reason can no longer be proved: record.ProveCarriedUnmergedHeads has no caller once
// outbox_close_read.go is deleted. The owning architect withdraws it only once Dispatch or the
// daemon records a pull request of its commit and each one closed without a merge
// (workflow/defects.go, unmergedHeadWithdrawal); otherwise the withdrawal refuses
// DEFECT_HEAD_NOT_MERGED and tells the architect to merge the commit. So its text must not reach
// the next change's start instructions, where it would tell the work to merge a commit that is
// already merged. An ordinary reported defect must still reach them: that is the control.
func TestTheNextChangesStartInstructionsNameNoUnprovableUnmergedHead(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const key = "LEGION-802"
	const generation = 4
	seedIssue(t, pool, record.Issue{
		Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key,
		Project: "LEGION", Title: "a change that carries a reason nothing can end", Phase: phase.Admitted,
		Generation: generation, NextChange: generation, Status: "in_progress", Rank: "U",
	})
	seedTreeLifecycle(t, pool, key)
	engine := testEngine(config.DesignGateOff, nil)
	reported := time.Date(2026, 12, 25, 17, 20, 8, 0, time.UTC)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := engine.store.PutDefect(t.Context(), tx, record.Defect{
			Issue: key, Generation: generation, Kind: record.DefectKindUnmergedHead, CarriedBy: generation,
			Head:         "8f0ecfb8a1ee42b3e6378561532842befd2946a3",
			UnmergedTask: "default",
			Text: "task default passed at 8f0ecfb8a1ee42b3e6378561532842befd2946a3, which no merged head holds: " +
				"this change carries that head as its input, so its work is not lost.",
			ReportedAt: reported,
		}); err != nil {
			return err
		}
		_, err := engine.store.PutDefect(t.Context(), tx, record.Defect{
			Issue: key, Generation: generation, Kind: record.DefectKindDefect, CarriedBy: generation,
			Role: "reviewer", Head: "d093ac43495aed0f012614d6bc6462a6df7a01fc",
			Text: "the control reader drops the second page", ReportedAt: reported,
		})
		return err
	})

	issue := storedIssue(t, pool, key)
	if !record.OnNextChange(issue) {
		t.Fatalf("%s is not on its next change (NextChange %d, generation %d): the case is not reached",
			key, issue.NextChange, issue.Generation)
	}
	var carried []record.Defect
	tx, err := testpg.ForProject(pool).BeginTx(pg.InClass(t.Context(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the read of %s's carried reasons: %v", key, err)
	}
	defer tx.Rollback(t.Context())
	if carried, err = engine.carriedByChange(t.Context(), tx, TriggerGateOpened, issue); err != nil {
		t.Fatalf("read the reasons the next change of %s carries: %v", key, err)
	}

	instructions := withChangeReasons("", carried)
	if !strings.Contains(instructions, "the control reader drops the second page") {
		t.Fatalf("the start instructions of %s's next change are %q, want the ordinary reported defect named: "+
			"the control shows the instrument can see a carried reason", key, instructions)
	}
	open, err := engine.store.OpenDefects(t.Context(), tx, key)
	if err != nil {
		t.Fatalf("read the open defects of %s: %v", key, err)
	}
	kept := slices.ContainsFunc(open, func(defect record.Defect) bool {
		return defect.Kind == record.DefectKindUnmergedHead &&
			defect.Head == "8f0ecfb8a1ee42b3e6378561532842befd2946a3" && defect.Open()
	})
	if !kept || len(open) != 2 {
		t.Fatalf("the open defects of %s are %+v, want both rows kept with the unmerged_head row open: "+
			"the record keeps and reports the reason; only the start instructions stop naming it", key, open)
	}
	if strings.Contains(instructions, string(record.DefectKindUnmergedHead)) ||
		strings.Contains(instructions, "8f0ecfb8a1ee42b3e6378561532842befd2946a3") {
		t.Fatalf("the start instructions of %s's next change are %q, want no unmerged_head reason in them: "+
			"nothing left in the daemon can prove that reason, so its text instructs the next "+
			"change's work to merge a commit that is already merged", key, instructions)
	}
}
