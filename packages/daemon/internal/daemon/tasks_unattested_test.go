// An implementation task reaches done only with an attestation by a step of another task's or of
// its own after its work (R24), through the whole daemon (tasksRig, tasks_rig_test.go): an owner
// gives, through register_plan, a plan in which implementation task a has no step that attests it,
// and register_plan refuses it with the reason that names a and says how to attest it; a version
// that deletes a's only reader while a works is refused, and the reader stays and attests a. The
// control gives a an independent attesting reader, and the rig drives a through its real facts,
// its implementer's completion, its retro and the merge, to the issue's end, where a waits for that
// reader's pass before it is done. Each shape logs an OUTCOME line for what intake answered, and
// each shape whose walk runs one more for where the walk left a and its attestations.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// unattestedReason is the reason register_plan refuses a plan with, in which task a's one step is
// implementer and nothing attests a.
var unattestedReason = api.PlanReason{Task: "a", Reason: "task a has no step that attests its work (R24): add a tester or reviewer step after its last step of the type implementation, " +
	"implementer at step 1, or a task that needs a with a tester or reviewer step and no step of the type implementation."}

// unattestedShape is one plan the test gives: plan is version 1; removeWhileAWorks, where set, is
// the block a later version deletes while a's implementer works, which register_plan is given at
// version 2; ownerAccepts says c's one step is the owner's acceptance, which the owner's pane works
// alone (stepClaimant.workAlone), so a walk that reaches it waits for the issue at accepting, gives
// a the time to be done, and has the owner sign c off, walking on only where the sign-off is taken;
// control is the plan whose a has an independent attesting reader, which register_plan takes.
type unattestedShape struct {
	name              string
	plan              tasksPlan
	removeWhileAWorks string
	ownerAccepts      bool
	control           bool
}

var unattestedShapes = []unattestedShape{
	// a is the one task, so no other task needs it, and its line has no step that attests.
	{name: "no_reader", plan: tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer"}}},
	// b needs a, but b implements, so b's tester attests b alone (record.StoredPlan.AttestedInputs).
	{name: "reader_attests_itself", plan: tasksPlan{order: []string{"a", "b"}, needs: map[string][]string{"b": {"a"}},
		steps: map[string]string{"a": "implementer", "b": "implementer tester"}}},
	// Version 1 has c, an integration task whose tester attests a; version 2 deletes c while a works.
	{name: "version_removes_reader", plan: tasksPlan{order: []string{"a", "c"}, needs: map[string][]string{"c": {"a"}},
		steps: map[string]string{"a": "implementer", "c": "tester"}}, removeWhileAWorks: "c"},
	// c reads a with the owner's acceptance, a step of the type review that attests nothing
	// (record.AttestingStep).
	{name: "reader_review_does_not_attest", plan: tasksPlan{order: []string{"a", "c"}, needs: map[string][]string{"c": {"a"}},
		steps: map[string]string{"a": "implementer", "c": "acceptance:owner"}}, ownerAccepts: true},
	// The control: c is an integration task whose tester attests a.
	{name: "control_independent_attester", plan: tasksPlan{order: []string{"a", "c"}, needs: map[string][]string{"c": {"a"}},
		steps: map[string]string{"a": "implementer", "c": "tester"}}, control: true},
}

func TestAnImplementationTaskReachesDoneOnlyWithAnIndependentAttestation(t *testing.T) {
	t.Parallel()
	for _, shape := range unattestedShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			r := newTasksRig(t, false)
			artifact := r.document("plan.md", r.planText(shape.plan))
			status, body := r.registerPlan(artifact, 1)
			refusedAt1 := !shape.control && shape.removeWhileAWorks == ""
			switch {
			case refusedAt1 && r.assertUnattestedRefusal(shape.name, 1, status, body):
				if rows := r.taskStates(); len(rows) != 0 {
					t.Errorf("the refused plan left the tasks %v on %s, want none", rows, r.key)
				}
				return
			case !refusedAt1 && status != http.StatusOK:
				t.Fatalf("register_plan version 1 of %s = %d %s, want 200: a has an attesting reader", shape.name, status, body)
			}
			r.openGate(phase.Implementing)
			if !r.runAttests() {
				t.Fatalf("UNKNOWN: run_retros.task_attestations is false for %s, so no attestation rule applies to this run", r.key)
			}
			starts := r.takeStarts("a")
			if shape.removeWhileAWorks != "" {
				r.editPlan(artifact, map[string]any{"op": "delete", "block": shape.removeWhileAWorks}, 2)
				status, body = r.registerPlan(artifact, 2)
				if r.assertUnattestedRefusal(shape.name, 2, status, body) {
					if _, kept := r.taskStates()[shape.removeWhileAWorks]; !kept {
						t.Fatalf("version 2 was refused, and task %s left the plan in force: %v", shape.removeWhileAWorks, r.taskStates())
					}
				}
			}
			step, _ := taskStepOf(starts["a"].prompt)
			r.workStep(starts["a"].agent, step)
			walkOn := true
			if shape.ownerAccepts {
				r.waitPhase(phase.Accepting)
				testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "c's acceptance step to open after its join", func() bool {
					row := r.taskRows()["c"]
					return row.open && row.wait == record.StepWaitNone
				})
				// A wait, not a check: a has the time to be done before the owner signs c off.
				_ = testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return r.taskStates()["a"] == record.TaskDone })
				owner := r.worker(claim.RoleArchitect)
				owner.ownTurn()
				status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": owner.grant(), "issue": r.key}, false)
				owner.endTurn()
				t.Logf("c stands at the owner's acceptance; a is %s with passing attestations %v; the owner's sign-off of c = %d %s",
					r.taskStates()["a"], r.attestationsOf("a"), status, body)
				walkOn = status == http.StatusOK
			}
			for walkOn && !r.done {
				c, next := r.nextStep("the next step of " + r.key)
				r.workStep(c, next)
			}
			aDone := r.taskStates()["a"] == record.TaskDone
			passes := r.attestationsOf("a")
			t.Logf("OUTCOME %s: a done = %v, passing attestations of a = %v, a at each step taken: %s", shape.name, aDone, passes, r.statesOf("a"))
			if aDone && len(passes) == 0 {
				t.Errorf("R24: implementation task a reached done with no attestation of it recorded")
			}
			if shape.control || shape.removeWhileAWorks != "" {
				r.assertAWaitedForC()
				if !aDone || !slices.Equal(passes, []string{"c@1"}) {
					t.Errorf("a ended done = %v with passing attestations %v, want done and attested by c's tester (c@1)", aDone, passes)
				}
			}
		})
	}
}

