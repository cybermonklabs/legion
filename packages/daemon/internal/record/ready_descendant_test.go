package record_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAReadyDescendantStartsThroughADoneParentWhileItsAncestorMerges(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const (
		root       = "LEGION-900"
		merging    = "LEGION-901"
		doneParent = "LEGION-902"
		readyChild = "LEGION-903"
	)
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{
			chainIssue(root, root, "", phase.Admitted, "in_progress"),
			chainIssue(merging, root, root, phase.Merging, "needs_review"),
			chainIssue(doneParent, root, merging, phase.Done, "done"),
			chainIssue(readyChild, root, doneParent, phase.Admitted, "todo"),
		} {
			seedAt(t, tx, issue, issue.Phase)
		}
		approved := 1
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root, ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: &approved}))
		if _, err := treelifecycle.Open(testpg.Held(t, ctx), tx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the tree of %s: %v", root, err)
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		issues, err := records.LiveIssues(ctx, tx, "LEGION")
		if err != nil {
			t.Fatalf("list the live issues: %v", err)
		}
		facts, err := ReadLineFactsUnder(ctx, tx, records, "LEGION", issues, nil, SlotRule{}, ghrepo.Renames{})
		if err != nil {
			t.Fatalf("read the line's facts: %v", err)
		}
		line, _ := Waiting(issues, nil, facts)
		if !inLine(line, readyChild) {
			t.Fatalf("%s has no place in the waiting line while %s awaits merge", readyChild, merging)
		}
		members, err := records.TreeIssues(ctx, tx, root)
		if err != nil {
			t.Fatalf("read the tree of %s: %v", root, err)
		}
		if open := OpenBeneath(recordOf(members, merging), members); len(open) != 1 || open[0] != readyChild {
			t.Fatalf("the issues beneath %s still in the workflow = %v, want [%s]", merging, open, readyChild)
		}
	})
}
