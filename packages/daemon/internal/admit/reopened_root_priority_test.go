package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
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
	runPass(t, pool, newAdmissionWithGate(t, 3, config.DesignGateRootIssues, silent()), func(ctx context.Context, tx pgx.Tx, admission *Admission) error {
		_, err := admission.Recover(ctx, tx, []intake.DispatchIssue{{Key: key, ResolvedRepo: "acme/widgets", Seq: 5, Listed: true, Status: "in_progress",
			Title: key, Rank: "A", HandedOver: true, Priority: record.P1, AncestorReopenSeq: 4}}, intake.NoBarrier(), intake.DispatchConsumerPosition{Idle: true})
		return err
	})
	got := issue(t, pool, key)
	if got.Generation != 4 || got.Status != "in_progress" || got.ReadmittedSeq != 4 {
		t.Fatalf("premise: %s holds generation %d, status %s, re-admitted at %d; want the rule's reopen to re-admit it at generation 4, in_progress, at 4",
			key, got.Generation, got.Status, got.ReadmittedSeq)
	}
	if got.Priority != record.P1 || got.PrioritySeq != 5 {
		t.Errorf("the re-admitted %s holds priority %v of revision %d, want %v of the listing's revision 5", key, got.Priority, got.PrioritySeq, record.P1)
	}
}
