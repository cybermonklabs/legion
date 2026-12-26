package admit

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func seedOpenTree(t *testing.T, pool *pgxpool.Pool, root string) {
	t.Helper()
	seedSlotted(t, pool, root, "A")
	approved := 1
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(context.Background(), tx, record.DesignGate{Issue: root, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: &approved}); err != nil {
			t.Fatalf("seed gate: %v", err)
		}
	})
}

func queuedRoot(key, parent, rank string, seq int64) record.Issue {
	return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: key, Tree: key,
		Parent: record.ParentOf(parent), Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: rank, HandedOver: true, LastDispatchSeq: seq}
}

func joinedNotices(t *testing.T, pool *pgxpool.Pool, child string) []string {
	t.Helper()
	var reasons []string
	for _, got := range effects(t, pool) {
		if notice, ok := got.payload.(record.Notice); ok && got.issue == child && notice.Kind == "child-status" {
			reasons = append(reasons, notice.Reason)
		}
	}
	return reasons
}

const childStartedOwnership = ". Its own architect starts with it and owns it while that architect holds its role: its " +
	"decomposition, its children and its acceptance. You hear its child-status and child-closed notices, a worker-died or " +
	"worker-stalled of its architect, and its other notices while its architect does not hold its role, which the daemon's " +
	"holdsRole decides"

const childAdmittedOwnership = ". Its own architect is queued and owns its decomposition, children and acceptance while holding the role. " +
	"You hear its child-status and child-closed notices, a worker-died or worker-stalled of its architect, and its other notices while its architect does not hold the role"

func assertJoinedAndStarted(t *testing.T, pool *pgxpool.Pool, child, tree string, generation uint64) {
	t.Helper()
	if got := issue(t, pool, child); got.Tree != tree || got.Generation != generation {
		t.Fatalf("%s = %#v, want it in the tree of %s at generation %d", child, got, tree, generation)
	}
	spare := newAdmission(t, 3, slog.New(slog.NewTextHandler(io.Discard, nil)))
	applyFact(t, pool, spare, "tick-after-"+child, intake.ControllerTick{})
	if got := issue(t, pool, child); got.Tree != tree || got.Generation != generation || got.Status != "in_progress" {
		t.Fatalf("%s at its slot = %#v, want it active in the tree of %s at generation %d", child, got, tree, generation)
	}
	if starts := architectStartsOf(t, pool, child); len(starts) != 1 || starts[0].Tree != tree || starts[0].Generation != generation {
		t.Fatalf("starts of %s = %+v, want one architect of generation %d in %s", child, starts, generation, tree)
	}
	want := []string{child + " joined the tree of " + tree + " from the admission queue",
		child + " was admitted under " + tree + ": it reached the front of the waiting line and took an admission slot" + childAdmittedOwnership}
	if !reflect.DeepEqual(joinedNotices(t, pool, child), want) {
		t.Fatalf("child-status notices of %s = %q, want %q", child, joinedNotices(t, pool, child), want)
	}
	if writes := writesOf(t, pool, child); len(writes) != 1 || writes[0].Status != "in_progress" || writes[0].ObservedStatus != "todo" {
		t.Fatalf("status writes of %s = %+v, want one move from todo to in_progress", child, writes)
	}
	assertWaitingForSlot(t, pool, nil)
	if !holdsSlot(t, pool, child) {
		t.Fatalf("%s holds no slot of its own in %s", child, tree)
	}
	var lifecycles int
	if err := pool.QueryRow(context.Background(), `select count(*) from tree_lifecycles where tree = $1`, child).Scan(&lifecycles); err != nil {
		t.Fatalf("count lifecycles: %v", err)
	}
	if lifecycles != 0 {
		t.Fatalf("%s has %d tree lifecycles, want none: it never ran as a tree of its own", child, lifecycles)
	}
	for _, effect := range effects(t, pool) {
		if request, ok := effect.payload.(record.SuperviseRequest); ok && request.Op == "start" && request.Role == claim.RoleArchitect && request.Tree == child {
			t.Fatalf("queued an architect start %#v of a tree %s, want none", request, child)
		}
	}
}

