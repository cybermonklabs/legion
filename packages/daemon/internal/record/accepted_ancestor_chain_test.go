package record_test

import (
	"context"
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
		root        = "LEGION-900"
		merging     = "LEGION-901"
		doneParent  = "LEGION-902"
		heldAtAdmit = "LEGION-903"
	)
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{
			chainIssue(root, root, "", phase.Admitted, "in_progress"),
			chainIssue(merging, root, root, phase.Merging, "needs_review"),
			chainIssue(doneParent, root, merging, phase.Done, "done"),
			chainIssue(heldAtAdmit, root, doneParent, phase.Admitted, "todo"),
		} {
			seedAt(t, tx, issue, issue.Phase)
		}
		approved := 1
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: root, ArtifactID: "spec", LatestVersion: 1, ApprovedVersion: &approved}))
		if _, err := treelifecycle.Open(ctx, tx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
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
		if _, carried := facts.Parents[doneParent]; !carried {
			t.Fatalf("the pass's facts hold no record of %s, the done parent on the chain: the line cannot walk past it", doneParent)
		}
		line, _ := Waiting(issues, nil, facts)
		if !inLine(line, heldAtAdmit) {
			t.Fatalf("%s has no place in the waiting line while %s awaits merge", heldAtAdmit, merging)
		}
		members, err := records.TreeIssues(ctx, tx, root)
		if err != nil {
			t.Fatalf("read the tree of %s: %v", root, err)
		}
		if open := OpenBeneath(recordOf(members, merging), members); len(open) != 1 || open[0] != heldAtAdmit {
			t.Fatalf("the issues beneath %s still in the workflow = %v, want [%s]", merging, open, heldAtAdmit)
		}
	})
}

// A lane whose lease lapsed may be slow rather than dead, and every move it has left is matched
// on the row it holds: it renews by the token alone, and finishes the row by the id and the
// token. So a start written in place of a lapsed row takes that row out from under it. Left in
// place, that lane could renew, deliver the earlier task it had already read, and then finish
// the row now carrying the later one — deleting the later task with nothing to re-place it.
func TestAStartOverALapsedOwedRowTakesItFromItsLane(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-910"
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(issue), phase.Implementing)
		must(t, records.Enqueue(ctx, tx, owedStartRow(t, issue, "Implement the change.")))
		if _, err := tx.Exec(ctx, `update outbox set lease_token = 'lane', lease_until = now() - interval '1 hour'
			where issue = $1 and kind = 'supervise'`, issue); err != nil {
			t.Fatalf("lapse the lease: %v", err)
		}
		var lapsed int64
		if err := tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue).Scan(&lapsed); err != nil {
			t.Fatalf("read the lapsed row: %v", err)
		}
		must(t, records.EnqueueStart(ctx, tx, owedStartRow(t, issue, "Implement the change again.")))
		var id int64
		var token string
		var until *time.Time
		if err := tx.QueryRow(ctx, `select id, lease_token, lease_until from outbox
			where issue = $1 and kind = 'supervise'`, issue).Scan(&id, &token, &until); err != nil {
			t.Fatalf("read the start the issue owes: %v", err)
		}
		if id == lapsed {
			t.Fatalf("the later task is on row %d, the very row the lapsed lane holds: that lane can renew its lease, deliver the earlier task and delete the later one", id)
		}
		if token != "" || until != nil {
			t.Fatalf("the start the issue owes carries lease %q until %v, want none: no lane holds a row nobody has claimed", token, until)
		}
	})
}
