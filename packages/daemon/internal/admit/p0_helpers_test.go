package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A P0 issue starts at once, outside the cap (C2 and C4 of dispatch://INFRA-5636, R10 of
// dispatch://INFRA-3199): an issue is P0 when its own Dispatch priority is P0, the cap counts only
// the holders that are not P0, and every other hold on a start stays. Each case below stands at a
// cap its holders that are not P0 fill, so a candidate that takes a slot took it outside the cap.
// Every priority a case reads is taken from p0Priorities, never a sample of it.

// p0Priorities is every priority an issue can carry, P0 first.
var p0Priorities = []record.Priority{record.P0, record.P1, record.P2, record.P3, record.NoPriority}

// p0Holder records key as a started root of its own tree at priority, holding one of the cap's
// slots, as seedSlotted does.
func p0Holder(t *testing.T, pool *pgxpool.Pool, key, rank string, priority record.Priority) {
	t.Helper()
	seedSlottedInPhase(t, pool, testProject, key, rank, phase.Admitted, func(issue *record.Issue) { issue.Priority = priority })
}

// p0Queued records key as a root handed to Legion that never ran, at priority, as seedWaiting
// does; shape says what else its record carries.
func p0Queued(t *testing.T, pool *pgxpool.Pool, key, rank string, priority record.Priority, shape func(*record.Issue)) {
	t.Helper()
	queued := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: key, Tree: key, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: rank, HandedOver: true, Priority: priority}
	if shape != nil {
		shape(&queued)
	}
	putIssue(t, pool, queued)
}

// p0Tree records root as the running root of its own tree at priority: its lifecycle open, its
// design gate approved when approved is true, and the root in accepting without a live binding.
// That root takes no slot, so every slot of a case is a holder the case names. A tree whose
// gate is not approved has its root at admitted, holding the row it took at its admission.
func p0Tree(t *testing.T, pool *pgxpool.Pool, root, rank string, priority record.Priority, approved bool) {
	t.Helper()
	gate := record.DesignGate{Issue: root, ArtifactID: "artifact-" + root, LatestVersion: 1}
	if !approved {
		seedSlottedInPhase(t, pool, testProject, root, rank, phase.Admitted, func(issue *record.Issue) { issue.Priority = priority })
		seedGate(t, pool, gate)
		return
	}
	gate.ApprovedVersion, gate.ApprovedMark = new(1), record.EventMark{Seq: 4, At: fixedNow.Add(-time.Hour)}
	putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: root, Tree: root, Phase: phase.Accepting, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review", Rank: rank,
		HandedOver: true, Priority: priority})
	seedLifecycle(t, pool, root)
	seedGate(t, pool, gate)
}

// p0Member records key under root in stands at priority, with the Dispatch status a member in that
// phase shows and no legion label: a child needs none, its tree's root carries it.
func p0Member(t *testing.T, pool *pgxpool.Pool, root, key, rank string, stands phase.Phase, status string, priority record.Priority) {
	t.Helper()
	parent := root
	putIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: key, Tree: root, Parent: &parent, Phase: stands, Generation: 1, Status: status, DispatchStatus: status, Rank: rank,
		LastDispatchSeq: 2, Priority: priority})
}

// priorityEvent is a Dispatch event of key that changes nothing of its record but its priority:
// the event a person's change of the priority in Dispatch makes.
func priorityEvent(key, status, rank string, seq int64, priority record.Priority) intake.DispatchIssue {
	return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq, Type: "issue.updated", Status: status, Title: key,
		Rank: rank, Priority: priority, HandedOver: handed}
}

// priorityName is the name a subtest of a priority takes: P0 to P3, or none.
func priorityName(priority record.Priority) string {
	if name := priority.String(); name != "" {
		return name
	}
	return "none"
}
