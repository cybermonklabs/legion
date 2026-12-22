package daemon

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The no-acceptance control leaves the pull request open and runs the same acceptance assertion.
func TestRegisteredSubOwnerChildRunsPartsAndAcceptsItsPullRequest(t *testing.T) {
	t.Parallel()
	runRegisteredSubOwner(t, nil)
}

func runRegisteredSubOwner(t *testing.T, readGate func(*tasksRig, string, int, bool)) {
	t.Helper()
	r := newInlineWorkflowRig(t, false)
	parent := r.worker(claim.RoleArchitect)
	p := inlinePlan(false)
	doc := r.document("plan.md", r.planText(p))
	r.giveComposition(parent, r.key, doc, 1)
	owner, group := r.startInlineOwner()
	p = withInlineParts(p)
	p.steps["f"] = "acceptance:owner"
	r.giveComposition(owner, r.key, doc, r.writeComposition(p))
	r.workInlineParts("f1", "f2")
	r.awaitPartsNotice(owner, group.branch, "f1", "f2")
	head := r.joinInlineParts(group, "f1", "f2")
	pull := r.openInlinePull(group)
	priorHandoffs := len(r.handoffEvents(r.key))
	if status, body := r.finishInlineReport(owner, head); status != http.StatusOK {
		t.Fatalf("sub-owner report at %s: %d %s", head, status, body)
	}
	status, replay := r.finishInlineReport(owner, head)
	if status != http.StatusConflict || !strings.Contains(replay, "HANDOFF_ALREADY_RECORDED") {
		var phases, runs, keys string
		err := r.st.Pool().QueryRow(t.Context(), `select
			coalesce((select jsonb_agg(jsonb_build_array(step_place, role, claim, handoff_commit, handoff_record, handoff_session))
				from phases where issue=$1 and step_task='f'), '[]')::text,
			coalesce((select jsonb_agg(jsonb_build_array(place, role, claim, generation, starts, entry, run, end_commit))
				from step_starts where issue=$1 and task='f'), '[]')::text,
			coalesce((select jsonb_agg(event_id) from processed_events
				where source='api' and event_id like 'sub-owner-handoff:' || $1 || ':f:%'), '[]')::text`, r.key).Scan(&phases, &runs, &keys)
		t.Logf("joined report replay: session %s, phase rows %s, step runs %s, recorded report keys %s (%v)",
			owner.session, phases, runs, keys, err)
	}
	wantWorkflowRefusal(t, status, replay, "HANDOFF_ALREADY_RECORDED")
	changed := strings.Replace(r.report(owner.session, "step"), "written by ", "corrected by ", 1)
	status, replay = r.complete(owner, api.HandoffCompleteRequest{Summary: "joined f's parts", Commit: head, Report: changed})
	wantWorkflowRefusal(t, status, replay, "HANDOFF_RETRY_CHANGED")
	status, replay = r.complete(owner, api.HandoffCompleteRequest{Summary: "accepted f", Commit: head})
	wantWorkflowRefusal(t, status, replay, "ACCEPTANCE_IS_SIGN_OFF")
	owner.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the original report to publish once after a replay", func() bool {
		return len(r.handoffEvents(r.key)) == priorHandoffs+1
	})

	r.waitPhase(phase.Accepting)
	before := r.workflowCount(`select count(*) from step_starts where issue=$1 and task='f' and role='acceptance'`, r.key)
	parent.ownTurn()
	status, body := r.signOffAs(parent, r.key, "f")
	parent.endTurn()
	wantWorkflowRefusal(t, status, body, "SIGN_OFF_NOT_THE_OWNER")
	if after := r.workflowCount(`select count(*) from step_starts where issue=$1 and task='f' and role='acceptance'`, r.key); after != before ||
		r.workflowCount(`select count(*) from step_sign_offs where issue=$1 and task='f'`, r.key) != 0 {
		t.Fatal("the parent's refused sign-off nevertheless wrote acceptance")
	}
	if readGate != nil {
		readGate(r, head, pull, false)
	}
	if os.Getenv("COMPOSED_WORKFLOWS_CONTROL") != "nested-no-acceptance" {
		owner.ownTurn()
		status, body := r.signOffAs(owner, r.key, "f")
		owner.endTurn()
		if status != http.StatusOK {
			t.Fatalf("the sub-owner's sign-off of f = %d %s", status, body)
		}
	} else if r.openPullOf(group.branch) != pull || r.took("f", phase.Merging) != 0 {
		t.Fatal("the control did not leave f's pull request open without a merge")
	}

	var acceptance stepRecordRead
	r.waitSteps("one acceptance of f by its sub-owner at the pull request head", func(got stepRecordsRead) error {
		var records []stepRecordRead
		for _, row := range got.records() {
			if row.Task == "f" && row.Role == "acceptance" && row.Result == "passed" {
				records = append(records, row)
			}
		}
		if len(records) != 1 || records[0].EndCommit == nil || *records[0].EndCommit != head || records[0].Session != owner.session ||
			records[0].Repo == nil || *records[0].Repo != liveRepo || records[0].PullRequest == nil || *records[0].PullRequest != pull {
			return fmt.Errorf("no sub-owner acceptance at %s on %s#%d: %+v", head, liveRepo, pull, records)
		}
		acceptance = records[0]
		return nil
	})
	if readGate != nil {
		readGate(r, head, pull, true)
	}
	r.walkOn(nil)
	var view string
	r.waitSteps("f's reserved Dispatch child view", func(got stepRecordsRead) error {
		for _, task := range got.Tasks {
			if task.Task == "f" && task.View != "" {
				view = task.View
				return nil
			}
		}
		return fmt.Errorf("f has no child view: %+v", got.Tasks)
	})
	var child struct {
		Parent string `json:"parent"`
	}
	if err := r.personRead("/api/v1/issues/"+view, &child); err != nil || child.Parent != r.key {
		t.Fatalf("view %s has parent %q, want %s: %v", view, child.Parent, r.key, err)
	}
	current, err := r.readStepsOf(r.key)
	if err != nil {
		t.Fatal(err)
	}
	r.waitStepsOf(view, "the same runs as f's subtree", func(got stepRecordsRead) error {
		if want, actual := workflowRunIDs(current), workflowRunIDs(got); !slices.Equal(actual, want) || !slices.ContainsFunc(got.records(), func(row stepRecordRead) bool { return row.ID == acceptance.ID }) {
			return fmt.Errorf("view runs %v, parent subtree runs %v", actual, want)
		}
		return nil
	})
	_, pods := r.podLaunches()
	if slices.ContainsFunc(pods, func(pod string) bool { return strings.HasPrefix(pod, "sandbox-"+strings.ToLower(view)+" ") }) {
		t.Fatalf("the inline view %s ran its own pod: %v", view, pods)
	}
}

