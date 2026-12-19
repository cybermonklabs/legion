// The classification of INFRA-6532's unattested-done route, through the whole daemon (tasksRig,
// tasks_rig_test.go): an owner gives, through register_plan, a plan in which implementation task a
// has no step that attests it whose agent did not write it (INFRA-3570 spec v129, R14 and R24), and
// the rig drives a through its real facts, its implementer's completion, its retro and the merge, to
// the issue's end. Each shape asserts R24: register_plan refuses the plan, or a never reaches done
// with no attestation of it recorded. The control gives a an independent attesting reader, and a
// waits for that reader's pass before it is done. Each shape logs one OUTCOME line: what intake
// answered, and where the walk left a and its attestations.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// unattestedShape is one plan the classification gives: plan is version 1; removeWhileAWorks, where
// set, is the block a later version deletes while a's implementer works, which register_plan is
// given at version 2; ownerAccepts says c's one step is the owner's acceptance, which the owner's
// pane works alone (stepClaimant.workAlone), so the walk holds c's join (the issue's task_branch
// outbox rows), has the owner sign c off while c waits for it, lets the join land, gives a the time
// to be done, has the owner sign c off again, and walks on only where that sign-off is taken;
// sharedKey says a's own tester names the key of a's implementer, so the walk also checks that
// another agent passed a's tester step; control is the plan whose a has an independent attesting
// reader.
type unattestedShape struct {
	name              string
	plan              tasksPlan
	removeWhileAWorks string
	ownerAccepts      bool
	sharedKey         bool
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
	// a's own tester attests a, but names the key of a's implementer (R14, R26).
	{name: "own_tester_shares_implementer_key", plan: tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer:k tester:k"}},
		sharedKey: true},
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
			if status != http.StatusOK {
				t.Logf("OUTCOME %s: register_plan version 1 = %d, code %s, a not started", shape.name, status, refusalCode(body))
				if shape.control {
					t.Fatalf("the control plan was refused: %d %s", status, body)
				}
				return
			}
			r.openGate(phase.Implementing)
			if !r.runAttests() {
				t.Fatalf("UNKNOWN: run_retros.task_attestations is false for %s, so no attestation rule applies to this run", r.key)
			}
			starts := r.takeStarts("a")
			if shape.removeWhileAWorks != "" {
				r.editPlan(artifact, map[string]any{"op": "delete", "block": shape.removeWhileAWorks}, 2)
				status, body = r.registerPlan(artifact, 2)
				t.Logf("register_plan version 2, without task %s, while a works = %d %s", shape.removeWhileAWorks, status, body)
				if status != http.StatusOK {
					t.Logf("OUTCOME %s: register_plan version 2 = %d, code %s; version 1 stands", shape.name, status, refusalCode(body))
					return
				}
			}
			if shape.ownerAccepts {
				r.heldOutbox.hold(r.key, record.OutboxKindTaskBranch)
			}
			step, _ := taskStepOf(starts["a"].prompt)
			r.workStep(starts["a"].agent, step)
			walkOn := true
			if shape.ownerAccepts {
				r.waitPhase(phase.Accepting)
				waiting := r.taskRows()["c"].wait
				status, body := r.ownerSignOff()
				t.Logf("SIGNOFF while c waits for its join (step wait %q): %d %s", waiting, status, body)
				r.heldOutbox.releaseKind(r.key, record.OutboxKindTaskBranch)
				testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "c's acceptance step to open after its join", func() bool {
					row := r.taskRows()["c"]
					return row.open && row.wait == record.StepWaitNone
				})
				testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return r.taskStates()["a"] == record.TaskDone })
				before := r.headsOf("c")
				status, body = r.ownerSignOff()
				t.Logf("SIGNOFF once c's join landed: %d %s; a is %s with passing attestations %v, a's last commit %s; c before %s; c after %s",
					status, body, r.taskStates()["a"], r.attestationsOf("a"), r.lasts["a"], before, r.headsOf("c"))
				walkOn = status == http.StatusOK
			}
			for walkOn && !r.done {
				c, next := r.nextStep("the next step of " + r.key)
				r.workStep(c, next)
			}
			if shape.ownerAccepts {
				r.githubMu.Lock()
				merged := fmt.Sprint(r.merged)
				r.githubMu.Unlock()
				t.Logf("SIGNOFF walk end: issue done %v, c %s, merges by pull request %s", r.done, r.headsOf("c"), merged)
			}
			aDone := r.taskStates()["a"] == record.TaskDone
			passes := r.attestationsOf("a")
			t.Logf("OUTCOME %s: register_plan = 200, a done = %v, passing attestations of a = %v, a at each step taken: %s",
				shape.name, aDone, passes, r.statesOf("a"))
			if shape.control {
				r.assertAWaitedForC()
			}
			if aDone && len(passes) == 0 {
				t.Errorf("R24: register_plan took a plan in which implementation task a has no independent attesting step, and a reached done with no attestation of it recorded")
			}
			if shape.sharedKey {
				wrote, tested := r.agentAt("a", phase.Implementing), r.agentAt("a", phase.Testing)
				t.Logf("OUTCOME %s: a's implementer step was taken by %s, a's tester step by %s; a's stored steps: %s", shape.name, wrote, tested, r.stepAgents("a"))
				if aDone && wrote == tested {
					t.Errorf("R24, R26: a reached done on the pass of its tester step, taken by %s, the agent of its implementer step", tested)
				}
			}
			if shape.control && (!aDone || len(passes) == 0) {
				t.Errorf("the control's a ended %v with passing attestations %v, want done and attested by c", aDone, passes)
			}
		})
	}
}

