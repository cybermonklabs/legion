package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestR57ChildTaskWaitsForItsOwnTodo(t *testing.T) {
	t.Parallel()
	r, rootWorker := r57RunningRoot(t)
	root := r.key
	child, childArchitect := r.childAtWork(root, "A child with its own unfinished task")
	plan := r.documentOf(child, "plan.md", implementedThenReviewed(child))
	status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: childArchitect.grant(), Issue: child, ArtifactID: plan, Version: 1}, false)
	if status != http.StatusOK {
		t.Fatalf("register the child's plan: %d %s", status, body)
	}
	childWorker := r57TakeImplementer(r, child, 0)
	childOriginal := r57Task(r, child, "child working")
	rootOriginal := r57Task(r, root, "root working")
	mark := len(r.rt.Calls())

	r57Move(r, root, "backlog")
	rootClosed := r57WaitClosed(r, rootWorker, rootOriginal, mark)
	childClosed := r57WaitClosed(r, childWorker, childOriginal, mark)
	r57ResumeRoot(r, mark)
	r57TakeImplementer(r, root, mark)
	rootResumed := r57Task(r, root, "after root Todo")
	r57NewAttempt(t, rootClosed, rootResumed)
	childHeld := r57Task(r, child, "after root Todo")
	r57SameClose(t, childClosed, childHeld)
	if got := r.d.state().Issues[child].Phase; got != phase.Done {
		t.Fatalf("root Todo left child in phase %s, want %s", got, phase.Done)
	}
	r57CountLaunches(r, child, 0, 1)

	mark = len(r.rt.Calls())
	var current dispatch.WorkflowSnapshot
	if err := r.personRead("/api/v2/issues/"+child+"/workflow", &current); err != nil {
		t.Fatal(err)
	}
	if current.Status == "todo" {
		r57Move(r, child, "backlog")
	}
	r57Move(r, child, "todo")
	childResumed := r57WaitOpen(r, child, childClosed, "after child's own Todo")
	r57TakeImplementer(r, child, mark)
	r57NewAttempt(t, childClosed, childResumed)
	r57CountLaunches(r, child, mark, 1)
}

func TestR57DoneWhileStoppedKeepsTaskClosed(t *testing.T) {
	t.Parallel()
	r, worker := r57RunningRoot(t)
	original := r57Task(r, r.key, "working")
	mark := len(r.rt.Calls())
	r57Move(r, r.key, "backlog")
	closed := r57WaitClosed(r, worker, original, mark)
	mark = len(r.rt.Calls())

	r57Move(r, r.key, "done")
	testwait.Eventually(t, "the daemon to observe the person's manual close", func() bool {
		got := r.d.state().Issues[r.key]
		return got.Phase == phase.Done && got.Status == "done" && got.Slot == nil
	})
	r.d.stop()
	var snapshot dispatch.WorkflowSnapshot
	if err := r.personRead("/api/v2/issues/"+r.key+"/workflow", &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Open || snapshot.Status != "done" {
		t.Fatalf("Dispatch still shows open=%t status=%q after the person's Done", snapshot.Open, snapshot.Status)
	}
	t.Logf("Dispatch issue=%s status=%s open=%t revision=%d", snapshot.Issue, snapshot.Status, snapshot.Open, snapshot.Revision)
	r57SameClose(t, closed, r57Task(r, r.key, "after Done"))
	r57CountLaunches(r, r.key, mark, 0)
}

func TestR57EachStopCycleReopensUnderOneNewAttempt(t *testing.T) {
	t.Parallel()
	r, worker := r57RunningRoot(t)
	t.Cleanup(func() {
		if t.Failed() {
			r57LogUnsettledCycle(r)
		}
	})
	original := r57Task(r, r.key, "initial launch")
	attempts := map[string]bool{original.Attempt: true}
	releases := make(map[string]bool)
	for cycle := 1; cycle <= 3; cycle++ {
		mark := len(r.rt.Calls())
		r57Move(r, r.key, "backlog")
		closed := r57WaitClosed(r, worker, original, mark)
		if releases[closed.ReleaseID] {
			t.Fatalf("cycle %d reused release %s", cycle, closed.ReleaseID)
		}
		releases[closed.ReleaseID] = true
		r57CountLaunches(r, r.key, mark, 0)
		r57ResumeRoot(r, mark)
		worker = r57TakeImplementer(r, r.key, mark)
		opened := r57Task(r, r.key, "after Todo")
		r57NewAttempt(t, closed, opened)
		if attempts[opened.Attempt] {
			t.Fatalf("cycle %d reused former attempt %s", cycle, opened.Attempt)
		}
		attempts[opened.Attempt] = true
		r57CountLaunches(r, r.key, mark, 1)
		t.Logf("cycle=%d release=%s previous=%s replacement=%s", cycle, closed.ReleaseID, original.Attempt, opened.Attempt)
		original = opened
	}
	r.d.stop()
	r57CountLaunches(r, r.key, 0, len(attempts))
	var snapshot dispatch.WorkflowSnapshot
	if err := r.personRead("/api/v2/issues/"+r.key+"/workflow", &snapshot); err != nil {
		t.Fatal(err)
	}
	var retained int
	for _, attempt := range snapshot.Attempts {
		if attempt.TaskKey != original.Key {
			continue
		}
		retained++
		if !attempts[attempt.ID] || attempt.Current != (attempt.ID == original.Attempt) {
			t.Errorf("unexpected attempt %s (current=%t) for task %s", attempt.ID, attempt.Current, original.Key)
		}
		for _, launch := range attempt.Launches {
			t.Logf("Dispatch history attempt=%s current=%t launch=%d retired=%t ended=%t", attempt.ID, attempt.Current, launch.Number, launch.Retired, launch.EndedAt != nil)
		}
	}
	if retained != len(attempts) {
		t.Errorf("Dispatch retained %d attempts, want %d", retained, len(attempts))
	}
}

func r57RunningRoot(t *testing.T, configure ...func(*ownerStepsRig)) (*ownerStepsRig, *stepClaimant) {
	t.Helper()
	natsURL := workflowNATS(t)
	r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), 1, config.Project{}, configure...)
	t.Cleanup(func() { r57LogDaemon(t, r) })
	if status, body := r.registerPlan(r.document("plan.md", implementedThenReviewed(r.key)), 1); status != http.StatusOK {
		t.Fatalf("register the root plan: %d %s", status, body)
	}
	r.openTaskGate()
	return r, r57TakeImplementer(r, r.key, 0)
}