// The top-level control keeps f2 running outside f. The event-cycle control omits parts from the wait graph.
func TestVNested(t *testing.T) {
	t.Parallel()
	runVNested(t)
}

func runVNested(t *testing.T) {
	t.Helper()
	topLevel := os.Getenv("COMPOSED_WORKFLOWS_CONTROL") == "nested-top-level"
	r := newInlineWorkflowRig(t, true)
	r.conflictTasks, r.repairTask = [2]string{"f1", "f2"}, "f3"
	parent := r.worker(claim.RoleArchitect)
	p := inlinePlan(true)
	if topLevel {
		p.order = append(p.order, "f2", "finish")
		p.steps["h"] = "implementer tester"
		p.steps["f2"] = "implementer tester"
		p.steps["finish"] = "tester acceptance:owner"
		p.needs["finish"] = []string{"h", "f2"}
	}
	doc := r.document("plan.md", r.planText(p))
	r.giveComposition(parent, r.key, doc, 1)
	owner, group := r.startInlineOwner()
	if topLevel {
		p.order = append(p.order, "f1")
		p.parents = map[string]string{"f1": "f"}
		p.steps["f1"] = "implementer tester"
	} else {
		p = withInlineParts(p)
	}
	r.giveComposition(owner, r.key, doc, r.writeComposition(p))
	if topLevel {
		first := r.takeStarts("f1", "f2")["f1"]
		step, _ := taskStepOf(first.prompt)
		r.workStep(first.agent, step)
		r.finishCompositionTask("f1")
		r.awaitPartsNotice(owner, group.branch, "f1")
		r.takeInlineReport(owner, r.joinInlineParts(group, "f1"))
	} else {
		r.workInlineParts("f1", "f2")
		r.awaitPartsNotice(owner, group.branch, "f1", "f2")
		one := r.joinInlineParts(group, "f1")
		if r.ancestor(r.lasts["f2"], one) {
			t.Fatal("the deliberately incomplete join already contains f2")
		}
		before := r.handoffEvents(r.key)
		status, body := r.finishInlineReport(owner, one)
		wantWorkflowRefusal(t, status, body, "PARTS_NOT_JOINED", "f2")
		if after := r.handoffEvents(r.key); !slices.Equal(before, after) || r.taskStates()["f"] == record.TaskDone || r.taskRows()["h"].open {
			t.Fatalf("a refused sub-owner report changed work or published a handoff: %v -> %v", before, after)
		}

		changedH := strings.Replace(r.planText(p), "Write h.txt, the work of task h.", "Change the scope of h.", 1)
		status, body = r.registerPlanAs(owner, r.key, doc, r.writePlanText(changedH))
		wantWorkflowRefusal(t, status, body, "task h", "top level")
		withoutF1 := p
		withoutF1.order = []string{"f", "h", "f2"}
		parent.ownTurn()
		status, body = r.registerPlanAs(parent, r.key, doc, r.writeComposition(withoutF1))
		parent.endTurn()
		wantWorkflowRefusal(t, status, body, "task f1", "part of task f")

		cycle := withNestedWaitCycle(p)
		status, body = r.registerPlanAs(owner, r.key, doc, r.writeComposition(cycle))
		if status == http.StatusOK {
			t.Fatal("the plan took the four-part wait cycle")
		}
		wantWorkflowRefusal(t, status, body, "wait", "f4", "f5", "ft4", "ft5")

		p.order = append(p.order, "f3")
		p.needs["f3"] = []string{"f1", "f2"}
		p.steps["f3"], p.parents["f3"] = "implementer tester", "f"
		r.giveComposition(owner, r.key, doc, r.writeComposition(p))
		c, repair := r.stepWhere("f3's first step to repair the conflicting join", func(s taskStep) bool { return s.task == "f3" && s.place == 1 })
		r.workStep(c, repair)
		r.finishCompositionTask("f3")
		if !r.ancestor(r.lasts["f1"], r.lasts["f3"]) || !r.ancestor(r.lasts["f2"], r.lasts["f3"]) || r.taskStates()["f"] == record.TaskDone || r.taskRows()["h"].open {
			t.Fatalf("the repair must contain both parts and cannot complete f or start h: %v", r.taskRows())
		}
		r.awaitPartsNotice(owner, group.branch, "f3")
		r.takeInlineReport(owner, r.joinInlineParts(group, "f3"))
		testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the accepted report's Dispatch handoff", func() bool {
			return len(r.handoffEvents(r.key)) > len(before)+2
		})
	}
	c, h := r.stepWhere("h's first step after f's report", func(s taskStep) bool { return s.task == "h" && s.place == 1 })
	if state := r.taskStates()["f2"]; state != record.TaskDone {
		t.Fatalf("h started before f2 was done: f2 is %s", state)
	}
	if r.taskStates()["f"] != record.TaskDone {
		t.Fatal("h started before f completed")
	}
	r.workStep(c, h)
	if !r.ancestor(r.lasts["f3"], r.lasts["h"]) {
		t.Fatal("h's first implementation does not contain the repaired f3 commit")
	}
}

