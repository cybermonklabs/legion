package admit

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tests of a kept request on a child in verifying (INFRA-3570, LEGION's ruling of 2026-12-19
// 09:17:15Z, asked for INFRA-6532's progress proof): the child stands in verifying in the workflow
// with no hold, in a tree that does not run, and a request for new work on it is kept as its row
// (workflow's KeepRequest), carried by no change, because its change is admission's to place
// (workflow's RequestInPlace). Two doors keep one: a version that adds a task to the plan in force
// (workflow's versionChange), and the controller's todo without the label (admit's
// strandedRequest), which main has as well. The tests run the tree again by the real path, a
// person's todo on the root and admission's promotion, and then the controller's tick through the
// daemon's whole chain (Handlers), and read what starts the child's next change. They live in admit
// because the tree's run again is admission's (readmit, returnOwedMembers).

// kcArtifact is the plan document of mnwChild.
const kcArtifact = "3b9d6f21-7c4e-4a85-b0d2-8e1f5a6c7d93"

// kcNoResult is check c-after of mnwChild's Verification document as the results read answers it
// at mnwMerged: no result yet. It holds the close and asks for no read again (readAgainSince).
func kcNoResult() dispatch.CheckBlock {
	return dispatch.CheckBlock{BlockID: "c-after", ArtifactID: "verification-" + mnwChild, When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: mnwMerged.SHA}},
		PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}}
}

// kcVerifying records mnwChild under mnwRoot, unlabelled, in verifying at generation 1 with
// mnwMerged as its merge, its plan the owner's version 1 of one task a (implementer, reviewer),
// done, and its checks read once after its entry: c-after has no result, so the close waits and no
// read again is due. With live set the root runs in implementing, holding a slot in its open tree;
// otherwise it is closed (mnwClosedRoot), lingering where lingers is set.
func kcVerifying(t *testing.T, pool *pgxpool.Pool, admission *Admission, live, lingers bool) {
	t.Helper()
	if live {
		seedSlottedInPhase(t, pool, testProject, mnwRoot, "A", phase.Implementing, func(root *record.Issue) { root.LastDispatchSeq = mnwSeq })
		putClaimRow(t, pool, mnwRoot, mnwRoot, "", claim.RoleArchitect, 1, "ready")
	} else {
		mnwClosedRoot(t, pool, lingers, false)
	}
	child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Verifying, "testing", 1)
	child.HandedOver = false
	putIssue(t, pool, child)
	mnwSnapshot(t, pool, mnwChild)
	version := record.PlanVersion{Issue: mnwChild, Generation: 1, Version: 1, ArtifactID: kcArtifact, Source: record.PlanSourceOwner,
		GivenBy: architectClaim(t, mnwRoot), GivenAt: fixedNow.Add(-48 * time.Hour)}
	a := record.PlanTask{Issue: mnwChild, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Fix the widget.", State: record.TaskDone,
		Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}
	steps := []record.PlanStep{
		{Issue: mnwChild, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: mnwChild, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
	}
	inTx(t, pool, func(tx pgx.Tx) {
		store := record.NewStore()
		if err := store.DeletePlan(context.Background(), tx, mnwChild, 1); err != nil {
			t.Fatalf("clear the plan of %s: %v", mnwChild, err)
		}
		if err := store.PutPlan(context.Background(), tx, version, []record.PlanTask{a}, steps); err != nil {
			t.Fatalf("record the plan of %s: %v", mnwChild, err)
		}
	})
	answer := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: mnwChild, VerificationArtifactID: "verification-" + mnwChild,
		Checks: []dispatch.CheckBlock{kcNoResult()}}}
	rcApply(t, pool, admission, "kc-entry-read", intake.CloseChecksRead{Issue: mnwChild, Generation: 1, ReadAt: fixedNow.Add(-time.Hour),
		Answer: &answer})
	if got := issue(t, pool, mnwChild); got.Phase != phase.Verifying || got.Generation != 1 || got.NextChange != 0 {
		t.Fatalf("%s after the read of its checks = %s at generation %d with change %d, want it waiting in verifying at generation 1",
			mnwChild, got.Phase, got.Generation, got.NextChange)
	}
}

// kcVersion is the owner's version 2 of mnwChild's plan at generation 1: it keeps a and adds w,
// which needs nothing.
func kcVersion(t *testing.T) intake.PlanGiven {
	t.Helper()
	return intake.PlanGiven{Issue: mnwChild, Generation: 1, GivenBy: architectClaim(t, mnwRoot), Plan: plan.Plan{ArtifactID: kcArtifact, Version: 2,
		Tasks: []plan.Task{
			{ID: "a", Text: "Fix the widget.", Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}},
			{ID: "w", Text: "Do w.", Steps: []plan.Step{{Role: "implementer"}}},
		}}}
}

