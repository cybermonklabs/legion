package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func oweMoveDuringLinger(t *testing.T, pool *pgxpool.Pool, admission *Admission, member string) {
	t.Helper()
	observeParent(t, pool, admission, member, liveTree)
	if got := issue(t, pool, member); got.Tree != closedTree || got.Parent == nil || *got.Parent != liveTree {
		t.Fatalf("premise: %s in tree %s under %v, want it still in %s with its new parent %s", member, got.Tree, got.Parent, closedTree, liveTree)
	}
}

func expireOwedMoveLinger(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	root := issue(t, pool, closedTree)
	root.LingerUntil = new(fixedNow.Add(-time.Minute))
	putIssue(t, pool, root)
	applyFact(t, pool, admission, "owed-move-linger-expires", intake.LingerExpired{Issue: root.Key, Generation: root.Generation})
}

// A start must name the receiving tree and an entry of a replacement run. A
// taskless wake or a row that still names the old tree cannot resume this step.
func owedLingerReplacement(t *testing.T, pool *pgxpool.Pool, member string, old record.Run, at phase.Phase) record.Run {
	t.Helper()
	starts := roleStarts(t, pool, member, old.Role)
	if len(starts) != 1 {
		t.Fatalf("%s has %d queued %s starts after transfer, want 1 usable %s start in %s", member, len(starts), old.Role, at, liveTree)
	}
	start := starts[0]
	if start.Tree != liveTree || start.Generation != old.Ref.Generation() || start.Phase != at ||
		start.PlanTask != old.Ref.Task().String() || start.Task == "" || start.Entry <= 0 {
		t.Fatalf("%s's replacement start = %+v, want a tasked %s entry in %s for %s at generation %d", member, start, at, liveTree, old.Ref.Task(), old.Ref.Generation())
	}
	open := openRuns(t, pool, member)
	if len(open) != 1 || open[0].Ref == old.Ref || open[0].Role != old.Role || open[0].Ref.Place() != old.Ref.Place() ||
		open[0].Ref.Generation() != start.Generation || open[0].Entry.Entry != start.Entry || open[0].Entry.Task == "" {
		t.Fatalf("%s's open runs after transfer = %+v, want a replacement for %v matching queued entry %d", member, open, old.Ref, start.Entry)
	}
	return open[0]
}

func TestAParkedTreesOwedMergerStartsInItsNewTreeAtLingerExpiry(t *testing.T) {
	t.Parallel()
	const member, number = "LEGION-501", 42
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedOpenTree(t, pool, liveTree)
	root := closedRoot(closedTree, 4)
	root.Status, root.DispatchStatus = "backlog", "backlog"
	root.LingerUntil = new(fixedNow.Add(time.Hour))
	putIssue(t, pool, root)
	putIssue(t, pool, mnwIssue(member, closedTree, new(closedTree), phase.Merging, "retro", 2))
	rcPullRequest(t, pool, member, number)

	oweMoveDuringLinger(t, pool, admission, member)
	old := openRuns(t, pool, member)
	if len(old) != 1 || old[0].Role != claim.RoleMerger || !old[0].PullRequest.Names("acme/widgets", number) {
		t.Fatalf("premise: %s has open runs %+v, want one merger run naming open pull request #%d", member, old, number)
	}

	expireOwedMoveLinger(t, pool, admission)

	if got := issue(t, pool, member); got.Tree != liveTree || got.Generation != 2 {
		t.Fatalf("%s after linger expiry is in tree %s at generation %d, want %s at generation 2", member, got.Tree, got.Generation, liveTree)
	}
	if run := owedLingerReplacement(t, pool, member, old[0], phase.Merging); !run.PullRequest.Names("acme/widgets", number) {
		t.Fatalf("%s's replacement merger names pull request %v, want acme/widgets#%d", member, run.PullRequest, number)
	}
	rcMerge(t, pool, admission, member, number)
	if got := issue(t, pool, member); got.Tree != liveTree || got.Merge.Number != number {
		t.Fatalf("%s after the merge is in tree %s with merge #%d, want %s with merge #%d", member, got.Tree, got.Merge.Number, liveTree, number)
	}
}

