package record

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

type aboveRead struct {
	Store
	above []Issue
}

func (s aboveRead) AncestorsOf(context.Context, pgx.Tx, string, []string) ([]Issue, error) {
	return s.above, nil
}

func TestAPassOverThousandsOfRecordsAboveItPlacesEveryIssue(t *testing.T) {
	t.Parallel()
	const (
		started      = "LEGION-960"
		held         = "LEGION-961"
		filedUnder   = "LEGION-962"
		startedChild = "LEGION-963"
		heldChild    = "LEGION-964"
		acceptedRoot = "LEGION-965"
		merging      = "LEGION-966"
		doneParent   = "LEGION-967"
		readyChild   = "LEGION-968"
		aboveRecords = 4000
	)
	ctx := context.Background()
	st := migratedStore(t)
	heldRoot := linePartIssue(held, held, "in_progress", phase.AwaitingChildren, held)
	tree := []Issue{
		chainIssue(acceptedRoot, acceptedRoot, "", phase.Admitted, "in_progress"),
		chainIssue(merging, acceptedRoot, acceptedRoot, phase.Merging, "needs_review"),
		chainIssue(doneParent, acceptedRoot, merging, phase.Done, DoneStatus),
		chainIssue(readyChild, acceptedRoot, doneParent, phase.Admitted, "todo"),
	}
	issues := []Issue{chainIssue(started, started, filedUnder, phase.Implementing, "in_progress"), heldRoot, tree[0], tree[1], tree[3]}
	above := []Issue{chainIssue(filedUnder, filedUnder, "", phase.Done, DoneStatus), tree[2]}
	for i := len(above); i < aboveRecords; i++ {
		key := fmt.Sprintf("LEGION-%d", 10000+i)
		above = append(above, chainIssue(key, key, "", phase.Done, DoneStatus))
	}
	records := aboveRead{Store: NewStore(), above: above}

	inTx(t, st, func(tx pgx.Tx) {
		for _, reading := range []DispatchReading{
			{Key: startedChild, Project: "LEGION", Seq: 1, Status: Carry("backlog"), Parent: Carry(started), Eligible: Carry(false)},
			{Key: heldChild, Project: "LEGION", Seq: 1, Status: Carry("backlog"), Parent: Carry(held), Eligible: Carry(true)},
		} {
			must(t, records.PutDispatchIssue(ctx, tx, reading))
		}
		for _, issue := range tree {
			seedAt(t, tx, issue, issue.Phase)
		}
		approved := 1
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: acceptedRoot, ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: &approved}))
		if _, err := treelifecycle.Open(testpg.Held(t, ctx), tx, "legion", acceptedRoot, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the tree of %s: %v", acceptedRoot, err)
		}
		facts, err := ReadLineFacts(ctx, tx, records, "LEGION", issues, nil)
		must(t, err)
		facts.ChildWaits = ChildWaitsOf(facts)
		line, dropped := Waiting(issues, nil, facts)
		heldRows := HeldList(issues, nil, line, dropped, facts)
		if len(facts.Parents) != aboveRecords || len(facts.StartedParentWaits[started].Open) != 1 ||
			len(facts.StartedParentWaits[held].Open) != 1 || len(line)+len(heldRows) != len(issues) {
			t.Fatalf("the pass holds %d records above it, the open children %+v of %s and %+v of %s, and its line and held list place %d of its %d issues; want %d, %s open and %s open, and every issue placed",
				len(facts.Parents), facts.StartedParentWaits[started].Open, started, facts.StartedParentWaits[held].Open, held,
				len(line)+len(heldRows), len(issues), aboveRecords, startedChild, heldChild)
		}
		if !inLine(line, readyChild) || slices.ContainsFunc(heldRows, func(row HeldIssue) bool { return row.Issue == readyChild }) {
			t.Fatalf("%s is not offered a slot under the merging ancestor: line %+v, held rows %+v", readyChild, line, heldRows)
		}
	})
}
