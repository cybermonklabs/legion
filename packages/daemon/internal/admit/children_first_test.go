package admit

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const (
	cfRoot   = "LEGION-1"
	cfFirst  = "LEGION-2"
	cfSecond = "LEGION-3"
)

func seedMirrorChild(t *testing.T, pool *pgxpool.Pool, key, status, parent string, waits ...string) {
	t.Helper()
	seedMirrorChildAt(t, pool, key, status, parent, 1, waits...)
}

func seedMirrorChildAt(t *testing.T, pool *pgxpool.Pool, key, status, parent string, seq int64, waits ...string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		reading := record.DispatchReading{Key: key, Project: testProject, Seq: seq,
			Status: record.Carry(status), Parent: record.Carry(parent), Blockers: record.Carry(waits)}
		if err := record.NewStore().PutDispatchIssue(context.Background(), tx, reading); err != nil {
			t.Fatalf("seed the mirror of %s: %v", key, err)
		}
	})
}

func cfTree(t *testing.T, pool *pgxpool.Pool, cap int) *Admission {
	t.Helper()
	seedSlotted(t, pool, cfRoot, "A")
	seedMirror(t, pool, cfRoot, "in_progress")
	seedGate(t, pool, record.DesignGate{Issue: cfRoot, ArtifactID: "artifact-1", LatestVersion: 1})
	return quiet(t, cap)
}

func openGate(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	applyFact(t, pool, admission, id, intake.DispatchArtifact{Key: cfRoot, ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: 4, At: reviewedAt}, Actor: alice})
}

func releaseChild(t *testing.T, pool *pgxpool.Pool, admission *Admission, id, key, parent string, seq int64) {
	t.Helper()
	applyMirrored(t, pool, admission, id, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq,
		Type: "issue.updated", Status: "todo", Title: key, Parent: parent, Rank: key}, admission.engine)
}

func moveChild(t *testing.T, pool *pgxpool.Pool, admission *Admission, id, key, parent, status string, seq int64) {
	t.Helper()
	applyMirrored(t, pool, admission, id, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: seq,
		Type: "issue.updated", Status: status, Title: key, Parent: parent, Rank: key}, admission.engine)
}

func childrenFirstNotices(t *testing.T, pool *pgxpool.Pool, key string) []record.Notice {
	t.Helper()
	return gateNotices(t, pool, key, workflow.ChildrenFirstNoticeKind)
}

func blockedNow(t *testing.T, pool *pgxpool.Pool, admission *Admission) []record.BlockedIssue {
	t.Helper()
	return blockedUnder(t, context.Background(), pool, admission)
}

func TestARootWaitsForTheChildrenItFiledBeforeItsGateOpened(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
	seedMirrorChild(t, pool, cfSecond, "backlog", cfRoot)

	openGate(t, pool, admission, "gate-approved")

	root := issue(t, pool, cfRoot)
	if root.Phase != phase.Admitted {
		t.Fatalf("the root at its gate's opening = %s, want it still at admitted while its children are open", root.Phase)
	}
	assertSlots(t, pool, nil)
	told := childrenFirstNotices(t, pool, cfRoot)
	if len(told) != 1 {
		t.Fatalf("children-first notices = %+v, want exactly one", told)
	}
	for _, want := range []string{cfRoot, cfFirst + " (backlog)", cfSecond + " (backlog)"} {
		if !strings.Contains(told[0].Reason, want) {
			t.Fatalf("the children-first notice %q does not name %q", told[0].Reason, want)
		}
	}
	if want := []record.BlockedIssue{{Issue: cfRoot, BlockedBy: []string{cfFirst, cfSecond}}}; !reflect.DeepEqual(blockedNow(t, pool, admission), want) {
		t.Fatalf("blocked = %#v, want %#v", blockedNow(t, pool, admission), want)
	}

	releaseChild(t, pool, admission, "release-first", cfFirst, cfRoot, 5)
	releaseChild(t, pool, admission, "release-second", cfSecond, cfRoot, 6)
	if got := issue(t, pool, cfRoot).Phase; got != phase.Admitted {
		t.Fatalf("the root while its children work = %s, want it still at admitted", got)
	}
	if told := childrenFirstNotices(t, pool, cfRoot); len(told) != 1 {
		t.Fatalf("children-first notices while the wait goes on = %+v, want still exactly one", told)
	}

	moveChild(t, pool, admission, "park-first", cfFirst, cfRoot, "backlog", 7)
	if got := issue(t, pool, cfRoot).Phase; got != phase.Admitted {
		t.Fatalf("the root with one child still open = %s, want it still at admitted", got)
	}
	moveChild(t, pool, admission, "park-second", cfSecond, cfRoot, "backlog", 8)
	assertSlots(t, pool, []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}})
}

