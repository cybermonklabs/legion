// The whole-daemon test of a plan of two tasks of the top level that do not need each other (the
// spec's check v-merge, its second run), on the tasks rig (tasksRig, tasks_rig_test.go).
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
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
		steps []planwords.Step
		want  int
	}{
		{"acceptance only", []planwords.Step{{Role: "acceptance", Key: "owner"}}, http.StatusConflict},
		{"implementation and review", []planwords.Step{{Role: "implementer"}, {Role: "reviewer"}}, http.StatusOK},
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

func TestArchitectCannotRegisterSubOwnersParts(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-"
	text := ":::plan_task{#f owner=\"architect\"}\nManage the parts.\n:::\n\n" +
		fmt.Sprintf(":::plan_task{#f1 parent=%q steps=\"implementer reviewer\"}\nWrite f1.txt.\n:::\n", ref+"f")
	artifact := r.document("plan.md", text)
	status, body := r.registerPlan(artifact, 1)
	var refusal api.PlanRefusal
	if status != http.StatusConflict || json.Unmarshal([]byte(body), &refusal) != nil ||
		refusal.Code != "PLAN_REFUSED" || !slices.ContainsFunc(refusal.Reasons, func(reason api.PlanReason) bool { return reason.Task == "f1" }) {
		t.Fatalf("architect registering f1 = %d %s, want PLAN_REFUSED naming f1", status, body)
	}
	if states := r.taskStates(); len(states) != 0 {
		t.Fatalf("refused registration stored tasks %+v", states)
	}
}

func TestNestedSubOwnerWritesPartsReportsAndReleasesDependent(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, true)
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-"
	initial := ":::plan_task{#f owner=\"architect\"}\nManage the parts.\n:::\n\n" +
		fmt.Sprintf(":::plan_task{#h needs=%q steps=\"implementer reviewer\"}\nUse the parts.\n:::\n", ref+"f")
	artifact := r.document("plan.md", initial)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the owner's plan = %d %s, want 200", status, body)
	}
	r.firstStep()
	var ownerRunID string
	var sub *stepClaimant
	for sub == nil {
		c, prompt := r.nextPrompt("the sub-owner of f")
		if c.role != claim.RoleSubOwner {
			r.passOver(c, prompt)
			continue
		}
		for _, line := range strings.Split(prompt.Message, "\n") {
			if id, ok := strings.CutPrefix(line, "Owner run: "); ok && strings.HasSuffix(id, ".") {
				ownerRunID = strings.TrimSuffix(id, ".")
			}
		}
		if ownerRunID == "" {
			t.Fatalf("sub-owner start has no owner-run ID: %q", prompt.Message)
		}
		r.take(c, prompt, taskStep{})
		sub = c
	}
	edit := func(actor string, version int, ops ...map[string]string) {
		t.Helper()
		status, body := r.agent(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
			"actor": map[string]string{"kind": "session", "id": actor}, "ops": ops,
		})
		if status != http.StatusOK {
			t.Fatalf("edit plan as %s = %d %s", actor, status, body)
		}
		var answer struct {
			Version *struct {
				Number int `json:"number"`
			} `json:"version"`
		}
		if err := json.Unmarshal(body, &answer); err != nil || answer.Version == nil || answer.Version.Number != version {
			t.Fatalf("edit plan as %s = %s (%v), want version %d", actor, body, err, version)
		}
	}
	register := func(c *stepClaimant, version, want int) []byte {
		t.Helper()
		request := map[string]any{"grantId": c.grant(), "issue": r.key, "artifactId": artifact, "version": version}
		if c == sub {
			request["ownerRunId"] = ownerRunID
		}
		status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", request, false)
		if status != want {
			t.Fatalf("register version %d as %s = %d %s, want %d", version, c.token, status, body, want)
		}
		return body
	}
	refusedTask := func(body []byte, id string) {
		t.Helper()
		var refusal api.PlanRefusal
		if err := json.Unmarshal(body, &refusal); err != nil {
			t.Fatalf("decode refusal %s: %v", body, err)
		}
		if refusal.Code != "PLAN_REFUSED" || !slices.ContainsFunc(refusal.Reasons, func(reason api.PlanReason) bool { return reason.Task == id }) {
			t.Fatalf("refusal = %+v, want PLAN_REFUSED naming task %s", refusal, id)
		}
	}
	part := func(id, steps, needs string) string {
		attributes := fmt.Sprintf("#%s parent=%q steps=%q", id, ref+"f", steps)
		if needs != "" {
			attributes += fmt.Sprintf(" needs=%q", needs)
		}
		return fmt.Sprintf("\n:::plan_task{%s}\nWork on %s.\n:::\n", attributes, id)
	}
	parts := part("a", "implementer reviewer", "") + part("c", "implementer reviewer", "")
	edit(sub.session, 2, map[string]string{"op": "insert", "after": "end", "markdown": parts})
	register(sub, 2, http.StatusOK)
	starts := r.takeStarts("a", "c")
	if r.together["h"] == record.TaskRunning || r.together["h"] == record.TaskDone {
		t.Fatalf("dependent h started before f's parts: %+v", r.together)
	}
	for _, id := range []string{"a", "c"} {
		step, _ := taskStepOf(starts[id].prompt)
		r.workStep(starts[id].agent, step)
	}
	reviewed := map[string]bool{}
	for len(reviewed) < 2 {
		c, step := r.nextStep("the parts' reviews")
		if step.task == "h" {
			t.Fatal("h started before f's parts joined and its owner reported")
		}
		r.workStep(c, step)
		if phase.Phase(step.phase) == phase.Reviewing && (step.task == "a" || step.task == "c") {
			reviewed[step.task] = true
		}
	}
	if r.lasts["a"] == "" || r.lasts["c"] == "" || r.lasts["a"] == r.lasts["c"] {
		t.Fatalf("conflicting parts produced heads %q and %q", r.lasts["a"], r.lasts["c"])
	}
	readJoin := func(after int64) record.OwnerJoin {
		t.Helper()
		id, err := record.ParseOwnerRunID(ownerRunID)
		if err != nil {
			t.Fatal(err)
		}
		var join record.OwnerJoin
		testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the owner's current join to finish", func() bool {
			var found bool
			err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				join, found, err = r.records.OwnerJoinOfRun(ctx, tx, id)
				return err
			})
			if err != nil {
				t.Fatalf("read owner join: %v", err)
			}
			return found && join.Done && join.Attempt > after
		})
		return join
	}
	report := func(head string, attempt int64) (int, string) {
		t.Helper()
		status, body := r.d.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
			"grantId": sub.grant(), "ownerRunId": ownerRunID, "ownerJoinAttempt": attempt,
			"summary": "The parts passed.", "verdict": "pass", "commit": head,
		}, false)
		return status, string(body)
	}
	conflict := readJoin(0)
	if len(conflict.Conflicts) == 0 {
		t.Fatalf("the first owner join = %+v, want conflicting parts", conflict)
	}
	if status, body := report(r.lasts["a"], conflict.Attempt); status != http.StatusConflict {
		t.Fatalf("report with conflicting parts = %d %s, want 409", status, body)
	}
	if states := r.taskStates(); states["f"] == record.TaskDone || states["h"] == record.TaskRunning || states["h"] == record.TaskDone {
		t.Fatalf("conflicting report advanced f or h: %+v", states)
	}
	edit(sub.session, 3, map[string]string{"op": "replace", "find": "Use the parts.", "with": "Change the outside task."})
	refusedTask(register(sub, 3, http.StatusConflict), "h")
	edit(sub.session, 4, map[string]string{"op": "replace", "find": "Change the outside task.", "with": "Use the parts."},
		map[string]string{"op": "delete", "block": "a"})
	refusedTask(register(r.worker(claim.RoleArchitect), 4, http.StatusConflict), "a")
	cycles := part("a", "implementer reviewer", "") +
		fmt.Sprintf("\n:::plan_task{#f4 parent=%q steps=\"implementer\" merges=\"true\"}\nWork.\n:::\n", ref+"f") +
		fmt.Sprintf("\n:::plan_task{#f5 parent=%q steps=\"implementer\" merges=\"true\"}\nWork.\n:::\n", ref+"f") +
		fmt.Sprintf("\n:::plan_task{#ft4 parent=%q steps=\"tester\" needs=%q attests=%q}\nTest.\n:::\n", ref+"f", ref+"f4 "+ref+"f5", ref+"f4") +
		fmt.Sprintf("\n:::plan_task{#ft5 parent=%q steps=\"tester\" needs=%q attests=%q}\nTest.\n:::\n", ref+"f", ref+"f4 "+ref+"f5", ref+"f5")
	edit(sub.session, 5, map[string]string{"op": "insert", "after": "end", "markdown": cycles})
	body := register(sub, 5, http.StatusConflict)
	var cycle api.PlanRefusal
	if err := json.Unmarshal(body, &cycle); err != nil || cycle.Code != "PLAN_REFUSED" ||
		(!strings.Contains(strings.ToLower(cycle.Error), "cycle") && !strings.Contains(strings.ToLower(cycle.Error), "wait")) {
		t.Fatalf("nested wait cycle refusal = %s (%v)", body, err)
	}
	edit(sub.session, 6, map[string]string{"op": "delete", "block": "f4"}, map[string]string{"op": "delete", "block": "f5"},
		map[string]string{"op": "delete", "block": "ft4"}, map[string]string{"op": "delete", "block": "ft5"},
		map[string]string{"op": "insert", "after": "end", "markdown": part("d", "implementer reviewer", ref+"a "+ref+"c")})
	register(sub, 6, http.StatusOK)
	repaired := false
	for !repaired {
		c, step := r.nextStep("the join-repair part")
		if step.task == "h" {
			t.Fatal("h started before the sub-owner's successful report")
		}
		r.workStep(c, step)
		repaired = step.task == "d" && phase.Phase(step.phase) == phase.Reviewing
	}
	if r.lasts["d"] == "" {
		t.Fatal("join-repair part d produced no head")
	}
	clean := readJoin(conflict.Attempt)
	if len(clean.Conflicts) != 0 || clean.Head == "" {
		t.Fatalf("repaired owner join = %+v, want a clean head", clean)
	}
	r.editPlan(artifact, map[string]any{"op": "replace", "find": "Use the parts.", "with": "Use the finished parts."}, 7)
	if status, body := r.registerPlan(artifact, 7); status != http.StatusOK {
		t.Fatalf("register unchanged-input version 7 = %d %s, want 200", status, body)
	}
	unchanged := readJoin(0)
	if unchanged.Attempt != clean.Attempt || unchanged.Head != clean.Head || len(unchanged.Conflicts) != 0 {
		t.Fatalf("H-only edit changed F's join: before %+v, after %+v", clean, unchanged)
	}
	r.editPlan(artifact, map[string]any{"op": "replace", "find": "Manage the parts.", "with": "Manage the reviewed parts."}, 8)
	if status, body := r.registerPlan(artifact, 8); status != http.StatusOK {
		t.Fatalf("register F-relevant version 8 = %d %s, want 200", status, body)
	}
	rejoined := readJoin(clean.Attempt)
	if rejoined.Head != clean.Head || len(rejoined.Conflicts) != 0 {
		t.Fatalf("F-relevant edit rejoined as %+v after %+v, want the same clean head and a newer attempt", rejoined, clean)
	}
	if status, body := report(clean.Head, clean.Attempt); status != http.StatusConflict {
		t.Fatalf("report of the old join epoch at the same head = %d %s, want 409", status, body)
	}
	if status, body := report(rejoined.Head, rejoined.Attempt); status != http.StatusOK {
		t.Fatalf("report after join repair = %d %s, want 200", status, body)
	}
	sub.endTurn()
	start := r.takeStarts("h")["h"]
	if state := r.taskStates()["f"]; state != record.TaskDone {
		t.Fatalf("f is %s when h starts, want done", state)
	}
	r.startsFrom("h", "d")
	step, _ := taskStepOf(start.prompt)
	r.workStep(start.agent, step)
	r.walkOn(nil)
}