// kcKeepByVersion applies kcVersion as register_plan's route does (applyOwnersCall).
func kcKeepByVersion(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	applyOwnersCall(t, pool, admission, "kc-version-2", kcVersion(t))
}

// kcKeepByTodo applies the controller's todo on mnwChild without the label.
func kcKeepByTodo(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	todo := mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "controller")
	todo.HandedOver = false
	mnwMoves(t, pool, admission, todo)
}

// kcKept fails the test unless mnwChild still waits in verifying at generation 1 with no change
// and holds one open request of role, carried by no change.
func kcKept(t *testing.T, pool *pgxpool.Pool, role claim.Role, when string) {
	t.Helper()
	got := issue(t, pool, mnwChild)
	requests := mnwRequests(t, pool, mnwChild)
	t.Logf("%s: %s in %s (%s) at generation %d, change %d; requests %+v; close reads %v", when, mnwChild, got.Phase, got.Status,
		got.Generation, got.NextChange, requests, kcCloseReads(t, pool))
	if got.Phase != phase.Verifying || got.Generation != 1 || got.NextChange != 0 {
		t.Fatalf("%s: %s = %s at generation %d with change %d, want it in verifying at generation 1 with no change", when, mnwChild,
			got.Phase, got.Generation, got.NextChange)
	}
	if len(requests) != 1 || requests[0].role != role || requests[0].carriedBy != 0 || requests[0].merged || requests[0].withdrawn != "" {
		t.Fatalf("%s: the requests of %s = %+v, want one open request of %s carried by no change", when, mnwChild, requests, role)
	}
}

// kcStarted fails the test unless mnwChild's next change opened at generation 2, the first, in
// mnwRoot's tree, carrying its one request of role.
func kcStarted(t *testing.T, pool *pgxpool.Pool, role claim.Role, when string) record.Issue {
	t.Helper()
	got := issue(t, pool, mnwChild)
	requests := mnwRequests(t, pool, mnwChild)
	t.Logf("%s: %s in %s (%s) at generation %d, change %d of %d; requests %+v; close reads %v", when, mnwChild, got.Phase, got.Status,
		got.Generation, got.NextChange, got.NextChanges, requests, kcCloseReads(t, pool))
	if got.Generation != 2 || got.NextChange != 2 || got.NextChanges != 1 || got.Tree != mnwRoot {
		t.Fatalf("%s: %s = %s at generation %d with change %d of %d in tree %s, want its first next change open at generation 2 in %s", when,
			mnwChild, got.Phase, got.Generation, got.NextChange, got.NextChanges, got.Tree, mnwRoot)
	}
	if len(requests) != 1 || requests[0].role != role || requests[0].carriedBy != 2 {
		t.Fatalf("%s: the requests of %s = %+v, want one of %s carried by generation 2", when, mnwChild, requests, role)
	}
	return got
}

// kcCarriedPlan fails the test unless mnwChild's plan at generation 2 holds a done and w in state
// at place: the plan in force carried into the change (workflow's carryVersion), w waiting at no
// place until the change's first step starts it there.
func kcCarriedPlan(t *testing.T, pool *pgxpool.Pool, state record.TaskState, place record.TaskPlace) {
	t.Helper()
	stored := storedPlanAt(t, pool, mnwChild, 2)
	a, okA := stored.TaskOf("a")
	w, okW := stored.TaskOf("w")
	t.Logf("the plan of %s at generation 2: a %s (held %t), w %s at %+v (held %t)", mnwChild, a.State, okA, w.State, w.Place, okW)
	if !okA || a.State != record.TaskDone || !okW || w.State != state || w.Place != place {
		t.Fatalf("the plan of %s at generation 2 holds a %s (%t) and w %s at %+v (%t), want a done and w %s at %+v", mnwChild, a.State, okA,
			w.State, w.Place, okW, state, place)
	}
}