// A root whose Dispatch plan names no role in its tasks (dispatch.WorkflowSnapshot.PositionalPlan) runs on the
// older wire, as on a Dispatch without the workflow route. At its design gate's opening it waits for the open
// children it filed before the gate opened, as a root with no task workflow does
// (TestARootWaitsForTheChildrenItFiledBeforeItsGateOpened), and its architect is told so. A root whose plan names a
// role is told of no wait. The daemon reads Dispatch before each pass that the approval owes, so the test applies
// them all under one reading.
func TestARootWithTaskAdmissionWaitsForTheChildrenItFiledBeforeItsGateOpened(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		task  dispatch.WorkflowTask
		err   error
		waits bool
	}{
		"a plan whose tasks name no role":       {task: dispatch.WorkflowTask{ID: "work"}, waits: true},
		"a plan whose tasks name a role":        {task: dispatch.WorkflowTask{ID: "work", Role: "implementer"}},
		"a Dispatch without the workflow route": {err: &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}, waits: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := cfTree(t, pool, 3)
			seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
			seedFixtureRank(t, pool, admission)
			admission.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
				return dispatch.WorkflowSnapshot{Issue: cfRoot, Project: testProject, Revision: 7, Status: "in_progress",
					Open: true, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true},
					Plan: &dispatch.WorkflowPlan{ID: "plan", Source: "owner", Tasks: []dispatch.WorkflowTask{tc.task}}}, tc.err
			}, func(string) {})
			ctx := admission.ReadTaskAdmission(t.Context(), []string{cfRoot})
			facts := testpg.ForProject(pool)
			applied, handlers := asTheDaemon(t, ctx, facts, "gate-approved", intake.DispatchArtifact{Key: cfRoot, ArtifactID: "artifact-1",
				Kind: intake.DispatchArtifactApproved, Version: 1, Mark: record.EventMark{Seq: 4, At: reviewedAt}, Actor: alice},
				[]intake.Handler{admission.engine, admission})
			if _, err := intake.ApplyFact(ctx, facts, "dispatch", "gate-approved", applied,
				append(slices.Clone(handlers), &lateAdmission{t: t})...); err != nil {
				t.Fatal(err)
			}
			for pass := range 6 {
				owed, paid, last := admission.OwedPasses()
				ask, asked := admission.TakeRankAsk()
				if owed <= paid && !asked {
					break
				}
				id := fmt.Sprintf("after the gate %d", pass)
				if owed > paid {
					if _, err := intake.ApplyFact(ctx, facts, "owed-pass", id, intake.OwedPass{Since: last.Began}, admission); err != nil {
						t.Fatal(err)
					}
				}
				if asked {
					answer := buildTestRank(t, pool, admission, ask, record.PriorityFirst)
					if _, err := intake.ApplyFact(ctx, facts, "test-rank", id, intake.RankDecisionRead{Ask: ask, Answer: &answer}, admission); err != nil {
						t.Fatal(err)
					}
				}
			}
			root, told := issue(t, pool, cfRoot), len(childrenFirstNotices(t, pool, cfRoot))
			if (told == 1) != tc.waits || root.Phase != phase.Admitted {
				t.Fatalf("the root at its gate's opening, with an open child, stands at %s with %d children-first notices; want it at admitted, told to wait: %t",
					root.Phase, told, tc.waits)
			}
		})
	}
}

