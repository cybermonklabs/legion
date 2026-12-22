package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Omitting the binding update from CarryPlan strands the old generation's binding;
// a read of the unrelated child checks that the fixture does not give every child a binding.
func TestASubWorkflowBindingStandsWithTheTaskThatDeclaresIt(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	root, child := issueFixture("LEGION-500"), issueFixture("LEGION-501")
	const view, unrelated = "LEGION-502", "LEGION-503"
	gen := root.Generation
	heads := map[string]string{"acme/widgets": "1111111111111111111111111111111111111111", "acme/tools": "2222222222222222222222222222222222222222"}
	fence := map[string]SubWorkflowTaskFence{"work": {Place: StepPlace{Task: "work", Kind: PlaceStep, Place: 1},
		Starts: 2, PassedHead: heads["acme/widgets"]}}
	binding := SubWorkflow{Child: child.Key, Issue: root.Key, Generation: gen, Task: "f", BlockID: "block-f", Owner: "builder"}
	viewBinding := SubWorkflow{Child: view, Issue: root.Key, Generation: gen, Task: "g", BlockID: "block-g", Owner: "builder", View: true, Revision: 42}
	read := func(tx pgx.Tx, key string, want SubWorkflow) {
		t.Helper()
		got, bound, err := records.SubWorkflowOf(ctx, tx, key)
		must(t, err)
		if bound != (want.Child != "") || !reflect.DeepEqual(got, want) {
			t.Errorf("binding of %s = %+v, found %t; want %+v", key, got, bound, want)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, root))
		must(t, writeIssue(ctx, tx, records, child))
		v := PlanVersion{Issue: root.Key, Generation: gen, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, []PlanTask{
			{Issue: root.Key, Generation: gen, Task: "f", BlockID: "block-f", Owner: "builder", PlanVersion: 1, State: TaskWaiting},
			{Issue: root.Key, Generation: gen, Task: "g", BlockID: "block-g", Owner: "builder", PlanVersion: 1, State: TaskWaiting},
			{Issue: root.Key, Generation: gen, Task: "needs-f", Needs: []string{"f"}, PlanVersion: 1, State: TaskWaiting},
		}, nil)
		v.Issue, v.Generation, v.Version = child.Key, child.Generation, 7
		putPlan(t, tx, v, []PlanTask{{Issue: child.Key, Generation: child.Generation, Task: "work", PlanVersion: 7, State: TaskWaiting}}, nil)
		must(t, records.PutSubWorkflows(ctx, tx, root.Key, gen, []SubWorkflow{binding}))
		read(tx, child.Key, binding)
		read(tx, unrelated, SubWorkflow{})
		must(t, records.PutSubWorkflowBinding(ctx, tx, root.Key, gen, "g", view, 42))
		must(t, records.PutSubWorkflowBinding(ctx, tx, root.Key, gen, "g", view, 31))
		gotView, found, err := records.SubWorkflowForTask(ctx, tx, root.Key, gen, "g")
		if err != nil || !found || !reflect.DeepEqual(gotView, viewBinding) {
			t.Errorf("view by declaring task = %+v, %t, %v; want %+v", gotView, found, err, viewBinding)
		}
		changed, err := records.PutSubWorkflowReport(ctx, tx, child.Key, child.Generation, 7, heads, fence, nil)
		must(t, err)
		if changed {
			t.Error("recorded a report before the reference started")
		}
		must(t, records.MarkSubWorkflowStarted(ctx, tx, child.Key))
		for _, want := range []bool{true, false} {
			changed, err := records.PutSubWorkflowReport(ctx, tx, child.Key, child.Generation, 7, heads, fence, nil)
			must(t, err)
			if changed != want {
				t.Errorf("report changed = %t, want %t", changed, want)
			}
		}
		must(t, records.PutSubWorkflows(ctx, tx, root.Key, gen, []SubWorkflow{binding}))
		binding.Started, binding.ReportedGeneration, binding.ReportedVersion, binding.ReportedHeads = true, child.Generation, 7, heads
		binding.ReportedTasks = fence
		binding.ReportCurrent, binding.ReportRevision = true, 1
		read(tx, child.Key, binding)
		read(tx, view, viewBinding)
		stored, err := records.Plan(ctx, tx, root.Key, gen)
		must(t, err)
		inputs, ready := stored.JoinInputs("needs-f")
		wantInputs := map[string]string{"sub-workflow:f:acme/widgets": heads["acme/widgets"], "sub-workflow:f:acme/tools": heads["acme/tools"]}
		if !ready || !reflect.DeepEqual(inputs, wantInputs) {
			t.Errorf("join inputs = %v, ready %t; want %v from the child report", inputs, ready, wantInputs)
		}
		v.Version = 8
		putPlan(t, tx, v, []PlanTask{{Issue: child.Key, Generation: child.Generation, Task: "work", PlanVersion: 8, State: TaskWaiting}}, nil)
		stored, err = records.Plan(ctx, tx, root.Key, gen)
		must(t, err)
		if stale, ready := stored.JoinInputs("needs-f"); ready {
			t.Errorf("join used stale inputs from child plan version 7: %v", stale)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		root.Generation++
		must(t, writeIssue(ctx, tx, records, root))
		read(tx, child.Key, SubWorkflow{})
		must(t, records.CarryPlan(ctx, tx, root.Key, gen, root.Generation, false))
		binding.Generation, viewBinding.Generation = root.Generation, root.Generation
		read(tx, child.Key, binding)
		read(tx, view, viewBinding)
		must(t, records.PutSubWorkflows(ctx, tx, root.Key, root.Generation, nil))
		read(tx, child.Key, SubWorkflow{})
		read(tx, view, viewBinding)
		must(t, records.DeleteTasks(ctx, tx, root.Key, root.Generation, []string{"g"}))
		read(tx, view, SubWorkflow{})
	})
}

