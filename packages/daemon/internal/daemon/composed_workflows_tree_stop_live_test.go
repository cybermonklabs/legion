//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The composed rig owns its services and evidence directory.
func TestComposedBacklogStopsTheOpenCrossProjectGrandchild(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	f := newComposedOutside(t, "tree-stop-depth-two")
	f.sourceApp(f.other)
	f.home.boot()
	f.other.boot()
	db, err := pgx.ParseConfig(f.board.database)
	if err != nil {
		t.Fatal("stop precondition: cannot identify the scratch Dispatch database")
	}
	t.Logf("stop fixture: Dispatch database=%s on %s port %d, shared broker=%s", db.Database, db.Host, db.Port, f.board.natsURL)
	root := f.team(f.home, "Root with local work")
	executing := f.team(f.other, "Another team taking the child's work")
	child := f.issue(f.home, "Open child with local and outside work", "backlog", root.issue)
	grandchild := f.issue(f.other, "Open grandchild in the other project", "backlog", child.Key)
	rootView := treeStopSnapshot(f, f.home, "before-root", root.issue)
	childView := treeStopSnapshot(f, f.home, "before-child", child.Key)
	grandView := treeStopSnapshot(f, f.other, "before-grandchild", grandchild.Key)
	// The chain is read from Dispatch's own parent edges. The workflow snapshot's `children` is a
	// different relation: `readWorkflowChildren` lists only the children a task of the parent's
	// **plan** binds (`selectedWorkflowChildBindings`, and it returns early unless the plan is in
	// task form), so before any plan is registered it is empty for every issue, and a precondition
	// read off it could never pass here. The snapshot still answers the project and openness.
	parentOf := func(rig *personHandoverRig, key string) string {
		if got := rig.issue(key).Parent; got != nil {
			return *got
		}
		return ""
	}
	chain := []struct {
		key, parent, project string
		view                 dispatch.WorkflowSnapshot
	}{
		{root.issue, "", f.home.cfg.Project, rootView},
		{child.Key, root.issue, f.home.cfg.Project, childView},
		{grandchild.Key, child.Key, f.other.cfg.Project, grandView},
	}
	for _, at := range chain {
		// A rig that answered "" for every parent would read as a clean root chain, so the root's
		// own empty parent is checked beside the two edges that must be there.
		if got := parentOf(f.home, at.key); got != at.parent {
			t.Fatalf("stop precondition: Dispatch records the parent of %s as %q, want %q", at.key, got, at.parent)
		}
		if !at.view.Open || at.view.Project != at.project || at.view.Issue != at.key {
			t.Fatalf("stop precondition: %s stands as %+v, want it open in project %s", at.key, at.view, at.project)
		}
	}
	if grandView.Project == rootView.Project || parentOf(f.home, grandchild.Key) == root.issue {
		t.Fatalf("stop precondition: the grandchild must be two edges below the root and in another project: root=%s/%s grandchild=%s/%s parent=%s",
			rootView.Project, root.issue, grandView.Project, grandchild.Key, parentOf(f.home, grandchild.Key))
	}
	t.Logf("stop precondition: Dispatch enumerated %s/%s -> %s/%s -> %s/%s (depth=2, two parent edges), all open; broker=%s",
		rootView.Project, root.issue, childView.Project, child.Key, grandView.Project, grandchild.Key, f.board.natsURL)

	implementation := func(id string) map[string]any {
		task := composedOutsideTask(id)
		task["agent"] = "implementer"
		return task
	}
	for _, member := range []struct {
		rig   *personHandoverRig
		issue scratchIssue
		ids   []string
	}{
		{f.home, f.home.issue(root.issue), []string{"local"}},
		{f.home, child, []string{"local", "outside"}},
		{f.other, grandchild, []string{"local"}},
	} {
		member.rig.approve(member.issue.PrimaryArtifactID)
		document := member.rig.uploadDocument(member.issue.Key, "plan.md", composedPlanMarkdown(member.ids...))
		tasks := make([]map[string]any, 0, len(member.ids))
		for _, id := range member.ids {
			tasks = append(tasks, implementation(id))
		}
		body := composedPlanBody("owner", document, 1, tasks...)
		body["actor"] = map[string]string{"kind": "session", "id": dispatch.DaemonSession(member.rig.cfg.Project)}
		if member.issue.Key == root.issue {
			f.selectAs("plan-"+root.issue, root, root.issue, uuid.NewString(), body, http.StatusOK)
		} else {
			f.callWith(f.clients[member.rig], "plan-"+member.issue.Key, http.MethodPut,
				"/api/v2/issues/"+member.issue.Key+"/plans/"+uuid.NewString(), body, http.StatusOK)
		}
	}
	outsideSlot := f.workflow("outside-ready", child.Key).slot(t, "outside")
	if !outsideSlot.Ready || outsideSlot.Attempt != "" {
		t.Fatalf("stop precondition: outside work was not takeable: %+v", outsideSlot)
	}
	grant := f.requireDaemonTaskTake("outside-take", executing, child.Key, outsideSlot)
	outside := f.worker(f.other, child.Key, claim.RoleImplementer)
	if outside.start.Attempt != grant.Attempt || outside.start.Task != outsideSlot.Key || outside.start.TeamIssue != executing.issue {
		t.Fatalf("stop precondition: the outside worker did not receive its authenticated grant: start=%+v grant=%+v", outside.start, grant)
	}
	for _, descendant := range []struct {
		rig   *personHandoverRig
		issue scratchIssue
	}{{f.home, child}, {f.other, grandchild}} {
		key := descendant.issue.Key
		descendant.rig.addLabel(key, asPerson, "legion")
		descendant.rig.setStatus(key, "todo")
		settled(t, descendant.rig.d, "admit "+key+" into a slot", func(state api.State) bool {
			return slices.Contains(state.Admission.Active, key)
		})
		awaitDispatchStatus(t, f.board.base, key, "in_progress")
	}

	locals := []struct {
		rig      *personHandoverRig
		key      string
		worker   composedWorker
		launch   store.SavedTaskLaunch
		before   uint64
		stopped  phase.Phase
		launches int
	}{
		{rig: f.home, key: root.issue}, {rig: f.home, key: child.Key}, {rig: f.other, key: grandchild.Key},
	}
	for i := range locals {
		local := &locals[i]
		state := treeStopSnapshot(f, local.rig, "local-custody-"+local.key, local.key)
		if state.Plan == nil || !slices.ContainsFunc(state.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
			return task.ID == "local" && task.Agent == "implementer"
		}) {
			t.Fatalf("stop precondition: Dispatch did not register the named implementer of %s", local.key)
		}
		local.worker = f.worker(local.rig, local.key, claim.RoleImplementer)
		if local.worker.start.TeamIssue != local.key {
			t.Fatalf("stop precondition: %s has no live local worker: %+v", local.key, local.worker.start)
		}
		slot, attempt := treeStopCustody(t, treeStopSnapshot(f, local.rig, "local-start-"+local.key, local.key), local.worker)
		if slot.ID != "local" {
			t.Fatalf("stop precondition: worker on %s took %s, not its local task", local.key, slot.ID)
		}
		local.launch = treeStopLaunch(t, local.rig, local.worker, attempt.TeamRun)
		local.before = local.rig.record(local.key).Generation
		local.launches = len(f.workerRuntimes[local.rig].launchesFor(local.key))
		if local.before == 0 || local.launches == 0 || !treeStopWorkerLive(t, local.worker, local.launch) {
			t.Fatalf("stop precondition: no original live binding for %s: %+v", local.key, local.launch)
		}
	}
	slot, attempt := treeStopCustody(t, treeStopSnapshot(f, f.home, "outside-before-stop", child.Key), outside)
	outsideLaunch := treeStopLaunch(t, f.other, outside, executing.run)
	outsideLaunches := len(f.workerRuntimes[f.other].launchesFor(child.Key))
	if attempt.TeamRun != executing.run || attempt.TeamProject != f.other.cfg.Project || outsideLaunches == 0 ||
		!treeStopWorkerLive(t, outside, outsideLaunch) {
		t.Fatalf("stop precondition: no original live outside binding for %s: %+v %+v", child.Key, attempt, outsideLaunch)
	}

	t.Run("authority-label-removal", func(t *testing.T) {
		// The same authenticated non-controller must get the label-specific refusal, not a generic 403.
		client, session := f.architectClient(executing)
		probe := f.other.create(asPerson, "Label authority control", map[string]any{"parent": child.Key, "labels": []string{"legion"}})
		path := "/api/v2/issues/" + probe.Key
		body := map[string]any{"labels": []string{}}
		status, reply := dispatchAnswerWithClient(t, client, f.origin, http.MethodPatch, path, body, func(*http.Request) {})
		var refusal struct {
			Code string `json:"code"`
		}
		if status != http.StatusForbidden || json.Unmarshal(reply, &refusal) != nil || refusal.Code != "LEGION_LABEL_NOT_PERMITTED" {
			t.Fatalf("authority: non-controller %s removing the label of %s: HTTP %d %s", session, probe.Key, status, reply)
		}
		if after := f.other.issue(probe.Key); after.LastSeq != probe.LastSeq || !slices.Contains(after.Labels, "legion") {
			t.Fatalf("authority: refusal changed %s: %+v", probe.Key, after)
		}
		var allowed scratchIssue
		dispatchCallAs(t, f.board.base, http.MethodPatch, path, body, &allowed, asPerson)
		if allowed.LastSeq <= probe.LastSeq || slices.Contains(allowed.Labels, "legion") {
			t.Fatalf("authority control: the person did not remove the exact same label: %+v", allowed)
		}
	})

	park := f.home.setStatus(root.issue, "backlog")
	stop := f.home.newestEvent(root.issue, "issue.updated", func(event scratchEvent) bool {
		return event.Seq == park.LastSeq && event.status() == "backlog" && event.Actor == (scratchActor{Kind: "user", ID: "smoke"})
	})
	f.home.applied(stop)
	t.Logf("stop: applied person's root backlog event=%d sequence=%d", stop.ID, stop.Seq)

	stopped := t.Run("stop-ends-local-work-at-each-depth", func(t *testing.T) {
		for depth := range locals {
			local := &locals[depth]
			testwait.WithinPolling(t, 30*time.Second, testwait.Poll, fmt.Sprintf("stop: root %s to end the original process of %s (depth %d)", root.issue, local.key, depth), func() bool {
				row := treeStopLaunch(t, local.rig, local.worker, local.launch.TeamRun)
				return row.BindingID == local.launch.BindingID && row.EndedAt != nil && !treeStopWorkerAlive(t, local.worker)
			})
			got := local.rig.record(local.key)
			local.stopped = got.Phase
			if got.StoppedBy != root.issue || got.Generation != local.before {
				t.Errorf("stop: %s depth=%d names stop %q at generation %d, want %s at generation %d", local.key, depth, got.StoppedBy, got.Generation, root.issue, local.before)
			}
		}
		if after := treeStopSnapshot(f, f.other, "stopped-grandchild", grandchild.Key); !after.Open || after.Status == "done" {
			t.Errorf("stop: cross-project grandchild was closed, not left open: %+v", after)
		}
	})

	t.Run("stop-keeps-the-original-outside-attempt", func(t *testing.T) {
		state := treeStopSnapshot(f, f.home, "outside-after-stop", child.Key)
		afterSlot, afterAttempt := treeStopCustody(t, state, outside)
		afterLaunch := treeStopLaunch(t, f.other, outside, executing.run)
		if afterSlot.ReleaseID != slot.ReleaseID || afterAttempt.TeamRun != attempt.TeamRun || afterAttempt.TeamIssue != executing.issue ||
			!reflect.DeepEqual(afterAttempt.Launches, attempt.Launches) || afterLaunch.BindingID != outsideLaunch.BindingID ||
			!reflect.DeepEqual(afterLaunch.ProcessLocator, outsideLaunch.ProcessLocator) ||
			!treeStopWorkerLive(t, outside, afterLaunch) || len(f.workerRuntimes[f.other].launchesFor(child.Key)) != outsideLaunches {
			t.Fatalf("stop: the outside team's original attempt, binding, or process changed: slot=%+v attempt=%+v launch=%+v", afterSlot, afterAttempt, afterLaunch)
		}
		head := f.gitHome.Commit(t, "tree-stop-outside", map[string]string{"outside-result.txt": "work continues\n"}, "Complete the outside task while its source is stopped")
		receipt := f.report(outside, report.Facts{Summary: "The original outside worker finished during the backlog stop", Commit: head, Body: `{}`})
		if receipt.Status != report.Accepted || f.home.issue(root.issue).Status != "backlog" {
			t.Fatalf("stop: report from the original outside attempt not accepted during root backlog: %+v", receipt)
		}
		f.completed("outside-report-while-stopped", child.Key, outside, receipt)
	})

	// A successful own resume cannot establish that the root held stopped descendants unless the stop was observed first.
	if !stopped {
		t.Log("stop: root-only resume unmeasured: a local stop assertion failed")
		return
	}
	t.Run("stop-root-only-resume-leaves-descendants-stopped", func(t *testing.T) {
		resume := func(rig *personHandoverRig, key string, generation uint64) {
			t.Helper()
			moved := rig.setStatus(key, "todo")
			rig.applied(rig.newestEvent(key, "issue.updated", func(e scratchEvent) bool { return e.Seq == moved.LastSeq && e.status() == "todo" }))
			testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "stop control: "+key+" to resume its own work", func() bool {
				got := rig.record(key)
				return got.StoppedBy == "" && got.Generation == generation+1 && got.Phase != phase.Done
			})
		}
		resume(f.home, root.issue, locals[0].before)
		for _, local := range locals[1:] {
			got := local.rig.record(local.key)
			if got.StoppedBy != root.issue || got.Generation != local.before || got.Phase != local.stopped ||
				len(f.workerRuntimes[local.rig].launchesFor(local.key)) != local.launches {
				t.Errorf("stop: root-only resume changed %s: stop=%q generation=%d phase=%s", local.key, got.StoppedBy, got.Generation, got.Phase)
			}
		}
		// A display move is not a resume. Give the grandchild its own real transition to todo.
		if f.other.issue(grandchild.Key).Status == "todo" {
			shown := f.other.setStatus(grandchild.Key, "in_progress")
			f.other.applied(f.other.newestEvent(grandchild.Key, "issue.updated", func(e scratchEvent) bool { return e.Seq == shown.LastSeq }))
		}
		resume(f.other, grandchild.Key, locals[2].before)
	})
}