func TestOpenChildOnlyReleasesAParentSlotUnderPositionalAdmission(t *testing.T) {
	t.Parallel()
	bound := &dispatch.WorkflowPlan{ID: "default-parent", Source: "default", Tasks: []dispatch.WorkflowTask{
		{ID: "independent", Role: "implementer"},
		{ID: "delegate", Role: "implementer", ChildIssue: cfFirst},
		{ID: "dependent", Role: "tester", Needs: []string{"delegate"}},
	}}
	for _, tc := range []struct {
		name     string
		plan     *dispatch.WorkflowPlan
		children []dispatch.WorkflowChild
		err      error
		keeps    bool
	}{
		{name: "default plan with a bound open child", plan: bound, keeps: true,
			children: []dispatch.WorkflowChild{{TaskKey: "default/delegate", WorkflowIssueState: dispatch.WorkflowIssueState{
				Issue: cfFirst, Status: "in_progress", Open: true,
			}}}},
		{name: "default plan with an unbound open child", keeps: true, plan: &dispatch.WorkflowPlan{
			ID: "default-unbound", Source: "default", Tasks: []dispatch.WorkflowTask{{ID: "independent", Role: "implementer"}},
		}},
		{name: "owner plan with an unbound open child", keeps: true, plan: &dispatch.WorkflowPlan{
			ID: "owner-unbound", Source: "owner", Tasks: []dispatch.WorkflowTask{{ID: "independent", Role: "implementer"}},
		}},
		{name: "positional plan on the supported route", plan: &dispatch.WorkflowPlan{
			ID: "positional", Source: "owner", Tasks: []dispatch.WorkflowTask{{ID: "work"}},
		}},
		{name: "Dispatch without the workflow route", err: &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 2)
			seedSlotted(t, pool, cfRoot, "A")
			approved := 1
			seedGate(t, pool, record.DesignGate{Issue: cfRoot, ArtifactID: "parent-spec", LatestVersion: 1,
				ApprovedVersion: &approved, EverOpened: true})
			seedMirrorChild(t, pool, cfFirst, "in_progress", cfRoot)
			seedFixtureRank(t, pool, admission)

			var reads []string
			admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
				reads = append(reads, key)
				return dispatch.WorkflowSnapshot{
					Issue: cfRoot, Project: testProject, Revision: 7, Status: "in_progress", Open: true, Labeled: true,
					Plan: tc.plan, Children: tc.children, Admission: dispatch.WorkflowAdmission{Eligible: true},
				}, tc.err
			}, func(string) {})
			factsPool := testpg.ForProject(pool)
			ctx := admission.ReadTaskAdmission(t.Context(), []string{cfRoot})
			if _, err := intake.ApplyFact(ctx, factsPool, "test-child-wait", "parent workflow", intake.ControllerTick{}, admission); err != nil {
				t.Fatal(err)
			}
			if !tc.keeps {
				assertSlots(t, pool, nil)
				if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt == nil {
					t.Fatal("the positional child wait did not record its slot release")
				}
				return
			}

			want := []record.Slot{{Issue: cfRoot, Index: 0, AdmittedAt: fixedNow}}
			assertSlots(t, pool, want)
			ask, ok := admission.TakeRankAsk()
			if !ok || !slices.Contains(ask.Returned, cfRoot) {
				t.Fatalf("the independent parent was omitted from rank: present=%t ask=%+v", ok, ask)
			}
			answer := buildTestRank(t, pool, admission, ask, record.PriorityFirst)
			if _, err := intake.ApplyFact(t.Context(), factsPool, "test-child-wait", "rank without workflow",
				intake.RankDecisionRead{Ask: ask, Answer: &answer}, admission); err != nil {
				t.Fatal(err)
			}
			assertSlots(t, pool, want)
			if got := issue(t, pool, cfRoot); got.ReleasedForWaitAt != nil || got.WaitsOnChildren() {
				t.Fatalf("the open child took the independent parent's work after the rank answer: %+v", got)
			}
			if !slices.Equal(reads, []string{cfRoot}) {
				t.Fatalf("the facts made a further workflow read: %v", reads)
			}
		})
	}
}

func TestAParentBelowTheRootWaitsForItsOwnChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	const grandchild = "LEGION-4"
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
	seedMirrorChild(t, pool, grandchild, "backlog", cfFirst)

	openGate(t, pool, admission, "gate-approved")
	releaseChild(t, pool, admission, "release-first", cfFirst, cfRoot, 5)

	if got := issue(t, pool, cfFirst); got.Phase != phase.Admitted {
		t.Fatalf("the released child with an open child of its own = %#v, want it held at admitted", got)
	}
	assertSlots(t, pool, nil)
	told := childrenFirstNotices(t, pool, cfFirst)
	if len(told) != 1 || !strings.Contains(told[0].Reason, grandchild+" (backlog)") {
		t.Fatalf("the child's children-first notices = %+v, want one naming %s", told, grandchild)
	}

	moveChild(t, pool, admission, "icebox-grandchild", grandchild, cfFirst, "icebox", 6)
	if got := issue(t, pool, cfRoot); got.Phase != phase.Admitted {
		t.Fatalf("the root while its child works = %#v, want it still at admitted", got)
	}
}

func TestAListedChildHoldsItsParentAndAParkedOneDoesNot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	const parked = "LEGION-5"
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
	seedMirrorChild(t, pool, parked, "backlog", cfRoot)
	parent := cfRoot
	putIssue(t, pool, record.Issue{Key: parked, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: parked, Tree: cfRoot, Parent: &parent, Phase: phase.Admitted, Generation: 1,
		Status: "backlog", DispatchStatus: "backlog", Rank: "E", LastDispatchSeq: 1})

	openGate(t, pool, admission, "gate-approved")

	told := childrenFirstNotices(t, pool, cfRoot)
	if len(told) != 1 {
		t.Fatalf("children-first notices = %+v, want exactly one", told)
	}
	if strings.Contains(told[0].Reason, parked) {
		t.Fatalf("the children-first notice %q names the parked child %s, which holds nothing", told[0].Reason, parked)
	}
	if want := []record.BlockedIssue{{Issue: cfRoot, BlockedBy: []string{cfFirst}}}; !reflect.DeepEqual(blockedNow(t, pool, admission), want) {
		t.Fatalf("blocked = %#v, want %#v", blockedNow(t, pool, admission), want)
	}

}