func assertWaitingForSlot(t *testing.T, pool *pgxpool.Pool, want []string) {
	t.Helper()
	held := slottedKeys(t, pool)
	var waiting []string
	for _, key := range waitingLine(t, pool, testProject, nil) {
		if !slices.Contains(held, key) {
			waiting = append(waiting, key)
		}
	}
	if !slices.Equal(waiting, want) {
		t.Fatalf("waiting for a slot = %v, want %v", waiting, want)
	}
}

func TestAQueuedRootReparentedUnderALiveTreeJoinsItAndTakesNoTreeOfItsOwn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const tree, child = "LEGION-168", "LEGION-214"
	seedOpenTree(t, pool, tree)

	apply(t, pool, admission, "queued", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo", Title: child, Rank: "B", HandedOver: handed}, admission.engine)
	assertWaitingForSlot(t, pool, []string{child})

	apply(t, pool, admission, "reparented", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: tree, Rank: "B", HandedOver: handed}, admission.engine)
	if got := issue(t, pool, child); got.Parent == nil || *got.Parent != tree {
		t.Fatalf("%s = %#v, want its parent recorded as %s", child, got, tree)
	}
	assertJoinedAndStarted(t, pool, child, tree, 2)
}

func TestAQueuedRootUnderAFinishedChildOfALiveTreeJoinsTheTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const tree, finished, child = "LEGION-168", "LEGION-169", "LEGION-214"
	seedOpenTree(t, pool, tree)
	putIssue(t, pool, record.Issue{Key: finished, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: finished,
		Tree: tree, Parent: record.ParentOf(tree), Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A", LastDispatchSeq: 3})
	putIssue(t, pool, queuedRoot(child, finished, "B", 1))

	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	assertJoinedAndStarted(t, pool, child, tree, 2)
}

func TestBootReconcileAdoptsAQueuedRootUnderALiveTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const tree, child = "LEGION-168", "LEGION-214"
	seedOpenTree(t, pool, tree)
	putIssue(t, pool, queuedRoot(child, "", "B", 1))
	parent := tree

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: child, ResolvedRepo: "acme/widgets", Title: child, Status: "todo", Parent: &parent, Rank: "B", HandedOver: handed, LastSeq: 2},
	}, 10, 10, true)
	assertJoinedAndStarted(t, pool, child, tree, 2)
}

func TestARootThatRanAsATreeOfItsOwnKeepsQueueingUnderALiveTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const tree, child = "LEGION-168", "LEGION-214"
	seedOpenTree(t, pool, tree)
	putIssue(t, pool, queuedRoot(child, tree, "B", 2))
	if _, err := pool.Exec(context.Background(), `insert into tree_lifecycles (project, tree, epoch, authority) values ('legion', $1, 1, 'workflow')`, child); err != nil {
		t.Fatalf("seed lifecycle: %v", err)
	}

	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	if got := issue(t, pool, child); got.Tree != child || got.Generation != 1 {
		t.Fatalf("%s = %#v, want it still its own root at generation 1", child, got)
	}
	assertWaitingForSlot(t, pool, []string{child})

	if _, err := applyRankedFact(t, context.Background(), pool, "test", "tree-done", intake.ControllerTick{}, engineStub{store: record.NewStore(), done: tree}, admission); err != nil {
		t.Fatalf("ApplyFact tree-done: %v", err)
	}
	if got := issue(t, pool, child); got.Tree != child || got.Status != "in_progress" {
		t.Fatalf("%s = %#v, want it promoted as its own root", child, got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
}

func TestACarriedOrphanUnderAReopenedOldRootStillGetsItsSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const old, child = "LEGION-100", "LEGION-214"
	seedOpenTree(t, pool, old)
	carried := queuedRoot(child, old, "B", 2)
	carried.Phase, carried.Generation, carried.HandedOverFrom = phase.Planning, 2, old
	putIssue(t, pool, carried)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutHandedOverRoot(context.Background(), tx, record.HandedOverRoot{Issue: child, Generation: 2}); err != nil {
			t.Fatalf("seed handed-over root: %v", err)
		}
	})

	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 || got.Status != "in_progress" {
		t.Fatalf("%s = %#v, want its own root, promoted at generation 2", child, got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: old, Index: 0, AdmittedAt: fixedNow}, {Issue: child, Index: 1, AdmittedAt: fixedNow}})
}