// A same-head return changes the nested report's revision, not its stored
// heads. Requiring only equal heads would keep the outer report usable.
func TestANestedReportInvalidationFencesTheOuterJoin(t *testing.T) {
	t.Parallel()
	ctx, records, st := context.Background(), NewStore(), migratedStore(t)
	parent, child, grandchild := issueFixture("LEGION-510"), issueFixture("LEGION-511"), issueFixture("LEGION-512")
	heads := map[string]string{"acme/widgets": "1111111111111111111111111111111111111111"}
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{parent, child, grandchild} {
			must(t, writeIssue(ctx, tx, records, issue))
			v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
				ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
			tasks := []PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "part", BlockID: "part-block",
				Owner: "builder", PlanVersion: 1, State: TaskWaiting}}
			if issue.Key == parent.Key {
				tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "needs-part",
					PlanVersion: 1, State: TaskWaiting, Needs: []string{"part"}})
			}
			putPlan(t, tx, v, tasks, nil)
		}
		for _, b := range []SubWorkflow{
			{Issue: parent.Key, Generation: parent.Generation, Task: "part", Child: child.Key, Owner: "builder"},
			{Issue: child.Key, Generation: child.Generation, Task: "part", Child: grandchild.Key, Owner: "builder"},
		} {
			must(t, records.PutSubWorkflows(ctx, tx, b.Issue, b.Generation, []SubWorkflow{b}))
			must(t, records.MarkSubWorkflowStarted(ctx, tx, b.Child))
		}
		takeReport := func(issue Issue, fence map[string]SubWorkflowTaskFence, nested map[string]SubWorkflowNestedFence) {
			t.Helper()
			changed, err := records.PutSubWorkflowReport(ctx, tx, issue.Key, issue.Generation, 1, heads, fence, nested)
			must(t, err)
			if !changed {
				t.Fatalf("the report of %s did not take a new revision", issue.Key)
			}
		}
		attempt := SubWorkflowTaskFence{Place: StepPlace{Task: "part", Kind: PlaceStep, Place: 1}, Starts: 1, PassedHead: heads["acme/widgets"]}
		takeReport(grandchild, map[string]SubWorkflowTaskFence{"part": attempt}, nil)
		takeReport(child, nil, map[string]SubWorkflowNestedFence{"part": {Child: grandchild.Key, ReportRevision: 1}})
		ready := func(want bool) {
			t.Helper()
			stored, err := records.Plan(ctx, tx, parent.Key, parent.Generation)
			must(t, err)
			inputs, got := stored.JoinInputs("needs-part")
			if got != want || got && inputs["sub-workflow:part:acme/widgets"] != heads["acme/widgets"] {
				t.Fatalf("outer join readiness = %t, inputs %v; want readiness %t", got, inputs, want)
			}
		}
		ready(true)
		for _, want := range []bool{true, false} {
			raised, err := records.InvalidateSubWorkflowReport(ctx, tx, grandchild.Key)
			must(t, err)
			if raised != want {
				t.Fatalf("invalidation raised revision %t, want %t", raised, want)
			}
		}
		ready(false)
		attempt.Starts++
		takeReport(grandchild, map[string]SubWorkflowTaskFence{"part": attempt}, nil)
		ready(false)
		takeReport(child, nil, map[string]SubWorkflowNestedFence{"part": {Child: grandchild.Key, ReportRevision: 3}})
		ready(true)
	})
}