// If this test fails because it is brittle, delete it.
func TestAChildBlockedByItsOwnParentIsNamedAsACycle(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot, cfRoot)

	openGate(t, pool, admission, "gate-approved")

	told := childrenFirstNotices(t, pool, cfRoot)
	if len(told) != 1 {
		t.Fatalf("children-first notices = %+v, want exactly one", told)
	}
	if want := workflow.ChildCycleReason(cfFirst, cfRoot); !strings.Contains(told[0].Reason, want) {
		t.Fatalf("the children-first notice %q does not say %q", told[0].Reason, want)
	}
	want := []record.BlockedIssue{{Issue: cfRoot, BlockedBy: []string{cfFirst}}, {Issue: cfFirst, BlockedBy: []string{cfRoot}, Cycle: cfRoot}}
	if got := blockedNow(t, pool, admission); !reflect.DeepEqual(got, want) {
		t.Fatalf("blocked = %#v, want the parent named with its open child and the child with the ancestor its link names, named as the cycle, %#v", got, want)
	}
	if got := issue(t, pool, cfRoot).Phase; got != phase.Admitted {
		t.Fatalf("the root of a cycle = %s, want it left waiting: breaking the link is a person's decision", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheChildrenFirstNoticeIsToldOncePerIssueAndGeneration(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := cfTree(t, pool, 3)
	seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)

	openGate(t, pool, admission, "gate-approved")
	for i, id := range []string{"tick-1", "tick-2", "tick-3"} {
		tick(t, pool, admission, id)
		if told := childrenFirstNotices(t, pool, cfRoot); len(told) != 1 {
			t.Fatalf("children-first notices after tick %d = %+v, want still exactly one", i+1, told)
		}
	}
	seedMirrorChild(t, pool, cfSecond, "backlog", cfRoot)
	tick(t, pool, admission, "tick-4")
	if told := childrenFirstNotices(t, pool, cfRoot); len(told) != 1 {
		t.Fatalf("children-first notices after a second child was filed = %+v, want still exactly one", told)
	}
	if want := []record.BlockedIssue{{Issue: cfRoot, BlockedBy: []string{cfFirst, cfSecond}}}; !reflect.DeepEqual(blockedNow(t, pool, admission), want) {
		t.Fatalf("blocked = %#v, want both children named, %#v", blockedNow(t, pool, admission), want)
	}

	var told bool
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if told, err = record.NewStore().TellChildrenFirst(context.Background(), tx, cfRoot, cfRoot, issue(t, pool, cfRoot).Generation+1, fixedNow); err != nil {
			t.Fatalf("mark the next generation told: %v", err)
		}
	})
	if !told {
		t.Fatalf("the next generation's mark was already taken, want each run told on its own")
	}

	const grandchild = "LEGION-4"
	seedMirrorChild(t, pool, grandchild, "backlog", cfFirst)
	releaseChild(t, pool, admission, "release-first", cfFirst, cfRoot, 9)
	if told := childrenFirstNotices(t, pool, cfFirst); len(told) != 1 {
		t.Fatalf("the sub-parent's children-first notices = %+v, want exactly one", told)
	}

	readmitted := issue(t, pool, cfRoot).Generation + 1
	if _, err := pool.Exec(context.Background(), "update issues set generation = $2, tree_generation = $2 where key = $1", cfRoot, int64(readmitted)); err != nil {
		t.Fatalf("open the tree's next run: %v", err)
	}
	tick(t, pool, admission, "tick-5")
	if told := childrenFirstNotices(t, pool, cfFirst); len(told) != 2 {
		t.Fatalf("the sub-parent's children-first notices after its tree's re-admission = %+v, want a second: this run's architect has not heard what holds it", told)
	}

	handedOver := issue(t, pool, cfFirst).Generation + 1
	if handedOver != readmitted {
		t.Fatalf("the handed-over sub-parent's run = %d and the tree it left is on %d, want the fixture's own premise: the two numbers collide", handedOver, readmitted)
	}
	if _, err := pool.Exec(context.Background(), "update issues set tree = key, generation = $2, tree_generation = $2, handed_over_from = $3 where key = $1",
		cfFirst, int64(handedOver), cfRoot); err != nil {
		t.Fatalf("hand the sub-parent over as a root of its own: %v", err)
	}
	seedGate(t, pool, record.DesignGate{Issue: cfFirst, ArtifactID: "artifact-2", LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	tick(t, pool, admission, "tick-6")
	if told := childrenFirstNotices(t, pool, cfFirst); len(told) != 3 {
		t.Fatalf("the children-first notices of the handed-over sub-parent = %+v, want a third: the run of its own tree is one no architect has been told of", told)
	}
}