func takeSubOwnerRun(t *testing.T, r *tasksRig, task string) (*stepClaimant, string) {
	t.Helper()
	var held []takenPrompt
	for {
		c, prompt := r.nextPrompt("the sub-owner of " + task)
		if c.role != claim.RoleSubOwner || !strings.Contains(prompt.Message, "Task: "+task+".") {
			held = append(held, takenPrompt{agent: c, prompt: prompt})
			continue
		}
		var id string
		for _, line := range strings.Split(prompt.Message, "\n") {
			if value, ok := strings.CutPrefix(line, "Owner run: "); ok && strings.HasSuffix(value, ".") {
				id = strings.TrimSuffix(value, ".")
			}
		}
		if id == "" {
			t.Fatalf("sub-owner start has no owner-run ID: %q", prompt.Message)
		}
		r.queue = append(held, r.queue...)
		r.take(c, prompt, taskStep{})
		return c, id
	}
}

func TestTwoSubOwnersLaunchWithTheirOwnTaskRoles(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	text := ":::plan_task{#f owner=\"planner\"}\nPlan the amber component.\n:::\n\n" +
		":::plan_task{#g owner=\"reviewer\"}\nReview the cobalt component.\n:::\n"
	artifact := r.document("plan.md", text)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register sub-owner tasks = %d %s, want 200", status, body)
	}
	r.firstStep()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]claim.Role{"Plan the amber component.": claim.RolePlanner, "Review the cobalt component.": claim.RoleReviewer}
	seen := map[string]claim.Token{}
	owners := map[string]*stepClaimant{}
	runIDs := map[claim.Token]string{}
	readRunID := func(text string) string {
		t.Helper()
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "Owner run: ") && strings.HasSuffix(line, ".") {
				id := strings.TrimSuffix(strings.TrimPrefix(line, "Owner run: "), ".")
				if id != "" {
					return id
				}
			}
		}
		t.Fatalf("sub-owner start has no owner-run identity: %q", text)
		return ""
	}
	for len(seen) < len(want) {
		c, message := r.nextPrompt("the two sub-owner tasks")
		if c.role != claim.RoleSubOwner {
			r.passOver(c, message)
			continue
		}
		task := ""
		for marker := range want {
			if strings.Contains(message.Message, marker) {
				task = marker
				break
			}
		}
		if task == "" || !strings.Contains(message.Message, r.key) {
			t.Fatalf("sub-owner %s received a task without its issue and task text: %q", c.token, message.Message)
		}
		if _, exists := seen[task]; exists {
			t.Fatalf("task %q launched more than one sub-owner", task)
		}
		seen[task] = c.token
		owners[task] = c
		runIDs[c.token] = readRunID(message.Message)
		parts, err := composer.ComposeSubOwner(want[task])
		if err != nil {
			t.Fatal(err)
		}
		expected, err := os.ReadFile(parts.RolePromptPaths[0])
		if err != nil {
			t.Fatal(err)
		}
		spec := lastLaunch(t, r.rt, c.token)
		if spec.Env[runtime.OwnerRoleVariable] != string(want[task]) {
			t.Errorf("sub-owner %s got task-role environment %q, want %s", c.token, spec.Env[runtime.OwnerRoleVariable], want[task])
		}
		found := false
		for _, path := range spec.Prompt.RolePromptPaths {
			body, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read launch prompt %s: %v", path, err)
			}
			if string(body) == string(expected) {
				found = true
			}
		}
		if !found {
			t.Errorf("sub-owner %s for %q did not launch with its %s composition", c.token, task, want[task])
		}
		r.passOver(c, message)
	}
	f, g := seen["Plan the amber component."], seen["Review the cobalt component."]
	if f == g || f == r.worker(claim.RoleArchitect).token || g == r.worker(claim.RoleArchitect).token ||
		f == claim.ControllerToken(r.project) || g == claim.ControllerToken(r.project) {
		t.Fatalf("sub-owner claims alias each other, the architect or controller: %s, %s", f, g)
	}
	if runIDs[f] == runIDs[g] {
		t.Fatal("different sub-owners received the same owner-run identity")
	}
	for _, token := range []claim.Token{f, g} {
		if issue, ok := token.IssueKey(); !ok || issue != r.key {
			t.Errorf("sub-owner claim %s has issue %q, valid=%t; want %s", token, issue, ok, r.key)
		}
	}
	r.restart()
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-"
	fPart := fmt.Sprintf("\n:::plan_task{#f1 parent=%q steps=\"implementer reviewer\"}\nImplement amber.\n:::\n", ref+"f")
	gPart := fmt.Sprintf("\n:::plan_task{#g1 parent=%q steps=\"implementer reviewer\"}\nImplement cobalt.\n:::\n", ref+"g")
	writeVersion := func(content string) {
		t.Helper()
		r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts",
			map[string]string{"name": "plan.md", "content": content}, http.StatusCreated, nil)
	}
	registerWith := func(c *stepClaimant, version int, runID string) (int, string) {
		t.Helper()
		status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
			"grantId": c.grant(), "issue": r.key, "artifactId": artifact, "version": version, "ownerRunId": runID,
		}, false)
		return status, string(body)
	}
	registerAs := func(c *stepClaimant, version int) (int, string) {
		return registerWith(c, version, runIDs[c.token])
	}
	writeVersion(text + fPart)
	if status, body := registerAs(owners["Plan the amber component."], 2); status != http.StatusOK {
		t.Fatalf("amber sub-owner registering its part after restart = %d %s, want 200", status, body)
	}
	writeVersion(text + fPart + gPart)
	if status, body := registerAs(owners["Plan the amber component."], 3); status/100 == 2 {
		t.Fatalf("amber sub-owner registered cobalt's part: %d %s", status, body)
	}
	if status, body := registerAs(owners["Review the cobalt component."], 3); status != http.StatusOK {
		t.Fatalf("cobalt sub-owner registering its part after restart = %d %s, want 200", status, body)
	}
	earlier := ":::plan_task{#a owner=\"planner\"}\nPlan the jade component.\n:::\n\n"
	writeVersion(earlier + text + fPart + gPart)
	if status, body := r.registerPlan(artifact, 4); status != http.StatusOK {
		t.Fatalf("owner adding earlier task a = %d %s, want 200", status, body)
	}
	for {
		c, message := r.nextPrompt("the earlier sub-owner task")
		if c.role == claim.RoleSubOwner && strings.Contains(message.Message, "Plan the jade component.") {
			if c.token == f || c.token == g {
				t.Fatalf("earlier task a took an existing sub-owner claim: %s", c.token)
			}
			r.passOver(c, message)
			break
		}
		r.passOver(c, message)
	}
	for task, owner := range owners {
		current := r.d.claim(owner.token)
		if owner.token != seen[task] || current.Session != owner.session {
			t.Errorf("adding task a changed %q's claim or session: %+v", task, current)
		}
	}
	fPart2 := fmt.Sprintf("\n:::plan_task{#f2 parent=%q steps=\"implementer reviewer\"}\nFinish amber.\n:::\n", ref+"f")
	writeVersion(earlier + text + fPart + gPart + fPart2)
	if status, body := registerAs(owners["Plan the amber component."], 5); status != http.StatusOK {
		t.Fatalf("amber sub-owner lost its task after a was added = %d %s, want 200", status, body)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", api.TaskStopRequest{
		GrantID: r.worker(claim.RoleArchitect).grant(), Issue: r.key, Task: "f",
	}, false); status != http.StatusOK {
		t.Fatalf("stop task f = %d %s, want 200", status, body)
	}
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		return r.taskStates()["f"] == record.TaskStopped
	}) {
		t.Fatal("task f did not stop")
	}
	r.ended[f] = true
	revised := strings.Replace(text, "Plan the amber component.", "Plan the revised amber component.", 1)
	writeVersion(earlier + revised + fPart + gPart + fPart2)
	if status, body := r.registerPlan(artifact, 6); status != http.StatusOK {
		t.Fatalf("restart task f with a revised plan = %d %s, want 200", status, body)
	}
	var resumed *stepClaimant
	var resumedRun string
	var held []takenPrompt
	for {
		c, message := r.nextPrompt("the resumed amber sub-owner")
		if c.role == claim.RoleSubOwner && strings.Contains(message.Message, "Plan the revised amber component.") {
			if c.token != f || c.session != owners["Plan the amber component."].session {
				t.Fatalf("resumed f uses claim %s session %s, want %s session %s",
					c.token, c.session, f, owners["Plan the amber component."].session)
			}
			resumed = c
			resumedRun = readRunID(message.Message)
			if resumedRun == runIDs[f] || resumedRun == runIDs[g] {
				t.Fatalf("resumed task f reused an earlier owner-run identity %q", resumedRun)
			}
			r.passOver(c, message)
			break
		}
		held = append(held, takenPrompt{agent: c, prompt: message})
	}
	r.queue = append(held, r.queue...)
	fPart3 := fmt.Sprintf("\n:::plan_task{#f3 parent=%q steps=\"implementer reviewer\"}\nVerify amber.\n:::\n", ref+"f")
	writeVersion(earlier + revised + fPart + gPart + fPart2 + fPart3)
	for _, tc := range []struct {
		name string
		id   string
	}{{"old attempt", runIDs[f]}, {"sibling task", runIDs[g]}} {
		if status, body := registerWith(resumed, 7, tc.id); status/100 == 2 {
			t.Errorf("%s owner-run registered a part of resumed f: %d %s", tc.name, status, body)
		}
	}
	if status, body := registerWith(resumed, 7, resumedRun); status != http.StatusOK {
		t.Fatalf("current owner-run could not register resumed f's part: %d %s", status, body)
	}
	reviewed := map[string]bool{}
	for len(reviewed) < 3 {
		c, step := r.nextStep("the resumed amber parts")
		if step.task != "f1" && step.task != "f2" && step.task != "f3" {
			c.endTurn()
			continue
		}
		r.workStep(c, step)
		if phase.Phase(step.phase) == phase.Reviewing {
			reviewed[step.task] = true
		}
	}
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		states := r.taskStates()
		return states["f1"].StepsPassed() && states["f2"].StepsPassed() && states["f3"].StepsPassed()
	}) {
		t.Fatalf("amber parts did not pass: %v", r.taskStates())
	}
	before := r.taskStates()["f"]
	report := func(runID string) (int, []byte) {
		return r.d.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
			"grantId": resumed.grant(), "summary": "Amber passed.", "verdict": "pass", "ownerRunId": runID,
		}, false)
	}
	if status, body := report(runIDs[f]); status/100 == 2 {
		t.Fatalf("the old owner-run reported after resume: %d %s", status, body)
	}
	if state := r.taskStates()["f"]; state != before {
		t.Fatalf("stale report changed task f from %s to %s", before, state)
	}
	if status, body := report(resumedRun); status != http.StatusOK {
		t.Fatalf("the current owner-run could not report joined parts: %d %s", status, body)
	}
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		return r.taskStates()["f"].StepsPassed()
	}) {
		t.Fatalf("task f did not advance after its current owner-run reported: %v", r.taskStates())
	}
}