// A bound part that merges contributes its canonical child work only after that merge.
func TestInlineGroupWaitsForTheMergeOfItsBoundPart(t *testing.T) {
	t.Parallel()
	r := newBoundWorkflowRig(t, workflowNATS(t), nil, "", nil)
	parent := r.worker(claim.RoleArchitect)
	p := inlinePlan(true)
	doc := r.document("plan.md", r.planText(p))
	r.giveComposition(parent, r.key, doc, 1)
	owner, group := r.startInlineOwner()
	// An open Dispatch child not yet named by the plan would hold the parent's first start.
	w := &boundWorkflow{r: r, parent: r.key, child: r.createWorkflowChild(r.key), parentOwner: parent}
	p.order = append(p.order, "f1", "bound")
	p.parents = map[string]string{"f1": "f", "bound": "f"}
	p.steps["f1"] = "implementer tester"
	p.issues = map[string]string{"bound": w.child}
	p.merges = []string{"bound"}
	r.awaitStagedWorkflow(owner, w.parent, doc, r.writeComposition(p))
	r.person(http.MethodPatch, "/api/v1/issues/"+w.child, map[string]string{"status": "todo"}, http.StatusOK, nil)
	w.waitChildManager()
	r.workInlineParts("f1")
	w.runChild(mergingChildPlan(), false, nil)
	r.waitPhaseOf(w.child, phase.Accepting)
	r.signComposition(w.owner, w.child, "work")
	childHead := r.lasts["work"]
	w.takeReport(childHead)
	r.key = w.parent
	r.lasts["bound"] = childHead
	head := r.joinInlineParts(group, "f1", "bound")
	before := r.handoffEvents(w.parent)
	status, body := r.finishInlineReport(owner, head)
	wantWorkflowRefusal(t, status, body, "PARTS_NOT_DONE", "bound")
	if after := r.handoffEvents(w.parent); !slices.Equal(before, after) {
		t.Fatalf("a report of the unmerged bound part published a handoff: %v -> %v", before, after)
	}
	r.key = w.child
	r.walkOn(nil)
	r.done = false
	r.key = w.parent
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the group to receive its bound part's canonical merge input", func() bool {
		return slices.ContainsFunc(r.notices.acceptedOn(notify.RoleTopicPrefix+string(owner.token)), func(p listenerPublish) bool {
			kind, body := decodeNotice(t, p.Payload)
			return kind == "parts-done" && strings.Contains(body, "Part bound: sub-workflow "+w.child+" "+liveRepo+"@"+childHead)
		})
	})
	r.takeInlineReport(owner, head)
	if r.workflowCount(`select count(*) from step_starts where issue=$1 and task='bound'`, w.parent) != 0 {
		t.Fatal("the bound part ran a proxy step on the parent")
	}
	c, h := r.stepWhere("the group's dependent after the bound child's merge", func(s taskStep) bool { return s.task == "h" && s.place == 1 })
	r.workStep(c, h)
	if !r.ancestor(childHead, r.lasts["h"]) {
		t.Fatal("the group's successor did not include the bound child's work")
	}
}

