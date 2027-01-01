package admit

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestARootTheParentStatusRuleReopenedTakesThePriorityOfItsListing: a listing shows a closed, lingering handed-over
// root at in_progress, which Dispatch's parent-status rule set at 4 (INFRA-3570 R41), with a priority newer than the
// record's. The re-admission records that listing's priority at the listing's revision, as the other re-admissions of
// a listing do. Nothing else records it before the pass grants the slot: the listing's own priority read passes an
// issue out of the workflow, such as this done root (daemon's recordPriorities), and the grant orders by it.
func TestARootTheParentStatusRuleReopenedTakesThePriorityOfItsListing(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	seedNoRankRoute(t, pool)
	lingers := fixedNow.Add(time.Hour)
	putIssue(t, pool, record.Issue{Key: key, Tree: key, Project: testProject, Title: key, Rank: "A", HandedOver: true, Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Done, Generation: 3, Status: record.DoneStatus,
		DispatchStatus: record.DoneStatus, LastDispatchSeq: 2, LingerUntil: &lingers, Priority: record.P2, PrioritySeq: 2})
	confirmNeverMerged(t, pool, key)
	p1 := 1
	listed := intake.ListedIssue(dispatch.IssueSummary{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: "in_progress", Rank: "A",
		HandedOver: handed, LastSeq: 5, Priority: &p1})
	listed.AncestorReopenSeq = 4
	reconcileListed(t, pool, newAdmissionWithGate(t, 3, config.DesignGateRootIssues, silent()), []intake.DispatchIssue{listed}, 5, 5, true)
	got := issue(t, pool, key)
	if got.Generation != 4 || got.Status != "in_progress" || got.ReadmittedSeq != 4 {
		t.Fatalf("premise: %s holds generation %d, status %s, re-admitted at %d; want the rule's reopen to re-admit it at generation 4, in_progress, at 4",
			key, got.Generation, got.Status, got.ReadmittedSeq)
	}
	if got.Priority != record.P1 || got.PrioritySeq != 5 {
		t.Errorf("the re-admitted %s holds priority %v of revision %d, want %v of the listing's revision 5", key, got.Priority, got.PrioritySeq, record.P1)
	}
}

func TestC16AnOldReopenProofCannotReadmitAClosedRootAgain(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	seedNoRankRoute(t, pool)
	lingers := fixedNow.Add(time.Hour)
	putIssue(t, pool, record.Issue{Key: key, Tree: key, Project: testProject, Title: key, Rank: "A", HandedOver: true, Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Done, Generation: 2, Status: record.DoneStatus,
		DispatchStatus: record.DoneStatus, LastDispatchSeq: 5, LingerUntil: &lingers, ReadmittedGeneration: 2, ReadmittedSeq: 4})
	confirmNeverMerged(t, pool, key)
	listed := intake.ListedIssue(dispatch.IssueSummary{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: "in_progress",
		Rank: "A", HandedOver: true, LastSeq: 6})
	listed.AncestorReopenSeq = 4
	reconcileListed(t, pool, newAdmissionWithGate(t, 3, config.DesignGateRootIssues, silent()), []intake.DispatchIssue{listed}, 6, 6, true)
	got := issue(t, pool, key)
	if got.Generation != 2 || got.ReadmittedSeq != 4 {
		t.Fatalf("the prior reopen proof changed the root's generation to %d (reopen sequence %d), want generation 2 at 4", got.Generation, got.ReadmittedSeq)
	}
}
