package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The grandchild's key sorts before its parent's, so neither the listing's order nor the keys'
// records the parent first.
const bootRoot, bootChild, bootGrandchild = "LEGION-1", "LEGION-20", "LEGION-12"

// seedLiveTree records bootRoot as a running tree: slotted, implementing, its design gate approved.
func seedLiveTree(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedSlotted(t, pool, bootRoot, "A")
	approved := 1
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		root, err := records.Issue(ctx, tx, bootRoot)
		if err != nil {
			t.Fatalf("read root: %v", err)
		}
		root.Phase, root.LastDispatchSeq = phase.Implementing, 1
		for _, put := range []error{
			seedPut(ctx, tx, records, *root),
			records.PutGate(ctx, tx, record.DesignGate{Issue: bootRoot, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: &approved}),
		} {
			if put != nil {
				t.Fatalf("seed the live tree: %v", put)
			}
		}
	})
}

// The grandchild precedes its unrecorded parent to exercise boot recovery independent of listing order.
func bootListing(labelled bool) []dispatch.IssueSummary {
	root, child := bootRoot, bootChild
	return []dispatch.IssueSummary{
		{Key: bootGrandchild, ResolvedRepo: "acme/widgets", Title: "grandchild", Status: "todo", Parent: &child, Rank: "C", LastSeq: 8},
		{Key: bootRoot, ResolvedRepo: "acme/widgets", Title: bootRoot, Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1},
		{Key: bootChild, ResolvedRepo: "acme/widgets", Title: "child", Status: "todo", Parent: &root, Rank: "B", HandedOver: labelled, LastSeq: 7},
	}
}

// sortedEffects is effects in a fixed order of their own, for a comparison of two runs that
// queue the same rows in an order their number of admission passes decides rather than the rows
// themselves.
func sortedEffects(got []effect) []effect {
	sorted := slices.Clone(got)
	slices.SortStableFunc(sorted, func(a, b effect) int {
		return strings.Compare(fmt.Sprintf("%s|%s|%#v", a.kind, a.issue, a.payload), fmt.Sprintf("%s|%s|%#v", b.kind, b.issue, b.payload))
	})
	return sorted
}

// echoed is the record and outbox the two children's own todo events leave, applied live through
// intake as the Dispatch consumer applies them, from the same tree: what the boot read must leave.
func echoed(t *testing.T, labelled bool) (record.Issue, record.Issue, []effect) {
	t.Helper()
	pool := migratedPool(t)
	admission := newAdmissionWithGate(t, 2, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedLiveTree(t, pool)
	apply(t, pool, admission, "child-todo", intake.DispatchIssue{Key: bootChild, ResolvedRepo: "acme/widgets", Seq: 7, Type: "issue.updated",
		Status: "todo", Title: "child", Parent: bootRoot, Rank: "B", HandedOver: labelled}, admission.engine)
	apply(t, pool, admission, "grandchild-todo", intake.DispatchIssue{Key: bootGrandchild, ResolvedRepo: "acme/widgets", Seq: 8, Type: "issue.updated",
		Status: "todo", Title: "grandchild", Parent: bootChild, Rank: "C"}, admission.engine)
	return issue(t, pool, bootChild), issue(t, pool, bootGrandchild), effects(t, pool)
}

// Boot must reconstruct both records and queue the same work as the live Dispatch events,
// even if a parent had no record when an event arrived. An earlier label is not reason to
// turn the child into a root, and a consumer behind the listing must catch up first.
func TestTheBootReadRecordsATodoChildOfALiveTreeThatHasNoRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		labelled bool
		behind   bool
	}{
		{name: "consumer caught up"},
		{name: "consumer behind", behind: true},
		{name: "labelled child", labelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wantChild, wantGrandchild, wantEffects := echoed(t, tc.labelled)
			if wantChild.Tree != bootRoot || wantGrandchild.Tree != bootRoot {
				t.Fatalf("the live events recorded %#v and %#v, want both in %s", wantChild, wantGrandchild, bootRoot)
			}

			pool := migratedPool(t)
			admission := newAdmissionWithGate(t, 2, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedLiveTree(t, pool)
			if tc.behind {
				reconcileWithPosition(t, pool, admission, bootListing(tc.labelled), 10, 5, false)
				if got := maybeIssue(t, pool, bootChild); got != nil {
					t.Fatalf("%s recorded while the consumer is behind = %#v, want it held for the consumer", bootChild, got)
				}
				if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 10}, engineStub{}, admission); err != nil {
					t.Fatalf("ApplyFact position-reached: %v", err)
				}
			} else {
				reconcileWithPosition(t, pool, admission, bootListing(tc.labelled), 10, 10, true)
			}

			for key, want := range map[string]record.Issue{bootChild: wantChild, bootGrandchild: wantGrandchild} {
				got := maybeIssue(t, pool, key)
				if got == nil {
					t.Fatalf("%s after the boot read has no record, want it recorded in %s as its todo event records it: %#v", key, bootRoot, want)
				}
				if !reflect.DeepEqual(withoutMovement(*got), withoutMovement(want)) {
					t.Fatalf("%s after the boot read = %#v, want the record its todo event leaves, %#v", key, *got, want)
				}
			}
			got, want := effects(t, pool), wantEffects
			if tc.behind {
				// A boot read held for the Dispatch consumer makes two passes: the held one,
				// which sees the root alone and repairs the task its slot owes it
				// (resumeSlottedWorkers), and the release, which records the children and
				// starts the first of them. The live events make one pass per child, so that
				// repair lands after their rows rather than before. The rows must be the same
				// rows; their order here is the boot's own, and says nothing about either.
				got, want = sortedEffects(got), sortedEffects(want)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("outbox after the boot read = %#v, want what the two todo events queue, %#v", got, want)
			}
			assertSlots(t, pool, []record.Slot{{Issue: bootRoot, Index: 0, AdmittedAt: fixedNow}, {Issue: bootChild, Index: 1, AdmittedAt: fixedNow}})
		})
	}
}