func inlinePlan(dependent bool) tasksPlan {
	p := tasksPlan{order: []string{"f"}, needs: map[string][]string{}, steps: map[string]string{}, owners: map[string]string{"f": "architect"}}
	if dependent {
		p.order = append(p.order, "h")
		p.needs["h"], p.steps["h"] = []string{"f"}, "implementer tester acceptance:owner"
	}
	return p
}

func withInlineParts(p tasksPlan) tasksPlan {
	p.order = append(p.order, "f1", "f2")
	p.parents = map[string]string{"f1": "f", "f2": "f"}
	p.steps["f1"], p.steps["f2"] = "implementer tester", "implementer tester"
	return p
}

func withNestedWaitCycle(p tasksPlan) tasksPlan {
	p.order = append(slices.Clone(p.order), "f4", "f5", "ft4", "ft5")
	p.parents = map[string]string{"f1": "f", "f2": "f", "f4": "f", "f5": "f", "ft4": "f", "ft5": "f"}
	p.steps = map[string]string{"h": p.steps["h"], "f1": p.steps["f1"], "f2": p.steps["f2"],
		"f4": "implementer", "f5": "implementer", "ft4": "tester", "ft5": "tester"}
	p.needs = map[string][]string{"h": {"f"}, "ft4": {"f4", "f5"}, "ft5": {"f4", "f5"}}
	p.merges = []string{"f4", "f5"}
	p.attests = map[string][]string{"ft4": {"f4"}, "ft5": {"f5"}}
	return p
}

func wantWorkflowRefusal(t *testing.T, status int, body string, words ...string) {
	t.Helper()
	for _, word := range words {
		if status != http.StatusConflict || !strings.Contains(body, word) {
			t.Fatalf("workflow request = %d %s; want 409 naming %s", status, body, strings.Join(words, ", "))
		}
	}
}

