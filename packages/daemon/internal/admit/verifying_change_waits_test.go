package admit

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAVerifyingRootsRequestCarriesThePlan(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	root := mnwIssue(mnwRoot, mnwRoot, nil, phase.Verifying, "done", 1)
	root.OwnState, root.LingerUntil = record.IssueVerifying, new(fixedNow.Add(30*time.Minute))
	putIssue(t, pool, root)
	mnwSnapshot(t, pool, mnwRoot)
	mnwGate(t, pool, mnwRoot)
	seedLifecycle(t, pool, mnwRoot)
	records := record.NewStore()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		version := record.PlanVersion{Issue: mnwRoot, Generation: 1, Version: 2, ArtifactID: "plan-" + mnwRoot, Source: record.PlanSourceOwner,
			GivenBy: architectToken(t, mnwRoot), GivenAt: fixedNow.Add(-time.Hour)}
		tasks := []record.PlanTask{
			{Issue: mnwRoot, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Fix the widget.", State: record.TaskDone, Place: place},
			{Issue: mnwRoot, Generation: 1, Task: "x", PlanVersion: 2, BlockText: "Do x.", Needs: []string{"a"}, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: mnwRoot, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: mnwRoot, Generation: 1, Task: "x", Position: 1, Role: "implementer", Type: "implementation"},
		}
		if err := records.DeletePlan(ctx, tx, mnwRoot, 1); err != nil {
			t.Fatalf("clear the seeded plan of %s: %v", mnwRoot, err)
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", mnwRoot, err)
		}
	})

	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "person"))

	got := issue(t, pool, mnwRoot)
	if got.Generation != 2 || got.NextChange != 2 || got.Tree != mnwRoot {
		t.Fatalf("%s after the request stands at generation %d with change %d in tree %s; want its change at 2 in its own tree",
			mnwRoot, got.Generation, got.NextChange, got.Tree)
	}
	var carried *record.StoredPlan
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if carried, err = records.Plan(context.Background(), tx, mnwRoot, 2); err != nil {
			t.Fatalf("read the plan of %s at 2: %v", mnwRoot, err)
		}
	})
	x, ok := carried.TaskOf("x")
	a, _ := carried.TaskOf("a")
	if !ok || x.State != record.TaskWaiting && x.State != record.TaskRunning || a.State != record.TaskDone || !a.EndedUnmerged {
		t.Errorf("the change of %s holds a %s (carried unmerged %t) and x %s (held %t); want the version's plan carried: a done and marked, x waiting or started",
			mnwRoot, a.State, a.EndedUnmerged, x.State, ok)
	}
}

func TestAVerifyingOrphansChangeTellsItsNewOwnerOfThePlanItDidNotTake(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	root := mnwIssue(mnwRoot, mnwRoot, nil, phase.Done, "backlog", 1)
	root.LingerUntil = new(fixedNow.Add(30 * time.Minute))
	putIssue(t, pool, root)
	mnwGate(t, pool, mnwRoot)
	seedLifecycle(t, pool, mnwRoot)
	child := mnwIssue(mnwChild, mnwRoot, new(mnwRoot), phase.Verifying, "done", 1)
	child.HandedOver, child.OwnState = false, record.IssueVerifying
	putIssue(t, pool, child)
	mnwSnapshot(t, pool, mnwChild)
	records := record.NewStore()
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	giver := architectToken(t, mnwRoot)
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		version := record.PlanVersion{Issue: mnwChild, Generation: 1, Version: 2, ArtifactID: "plan-" + mnwChild, Source: record.PlanSourceOwner,
			GivenBy: giver, GivenAt: fixedNow.Add(-time.Hour)}
		tasks := []record.PlanTask{
			{Issue: mnwChild, Generation: 1, Task: "a", PlanVersion: 2, BlockText: "Fix the widget.", State: record.TaskDone, Place: place},
			{Issue: mnwChild, Generation: 1, Task: "x", PlanVersion: 2, BlockText: "Do x.", Needs: []string{"a"}, State: record.TaskWaiting},
		}
		steps := []record.PlanStep{
			{Issue: mnwChild, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: mnwChild, Generation: 1, Task: "x", Position: 1, Role: "implementer", Type: "implementation"},
		}
		if err := records.DeletePlan(ctx, tx, mnwChild, 1); err != nil {
			t.Fatalf("clear the seeded plan of %s: %v", mnwChild, err)
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			t.Fatalf("seed the plan of %s: %v", mnwChild, err)
		}
	})

	mnwMoves(t, pool, admission, mnwMove(mnwChild, mnwRoot, "todo", mnwSeq+1, "person"))

	got := issue(t, pool, mnwChild)
	if got.Generation != 2 || got.NextChange != 2 || got.Tree != mnwChild {
		t.Fatalf("%s after the request stands at generation %d with change %d in tree %s; want its change at 2 in a tree of its own",
			mnwChild, got.Generation, got.NextChange, got.Tree)
	}
	named := "version 2 of document plan-" + mnwChild + ", given by " + string(giver)
	told := planNotTaken(t, pool, mnwChild)
	if len(told) != 1 || !strings.Contains(told[0], "took no plan of an earlier owner: "+named+".") ||
		!strings.Contains(told[0], "give it again with register_plan as your own.") {
		t.Errorf("the plan-not-taken notices of %s = %q; want one that names %s and asks its new owner to give it again", mnwChild, told, named)
	}
	var current *record.StoredPlan
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if current, err = records.Plan(context.Background(), tx, mnwChild, 2); err != nil {
			t.Fatalf("read the plan of %s at 2: %v", mnwChild, err)
		}
	})
	if x, ok := current.TaskOf("x"); ok && x.Place.Started() {
		t.Errorf("x of %s stands at %+v at generation 2; want it not started under the earlier owner's plan", mnwChild, x.Place)
	}
}
