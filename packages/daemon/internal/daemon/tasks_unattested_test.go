// An implementation task reaches done only with an attestation by a step of another task's or of
// its own after its work (R24), through the whole daemon (tasksRig, tasks_rig_test.go): an owner
// gives, through register_plan, a plan in which implementation task a has no step that attests it,
// and register_plan refuses it with the reason that names a and says how to attest it, stores
// nothing and logs one plan_refused_unattested line; a version that deletes a's only reader while a
// works is refused, and the reader stays and attests a without needing its own pull request. The
// legacy control drives an independent built-in tester on an externally prepared pull request.
// Both walks take a through its real completion to the issue's merge, with a still passed, not
// done, when its reader starts.
// A plan an older release stored with such a task is taken and warned of across a restart where it
// is given again untouched, and refused where a version changes the task's text or its steps. Each
// test reads the answer, the daemon's own JSON log and the plan rows of the store, and logs OUTCOME
// lines.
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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// unattestedReason is the reason register_plan refuses a plan with, in which task a's one step is
// implementer and nothing attests a.
var unattestedReason = api.PlanReason{Task: "a", Reason: "task a has no step that attests its work: add a tester or reviewer step after its last step of the type implementation, " +
	"implementer at step 1, or a task that needs a with a tester or reviewer step and no step of the type implementation."}

// unattestedShape is one plan the test gives: plan is version 1; removeWhileAWorks, where set, is
// the block a later version deletes while a's implementer works, which register_plan is given at
// version 2. ownerAccepts identifies a's own sign-off: it is not an attestation. control keeps a
// stored plan whose downstream built-in tester attests a.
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
	// Version 1 has a custom reader of a; version 2 deletes it and makes m depend directly on a.
	{name: "version_removes_reader", plan: tasksPlan{order: []string{"a", "c", "m"}, needs: map[string][]string{"c": {"a"}, "m": {"c"}},
		steps: map[string]string{"a": "implementer", "c": "input-check", "m": "implementer tester"},
		text:  map[string]string{"c": "Check a's committed work and report pass or fail."}}, removeWhileAWorks: "c"},
	// The owner's acceptance follows the implementer but does not attest its work.
	{name: "reader_review_does_not_attest", plan: tasksPlan{order: []string{"a"},
		steps: map[string]string{"a": "implementer acceptance:owner"}}, ownerAccepts: true},
	// The legacy control: a downstream built-in tester at its original step attests a.
	{name: "control_independent_attester", plan: tasksPlan{order: []string{"a", "c"}, needs: map[string][]string{"c": {"a"}},
		steps: map[string]string{"a": "implementer", "c": "tester"}}, control: true},
}