// refusalCode is the code of a refusal body (api.Failure), or the body where it holds none.
func refusalCode(body string) string {
	var failure struct {
		Code string `json:"code"`
	}
	if json.Unmarshal([]byte(body), &failure) != nil || failure.Code == "" {
		return body
	}
	return failure.Code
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

// assertAWaitedForC fails the control unless a stood passed, not done, when c's tester was taken.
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
	r.t.Error("the control walk took no tester step of c")
}

// agentAt is the claim that took the first step of task in at, "" for none.
func (r *tasksRig) agentAt(task string, at phase.Phase) string {
	for _, step := range r.walked {
		if step.task == task && step.phase == string(at) {
			return string(step.token)
		}
	}
	return ""
}

// stepAgents is each stored step of task, `<position>:<role>:<key>=<agent>`.
func (r *tasksRig) stepAgents(task string) string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select position, role, agent_key, agent from plan_steps
		where issue = $1 and task = $2 and generation = (select generation from issues where key = $1) order by position`, r.key, task)
	if err != nil {
		r.t.Fatalf("read the steps of task %s of %s: %v", task, r.key, err)
	}
	defer rows.Close()
	var out strings.Builder
	for rows.Next() {
		var position int
		var role, key, agent string
		if err := rows.Scan(&position, &role, &key, &agent); err != nil {
			r.t.Fatal(err)
		}
		fmt.Fprintf(&out, "%d:%s:%s=%s ", position, role, key, agent)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return out.String()
}

// ownerSignOff is the owner, the tree's architect, signing the issue off through its own route
// in a turn of its own, answered as the daemon's status and body.
func (r *tasksRig) ownerSignOff() (int, string) {
	r.t.Helper()
	owner := r.worker(claim.RoleArchitect)
	owner.ownTurn()
	status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": owner.grant(), "issue": r.key}, false)
	owner.endTurn()
	return status, string(body)
}

// headsOf is task as the store holds it, `<state> passed=<head> joined=<head> branch=<name>@<GitHub's head>`.
func (r *tasksRig) headsOf(task string) string {
	r.t.Helper()
	var state, passed, joined, branch string
	if err := r.st.Pool().QueryRow(context.Background(), `select state, passed_head, joined_head, branch from plan_tasks
		where issue = $1 and task = $2 and generation = (select generation from issues where key = $1)`, r.key, task).
		Scan(&state, &passed, &joined, &branch); err != nil {
		r.t.Fatalf("read task %s of %s: %v", task, r.key, err)
	}
	head, err := r.repo.TryHead(branch)
	if err != nil {
		head = "(" + err.Error() + ")"
	}
	return fmt.Sprintf("%s passed=%s joined=%s branch=%s@%s", state, passed, joined, branch, head)
}