func TestNestedQueuedRootsJoinTheLiveTreeAtTheTop(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 3, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const tree, middle, leaf = "LEGION-168", "LEGION-214", "LEGION-213"
	seedOpenTree(t, pool, tree)
	putIssue(t, pool, queuedRoot(middle, tree, "B", 2))
	putIssue(t, pool, queuedRoot(leaf, middle, "C", 2))

	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	for _, key := range []string{middle, leaf} {
		got := issue(t, pool, key)
		if got.Tree != tree || got.Generation != 2 || got.Status != "in_progress" {
			t.Fatalf("%s = %#v, want it active in the tree of %s at generation 2", key, got, tree)
		}
		if starts := architectStartsOf(t, pool, key); len(starts) != 1 || starts[0].Tree != tree || starts[0].Generation != 2 {
			t.Fatalf("starts of %s = %+v, want one architect of generation 2 in %s", key, starts, tree)
		}
		want := []string{key + " joined the tree of " + tree + " from the admission queue",
			key + " was admitted under " + tree + ": it reached the front of the waiting line and took an admission slot" + childAdmittedOwnership}
		if !reflect.DeepEqual(joinedNotices(t, pool, key), want) {
			t.Fatalf("child-status notices of %s = %q, want %q", key, joinedNotices(t, pool, key), want)
		}
	}
	if got := issue(t, pool, leaf); got.Parent == nil || *got.Parent != middle {
		t.Fatalf("%s = %#v, want its parent kept as %s", leaf, got, middle)
	}
	assertWaitingForSlot(t, pool, nil)
	assertSlots(t, pool, []record.Slot{{Issue: tree, Index: 0, AdmittedAt: fixedNow},
		{Issue: middle, Index: 1, AdmittedAt: fixedNow}, {Issue: leaf, Index: 2, AdmittedAt: fixedNow}})
}

func TestAQueuedRootThatWaitsOnAnUnfinishedIssueJoinsTheLiveTreeAndIsHeldThere(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	const tree, root, blocker = "LEGION-168", "LEGION-214", "LEGION-400"
	seedOpenTree(t, pool, tree)
	putIssue(t, pool, queuedRoot(root, tree, "B", 2))
	seedMirror(t, pool, root, "todo", blocker)
	seedMirror(t, pool, blocker, "in_progress")

	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	if got := issue(t, pool, root); got.Tree != tree || got.Generation != 2 || got.Phase != phase.Admitted {
		t.Fatalf("%s = %#v, want it held admitted in the tree of %s at generation 2", root, got, tree)
	}
	if want := []string{root + " joined the tree of " + tree + " from the admission queue"}; !reflect.DeepEqual(joinedNotices(t, pool, root), want) {
		t.Fatalf("child-status notices of %s = %q, want %q", root, joinedNotices(t, pool, root), want)
	}
	assertWaitingForSlot(t, pool, nil)
	assertSlots(t, pool, []record.Slot{{Issue: tree, Index: 0, AdmittedAt: fixedNow}})

	applyMirrored(t, pool, admission, "blocker-done", intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated",
		Status: "done", Title: blocker, Rank: "Z"}, admission.engine)
	if got := issue(t, pool, root); got.Tree != tree || got.Status != "in_progress" || architectStarts(t, pool, root) != 1 {
		t.Fatalf("%s = %#v once %s is done, want it active with one architect in %s", root, got, blocker, tree)
	}
	want := []string{root + " joined the tree of " + tree + " from the admission queue",
		root + " was admitted under " + tree + ": it no longer waits on " + blocker +
			": each is done or has its required merges on the default branch" + childAdmittedOwnership}
	if got := joinedNotices(t, pool, root); !reflect.DeepEqual(got, want) {
		t.Fatalf("child-status notices after the blocker cleared = %q, want %q", got, want)
	}
	assertSlots(t, pool, []record.Slot{{Issue: tree, Index: 0, AdmittedAt: fixedNow}, {Issue: root, Index: 1, AdmittedAt: fixedNow}})
}