func TestTheBootReadAdmitsALabelledIssueWithNoRecordedAncestor(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmissionWithGate(t, 2, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	parent := "LEGION-GONE"
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: bootChild, ResolvedRepo: "acme/widgets", Title: "orphan", Status: "todo", Parent: &parent, Rank: "B", HandedOver: true, LastSeq: 7},
	}, 10, 10, true)
	if got := issue(t, pool, bootChild); got.Tree != bootChild || got.Parent == nil || *got.Parent != parent {
		t.Fatalf("orphan after the boot read = %#v, want a root of its own under parent %s", got, parent)
	}
	assertSlots(t, pool, []record.Slot{{Issue: bootChild, Index: 0, AdmittedAt: fixedNow}})
}

func TestTheBootReadLeavesAnUnlabelledChildOfAClosedTreeUnrecorded(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	mnwClosedRoot(t, pool, false, false)
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: mnwChild, ResolvedRepo: "acme/widgets", Title: mnwChild, Status: "todo", Parent: new(mnwRoot), Rank: "B", LastSeq: mnwSeq + 1},
	}, 10, 10, true)
	if got := maybeIssue(t, pool, mnwChild); got != nil {
		t.Fatalf("unlabelled child after boot = %+v, want no record while its tree is closed", got)
	}
	assertSlots(t, pool, nil)
}

func TestTheBootReadRecordsALabelledChildInItsClosedTree(t *testing.T) {
	t.Parallel()
	checkFirstChildAfterItsTreesCleanup(t, mnwRoot, func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
		reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
			{Key: mnwChild, ResolvedRepo: "acme/widgets", Title: mnwChild, Status: "todo", Parent: new(mnwRoot), Rank: "B", HandedOver: true, LastSeq: mnwSeq + 1},
		}, 10, 10, true)
	})
}

func TestTheTodoEventRecordsALabelledChildInItsClosedTree(t *testing.T) {
	t.Parallel()
	t.Run("recorded parent", func(t *testing.T) {
		checkFirstChildAfterItsTreesCleanup(t, mnwRoot, func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "person"))
		})
	})
	t.Run("nearest recorded ancestor", func(t *testing.T) {
		const parent = "LEGION-719"
		checkFirstChildAfterItsTreesCleanup(t, parent, func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
			fact := mnwMove(mnwChild, parent, "todo", mnwSeq+1, "person")
			fact.Ancestry = []string{parent, mnwRoot}
			mnwMoves(t, pool, admission, fact)
		})
	})
}