func TestSubOwnerAttemptFencesSiblingAndStoppedRun(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	text := ":::plan_task{#f owner=\"architect\"}\nManage f.\n:::\n\n" +
		":::plan_task{#g owner=\"architect\"}\nManage g.\n:::\n"
	artifact := r.document("plan.md", text)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register owners = %d %s, want 200", status, body)
	}
	r.firstStep()
	f, oldID := takeSubOwnerRun(t, r, "f")
	g, siblingID := takeSubOwnerRun(t, r, "g")
	if f.token == g.token || oldID == siblingID {
		t.Fatalf("owner f has %s/%s and g has %s/%s, want distinct claims and attempts", f.token, oldID, g.token, siblingID)
	}
	register := func(c *stepClaimant, id string, version int) (int, []byte) {
		t.Helper()
		return r.d.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
			"grantId": c.grant(), "issue": r.key, "artifactId": artifact, "version": version, "ownerRunId": id,
		}, false)
	}
	report := func(c *stepClaimant, id string) (int, []byte) {
		t.Helper()
		return r.d.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
			"grantId": c.grant(), "ownerRunId": id, "summary": "The parts passed.", "verdict": "pass",
			"commit": r.repo.Head(t, "main"),
		}, false)
	}
	if status, body := register(f, siblingID, 1); status < 400 {
		t.Fatalf("f registered with g's owner-run ID = %d %s", status, body)
	}
	if status, body := report(f, siblingID); status < 400 {
		t.Fatalf("f reported with g's owner-run ID = %d %s", status, body)
	}
	if states := r.taskStates(); states["f"] != record.TaskRunning || states["g"] != record.TaskRunning {
		t.Fatalf("sibling-ID calls changed owner tasks: %+v", states)
	}
	owner := r.worker(claim.RoleArchitect)
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{
		"grantId": owner.grant(), "issue": r.key, "task": "f",
	}, false)
	if status != http.StatusOK {
		t.Fatalf("stop f = %d %s", status, body)
	}
	r.ended[f.token] = true
	r.editPlan(artifact, map[string]any{"op": "replace", "find": "Manage f.", "with": "Manage f again."}, 2)
	if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
		t.Fatalf("restart f with plan version 2 = %d %s", status, body)
	}
	resumed, newID := takeSubOwnerRun(t, r, "f")
	if resumed.token != f.token || resumed.session != f.session || newID == oldID {
		t.Fatalf("resumed f = %s/%s/%s, want original claim %s and session %s with a fresh attempt", resumed.token, resumed.session, newID, f.token, f.session)
	}
	if status, body := register(resumed, oldID, 2); status < 400 {
		t.Fatalf("fresh session grant registered with stale owner-run ID = %d %s", status, body)
	}
	if status, body := report(resumed, oldID); status < 400 {
		t.Fatalf("fresh session grant reported with stale owner-run ID = %d %s", status, body)
	}
	if states := r.taskStates(); states["f"] != record.TaskRunning || states["g"] != record.TaskRunning {
		t.Fatalf("stale attempt calls changed owner tasks: %+v", states)
	}
	if status, body := register(resumed, newID, 2); status != http.StatusOK {
		t.Fatalf("resumed owner registering with current ID = %d %s", status, body)
	}
}

