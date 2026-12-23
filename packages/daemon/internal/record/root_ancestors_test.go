package record_test

import (
	"context"
	"testing"

	. "github.com/sjawhar/legion/daemon/internal/record"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestARootReadsNoAncestorInTheTreeItsDispatchParentBelongsTo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const (
		root       = "LEGION-910"
		otherRoot  = "LEGION-920"
		doneMember = "LEGION-921"
	)
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{
			chainIssue(root, root, doneMember, phase.Admitted, "in_progress"),
			chainIssue(otherRoot, otherRoot, "", phase.Merging, "needs_review"),
			chainIssue(doneMember, otherRoot, otherRoot, phase.Done, "done"),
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
		facts, err := ReadLineFacts(ctx, tx, records, "LEGION", issues, nil)
		if err != nil {
			t.Fatalf("read the line's facts: %v", err)
		}
		if _, carried := facts.Parents[doneMember]; !carried {
			t.Fatalf("the pass's facts hold no record of %s, the done parent of %s in the other tree: this test proves nothing", doneMember, root)
		}
		chain := chainOf(byKey(issues), facts.Parents)
		if above := Ancestors(recordOf(issues, root), chain); len(above) != 0 {
			t.Fatalf("the chain above %s = %v, want nothing: its Dispatch parent %s belongs to the tree of %s", root, keysOf(above), doneMember, otherRoot)
		}
		line, _ := Waiting(issues, nil, facts)
		if !inLine(line, root) {
			t.Fatalf("%s is out of the waiting line despite its open design gate and independent tree", root)
		}
	})
}