func TestAnImplementationTaskReachesDoneOnlyWithAnIndependentAttestation(t *testing.T) {
	t.Parallel()
	for _, shape := range unattestedShapes {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			r := newTasksRig(t, false)
			var artifact string
			if shape.control {
				r.seedLegacyTasksPlan(shape.plan)
			} else {
				text := r.planText(shape.plan)
				if shape.removeWhileAWorks != "" {
					text = inputCheckRole + text
				}
				artifact = r.document("plan.md", text)
				before := r.planRecordNow()
				status, body := r.registerPlan(artifact, 1)
				refusedAt1 := shape.removeWhileAWorks == ""
				switch {
				case refusedAt1 && r.assertUnattestedRefusal(shape.name, 1, status, body, before):
					if rows := r.taskStates(); len(rows) != 0 {
						t.Errorf("the refused plan left the tasks %v on %s, want none", rows, r.key)
					}
					return
				case !refusedAt1 && status != http.StatusOK:
					t.Fatalf("register_plan version 1 of %s = %d %s, want 200: a has an attesting reader", shape.name, status, body)
				}
			}
			r.openGate(phase.Implementing)
			if !r.runAttests() {
				t.Fatalf("UNKNOWN: run_retros.task_attestations is false for %s, so no attestation rule applies to this run", r.key)
			}
			starts := r.takeStarts("a")
			if shape.removeWhileAWorks != "" {
				p := shape.plan
				p.order = []string{"a", "m"}
				p.needs = map[string][]string{"m": {"a"}}
				if replaced := r.upload("plan.md", inputCheckRole+r.planText(p), r.live(artifact).Token); replaced.id != artifact || replaced.version != 2 {
					t.Fatalf("the replacement of plan.md stored %+v, want version 2 of %s", replaced, artifact)
				}
				before := r.planRecordNow()
				status, body := r.registerPlan(artifact, 2)
				if r.assertUnattestedRefusal(shape.name, 2, status, body, before) {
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
				testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "a's acceptance step to open", func() bool {
					row := r.taskRows()["a"]
					return row.open && row.wait == record.StepWaitNone
				})
				owner := r.worker(claim.RoleArchitect)
				owner.ownTurn()
				status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": owner.grant(), "issue": r.key}, false)
				owner.endTurn()
				t.Logf("a stands at the owner's acceptance with passing attestations %v; the owner's sign-off = %d %s",
					r.attestationsOf("a"), status, body)
				walkOn = status == http.StatusOK
			}
			for walkOn && !r.done {
				c, next := r.nextStep("the next step of " + r.key)
				switch {
				case next.task == "c" && next.phase == string(phase.Testing):
					r.prepareLegacyTask(c, next, r.lasts["a"])
					r.workStep(c, next)
				case next.task == "c" && next.phase == string(phase.Step) && c.role == "input-check":
					taskBranch := claim.TaskBranch(r.key, "c")
					if next.dir != r.issueDir() || next.branch != claim.IssueBranch(r.key) {
						t.Fatalf("c's custom reader got %s on %s; it reads a's commit in the issue's working copy", next.dir, next.branch)
					}
					if pull := r.openPullOf(taskBranch); pull != 0 {
						t.Fatalf("c's custom reader acquired pull request #%d on its own branch %s", pull, taskBranch)
					}
					head := r.lasts["a"]
					if got := r.fileAt(head, "a.txt"); got != "the work of task a\n" {
						t.Fatalf("c read a.txt at %s as %q; want a's committed work", head, got)
					}
					req := api.HandoffCompleteRequest{Summary: "a's work passes", Verdict: "pass", Commit: head}
					if status, body := r.complete(c, req); status != http.StatusOK {
						t.Fatalf("c's custom reader completion = %d %s, want 200", status, body)
					}
					c.endTurn()
				default:
					r.workStep(c, next)
				}
			}
			aDone := r.taskStates()["a"] == record.TaskDone
			passes := r.attestationsOf("a")
			t.Logf("OUTCOME %s: a done = %v, passing attestations of a = %v, a at each step taken: %s", shape.name, aDone, passes, r.statesOf("a"))
			if aDone && len(passes) == 0 {
				t.Errorf("R24: implementation task a reached done with no attestation of it recorded")
			}
			if shape.control || shape.removeWhileAWorks != "" {
				at := phase.Step
				if shape.control {
					at = phase.Testing
				}
				r.assertAWaitedForC(at)
				if !aDone || !slices.Equal(passes, []string{"c@1"}) {
					t.Errorf("a ended done = %v with passing attestations %v, want done and attested by c's first step (c@1)", aDone, passes)
				}
			}
		})
	}
}

// assertUnattestedRefusal says whether register_plan refused version of shape's plan, answered
// status and body, before being what the rig's issue held of its plans before the give: it fails
// the test unless the answer is 409 PLAN_REFUSED with unattestedReason alone, the store holds the
// versions, task rows and step rows it held before, the daemon logged no plan_would_refuse line for
// it, and it logged one plan_refused_unattested line naming the version, and logs the OUTCOME of a
// refusal.
func (r *tasksRig) assertUnattestedRefusal(shape string, version, status int, body string, before planRecord) bool {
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
	after := r.planRecordNow()
	if !slices.Equal(after.versions, before.versions) || after.tasks != before.tasks || after.steps != before.steps {
		r.t.Errorf("register_plan refused version %d of %s, and the store holds versions %v, %d task rows and %d step rows of %s, want %v, %d and %d as before the give",
			version, shape, after.versions, after.tasks, after.steps, r.key, before.versions, before.tasks, before.steps)
	}
	if warned := after.warned[len(before.warned):]; len(warned) != 0 {
		r.t.Errorf("the refused version %d of %s logged %q, want no plan_would_refuse line", version, shape, warned)
	}
	if refused := after.refused[len(before.refused):]; len(refused) != 1 || !strings.Contains(refused[0], fmt.Sprintf(`"version":%d`, version)) {
		r.t.Errorf("the refused version %d of %s logged %q, want one plan_refused_unattested line naming the version", version, shape, refused)
	}
	r.t.Logf("OUTCOME %s: register_plan version %d = %d %s, reasons %+v; stored versions %v", shape, version, status, refusal.Code, refusal.Reasons, after.versions)
	return true
}

