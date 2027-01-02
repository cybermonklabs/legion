//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	childWaitSelectedStartBound = 15 * time.Second
	childWaitRequiredTask       = "required"
)

func (f *composedOutside) childWaitSnapshot(label, issue string) dispatch.WorkflowSnapshot {
	f.t.Helper()
	var view dispatch.WorkflowSnapshot
	answer := f.call(label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	if err := json.Unmarshal(answer, &view); err != nil || view.Issue != issue {
		f.t.Fatalf("UNKNOWN: Dispatch did not serve the workflow of %s: %s (%v)", issue, answer, err)
	}
	return view
}

func childWaitSlot(view dispatch.WorkflowSnapshot, id string) (dispatch.WorkflowTaskSlot, bool) {
	for _, slot := range view.Tasks {
		if slot.ID == id {
			return slot, true
		}
	}
	return dispatch.WorkflowTaskSlot{}, false
}

func childWaitTask(view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowTask {
	if view.Plan != nil {
		for _, task := range view.Plan.Tasks {
			if task.ID == id {
				return task
			}
		}
	}
	return dispatch.WorkflowTask{}
}

func (f *composedOutside) childWaitEdge(parent, child, planID string) {
	f.t.Helper()
	if stored := f.home.issue(child).Parent; stored == nil || *stored != parent {
		f.t.Fatalf("Dispatch does not hold %s as the parent of %s: %v", parent, child, stored)
	}
	view := f.childWaitSnapshot("declared-child-edge", parent)
	if view.Plan == nil || view.Plan.ID != planID || view.Plan.Source != "default" {
		f.t.Fatalf("Dispatch holds %+v as the selected plan of %s, want the default plan %s", view.Plan, parent, planID)
	}
	delegated, waiting, preceding := childWaitTask(view, "delegated"), childWaitTask(view, "waiting"), childWaitTask(view, "preceding")
	if delegated.ChildIssue != child || !slices.Equal(waiting.Needs, []string{"delegated"}) || waiting.ChildIssue != "" ||
		preceding.ChildIssue != "" || len(preceding.Needs) != 0 {
		f.t.Fatalf("the default plan of %s does not bind delegated to %s and give only waiting its result: %+v", parent, child, view.Plan.Tasks)
	}
	slot, held := childWaitSlot(view, "delegated")
	if !held || slot.Key == "" || slot.Child == nil || slot.Child.Issue != child || !slot.Child.Open {
		f.t.Fatalf("Dispatch does not show the open %s under the delegated task of %s: %+v", child, parent, slot)
	}
	if len(view.Children) != 1 || view.Children[0].Issue != child || !view.Children[0].Open || view.Children[0].TaskKey != slot.Key {
		f.t.Fatalf("Dispatch lists the children of %s as %+v, want only the open %s under %s", parent, view.Children, child, slot.Key)
	}
	owned := f.childWaitSnapshot("declared-child-parent", child)
	if owned.Parent == nil || *owned.Parent != (dispatch.WorkflowTaskReference{Issue: parent, TaskKey: slot.Key}) || !owned.Open {
		f.t.Fatalf("Dispatch shows the parent of the open %s as %+v, want %s under %s", child, owned.Parent, parent, slot.Key)
	}
	if owned.Plan == nil || len(owned.Tasks) == 0 || slices.ContainsFunc(owned.Tasks, func(task dispatch.WorkflowTaskSlot) bool {
		return task.ClosedAt != nil || task.Cancelled
	}) {
		f.t.Fatalf("Dispatch does not show the required work of %s open: %+v", child, owned.Tasks)
	}
}

func (f *composedOutside) childWaitStartsAs(r *personHandoverRig, issue string, role claim.Role) int {
	starts := 0
	for _, launch := range f.workerRuntimes[r].launchesFor(issue) {
		if launch.spec.Role == role {
			starts++
		}
	}
	return starts
}

func (f *composedOutside) childWaitAttempts(view dispatch.WorkflowSnapshot, id string) []dispatch.WorkflowAttempt {
	var attempts []dispatch.WorkflowAttempt
	for _, attempt := range view.Attempts {
		if attempt.Task == id {
			attempts = append(attempts, attempt)
		}
	}
	return attempts
}

type childWaitProcess struct {
	attempt, session, incarnation string
	launch, generation, ticks     uint64
	launches                      []dispatch.WorkflowLaunch
	starts                        int
}

func (f *composedOutside) childWaitRunning(label string, r *personHandoverRig, w composedWorker) childWaitProcess {
	f.t.Helper()
	built := f.streams[r]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	saved, found, err := launchStore.LatestTaskLaunch(f.t.Context(), w.start.Issue, w.start.Task, w.start.Attempt)
	if err != nil || !found || saved.EndedAt != nil || saved.ProcessLocator == nil {
		f.t.Fatalf("the daemon holds no live launch of %s/%s: %+v (found %t, %v)", w.start.Issue, w.start.Attempt, saved, found, err)
	}
	ticks, alive, err := startTicks(w.start.PID)
	if err != nil || !alive {
		f.t.Fatalf("the worker process %d of %s/%s is gone: %v", w.start.PID, w.start.Issue, w.start.Attempt, err)
	}
	held := childWaitProcess{attempt: saved.Attempt, session: saved.Session, incarnation: saved.ProcessLocator.Incarnation,
		launch: saved.Launch, generation: saved.ProcessGeneration, ticks: ticks}
	for _, launch := range f.workerRuntimes[r].launchesFor(w.start.Issue) {
		if launch.spec.Claim == w.start.Claim {
			held.starts++
		}
	}
	for _, attempt := range f.childWaitSnapshot(label, w.start.Issue).Attempts {
		if attempt.ID == w.start.Attempt {
			held.launches = attempt.Launches
		}
	}
	return held
}

func (f *composedOutside) childWaitSameRunning(why string, w composedWorker, before, after childWaitProcess) {
	f.t.Helper()
	if after.attempt != w.start.Attempt || after.launch != w.start.Launch || after.session != w.start.Session ||
		after.generation != w.start.Generation || after.ticks != w.start.StartTicks || after.incarnation != before.incarnation ||
		after.starts != before.starts || len(after.launches) != 1 || after.launches[0].Number != w.start.Launch ||
		after.launches[0].Session != w.start.Session || after.launches[0].Retired || after.launches[0].EndedAt != nil {
		f.t.Fatalf("%s relaunched the running worker of %s: started as %+v, before %+v, after %+v", why, w.start.Task, w.start, before, after)
	}
}

func (f *composedOutside) childWaitSelectedStart(issue, id string) {
	f.t.Helper()
	var slot dispatch.WorkflowTaskSlot
	if !testwait.Holds(childWaitSelectedStartBound, 100*time.Millisecond, func() bool {
		slot, _ = childWaitSlot(f.childWaitSnapshot("selected-"+id+"-start", issue), id)
		return slot.Attempt != ""
	}) {
		f.t.Fatalf("the %s task of the selected later plan of %s did not start within %s while an open child holds no input of it: %+v",
			id, issue, childWaitSelectedStartBound, slot)
	}
}

func (f *composedOutside) childWaitOneClose(child, evidence string) {
	f.t.Helper()
	var closes []string
	for _, event := range scratchEventsOf(f.t, f.board.base, child) {
		if event.Type == "issue.closed" {
			closes = append(closes, strconv.FormatInt(event.ID, 10))
		}
	}
	if !slices.Equal(closes, []string{evidence}) {
		f.t.Fatalf("Dispatch closed %s by the events %v, want the one verified close %s", child, closes, evidence)
	}
}

func (f *composedOutside) childWaitConsumerStart(view dispatch.WorkflowSnapshot, consumer composedWorker, child, evidence string) {
	f.t.Helper()
	want := []dispatch.WorkflowDependencyInput{{Issue: child, Evidence: evidence}}
	slot, _ := childWaitSlot(view, "waiting")
	if slot.Attempt != consumer.start.Attempt || !slices.Equal(slot.DependencyInputs, want) {
		f.t.Fatalf("the waiting task of %s holds %+v, want the attempt %s with the input %+v", view.Issue, slot, consumer.start.Attempt, want)
	}
	for _, attempt := range view.Attempts {
		if attempt.ID != consumer.start.Attempt {
			continue
		}
		if !slices.Equal(attempt.Definition.DependencyInputs, want) || len(attempt.Launches) != 1 ||
			attempt.Launches[0].Number != consumer.start.Launch || attempt.Launches[0].Session != consumer.start.Session {
			f.t.Fatalf("the waiting worker's start %+v is not the launch of the attempt that took %+v: %+v", consumer.start, want, attempt)
		}
		return
	}
	f.t.Fatalf("UNKNOWN: Dispatch did not enumerate the waiting attempt %s of %s", consumer.start.Attempt, view.Issue)
}

func (f *composedOutside) childWaitNoConsumer(source, parent, child string) {
	f.t.Helper()
	if stored := f.home.issue(child).Parent; stored == nil || *stored != parent {
		f.t.Fatalf("Dispatch does not hold %s as the parent of %s: %v", parent, child, stored)
	}
	view := f.childWaitSnapshot(source+"-unbound-parent", parent)
	if view.Plan == nil || view.Plan.Source != source || len(view.Children) != 0 {
		f.t.Fatalf("Dispatch shows the %s plan of %s as %+v with the children %+v, want no task bound to %s", source, parent, view.Plan, view.Children, child)
	}
	names := func(inputs []dispatch.WorkflowDependencyInput) bool {
		return slices.ContainsFunc(inputs, func(input dispatch.WorkflowDependencyInput) bool { return input.Issue == child })
	}
	for _, task := range view.Plan.Tasks {
		if task.ChildIssue != "" || names(task.DependencyInputs) || slices.ContainsFunc(task.QualifiedNeeds, func(need dispatch.WorkflowQualifiedNeed) bool {
			return need.Issue == child
		}) {
			f.t.Fatalf("the %s plan of %s made task %s a consumer of the unbound %s: %+v", source, parent, task.ID, child, task)
		}
	}
	for _, slot := range view.Tasks {
		if slot.Child != nil || names(slot.DependencyInputs) {
			f.t.Fatalf("the %s plan of %s made the slot %s a consumer of the unbound %s: %+v", source, parent, slot.Key, child, slot)
		}
	}
	for _, attempt := range view.Attempts {
		if names(attempt.Definition.DependencyInputs) {
			f.t.Fatalf("the attempt %s of %s took the unbound %s as its input: %+v", attempt.ID, parent, child, attempt.Definition)
		}
	}
	if owned := f.childWaitSnapshot(source+"-unbound-child", child); owned.Parent != nil || !owned.Open {
		f.t.Fatalf("Dispatch shows the unbound %s under the task %+v, open %t, want it open under no task", child, owned.Parent, owned.Open)
	}
}

func (f *composedOutside) childWaitRequiredWork(source, child string) {
	f.t.Helper()
	f.selectAs(source+"-child-required-work", composedTeam{rig: f.home}, child, uuid.NewString(), composedPlanBody("default", "", 1, map[string]any{
		"id": childWaitRequiredTask, "role": "implementer", "needs": []string{},
	}), http.StatusOK)
}

func (f *composedOutside) childWaitWorkMissing(child string) {
	f.t.Helper()
	view := f.childWaitSnapshot("unbound-child-required-work", child)
	reported := slices.ContainsFunc(view.Attempts, func(attempt dispatch.WorkflowAttempt) bool {
		return attempt.Report != nil || attempt.Delivered || attempt.PassStands
	})
	if !view.Open || view.Plan == nil || len(view.Plan.Tasks) != 1 || view.Plan.Tasks[0].ID != childWaitRequiredTask || reported {
		f.t.Fatalf("Dispatch shows the unbound %s open %t with the plan %+v and the attempts %+v, want its one required task %s selected with no result",
			child, view.Open, view.Plan, view.Attempts, childWaitRequiredTask)
	}
	state := f.readClose("unbound-child-close-basis", child)
	missing := slices.ContainsFunc(state.Blockers, func(blocker composedCloseBlocker) bool {
		return blocker.Rule == "CLOSE_DELIVERY_MISSING" && slices.Equal(blocker.Keys, []string{childWaitRequiredTask})
	})
	if state.State != "open" || !missing {
		f.t.Fatalf("Dispatch does not hold the required task %s of the unbound %s as missing work: %+v", childWaitRequiredTask, child, state)
	}
}

func (f *composedOutside) childWaitCloseHeld(team composedTeam, child string) {
	f.t.Helper()
	for try := range 8 {
		state := f.readClose("explicit-close-basis", team.issue)
		requestID := uuid.NewString()
		body := f.callWith(f.clients[team.rig], "explicit-close-"+strconv.Itoa(try+1), http.MethodPost, "/api/v2/issues/"+team.issue+"/close", map[string]any{
			"request_id": requestID, "expected_revision": *state.Revision,
		}, http.StatusOK, http.StatusConflict)
		var answer struct {
			composedCloseRecord
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(body, &answer); err != nil || answer.Issue != team.issue || answer.RequestID != requestID {
			f.t.Fatalf("the close of %s did not answer its request %s: %s (%v)", team.issue, requestID, body, err)
		}
		switch {
		case answer.Outcome != "refused":
			f.t.Fatalf("the explicit parent %s closed while its unbound child %s was open: %+v", team.issue, child, answer)
		case answer.Code != nil && *answer.Code == "CLOSE_REVISION_STALE":
			continue
		case answer.Code == nil || *answer.Code != "CLOSE_CHILD_OPEN" || !strings.Contains(answer.Reason, child):
			f.t.Fatalf("the close of the explicit parent %s was refused with %v (%q), want CLOSE_CHILD_OPEN naming %s", team.issue, answer.Code, answer.Reason, child)
		}
		if after := f.readClose("explicit-close-refused", team.issue); after.State != "open" || after.Disposition != nil {
			f.t.Fatalf("the refused close of %s left it %+v", team.issue, after)
		}
		return
	}
	f.t.Fatalf("the revision of %s kept changing before its close could be tried", team.issue)
}
