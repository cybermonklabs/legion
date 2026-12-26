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
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const bootRoot, bootChild, bootGrandchild = "LEGION-1", "LEGION-20", "LEGION-12"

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

func bootListing(labelled bool) []dispatch.IssueSummary {
	root, child := bootRoot, bootChild
	return []dispatch.IssueSummary{
		{Key: bootGrandchild, ResolvedRepo: "acme/widgets", Title: "grandchild", Status: "todo", Parent: &child, Rank: "C", LastSeq: 8,
			Eligible: new(true)},
		{Key: bootRoot, ResolvedRepo: "acme/widgets", Title: bootRoot, Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1,
			Eligible: new(true)},
		{Key: bootChild, ResolvedRepo: "acme/widgets", Title: "child", Status: "todo", Parent: &root, Rank: "B", HandedOver: labelled, LastSeq: 7,
			Eligible: new(true)},
	}
}

func sortedEffects(got []effect) []effect {
	sorted := slices.Clone(got)
	slices.SortStableFunc(sorted, func(a, b effect) int {
		return strings.Compare(fmt.Sprintf("%s|%s|%#v", a.kind, a.issue, a.payload), fmt.Sprintf("%s|%s|%#v", b.kind, b.issue, b.payload))
	})
	return sorted
}

func echoed(t *testing.T, labelled bool) (record.Issue, record.Issue, []effect) {
	t.Helper()
	pool := migratedPool(t)
	admission := newAdmissionWithGate(t, 2, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedLiveTree(t, pool)
	seedMirrorChild(t, pool, bootRoot, "in_progress", "")
	seedMirrorChild(t, pool, bootGrandchild, "todo", bootChild)
	applyMirrored(t, pool, admission, "child-todo", intake.DispatchIssue{Key: bootChild, ResolvedRepo: "acme/widgets", Seq: 7, Type: "issue.updated",
		Status: "todo", Title: "child", Parent: bootRoot, Rank: "B", HandedOver: labelled, Eligible: new(true)}, admission.engine)
	applyMirrored(t, pool, admission, "grandchild-todo", intake.DispatchIssue{Key: bootGrandchild, ResolvedRepo: "acme/widgets", Seq: 8, Type: "issue.updated",
		Status: "todo", Title: "grandchild", Parent: bootChild, Rank: "C", Eligible: new(true)}, admission.engine)
	return issue(t, pool, bootChild), issue(t, pool, bootGrandchild), effects(t, pool)
}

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
			inTx(t, pool, func(tx pgx.Tx) {
				if err := blockers.Reconcile(context.Background(), tx, record.NewStore(), testProject, bootListing(tc.labelled)); err != nil {
					t.Fatalf("mirror the boot listing as the daemon's boot does before its admission reads it: %v", err)
				}
			})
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
				got, want = sortedEffects(got), sortedEffects(want)
			}
			if !reflect.DeepEqual(got, want) {
				onlyGot, onlyWant := effectsApart(got, want)
				t.Fatalf("outbox after the boot read differs from what the two todo events queue: only the boot read queued %#v; only the events queued %#v; in order, the boot read queued %d and the events %d",
					onlyGot, onlyWant, len(got), len(want))
			}
			assertSlots(t, pool, []record.Slot{{Issue: bootRoot, Index: 0, AdmittedAt: fixedNow}, {Issue: bootGrandchild, Index: 1, AdmittedAt: fixedNow}})
		})
	}
}

func effectsApart(got, want []effect) (onlyGot, onlyWant []effect) {
	matched := make([]bool, len(want))
	for _, g := range got {
		found := false
		for i, w := range want {
			if !matched[i] && reflect.DeepEqual(g, w) {
				matched[i], found = true, true
				break
			}
		}
		if !found {
			onlyGot = append(onlyGot, g)
		}
	}
	for i, w := range want {
		if !matched[i] {
			onlyWant = append(onlyWant, w)
		}
	}
	return onlyGot, onlyWant
}

func TestTheBootReadStillAdmitsALabelledOrphanAsItsOwnRoot(t *testing.T) {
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

func TestTheBootReadRecordsNoChildOfATreeThatIsNotLive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		labelled bool
	}{
		{name: "no label"},
		{name: "labelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmissionWithGate(t, 2, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
			until := fixedNow.Add(time.Hour)
			putIssue(t, pool, record.Issue{Key: bootRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
				Title: bootRoot, Tree: bootRoot, Phase: phase.Done, Generation: 1, Status: "done", Rank: "A", HandedOver: true, LingerUntil: &until, LastDispatchSeq: 1})
			root := bootRoot
			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: bootChild, ResolvedRepo: "acme/widgets", Title: "child", Status: "todo", Parent: &root, Rank: "B", HandedOver: tc.labelled, LastSeq: 7},
			}, 10, 10, true)

			got := maybeIssue(t, pool, bootChild)
			if !tc.labelled {
				if got != nil {
					t.Fatalf("%s after the boot read = %#v, want no record: its tree lingers", bootChild, *got)
				}
				assertSlots(t, pool, nil)
				return
			}
			if got == nil || got.Tree != bootChild || got.Phase != phase.Admitted {
				t.Fatalf("the labelled child after the boot read = %#v, want a root of its own at admitted", got)
			}
			assertSlots(t, pool, []record.Slot{{Issue: bootChild, Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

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