// The plan in force of the issue is version 1, task a with the one step implementer, stored as a
// release before the check of attestation took it (seedUnattestedPlan); the daemon then restarts on
// the same store. After the restart, a give again of version 1 is taken, the old plan untouched,
// with exactly one plan_would_refuse line at Warn that names the version, a and the reason.
// Version 2, which changes only a's text, version 3, which changes a's steps to `implementer
// planner`, and version 4, which gives its implementer a key, each change a, so each is refused
// naming a, stores nothing and logs one plan_refused_unattested line and no warning
// (assertUnattestedRefusal). The control, version 5, attests a with a reviewer, and is taken with no
// warning.
func TestAStoredPlanNoStepAttestsIsWarnedOfAfterARestart(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	artifact := r.document("plan.md", r.planText(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer"}}))
	r.seedUnattestedPlan(artifact)
	r.restartAttestation()
	give := func(version int) (int, string, []string, planRecord) {
		t.Helper()
		before := r.planRecordNow()
		status, body := r.registerPlan(artifact, version)
		return status, body, r.planEventLines("plan_would_refuse")[len(before.warned):], before
	}
	warned := func(what string, version, status int, body string, lines []string) {
		t.Helper()
		if status != http.StatusOK {
			t.Errorf("%s: register_plan = %d %s, want 200", what, status, body)
		}
		if len(lines) != 1 || !strings.Contains(lines[0], `"level":"WARN"`) || !strings.Contains(lines[0], fmt.Sprintf(`"version":%d`, version)) ||
			!strings.Contains(lines[0], `"tasks":["a"]`) || !strings.Contains(lines[0], unattestedReason.Reason) {
			t.Errorf("%s: the daemon logged %q, want exactly one plan_would_refuse line at Warn for version %d naming a with the reason %q", what, lines, version, unattestedReason.Reason)
			return
		}
		t.Logf("OUTCOME %s: register_plan = %d; the line: %s", what, status, lines[0])
	}
	stored := func(what string, want ...int) {
		t.Helper()
		if versions, _, _ := r.storedPlans(); !slices.Equal(versions, want) {
			t.Errorf("%s: the store holds versions %v of %s, want %v", what, versions, r.key, want)
		}
	}

	status, body, lines, _ := give(1)
	warned("a give again of version 1 after the restart", 1, status, body, lines)
	stored("after the give again", 1)

	r.editPlan(artifact, map[string]any{"op": "replace", "find": "Write a.txt, the work of task a.", "with": "Write a.txt, the work of task a, as before."}, 2)
	for _, change := range []struct {
		what, steps string
		version     int
	}{
		{what: "version 2, which changes only a's text", version: 2},
		{what: "version 3, which changes a's steps to implementer planner", steps: "implementer planner", version: 3},
		{what: "version 4, which gives a's implementer a key", steps: "implementer:solo", version: 4},
	} {
		if change.steps != "" {
			r.editPlan(artifact, map[string]any{"op": "retype", "block": "a", "type": "plan_task", "attributes": map[string]any{"steps": change.steps}}, change.version)
		}
		var before planRecord
		status, body, _, before = give(change.version)
		r.assertUnattestedRefusal(change.what, change.version, status, body, before)
		stored("after "+change.what, 1)
	}

	r.editPlan(artifact, map[string]any{"op": "retype", "block": "a", "type": "plan_task", "attributes": map[string]any{"steps": "implementer reviewer"}}, 5)
	status, body, lines, _ = give(5)
	if status != http.StatusOK || len(lines) != 0 {
		t.Errorf("control: version 5, which attests a, = %d %s with the lines %q, want 200 and no plan_would_refuse line", status, body, lines)
	}
	stored("control: after version 5", 1, 5)
}

// planRecord is what the rig's issue holds of its plans at a moment: the versions issue_plans holds,
// in order, how many rows plan_tasks and plan_steps hold (storedPlans), and each
// plan_refused_unattested and plan_would_refuse line the daemon's JSON log holds for it
// (planEventLines).
type planRecord struct {
	versions        []int
	tasks, steps    int
	refused, warned []string
}

// planRecordNow is what the store and the daemon's log hold of the rig's issue's plans now.
func (r *tasksRig) planRecordNow() planRecord {
	r.t.Helper()
	versions, tasks, steps := r.storedPlans()
	return planRecord{versions: versions, tasks: tasks, steps: steps,
		refused: r.planEventLines("plan_refused_unattested"), warned: r.planEventLines("plan_would_refuse")}
}

// planEventLines is each line of the daemon's JSON log, over every boot of the rig, for the rig's
// issue with event.
func (r *tasksRig) planEventLines(event string) []string {
	var lines []string
	for _, line := range strings.Split(r.logs.String(), "\n") {
		if strings.Contains(line, `"event":"`+event+`"`) && strings.Contains(line, `"issue":"`+r.key+`"`) {
			lines = append(lines, line)
		}
	}
	return lines
}

// storedPlans is each version issue_plans holds for the rig's issue, in order, and how many rows
// plan_tasks and plan_steps hold for it. It is not named planRows: tasksRig embeds ownerStepsRig,
// whose planRows the e2e drivers call through tasksRig.
func (r *tasksRig) storedPlans() (versions []int, tasks, steps int) {
	r.t.Helper()
	ctx := context.Background()
	rows, err := r.st.Pool().Query(ctx, `select version from issue_plans where issue = $1 order by generation, version`, r.key)
	if err != nil {
		r.t.Fatalf("read the versions of %s: %v", r.key, err)
	}
	if versions, err = pgx.CollectRows(rows, pgx.RowTo[int]); err != nil {
		r.t.Fatalf("read the versions of %s: %v", r.key, err)
	}
	if err := r.st.Pool().QueryRow(ctx, `select (select count(*) from plan_tasks where issue = $1), (select count(*) from plan_steps where issue = $1)`,
		r.key).Scan(&tasks, &steps); err != nil {
		r.t.Fatalf("count the plan rows of %s: %v", r.key, err)
	}
	return versions, tasks, steps
}

// seedUnattestedPlan stores version 1 of artifact as the plan in force of the rig's issue at
// generation 1, its one task a with the one step implementer, given by the issue's architect: a
// plan a release before the check of attestation took, which this release never judged.
func (r *tasksRig) seedUnattestedPlan(artifact string) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: r.key, Generation: 1, Version: 1, ArtifactID: strings.ToLower(artifact), Source: record.PlanSourceOwner,
			GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: r.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Write a.txt, the work of task a.", State: record.TaskWaiting}
		steps := []record.PlanStep{{Issue: r.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"}}
		return r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		r.t.Fatalf("store version 1 of the plan of %s as a release before the check took it: %v", r.key, err)
	}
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

// assertAWaitedForC fails the test unless a stood passed, not done, when c's reader was taken.
func (r *tasksRig) assertAWaitedForC(at phase.Phase) {
	r.t.Helper()
	for _, step := range r.walked {
		if step.task == "c" && step.phase == string(at) {
			if got := step.tasks["a"].state; got != record.TaskPassed {
				r.t.Errorf("a stood %s when c's reader was taken, want passed: a waits for its attester", got)
			}
			return
		}
	}
	r.t.Errorf("the walk took no %s step of c", at)
}