func treeStopSnapshot(f *composedOutside, rig *personHandoverRig, label, key string) dispatch.WorkflowSnapshot {
	f.t.Helper()
	body := f.callWith(f.clients[rig], label, http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil, http.StatusOK)
	var view dispatch.WorkflowSnapshot
	if err := json.Unmarshal(body, &view); err != nil || view.Issue != key || view.Revision <= 0 {
		f.t.Fatalf("stop: no current Dispatch workflow for %s: %s (%v)", key, body, err)
	}
	return view
}

func treeStopCustody(t *testing.T, view dispatch.WorkflowSnapshot, worker composedWorker) (dispatch.WorkflowTaskSlot, dispatch.WorkflowAttempt) {
	t.Helper()
	s := worker.start
	slot := slices.IndexFunc(view.Tasks, func(task dispatch.WorkflowTaskSlot) bool { return task.Key == s.Task })
	idx := slices.IndexFunc(view.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.ID == s.Attempt })
	if slot < 0 || idx < 0 {
		t.Fatalf("stop: Dispatch did not enumerate original task %s and attempt %s in %s", s.Task, s.Attempt, view.Issue)
	}
	task, attempt := view.Tasks[slot], view.Attempts[idx]
	if task.Attempt != attempt.ID || task.TeamRun != attempt.TeamRun || task.ClosedAt != nil || !attempt.Current ||
		len(attempt.Launches) != 1 || attempt.Launches[0].Session != s.Session || attempt.Launches[0].Number != s.Launch || attempt.Launches[0].Retired {
		t.Fatalf("stop: original custody changed: task=%+v attempt=%+v", task, attempt)
	}
	return task, attempt
}

