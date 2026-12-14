// The whole-daemon test of a plan of two tasks of the top level that do not need each other (the
// spec's check v-merge, its second run), on the tasks rig (tasksRig, tasks_rig_test.go).
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// twoApart is the plan of the check: a and b each run `implementer tester` and need nothing, so
// each merges by itself; the tester attests its own task's work, which its merge waits for.
var twoApart = tasksPlan{order: []string{"a", "b"}, needs: map[string][]string{"a": nil, "b": nil},
	steps: map[string]string{"a": "implementer tester", "b": "implementer tester"}}

// register_plan takes the plan, a and b run at one time, and each walks to its own merge: both
// pull requests merge into main, one at a time on the issue's one merger. The first merge makes
// its task done and leaves the issue in the workflow, neither done nor in verifying; the run's
// retro opened beside the merge of that first task, given to its own implementer (run_retros); the
// second merge is the issue's last, and the issue is done after it. The second task's retro is not
// asserted: a run has one retro (record.RunRetro), and one retro of each task is plan row
// p-attest's.
//
// A validator that refuses two independent merging tasks stops the walk at registration.
func TestTwoTopLevelTasksEachMergeAndTheIssueIsDoneAfterBoth(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(twoApart)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[task].prompt)
		r.workStep(starts[task].agent, step)
	}
	var merged []string
	first := ""
	for len(merged) < 2 {
		c, step := r.nextStep("the next step of " + r.key)
		if phase.Phase(step.phase) != phase.Merging {
			r.workStep(c, step)
			continue
		}
		r.mergePull(step)
		// The merger's turn ends with its merge, so the daemon can hand it the other task's merge.
		c.endTurn()
		merged = append(merged, step.task)
		if len(merged) == 1 {
			first = step.task
			if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return r.taskStates()[first] == record.TaskDone }) {
				t.Fatalf("within %s of its merge task %s stands %v, want done", stepRecordsWait, first, r.taskStates())
			}
			if at := r.issuePhase(); at == phase.Done || at == phase.Verifying {
				t.Fatalf("after the merge of task %s alone %s stands in %s, want it in the workflow: the other task's merge is still to come", first, r.key, at)
			}
		}
	}
	r.waitPhase(phase.Done)
	if slices.Sort(merged); !slices.Equal(merged, []string{"a", "b"}) {
		t.Fatalf("the merges taken were of tasks %v, want one of a and one of b", merged)
	}
	var beside, opened bool
	var agent string
	if err := r.st.Pool().QueryRow(context.Background(), `select retro_beside_merge, opened_at is not null, agent from run_retros
		where issue = $1 order by generation desc limit 1`, r.key).Scan(&beside, &opened, &agent); err != nil {
		t.Fatalf("read the retro of %s's run: %v", r.key, err)
	}
	if want := starts[first].agent.token; !beside || !opened || claim.Token(agent) != want {
		t.Fatalf("the retro of %s's run is beside the merge %t, opened %t, by %q; want it opened beside the merge of task %s, the first to merge, by its implementer %s",
			r.key, beside, opened, agent, first, want)
	}
	for _, task := range []string{"a", "b"} {
		if work := r.fileAt("main", task+".txt"); work != "the work of task "+task+"\n" {
			t.Fatalf("main holds %q as %s.txt after both merges, want the work of task %s", work, task, task)
		}
	}
}

// issuePhase is the phase of the rig's issue as the store holds it now.
func (r *tasksRig) issuePhase() phase.Phase {
	r.t.Helper()
	var at string
	if err := r.st.Pool().QueryRow(context.Background(), `select phase from issues where key = $1`, r.key).Scan(&at); err != nil {
		r.t.Fatalf("read the phase of %s: %v", r.key, err)
	}
	return phase.Phase(at)
}

func TestANeededTaskMergesBeforeItsConsumerStarts(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	text := strings.Replace(r.planText(examplePlan), `#b steps=`, `#b merges="true" steps=`, 1)
	artifact := r.document("plan.md", text)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register plan with b merging before c: %d %s", status, body)
	}
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	for _, id := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[id].prompt)
		r.workStep(starts[id].agent, step)
	}
	var merges []string
	for len(merges) < 2 {
		c, step := r.nextStep("the next step of the merging dependency plan")
		if step.task == "c" && len(merges) == 0 {
			t.Fatal("c started before b merged")
		}
		if phase.Phase(step.phase) != phase.Merging {
			r.workStep(c, step)
			continue
		}
		if len(merges) == 0 {
			if step.task != "b" {
				t.Fatalf("first merger is for %s, want b", step.task)
			}
			if r.taskStates()["d"] == record.TaskDone {
				t.Fatal("d finished before b merged")
			}
		}
		r.mergePull(step)
		c.endTurn()
		merges = append(merges, step.task)
		if len(merges) == 1 {
			if got := r.fileAt("main", "b.txt"); got != "the work of task b\n" {
				t.Fatalf("main after b's merge has b.txt %q", got)
			}
		}
	}
	r.waitPhase(phase.Done)
	if !slices.Equal(merges, []string{"b", "e"}) {
		t.Fatalf("merges = %v, want b then e", merges)
	}
	r.startsFrom("c", "b")
	for _, task := range []string{"a", "b", "c", "d"} {
		if got := r.fileAt("main", task+".txt"); got != "the work of task "+task+"\n" {
			t.Fatalf("main has %s.txt %q", task, got)
		}
	}
}