func r57Move(r *ownerStepsRig, issue, status string) {
	r.t.Helper()
	var moved createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": status}, http.StatusOK, &moved)
	r.t.Logf("person PATCH issue=%s status=%s seq=%d", issue, status, moved.LastSeq)
}

func r57ResumeRoot(r *ownerStepsRig, from int) {
	r.t.Helper()
	r57Move(r, r.key, "todo")
	architect := r.worker(claim.RoleArchitect)
	r.taskLaunchOf(r.key, claim.RoleArchitect, from)
	architect.attach(lastLaunch(r.t, r.rt, architect.token))
	r.openTaskGate()
}

func r57TakeImplementer(r *ownerStepsRig, issue string, from int) *stepClaimant {
	r.t.Helper()
	token := r.taskLaunchOf(issue, claim.RoleImplementer, from)
	worker := r.claims[token]
	if worker == nil {
		worker = r.launched(token, issue, claim.RoleImplementer, false)
	} else {
		worker.attach(lastLaunch(r.t, r.rt, token))
	}
	prompt := worker.take()
	if prompt.TaskLaunch == nil {
		r.t.Logf("implementer %s took a notice before its task: %s", token, prompt.Message)
		worker.endTurn()
		prompt = worker.take()
	}
	slot := r.taskSlotOf(issue, "a")
	if prompt.TaskLaunch == nil || prompt.TaskLaunch.Attempt != slot.Attempt || prompt.TaskLaunch.Task != slot.Key {
		r.t.Fatalf("%s's prompt named launch %+v, want the current Dispatch task %s attempt %s", issue, prompt.TaskLaunch, slot.Key, slot.Attempt)
	}
	if got := taskPhaseOf(r.t, prompt); got != phase.Implementing {
		r.t.Fatalf("%s took phase %s, want %s", issue, got, phase.Implementing)
	}
	return worker
}

func r57WaitClosed(r *ownerStepsRig, worker *stepClaimant, original dispatch.WorkflowTaskSlot, from int) dispatch.WorkflowTaskSlot {
	r.t.Helper()
	r.waitPhaseOf(worker.issue, phase.Done)
	var closed dispatch.WorkflowTaskSlot
	testwait.Eventually(r.t, "the task's release and its implementer's end", func() bool {
		closed = r.taskSlotOf(worker.issue, original.ID)
		if closed.ClosedAt == nil {
			return false
		}
		for _, call := range r.rt.Calls()[from:] {
			if call.Method == "Release" && call.Released.Claim == worker.token {
				r.t.Logf("launcher Release issue=%s claim=%s", worker.issue, worker.token)
				return true
			}
		}
		return false
	})
	r57Task(r, worker.issue, "after Backlog")
	if closed.Attempt == "" || closed.Attempt != original.Attempt || closed.ReleaseID == "" {
		r.t.Fatalf("closing %s changed attempt %s to %s or omitted the release ID (%q)", worker.issue, original.Attempt, closed.Attempt, closed.ReleaseID)
	}
	return closed
}