func treeStopLaunch(t *testing.T, rig *personHandoverRig, worker composedWorker, teamRun string) store.SavedTaskLaunch {
	t.Helper()
	s := worker.start
	launch := claim.TaskLaunch{Issue: s.Issue, Task: s.Task, Attempt: s.Attempt, Launch: s.Launch}
	row, err := openOutboxStore(t, rig.pool).ReadTaskLaunch(t.Context(), launch, teamRun)
	if err != nil || row.Attempt != s.Attempt || row.BindingID == "" {
		t.Fatalf("stop: no exact saved launch for %+v team run %s: %+v (%v)", launch, teamRun, row, err)
	}
	return row
}

func treeStopWorkerAlive(t *testing.T, worker composedWorker) bool {
	t.Helper()
	ticks, running, err := startTicks(worker.start.PID)
	if err != nil {
		t.Fatalf("stop: read process %d: %v", worker.start.PID, err)
	}
	return running && ticks == worker.start.StartTicks
}

func treeStopWorkerLive(t *testing.T, worker composedWorker, row store.SavedTaskLaunch) bool {
	t.Helper()
	return row.EndedAt == nil && row.ProcessLocator != nil && row.Session == worker.start.Session &&
		row.ProcessGeneration == worker.start.Generation && treeStopWorkerAlive(t, worker)
}
