package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// No priority level starts a run outside the admission ceiling (dispatch://INFRA-8575): a new
// run of any priority starts only while the holders, counted alike whatever their priority, are
// fewer than the cap. The helpers below seed the holders and the candidates of the cases of each
// priority, and every priority a case reads is taken from p0Priorities, never a sample of it.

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
// design gate approved when approved is true, and the root in accepting. That root keeps a slot
// once a pass grants it one, and a case that must count no slot of its own reads only the holders
// it names. A tree whose gate is not approved has its root at admitted, holding the row it took at
// its admission.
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

// TestNoLevelStartsARunOutsideTheCeiling: at a cap of two that two holders fill, a root of each
// priority handed to Legion waits in the line, and a pass starts none of them. The holders are two
// below P0 in one case and two at P0 in the other, so neither the candidate's level nor the
// holders' moves the count: a P0 holder fills a slot of the cap as any other holder does, and a P0
// candidate waits for a free slot as any other candidate does. The control is the same pass with
// one slot free, which starts the candidate whatever its priority: the case would read the same if
// the pass started nothing at all, and it does not.
func TestNoLevelStartsARunOutsideTheCeiling(t *testing.T) {
	t.Parallel()
	for _, holders := range []struct {
		name   string
		levels [2]record.Priority
	}{
		{name: "holders below P0", levels: [2]record.Priority{record.P1, record.NoPriority}},
		{name: "P0 holders", levels: [2]record.Priority{record.P0, record.P0}},
	} {
		for _, priority := range p0Priorities {
			t.Run(holders.name+"/"+priorityName(priority), func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				admission := quiet(t, 2)
				p0Holder(t, pool, "LEGION-1", "A", holders.levels[0])
				p0Holder(t, pool, "LEGION-2", "B", holders.levels[1])
				p0Queued(t, pool, "LEGION-9", "C", priority, nil)

				tick(t, pool, admission, "tick")

				assertRowHolders(t, pool, "LEGION-1", "LEGION-2")
				if slotFreeNow(t, pool, admission) {
					t.Fatalf("the cap of 2 reads a slot free with two holders at %s and %s: the ceiling counts every holder alike",
						priorityName(holders.levels[0]), priorityName(holders.levels[1]))
				}
			})
		}
	}
	t.Run("one slot free starts the candidate of any priority", func(t *testing.T) {
		t.Parallel()
		for _, priority := range p0Priorities {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			p0Holder(t, pool, "LEGION-1", "A", record.P0)
			p0Queued(t, pool, "LEGION-9", "C", priority, nil)

			tick(t, pool, admission, "tick")

			assertRowHolders(t, pool, "LEGION-1", "LEGION-9")
		}
	})
	t.Run("a carried slotless phase still requires first admission", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		admission := quiet(t, 1)
		p0Holder(t, pool, "LEGION-1", "A", record.P2)
		p0Queued(t, pool, "LEGION-9", "B", record.P0, func(issue *record.Issue) {
			issue.Phase, issue.HandedOverFrom = phase.Held, "LEGION-OLD"
			issue.Hold = &record.Hold{From: phase.Retro, Reason: record.HoldForChildren}
		})
		tick(t, pool, admission, "carried-at-full-ceiling")
		if record.Continues(issue(t, pool, "LEGION-9")) || holdsSlot(t, pool, "LEGION-9") {
			t.Fatal("a carried slotless phase bypassed the ceiling for its first admission")
		}
	})
}

// priorityName is the name a subtest of a priority takes: P0 to P3, or none.
func priorityName(priority record.Priority) string {
	if name := priority.String(); name != "" {
		return name
	}
	return "none"
}