func TestAHandedOverChildStaysItsOwnTreeWhenItsOldRootIsReadmitted(t *testing.T) {
	t.Parallel()
	const old, child, blocker = "LEGION-208", "LEGION-209", "LEGION-BLOCKER"
	for _, tc := range []struct {
		name  string
		leave func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{name: "a child handed over without a run", leave: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			seedLingeringHandovers(t, pool, old, child)
			unstarted := issue(t, pool, child)
			unstarted.Phase = phase.Admitted
			putIssue(t, pool, unstarted)
			applyMirrored(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets",
				Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: old, Ancestry: []string{old}, Rank: "B",
				HandedOver: handed, DaemonActor: true, Blockers: []string{blocker}}, admission.engine)
		}},
		{name: "a closed child a person set back to todo", leave: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			parent := old
			putIssue(t, pool, record.Issue{Key: old, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: old, Tree: old, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done",
				Rank: "A", HandedOver: true, TakenBack: true, LastDispatchSeq: 1})
			putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: child, Tree: old, Parent: &parent, Phase: phase.Done, Generation: 1, Status: "done",
				DispatchStatus: "done", Rank: "B", TakenBack: true, LastDispatchSeq: 1})
			confirmNeverMerged(t, pool, child)
			applyMirrored(t, pool, admission, "person-reopens", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets",
				Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: old, Ancestry: []string{old}, Rank: "B",
				HandedOver: handed, Blockers: []string{blocker}}, admission.engine)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			seedMirror(t, pool, child, "todo", blocker)
			seedMirror(t, pool, blocker, "in_progress")
			tc.leave(t, pool, admission)

			left := issue(t, pool, child)
			if left.Tree != child || left.Generation != 2 || left.Phase != phase.Admitted || left.HandedOverFrom != old {
				t.Fatalf("%s = %#v, want a root of its own at generation 2, admitted, recorded as having left %s", child, left, old)
			}
			assertSlots(t, pool, nil)
			assertWaiting(t, pool, []string{child})

			confirmNeverMerged(t, pool, old)
			applyMirrored(t, pool, admission, "old-readmitted", intake.DispatchIssue{Key: old, ResolvedRepo: "acme/widgets", Seq: 3,
				Type: "issue.updated", Status: "todo", Title: old, Rank: "A", HandedOver: handed}, admission.engine)
			if got := issue(t, pool, child); !reflect.DeepEqual(got, left) {
				t.Fatalf("%s after %s's re-admission = %#v, want it untouched as %#v", child, old, got, left)
			}
			if reasons := joinedNotices(t, pool, child); len(reasons) != 0 {
				t.Fatalf("child-status notices of %s = %q, want none: it joined no tree", child, reasons)
			}
			assertSlots(t, pool, []record.Slot{{Issue: old, Index: 0, AdmittedAt: fixedNow}})
			if left.Ancestry != nil {
				t.Fatalf("%s records the chain %q, want none: it is never held under the tree it left", child, left.Ancestry)
			}
			assertWaiting(t, pool, []string{child})
			inTx(t, pool, func(tx pgx.Tx) {
				ctx := context.Background()
				read, err := admission.tickRead(ctx, tx, func() (*passJudgement, error) { return (&operation{Admission: admission}).finalJudgement(ctx, tx) })
				if err != nil {
					t.Fatalf("read what is blocked: %v", err)
				}
				if want := []record.BlockedIssue{{Issue: child, BlockedBy: []string{blocker}}}; !reflect.DeepEqual(read.blocked, want) {
					t.Fatalf("blocked = %#v, want %#v", read.blocked, want)
				}
			})

			applyMirrored(t, pool, admission, "blocker-done", intake.DispatchIssue{Key: blocker, ResolvedRepo: "acme/widgets",
				Seq: 5, Type: "issue.updated", Status: "done", Title: blocker, Rank: "Z"}, engineStub{})
			if got := issue(t, pool, child); got.Tree != child || got.Status != "in_progress" {
				t.Fatalf("%s = %#v once %s is done, want it promoted as its own root", child, got, blocker)
			}
			assertSlots(t, pool, []record.Slot{{Issue: old, Index: 0, AdmittedAt: fixedNow}, {Issue: child, Index: 1, AdmittedAt: fixedNow}})
		})
	}
}