func (r *tasksRig) writeComposition(p tasksPlan) int {
	r.t.Helper()
	return r.writePlanText(r.planText(p))
}

func (r *tasksRig) writePlanText(text string) int {
	r.t.Helper()
	var live struct {
		Token string `json:"token"`
	}
	if err := r.personRead("/api/v1/issues/"+r.key+"/artifacts/plan-md/text", &live); err != nil || live.Token == "" {
		r.t.Fatalf("read the current plan of %s: %v", r.key, err)
	}
	return r.upload("plan.md", text, live.Token).version
}

func (r *tasksRig) giveComposition(c *stepClaimant, issue, artifact string, version int) {
	r.t.Helper()
	if status, body := r.registerPlanAs(c, issue, artifact, version); status != http.StatusOK {
		r.t.Fatalf("%s select plan %s version %d of %s: %d %s", c.token, artifact, version, issue, status, body)
	}
}

func (r *tasksRig) startInlineOwner() (*stepClaimant, taskStep) {
	r.t.Helper()
	r.approveDesignGate()
	if got := r.workflowCount(`select count(*) from design_gates where issue=$1 and approved_version=1 and ever_opened`, r.key); got != 1 {
		r.t.Fatalf("the inline fixture did not open the design gate for %s", r.key)
	}
	if starts := r.workflowCount(`select count(*) from step_starts where issue=$1 and task='f'`, r.key); starts != 0 {
		r.t.Fatalf("inline task f has %d starts before %s's design report", starts, r.key)
	}
	reportOwnerDesign(r.t, r.d, r.worker(claim.RoleArchitect).grant())

	startFailure := ""
	launched := testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == claim.RoleSubOwner {
				return true
			}
		}
		for _, line := range logLines[struct {
			Error string `json:"error"`
		}](r.stepRecordsRig, "apply delivery rank") {
			if strings.Contains(line.Error, "start:"+r.key+":f:step/1") &&
				(strings.Contains(line.Error, "claim token:") || strings.Contains(line.Error, "SQLSTATE 23514")) {
				startFailure = line.Error
				return true
			}
		}
		return false
	})
	if !launched || startFailure != "" {
		r.t.Fatalf("inline task f did not launch its sub-owner after %s's design report: phase %s; start failure: %s",
			r.key, r.d.state().Issues[r.key].Phase, startFailure)
	}
	owner, f := r.stepWhere("sub-owner's first step of f", func(s taskStep) bool { return s.task == "f" && s.place == 1 && s.phase == "step" })
	if owner.role != claim.RoleSubOwner {
		r.t.Fatalf("the first step of f ran as %s, want sub-owner", owner.role)
	}
	r.checkSubOwnerPrompt(owner.token)
	return owner, f
}

func (r *tasksRig) checkSubOwnerPrompt(token claim.Token) {
	r.t.Helper()
	var launch runtime.SpawnSpec
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			launch = call.Spec
		}
	}
	dir := r.t.TempDir()
	composer, err := prompts.New(dir)
	if err != nil {
		r.t.Fatal(err)
	}
	want, err := composer.ComposeSubOwner(claim.RoleArchitect)
	if err != nil {
		r.t.Fatal(err)
	}
	if !slices.EqualFunc(launch.Prompt.RolePromptPaths, want.RolePromptPaths, func(got, want string) bool {
		actualPart, gotErr := filepath.Rel(r.cfg.StateDir, got)
		expectedPart, wantErr := filepath.Rel(dir, want)
		return gotErr == nil && wantErr == nil && actualPart == expectedPart
	}) {
		r.t.Fatalf("%s launched prompt parts %q, want the architect sub-owner composition %q", token, launch.Prompt.RolePromptPaths, want.RolePromptPaths)
	}
}

func (r *tasksRig) workInlineParts(parts ...string) {
	r.t.Helper()
	first := r.takeStarts(parts...)
	for _, id := range parts {
		if r.together[id] != record.TaskRunning {
			r.t.Fatalf("%s did not start alongside the other parts: %v", id, r.together)
		}
		step, _ := taskStepOf(first[id].prompt)
		r.workStep(first[id].agent, step)
	}
	for _, id := range parts {
		r.finishCompositionTask(id)
	}
}

