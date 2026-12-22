package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const liveTree, liveTreeChild, closedTree = "LEGION-168", "LEGION-169", "LEGION-500"

// closedTreeRepo is the repository the closed tree ran on, which is not the live tree's: an
// adopted member keeps the repository it was recorded with, and a test that ran both trees on one
// repository could not see that.
const closedTreeRepo, closedTreeBranch = "acme/tools", "release/v7.1"

// closedRoot is a tree root the daemon starts no issue of again: finished (record.DoneStatus) at
// the generation it closed on, with a linger deadline that has run out, which is the root whose
// members another tree may take.
//
// The deadline is set rather than left nil because that is the shape every closed root has: the
// close arms it (workflow's beginLinger) and nothing but a re-admission or a request on the root
// clears it (record.Issue.Lingers), so a root carrying none is one no close ever made. The route
// reads whether that linger is still running (record.Lingering) rather than whether one was ever
// armed, and this is the case that proves it.
func closedRoot(key string, generation uint64) record.Issue {
	ran := fixedNow.Add(-time.Hour)
	return record.Issue{Key: key, Repo: closedTreeRepo, DefaultBranch: closedTreeBranch, GitHubRepo: closedTreeRepo,
		Project: testProject, Title: key, Tree: key, Phase: phase.Done, Generation: generation, LingerUntil: &ran,
		Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "C", HandedOver: true, LastDispatchSeq: 1}
}

// treeMember is a member of tree that never started a phase: admitted and todo at generation, on
// the repository its tree ran on, under the Dispatch parent parent.
func treeMember(key, tree, parent, rank string, generation uint64) record.Issue {
	return record.Issue{Key: key, Repo: closedTreeRepo, DefaultBranch: closedTreeBranch, GitHubRepo: closedTreeRepo,
		Project: testProject, Title: key, Tree: tree, Parent: record.ParentOf(parent), Phase: phase.Admitted,
		Generation: generation, Status: "todo", DispatchStatus: "todo", Rank: rank, HandedOver: true, LastDispatchSeq: 1}
}

func observeParent(t *testing.T, pool *pgxpool.Pool, admission *Admission, member, parent string, blockedBy ...string) {
	t.Helper()
	stored := issue(t, pool, member)
	fact := intake.DispatchIssue{
		Key: member, Seq: stored.LastDispatchSeq + 1, Parent: parent, Status: stored.DispatchStatus, Title: stored.Title,
		Rank: stored.Rank, HandedOver: stored.HandedOver, ResolvedRepo: stored.Repo, ParentChanged: true, PersonActor: "operator", Blockers: blockedBy,
	}
	if _, err := applyRankedFact(t, t.Context(), pool, "dispatch", "parent-"+member, fact,
		blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission); err != nil {
		t.Fatalf("commit the parent link of %s: %v", member, err)
	}
}

// snapshot is the record of each key, for a comparison that a pass moved none of them.
func snapshot(t *testing.T, pool *pgxpool.Pool, keys ...string) map[string]record.Issue {
	t.Helper()
	got := make(map[string]record.Issue, len(keys))
	for _, key := range keys {
		got[key] = issue(t, pool, key)
	}
	return got
}

// heldReasons is the word admission.held gives each issue of the project, read through the
// projection the state's own body is built from (internal/projection), which is record.HeldList
// over its own candidate read rather than the reason any drop site wrote.
func heldReasons(t *testing.T, pool *pgxpool.Pool, admission *Admission) map[string]record.HeldReason {
	t.Helper()
	reasons := map[string]record.HeldReason{}
	inTx(t, pool, func(tx pgx.Tx) {
		state, err := projection.Project(context.Background(), projection.Inputs{
			Tx: tx, Store: record.NewStore(), Project: testProject,
			Steps: admission.engine.GatedSteps(), Now: fixedNow,
		})
		if err != nil {
			t.Fatalf("project the state: %v", err)
		}
		for _, row := range state.Admission.Held {
			reasons[row.Issue] = row.Reason
		}
	})
	return reasons
}

// assertHeld asserts each key stands in admission.held with the word want.
func assertHeld(t *testing.T, pool *pgxpool.Pool, admission *Admission, want record.HeldReason, keys ...string) {
	t.Helper()
	held := heldReasons(t, pool, admission)
	for _, key := range keys {
		if got := held[key]; got != want {
			t.Fatalf("admission.held holds %s for %q, want %q: %#v", key, got, want, held)
		}
	}
}

