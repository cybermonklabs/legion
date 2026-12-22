package record_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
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
			ChainIssue(root, root, "", phase.Admitted, "in_progress"),
			ChainIssue(merging, root, root, phase.Merging, "needs_review"),
			ChainIssue(doneParent, root, merging, phase.Done, "done"),
			ChainIssue(readyChild, root, doneParent, phase.Admitted, "todo"),
		} {
			seedAt(t, tx, issue, issue.Phase)
		}
		start := WorkStart{At: time.Unix(1, 0).UTC(), Generation: 1}
		must(t, records.RecordWorkStart(ctx, tx, root, 1, start))
		must(t, records.RecordWorkStart(ctx, tx, readyChild, 1, start))
		if _, err := treelifecycle.Open(ctx, tx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the tree of %s: %v", root, err)
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		issues, err := records.LiveIssues(ctx, tx, "LEGION")
		if err != nil {
			t.Fatalf("list the live issues: %v", err)
		}
		facts, err := ReadLineFacts(ctx, tx, records, "LEGION", issues)
		if err != nil {
			t.Fatalf("read the line's facts: %v", err)
		}
		line, _ := Waiting(issues, nil, facts)
		if at := slices.IndexFunc(line, func(entry LineEntry) bool { return entry.Issue.Key == readyChild }); at < 0 || line[at].WaitsForDesignReport() {
			t.Fatalf("%s was not offered a worker slot while %s awaited merge: %+v", readyChild, merging, line)
		}
		members, err := records.TreeIssues(ctx, tx, root)
		if err != nil {
			t.Fatalf("read the tree of %s: %v", root, err)
		}
		if open := OpenBeneath(RecordOf(members, merging), members); len(open) != 1 || open[0] != readyChild {
			t.Fatalf("the issues beneath %s still in the workflow = %v, want [%s]", merging, open, readyChild)
		}
	})
}
