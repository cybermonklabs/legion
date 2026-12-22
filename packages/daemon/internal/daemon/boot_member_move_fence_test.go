package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The boot lists a destination's newer link before the Dispatch consumer delivers it. The move
// must leave the member in its source until that link reaches the record, then join only the
// final tree. Dropping StageDispatchSummaries from reconcileListing makes the early move visible.
func TestABootListingProtectsAnOwedMoveFromItsStaleDestination(t *testing.T) {
	t.Parallel()
	const source, member = "CAPTURE-551", "CAPTURE-552"
	const oldTree, destination = "CAPTURE-553", "CAPTURE-554"
	rig := newIssueReconcileRig(t)
	w, ctx := rig.w, t.Context()
	w.handlers = append([]intake.Handler{blockers.NewMirror(w.records, w.dispatchProject)}, w.handlers...)
	seed := func(key, tree, parent, status string, at phase.Phase) record.Issue {
		t.Helper()
		return record.Issue{Key: key, Tree: tree, Parent: record.ParentOf(parent), Status: status, DispatchStatus: status,
			Phase: at, Generation: 1, Project: w.dispatchProject, Title: key, Rank: "A", LastDispatchSeq: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	}
	ended := seed(source, source, "", record.DoneStatus, phase.Done)
	ended.LingerUntil = new(time.Now().Add(time.Hour))
	putOutboxIssue(t, w.pool, w.records, ended)
	putOutboxIssue(t, w.pool, w.records, seed(member, source, source, "backlog", phase.Done))
	putOutboxIssue(t, w.pool, w.records, seed(oldTree, oldTree, "", "in_progress", phase.Implementing))
	putOutboxIssue(t, w.pool, w.records, seed(destination, oldTree, oldTree, "backlog", phase.Done))
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: oldTree, Index: 1, AdmittedAt: catchUpClock()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, w.dispatchProject, oldTree)
	})
	applyLink := func(key, parent string) {
		t.Helper()
		if _, err := intake.ApplyFact(ctx, w.pool, "dispatch", "parent-"+key, intake.DispatchIssue{
			Key: key, Parent: parent, ParentChanged: true, Type: "issue.updated", Seq: 2,
			PersonActor: "operator", Title: key, Rank: "A", Status: "backlog", ResolvedRepo: "acme/widgets",
		}, w.handlers...); err != nil {
			t.Fatalf("apply %s's link to %s: %v", key, parent, err)
		}
	}
	applyLink(member, destination)
	if got := readIssue(t, w.pool, member); got == nil || got.Tree != source || intake.ParentKey(got.Parent) != destination {
		t.Fatalf("premise: member %+v; want it in %s with a link to %s", got, source, destination)
	}
	ended.LingerUntil = new(time.Now().Add(-time.Minute))
	putOutboxIssue(t, w.pool, w.records, ended)
	summary := dispatch.IssueSummary{Key: destination, Parent: record.ParentOf(reconcileRunning),
		LastSeq: 2, Title: destination, Rank: "A", Status: "backlog", ResolvedRepo: "acme/widgets"}
	rig.client.listed = append(rig.client.listed, summary)
	rig.leaveUnread(t)
	if _, _, err := w.reconcileListing(ctx, rig.client.listed, nil, true, nil); err != nil {
		t.Fatalf("apply the boot listing: %v", err)
	}
	if !w.admission.HoldsIssue(destination) {
		t.Fatalf("premise: boot did not defer the newer summary for %s", destination)
	}
	if got := readIssue(t, w.pool, destination); got == nil || got.Tree != oldTree || got.LastDispatchSeq != 1 {
		t.Fatalf("premise: destination = %+v; want the sequence-1 record still in %s", got, oldTree)
	}
	if got := readIssue(t, w.pool, member); got == nil || got.Tree != source {
		t.Fatalf("member = %+v while the destination's link was held; want it still in %s", got, source)
	}

	applyLink(destination, reconcileRunning)
	if got := readIssue(t, w.pool, member); got == nil || got.Tree != reconcileRunning || got.Generation != 1 || got.DesignNewsPlacement != 1 {
		t.Fatalf("member after the destination took its link = %+v; want one move to %s at generation 1", got, reconcileRunning)
	}
}