func TestAHeldQueuedRootIsAdoptedOnlyOnceTheHoldReleases(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const tree, child = "LEGION-168", "LEGION-214"
	seedOpenTree(t, pool, tree)
	putIssue(t, pool, queuedRoot(child, tree, "B", 2))
	parent := tree

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: child, ResolvedRepo: "acme/widgets", Title: child, Status: "todo", Parent: &parent, Rank: "B", HandedOver: handed, LastSeq: 3},
	}, 5, 2, false)
	if !admission.Held() {
		t.Fatal("Reconcile held nothing, want the queued root held behind the stream")
	}
	if got := issue(t, pool, child); got.Tree != child || got.Generation != 1 {
		t.Fatalf("held %s = %#v, want it left its own root at generation 1", child, got)
	}

	applyFact(t, pool, admission, "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 5})
	if admission.Held() {
		t.Fatal("the hold is still standing once the consumer reached its position")
	}
	assertJoinedAndStarted(t, pool, child, tree, 2)
}

func TestAQueuedRootUnderAnUnreleasedChildOfALiveTreeTakesNoSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const tree, parent, child = "LEGION-168", "LEGION-169", "LEGION-214"
	seedOpenTree(t, pool, tree)

	apply(t, pool, admission, "queued", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo",
		Title: child, Parent: parent, Rank: "B", HandedOver: handed, Ancestry: []string{parent, tree}}, admission.engine)
	if got := issue(t, pool, child); got.Tree != child || got.Status != "todo" || got.Parent == nil || *got.Parent != parent {
		t.Fatalf("%s = %#v, want it recorded todo as a root of its own under %s", child, got, parent)
	}
	assertWaitingForSlot(t, pool, nil)
	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	assertWaitingForSlot(t, pool, nil)
	assertSlots(t, pool, []record.Slot{{Issue: tree, Index: 0, AdmittedAt: fixedNow}})
	if starts := architectStarts(t, pool, child); starts != 0 {
		t.Fatalf("%s has %d architect starts queued, want none while %s runs", child, starts, tree)
	}
	if got := issue(t, pool, child); got.Status != "todo" {
		t.Fatalf("%s = %#v, want it still todo", child, got)
	}

	apply(t, pool, admission, "tree-done", intake.DispatchIssue{Key: tree, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "done",
		Title: tree, Rank: "A", HandedOver: handed}, admission.engine)
	if got := issue(t, pool, tree); !got.Lingers() {
		t.Fatalf("%s = %#v, want it lingering after its close", tree, got)
	}
	if got := issue(t, pool, child); got.Tree != child || got.Status != "in_progress" {
		t.Fatalf("%s = %#v, want it promoted as its own root once %s left the workflow", child, got, tree)
	}
	assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
	if starts := architectStarts(t, pool, child); starts != 1 {
		t.Fatalf("%s has %d architect starts queued, want one once it took the slot", child, starts)
	}
}

func TestAnAncestryHoldStandsWhileAQueuedRootOnItsChainIsAdoptedIntoTheLiveTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const tree, ancestor, parent, child = "LEGION-168", "LEGION-170", "LEGION-169", "LEGION-214"
	seedOpenTree(t, pool, tree)
	putIssue(t, pool, queuedRoot(ancestor, tree, "C", 1))

	chain := []string{parent, ancestor, tree}
	apply(t, pool, admission, "queued", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo",
		Title: child, Parent: parent, Rank: "B", HandedOver: handed, Ancestry: chain}, admission.engine)
	if got := issue(t, pool, ancestor); got.Tree != tree {
		t.Fatalf("%s = %#v, want it adopted into the tree of %s", ancestor, got, tree)
	}
	if got := issue(t, pool, child); got.Tree != child || got.Status != "todo" || !slices.Equal(got.Ancestry, chain) {
		t.Fatalf("%s = %#v, want it recorded todo as a root of its own under %v", child, got, chain)
	}
	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	assertWaitingForSlot(t, pool, nil)
	assertSlots(t, pool, []record.Slot{{Issue: tree, Index: 0, AdmittedAt: fixedNow}, {Issue: ancestor, Index: 1, AdmittedAt: fixedNow}})
	if starts := architectStarts(t, pool, child); starts != 0 {
		t.Fatalf("%s has %d architect starts queued, want none while %s runs with %s in it", child, starts, tree, ancestor)
	}

	apply(t, pool, admission, "tree-done", intake.DispatchIssue{Key: tree, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "done",
		Title: tree, Rank: "A", HandedOver: handed}, admission.engine)
	if got := issue(t, pool, tree); !got.Lingers() {
		t.Fatalf("%s = %#v, want it lingering after its close", tree, got)
	}
	if got := issue(t, pool, child); got.Tree != child || got.Status != "in_progress" {
		t.Fatalf("%s = %#v, want it promoted as its own root once %s lingers", child, got, tree)
	}
	assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
	if starts := architectStarts(t, pool, child); starts != 1 {
		t.Fatalf("%s has %d architect starts queued, want one once it took the slot", child, starts)
	}
}

