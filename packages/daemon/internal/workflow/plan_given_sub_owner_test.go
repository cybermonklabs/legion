package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A missing stand-in line makes an inline group unstartable. The ordinary
// default step and the external reference check that neither is mistaken for an inline group.
func TestGivenRowsStoresOnlyInlineSubOwnerSteps(t *testing.T) {
	t.Parallel()
	fact := intake.PlanGiven{Issue: "LEGION-203", Generation: 2, Plan: plan.Plan{Version: 1, Tasks: []plan.Task{
		{ID: "f", Owner: "builder", Text: "Join the parts."},
		{ID: "part", PartOf: "f", Text: "Repair one component."},
		{ID: "w", IssueRef: "dispatch://LEGION-204", Owner: "builder", Text: "Use the child workflow."},
		{ID: "nonmerging", Owner: "builder", Text: "Join another group."},
		{ID: "last", Needs: []string{"nonmerging"}, Text: "Cover work that must not merge alone."},
		{ID: "named-inline", Owner: "builder", Steps: []plan.Step{{Role: "acceptance", Key: "owner"}}},
		{ID: "named-reference", IssueRef: "dispatch://LEGION-205", Steps: []plan.Step{{Role: "tester"}}},
	}}}
	version, tasks, rows := givenRows(fact, givenVersion{source: record.PlanSourceOwner}, []plan.Step{{Role: "implementer"}}, plan.Deployment{}, time.Time{})
	stored := &record.StoredPlan{Version: version, Tasks: tasks, Steps: map[string][]record.PlanStep{}}
	for _, step := range rows {
		stored.Steps[step.Task] = append(stored.Steps[step.Task], step)
	}
	for _, task := range []struct {
		id   string
		want []plan.Step
	}{
		{"part", []plan.Step{{Role: "implementer"}}},
		{"w", nil},
		{"nonmerging", []plan.Step{{Role: "sub-owner"}}},
		{"f", []plan.Step{{Role: "sub-owner"}}},
		{"named-inline", []plan.Step{{Role: "sub-owner"}, {Role: "acceptance", Key: "owner"}}},
		{"named-reference", []plan.Step{{Role: "tester"}}},
	} {
		if got := record.NamedSteps(stored.Steps[task.id]); !slices.Equal(got, task.want) {
			t.Errorf("%s steps = %+v, want %+v", task.id, got, task.want)
		}
	}
	if steps := stored.Steps["f"]; len(steps) != 0 && steps[0].Type != "" {
		t.Errorf("sub-owner stand-in type = %q, want no role definition", steps[0].Type)
	}
	if group, _ := stored.TaskOf("f"); group.Owner != "builder" || !group.StepsByDefault {
		t.Errorf("inline group did not keep its declared owner and lack of listed steps: %+v", group)
	}
	if part, _ := stored.TaskOf("part"); part.PartOf != "f" {
		t.Errorf("part did not keep its group: %+v", part)
	}
	if reference, _ := stored.TaskOf("named-reference"); reference.Owner != "architect" {
		t.Errorf("an issue reference without an owner must name the child architect: %+v", reference)
	}
	held := heldPlan(stored, intake.HeldPlanOf(fact.Plan))
	for _, task := range held.Tasks {
		if task.ID == "f" && task.NamesSteps() {
			t.Errorf("the stored stand-ins became declared steps in the version comparison: %+v", task.Steps)
		}
	}
	// A different task changes; the unchanged inline group must not come along as a change.
	next := fact.Plan
	next.Version++
	next.Tasks = slices.Clone(next.Tasks)
	next.Tasks[1].Text = "Repair the component and its inputs."
	_, changes := plan.CompareTasks(held, next, nil)
	if slices.Contains(changes.Changed, "f") || !slices.Contains(changes.Changed, "part") {
		t.Errorf("changed tasks = %v, want part changed and f unchanged", changes.Changed)
	}
}