func r57WaitOpen(r *ownerStepsRig, issue string, closed dispatch.WorkflowTaskSlot, stage string) dispatch.WorkflowTaskSlot {
	r.t.Helper()
	testwait.Eventually(r.t, issue+" to reopen its task slot", func() bool {
		slot := r.taskSlotOf(issue, closed.ID)
		return slot.ClosedAt == nil && slot.Attempt != ""
	})
	return r57Task(r, issue, stage)
}

func r57NewAttempt(t *testing.T, closed, opened dispatch.WorkflowTaskSlot) {
	t.Helper()
	if opened.Key != closed.Key || opened.ClosedAt != nil || opened.Attempt == "" || opened.Attempt == closed.Attempt {
		t.Fatalf("after Todo task %s attempt=%s closed=%t, want task %s open with an attempt distinct from %s", opened.Key, opened.Attempt, opened.ClosedAt != nil, closed.Key, closed.Attempt)
	}
}

func r57SameClose(t *testing.T, before, after dispatch.WorkflowTaskSlot) {
	t.Helper()
	if after.ClosedAt == nil || !after.ClosedAt.Equal(*before.ClosedAt) || after.Attempt != before.Attempt || after.ReleaseID != before.ReleaseID {
		t.Fatalf("task close changed from attempt=%s release=%s closedAt=%v to attempt=%s release=%s closedAt=%v", before.Attempt, before.ReleaseID, before.ClosedAt, after.Attempt, after.ReleaseID, after.ClosedAt)
	}
}

func r57Task(r *ownerStepsRig, issue, stage string) dispatch.WorkflowTaskSlot {
	r.t.Helper()
	slot := r.taskSlotOf(issue, "a")
	r.t.Logf("%s Dispatch issue=%s task=%s attempt=%s release=%s team=%s closedAt=%v ready=%t", stage, issue, slot.Key, slot.Attempt, slot.ReleaseID, slot.TeamRun, slot.ClosedAt, slot.Ready)
	return slot
}

func r57CountLaunches(r *ownerStepsRig, issue string, from, want int) {
	r.t.Helper()
	var launches int
	for _, call := range r.rt.Calls()[from:] {
		switch {
		case (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == claim.RoleImplementer:
			launches++
			r.t.Logf("launcher %s issue=%s claim=%s generation=%d", call.Method, issue, call.Spec.Claim, call.Spec.Generation)
		}
	}
	r.t.Logf("implementer launches issue=%s fromCall=%d count=%d", issue, from, launches)
	if launches != want {
		r.t.Errorf("%s implementer launches = %d since call %d, want %d", issue, launches, from, want)
	}
}

func r57LogDaemon(t *testing.T, r *ownerStepsRig) {
	t.Helper()
	for line := range strings.Lines(r.logs.String()) {
		if strings.Contains(line, r.cfg.Project+"-") || strings.Contains(line, "ready to serve") {
			t.Logf("daemon %s", line)
		}
	}
}

func r57LogUnsettledCycle(r *ownerStepsRig) {
	r.t.Helper()
	slot := r57Task(r, r.key, "at the failed cycle")
	local := readIssue(r.t, r.st.Pool(), r.key)
	if local != nil {
		r.t.Logf("at the failed cycle daemon issue=%s status=%s DispatchStatus=%s stoppedBy=%s phase=%s lastSeq=%d readmittedSeq=%d",
			local.Key, local.Status, local.DispatchStatus, local.StoppedBy, local.Phase, local.LastDispatchSeq, local.ReadmittedSeq)
	}
	if slot.Attempt != "" {
		launch, found, err := r.st.LatestTaskLaunch(context.Background(), r.key, slot.Key, slot.Attempt)
		r.t.Logf("at the failed cycle daemon attempt=%s launch=%d endedAt=%v found=%t err=%v", slot.Attempt, launch.Launch, launch.EndedAt, found, err)
	}
	var events []scratchEvent
	if err := r.personRead(fmt.Sprintf("/api/v1/issues/%s/events?after=0", r.key), &events); err != nil {
		r.t.Logf("read Dispatch events: %v", err)
		return
	}
	for _, event := range events {
		if status := event.status(); status != "" {
			r.t.Logf("Dispatch event=%s sequence=%d type=%s status=%s", event.factID(), event.Seq, event.Type, status)
		}
	}
}