func TestRegisterPlanRefusesNeededTaskWithCodeFreeDefaultSteps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []plan.Step
		want  int
	}{
		{"acceptance only", []plan.Step{{Role: "acceptance", Key: "owner"}}, http.StatusConflict},
		{"implementation and review", []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			proof := newLiveProofOn(t, workflowNATS(t))
			r := newTasksPodRig(t, &proof, false)
			r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 1,
				config.Project{DefaultSteps: tc.steps}, nil)
			r.boot()
			r.registerArchitects()
			text := fmt.Sprintf(":::plan_task{#a}\nDo a.\n:::\n\n:::plan_task{#b needs=\"dispatch://%s/artifact/plan-md#b-a\" steps=\"implementer reviewer\"}\nDo b.\n:::\n", r.key)
			artifact := r.document("plan.md", text)
			status, body := r.registerPlan(artifact, 1)
			if status != tc.want {
				t.Fatalf("register with default steps %v = %d %s, want %d", tc.steps, status, body, tc.want)
			}
			if tc.want == http.StatusConflict && !strings.Contains(body, "PLAN_REFUSED") {
				t.Fatalf("refusal = %s, want PLAN_REFUSED", body)
			}
		})
	}
}

func TestCodeFreeRootWithDefaultStepsCompletesImplementationWithoutPullRequest(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.openGate(phase.Planning)
	r.runStep("planner", answerPass, phase.Implementing)
	c, step := r.nextStep("the default implementer's step")
	if step.task != "default" || phase.Phase(step.phase) != phase.Implementing {
		t.Fatalf("first implementation = %+v, want default implementing", step)
	}
	head := r.inPod(step.dir, "rev-parse", "HEAD")
	req := api.HandoffCompleteRequest{Summary: "The code landed in the children; this root has no code change.", Commit: head}
	req.HandoffID, req.HandoffVersion = r.writeHandoff(c.session, "implement")
	if status, body := r.complete(c, req); status != http.StatusOK {
		t.Fatalf("code-free default implementer's completion = %d %s, want 200 without a pull request", status, body)
	}
	c.endTurn()
	if number := r.openPullOf(step.branch); number != 0 {
		t.Fatalf("code-free root opened pull request %d", number)
	}
}

func TestSubOwnersPartsRunBeforeDependentTask(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-"
	text := ":::plan_task{#f owner=\"architect\"}\nManage the parts.\n:::\n\n" +
		fmt.Sprintf(":::plan_task{#f1 parent=%q steps=\"implementer reviewer\"}\nWrite f1.txt.\n:::\n\n", ref+"f") +
		fmt.Sprintf(":::plan_task{#f2 parent=%q steps=\"implementer reviewer\"}\nWrite f2.txt.\n:::\n\n", ref+"f") +
		fmt.Sprintf(":::plan_task{#h needs=%q steps=\"implementer reviewer\"}\nWrite h.txt.\n:::\n", ref+"f")
	artifact := r.document("plan.md", text)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register nested plan = %d %s, want 200", status, body)
	}
	r.firstStep()
	starts := r.takeStarts("f1", "f2")
	if r.together["h"] == record.TaskRunning || r.together["h"] == record.TaskDone {
		t.Fatalf("h started before its sub-workflow: %+v", r.together)
	}
	for _, id := range []string{"f1", "f2"} {
		step, _ := taskStepOf(starts[id].prompt)
		r.workStep(starts[id].agent, step)
	}
	reviewed := map[string]bool{}
	for len(reviewed) < 2 {
		c, step := r.nextStep("the sub-owner's parts")
		if step.task == "h" {
			t.Fatal("h started before the sub-owner reported its parts")
		}
		r.workStep(c, step)
		if phase.Phase(step.phase) == phase.Reviewing && (step.task == "f1" || step.task == "f2") {
			reviewed[step.task] = true
		}
	}
	for _, id := range []string{"f1", "f2"} {
		if r.lasts[id] == "" {
			t.Fatalf("part %s produced no commit", id)
		}
	}
	if state := r.taskStates()["h"]; state == record.TaskRunning || state == record.TaskDone {
		t.Fatalf("h is %s before the sub-owner reported", state)
	}
}