func (r *tasksRig) finishCompositionTask(task string) {
	r.t.Helper()
	c, step := r.stepWhere(task+"'s tester", func(s taskStep) bool { return s.task == task && s.phase == string(phase.Testing) })
	r.workStep(c, step)
}

func (r *tasksRig) awaitPartsNotice(c *stepClaimant, branch string, parts ...string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "sub-owner to receive the branches and immutable heads of "+strings.Join(parts, ", "), func() bool {
		return slices.ContainsFunc(r.notices.acceptedOn(notify.RoleTopicPrefix+string(c.token)), func(p listenerPublish) bool {
			kind, body := decodeNotice(r.t, p.Payload)
			if kind != "parts-done" || !strings.Contains(body, "Task: f") || !strings.Contains(body, "Branch: "+branch) {
				return false
			}
			for _, part := range parts {
				if !strings.Contains(body, "Part "+part+": "+r.told[part].branch+" @ "+r.lasts[part]) {
					return false
				}
			}
			return true
		})
	})
}

func (r *tasksRig) joinInlineParts(f taskStep, parts ...string) string {
	r.t.Helper()
	r.inPod(f.dir, "fetch", "--quiet", "origin")
	for _, part := range parts {
		head := r.lasts[part]
		if head == "" {
			r.t.Fatalf("%s has no work for the sub-owner to join", part)
		}
		r.inPod(f.dir, "merge", "--quiet", "--no-edit", head)
	}
	r.inPod(f.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+f.branch)
	return r.inPod(f.dir, "rev-parse", "HEAD")
}

func (r *tasksRig) openInlinePull(f taskStep) int {
	r.t.Helper()
	var opened struct {
		Number int `json:"number"`
	}
	r.hub("f's sub-owner", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
		"title": r.key + ": f", "body": "Dispatch: " + r.key, "head": f.branch, "base": "main",
	}, http.StatusCreated, &opened)
	if opened.Number == 0 {
		r.t.Fatal("GitHub did not return f's pull request")
	}
	return opened.Number
}

func (r *tasksRig) finishInlineReport(c *stepClaimant, head string) (int, string) {
	r.t.Helper()
	return r.complete(c, api.HandoffCompleteRequest{Summary: "joined f's parts", Commit: head, Report: r.report(c.session, "step")})
}

func (r *tasksRig) takeInlineReport(c *stepClaimant, head string) {
	r.t.Helper()
	if status, body := r.finishInlineReport(c, head); status != http.StatusOK {
		r.t.Fatalf("sub-owner report at %s: %d %s", head, status, body)
	}
	c.endTurn()
}

func (r *tasksRig) workflowCount(query string, args ...any) int {
	r.t.Helper()
	var count int
	if err := r.st.Pool().QueryRow(r.t.Context(), query, args...).Scan(&count); err != nil {
		r.t.Fatal(err)
	}
	return count
}

func (r *tasksRig) handoffEvents(issue string) []int64 {
	r.t.Helper()
	var events []struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	}
	if err := r.personRead("/api/v1/issues/"+issue+"/events", &events); err != nil {
		r.t.Fatal(err)
	}
	var ids []int64
	for _, event := range events {
		if event.Type == "handoff.recorded" {
			ids = append(ids, event.ID)
		}
	}
	return ids
}

func workflowRunIDs(read stepRecordsRead) []string {
	var ids []string
	for _, run := range read.records() {
		ids = append(ids, fmt.Sprintf("%s/%s/%s/%d/%d/%s/%s/%s", run.Issue, run.Task, run.Kind, run.Step, run.Attempt, run.ID, run.Session, run.Result))
	}
	slices.Sort(ids)
	return ids
}

func newInlineWorkflowRig(t *testing.T, conflicting bool) *tasksRig {
	t.Helper()
	if broker := os.Getenv(liveNATSURLEnv); broker != "" {
		return newTasksRigOn(t, broker, conflicting, config.Project{})
	}
	return newTasksRig(t, conflicting)
}
