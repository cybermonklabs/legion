package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// declaringPlan puts version of the plan of issue at generation with one waiting task of each of
// tasks, each with its own block id, as the plan that declares sub-workflows by them.
func declaringPlan(t *testing.T, tx pgx.Tx, issue string, generation uint64, version int, tasks ...string) {
	t.Helper()
	v := PlanVersion{Issue: issue, Generation: generation, Version: version, ArtifactID: planAuthor, Source: PlanSourceOwner,
		GivenBy: planOwner, GivenAt: planGivenAt}
	rows := make([]PlanTask, len(tasks))
	for i, task := range tasks {
		rows[i] = PlanTask{Issue: issue, Generation: generation, Task: task, BlockID: "block-" + task, PlanVersion: version,
			BlockText: "Deliver the work of the child.", State: TaskWaiting}
	}
	putPlan(t, tx, v, rows, nil)
}

// A binding stands while the declaring issue's current generation holds the declaring task: the
// read gives it with that task's block id, by child, and with the binding of each issue above it,
// so Supplier walks a nested child to the issue whose run holds the allocation. A version that
// leaves a binding out takes it away, a generation that moves on without the plan leaves it out of
// force, a carry brings it along, and a removed task takes its binding with it.
//
// The faults it catches: a read that gives only the asked child (its control: the read without its
// recursive arm, under which the nested child's supplier is the child, not the root), a read that
// ignores the generation (its control: the read without the join on issues, under which the binding
// of generation 3 stands at generation 4), a write that keeps a binding the version leaves out (its
// control: PutSubWorkflows without its delete), and a carry that leaves the binding behind (its
// control: CarryPlan without its update of sub_workflows).
func TestASubWorkflowBindingStandsWithTheTaskThatDeclaresIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	root, child, grandchild, other := issueFixture("LEGION-500"), issueFixture("LEGION-501"), issueFixture("LEGION-502"), issueFixture("LEGION-503")
	for _, member := range []*Issue{&child, &grandchild, &other} {
		member.Tree = root.Key
	}
	child.Parent, grandchild.Parent, other.Parent = &root.Key, &child.Key, &root.Key
	gen := root.Generation
	declared := SubWorkflow{Child: child.Key, Issue: root.Key, Generation: gen, Task: "f", BlockID: "block-f", Owner: "architect"}
	nested := SubWorkflow{Child: grandchild.Key, Issue: child.Key, Generation: child.Generation, Task: "g", BlockID: "block-g", Owner: "architect"}
	bindings := func(tx pgx.Tx, of ...Issue) map[string]SubWorkflow {
		t.Helper()
		got, err := records.SubWorkflows(ctx, tx, of)
		must(t, err)
		return got
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{root, child, grandchild, other} {
			must(t, writeIssue(ctx, tx, records, issue))
		}
		declaringPlan(t, tx, root.Key, gen, 1, "f", "h")
		declaringPlan(t, tx, child.Key, child.Generation, 1, "g")
		must(t, records.PutSubWorkflows(ctx, tx, root.Key, gen, []SubWorkflow{
			{Child: child.Key, Issue: root.Key, Generation: gen, Task: "f", Owner: "architect"},
			{Child: other.Key, Issue: root.Key, Generation: gen, Task: "h", Owner: "architect"},
		}))
		must(t, records.PutSubWorkflows(ctx, tx, child.Key, child.Generation, []SubWorkflow{
			{Child: grandchild.Key, Issue: child.Key, Generation: child.Generation, Task: "g", Owner: "architect"},
		}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		got := bindings(tx, grandchild)
		if want := map[string]SubWorkflow{grandchild.Key: nested, child.Key: declared}; !reflect.DeepEqual(got, want) {
			t.Fatalf("SubWorkflows(%s) = %+v, want its binding and the binding of the child that declares it: %+v", grandchild.Key, got, want)
		}
		if supplier := Supplier(got, grandchild.Key); supplier != root.Key {
			t.Fatalf("Supplier(%s) = %s, want %s, whose run holds the allocation", grandchild.Key, supplier, root.Key)
		}
		if got := bindings(tx, root); got != nil {
			t.Fatalf("SubWorkflows(%s) = %+v, want none: no task binds the root", root.Key, got)
		}
		of, bound, err := records.SubWorkflowOf(ctx, tx, child.Key)
		must(t, err)
		if !bound || of != declared {
			t.Fatalf("SubWorkflowOf(%s) = %+v, %t, want %+v", child.Key, of, bound, declared)
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutSubWorkflows(ctx, tx, root.Key, gen, []SubWorkflow{
			{Child: child.Key, Issue: root.Key, Generation: gen, Task: "f", Owner: "architect"},
		}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got := bindings(tx, other); got != nil {
			t.Fatalf("SubWorkflows(%s) after a version that leaves its binding out = %+v, want none", other.Key, got)
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		root.Generation = gen + 1
		must(t, writeIssue(ctx, tx, records, root))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got := bindings(tx, child); got != nil {
			t.Fatalf("SubWorkflows(%s) once %s moved to generation %d with no plan = %+v, want none", child.Key, root.Key, gen+1, got)
		}
	})

	inTx(t, st, func(tx pgx.Tx) { must(t, records.CarryPlan(ctx, tx, root.Key, gen, gen+1, false)) })
	carried := declared
	carried.Generation = gen + 1
	inTx(t, st, func(tx pgx.Tx) {
		if got, want := bindings(tx, child), map[string]SubWorkflow{child.Key: carried}; !reflect.DeepEqual(got, want) {
			t.Fatalf("SubWorkflows(%s) after the plan was carried = %+v, want %+v", child.Key, got, want)
		}
	})

	inTx(t, st, func(tx pgx.Tx) { must(t, records.DeleteTasks(ctx, tx, root.Key, gen+1, []string{"f"})) })
	inTx(t, st, func(tx pgx.Tx) {
		if _, bound, err := records.SubWorkflowOf(ctx, tx, child.Key); err != nil || bound {
			t.Fatalf("SubWorkflowOf(%s) after its task was removed = bound %t, %v, want unbound", child.Key, bound, err)
		}
	})
}

// Supplier walks a binding to the declaring issue until an issue no binding names, and stops at an
// issue it has met, so a chain that loops answers an issue of the loop rather than running on. Its
// control: Supplier without its seen set does not return for the loop.
func TestSupplierWalksBindingsToTheIssueThatHoldsTheAllocation(t *testing.T) {
	t.Parallel()
	chain := map[string]SubWorkflow{"C": {Child: "C", Issue: "B"}, "B": {Child: "B", Issue: "A"}}
	for _, tc := range []struct{ issue, want string }{{"C", "A"}, {"B", "A"}, {"A", "A"}, {"Z", "Z"}} {
		if got := Supplier(chain, tc.issue); got != tc.want {
			t.Errorf("Supplier(%s) = %s, want %s", tc.issue, got, tc.want)
		}
	}
	loop := map[string]SubWorkflow{"X": {Child: "X", Issue: "Y"}, "Y": {Child: "Y", Issue: "X"}}
	if got := Supplier(loop, "X"); got != "Y" {
		t.Errorf("Supplier(X) over a loop = %s, want Y, the last issue before X comes again", got)
	}
}
