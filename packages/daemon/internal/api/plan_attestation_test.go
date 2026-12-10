package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The tests of this file give plans to the daemon's own workflow through register_plan
// (newPlanWorld), over plans in force the store holds as an earlier release took them, where the
// refusals that R24 of the root brings read the plan in force, the state of its tasks and the
// issue's group under the fact lock.

// seededTask is one task of a plan in force a test writes through the store: its id, the tasks it
// needs, its text and its steps as a plan writes them.
type seededTask struct {
	id, text, steps string
	needs           []string
}

// seedInForce writes version 1 of childDoc, given by the root's architect, as the plan in force of
// LEGION-209 at generation 1, with tasks, each step with the type its role has among Legion's own
// and named as the workflow names it (record.NameAgents), then moves each task of moved to its
// place and state there.
func (w planWorld) seedInForce(t *testing.T, tasks []seededTask, moved map[string]func(record.TaskID) (record.TaskPlace, record.TaskState)) {
	t.Helper()
	roles := plan.BuiltinRoles()
	v := record.PlanVersion{Issue: "LEGION-209", Generation: 1, Version: 1, ArtifactID: childDoc, Source: record.PlanSourceOwner,
		GivenBy: w.root.token, GivenAt: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		rows = append(rows, record.PlanTask{Issue: "LEGION-209", Generation: 1, Task: task.id, PlanVersion: 1, BlockText: task.text,
			Needs: task.needs, State: record.TaskWaiting})
		words, err := plan.ParseSteps(task.steps)
		if err != nil {
			t.Fatalf("the steps %q of task %s: %v", task.steps, task.id, err)
		}
		for i, step := range words {
			steps = append(steps, record.PlanStep{Issue: "LEGION-209", Generation: 1, Task: task.id, Position: i + 1,
				Role: step.Role, AgentKey: step.Key, Type: roles[step.Role].Type})
		}
	}
	records := record.NewStore()
	if err := store.Transact(context.Background(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, rows, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, "LEGION-209", 1)
		if err != nil {
			return err
		}
		for id, move := range moved {
			task, _ := stored.TaskOf(id)
			place, state := move(task.ID)
			if err := records.MoveTask(ctx, tx, task.ID, place, state); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan in force of LEGION-209: %v", err)
	}
}

// inForce is the plan in force of LEGION-209 at generation 1, as the store reads it.
func (w planWorld) inForce(t *testing.T) *record.StoredPlan {
	t.Helper()
	stored, err := store.ReadOnly(context.Background(), w.h.store.Pool(), "read the plan of LEGION-209",
		func(ctx context.Context, tx pgx.Tx) (*record.StoredPlan, error) {
			return record.NewStore().Plan(ctx, tx, "LEGION-209", 1)
		})
	if err != nil || stored == nil {
		t.Fatalf("read the plan in force of LEGION-209 = %+v, %v", stored, err)
	}
	return stored
}

// stepWords is the stored steps of task of stored, each as `role` or `role:key` (plan.Words).
func stepWords(stored *record.StoredPlan, task string) []string {
	return plan.Words(record.NamedSteps(stored.Steps[task]))
}

// withText is block with text as its text.
func withText(block dispatch.DocumentBlock, text string) dispatch.DocumentBlock {
	block.Text = text
	return block
}

// A task that runs at the release keeps the plan and the steps it runs (R6): a plan in force that
// an earlier release took, whose one task a runs at its implementer's step with the steps
// `implementer:owner reviewer:owner`, which this release refuses for the key owner (plan.Supported)
// and for the want of a step that attests a (the refusals of R24), takes a later version that
// changes only a's text, through register_plan and the workflow: version 2 is stored, a holds its
// text and keeps both its steps. Version 2 given again is the version in force, taken again as its
// first registration was: the route leaves it to the workflow as it does a later version, and the
// workflow answers it taken and writes nothing, so version 2 stays in force with a's text and steps.
// The same text with a task b added beside a is no such version, and it is refused, before
// version 2 and after it, for a's key owner among its reasons, and stores nothing: Legion refuses a
// version that changes more than the text of running tasks for what its tasks hold. The route
// judges a version of the document in force at no lower number for what the workflow cannot
// compare alone (plan.Standing, Before and Later), and the workflow judges it whole where it
// stands (TextOnly).
//
// The controls: plan.Refusals without its exemption of a text-only version, under which version 2
// is refused for a's key owner; the route judging a later version as a first plan, under which
// both versions are refused before the fact; and the route judging the version in force given
// again as a first plan (comparedUnderTheLock reading a later version alone), under which the
// second registration of version 2 is refused before the fact for a's key owner.
func TestRegisterPlanTakesATextOnlyVersionOfARunningTaskAnEarlierReleaseTook(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	const steps, before, after = "implementer:owner reviewer:owner", "Build the widget.", "Build the widget, said again."
	w.h.handoffs.givePlan(childDoc, 1, withText(taskBlock("a", steps), before))
	w.h.handoffs.givePlan(childDoc, 2, withText(taskBlock("a", steps), after))
	w.h.handoffs.givePlan(childDoc, 3, withText(taskBlock("a", steps), after), taskBlock("b", "implementer reviewer"))
	w.seedInForce(t, []seededTask{{id: "a", text: before, steps: steps}}, map[string]func(record.TaskID) (record.TaskPlace, record.TaskState){
		"a": func(record.TaskID) (record.TaskPlace, record.TaskState) {
			return record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning
		},
	})
	parent := "LEGION-208"
	w.h.recordIssue(record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
		Project: testProject, Title: "LEGION-209", Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress"})

	added := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 3)
	if added.Code != http.StatusConflict {
		t.Fatalf("version 3, a's text and task b = %d %s, want 409 PLAN_REFUSED", added.Code, added.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, added, &refusal)
	keyOwner := PlanReason{Task: "a", Reason: "step 1 of task a names the key owner. This release of Legion does not carry it out yet."}
	if refusal.Code != "PLAN_REFUSED" || !slices.Contains(refusal.Reasons, keyOwner) {
		t.Fatalf("version 3 is refused %+v, want PLAN_REFUSED with the reason %+v", refusal, keyOwner)
	}
	if stored := w.inForce(t); stored.Version.Version != 1 {
		t.Fatalf("the plan in force after the refusal is version %d, want 1: a refusal stores nothing", stored.Version.Version)
	}

	if taken := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2); taken.Code != http.StatusOK {
		t.Fatalf("version 2, a's text alone = %d %s, want 200", taken.Code, taken.Body)
	}
	keptAt := func(when string) {
		t.Helper()
		stored := w.inForce(t)
		task, _ := stored.TaskOf("a")
		if stored.Version.Version != 2 || task.BlockText != after || task.State != record.TaskRunning ||
			!slices.Equal(stepWords(stored, "a"), []string{"implementer:owner", "reviewer:owner"}) {
			t.Fatalf("%s the plan in force is version %d, a %+v with the steps %q; want version 2, a running with the new text and its steps kept",
				when, stored.Version.Version, task, stepWords(stored, "a"))
		}
	}
	keptAt("after version 2")

	if again := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2); again.Code != http.StatusOK {
		t.Fatalf("version 2 given again = %d %s, want 200, as its first registration was answered", again.Code, again.Body)
	}
	keptAt("after version 2 given again")
	if addedAfter := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 3); addedAfter.Code != http.StatusConflict {
		t.Fatalf("version 3, a task b added over version 2 = %d %s, want 409 PLAN_REFUSED", addedAfter.Code, addedAfter.Body)
	}
	keptAt("after version 3 was refused")
}

