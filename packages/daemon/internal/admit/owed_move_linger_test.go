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

func closeSourceWithOwedMoves(t *testing.T, pool *pgxpool.Pool, admission *Admission, root record.Issue) {
	t.Helper()
	expireOwedMoveLinger(t, pool, admission)
	for _, row := range effects(t, pool) {
		if remove, ok := row.payload.(record.WorkspaceRemove); ok && row.issue == root.Key &&
			remove.Tree == root.Key && remove.Linger == root.Generation {
			return
		}
	}
	t.Fatalf("premise: no workspace removal queued by the close of %s generation %d", root.Key, root.Generation)
}

func TestWithheldDescendantGetsOneHandoverOnFinalLinkDrop(t *testing.T) {
	t.Parallel()
	const (
		ancestor, member, nested = "LEGION-501", "LEGION-502", "LEGION-503"
		sibling, absent, foreign = "LEGION-504", "LEGION-510", "OTHER-1"
	)
	for _, tc := range []struct{ name, parent string }{
		{"detach", ""},
		{"return-to-source", sibling},
		{"outside-project", foreign},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 3)
			root := finalLingerRoot(t, pool, record.DoneStatus)
			putIssue(t, pool, mnwIssue(ancestor, closedTree, new(closedTree), phase.Implementing, "in_progress", 2))
			putIssue(t, pool, mnwIssue(member, closedTree, new(ancestor), phase.Implementing, "in_progress", 3))
			putIssue(t, pool, mnwIssue(nested, closedTree, new(member), phase.Implementing, "in_progress", 4))
			putIssue(t, pool, mnwIssue(sibling, closedTree, new(closedTree), phase.Implementing, "in_progress", 1))
			if tc.parent == foreign {
				external := closedRoot(foreign, 1)
				external.Project = "OTHER"
				putIssue(t, pool, external)
			}
			seedOwnersPlan(t, pool, nested, closedTree, 4, record.PlanTask{State: record.TaskRunning})
			old := finalLingerOldRun(t, pool, nested, claim.RoleImplementer)

			// Only the ancestor and the nested member get their own link facts before close.
			finalLingerLink(t, pool, admission, "ancestor-owes", ancestor, absent)
			finalLingerLink(t, pool, admission, "nested-owes", nested, liveTree)
			for key, parent := range map[string]string{ancestor: absent, member: ancestor, nested: liveTree} {
				if got := issue(t, pool, key); got.Tree != closedTree || intake.ParentKey(got.Parent) != parent {
					t.Fatalf("premise: %s stands in %s under %s; want %s under %s", key, got.Tree, intake.ParentKey(got.Parent), closedTree, parent)
				}
			}
			closeSourceWithOwedMoves(t, pool, admission, root)
			finalLingerHandOver(t, pool, root, sibling, true)
			for _, key := range []string{ancestor, member, nested} {
				finalLingerHandOver(t, pool, root, key, false)
			}

			finalLingerLink(t, pool, admission, "withheld-member-drops-link", member, tc.parent)
			finalLingerHandOver(t, pool, root, member, true)
			finalLingerHandOver(t, pool, root, ancestor, false)
			finalLingerHandOver(t, pool, root, nested, false)
			if got := issue(t, pool, nested); got.Tree != closedTree || got.Generation != 4 ||
				intake.ParentKey(got.Parent) != liveTree || len(startsOf(t, pool, nested)) != 0 {
				t.Errorf("%s must wait in %s at generation 4 for its own destination %s, got tree %s, generation %d, parent %s",
					nested, closedTree, liveTree, got.Tree, got.Generation, intake.ParentKey(got.Parent))
			}
			// Observe the same link again, then supply the nested move's destination without
			// another event on it. Neither event may duplicate the fallback for the member.
			finalLingerLink(t, pool, admission, "withheld-member-link-seen-again", member, tc.parent)
			seedOpenTree(t, pool, liveTree)
			applyUnsettled(t, pool, "catch-up", "nested-destination-recorded", intake.CatchUpApplied{Issue: liveTree}, admission.engine)

			if got := issue(t, pool, member); got.Tree != closedTree || got.Generation != 3 ||
				intake.ParentKey(got.Parent) != tc.parent || got.Phase != phase.Implementing {
				t.Errorf("%s after fallback is in %s under %s at %s generation %d; want %s under %q at implementing generation 3",
					member, got.Tree, intake.ParentKey(got.Parent), got.Phase, got.Generation, closedTree, tc.parent)
			}
			if open, starts := openRuns(t, pool, member), startsOf(t, pool, member); len(open) != 0 || len(starts) != 0 {
				t.Errorf("fallback left %s with open runs %+v and starts %+v before its hand-over was delivered; want neither", member, open, starts)
			}
			if got := issue(t, pool, closedTree); got.Generation != root.Generation {
				t.Errorf("source generation after fallback = %d, want %d", got.Generation, root.Generation)
			}
			finalLingerHandOver(t, pool, root, member, true)
			finalLingerHandOver(t, pool, root, nested, false)
			if got := issue(t, pool, nested); got.Tree != liveTree || got.Generation != 4 || intake.ParentKey(got.Parent) != liveTree {
				t.Errorf("independent move put %s in %s under %s at generation %d; want %s under %s at generation 4",
					nested, got.Tree, intake.ParentKey(got.Parent), got.Generation, liveTree, liveTree)
			}
			owedLingerReplacement(t, pool, nested, old, phase.Implementing)
		})
	}
}