func checkFirstChildAfterItsTreesCleanup(t *testing.T, parent string, file func(*testing.T, *pgxpool.Pool, *Admission)) {
	t.Helper()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	mnwRootAtDone(t, pool, "in_progress", true, false)
	before := mnwLifecycle(t, pool)
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := treelifecycle.ReserveCleanup(t.Context(), tx, "legion", mnwRoot, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatal(err)
		}
	})

	file(t, pool, admission)

	got := issue(t, pool, mnwChild)
	if got.Tree != mnwRoot || deref(got.Parent) != parent || got.Phase != phase.Admitted || got.Status != "todo" {
		t.Fatalf("filed child = %+v, want admitted todo in %s under %s before cleanup confirms", got, mnwRoot, parent)
	}
	assertSlots(t, pool, nil)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := treelifecycle.ConfirmCleanup(t.Context(), tx, "legion", mnwRoot, before.Epoch); err != nil {
			t.Fatal(err)
		}
		if err := intake.ResumeAfterCleanup(t.Context(), tx, mnwRoot, admission.engine); err != nil {
			t.Fatal(err)
		}
	})

	tick(t, pool, admission, "child-tree-cleanup-confirmed")

	started := issue(t, pool, mnwChild)
	if started.Tree != mnwRoot || deref(started.Parent) != parent || started.Generation != got.Generation || started.Phase != phase.Planning {
		t.Fatalf("child after cleanup = %+v, want its first start in %s under %s at generation %d", started, mnwRoot, parent, got.Generation)
	}
	root := issue(t, pool, mnwRoot)
	if root.Phase != phase.Done || root.Status != "in_progress" || root.Generation != 1 || root.TreeRun() != 1 || architectStarts(t, pool, mnwRoot) != 0 {
		t.Fatalf("root after its child started = %+v, want phase done, in_progress, generation and tree run 1, and no architect start", root)
	}
	if lifecycle := mnwLifecycle(t, pool); !lifecycle.OpenUnderWorkflow() || lifecycle.Epoch != before.Epoch+1 {
		t.Fatalf("tree after its child started = %+v, want open at epoch %d", lifecycle, before.Epoch+1)
	}
	assertSlots(t, pool, []record.Slot{{Issue: mnwChild, Index: 0, AdmittedAt: fixedNow}})
}

func TestATodoEventStartsALabelledChildWithoutUnparkingItsRoot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	mnwRootAtDone(t, pool, "backlog", false, false)
	before := mnwLifecycle(t, pool)
	mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "person"))
	if got := issue(t, pool, mnwChild); got.Tree != mnwRoot || got.Phase != phase.Planning {
		t.Fatalf("child of a parked root = %+v, want planning in %s", got, mnwRoot)
	}
	if root := issue(t, pool, mnwRoot); root.Status != "backlog" || root.Phase != phase.Done || root.Generation != 1 || architectStarts(t, pool, mnwRoot) != 0 {
		t.Fatalf("root after its child's start = %+v, want backlog at done with no new work", root)
	}
	if lifecycle := mnwLifecycle(t, pool); !lifecycle.OpenUnderWorkflow() || lifecycle.Epoch != before.Epoch+1 {
		t.Fatalf("parked root's lifecycle = %+v, want open at epoch %d", lifecycle, before.Epoch+1)
	}
	assertSlots(t, pool, []record.Slot{{Issue: mnwChild, Index: 0, AdmittedAt: fixedNow}})
}

// A child the boot read records that waits on an unfinished Dispatch issue is recorded admitted and
// not started, as its own todo event records it: what it waits on is read from the mirror the boot
// writes before admission decides anything (daemon's reconcile, blockers.Reconcile).
func TestTheBootReadHoldsATodoChildThatWaitsOnUnfinishedWork(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmissionWithGate(t, 2, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedLiveTree(t, pool)
	const blocker = "LEGION-99"
	seedMirror(t, pool, blocker, "todo")
	seedMirror(t, pool, bootChild, "todo", blocker)
	root := bootRoot
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: bootChild, ResolvedRepo: "acme/widgets", Title: "child", Status: "todo", Parent: &root, Rank: "B", BlockedBy: []string{blocker}, LastSeq: 7},
	}, 10, 10, true)

	got := issue(t, pool, bootChild)
	if got.Tree != bootRoot || got.Phase != phase.Admitted {
		t.Fatalf("the blocked child after the boot read = %#v, want it recorded admitted in %s", got, bootRoot)
	}
	for _, got := range effects(t, pool) {
		if request, ok := got.payload.(record.SuperviseRequest); ok && got.issue == bootChild && request.Op == "start" {
			t.Fatalf("the boot read started the %s of the blocked child, want nothing started while it waits on %s", request.Role, blocker)
		}
	}
}