// assertUnattestedRefusal says whether register_plan refused version of shape's plan, answered
// status and body: it fails the test unless the answer is 409 PLAN_REFUSED with unattestedReason
// alone, and logs the OUTCOME of a refusal.
func (r *tasksRig) assertUnattestedRefusal(shape string, version, status int, body string) bool {
	r.t.Helper()
	if status != http.StatusConflict {
		r.t.Errorf("R24: register_plan version %d of %s = %d %s, want 409 PLAN_REFUSED with the reason %+v", version, shape, status, body, unattestedReason)
		return false
	}
	var refusal api.PlanRefusal
	if err := json.Unmarshal([]byte(body), &refusal); err != nil {
		r.t.Fatalf("decode the refusal of register_plan %q: %v", body, err)
	}
	if refusal.Code != "PLAN_REFUSED" || !slices.Equal(refusal.Reasons, []api.PlanReason{unattestedReason}) {
		r.t.Fatalf("register_plan version %d of %s = %d %s, want PLAN_REFUSED with the one reason %+v", version, shape, status, body, unattestedReason)
	}
	r.t.Logf("OUTCOME %s: register_plan version %d = %d %s, reasons %+v", shape, version, status, refusal.Code, refusal.Reasons)
	return true
}

// runAttests is the run's run_retros.task_attestations, which selects the attestation rules.
func (r *tasksRig) runAttests() bool {
	r.t.Helper()
	var attests bool
	if err := r.st.Pool().QueryRow(context.Background(), `select task_attestations from run_retros
		where issue = $1 and generation = (select generation from issues where key = $1)`, r.key).Scan(&attests); err != nil {
		r.t.Fatalf("read the run of %s: %v", r.key, err)
	}
	return attests
}

// attestationsOf is each passing attestation of task, `<attester>@<position>`.
func (r *tasksRig) attestationsOf(task string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select attester || '@' || position from task_attestations
		where issue = $1 and task = $2 and verdict = 'pass' order by attester, position`, r.key, task)
	if err != nil {
		r.t.Fatalf("read the attestations of task %s of %s: %v", task, r.key, err)
	}
	defer rows.Close()
	passes := []string{}
	for rows.Next() {
		var pass string
		if err := rows.Scan(&pass); err != nil {
			r.t.Fatal(err)
		}
		passes = append(passes, pass)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return passes
}

// statesOf is task's state at each step the walk took, `<task>/<phase>/<place>=<state>`.
func (r *tasksRig) statesOf(task string) string {
	var out strings.Builder
	for _, step := range r.walked {
		fmt.Fprintf(&out, "%s/%s/%d=%s ", step.task, step.phase, step.place, step.tasks[task].state)
	}
	return out.String()
}

// assertAWaitedForC fails the test unless a stood passed, not done, when c's tester was taken.
func (r *tasksRig) assertAWaitedForC() {
	r.t.Helper()
	for _, step := range r.walked {
		if step.task == "c" && step.phase == string(phase.Testing) {
			if got := step.tasks["a"].state; got != record.TaskPassed {
				r.t.Errorf("a stood %s when c's tester was taken, want passed: a waits for its attester", got)
			}
			return
		}
	}
	r.t.Error("the walk took no tester step of c")
}