func TestNeededSubOwnerMergesBeforeItsDependent(t *testing.T) {
	t.Parallel()
	walkMergingSubOwner(t, true, false)
}

func TestTopLevelSubOwnerSinkMerges(t *testing.T) {
	t.Parallel()
	walkMergingSubOwner(t, false, false)
}

func TestOwnerAttesterStartsBeforeMergeAndDependentWaits(t *testing.T) {
	t.Parallel()
	walkMergingSubOwner(t, true, true)
}

func walkMergingSubOwner(t *testing.T, needed, attester bool) {
	t.Helper()
	r := newTasksRig(t, false)
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-"
	attributes := `#f owner="architect"`
	if needed {
		attributes += ` merges="true"`
	}
	text := fmt.Sprintf(":::plan_task{%s}\nManage the change.\n:::\n", attributes)
	if attester {
		text += fmt.Sprintf("\n:::plan_task{#t needs=%q attests=%q steps=\"tester\"}\nTest the owner's joined work.\n:::\n", ref+"f", ref+"f")
	}
	if needed {
		needs := ref + "f"
		if attester {
			needs += " " + ref + "t"
		}
		text += fmt.Sprintf("\n:::plan_task{#h needs=%q steps=\"implementer reviewer\"}\nUse the change.\n:::\n", needs)
	}
	artifact := r.document("plan.md", text)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register owner plan = %d %s, want 200", status, body)
	}
	r.firstStep()
	owner, ownerRunID := takeSubOwnerRun(t, r, "f")
	part := fmt.Sprintf("\n:::plan_task{#a parent=%q steps=\"implementer reviewer\"}\nDo the work.\n:::\n", ref+"f")
	status, body := r.agent(http.MethodPost, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
		"actor": map[string]string{"kind": "session", "id": owner.session},
		"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": part}},
	})
	if status != http.StatusOK {
		t.Fatalf("sub-owner writes its part = %d %s", status, body)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/plans/register", map[string]any{
		"grantId": owner.grant(), "issue": r.key, "artifactId": artifact, "version": 2, "ownerRunId": ownerRunID,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("sub-owner registers its part = %d %s", status, body)
	}
	start := r.takeStarts("a")["a"]
	step, _ := taskStepOf(start.prompt)
	r.workStep(start.agent, step)
	for {
		c, next := r.nextStep("the part's review")
		if next.task == "h" {
			t.Fatal("dependent started before the owner's merge")
		}
		r.workStep(c, next)
		if next.task == "a" && phase.Phase(next.phase) == phase.Reviewing {
			break
		}
	}
	id, err := record.ParseOwnerRunID(ownerRunID)
	if err != nil {
		t.Fatal(err)
	}
	var join record.OwnerJoin
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the owner join to finish", func() bool {
		var found bool
		err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			join, found, err = r.records.OwnerJoinOfRun(ctx, tx, id)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return found && join.Done
	})
	if join.Head == "" || len(join.Conflicts) != 0 {
		t.Fatalf("owner join = %+v, want a clean head", join)
	}
	status, body = r.d.request(http.MethodPost, "/legion/v1/handoff/complete", map[string]any{
		"grantId": owner.grant(), "ownerRunId": ownerRunID, "ownerJoinAttempt": join.Attempt,
		"summary": "The part passed.", "verdict": "pass", "commit": join.Head,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("sub-owner report = %d %s", status, body)
	}
	owner.endTurn()
	if states := r.taskStates(); states["f"] == record.TaskDone || needed && states["h"] == record.TaskRunning {
		t.Fatalf("owner report advanced work before the merge: %+v", states)
	}
	if attester {
		tester := r.takeStarts("t")["t"]
		testStep, _ := taskStepOf(tester.prompt)
		if phase.Phase(testStep.phase) != phase.Testing {
			t.Fatalf("attester starts at %s, want testing", testStep.phase)
		}
		if states := r.taskStates(); states["f"] != record.TaskPassed || states["h"] == record.TaskRunning || states["h"] == record.TaskDone {
			t.Fatalf("attester started without a passed, unmerged owner or after its dependent: %+v", states)
		}
		r.inPod(testStep.dir, "merge-base", "--is-ancestor", join.Head, "HEAD")
		r.workStep(tester.agent, testStep)
		if states := r.taskStates(); states["f"] == record.TaskDone || states["h"] == record.TaskRunning || states["h"] == record.TaskDone {
			t.Fatalf("attester passed but the owner's merge has not happened: %+v", states)
		}
	}
	for {
		c, next := r.nextStep("the owner's merger")
		if next.task == "h" {
			t.Fatal("dependent started before the owner's merge")
		}
		if phase.Phase(next.phase) != phase.Merging {
			r.workStep(c, next)
			continue
		}
		if next.task != "f" || r.openPullOf(next.branch) == 0 {
			t.Fatalf("merger was given %+v without f's open pull request", next)
		}
		r.mergePull(next)
		c.endTurn()
		break
	}
	if got := r.fileAt("main", "a.txt"); got != "the work of task a\n" {
		t.Fatalf("main after owner's merge has a.txt %q", got)
	}
	if !needed {
		r.waitPhase(phase.Done)
		return
	}
	next := r.takeStarts("h")["h"]
	r.startsFrom("h", "a")
	step, _ = taskStepOf(next.prompt)
	r.workStep(next.agent, step)
	r.walkOn(nil)
}
