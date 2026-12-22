package admit

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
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
// same pass frees after the event, its old tree's linger running out, and its new tree going live.
// A parked tree gives up the member with its subtree; a closed tree gives up the member alone and
// never the child beneath it, whose own link did not move. Each moved issue keeps its generation.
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
		standsIn(t, pool, liveTree, before, member)
		standsIn(t, pool, source, before, child)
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

			standsIn(t, pool, liveTree, before, member)
			joined(t, pool, liveTree, from)
			if parked {
				standsIn(t, pool, liveTree, before, child)
			} else {
				standsIn(t, pool, source, before, child)
			}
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
