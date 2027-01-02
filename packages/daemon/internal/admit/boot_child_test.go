package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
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
		{Key: bootGrandchild, ResolvedRepo: "acme/widgets", Title: "grandchild", Status: "todo", Parent: &child, Rank: "C", LastSeq: 8},
		{Key: bootRoot, ResolvedRepo: "acme/widgets", Title: bootRoot, Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1},
		{Key: bootChild, ResolvedRepo: "acme/widgets", Title: "child", Status: "todo", Parent: &root, Rank: "B", HandedOver: labelled, LastSeq: 7},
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
	apply(t, pool, admission, "child-todo", intake.DispatchIssue{Key: bootChild, ResolvedRepo: "acme/widgets", Seq: 7, Type: "issue.updated",
		Status: "todo", Title: "child", Parent: bootRoot, Rank: "B", HandedOver: labelled}, admission.engine)
	apply(t, pool, admission, "grandchild-todo", intake.DispatchIssue{Key: bootGrandchild, ResolvedRepo: "acme/widgets", Seq: 8, Type: "issue.updated",
		Status: "todo", Title: "grandchild", Parent: bootChild, Rank: "C"}, admission.engine)
	if !labelled {
		tickWithChildAdmissions(t, pool, admission, "current-child-admission",
			childAdmissionFixture{bootChild, bootRoot, 7}, childAdmissionFixture{bootGrandchild, bootChild, 8})
	}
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
			if tc.behind {
				reconcileWithPosition(t, pool, admission, bootListing(tc.labelled), 10, 5, false)
				if got := maybeIssue(t, pool, bootChild); got != nil {
					t.Fatalf("%s recorded while the consumer is behind = %#v, want it held for the consumer", bootChild, got)
				}
				if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", consumerAt(admission, 10, false), engineStub{}, admission); err != nil {
					t.Fatalf("ApplyFact position-reached: %v", err)
				}
			} else {
				reconcileWithPosition(t, pool, admission, bootListing(tc.labelled), 10, 10, true)
			}
			if !tc.labelled {
				tickWithChildAdmissions(t, pool, admission, "current-child-admission",
					childAdmissionFixture{bootChild, bootRoot, 7}, childAdmissionFixture{bootGrandchild, bootChild, 8})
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
				t.Fatalf("outbox after the boot read = %#v, want what the two todo events queue, %#v", got, want)
			}
			assertSlots(t, pool, []record.Slot{{Issue: bootRoot, Index: 0, AdmittedAt: fixedNow}, {Issue: bootChild, Index: 1, AdmittedAt: fixedNow}})
		})
	}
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