// handoverRows is the number of hand-over fences standing, the rows a closed root's linger wrote
// (workflow's handOver) and an adoption deletes.
func handoverRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from handovers`).Scan(&rows); err != nil {
		t.Fatalf("count hand-over fences: %v", err)
	}
	return rows
}

// dispatchWrites is the number of Dispatch status writes queued for key, or for every issue when
// no key is given.
func dispatchWrites(t *testing.T, pool *pgxpool.Pool, keys ...string) int {
	t.Helper()
	writes := 0
	for _, effect := range effects(t, pool) {
		if _, ok := effect.payload.(record.StatusWrite); !ok {
			continue
		}
		if len(keys) == 0 {
			writes++
			continue
		}
		for _, key := range keys {
			if effect.issue == key {
				writes++
			}
		}
	}
	return writes
}

// seedClosedTreeAndItsTaker records the live tree that takes members, a finished child of it, and
// a closed tree holding one member at admitted (C4's member: it never started a phase and holds
// no admission slot). It answers the member's key.
func seedClosedTreeAndItsTaker(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	const member = "LEGION-501"
	seedOpenTree(t, pool, liveTree)
	putIssue(t, pool, record.Issue{Key: liveTreeChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: liveTreeChild, Tree: liveTree, Parent: record.ParentOf(liveTree), Phase: phase.Done,
		Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A1", LastDispatchSeq: 1})
	putIssue(t, pool, closedRoot(closedTree, 4))
	putIssue(t, pool, treeMember(member, closedTree, closedTree, "B", 2))
	return member
}

// openRuns is every run of key the store holds open.
func openRuns(t *testing.T, pool *pgxpool.Pool, key string) []record.Run {
	t.Helper()
	var open []record.Run
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if open, err = record.NewStore().OpenRuns(context.Background(), tx, []string{key}); err != nil {
			t.Fatalf("read the open runs of %s: %v", key, err)
		}
	})
	return open
}

// endOpenRuns ends each run of key the store holds open, as the settle of a fact that leaves no
// step of it standing ends them: a seed at a working phase opens one (record/recordtest's SeedAt).
func endOpenRuns(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		open, err := records.OpenRuns(context.Background(), tx, []string{key})
		if err != nil {
			t.Fatalf("read the open runs of %s: %v", key, err)
		}
		for _, run := range open {
			if _, _, err := records.EndRun(context.Background(), tx, run.Ref, ""); err != nil {
				t.Fatalf("end the open run of %s: %v", key, err)
			}
		}
	})
}

// A closed tree past its linger can give up its eligible member, not the whole
// tree. The committed link must bring the member into a live tree without losing
// the blocker the mirror read with that link or clearing the member's generation.
func TestAClosedTreesMemberIsAdoptedByTheTreeThatTakesIt(t *testing.T) {
	t.Parallel()
	t.Run("committed links take eligible members", func(t *testing.T) {
		const plain, blocked, deep, blocker = "LEGION-501", "LEGION-502", "LEGION-503", "LEGION-900"
		pool := migratedPool(t)
		// One slot, which the live tree's root holds: an adopted member waits in the line for one
		// of its own, so what this test reads is where the adoption left it.
		admission := quiet(t, 1)
		seedClosedTreeAndItsTaker(t, pool)
		putIssue(t, pool, treeMember(blocked, closedTree, closedTree, "C", 3))
		putIssue(t, pool, treeMember(deep, closedTree, closedTree, "D", 5))
		seedMirror(t, pool, blocked, "todo", blocker)
		seedMirror(t, pool, blocker, "in_progress")
		// The fence the closed tree's linger left on one member, which the adoption deletes.
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutHandover(context.Background(), tx, record.Handover{Issue: plain, Tree: closedTree, Generation: 4}); err != nil {
				t.Fatalf("seed the hand-over fence: %v", err)
			}
		})
		members := []string{plain, blocked, deep}
		before := snapshot(t, pool, members...)

		// A sweep cannot invent a parent link.
		for _, id := range []string{"tick-1", "tick-2"} {
			applyFact(t, pool, admission, id, intake.ControllerTick{})
			if got := snapshot(t, pool, members...); !reflect.DeepEqual(got, before) {
				t.Fatalf("the records after %s = %#v, want them as they stood, %#v: only a committed parent link moves a member", id, got, before)
			}
			if rows := handoverRows(t, pool); rows != 1 {
				t.Fatalf("hand-over fences after %s = %d, want the one the closed tree's linger left", id, rows)
			}
			if writes := dispatchWrites(t, pool); writes != 0 {
				t.Fatalf("Dispatch writes after %s = %d, want none: the daemon starts no issue of a closed tree", id, writes)
			}
			assertHeld(t, pool, admission, record.HeldTreeClosed, members...)
			assertWaiting(t, pool, nil)
		}

		observeParent(t, pool, admission, plain, liveTree)
		observeParent(t, pool, admission, blocked, liveTree, blocker)
		observeParent(t, pool, admission, deep, liveTreeChild)

		for _, key := range members {
			got, was := issue(t, pool, key), before[key]
			if got.Tree != liveTree || got.Generation != was.Generation {
				t.Fatalf("%s = %#v, want it in the tree of %s at its original generation %d", key, got, liveTree, was.Generation)
			}
			if got.Repo != closedTreeRepo || got.DefaultBranch != closedTreeBranch || got.GitHubRepo != closedTreeRepo {
				t.Fatalf("%s = %#v, want it on the repository it was recorded with, %s at %s", key, got, closedTreeRepo, closedTreeBranch)
			}
			if lifecycleRows(t, pool, key) != 0 {
				t.Fatalf("%s has a tree lifecycle of its own after moving under %s", key, liveTree)
			}
			if want := key + " joined the tree of " + liveTree + " from the closed tree of " + closedTree; !slices.Contains(joinedNotices(t, pool, key), want) {
				t.Fatalf("%s got no placement notice naming both trees", key)
			}
		}
		if got := issue(t, pool, deep); got.Parent == nil || *got.Parent != liveTreeChild {
			t.Fatalf("%s's parent = %v, want %s from the committed link", deep, got.Parent, liveTreeChild)
		}
		if rows := handoverRows(t, pool); rows != 0 {
			t.Fatalf("hand-over fences after the link = %d, want none", rows)
		}
		assertHeld(t, pool, admission, record.HeldDispatchBlocker, blocked)
		if got := issue(t, pool, blocked); got.Phase != phase.Admitted {
			t.Fatalf("%s started despite its unfinished blocker: %+v", blocked, got)
		}
	})

	// A link is not a status change.
	t.Run("a member a person parked enters the tree parked", func(t *testing.T) {
		const parked = "LEGION-505"
		pool := migratedPool(t)
		admission := quiet(t, 1)
		seedClosedTreeAndItsTaker(t, pool)
		member := treeMember(parked, closedTree, closedTree, "E", 2)
		member.Status, member.DispatchStatus = "backlog", "backlog"
		putIssue(t, pool, member)

		observeParent(t, pool, admission, parked, liveTree)

		got := issue(t, pool, parked)
		if got.Tree != liveTree || got.Phase != phase.Admitted || got.Generation != member.Generation {
			t.Fatalf("%s = %#v, want it parked in the tree of %s at generation %d", parked, got, liveTree, member.Generation)
		}
		if got.Status != "backlog" || got.Repo != closedTreeRepo {
			t.Fatalf("%s = %#v, want the status a person gave it and the repository it was recorded with", parked, got)
		}
		if writes := dispatchWrites(t, pool, parked); writes != 0 {
			t.Fatalf("the link queued %d status writes for the parked member, want none", writes)
		}
		assertWaiting(t, pool, nil)
	})

	t.Run("a member nothing holds joins the tree at its link", func(t *testing.T) {
		const moving = "LEGION-601"
		for _, tc := range []struct {
			name, from string
			seed       func(t *testing.T, pool *pgxpool.Pool)
		}{
			{name: "a member of a tree that is live, with no run open", from: "the tree of LEGION-600",
				seed: func(t *testing.T, pool *pgxpool.Pool) {
					// Another architect's tree, running on a slot of its own.
					seedSlotted(t, pool, "LEGION-600", "E")
					putIssue(t, pool, treeMember(moving, "LEGION-600", "LEGION-600", "E1", 1))
				}},
			{name: "a member of a tree that is live, past admitted, with no run open", from: "the tree of LEGION-600",
				seed: func(t *testing.T, pool *pgxpool.Pool) {
					seedSlotted(t, pool, "LEGION-600", "E")
					working := treeMember(moving, "LEGION-600", "LEGION-600", "E1", 2)
					working.Phase, working.Status, working.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
					putIssue(t, pool, working)
					endOpenRuns(t, pool, moving)
				}},
			{name: "a member of the closed tree that started a phase, with no change open", from: "the closed tree of " + closedTree,
				seed: func(t *testing.T, pool *pgxpool.Pool) {
					started := treeMember(moving, closedTree, closedTree, "E1", 2)
					started.Phase, started.Status, started.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
					putIssue(t, pool, started)
					endOpenRuns(t, pool, moving)
				}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission := quiet(t, 2)
				adoptable := seedClosedTreeAndItsTaker(t, pool)
				tc.seed(t, pool)
				before := snapshot(t, pool, adoptable, moving)
				observeParent(t, pool, admission, moving, liveTree)
				if got, was := issue(t, pool, moving), before[moving]; got.Tree != liveTree || got.Generation != was.Generation {
					t.Fatalf("%s after the parent link = %#v; want it in the tree of %s at its generation %d", moving, got, liveTree, was.Generation)
				}
				if want := moving + " joined the tree of " + liveTree + " from " + tc.from; !slices.Contains(joinedNotices(t, pool, moving), want) {
					t.Fatalf("the placement notices of %s = %q, want %q", moving, joinedNotices(t, pool, moving), want)
				}
				if !reflect.DeepEqual(issue(t, pool, adoptable), before[adoptable]) {
					t.Fatalf("%s changed although no link moved it", adoptable)
				}
			})
		}
	})

	// The run is closed by its old owner's stop of its task.
	t.Run("a member of a live tree with a run open joins the tree once that run closes", func(t *testing.T) {
		const live, working = "LEGION-600", "LEGION-601"
		pool := migratedPool(t)
		admission := quiet(t, 2)
		seedClosedTreeAndItsTaker(t, pool)
		seedSlotted(t, pool, live, "E")
		member := treeMember(working, live, live, "E1", 2)
		member.Phase, member.Status, member.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
		putIssue(t, pool, member)
		seedOwnersPlan(t, pool, working, live, 2, record.PlanTask{State: record.TaskRunning})
		if open := openRuns(t, pool, working); len(open) != 1 {
			t.Fatalf("%s at implementing has %d runs open, want its implementer's one: the premise of this case", working, len(open))
		}
		observeParent(t, pool, admission, working, liveTree)
		if got := issue(t, pool, working); got.Tree != live {
			t.Fatalf("%s stands in the tree of %s while a run of it is open in %s, want it there", working, got.Tree, live)
		}
		if rows := joinedNotices(t, pool, working); len(rows) != 0 {
			t.Fatalf("%s got a placement notice without moving: %v", working, rows)
		}
		applyFact(t, pool, admission, "stop", intake.TaskStopped{Issue: working, Task: "a", By: architectClaim(t, live), Generation: 2})
		if got := issue(t, pool, working); got.Tree != liveTree || got.Generation != 2 {
			t.Fatalf("%s once its run closed = %#v; want it in the tree of %s at its generation 2", working, got, liveTree)
		}
		if want := working + " joined the tree of " + liveTree + " from the tree of " + live; !slices.Contains(joinedNotices(t, pool, working), want) {
			t.Fatalf("the placement notices of %s = %q, want %q", working, joinedNotices(t, pool, working), want)
		}
	})

	t.Run("held members stay in their old tree", func(t *testing.T) {
		const refused = "LEGION-601"
		for _, tc := range []struct {
			name string
			seed func(t *testing.T, pool *pgxpool.Pool)
			pass bool
		}{
			{name: "a member of a parked tree still in its linger",
				pass: true,
				seed: func(t *testing.T, pool *pgxpool.Pool) {
					until := fixedNow.Add(time.Hour)
					parked := closedRoot("LEGION-600", 2)
					parked.Status, parked.DispatchStatus, parked.LingerUntil = "backlog", "backlog", &until
					putIssue(t, pool, parked)
					putIssue(t, pool, treeMember(refused, "LEGION-600", "LEGION-600", "E1", 1))
				}},
			{name: "a member of a tree still in its linger",
				pass: true,
				seed: func(t *testing.T, pool *pgxpool.Pool) {
					until := fixedNow.Add(time.Hour)
					lingering := closedRoot("LEGION-600", 2)
					lingering.LingerUntil = &until
					putIssue(t, pool, lingering)
					putIssue(t, pool, treeMember(refused, "LEGION-600", "LEGION-600", "E1", 1))
				}},
			{name: "a member the hand-over made a root of its own",
				seed: func(t *testing.T, pool *pgxpool.Pool) {
					// The linger's hand-over made this one a tree of its own, which its
					// re-admission recorded (record.Issue.HandedOverFrom); C4 leaves it one.
					handed := treeMember(refused, refused, closedTree, "E1", 3)
					handed.HandedOverFrom = closedTree
					putIssue(t, pool, handed)
				}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				admission := quiet(t, 2)
				adoptable := seedClosedTreeAndItsTaker(t, pool)
				tc.seed(t, pool)
				before := snapshot(t, pool, adoptable, refused)
				observeParent(t, pool, admission, refused, liveTree)
				got := issue(t, pool, refused)
				was := before[refused]
				if got.Tree != was.Tree || got.Generation != was.Generation || got.Phase != was.Phase {
					t.Fatalf("%s after the parent link = %#v; want its tree, generation and phase unchanged from %#v", refused, got, was)
				}
				if rows := joinedNotices(t, pool, refused); len(rows) != 0 {
					t.Fatalf("%s got a placement notice without moving: %v", refused, rows)
				}
				if !reflect.DeepEqual(issue(t, pool, adoptable), before[adoptable]) {
					t.Fatalf("%s changed although no link moved it", adoptable)
				}
				if tc.pass {
					applyFact(t, pool, admission, "tick", intake.ControllerTick{})
					assertHeld(t, pool, admission, record.HeldTreeClosed, refused)
				}
			})
		}
	})
}

// A parked tree's pause must follow the entire transferred subtree. Siblings
// stay held under the old root, and only the subtree's top member changes parent.
func TestAParkedTreesMemberIsAdoptedWithTheRecordsBeneathIt(t *testing.T) {
	t.Parallel()
	const parkedTree, member, child, grandchild, sibling = "LEGION-700", "LEGION-701", "LEGION-702", "LEGION-703", "LEGION-704"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedClosedTreeAndItsTaker(t, pool)
	root := closedRoot(parkedTree, 3)
	root.Status, root.DispatchStatus = "backlog", "backlog"
	putIssue(t, pool, root)
	// The member ran: it was implementing at the generation its root was parked at.
	working := treeMember(member, parkedTree, parkedTree, "F", 4)
	working.Phase, working.Status, working.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
	putIssue(t, pool, working)
	finished := treeMember(child, parkedTree, member, "F1", 2)
	finished.Phase, finished.Status, finished.DispatchStatus = phase.Done, "backlog", "backlog"
	putIssue(t, pool, finished)
	putIssue(t, pool, treeMember(grandchild, parkedTree, child, "F2", 1))
	putIssue(t, pool, treeMember(sibling, parkedTree, parkedTree, "G", 1))
	keys := []string{member, child, grandchild, sibling}
	before := snapshot(t, pool, keys...)

	for _, id := range []string{"tick-1", "tick-2"} {
		applyFact(t, pool, admission, id, intake.ControllerTick{})
		if got := snapshot(t, pool, keys...); !reflect.DeepEqual(got, before) {
			t.Fatalf("the records after %s = %#v, want them as they stood, %#v: only a committed parent link moves a member", id, got, before)
		}
		assertHeld(t, pool, admission, record.HeldTreeParked, member, grandchild, sibling)
	}

	observeParent(t, pool, admission, member, liveTreeChild)

	for _, want := range []struct {
		key, parent string
		at          phase.Phase
	}{
		{key: member, parent: liveTreeChild, at: phase.Implementing},
		{key: child, parent: member, at: phase.Done},
		{key: grandchild, parent: child, at: phase.Admitted},
	} {
		got, was := issue(t, pool, want.key), before[want.key]
		if got.Tree != liveTree || got.Phase != want.at || got.Generation != was.Generation || got.Status != "backlog" {
			t.Fatalf("%s = %#v, want it parked at %s in the tree of %s at its original generation %d", want.key, got, want.at, liveTree, was.Generation)
		}
		if got.Parent == nil || *got.Parent != want.parent {
			t.Fatalf("%s's parent = %v, want %s", want.key, got.Parent, want.parent)
		}
		if got.Repo != closedTreeRepo || got.DefaultBranch != closedTreeBranch {
			t.Fatalf("%s = %#v, want it on the repository it was recorded with, %s at %s", want.key, got, closedTreeRepo, closedTreeBranch)
		}
		if lifecycleRows(t, pool, want.key) != 0 {
			t.Fatalf("%s got a tree lifecycle of its own after placement", want.key)
		}
	}
	if got := issue(t, pool, sibling); !reflect.DeepEqual(got, before[sibling]) {
		t.Fatalf("%s after the move = %#v, want it still in the source tree as before: %#v", sibling, got, before[sibling])
	}
	if want := []string{member + " joined the tree of " + liveTree + " from the parked tree of " + parkedTree}; !reflect.DeepEqual(joinedNotices(t, pool, member), want) {
		t.Fatalf("child-status notices of %s = %q, want %q", member, joinedNotices(t, pool, member), want)
	}
	if writes := dispatchWrites(t, pool); writes != 0 {
		t.Fatalf("the move queued %d Dispatch status writes, want none", writes)
	}
	assertHeld(t, pool, admission, record.HeldTreeParked, sibling)
}

// A parent link a member's own event commits while something holds the move back is decided again
// once that hold ends, not only at the member's next event: a slot of the moving subtree, which the
// same pass frees after the event, its old tree's linger running out or ended by a reopen of its old
// root, its new tree going live, and its new parent's first record. Each of these trees gives up the
// member with the records beneath it, and each moved issue keeps its generation. The member out of
// the pass's own reads (record.Store.LiveIssues), at done in backlog, moves all the same.
func TestAMemberMoveHeldBackIsDecidedAgainWhenTheHoldEnds(t *testing.T) {
	t.Parallel()
	const source, member, child, target = "LEGION-600", "LEGION-601", "LEGION-602", "LEGION-800"
	// sourceRoot is the tree member and child stand in: parked, or closed, with its linger running
	// until until.
	sourceRoot := func(parked bool, until time.Time) record.Issue {
		root := closedRoot(source, 2)
		if parked {
			root.Status, root.DispatchStatus = "backlog", "backlog"
		}
		root.LingerUntil = &until
		return root
	}
	// seed records sourceRoot's tree with member under its root and child under member, beside the
	// live tree that takes members, and answers the two records as they stand.
	seed := func(t *testing.T, pool *pgxpool.Pool, root record.Issue) map[string]record.Issue {
		t.Helper()
		seedClosedTreeAndItsTaker(t, pool)
		putIssue(t, pool, root)
		putIssue(t, pool, treeMember(member, source, source, "E1", 1))
		putIssue(t, pool, treeMember(child, source, member, "E2", 1))
		return snapshot(t, pool, member, child)
	}
	slotted := func(t *testing.T, pool *pgxpool.Pool, key string) {
		t.Helper()
		inTx(t, pool, func(tx pgx.Tx) {
			if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: key, Index: 1, AdmittedAt: fixedNow}); err != nil {
				t.Fatalf("seed the slot of %s: %v", key, err)
			}
		})
	}
	// standsIn fails the test unless each of keys stands in tree at the generation before held.
	standsIn := func(t *testing.T, pool *pgxpool.Pool, tree string, before map[string]record.Issue, keys ...string) {
		t.Helper()
		for _, key := range keys {
			if got := issue(t, pool, key); got.Tree != tree || got.Generation != before[key].Generation {
				t.Fatalf("%s stands in the tree of %s at generation %d, want the tree of %s at generation %d", key, got.Tree, got.Generation, tree, before[key].Generation)
			}
		}
	}
	joined := func(t *testing.T, pool *pgxpool.Pool, tree, from string) {
		t.Helper()
		if want := member + " joined the tree of " + tree + " from " + from; !slices.Contains(joinedNotices(t, pool, member), want) {
			t.Fatalf("the placement notices of %s = %q, want one naming both trees: %q", member, joinedNotices(t, pool, member), want)
		}
	}
	ended := fixedNow.Add(-time.Minute)

	t.Run("a slot beneath the parked member, which the same pass frees", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		before := seed(t, pool, sourceRoot(true, ended))
		slotted(t, pool, child)
		observeParent(t, pool, admission, member, liveTree)
		standsIn(t, pool, liveTree, before, member, child)
		joined(t, pool, liveTree, "the parked tree of "+source)
		if holdsSlot(t, pool, child) {
			t.Fatalf("%s still holds its slot after it moved", child)
		}
	})

	t.Run("the closed member's own slot, which the same pass frees", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		before := seed(t, pool, sourceRoot(false, ended))
		slotted(t, pool, member)
		observeParent(t, pool, admission, member, liveTree)
		standsIn(t, pool, liveTree, before, member, child)
		joined(t, pool, liveTree, "the closed tree of "+source)
	})

	for _, parked := range []bool{true, false} {
		from := map[bool]string{true: "the parked tree of " + source, false: "the closed tree of " + source}[parked]
		t.Run("its old tree's linger running out, "+from, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			root := sourceRoot(parked, fixedNow.Add(time.Hour))
			before := seed(t, pool, root)
			observeParent(t, pool, admission, member, liveTree)
			standsIn(t, pool, source, before, member, child)

			root.LingerUntil = &ended
			putIssue(t, pool, root)
			applyFact(t, pool, admission, "linger-ends", intake.LingerExpired{Issue: source, Generation: root.Generation})

			standsIn(t, pool, liveTree, before, member, child)
			joined(t, pool, liveTree, from)
		})
	}

	t.Run("its new tree going live", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		before := seed(t, pool, sourceRoot(true, ended))
		putIssue(t, pool, closedRoot(target, 1))
		observeParent(t, pool, admission, member, target)
		standsIn(t, pool, source, before, member, child)

		// A person's todo re-admits the closed root whose work never merged, which puts it in the
		// waiting line: its tree is live from then on.
		confirmNeverMerged(t, pool, target)
		apply(t, pool, admission, "target-todo", intake.DispatchIssue{Key: target, ResolvedRepo: closedTreeRepo, Seq: 2, Type: "issue.updated",
			Status: "todo", Title: target, Rank: "C", HandedOver: true}, admission.engine)
		if got := issue(t, pool, target); got.Generation != 2 || got.LingerUntil != nil {
			t.Fatalf("%s after the todo = %#v, want it re-admitted at generation 2: the premise of this case", target, got)
		}
		applyFact(t, pool, admission, "tick", intake.ControllerTick{})

		standsIn(t, pool, target, before, member, child)
		joined(t, pool, target, "the parked tree of "+source)
	})

	// parkedAtDone records member and child at done in backlog under sourceRoot's tree: records the
	// pass leaves out of its own reads, which only a decision outside that read can move.
	parkedAtDone := func(t *testing.T, pool *pgxpool.Pool, root record.Issue) map[string]record.Issue {
		t.Helper()
		seedClosedTreeAndItsTaker(t, pool)
		putIssue(t, pool, root)
		for _, row := range []struct{ key, parent string }{{member, source}, {child, member}} {
			done := treeMember(row.key, source, row.parent, "E1", 1)
			done.Phase, done.Status, done.DispatchStatus = phase.Done, "backlog", "backlog"
			putIssue(t, pool, done)
		}
		return snapshot(t, pool, member, child)
	}

	t.Run("its new tree going live, with the member out of the pass's reads", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		before := parkedAtDone(t, pool, sourceRoot(true, ended))
		putIssue(t, pool, closedRoot(target, 1))
		observeParent(t, pool, admission, member, target)
		standsIn(t, pool, source, before, member, child)

		confirmNeverMerged(t, pool, target)
		apply(t, pool, admission, "target-todo", intake.DispatchIssue{Key: target, ResolvedRepo: closedTreeRepo, Seq: 2, Type: "issue.updated",
			Status: "todo", Title: target, Rank: "C", HandedOver: true}, admission.engine)

		standsIn(t, pool, target, before, member, child)
		joined(t, pool, target, "the parked tree of "+source)
		if got := issue(t, pool, child); got.Status != "backlog" || got.Parent == nil || *got.Parent != member {
			t.Fatalf("%s after the move = %#v, want it in backlog beneath %s", child, got, member)
		}
	})

	t.Run("a reopen of its old root, which ends the linger, with the member out of the pass's reads", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		root := sourceRoot(false, fixedNow.Add(time.Hour))
		before := parkedAtDone(t, pool, root)
		observeParent(t, pool, admission, member, liveTree)
		standsIn(t, pool, source, before, member, child)

		confirmNeverMerged(t, pool, source)
		apply(t, pool, admission, "source-todo", intake.DispatchIssue{Key: source, ResolvedRepo: closedTreeRepo, Seq: 2, Type: "issue.updated",
			Status: "todo", Title: source, Rank: "C", HandedOver: true}, admission.engine)
		if got := issue(t, pool, source); got.LingerUntil != nil {
			t.Fatalf("%s after the todo = %#v, want its linger ended by the reopen: the premise of this case", source, got)
		}

		standsIn(t, pool, liveTree, before, member, child)
		joined(t, pool, liveTree, "the tree of "+source)
	})

	t.Run("its new parent's first record", func(t *testing.T) {
		const parent = "LEGION-170"
		pool := migratedPool(t)
		admission := quiet(t, 2)
		before := seed(t, pool, sourceRoot(false, ended))
		observeParent(t, pool, admission, member, parent)
		standsIn(t, pool, source, before, member, child)

		// The new parent's own todo records it as a child of the live tree.
		apply(t, pool, admission, "parent-todo", intake.DispatchIssue{Key: parent, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "todo", Title: parent, Parent: liveTree, Rank: "A2"}, admission.engine)
		if got := maybeIssue(t, pool, parent); got == nil || got.Tree != liveTree {
			t.Fatalf("%s after its todo = %#v, want it recorded in the tree of %s: the premise of this case", parent, got, liveTree)
		}

		standsIn(t, pool, liveTree, before, member, child)
		if got := issue(t, pool, member); got.Parent == nil || *got.Parent != parent {
			t.Fatalf("%s's parent after the move = %v, want %s", member, got.Parent, parent)
		}
		joined(t, pool, liveTree, "the closed tree of "+source)
	})

	// The close decides the move once the runs it ends are over, and hands neither the member nor
	// the record beneath it over as a root of its own: no hand-over fence and no todo write.
	t.Run("its old tree's linger closing over a run of the member", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		root := sourceRoot(false, fixedNow.Add(time.Hour))
		seedClosedTreeAndItsTaker(t, pool)
		putIssue(t, pool, root)
		working := treeMember(member, source, source, "E1", 2)
		working.Phase, working.Status, working.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
		putIssue(t, pool, working)
		seedOwnersPlan(t, pool, member, source, 2, record.PlanTask{State: record.TaskRunning})
		putIssue(t, pool, treeMember(child, source, member, "E2", 1))
		before := snapshot(t, pool, member, child)
		if open := openRuns(t, pool, member); len(open) != 1 {
			t.Fatalf("%s at implementing has %d runs open, want its implementer's one: the premise of this case", member, len(open))
		}
		observeParent(t, pool, admission, member, liveTree)
		standsIn(t, pool, source, before, member, child)

		root.LingerUntil = &ended
		putIssue(t, pool, root)
		applyFact(t, pool, admission, "linger-ends", intake.LingerExpired{Issue: source, Generation: root.Generation})

		if writes := dispatchWrites(t, pool, member, child); writes != 0 {
			t.Fatalf("the close queued %d Dispatch status writes for %s and %s, want none: neither is handed over as a root of its own", writes, member, child)
		}
		if rows := handoverRows(t, pool); rows != 0 {
			t.Fatalf("hand-over fences after the close = %d, want none: the moved issues are no roots of their own", rows)
		}
		standsIn(t, pool, liveTree, before, member, child)
		joined(t, pool, liveTree, "the closed tree of "+source)
	})
}

// A later Dispatch fact can still be due when a boot lists the member's newer row. Neither an
// unrelated catch-up settle nor an older event may follow the now-unblocked old link first.
func TestAnOwedMemberMoveWaitsForTheFactsItsBootListingSaw(t *testing.T) {
	t.Parallel()
	const source, member, child = "LEGION-600", "LEGION-601", "LEGION-602"
	for _, tc := range []struct {
		name, pending, parent, tree string
	}{
		{name: "no pending fact", tree: liveTree},
		{name: "a newer link", pending: member, parent: source, tree: source},
		{name: "a newer fact on the same link", pending: member, parent: liveTreeChild, tree: liveTree},
		{name: "a newer fact on a descendant", pending: child, parent: member, tree: liveTree},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			seedClosedTreeAndItsTaker(t, pool)
			root := closedRoot(source, 2)
			root.LingerUntil = new(fixedNow.Add(time.Hour))
			putIssue(t, pool, root)
			for _, row := range []struct{ key, parent string }{{member, source}, {child, member}} {
				done := treeMember(row.key, source, row.parent, "E1", 1)
				done.Phase, done.Status, done.DispatchStatus = phase.Done, "backlog", "backlog"
				putIssue(t, pool, done)
			}
			observeParent(t, pool, admission, member, liveTreeChild)
			if got := issue(t, pool, member); got.Tree != source || got.Parent == nil || *got.Parent != liveTreeChild {
				t.Fatalf("premise: %s in %s under %v, want it in %s owing a move under %s", member, got.Tree, got.Parent, source, liveTreeChild)
			}

			var pending intake.DispatchIssue
			if tc.pending != "" {
				summary := dispatch.IssueSummary{Key: tc.pending, LastSeq: 4, Parent: &tc.parent,
					Status: "backlog", Title: "dispatch updated", Rank: "E1", HandedOver: true, ResolvedRepo: closedTreeRepo}
				listing := []dispatch.IssueSummary{summary}
				inTx(t, pool, func(tx pgx.Tx) {
					if err := blockers.Reconcile(t.Context(), tx, record.NewStore(), testProject, listing); err != nil {
						t.Fatal(err)
					}
				})
				reconcileWithPosition(t, pool, admission, listing, 10, 2, false)
				if !admission.HoldsIssue(tc.pending) {
					t.Fatalf("premise: the listing did not hold %s behind the Dispatch consumer", tc.pending)
				}
				pending = intake.ListedIssue(summary)
				pending.Type, pending.PersonActor = "issue.updated", "operator"
			}
			root.LingerUntil = new(fixedNow.Add(-time.Minute))
			putIssue(t, pool, root)
			applyUnsettled(t, pool, "catch-up", "unrelated", intake.CatchUpApplied{Issue: liveTree}, admission.engine)

			if tc.pending != "" {
				stillOwed := func(when string) {
					t.Helper()
					if got := issue(t, pool, member); got.Tree != source {
						t.Fatalf("%s moved to %s %s while %s's event was still pending; want it in %s", member, got.Tree, when, tc.pending, source)
					}
				}
				stillOwed("at the unrelated settle")
				older := pending
				older.Key, older.Parent, older.Seq, older.Title = member, liveTreeChild, 3, member
				applyUnsettled(t, pool, "dispatch", "older", older,
					blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission)
				stillOwed("at the older event")
				applyUnsettled(t, pool, "dispatch", "listed-event", pending,
					blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission)
				if got := issue(t, pool, tc.pending); got.LastDispatchSeq != pending.Seq {
					t.Fatalf("%s's applied sequence = %d, want the pending event's %d", tc.pending, got.LastDispatchSeq, pending.Seq)
				}
			}
			for _, key := range []string{member, child} {
				if got := issue(t, pool, key); got.Tree != tc.tree {
					t.Fatalf("%s stands in the tree of %s, want %s", key, got.Tree, tc.tree)
				}
			}
		})
	}
}

// A pass decides again only a move a member's own event committed and something held back: the
// child beneath a member its parked tree handed over to Legion, as a root of its own, moved no link
// of its own, so it stays in the parked tree for that tree's later close or re-admission, though
// its Dispatch parent now stands in a live tree.
func TestAPassMovesNoMemberWhoseOwnLinkNeverMoved(t *testing.T) {
	t.Parallel()
	const source, handed, child = "LEGION-600", "LEGION-601", "LEGION-602"
	pool := migratedPool(t)
	admission := quiet(t, 2)
	root := closedRoot(source, 2)
	root.Status, root.DispatchStatus = "backlog", "backlog"
	putIssue(t, pool, root)
	// The parked tree's close handed this member over: re-admitted as a root of its own.
	own := treeMember(handed, handed, source, "E1", 3)
	own.HandedOverFrom = source
	putIssue(t, pool, own)
	putIssue(t, pool, treeMember(child, source, handed, "E2", 1))
	before := snapshot(t, pool, child)

	applyFact(t, pool, admission, "tick", intake.ControllerTick{})

	if got := issue(t, pool, child); got.Tree != source || got.Generation != before[child].Generation {
		t.Fatalf("%s after the pass stands in the tree of %s at generation %d, want the parked tree of %s at generation %d: no move of its own was held back",
			child, got.Tree, got.Generation, source, before[child].Generation)
	}
}

// A live or closed tree gives up a member a committed link moves together with every record beneath
// it, as a parked tree does, each at its own generation and in its own place beneath the member; a
// sibling stays. A run open of a record beneath the member holds the whole move until that run
// closes, here at its owner's stop of its task, as a run of the member's own does.
func TestAMemberMovesWithTheRecordsBeneathItFromALiveOrClosedTree(t *testing.T) {
	t.Parallel()
	const source, member, child, grandchild, sibling = "LEGION-600", "LEGION-601", "LEGION-602", "LEGION-603", "LEGION-604"
	// seed records the source tree, live (a root on a slot of its own) or closed, with member under
	// its root, child under member, grandchild under child and sibling under the root, and answers
	// the four records as they stand.
	seed := func(t *testing.T, pool *pgxpool.Pool, live bool) map[string]record.Issue {
		t.Helper()
		seedClosedTreeAndItsTaker(t, pool)
		if live {
			seedSlotted(t, pool, source, "E")
		} else {
			putIssue(t, pool, closedRoot(source, 2))
		}
		for _, row := range []struct {
			key, parent, rank, status string
			generation                uint64
		}{
			{member, source, "E1", "backlog", 2},
			{child, member, "E2", record.DoneStatus, 3},
			{grandchild, child, "E3", "backlog", 1},
		} {
			stored := treeMember(row.key, source, row.parent, row.rank, row.generation)
			stored.Phase, stored.Status, stored.DispatchStatus = phase.Done, row.status, row.status
			putIssue(t, pool, stored)
		}
		putIssue(t, pool, treeMember(sibling, source, source, "E4", 1))
		return snapshot(t, pool, member, child, grandchild, sibling)
	}
	// moved fails the test unless member, child and grandchild stand in the live tree at their
	// generations before, each beneath its own parent, and sibling stands where it stood.
	moved := func(t *testing.T, pool *pgxpool.Pool, before map[string]record.Issue, from string) {
		t.Helper()
		for _, want := range []struct{ key, parent string }{{member, liveTree}, {child, member}, {grandchild, child}} {
			if got, was := issue(t, pool, want.key), before[want.key]; got.Tree != liveTree || got.Generation != was.Generation {
				t.Fatalf("%s = %#v, want it in the tree of %s at its generation %d", want.key, got, liveTree, was.Generation)
			} else if got.Parent == nil || *got.Parent != want.parent {
				t.Fatalf("%s's parent = %v, want %s", want.key, got.Parent, want.parent)
			}
		}
		if got := issue(t, pool, sibling); got.Tree != source || got.Generation != before[sibling].Generation {
			t.Fatalf("%s after the move stands in the tree of %s at generation %d, want the tree of %s at generation %d",
				sibling, got.Tree, got.Generation, source, before[sibling].Generation)
		}
		if want := member + " joined the tree of " + liveTree + " from " + from; !slices.Contains(joinedNotices(t, pool, member), want) {
			t.Fatalf("the placement notices of %s = %q, want %q", member, joinedNotices(t, pool, member), want)
		}
	}

	for _, tc := range []struct {
		name, from string
		live       bool
	}{
		{name: "a live tree", from: "the tree of " + source, live: true},
		{name: "a closed tree", from: "the closed tree of " + source},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			before := seed(t, pool, tc.live)
			observeParent(t, pool, admission, member, liveTree)
			moved(t, pool, before, tc.from)
			for _, key := range []string{member, child, grandchild} {
				if got, was := issue(t, pool, key), before[key]; got.Phase != was.Phase || got.Status != was.Status {
					t.Fatalf("%s after the move = %#v, want it at phase %s in status %s as before", key, got, was.Phase, was.Status)
				}
			}
		})
	}

	t.Run("a run of the grandchild open in the live tree holds the move until it closes", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 2)
		seed(t, pool, true)
		working := treeMember(grandchild, source, child, "E3", 2)
		working.Phase, working.Status, working.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
		putIssue(t, pool, working)
		seedOwnersPlan(t, pool, grandchild, source, 2, record.PlanTask{State: record.TaskRunning})
		if open := openRuns(t, pool, grandchild); len(open) != 1 {
			t.Fatalf("%s at implementing has %d runs open, want its implementer's one: the premise of this case", grandchild, len(open))
		}
		before := snapshot(t, pool, member, child, grandchild, sibling)

		observeParent(t, pool, admission, member, liveTree)
		for _, key := range []string{member, child, grandchild} {
			if got := issue(t, pool, key); got.Tree != source {
				t.Fatalf("%s stands in the tree of %s while a run of %s is open in %s, want it there", key, got.Tree, grandchild, source)
			}
		}
		if rows := joinedNotices(t, pool, member); len(rows) != 0 {
			t.Fatalf("%s got a placement notice without moving: %v", member, rows)
		}

		applyFact(t, pool, admission, "stop", intake.TaskStopped{Issue: grandchild, Task: "a", By: architectClaim(t, source), Generation: 2})
		moved(t, pool, before, "the tree of "+source)
	})
}

// A member whose own link never moved moves at no event of its own and at no listing: its Dispatch
// parent stands in a live tree, as the parent of a member left beneath one its parked tree gave up
// does, but nothing of the member's own moved it there. The control is the same member whose own
// link moves there, which moves.
func TestAMemberWhoseOwnLinkNeverMovedStaysAtItsOwnEventAndAtAListing(t *testing.T) {
	t.Parallel()
	const source, member = "LEGION-600", "LEGION-601"
	// seed records a parked tree past its linger with member under parent, beside the live tree that
	// takes members, and answers member's record.
	seed := func(t *testing.T, pool *pgxpool.Pool, parent string) record.Issue {
		t.Helper()
		seedClosedTreeAndItsTaker(t, pool)
		root := closedRoot(source, 2)
		root.Status, root.DispatchStatus = "backlog", "backlog"
		putIssue(t, pool, root)
		putIssue(t, pool, treeMember(member, source, parent, "E1", 1))
		return issue(t, pool, member)
	}
	// event is member's own event at seq, as its record shows it, under liveTreeChild.
	event := func(stored record.Issue, seq int64) intake.DispatchIssue {
		return intake.DispatchIssue{Key: member, Seq: seq, Parent: liveTreeChild, Status: stored.DispatchStatus, Title: stored.Title,
			Rank: stored.Rank, HandedOver: stored.HandedOver, ResolvedRepo: stored.Repo}
	}
	for _, tc := range []struct {
		name  string
		moves bool
		take  func(t *testing.T, pool *pgxpool.Pool, admission *Admission, stored record.Issue)
	}{
		{name: "a title edit of its own", take: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, stored record.Issue) {
			edit := event(stored, 2)
			edit.Type, edit.Title, edit.PersonActor = "issue.updated", "renamed", "operator"
			apply(t, pool, admission, "title-"+member, edit, admission.engine)
		}},
		{name: "a listing", take: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, stored record.Issue) {
			reconcileListed(t, pool, admission, 2, event(stored, 2))
		}},
		{name: "control: its own link moved there", moves: true, take: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, stored record.Issue) {
			observeParent(t, pool, admission, member, liveTreeChild)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			parent := liveTreeChild
			if tc.moves {
				parent = source
			}
			stored := seed(t, pool, parent)
			tc.take(t, pool, admission, stored)
			want := source
			if tc.moves {
				want = liveTree
			}
			if got := issue(t, pool, member); got.Tree != want || got.Generation != stored.Generation {
				t.Fatalf("%s stands in the tree of %s at generation %d, want the tree of %s at generation %d", member, got.Tree, got.Generation, want, stored.Generation)
			}
		})
	}
}

// issueReads is a record.Store that counts each read of an issue's record, by key: Issue's, and
// IssuesByKey's of each key it asks for.
type issueReads struct {
	record.Store
	mu    sync.Mutex
	reads map[string]int
}

func (s *issueReads) count(keys ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, key := range keys {
		s.reads[key]++
	}
}

func (s *issueReads) of(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads[key]
}

func (s *issueReads) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	s.count(key)
	return s.Store.Issue(ctx, tx, key)
}

func (s *issueReads) IssuesByKey(ctx context.Context, tx pgx.Tx, keys []string) ([]record.Issue, error) {
	s.count(keys...)
	return s.Store.IssuesByKey(ctx, tx, keys)
}

// A pass reads the record of no member that owes no move, though the member's recorded parent
// stands in another tree: the owed moves are read from their marks (workflow's memberMoveOwed), not
// from the members. The control is the same member with its move owed, which the pass reads.
func TestAPassReadsNoMemberThatOwesNoMove(t *testing.T) {
	t.Parallel()
	const source, member = "LEGION-600", "LEGION-601"
	for _, tc := range []struct {
		name string
		owed bool
	}{
		{name: "no move owed"},
		{name: "control: its move owed", owed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			reads := &issueReads{Store: record.NewStore(), reads: map[string]int{}}
			engine := workflow.New(reads, workflow.Config{Project: testProject, Repositories: testRepositories,
				Clock: func() time.Time { return fixedNow }}, log, workflowtest.Core)
			admission := New(record.NewStore(), engine, 2, testProject, log)
			admission.now = func() time.Time { return fixedNow }
			seedClosedTreeAndItsTaker(t, pool)
			root := closedRoot(source, 2)
			root.Status, root.DispatchStatus = "backlog", "backlog"
			root.LingerUntil = new(fixedNow.Add(time.Hour))
			putIssue(t, pool, root)
			putIssue(t, pool, treeMember(member, source, liveTreeChild, "E1", 1))
			if tc.owed {
				stored := issue(t, pool, member)
				inTx(t, pool, func(tx pgx.Tx) {
					id := fmt.Sprintf("%s:%s:%d", member, liveTreeChild, stored.DesignNewsPlacement)
					if _, err := record.NewStore().MarkProcessed(context.Background(), tx, "member-move-owed", id); err != nil {
						t.Fatalf("mark the move of %s owed: %v", member, err)
					}
				})
			}

			applyFact(t, pool, admission, "tick", intake.ControllerTick{})

			if got := reads.of(member); tc.owed != (got > 0) {
				t.Fatalf("the pass read %s's record %d times, want reads %t: only a member that owes a move is read", member, got, tc.owed)
			}
		})
	}
}