func TestAnOwedImplementerRestartsWhenItsDoneTreesLingerEnds(t *testing.T) {
	t.Parallel()
	for _, status := range []string{record.DoneStatus, "backlog"} {
		t.Run(status, func(t *testing.T) {
			const member = "LEGION-501"
			pool := migratedPool(t)
			admission := quiet(t, 2)
			seedOpenTree(t, pool, liveTree)
			root := closedRoot(closedTree, 4)
			root.Status, root.DispatchStatus = status, status
			root.LingerUntil = new(fixedNow.Add(time.Hour))
			putIssue(t, pool, root)
			working := treeMember(member, closedTree, closedTree, "B", 2)
			working.Phase, working.Status, working.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
			putIssue(t, pool, working)
			seedOwnersPlan(t, pool, member, closedTree, working.Generation, record.PlanTask{State: record.TaskRunning})
			old := openRuns(t, pool, member)
			if len(old) != 1 || old[0].Role != claim.RoleImplementer {
				t.Fatalf("premise: %s has open runs %+v, want one implementer run", member, old)
			}
			oweMoveDuringLinger(t, pool, admission, member)
			expireOwedMoveLinger(t, pool, admission)

			got := issue(t, pool, member)
			if got.Tree != liveTree || got.Generation != working.Generation || got.Phase != phase.Implementing {
				t.Fatalf("%s after expiry is in tree %s at %s, generation %d; want %s at implementing, generation %d", member, got.Tree, got.Phase, got.Generation, liveTree, working.Generation)
			}
			if status == "backlog" {
				if open, starts := openRuns(t, pool, member), roleStarts(t, pool, member, claim.RoleImplementer); got.Status != "backlog" || len(open) != 0 || len(starts) != 0 {
					t.Fatalf("%s moved from a parked tree with status %s, %d open runs and %d implementer starts; want backlog and neither kind of start", member, got.Status, len(open), len(starts))
				}
				return
			}
			owedLingerReplacement(t, pool, member, old[0], phase.Implementing)
		})
	}
}

func TestAnOwedNextChangeKeepsItsRequestWhenItsDoneTreesLingerEnds(t *testing.T) {
	t.Parallel()
	const member = "LEGION-501"
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedOpenTree(t, pool, liveTree)
	seedOpenTree(t, pool, closedTree)
	putIssue(t, pool, mnwIssue(member, closedTree, new(closedTree), phase.Verifying, "testing", 1))
	mnwSnapshot(t, pool, member)

	// Open the change by a real request. The roots hold both slots, so this is
	// an open change even though no worker can start it yet.
	mnwMoves(t, pool, admission, mnwMove(member, closedTree, "todo", mnwSeq+1, "person"))
	before := mnwStarted(t, pool, member, 2, closedTree, new(closedTree), record.RequesterPerson)
	request := mnwOneRequest(t, pool, member)
	if before.Phase != phase.Admitted || len(openRuns(t, pool, member)) != 0 {
		t.Fatalf("premise: %s's change stands at %s, want admitted with no open step", member, before.Phase)
	}
	mnwMoves(t, pool, admission, mnwMove(closedTree, "", record.DoneStatus, mnwSeq+1, "person"))
	root := issue(t, pool, closedTree)
	if root.Status != record.DoneStatus || !root.Lingers() {
		t.Fatalf("premise: %s is at %s with linger %v, want done and lingering", root.Key, root.Status, root.LingerUntil)
	}
	root.LingerUntil = new(fixedNow.Add(time.Hour))
	putIssue(t, pool, root)

	oweMoveDuringLinger(t, pool, admission, member)
	expireOwedMoveLinger(t, pool, admission)
	applyFact(t, pool, admission, "after-owed-move-linger", intake.ControllerTick{})

	if got := issue(t, pool, member); got.Tree != liveTree {
		t.Fatalf("%s's next change %d after linger expiry is in tree %s, want %s", member, got.NextChange, got.Tree, liveTree)
	}
	mnwStarted(t, pool, member, before.Generation, liveTree, new(liveTree), record.RequesterPerson)
	if got := mnwOneRequest(t, pool, member); got != request || got.merged || got.withdrawn != "" {
		t.Fatalf("%s's request after transfer = %+v, want the same open request %+v", member, got, request)
	}
}