func TestTaskAdmissionFallsBackOnlyWhenDispatchDoesNotServeWorkflow(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		status     int
		body       string
		mirrorWait bool
		takesSlot  bool
	}{
		{name: "legacy route absent", status: http.StatusNotFound, body: `{"code":"NO_ROUTE"}`, takesSlot: true},
		{name: "legacy blocker unresolved", status: http.StatusNotFound, body: `{"code":"NO_ROUTE"}`, mirrorWait: true},
		{name: "issue absent", status: http.StatusNotFound, body: `{"code":"ISSUE_NOT_FOUND"}`},
		{name: "unknown response", status: http.StatusNotFound, body: `404 page not found`},
		{name: "canonical blocker unresolved", status: http.StatusOK,
			body: `{"issue":"LEGION-1","project":"LEGION","revision":7,"admission":{"eligible":false}}`},
		{name: "canonical delivery with stale mirror", status: http.StatusOK, mirrorWait: true, takesSlot: true,
			body: `{"issue":"LEGION-1","project":"LEGION","revision":7,"admission":{"eligible":true}}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedWaitingForProject(t, pool, testProject, bootRoot, "A")
			if test.mirrorWait {
				const blocker = "LEGION-99"
				seedMirror(t, pool, blocker, "in_progress")
				seedMirror(t, pool, bootRoot, "todo", blocker)
			} else {
				seedMirror(t, pool, bootRoot, "todo")
			}
			seedFixtureRank(t, pool, admission)
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+bootRoot+"/workflow" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
				calls.Add(1)
				w.WriteHeader(test.status)
				_, _ = io.WriteString(w, test.body)
			}))
			t.Cleanup(upstream.Close)
			client := dispatch.New(upstream.URL, api.DaemonAPIVersion(), upstream.Client().Transport)
			admission.UseTaskAdmission(client.WorkflowSnapshot, func(string) {})
			ctx := admission.ReadTaskAdmission(t.Context(), []string{bootRoot})
			if calls.Load() != 1 {
				t.Fatalf("expected one HTTP read before the admission fact, got %d", calls.Load())
			}
			if _, err := applyRankedFact(t, ctx, pool, "controller", "legacy workflow route", intake.ControllerTick{}, admission); err != nil {
				t.Fatal(err)
			}
			var want []record.Slot
			if test.takesSlot {
				want = []record.Slot{{Issue: bootRoot, Index: 0, AdmittedAt: fixedNow}}
			}
			assertSlots(t, pool, want)
			if calls.Load() != 1 {
				t.Fatalf("slot promotion made another HTTP read inside the fact, total %d", calls.Load())
			}
		})
	}
}

func TestCanonicalAdmissionCanStartAChildStillHeldByTheMirror(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmissionWithGate(t, 2, config.DesignGateRootIssues, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedLiveTree(t, pool)
	root := bootRoot
	putIssue(t, pool, record.Issue{
		Key: bootChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: bootChild, Tree: root, Parent: &root, Phase: phase.Admitted,
		Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 7,
	})
	const blocker = "LEGION-99"
	seedMirror(t, pool, blocker, "in_progress")
	seedMirror(t, pool, bootChild, "todo", blocker)
	if line := waitingLine(t, pool, testProject, admission.engine.GatedSteps()); slices.Contains(line, bootChild) {
		t.Fatalf("the mirror still blocks %s, but its legacy line contains it: %v", bootChild, line)
	}
	seedFixtureRank(t, pool, admission)
	var owed, reads []string
	admission.UseTaskAdmission(func(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
		reads = append(reads, issue)
		if issue != bootChild {
			t.Fatalf("the readiness read named %s instead of %s", issue, bootChild)
		}
		return dispatch.WorkflowSnapshot{Issue: bootChild, Project: testProject, Revision: 7,
			Open: true, Status: "todo", Parent: &dispatch.WorkflowTaskReference{Issue: bootRoot, TaskKey: "parent-task"},
			Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
	}, func(issue string) { owed = append(owed, issue) })
	ctx := admission.ReadTaskAdmission(t.Context(), []string{bootChild})
	factsPool := testpg.ForProject(pool)
	if _, err := intake.ApplyFact(ctx, factsPool, "controller", "canonical child delivery", intake.ControllerTick{}, admission); err != nil {
		t.Fatal(err)
	}
	ask, ok := admission.TakeRankAsk()
	if !ok || !slices.Contains(ask.Starting, bootChild) {
		t.Fatalf("rank request did not enumerate %s as first-phase work: present=%t request=%+v", bootChild, ok, ask)
	}
	answer := buildTestRank(t, pool, admission, ask, record.PriorityFirst)
	if _, err := intake.ApplyFact(t.Context(), factsPool, "test-rank", "rank canonical child",
		intake.RankDecisionRead{Ask: ask, Answer: &answer}, admission); err != nil {
		t.Fatal(err)
	}
	assertSlots(t, pool, []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}})
	if !slices.Equal(reads, []string{bootChild}) {
		t.Fatalf("applying the rank read Dispatch again: %v", reads)
	}
	if !slices.Equal(owed, []string{bootChild}) {
		t.Fatalf("applying the rank owed reads for %v, want a fresh admission read of %s", owed, bootChild)
	}
	ctx = admission.ReadTaskAdmission(t.Context(), owed)
	if err := store.ReadScoped(ctx, factsPool, "read the child's ranked line before the fresh admission pass", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			judged, err := (&operation{Admission: admission}).finalJudgement(ctx, tx)
			if err != nil {
				return err
			}
			facts := judged.judgedFacts
			at := slices.IndexFunc(judged.line, func(entry record.LineEntry) bool { return entry.Issue.Key == bootChild })
			t.Logf("fresh read: rank=%+v unread=%+v line position=%d ranked=%d held=%v",
				facts.RankState.Decision, facts.RankState.Unread, at, facts.RankRanked, facts.Held[bootChild])
			if at < 0 || judged.line[at].Kind != record.LineFirstPhase || at >= facts.RankRanked {
				t.Fatalf("the stored rank does not include %s as a first-phase candidate: %+v", bootChild, judged.line)
			}
			return nil
		}); err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(ctx, factsPool, "controller", "reread canonical child after ranking", intake.ControllerTick{}, admission); err != nil {
		t.Fatal(err)
	}
	want := []record.Slot{{Issue: root, Index: 0, AdmittedAt: fixedNow}, {Issue: bootChild, Index: 1, AdmittedAt: fixedNow}}
	assertSlots(t, pool, want)
	t.Logf("fresh fact committed child slot; status=%s release mark=%v", issue(t, pool, bootChild).Status, issue(t, pool, bootChild).ReleasedForWaitAt)
	settleAdmission(t, factsPool, admission)
	if got := issue(t, pool, bootChild); got.ReleasedForWaitAt != nil {
		t.Fatalf("a follow-up rank fact released the child after its canonical grant: %s", *got.ReleasedForWaitAt)
	}
	if !slices.Equal(reads, []string{bootChild, bootChild}) {
		t.Fatalf("admission reads = %v, want the two reads outside the facts", reads)
	}
	assertSlots(t, pool, want)
}