func TestARootHeldPastAParkedRootOnItsChainQueuesOnceTheTreeLingers(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const tree, parked, parent, child = "LEGION-168", "LEGION-180", "LEGION-169", "LEGION-214"
	seedOpenTree(t, pool, tree)
	recorded := queuedRoot(parked, tree, "C", 1)
	recorded.Status, recorded.DispatchStatus, recorded.Phase, recorded.HandedOver = "backlog", "backlog", phase.Done, false
	putIssue(t, pool, recorded)

	apply(t, pool, admission, "queued", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo",
		Title: child, Parent: parent, Rank: "B", HandedOver: handed, Ancestry: []string{parent, parked, tree}}, admission.engine)
	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	assertWaitingForSlot(t, pool, nil)
	assertSlots(t, pool, []record.Slot{{Issue: tree, Index: 0, AdmittedAt: fixedNow}})
	if starts := architectStarts(t, pool, child); starts != 0 {
		t.Fatalf("%s has %d architect starts queued, want none while %s runs above %s", child, starts, tree, parked)
	}

	apply(t, pool, admission, "tree-done", intake.DispatchIssue{Key: tree, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "done",
		Title: tree, Rank: "A", HandedOver: handed}, admission.engine)
	if got := issue(t, pool, tree); !got.Lingers() {
		t.Fatalf("%s = %#v, want it lingering after its close", tree, got)
	}
	if got := issue(t, pool, child); got.Tree != child || got.Status != "in_progress" {
		t.Fatalf("%s = %#v, want it promoted as its own root once %s lingers", child, got, tree)
	}
	assertSlots(t, pool, []record.Slot{{Issue: child, Index: 0, AdmittedAt: fixedNow}})
}

func TestAChildOfAnAncestryHeldRootWaitsWithIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 3, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const tree, parent, held, child = "LEGION-168", "LEGION-169", "LEGION-214", "LEGION-300"
	seedOpenTree(t, pool, tree)
	var reads []string
	admission.UseTaskReader(func(key string) { reads = append(reads, key) })

	apply(t, pool, admission, "held", intake.DispatchIssue{Key: held, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo",
		Title: held, Parent: parent, Rank: "B", HandedOver: handed, Ancestry: []string{parent, tree}}, admission.engine)
	apply(t, pool, admission, "child", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "todo",
		Title: child, Parent: held, Rank: "A", HandedOver: handed}, admission.engine)
	if got := issue(t, pool, child); got.Tree != held || got.Status != "todo" || got.Phase != phase.Admitted {
		t.Fatalf("%s = %#v, want it recorded todo and admitted in the tree of %s", child, got, held)
	}
	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	assertSlots(t, pool, []record.Slot{{Issue: tree, Index: 0, AdmittedAt: fixedNow}})
	for _, key := range []string{held, child} {
		if entry, waits := lineEntryOf(t, pool, key); waits {
			t.Fatalf("%s entered the admission line as %s while %s still holds the ancestry", key, entry.Kind, tree)
		}
		if slices.Contains(reads, key) {
			t.Fatalf("admission asked Dispatch to refresh %s while %s still holds the ancestry", key, tree)
		}
		if starts := architectStarts(t, pool, key); starts != 0 {
			t.Fatalf("%s has %d architect starts queued, want none while %s runs", key, starts, tree)
		}
	}

	release := intake.ChildAdoption{Tree: tree, Children: []intake.AdoptedChild{{Issue: held, Parent: parent}}}
	applyFact(t, pool, admission, "release", release)
	applyFact(t, pool, admission, "release-again", release)
	for _, key := range []string{held, child} {
		if got := issue(t, pool, key); got.Tree != tree || got.Generation != 2 || got.Status != "in_progress" {
			t.Fatalf("%s = %#v, want it active in the tree of %s at generation 2", key, got, tree)
		}
		if !slices.Contains(reads, key) {
			t.Fatalf("admission asked Dispatch to refresh %v, want the adopted child %s", reads, key)
		}
	}
	assertSlots(t, pool, []record.Slot{{Issue: tree, Index: 0, AdmittedAt: fixedNow},
		{Issue: child, Index: 1, AdmittedAt: fixedNow}, {Issue: held, Index: 2, AdmittedAt: fixedNow}})
	for _, key := range []string{held, child} {
		if starts := architectStartsOf(t, pool, key); len(starts) != 1 || starts[0].Tree != tree || starts[0].Generation != 2 {
			t.Fatalf("%s has starts %+v, want one architect of generation 2 in %s after replaying the release", key, starts, tree)
		}
	}
}