func TestOwedMoveUsesTheStatusAtSourceClose(t *testing.T) {
	t.Parallel()
	const member = finalLingerMember
	for _, tc := range []struct {
		name, atClose, afterClose string
		keepWork                  bool
	}{
		{name: "stays-done", atClose: record.DoneStatus, afterClose: record.DoneStatus, keepWork: true},
		{name: "parked-then-done", atClose: "backlog", afterClose: record.DoneStatus},
		{name: "done-then-parked", atClose: record.DoneStatus, afterClose: "backlog", keepWork: true},
	} {
		for _, outcome := range []string{"transfer", "cancel"} {
			t.Run(tc.name+"/"+outcome, func(t *testing.T) {
				pool := migratedPool(t)
				admission := quiet(t, 3)
				root := finalLingerRoot(t, pool, tc.atClose)
				putIssue(t, pool, mnwIssue(member, closedTree, new(closedTree), phase.Implementing, "in_progress", 2))
				seedOwnersPlan(t, pool, member, closedTree, 2, record.PlanTask{State: record.TaskRunning})
				old := finalLingerOldRun(t, pool, member, claim.RoleImplementer)
				finalLingerLink(t, pool, admission, "owe-move-before-close", member, liveTree)
				closeSourceWithOwedMoves(t, pool, admission, root)
				finalLingerHandOver(t, pool, root, member, false)
				if got, open, starts := issue(t, pool, member), openRuns(t, pool, member), startsOf(t, pool, member); got.Tree != closedTree ||
					intake.ParentKey(got.Parent) != liveTree || got.Status != "in_progress" || len(open) != 0 || len(starts) != 0 {
					t.Fatalf("premise: %s in %s under %s with status %s, open runs %+v and starts %+v; want its old placement and no destination yet",
						member, got.Tree, intake.ParentKey(got.Parent), got.Status, open, starts)
				}

				closed := issue(t, pool, closedTree)
				if tc.afterClose != tc.atClose {
					move := mnwMove(closed.Key, "", tc.afterClose, closed.LastDispatchSeq+1, "person")
					move.ResolvedRepo, move.Rank = closed.Repo, closed.Rank
					if result := pwApply(t, pool, admission, "dispatch", "root-status-after-close", move); result.Refusal != nil || result.Duplicate {
						t.Fatalf("change the source status after close: %+v", result)
					}
				}
				if got := issue(t, pool, closedTree); got.Status != tc.afterClose || got.DispatchStatus != tc.afterClose ||
					got.Generation != root.Generation || got.LingerUntil == nil || closed.LingerUntil == nil || !got.LingerUntil.Equal(*closed.LingerUntil) {
					t.Fatalf("premise: source status %s (Dispatch %s), generation %d, linger %v; want %s at closed generation %d and unchanged linger %v",
						got.Status, got.DispatchStatus, got.Generation, got.LingerUntil, tc.afterClose, root.Generation, closed.LingerUntil)
				}

				wantTree, wantParent := closedTree, ""
				if outcome == "transfer" {
					wantTree, wantParent = liveTree, liveTree
					seedOpenTree(t, pool, liveTree)
					applyUnsettled(t, pool, "catch-up", "target-recorded-after-close", intake.CatchUpApplied{Issue: liveTree}, admission.engine)
				} else {
					finalLingerLink(t, pool, admission, "cancel-after-source-status-changed", member, "")
				}
				applyFact(t, pool, admission, "after-final-disposition", intake.ControllerTick{})

				got := issue(t, pool, member)
				if got.Tree != wantTree || intake.ParentKey(got.Parent) != wantParent || got.Generation != 2 || got.Phase != phase.Implementing {
					t.Errorf("%s after %s is in %s under %s at %s generation %d; want %s under %q at implementing generation 2",
						member, outcome, got.Tree, intake.ParentKey(got.Parent), got.Phase, got.Generation, wantTree, wantParent)
				}
				if source := issue(t, pool, closedTree); source.Generation != root.Generation {
					t.Errorf("source generation after %s = %d, want %d", outcome, source.Generation, root.Generation)
				}
				finalLingerHandOver(t, pool, root, member, outcome == "cancel" && tc.keepWork)
				if outcome == "transfer" {
					wantStatus := "in_progress"
					if !tc.keepWork {
						wantStatus = tc.atClose
					}
					if got.Status != wantStatus {
						t.Errorf("transferred work has status %s, want %s from source status %s at close, not %s after close",
							got.Status, wantStatus, tc.atClose, tc.afterClose)
					}
				}
				if outcome == "transfer" && tc.keepWork {
					owedLingerReplacement(t, pool, member, old, phase.Implementing)
				} else if open, starts := openRuns(t, pool, member), startsOf(t, pool, member); len(open) != 0 || len(starts) != 0 {
					t.Errorf("%s after %s has open runs %+v and starts %+v; want neither before a hand-over or for paused work",
						member, outcome, open, starts)
				}
			})
		}
	}
}