func TestAnEmptyNestedReportDoesNotWaitForAReferenceMerge(t *testing.T) {
	t.Parallel()
	ctx, records, st := t.Context(), NewStore(), migratedStore(t)
	parent, child, grandchild := issueFixture("LEGION-520"), issueFixture("LEGION-521"), issueFixture("LEGION-522")
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range []Issue{parent, child, grandchild} {
			must(t, writeIssue(ctx, tx, records, issue))
			v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
				ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
			var tasks []PlanTask
			if issue.Key != grandchild.Key {
				tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "part", BlockID: "part-block",
					Owner: "builder", PlanVersion: 1, State: TaskWaiting, Merges: issue.Key == parent.Key})
			}
			if issue.Key == parent.Key {
				tasks = append(tasks, PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "uses-part", Needs: []string{"part"},
					PlanVersion: 1, State: TaskWaiting})
			}
			putPlan(t, tx, v, tasks, nil)
		}
		for _, b := range []SubWorkflow{
			{Issue: parent.Key, Generation: parent.Generation, Task: "part", Child: child.Key, Owner: "builder"},
			{Issue: child.Key, Generation: child.Generation, Task: "part", Child: grandchild.Key, Owner: "builder"},
		} {
			must(t, records.PutSubWorkflows(ctx, tx, b.Issue, b.Generation, []SubWorkflow{b}))
			must(t, records.MarkSubWorkflowStarted(ctx, tx, b.Child))
		}
		assertReady := func(want bool) {
			t.Helper()
			stored, err := records.Plan(ctx, tx, parent.Key, parent.Generation)
			must(t, err)
			bindings, err := TaskBindings(ctx, tx, records, stored)
			must(t, err)
			inputs, joinReady := stored.JoinInputs("uses-part")
			if got := TaskWorkReady(stored, "part", bindings); got != want || joinReady != want || len(inputs) != 0 {
				t.Errorf("reference ready=%t, join ready=%t with %v; want ready=%t and no head", got, joinReady, inputs, want)
			}
		}
		assertReady(false)
		changed, err := records.PutSubWorkflowReport(ctx, tx, grandchild.Key, grandchild.Generation, 1, nil, nil, nil)
		must(t, err)
		if !changed {
			t.Fatal("the grandchild did not report no work")
		}
		changed, err = records.PutSubWorkflowReport(ctx, tx, child.Key, child.Generation, 1, nil, nil,
			map[string]SubWorkflowNestedFence{"part": {Child: grandchild.Key, ReportRevision: 1}})
		must(t, err)
		if !changed {
			t.Fatal("the child did not report the grandchild's revision")
		}
		assertReady(true)
		_, err = records.InvalidateSubWorkflowReport(ctx, tx, grandchild.Key)
		must(t, err)
		assertReady(false)
	})
}

// A second delivery must not replace the first merge evidence; an unrelated
// child's lookup must remain empty even after a merge is stored.
func TestSubWorkflowMergeKeepsSourceAndResultingHeads(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := context.Background(), NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		m := SubWorkflowMerge{Child: "LEGION-501", Generation: 3, Repo: "acme/widgets", Number: 41,
			Head: "1111111111111111111111111111111111111111", MergeCommit: "2222222222222222222222222222222222222222",
			RequiredHeads: map[string]string{"acme/widgets": "3333333333333333333333333333333333333333"}}
		pending := m
		pending.RequiredHeads = nil
		must(t, records.PutSubWorkflowMerge(ctx, tx, pending))
		gotPending, err := records.SubWorkflowMerges(ctx, tx, m.Child)
		must(t, err)
		if len(gotPending) != 1 || gotPending[0].Head != m.Head || len(gotPending[0].RequiredHeads) != 0 {
			t.Fatalf("made inclusion evidence before the child reported: %+v", gotPending)
		}
		must(t, records.PutSubWorkflowMerge(ctx, tx, m))
		replay := m
		replay.Head = "4444444444444444444444444444444444444444"
		must(t, records.PutSubWorkflowMerge(ctx, tx, replay))
		got, err := records.SubWorkflowMerges(ctx, tx, m.Child)
		must(t, err)
		if !reflect.DeepEqual(got, []SubWorkflowMerge{m}) {
			t.Errorf("containing merges = %+v; want the first evidence %+v", got, m)
		}
		other, err := records.SubWorkflowMerges(ctx, tx, "LEGION-502")
		must(t, err)
		if len(other) != 0 {
			t.Errorf("unrelated child got merges %+v", other)
		}
	})
}