func TestGivingSubOwnerStepsKeepsTheStandInAgent(t *testing.T) {
	t.Parallel()
	fact := intake.PlanGiven{Issue: "LEGION-203", Generation: 2, Plan: plan.Plan{Version: 2, Tasks: []plan.Task{
		{ID: "f", Owner: "architect", Steps: []plan.Step{{Role: "acceptance", Key: "owner"}}},
	}}}
	given := givenVersion{source: record.PlanSourceOwner, changed: []string{"f"}, stored: &record.StoredPlan{
		Steps: map[string][]record.PlanStep{"f": {{Task: "f", Position: 1, Role: string(claim.RoleSubOwner), Agent: "sub-owner-2"}}},
	}}
	_, _, kept := givenRows(fact, given, nil, plan.Deployment{}, time.Time{})
	if len(kept) != 2 || kept[0].Agent != "sub-owner-2" || kept[1].Role != "acceptance" || kept[1].Position != 2 {
		t.Fatalf("later plan rows = %+v; want the same stand-in followed by the new acceptance", kept)
	}
	given.stagedReplacements = []string{"f"}
	_, _, replaced := givenRows(fact, given, nil, plan.Deployment{}, time.Time{})
	if len(replaced) != 2 || replaced[0].Agent != "" {
		t.Fatalf("replacement rows = %+v; want an unnamed new stand-in", replaced)
	}
}

// A queued start is not live work. Leasing that same row makes it an acting
// start; a selection that ignores the take-in census will take both versions.
func TestSubWorkflowSelectionRefusesAnActingIndependentStart(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	ctx := t.Context()
	const parent, child = "LEGION-515", "LEGION-516"
	fact := ownersPlan(t, parent, 0, 1, plan.Task{ID: "f", BlockID: "block-f", IssueRef: "dispatch://" + child})
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow(child, record.SuperviseRequest{Op: "start", Tree: child, Role: claim.RoleArchitect, Generation: 1}, rig.now)
		if err != nil {
			return err
		}
		if err := rig.engine.store.Enqueue(ctx, tx, row); err != nil {
			return err
		}
		_, refused, err := rig.engine.versionRefusal(ctx, tx, fact)
		if err != nil || refused != nil {
			t.Fatalf("an unleased start refused selection: %+v, %v", refused, err)
		}
		tag, err := tx.Exec(ctx, `update outbox set lease_token = 'start-in-progress', lease_until = now() + interval '1 hour' where issue = $1`, child)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("lease the independent start: %v, %v", tag, err)
		}
		_, refused, err = rig.engine.versionRefusal(ctx, tx, fact)
		if err != nil || refused == nil || len(refused.Reasons) != 1 || refused.Reasons[0].Task != "f" ||
			!strings.Contains(refused.Message, "start of the architect of "+child) || !strings.Contains(refused.Message, "hand over") {
			t.Fatalf("selection with a leased start = %+v, %v; want a refusal naming the holder and handover", refused, err)
		}
		return nil
	})
}

// Unrelated same-project work does not need a Dispatch parent link. Reversing
// the binding to its ancestor, or naming an already bound child, must still fail.
func TestSubWorkflowSelectionAllowsUnrelatedWorkButRefusesCyclesAndConflicts(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot("admitted", "todo")
	parent := rig.issue(waitRoot)
	ctx := t.Context()
	const child = "LEGION-516"
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		v := record.PlanVersion{Issue: parent.Key, Generation: parent.Generation, Version: 1,
			ArtifactID: "binding-plan", Source: record.PlanSourceOwner, GivenAt: rig.now}
		if err := rig.engine.store.PutPlan(ctx, tx, v, []record.PlanTask{{
			Issue: parent.Key, Generation: parent.Generation, Task: "f", BlockID: "block-f", PlanVersion: 1,
			Owner: "architect", State: record.TaskWaiting,
		}}, nil); err != nil {
			return err
		}
		if err := rig.engine.store.PutSubWorkflows(ctx, tx, parent.Key, parent.Generation, []record.SubWorkflow{{
			Issue: parent.Key, Generation: parent.Generation, Task: "f", Child: child, Owner: "architect",
		}}); err != nil {
			return err
		}
		for _, tc := range []struct{ from, to, message string }{
			{child, "LEGION-517", ""},
			{child, child, "wait on itself"},
			{child, parent.Key, "wait on itself"},
			{"LEGION-518", child, "already bound"},
			{child, "ACME-17", "project ACME"},
		} {
			fact := ownersPlan(t, tc.from, 0, 1, plan.Task{ID: "reference", IssueRef: "dispatch://" + tc.to})
			_, refused, err := rig.engine.versionRefusal(ctx, tx, fact)
			if err != nil {
				return err
			}
			if tc.message == "" {
				if refused != nil {
					t.Errorf("%s can reference unrelated same-project work %s: %+v", tc.from, tc.to, refused)
				}
			} else if refused == nil || len(refused.Reasons) != 1 || refused.Reasons[0].Task != "reference" ||
				!strings.Contains(refused.Message, tc.message) {
				t.Errorf("%s referencing %s: got %+v, want the reference's %q refusal", tc.from, tc.to, refused, tc.message)
			}
		}
		return nil
	})
}