// A step that a later version adds attests no task that is done (R4): over a plan in force whose
// task a is done and whose task c, which needs a, waits, version 2 adds task t, which has the step
// tester and needs a, and makes c need t. The route takes the version before the fact, since only
// the workflow reads which tasks are done, and the workflow refuses it, naming t and that a is done,
// and stores nothing.
//
// The control: plan.attestationRefusals without its refusal of a step that attests a done task
// (doneAttestedReasons), under which version 2 is taken.
func TestRegisterPlanRefusesAnAddedTesterOfADoneTask(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	const steps = "implementer reviewer"
	w.h.handoffs.givePlan(childDoc, 1, taskBlock("a", steps), needing(taskBlock("c", steps), childRef("a")))
	w.h.handoffs.givePlan(childDoc, 2, taskBlock("a", steps), needing(taskBlock("t", "tester"), childRef("a")),
		needing(taskBlock("c", steps), childRef("a")+" "+childRef("t")))
	w.seedInForce(t, []seededTask{{id: "a", text: "Do the change.", steps: steps}, {id: "c", text: "Do the change.", steps: steps, needs: []string{"a"}}},
		map[string]func(record.TaskID) (record.TaskPlace, record.TaskState){
			"a": func(record.TaskID) (record.TaskPlace, record.TaskState) {
				return record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskDone
			},
		})

	answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2)
	if answer.Code != http.StatusConflict {
		t.Fatalf("version 2, which adds the tester t of the done task a = %d %s, want 409 PLAN_REFUSED", answer.Code, answer.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	if refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) != 1 || refusal.Reasons[0].Task != "t" ||
		!strings.Contains(refusal.Reasons[0].Reason, "tester") || !strings.Contains(refusal.Reasons[0].Reason, "attests task a, which is done") {
		t.Fatalf("refusal %+v, want PLAN_REFUSED with one reason, of task t, whose step tester attests task a, which is done", refusal)
	}
	if stored := w.inForce(t); stored.Version.Version != 1 {
		t.Fatalf("the plan in force after the refusal is version %d, want 1: a refusal stores nothing", stored.Version.Version)
	}
}