func TestARootThatRanKeepsQueueingUnderAnUnreleasedChild(t *testing.T) {
	t.Parallel()
	const tree, parent, root = "LEGION-168", "LEGION-169", "LEGION-214"
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, pool *pgxpool.Pool) record.Issue
	}{
		{name: "a tree lifecycle under its key", seed: func(t *testing.T, pool *pgxpool.Pool) record.Issue {
			ran := queuedRoot(root, "", "B", 1)
			putIssue(t, pool, ran)
			if _, err := pool.Exec(context.Background(), `insert into tree_lifecycles (project, tree, epoch, authority) values ('legion', $1, 1, 'workflow')`, root); err != nil {
				t.Fatalf("seed lifecycle: %v", err)
			}
			return ran
		}},
		{name: "a carried orphan", seed: func(t *testing.T, pool *pgxpool.Pool) record.Issue {
			carried := queuedRoot(root, "", "B", 1)
			carried.Phase, carried.Generation, carried.HandedOverFrom = phase.Planning, 2, "LEGION-700"
			putIssue(t, pool, carried)
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutHandedOverRoot(context.Background(), tx, record.HandedOverRoot{Issue: root, Generation: 2}); err != nil {
					t.Fatalf("seed handed-over root: %v", err)
				}
			})
			return carried
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedOpenTree(t, pool, tree)
			seeded := tc.seed(t, pool)

			apply(t, pool, admission, "reparented", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
				Title: root, Parent: parent, Rank: "B", HandedOver: handed, Ancestry: []string{parent, tree}}, admission.engine)
			got := issue(t, pool, root)
			if got.Tree != root || got.Generation != seeded.Generation || got.Status != "in_progress" || len(got.Ancestry) != 0 {
				t.Fatalf("%s = %#v, want it promoted as its own root at generation %d with no Dispatch chain", root, got, seeded.Generation)
			}
			if got.Parent == nil || *got.Parent != parent {
				t.Fatalf("%s = %#v, want its parent recorded as %s", root, got, parent)
			}
			assertSlots(t, pool, []record.Slot{{Issue: tree, Index: 0, AdmittedAt: fixedNow}, {Issue: root, Index: 1, AdmittedAt: fixedNow}})
			if starts := architectStarts(t, pool, root); starts != 1 {
				t.Fatalf("%s has %d architect starts queued, want one once it took the slot", root, starts)
			}
		})
	}
}

func TestAnAnsweredRootIsNotHeldByTheChainItQueuedUnder(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	const root, ancestor = "LEGION-214", "LEGION-168"
	queued := queuedRoot(root, "LEGION-169", "B", 2)
	queued.Ancestry = []string{"LEGION-169", ancestor}
	putIssue(t, pool, queued)

	tick(t, pool, admission, "tick-promote")
	promoted := issue(t, pool, root)
	if promoted.Status != "in_progress" || promoted.Ancestry != nil {
		t.Fatalf("%s = %#v, want it promoted with no chain left", root, promoted)
	}

	at := fixedNow
	promoted.Phase = phase.AwaitingPerson
	promoted.Awaiting = &record.Awaiting{Ask: "ask-q", AnsweredAt: &at, AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-q"}
	putIssue(t, pool, promoted)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().ReleaseSlot(context.Background(), tx, root); err != nil {
			t.Fatalf("take the root's row away, as a release that freed it at awaiting_person did: %v", err)
		}
	})
	seedSlotted(t, pool, ancestor, "A")

	assertWaiting(t, pool, []string{root})
}