// kcCloseReads is each close_read row of mnwChild in the outbox, as id@next_at. No runner runs in
// these tests, so every row a fact queued stands.
func kcCloseReads(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, next_at from outbox where issue = $1 and kind = 'close_read' order by id`, mnwChild)
	if err != nil {
		t.Fatalf("read the close reads of %s: %v", mnwChild, err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var id int64
		var next time.Time
		if err := rows.Scan(&id, &next); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%d@%s", id, next.UTC().Format(time.RFC3339)))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return got
}

// kcTree is whether mnwRoot's tree is live (record.TreeLive) and whether its root lingers
// (record.TreeLingers), the two answers RequestInPlace and the judge's start read.
func kcTree(t *testing.T, pool *pgxpool.Pool, admission *Admission) (live, lingers bool) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		store := record.NewStore()
		root, err := store.Issue(context.Background(), tx, mnwRoot)
		if err != nil || root == nil {
			t.Fatalf("read %s: %v (%v)", mnwRoot, root, err)
		}
		if live, err = record.TreeLive(context.Background(), store, tx, *root, admission.engine.GatedSteps()); err != nil {
			t.Fatalf("read whether the tree of %s is live: %v", mnwRoot, err)
		}
		lingers = root.Lingers()
	})
	return live, lingers
}

// kcTreeRunsAgain runs mnwRoot's tree again by the real path: a person's todo on the closed root
// re-admits it (admit's readmit), and admission's pass on a tick that runs no workflow handler
// (engineStub) promotes it, which opens its tree and brings its members back (returnOwedMembers:
// startMidPhaseMembers and reenterStrandedChildren). So the only workflow code that runs is what
// the todo and the promotion call. It fails unless the root then stands at generation 2 in a live
// tree that does not linger.
func kcTreeRunsAgain(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))
	tick(t, pool, admission, "kc-promotion")
	root := issue(t, pool, mnwRoot)
	live, lingers := kcTree(t, pool, admission)
	t.Logf("the tree run again: %s in %s (%s) at generation %d, members owed %t; live %t, lingers %t", mnwRoot, root.Phase, root.Status,
		root.Generation, root.MembersOwed, live, lingers)
	if root.Generation != 2 || !live || lingers || root.MembersOwed {
		t.Fatalf("%s after its todo and the pass = generation %d, members owed %t; tree live %t, lingers %t; want it re-admitted and promoted, its tree live",
			mnwRoot, root.Generation, root.MembersOwed, live, lingers)
	}
}

// kcTick is the controller's tick through the daemon's whole chain (Handlers): the workflow's status
// repair, which judges each issue whose checks decide what happens next (judgeEachOnChecks), and
// admission's pass.
func kcTick(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "controller", id, intake.ControllerTick{},
		Handlers(record.NewStore(), testProject, admission.engine, admission)...); err != nil {
		t.Fatalf("ApplyFact %s: %v", id, err)
	}
}

// A kept request on a child in verifying starts nothing when the child's tree runs again, and the
// controller's next tick starts the child's change in place carrying it. Each door that keeps one
// is read: a version that adds task w (workflow's versionChange, under a closed root that does not
// linger, since a lingering root refuses the version), and the controller's todo without the label
// (admit's strandedRequest, which main has too), under a lingering root and under a closed root
// that does not linger. A person's todo re-admits the root and admission's promotion opens its tree
// (kcTreeRunsAgain): the child still waits in verifying with its request carried by no change, and
// no read of its checks is queued, because neither the re-admission nor the promotion reaches the
// judge of its close (judgeClose, startChangeIfDue). The controller's tick then judges the child
// (judgeEachOnChecks), whose start of the change finds the tree no longer lingering: the change opens
// at generation 2 carrying the request, and the tick's read of the checks stands queued. The same
// tick's admission pass promotes the child into its first phase, and the version's change, whose
// plan carries a done and w, starts w at its first step, its join queued at generation 2.
func TestAKeptChildRequestStartsAtTheTickAfterItsTreeRunsAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lingers bool
		keep    func(*testing.T, *pgxpool.Pool, *Admission)
		role    claim.Role
		version bool
	}{
		{name: "a version, its root closed and not lingering", keep: kcKeepByVersion, role: claim.RoleArchitect, version: true},
		{name: "the controller's todo, its root lingering", lingers: true, keep: kcKeepByTodo, role: claim.RoleController},
		{name: "the controller's todo, its root closed and not lingering", keep: kcKeepByTodo, role: claim.RoleController},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 4)
			kcVerifying(t, pool, admission, false, tc.lingers)
			if live, lingers := kcTree(t, pool, admission); live || lingers != tc.lingers {
				t.Fatalf("the tree of %s is live %t, lingers %t; want it not live, lingering %t", mnwRoot, live, lingers, tc.lingers)
			}
			tc.keep(t, pool, admission)
			kcKept(t, pool, tc.role, "after the keep")
			before := kcCloseReads(t, pool)

			kcTreeRunsAgain(t, pool, admission)
			kcKept(t, pool, tc.role, "after the tree runs again")
			if after := kcCloseReads(t, pool); len(after) != len(before) {
				t.Fatalf("close reads of %s after the tree runs again = %v, want %v: nothing of the tree's run asks for one", mnwChild, after, before)
			}

			kcTick(t, pool, admission, "kc-tick")
			kcStarted(t, pool, tc.role, "after the controller's tick")
			if after := kcCloseReads(t, pool); len(after) != len(before)+1 {
				t.Fatalf("close reads of %s after the tick = %v, want the tick's one beside %v", mnwChild, after, before)
			}
			if !tc.version {
				return
			}
			kcCarriedPlan(t, pool, record.TaskRunning, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
			var joins []record.TaskBranch
			for _, row := range effects(t, pool) {
				if join, ok := row.payload.(record.TaskBranch); ok && row.issue == mnwChild && join.Task == "w" {
					joins = append(joins, join)
				}
			}
			t.Logf("the joins of w: %+v", joins)
			if len(joins) != 1 || joins[0].Generation != 2 {
				t.Fatalf("the joins of w = %+v, want one queued at generation 2: w's start at its first step waits for it", joins)
			}
		})
	}
}

// What the controller's tick does to a kept request on a child in verifying before its tree runs
// again. Under a lingering root (the controller's todo) the tick's judge records the request as a
// reason and starts nothing (startChangeIfDue's TreeLingers), and only queues the read of the
// checks. Under a closed root that does not linger (a version) the same judge starts the change in
// place at once, though the tree is still not live: the judge asks only whether the tree lingers.
func TestAKeptChildRequestAtTheTickBeforeItsTreeRuns(t *testing.T) {
	t.Parallel()
	t.Run("the controller's todo, its root lingering", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		kcVerifying(t, pool, admission, false, true)
		kcKeepByTodo(t, pool, admission)
		kcKept(t, pool, claim.RoleController, "after the keep")
		before := kcCloseReads(t, pool)
		kcTick(t, pool, admission, "kc-tick")
		kcKept(t, pool, claim.RoleController, "after the tick in the lingering tree")
		if after := kcCloseReads(t, pool); len(after) != len(before)+1 {
			t.Fatalf("close reads of %s after the tick = %v, want the tick's one beside %v", mnwChild, after, before)
		}
	})
	t.Run("a version, its root closed and not lingering", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		kcVerifying(t, pool, admission, false, false)
		kcKeepByVersion(t, pool, admission)
		kcKept(t, pool, claim.RoleArchitect, "after the keep")
		kcTick(t, pool, admission, "kc-tick")
		kcStarted(t, pool, claim.RoleArchitect, "after the tick in the tree that does not run")
		kcCarriedPlan(t, pool, record.TaskWaiting, record.TaskPlace{})
		if live, lingers := kcTree(t, pool, admission); live || lingers {
			t.Fatalf("the tree of %s after the tick is live %t, lingers %t; want it still not live and not lingering", mnwRoot, live, lingers)
		}
	})
}

// A version over a child in verifying whose root lingers is refused (versionRefusal's
// TreeLingers): neither a parked nor a closed root's tree keeps a version's request, so the
// version's keep needs a root that neither runs nor lingers. Nothing is kept and the plan in force
// stays version 1.
func TestAVersionOverAChildOfALingeringTreeIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	kcVerifying(t, pool, admission, false, true)
	result, err := applyRankedFact(t, context.Background(), pool, "api", "kc-version-2", asRead(t, pool, kcVersion(t)), admission.engine, admission)
	if err != nil {
		t.Fatalf("apply the version: %v", err)
	}
	t.Logf("the version over %s in a lingering tree: %+v", mnwChild, result.Refusal)
	if result.Refusal == nil {
		t.Fatalf("the version over %s in a lingering tree was taken, want it refused", mnwChild)
	}
	if requests := mnwRequests(t, pool, mnwChild); len(requests) != 0 {
		t.Fatalf("the requests of %s after the refused version = %+v, want none", mnwChild, requests)
	}
	if stored := storedPlanAt(t, pool, mnwChild, 1); stored == nil || stored.Version.Version != 1 {
		t.Fatalf("the plan of %s after the refused version = %+v, want version 1", mnwChild, stored)
	}
}

// The control of the kept cases: the same child whose tree runs keeps no request. Its root runs in
// implementing, so its change starts in place at once (RequestInPlace): the version's change opens
// at generation 2 carrying the version's request and the plan with w waiting, and the controller's
// todo opens it carrying the controller's request (workflow's requestDoor).
func TestAChildInVerifyingWhoseTreeRunsKeepsNoRequest(t *testing.T) {
	t.Parallel()
	t.Run("a version", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		kcVerifying(t, pool, admission, true, false)
		kcKeepByVersion(t, pool, admission)
		kcStarted(t, pool, claim.RoleArchitect, "after the version in the running tree")
		kcCarriedPlan(t, pool, record.TaskWaiting, record.TaskPlace{})
	})
	t.Run("the controller's todo", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		kcVerifying(t, pool, admission, true, false)
		kcKeepByTodo(t, pool, admission)
		kcStarted(t, pool, claim.RoleController, "after the todo in the running tree")
	})
}
