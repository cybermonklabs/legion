package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// liveTaskWork is the task custody the board holds for an issue whose plan an owner selected with a role on each
// task, as Dispatch's workflow store holds it (envoy dispatch/workflowstore: task_plan.go SyncTaskPlan,
// task_custody.go, task_snapshot.go): a slot per task, the attempts teams took of them and the launches the daemon
// confirmed of each attempt. Since #13801 the daemon starts a phase worker only for such a task
// (workflow/catch_up.go claimReady gives a ready non-architect claim no step), so an issue a test seeds into its
// phase holds such a plan in Dispatch.
type liveTaskWork struct {
	plan     dispatch.WorkflowPlan
	slots    []*liveTaskSlot
	attempts []*liveTaskAttempt
	requests map[string]liveTaskRequest
	reads    int
	takes    int
	// childChanges holds, for each child of the issue, the issue's read count at the child's latest custody change.
	childChanges map[string]int
	// waitsOnChildren makes the board fail the test on a take of a task of the issue while a child its plan
	// delegates to is open (failTakesWhileChildOpen).
	waitsOnChildren bool
}

// liveTaskSlot is one workflow_task_slots row: its readiness revision, the attempt that holds it, its release and the
// result attempt its last release kept.
type liveTaskSlot struct {
	task      dispatch.WorkflowTask
	readiness int64
	attempt   string
	result    string
	closedAt  *time.Time
	releaseID string
	needsMet  bool
}

// liveTaskRequest is the take a request_id made (task_custody.go TakeTask): its replay grants the same attempt.
type liveTaskRequest struct {
	attempt, task, team string
	readiness           int64
}

// liveTaskAttempt is one task attempt a team took; report is the receipt of the report its worker sent, which the
// workflow snapshot answers as the attempt's report, and decision the task decision Dispatch recorded for it
// (reportTask).
type liveTaskAttempt struct {
	id, task, team, previous string
	launches                 []*liveTaskLaunch
	report                   *report.Receipt
	decision                 report.TaskDecision
}

// liveTaskLaunch is one workflow_run_launches row of a task attempt, as ConfirmTaskLaunch writes it.
type liveTaskLaunch struct {
	number                    uint64
	bindingID, session, agent string
	placement                 report.Placement
	readiness                 int64
	durable, retired          bool
	result                    string
	model                     *string
	endedAt                   *time.Time
	scopeEnd                  *report.TaskScopeEnd
	text                      *report.SavedTaskText
}

// selectTaskPlan holds the workflow of key as Dispatch holds an owner's selected plan of tasks: each task's slot at
// readiness revision 1, open and held by no team (SyncTaskPlan). A task that binds a child issue (child_issue) is
// the parent's delegation to it: its slot is never ready, and a task that needs it waits until the child closes.
func (b *liveDispatch) selectTaskPlan(key string, tasks []dispatch.WorkflowTask) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, held := b.issues[key]; !held {
		b.t.Fatalf("select a task plan of %s, an issue the Dispatch stand-in does not hold", key)
	}
	if b.taskWork == nil {
		b.taskWork = map[string]*liveTaskWork{}
	}
	artifact, version := uuid.NewString(), 1
	work := &liveTaskWork{
		plan: dispatch.WorkflowPlan{ID: uuid.NewString(), Generation: 1, Source: "owner", ArtifactID: &artifact, Version: &version,
			Tasks: slices.Clone(tasks)},
		requests: map[string]liveTaskRequest{},
	}
	for _, task := range tasks {
		work.slots = append(work.slots, &liveTaskSlot{task: task, readiness: 1})
	}
	for _, slot := range work.slots {
		slot.needsMet = b.needsMetLocked(work, slot)
	}
	b.taskWork[key] = work
}

// failTakesWhileChildOpen makes the board fail the test on each take of a task of key it receives while a child that
// key's plan delegates to is open, whenever the take comes (serveTaskWork), and says whether the board holds a task
// plan of key at all.
func (b *liveDispatch) failTakesWhileChildOpen(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	work := b.taskWork[key]
	if work == nil {
		return false
	}
	work.waitsOnChildren = true
	return true
}

// taskTakes counts every take request the board received for a task of key, granted or refused.
func (b *liveDispatch) taskTakes(key string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if work := b.taskWork[key]; work != nil {
		return work.takes
	}
	return 0
}

// readSinceChildChanges says whether the board answered a read of key's workflow after the latest custody change of
// each of children. Each such change sends key a task dependency wake (publishLocked), on which the daemon reloads key.
// A child whose custody never changed has no such read.
func (b *liveDispatch) readSinceChildChanges(key string, children []string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	work := b.taskWork[key]
	if work == nil {
		return false
	}
	for _, child := range children {
		if at, changed := work.childChanges[child]; !changed || work.reads <= at {
			return false
		}
	}
	return true
}

// liveTaskSlotKey keys a task's slot as Dispatch does (envoy dispatch/workflowstore/task_plan.go:43-51 PlanTask.TaskKey)
// and the daemon reads it (task_workflow_import.go:833-835 importedTaskKey): by its block, else "default/" and its ID.
// The board's plans hold no slot key of their own.
func liveTaskSlotKey(task dispatch.WorkflowTask) string {
	if task.BlockID != "" {
		return task.BlockID
	}
	return "default/" + task.ID
}

func (w *liveTaskWork) slot(key string) *liveTaskSlot {
	for _, slot := range w.slots {
		if liveTaskSlotKey(slot.task) == key {
			return slot
		}
	}
	return nil
}

func (w *liveTaskWork) attempt(id string) *liveTaskAttempt {
	for _, attempt := range w.attempts {
		if attempt.id == id {
			return attempt
		}
	}
	return nil
}

// lastAttempt is the task's latest attempt: the previous_attempt of its next one.
func (w *liveTaskWork) lastAttempt(task string) *liveTaskAttempt {
	var last *liveTaskAttempt
	for _, attempt := range w.attempts {
		if attempt.task == task {
			last = attempt
		}
	}
	return last
}

// childOpenLocked says whether the child a delegation names is still open, as Dispatch's verified close of it
// (task_dependency_results.go) reads it: a child the board does not hold done.
func (b *liveDispatch) childOpenLocked(child string) bool {
	issue, held := b.issues[child]
	return !held || issue.status != record.DoneStatus
}

// openChildLocked names the first child that work's plan delegates to and that is still open, or "".
func (b *liveDispatch) openChildLocked(work *liveTaskWork) string {
	for _, task := range work.plan.Tasks {
		if task.ChildIssue != "" && b.childOpenLocked(task.ChildIssue) {
			return task.ChildIssue
		}
	}
	return ""
}

// needsMetLocked says whether each task a slot needs stands: a delegation once its child closed. No seeded task needs
// another role's task, so the board reads no task report for a need.
func (b *liveDispatch) needsMetLocked(work *liveTaskWork, slot *liveTaskSlot) bool {
	for _, need := range slot.task.Needs {
		i := slices.IndexFunc(work.plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == need })
		if i < 0 || work.plan.Tasks[i].ChildIssue == "" || b.childOpenLocked(work.plan.Tasks[i].ChildIssue) {
			return false
		}
	}
	return true
}

// refreshTaskReadinessLocked raises the readiness revision of each slot whose needs came to stand or fell, as
// Dispatch's TaskReadinessChanged does for the dependents of a changed input. TaskReadinessChanged only updates the
// slots' rows and appends no event (envoy dispatch/workflowstore/task_plan.go:472-529), so the board publishes
// nothing for it: a parent hears of its child's close through the task dependency wake of the child's own close event
// (outbox/publisher.go:1500), which closeDelegatedChildLocked stores and publishes.
func (b *liveDispatch) refreshTaskReadinessLocked(key string) {
	work := b.taskWork[key]
	if work == nil {
		return
	}
	for _, slot := range work.slots {
		if met := b.needsMetLocked(work, slot); met != slot.needsMet {
			slot.needsMet = met
			slot.readiness++
		}
	}
}

// custodyChangedLocked raises the readiness revision of a slot whose custody changed and of each slot that needs it
// (workflowstore custodyChanged, task_plan.go TaskReadinessChanged), and announces the change by the daemon's session,
// as mutateTeamTask does (envoy api/workflow_tasks.go:289-293).
func (b *liveDispatch) custodyChangedLocked(key string, work *liveTaskWork, changed *liveTaskSlot) {
	changed.readiness++
	for _, slot := range work.slots {
		if slot != changed && slices.Contains(slot.task.Needs, changed.task.ID) {
			slot.readiness++
		}
	}
	b.announceTaskChangeLocked(key, changed.task.ID, map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)})
}

// announceTaskChangeLocked appends the workflow.task.changed event of key's task by actor, publishes it as Dispatch's
// outbox does, and notes the change for key's parent, to which the event sends a task dependency wake
// (readSinceChildChanges).
func (b *liveDispatch) announceTaskChangeLocked(key, task string, actor map[string]string) {
	_, raw, id := b.writeEventLocked(key, b.lastSeq(key)+1, report.TaskChangedEvent, actor, func() map[string]any {
		return map[string]any{"task": task}
	})
	b.publishLocked(b.t, key, report.TaskChangedEvent, raw, id)
	if parent := b.taskWork[b.issues[key].parent]; parent != nil {
		if parent.childChanges == nil {
			parent.childChanges = map[string]int{}
		}
		parent.childChanges[key] = parent.reads
	}
}

// closeDelegatedChildLocked stores and publishes the close of key when its parent's task plan delegates a task to it,
// as Dispatch does for a status write that makes an issue done: it appends issue.closed, whose payload is the issue
// with its status changed and an ordinary close mark by its writer (envoy dispatch/api/core/issue_patch.go:1270-1273,
// 1293-1301; issue_close.go:176-178), and the outbox sends that event on the issue's own subject and as a task
// dependency wake to each ancestor (publishLocked). The board leaves the close of any other issue to the test that
// places it, as before: those tests send the events they read themselves.
func (b *liveDispatch) closeDelegatedChildLocked(key string) {
	work := b.taskWork[b.issues[key].parent]
	if work == nil || !slices.ContainsFunc(work.plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ChildIssue == key }) {
		return
	}
	actor := map[string]string{"kind": "user", "id": "operator"}
	_, raw, id := b.writeEventLocked(key, b.lastSeq(key)+1, "issue.closed", actor, func() map[string]any {
		body := b.issueBody(key)
		body["changed"] = []string{"status"}
		body["close"] = map[string]any{"disposition": "ordinary", "request_id": nil, "actor": actor}
		return body
	})
	b.publishLocked(b.t, key, "issue.closed", raw, id)
}

// publishLocked sends the event id of key, raw, through the board's publish hook as Dispatch's outbox sends a stored
// event: on the issue's own subject (envoy dispatch/outbox/publisher.go:2499, LegacyDispatchIssueSubject), whose
// workflow.task.changed makes the daemon reload the issue (daemon intake/task_issue.go:1004-1006). An event that
// changes task dependencies, as workflow.task.changed, workflow.report.accepted and issue.closed do
// (publisher.go:1499-1501), also goes to each ancestor of the issue as a task dependency wake (publisher.go:1393-1404,
// 1436-1451; ancestry in readTaskDependentIssues, :1604-1617; the envelope in taskDependentDestination, :1655-1672),
// which makes the daemon reload the ancestor (intake/task_issue.go:987-999). The board holds no blocked_by link and no
// plan that depends on another issue, so it wakes no other issue. It publishes no event its history does not hold (raw
// is nil).
func (b *liveDispatch) publishLocked(t testing.TB, key, kind string, raw json.RawMessage, id int64) {
	if b.publish == nil || raw == nil {
		return
	}
	eventID := fmt.Sprintf("dispatch-%d", id)
	if err := b.publish("notifications.dispatch.issue."+key+"."+kind, eventID, eventID, string(raw)); err != nil {
		t.Errorf("publish the %s event %d of %s: %v", kind, id, key, err)
	}
	if kind != report.TaskChangedEvent && kind != report.Event && kind != "issue.closed" {
		return
	}
	walked := map[string]bool{key: true}
	for ancestor := b.issues[key].parent; ancestor != "" && !walked[ancestor]; ancestor = b.issues[ancestor].parent {
		walked[ancestor] = true
		if _, held := b.issues[ancestor]; !held {
			return
		}
		wake, err := json.Marshal(report.NewTaskDependencyWake(id, ancestor, b.project))
		if err != nil {
			t.Errorf("encode the task dependency wake of %s for event %d of %s: %v", ancestor, id, key, err)
			return
		}
		subject := "notifications.dispatch.issue." + b.project + "." + ancestor + "." + report.TaskDependencyChangedEvent
		if err := b.publish(subject, eventID, eventID+":dependency:"+ancestor, string(wake)); err != nil {
			t.Errorf("publish the task dependency wake of %s for event %d of %s: %v", ancestor, id, key, err)
		}
	}
}

// liveBoardPublication is one envelope the board sent through its publish hook.
type liveBoardPublication struct {
	subject, eventID, dedupeKey, payload string
}

// taskSlotReadyLocked answers ready as readyForTaskInputs does (envoy dispatch/workflowstore/task_custody.go:363-389)
// for a slot no team holds: not while its result attempt's pass stands.
func (b *liveDispatch) taskSlotReadyLocked(key string, work *liveTaskWork, slot *liveTaskSlot) bool {
	result := work.attempt(slot.result)
	return b.issues[key].status != record.DoneStatus && slot.closedAt == nil && slot.attempt == "" &&
		slot.task.ChildIssue == "" && b.needsMetLocked(work, slot) && (result == nil || !work.passStands(slot, result))
}

// passStands answers pass_stands as attemptPassStands does (envoy dispatch/workflowstore/task_snapshot.go:1766-1775):
// the attempt is the task's result attempt, which is the attempt that holds the slot, else the one its release kept
// (TaskResultAttempt, :598-607), and it holds a report with a pass decision. The merge exception at :1771-1773 applies
// only to a generated production check (ProductionSource, task_generated_roles.go:221-233, a task keyed
// generated/production/...), and the board's plans hold no such task, so a task that merges its pull request is no
// exception. The board's attempts hold no inputs, so InputsCurrent holds (task_snapshot.go:1615-1626), and no board task
// is a check whose report misses a merge-check head (task_generated_roles.go:353-356).
func (w *liveTaskWork) passStands(slot *liveTaskSlot, attempt *liveTaskAttempt) bool {
	result := slot.attempt
	if result == "" {
		result = slot.result
	}
	return result == attempt.id && attempt.report != nil && attempt.decision == report.TaskPass
}

// taskSlotLaunchReadyLocked answers launch_ready as workflowstore LaunchAllowed does (task_custody.go:313-326): the
// open issue's current attempt may confirm a launch until it holds a report.
func (b *liveDispatch) taskSlotLaunchReadyLocked(key string, work *liveTaskWork, slot *liveTaskSlot) bool {
	held := work.attempt(slot.attempt)
	return b.issues[key].status != record.DoneStatus && held != nil && held.report == nil
}

// taskSnapshotLocked sets plan, tasks, attempts, parent and children of a workflow snapshot from the task custody
// the board holds, as readTaskWorkflowFacts and readWorkflowChildren answer them (task_snapshot.go,
// workflow_snapshot_facts.go). The step attempts of the issue follow the task attempts.
func (b *liveDispatch) taskSnapshotLocked(key string, snapshot map[string]any) {
	issue := b.issues[key]
	if parent := b.taskWork[issue.parent]; parent != nil {
		for _, task := range parent.plan.Tasks {
			if task.ChildIssue == key {
				snapshot["parent"] = dispatch.WorkflowTaskReference{Issue: issue.parent, TaskKey: liveTaskSlotKey(task)}
			}
		}
	}
	work := b.taskWork[key]
	if work == nil {
		return
	}
	work.reads++
	b.refreshTaskReadinessLocked(key)
	slots := make([]dispatch.WorkflowTaskSlot, 0, len(work.slots))
	children := []dispatch.WorkflowChild{}
	for _, slot := range work.slots {
		answered := dispatch.WorkflowTaskSlot{ID: slot.task.ID, Key: liveTaskSlotKey(slot.task), Role: slot.task.Role,
			ReadinessRevision: slot.readiness, Attempt: slot.attempt, ClosedAt: slot.closedAt,
			Ready: b.taskSlotReadyLocked(key, work, slot), LaunchReady: b.taskSlotLaunchReadyLocked(key, work, slot)}
		if held := work.attempt(slot.attempt); held != nil {
			answered.TeamRun = held.team
		}
		if slot.closedAt != nil {
			answered.ReleaseID = slot.releaseID
		}
		if child := slot.task.ChildIssue; child != "" {
			state := dispatch.WorkflowIssueState{Issue: child, Status: b.issues[child].status, Open: b.childOpenLocked(child)}
			answered.Child = &state
			children = append(children, dispatch.WorkflowChild{WorkflowIssueState: state, TaskKey: answered.Key, Labeled: b.issues[child].handed})
		}
		slots = append(slots, answered)
	}
	attempts := make([]any, 0, len(work.attempts))
	for _, attempt := range work.attempts {
		slot := work.slot(attempt.task)
		launches := make([]any, 0, len(attempt.launches))
		for _, launch := range attempt.launches {
			answered := map[string]any{"number": launch.number, "retired": launch.retired, "execution_model": launch.model,
				"ended_at": launch.endedAt, "placement": launch.placement, "binding_id": launch.bindingID, "readiness_revision": launch.readiness}
			if launch.scopeEnd != nil {
				answered["scope_ended_at"] = launch.scopeEnd.At
			}
			for field, value := range map[string]string{"session": launch.session, "agent_key": launch.agent, "result": launch.result} {
				if value != "" {
					answered[field] = value
				}
			}
			if launch.durable {
				answered["report_write_route"] = report.DurableWriteRoute
			}
			launches = append(launches, answered)
		}
		answered := map[string]any{"id": attempt.id, "task": slot.task.ID, "task_key": attempt.task, "team_run": attempt.team,
			"team_project": b.project, "plan_id": work.plan.ID, "plan_version": *work.plan.Version, "definition": livePlanTaskAnswer(slot.task, false),
			"inputs": []any{}, "launches": launches, "current": slot.attempt == attempt.id, "pass_stands": work.passStands(slot, attempt), "delivered": false,
			"independent_for": []any{}, "findings": []any{}}
		if attempt.previous != "" {
			answered["previous_attempt"] = attempt.previous
		}
		if attempt.report != nil {
			answered["report"] = *attempt.report
		}
		if attempt.decision != "" {
			answered["decision"] = attempt.decision
		}
		attempts = append(attempts, answered)
	}
	tasks := make([]any, 0, len(work.plan.Tasks))
	for _, task := range work.plan.Tasks {
		tasks = append(tasks, livePlanTaskAnswer(task, true))
	}
	snapshot["plan"] = map[string]any{"id": work.plan.ID, "issue": key, "generation": work.plan.Generation, "source": work.plan.Source,
		"artifact_id": work.plan.ArtifactID, "version": work.plan.Version, "tasks": tasks}
	snapshot["tasks"] = slots
	snapshot["attempts"] = append(attempts, b.stepAttemptsLocked(key)...)
	snapshot["children"] = children
}

// livePlanTaskAnswer answers a task of the selected plan as planRecord shapes it (PlanTask), or as an attempt's
// definition (AttemptPlanTask), which names no attesters.
func livePlanTaskAnswer(task dispatch.WorkflowTask, inPlan bool) map[string]any {
	answer := map[string]any{"id": task.ID, "needs": task.Needs, "guidance": map[string]any{"skills": "", "docs": ""}, "role_prompt": nil}
	if inPlan {
		answer["attesters"] = nil
	}
	for field, value := range map[string]string{"block_id": task.BlockID, "role": task.Role, "type": task.Type, "agent": task.Agent,
		"child_issue": task.ChildIssue} {
		if value != "" {
			answer[field] = value
		}
	}
	if task.Merges != nil {
		answer["merges"] = *task.Merges
	}
	if task.Workspace != nil {
		answer["workspace"] = *task.Workspace
	}
	return answer
}

// serveTaskWork answers the daemon's task custody calls on an issue whose task plan the board holds, as Dispatch's
// routes do (envoy api/workflow_tasks.go, workflow_reports.go): a take, a release's close and open, and the
// confirmation, the authorization, the execution and the retirement of a launch of a task attempt. It leaves every
// other call, and a launch of a step run, to the rest of the board.
func (b *liveDispatch) serveTaskWork(key string, w http.ResponseWriter, req *http.Request) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	work := b.taskWork[key]
	if work == nil {
		return false
	}
	path := req.URL.Path
	if rest, ok := strings.CutPrefix(path, "/api/v2/issues/"+key+"/tasks/"); ok && req.Method == http.MethodPost {
		// A task key may hold a slash, as "default/<id>" does, so the operation is read from the end of the path.
		if task, take := strings.CutSuffix(rest, "/take"); take {
			work.takes++
			if child := b.openChildLocked(work); work.waitsOnChildren && child != "" {
				b.t.Errorf("Dispatch request = take of %s task %s while its child %s is open: a parent with an open child starts no phase and no role of it works (dispatch://INFRA-3320 R9)",
					key, task, child)
			}
			b.takeTaskLocked(key, work, task, w, req)
		} else if task, closing := strings.CutSuffix(rest, "/release/close"); closing {
			b.closeTaskLocked(key, work, task, w, req)
		} else if task, opening := strings.CutSuffix(rest, "/release/open"); opening {
			b.openTaskLocked(key, work, task, w, req)
		} else {
			return false
		}
		return true
	}
	rest, ok := strings.CutPrefix(path, "/api/v2/issues/"+key+"/runs/")
	parts := strings.Split(rest, "/")
	if !ok || len(parts) < 3 || parts[1] != "launches" || work.attempt(parts[0]) == nil {
		return false
	}
	attempt := work.attempt(parts[0])
	number, err := strconv.ParseUint(parts[2], 10, 64)
	if err != nil || number == 0 {
		answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "the launch number must be a positive integer")
		return true
	}
	switch {
	case len(parts) == 4 && parts[3] == "execution" && req.Method == http.MethodPut:
		b.putTaskLaunchExecutionLocked(key, work, attempt, number, w, req)
	case len(parts) != 3:
		return false
	case req.Method == http.MethodPut:
		b.confirmTaskLaunchLocked(key, work, attempt, number, w, req)
	case req.Method == http.MethodGet:
		b.authorizeTaskLaunchLocked(key, work, attempt, number, w, req)
	case req.Method == http.MethodDelete:
		b.retireTaskLaunchLocked(attempt, number, w, req)
	default:
		return false
	}
	return true
}

func (b *liveDispatch) answerTaskLocked(w http.ResponseWriter, req *http.Request, answer any) {
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch answer to %s %s: %v", req.Method, req.URL.Path, err)
	}
}

func liveTaskConflict(w http.ResponseWriter, message string) {
	answerRefusal(w, http.StatusConflict, "RUN_REPORT_CONFLICT", message)
}

func liveTaskInput(w http.ResponseWriter, message string) {
	answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", message)
}

func liveTaskMissing(w http.ResponseWriter, message string) {
	answerRefusal(w, http.StatusNotFound, "RUN_REPORT_NOT_FOUND", message)
}

// takeTaskLocked answers POST /api/v2/issues/{key}/tasks/{task}/take as TakeTask does (task_custody.go:70): the
// same request again is granted its attempt while that attempt still holds the slot; a new request takes a ready
// slot at its readiness revision and opens the task's next attempt. The board models no outside team.
func (b *liveDispatch) takeTaskLocked(key string, work *liveTaskWork, task string, w http.ResponseWriter, req *http.Request) {
	var take report.TaskTake
	if err := json.NewDecoder(req.Body).Decode(&take); err != nil {
		liveTaskInput(w, "the take is no JSON object: "+err.Error())
		return
	}
	switch {
	case !liveUUID(take.TeamRun) || !liveUUID(take.RequestID):
		liveTaskInput(w, "team_run and request_id must be UUIDs")
		return
	case take.ReadinessRevision < 1:
		liveTaskInput(w, "readiness_revision must be positive")
		return
	case take.TeamIssue != "" && take.TeamIssue != key:
		b.t.Errorf("Dispatch request = take of %s task %s for the outside team of %s, which the stand-in does not model", key, task, take.TeamIssue)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	case take.HeldAttempt != "":
		liveTaskInput(w, "held_attempt requires an outside team")
		return
	}
	slot := work.slot(task)
	if slot == nil {
		liveTaskMissing(w, "the task is not in the selected plan")
		return
	}
	if prior, found := work.requests[take.RequestID]; found {
		if slot.closedAt != nil || slot.attempt != prior.attempt || prior.task != task || prior.team != take.TeamRun ||
			prior.readiness != take.ReadinessRevision || len(take.DependencyInputs) != 0 {
			liveTaskConflict(w, "the request took another attempt")
			return
		}
		b.answerTaskLocked(w, req, report.TaskGrant{Task: task, Attempt: prior.attempt, TeamRun: prior.team})
		return
	}
	if held := work.attempt(slot.attempt); held != nil && held.team != take.TeamRun {
		liveTaskConflict(w, "another team holds the task")
		return
	}
	if !b.taskSlotReadyLocked(key, work, slot) || slot.readiness != take.ReadinessRevision || len(take.DependencyInputs) != 0 {
		liveTaskConflict(w, "the task is not ready at that readiness revision")
		return
	}
	attempt := &liveTaskAttempt{id: uuid.NewString(), task: task, team: take.TeamRun}
	if last := work.lastAttempt(task); last != nil {
		attempt.previous = last.id
	}
	work.attempts = append(work.attempts, attempt)
	work.requests[take.RequestID] = liveTaskRequest{attempt: attempt.id, task: task, team: take.TeamRun, readiness: take.ReadinessRevision}
	slot.attempt = attempt.id
	b.custodyChangedLocked(key, work, slot)
	b.answerTaskLocked(w, req, report.TaskGrant{Task: task, Attempt: attempt.id, TeamRun: take.TeamRun})
}

// taskLaunchEnds names the launches of each attempt of a task that are not retired, and those retired with a result
// (task_custody.go:430).
func taskLaunchEnds(work *liveTaskWork, task string) (active, recorded []report.LaunchEnd) {
	active, recorded = []report.LaunchEnd{}, []report.LaunchEnd{}
	for _, attempt := range work.attempts {
		if attempt.task != task {
			continue
		}
		for _, launch := range attempt.launches {
			end := report.LaunchEnd{Attempt: attempt.id, Number: int64(launch.number), Result: launch.result}
			if !launch.retired {
				active = append(active, end)
			} else if end.Result != "" {
				recorded = append(recorded, end)
			}
		}
	}
	return active, recorded
}

// heldTaskReleaseLocked checks that the team releasing a slot owns it (workflow_tasks.go heldTaskRelease): the
// attempt that holds it, else the task's latest attempt, is the team's.
func heldTaskReleaseLocked(work *liveTaskWork, slot *liveTaskSlot, task, team string, w http.ResponseWriter) bool {
	if slot.attempt == "" && slot.closedAt != nil {
		liveTaskConflict(w, "the task is closed and no team holds it")
		return false
	}
	owner := work.attempt(slot.attempt)
	if owner == nil {
		owner = work.lastAttempt(task)
	}
	if owner == nil || owner.team != team {
		liveTaskConflict(w, "the team does not hold the task")
		return false
	}
	return true
}

// closeTaskLocked answers POST .../tasks/{task}/release/close as Dispatch's close route and CloseTask do
// (workflow_tasks.go:438, task_custody.go:515): the slot closes once, at the release ID given or a new one, and the
// answer names each launch of the task the caller must end.
func (b *liveDispatch) closeTaskLocked(key string, work *liveTaskWork, task string, w http.ResponseWriter, req *http.Request) {
	var input report.TaskCloseInput
	if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
		liveTaskInput(w, "the close is no JSON object: "+err.Error())
		return
	}
	if input.ReleaseID != "" && !liveUUID(input.ReleaseID) {
		liveTaskInput(w, "release_id must be a UUID")
		return
	}
	slot := work.slot(task)
	if slot == nil {
		liveTaskMissing(w, "the task is not in the selected plan")
		return
	}
	if input.TeamRun == "" && input.Attempt == "" {
		switch {
		case input.ReleaseID != "":
			liveTaskInput(w, "release_id requires a held task attempt")
			return
		case slot.attempt != "":
			liveTaskConflict(w, "a team holds the task")
			return
		}
	} else {
		if !liveUUID(input.TeamRun) || !liveUUID(input.Attempt) {
			liveTaskInput(w, "team_run and attempt must be UUIDs")
			return
		}
		if !heldTaskReleaseLocked(work, slot, task, input.TeamRun, w) {
			return
		}
		if slot.attempt != input.Attempt {
			liveTaskConflict(w, "the attempt does not hold the task")
			return
		}
	}
	active, _ := taskLaunchEnds(work, task)
	if slot.closedAt == nil && (input.ReleaseID == "" || slot.releaseID != input.ReleaseID) {
		now := time.Now().UTC()
		slot.closedAt, slot.releaseID = &now, input.ReleaseID
		if slot.releaseID == "" {
			slot.releaseID = uuid.NewString()
		}
		b.custodyChangedLocked(key, work, slot)
	}
	b.answerTaskLocked(w, req, report.TaskRelease{Task: task, ReleaseID: slot.releaseID, ClosedAt: slot.closedAt, Launches: active,
		ScopeEndCensus: true})
}

// openTaskLocked answers POST .../tasks/{task}/release/open as Dispatch's open route and OpenTask do
// (workflow_tasks.go:485, task_custody.go:564): for the same release and an end proof naming each launch the close
// named, it retires every launch of the task and frees the slot.
func (b *liveDispatch) openTaskLocked(key string, work *liveTaskWork, task string, w http.ResponseWriter, req *http.Request) {
	var input report.TaskOpenInput
	if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
		liveTaskInput(w, "the open is no JSON object: "+err.Error())
		return
	}
	if !liveUUID(input.ReleaseID) || input.TeamRun != "" && !liveUUID(input.TeamRun) {
		liveTaskInput(w, "release_id and team_run must be UUIDs")
		return
	}
	slot := work.slot(task)
	if slot == nil {
		liveTaskMissing(w, "the task is not in the selected plan")
		return
	}
	if input.TeamRun == "" {
		switch {
		case input.VerifiedTeamStop:
			liveTaskInput(w, "verified_team_stop requires a team")
			return
		case slot.attempt != "":
			liveTaskConflict(w, "a team holds the task")
			return
		}
	} else {
		if !heldTaskReleaseLocked(work, slot, task, input.TeamRun, w) {
			return
		}
		if input.VerifiedTeamStop {
			liveTaskConflict(w, "a daemon cannot attest a verified team stop")
			return
		}
	}
	if slot.releaseID != input.ReleaseID {
		liveTaskConflict(w, "the task was closed by another release")
		return
	}
	if slot.closedAt == nil {
		b.answerTaskLocked(w, req, report.TaskRelease{Task: task, ReleaseID: slot.releaseID, Launches: []report.LaunchEnd{}})
		return
	}
	active, recorded := taskLaunchEnds(work, task)
	if input.Ended == nil || len(active) != len(input.Ended) {
		liveTaskConflict(w, "the end proof must name each launch that requires an end")
		return
	}
	for _, end := range active {
		launch := work.attempt(end.Attempt).launch(uint64(end.Number))
		if launch.bindingID != "" && launch.endedAt != nil && slices.Contains(input.Ended, end) {
			continue
		}
		end.BindingID = launch.bindingID
		if end.BindingID == "" || !slices.Contains(input.Ended, end) {
			liveTaskConflict(w, "a confirmed launch is missing from the end proof")
			return
		}
	}
	for _, attempt := range work.attempts {
		if attempt.task != task {
			continue
		}
		for _, launch := range attempt.launches {
			launch.retired = true
		}
	}
	// OpenTask keeps the released attempt as the slot's result when its decision is pass (task_custody.go:616-622).
	if released := work.attempt(slot.attempt); released != nil && released.decision == report.TaskPass {
		slot.result = released.id
	}
	slot.attempt, slot.closedAt = "", nil
	b.custodyChangedLocked(key, work, slot)
	b.answerTaskLocked(w, req, report.TaskRelease{Task: task, ReleaseID: slot.releaseID, Launches: recorded})
}

func (a *liveTaskAttempt) launch(number uint64) *liveTaskLaunch {
	for _, launch := range a.launches {
		if launch.number == number {
			return launch
		}
	}
	return nil
}

func (a *liveTaskAttempt) latest() *liveTaskLaunch {
	if len(a.launches) == 0 {
		return nil
	}
	return a.launches[len(a.launches)-1]
}

// reportTask holds the report the worker of the role's task of key sends from its current launch, as Dispatch accepts
// a task report on an open issue (envoy dispatch/api/workflow_tasks.go taskReportFor, workflow_reports.go
// acceptRunReport):
//   - It is bound to the current attempt's latest launch, which holds a session and a placement and is not retired
//     (workflow_tasks.go:1326-1338).
//   - Its facts hold a summary (:1356-1358), the implement handoff body of one JSON object that an implementer's
//     report must carry (:1359-1367, report.ValidateBody), and the exact commit a task that produces work must name
//     (taskReportDecision, :1167-1168): the launch's placed revision, else head, the revision the caller says the
//     worker's checkout is at.
//   - Dispatch keeps the handoff first, sets its ID and version on the receipt and queues its handoff.recorded event
//     (workflow_reports.go:1123-1130; handoffs.go:136-140), then keeps the receipt of status accepted that names the
//     issue, the attempt as its run, the launch and its session (:1115, 1131).
//   - It records the attempt's pass decision, as a report with no verdict decides (workflow_tasks.go:1209-1212;
//     RecordTaskDecision, workflowstore/task_rounds.go:105-119), which raises the readiness revision of the task's slot
//     and of each slot that needs it (TaskReadinessChanged, task_plan.go:472-529).
//   - It queues the workflow.report.accepted event that names the run and the receipt after the handoff's
//     (workflow_reports.go:1157).
//
// The board stores both events at the issue's next two revisions and publishes them as Dispatch's outbox does
// (publishLocked). The snapshot answers the receipt as the attempt's report, so the attempt may confirm no launch
// (workflowstore/task_custody.go:318), and its pass stands (passStands). Dispatch keeps a report on a closed issue as
// historical (workflow_tasks.go:1334), which this board does not model, so it takes none. Each failure of the report
// and of its publication goes through t, the test that asked for it.
func (b *liveDispatch) reportTask(t testing.TB, key, role, head string) report.Receipt {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	work := b.taskWork[key]
	if work == nil {
		t.Fatalf("report the %s task of %s, an issue whose plan the board holds no task of", role, key)
	}
	if b.issues[key].status == record.DoneStatus {
		t.Fatalf("report the %s task of %s, a closed issue, whose report Dispatch keeps as historical", role, key)
	}
	if _, fed := b.fed[key]; !fed {
		t.Fatalf("report the %s task of %s, whose log the board does not feed", role, key)
	}
	i := slices.IndexFunc(work.slots, func(slot *liveTaskSlot) bool { return slot.task.Role == role && slot.task.ChildIssue == "" })
	if i < 0 {
		t.Fatalf("report the %s task of %s, whose plan holds no task of that role", role, key)
	}
	slot := work.slots[i]
	attempt := work.attempt(slot.attempt)
	if attempt == nil || attempt.report != nil {
		t.Fatalf("report the %s task of %s: no current attempt without a report holds it (%+v)", role, key, attempt)
	}
	launch := attempt.latest()
	if launch == nil || launch.retired || launch.session == "" || launch.bindingID == "" {
		t.Fatalf("report the %s task of %s: attempt %s holds no bound launch with a session (%+v)", role, key, attempt.id, launch)
	}
	commit := launch.placement.Revision
	if !commitid.Valid(commit) {
		commit = head
	}
	if !commitid.Valid(commit) {
		t.Fatalf("report the %s task of %s: neither the launch's placed revision %q nor the head %q is an exact commit", role, key, launch.placement.Revision, head)
	}
	summary := "The " + role + " task of " + key + " is done."
	body, err := json.Marshal(map[string]string{"summary": summary, "commit": commit})
	if err != nil {
		t.Fatalf("encode the handoff of the %s task of %s: %v", role, key, err)
	}
	phase := report.HandoffPhase(role)
	if phase == "" {
		t.Fatalf("report the %s task of %s, a role whose report carries no handoff, which the board does not model", role, key)
	}
	receipt := report.Receipt{ID: fmt.Sprintf("00000000-0000-4000-8002-%012d", len(b.reportReceipts)+1), Issue: key, Run: attempt.id,
		Launch: launch.number, Session: launch.session, Status: report.Accepted,
		Facts: report.Facts{Summary: summary, Commit: commit, Body: string(body)}}
	author := map[string]any{"kind": "session", "id": launch.session,
		"act": map[string]any{"session": dispatch.DaemonSession(key), "session_proven": true}}
	handoff := b.keepHandoff(key, phase, receipt.ID, launch.session, receipt.Body, author)
	receipt.HandoffID, _ = handoff["id"].(string)
	receipt.HandoffVersion, _ = handoff["version"].(int)
	attempt.report, attempt.decision = &receipt, report.TaskPass
	b.reportReceipts[receipt.ID] = receipt
	b.latestReports["/api/v2/issues/"+key+"/runs/"+attempt.id] = receipt.ID
	affected := map[string]bool{slot.task.ID: true}
	for again := true; again; {
		again = false
		for _, other := range work.slots {
			if !affected[other.task.ID] && slices.ContainsFunc(other.task.Needs, func(need string) bool { return affected[need] }) {
				affected[other.task.ID], again = true, true
			}
		}
	}
	for _, other := range work.slots {
		if affected[other.task.ID] {
			other.readiness++
		}
	}
	_, raw, id := b.writeEventLocked(key, b.lastSeq(key)+1, "handoff.recorded", author, func() map[string]any {
		return map[string]any{"handoff_id": receipt.HandoffID, "phase": phase, "version": receipt.HandoffVersion}
	})
	b.publishLocked(t, key, "handoff.recorded", raw, id)
	_, raw, id = b.writeEventLocked(key, b.lastSeq(key)+1, report.Event, author, func() map[string]any {
		return map[string]any{"run": attempt.id, "receipt": receipt.ID}
	})
	b.publishLocked(t, key, report.Event, raw, id)
	return receipt
}

// confirmTaskLaunchLocked answers PUT /api/v2/issues/{key}/runs/{attempt}/launches/{number} with a team_run as
// Dispatch's bindTaskLaunch and ConfirmTaskLaunch do (workflow_tasks.go:840, task_custody.go:828): the current
// attempt of the team that holds a launch-ready slot binds its next launch at the slot's readiness revision, in the
// issue's own workspace; the same binding again is confirmed with what Dispatch stored, and its session is set once.
func (b *liveDispatch) confirmTaskLaunchLocked(key string, work *liveTaskWork, attempt *liveTaskAttempt, number uint64, w http.ResponseWriter, req *http.Request) {
	var binding report.Binding
	if err := json.NewDecoder(req.Body).Decode(&binding); err != nil {
		liveTaskInput(w, "the launch binding is no JSON object: "+err.Error())
		return
	}
	slot := work.slot(attempt.task)
	switch {
	case !liveUUID(binding.BindingID):
		liveTaskInput(w, "binding_id must be a UUID")
		return
	case binding.TeamRun == "":
		liveTaskMissing(w, "this issue and run hold no matching launch or report receipt")
		return
	case !liveUUID(binding.TeamRun):
		liveTaskInput(w, "team_run must be a UUID")
		return
	case binding.Start != 0:
		liveTaskInput(w, "a task launch takes no start ordinal")
		return
	case binding.TaskText != nil && binding.TaskText.Text == "":
		liveTaskInput(w, "a task text must not be empty")
		return
	case attempt.team != binding.TeamRun || slot.attempt != attempt.id:
		liveTaskConflict(w, "the run or launch is not current")
		return
	case binding.ReadinessRevision != slot.readiness:
		liveTaskConflict(w, "the task changed since that readiness revision")
		return
	case b.issues[key].status == record.DoneStatus:
		answerRefusal(w, http.StatusConflict, "ISSUE_CLOSED", "issue "+key+" is closed")
		return
	case !b.taskSlotLaunchReadyLocked(key, work, slot):
		liveTaskConflict(w, "the task may not launch")
		return
	}
	repository := strings.ToLower(binding.Repository)
	if repository == "" {
		repository = liveRepo
	}
	placement := report.Placement{Workspace: "issue", PlaceKey: key, Repository: repository, Revision: binding.Revision, PullRequest: binding.PullRequest}
	if slot.task.Workspace != nil && *slot.task.Workspace != "issue" {
		placement.Workspace, placement.PlaceKey = *slot.task.Workspace, key+"/"+attempt.task
	}
	durable := req.URL.Query().Get("report_write_route") == report.DurableWriteRoute
	latest := attempt.latest()
	launch := attempt.launch(number)
	switch {
	case launch == nil:
		want := uint64(1)
		if latest != nil {
			want = latest.number + 1
		}
		if latest != nil && !latest.retired || number != want {
			liveTaskConflict(w, fmt.Sprintf("launch %d is not the attempt's next launch", number))
			return
		}
		launch = &liveTaskLaunch{number: number, bindingID: binding.BindingID, session: binding.Session, agent: binding.AgentKey,
			placement: placement, readiness: binding.ReadinessRevision, durable: durable}
		attempt.launches = append(attempt.launches, launch)
	case launch != latest || launch.retired:
		liveTaskConflict(w, "the launch is not current")
		return
	case launch.bindingID != binding.BindingID || launch.placement != placement || launch.durable != durable ||
		launch.agent != "" && binding.AgentKey != "" && launch.agent != binding.AgentKey:
		liveTaskConflict(w, "another binding holds the launch")
		return
	case binding.Session != "" && launch.session != "" && launch.session != binding.Session:
		liveTaskConflict(w, "another session holds the launch")
		return
	case binding.Session != "" && launch.session == "":
		launch.session, launch.agent = binding.Session, binding.AgentKey
	}
	if binding.TaskText != nil && launch.text == nil {
		now := time.Now().UTC()
		launch.text = &report.SavedTaskText{Text: binding.TaskText.Text, BoundAt: &now}
	}
	confirmed := report.Confirmation{Placement: &launch.placement, TaskText: &report.SavedTaskText{}}
	if launch.durable {
		confirmed.ReportWriteRoute = report.DurableWriteRoute
	}
	if launch.text != nil {
		confirmed.TaskText = &report.SavedTaskText{BoundAt: launch.text.BoundAt, ReadAt: launch.text.ReadAt}
	}
	b.answerTaskLocked(w, req, confirmed)
}

// authorizeTaskLaunchLocked answers GET .../runs/{attempt}/launches/{number}?task= as Dispatch's launch
// authorization does (workflow_tasks.go:523): only the latest launch of the current attempt of a launch-ready slot,
// asked about by its own session, team and binding, may receive work.
func (b *liveDispatch) authorizeTaskLaunchLocked(key string, work *liveTaskWork, attempt *liveTaskAttempt, number uint64, w http.ResponseWriter, req *http.Request) {
	slot := work.slot(req.URL.Query().Get("task"))
	if slot == nil || liveTaskSlotKey(slot.task) != attempt.task {
		liveTaskMissing(w, "this issue and run hold no matching launch")
		return
	}
	latest := attempt.latest()
	if slot.attempt != attempt.id || slot.closedAt != nil || latest == nil || latest.number != number || latest.retired ||
		b.issues[key].status == record.DoneStatus {
		liveTaskConflict(w, "the launch is not current")
		return
	}
	session, team, binding := req.Header.Get("X-Dispatch-Task-Session"), req.Header.Get("X-Dispatch-Task-Team"), req.Header.Get("X-Dispatch-Task-Binding")
	if team != attempt.team || session == "" || session != latest.session {
		answerRefusal(w, http.StatusForbidden, "RUN_REPORT_FORBIDDEN", "the caller does not hold the launch")
		return
	}
	if !b.taskSlotLaunchReadyLocked(key, work, slot) {
		liveTaskConflict(w, "the task may not launch")
		return
	}
	if binding != latest.bindingID {
		answerRefusal(w, http.StatusForbidden, "RUN_REPORT_FORBIDDEN", "the caller does not hold the launch")
		return
	}
	text := report.SavedTaskText{}
	if latest.text != nil {
		text.BoundAt, text.ReadAt = latest.text.BoundAt, latest.text.ReadAt
	}
	b.answerTaskLocked(w, req, report.TaskLaunchEligibility{Eligible: true, TaskText: &text})
}

// putTaskLaunchExecutionLocked answers PUT .../launches/{number}/execution as Dispatch's execution route does (envoy
// api/route_api_v2_issues_{key}_runs_{run}_launches_{number}_execution+put.go:33-91; workflowstore
// RecordTaskLaunchExecution, task_custody.go:711-762): the launch's own team and binding record its model, its end and
// the evidence that its scope ended, each once, and a stopped scope is the launch's own session's. A write that records
// something new appends the task's workflow.task.changed event by the launch-execution system actor (:82-89); a replay
// records nothing and appends nothing.
func (b *liveDispatch) putTaskLaunchExecutionLocked(key string, work *liveTaskWork, attempt *liveTaskAttempt, number uint64, w http.ResponseWriter, req *http.Request) {
	var execution report.LaunchExecution
	if err := json.NewDecoder(req.Body).Decode(&execution); err != nil {
		liveTaskInput(w, "the launch execution is no JSON object: "+err.Error())
		return
	}
	switch {
	case !liveUUID(execution.BindingID) || !liveUUID(execution.TeamRun):
		liveTaskInput(w, "binding_id and team_run must be UUIDs")
		return
	case execution.ExecutionModel == nil && execution.EndedAt == nil && execution.ScopeEnd == nil,
		execution.EndedAt != nil && execution.EndedAt.IsZero():
		liveTaskInput(w, "an execution observation requires a model name, a nonzero end time, or scope evidence")
		return
	}
	if execution.EndedAt != nil {
		// Dispatch keeps an end at PostgreSQL's precision, so an exact replay compares equal (execution+put.go:51-54).
		ended := execution.EndedAt.UTC().Truncate(time.Microsecond)
		execution.EndedAt = &ended
	}
	launch := attempt.launch(number)
	switch {
	case launch == nil:
		liveTaskMissing(w, "this issue and run hold no matching launch")
		return
	case attempt.team != execution.TeamRun || launch.bindingID != execution.BindingID:
		liveTaskConflict(w, "the launch is bound to another team or binding")
		return
	}
	var scope *report.TaskScopeEnd
	if proof := execution.ScopeEnd; proof != nil {
		if !proof.Valid() {
			liveTaskInput(w, "the scope evidence is not valid")
			return
		}
		if proof.Session != launch.session && (proof.Kind != report.TaskScopeStopped || proof.Session != "") {
			liveTaskConflict(w, "the scope evidence names another session")
			return
		}
		bound := *proof
		bound.At, bound.Session = bound.At.UTC().Truncate(time.Microsecond), launch.session
		if prior := launch.scopeEnd; prior != nil && (prior.Kind != bound.Kind || prior.Session != bound.Session ||
			prior.Generation != bound.Generation || !prior.At.Equal(bound.At)) {
			liveTaskConflict(w, "the launch recorded other scope evidence")
			return
		}
		scope = &bound
	}
	if execution.ExecutionModel != nil && launch.model != nil && *launch.model != *execution.ExecutionModel ||
		execution.EndedAt != nil && launch.endedAt != nil && !launch.endedAt.Equal(*execution.EndedAt) {
		liveTaskConflict(w, "the launch recorded another execution")
		return
	}
	if execution.ExecutionModel != nil && launch.model == nil || execution.EndedAt != nil && launch.endedAt == nil ||
		scope != nil && launch.scopeEnd == nil {
		if launch.model == nil {
			launch.model = execution.ExecutionModel
		}
		if launch.endedAt == nil && execution.EndedAt != nil {
			launch.endedAt = execution.EndedAt
		} else if launch.endedAt == nil && scope != nil {
			ended := scope.At
			launch.endedAt = &ended
		}
		if launch.scopeEnd == nil {
			launch.scopeEnd = scope
		}
		b.announceTaskChangeLocked(key, work.slot(attempt.task).task.ID, map[string]string{"kind": "system", "id": "legion-launch-execution"})
	}
	receipt := report.LaunchExecutionReceipt{}
	if proof := execution.ScopeEnd; proof != nil {
		echo := *proof
		echo.At = echo.At.UTC().Truncate(time.Microsecond)
		receipt.ScopeEnd = &echo
	}
	b.answerTaskLocked(w, req, receipt)
}

// retireTaskLaunchLocked answers DELETE .../launches/{number} of a task attempt as retireReportLaunch does
// (workflow_reports.go:588) for an attempt without a report: a retired launch answers its end result, any other is
// retired with the result the query names.
func (b *liveDispatch) retireTaskLaunchLocked(attempt *liveTaskAttempt, number uint64, w http.ResponseWriter, req *http.Request) {
	query := req.URL.Query()
	for name := range query {
		if name != "cancel" && name != "result" {
			b.t.Errorf("Dispatch request = %s %s, a launch retirement this board does not model", req.Method, req.URL)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	result := query.Get("result")
	if result != "" && query.Has("cancel") {
		liveTaskInput(w, "a checkout mismatch requires ordinary retirement")
		return
	}
	launch := attempt.launch(number)
	if launch == nil {
		liveTaskMissing(w, "this issue and run hold no matching launch")
		return
	}
	if result != "" && req.Header.Get("X-Dispatch-Task-Binding") != launch.bindingID || launch.retired && result != "" && result != launch.result {
		liveTaskConflict(w, "the launch is not current")
		return
	}
	if launch.retired {
		b.answerTaskLocked(w, req, report.Retirement{Result: launch.result})
		return
	}
	if result != "" && (launch.session != "" || len(launch.placement.Revision) != 40) {
		liveTaskConflict(w, "only a launch at a commit whose session never started ends in a checkout mismatch")
		return
	}
	launch.retired, launch.result = true, result
	b.answerTaskLocked(w, req, report.Retirement{Result: result})
}

// TestTheBoardHoldsATaskThroughItsTakeLaunchAndRelease drives the board's task custody through the daemon's own
// client as the daemon's launch path does (task_launch.go launchSelectedTask, runSelectedTask, releaseTaskGrant): the
// take of a ready slot and its replay, the confirmations of its first launch without and then with the session, the
// launch's authorization and execution, and the release's close and open. The task's next attempt then reports from its
// confirmed launch (reportTask): the receipt, its handoff, its two history events, the run-report read, the refused
// confirmation and the standing pass before and after its release hold to what Dispatch keeps, and a merging task's
// pass stands too. Each answer and each workflow snapshot holds to Dispatch's contract, each refusal Dispatch gives a
// stale or foreign call is given first, and each custody event is published as Dispatch's outbox does. A parent's plan
// that delegates a task to its child holds its own task back until the child closes, and names the child's binding.
func TestTheBoardHoldsATaskThroughItsTakeLaunchAndRelease(t *testing.T) {
	t.Parallel()
	contract := newWorkflowContract(t)
	board := newLiveDispatch(t, "ACME")
	const key, parent, child = "ACME-1", "ACME-2", "ACME-3"
	board.create(key, "in_progress", "", true)
	board.create(parent, "in_progress", "", true)
	board.create(child, "in_progress", parent, false)
	implementer := func(needs ...string) dispatch.WorkflowTask {
		return dispatch.WorkflowTask{ID: "implementer", BlockID: "implementer", Role: "implementer", Agent: "implementer",
			Type: "implementation", Needs: append([]string{}, needs...), Merges: new(false)}
	}
	board.selectTaskPlan(key, []dispatch.WorkflowTask{implementer()})
	board.selectTaskPlan(child, []dispatch.WorkflowTask{implementer()})
	board.selectTaskPlan(parent, []dispatch.WorkflowTask{
		{ID: "child-1", Role: "implementer", Type: "implementation", Needs: []string{}, ChildIssue: child, Merges: new(false)},
		implementer("child-1"),
	})
	// The board calls its publish hook while it holds its lock, so the test reads what it published under that lock.
	var published []liveBoardPublication
	board.publish = func(subject, eventID, dedupeKey, payload string) error {
		published = append(published, liveBoardPublication{subject: subject, eventID: eventID, dedupeKey: dedupeKey, payload: payload})
		return nil
	}
	newlyPublished := func() []liveBoardPublication {
		board.mu.Lock()
		defer board.mu.Unlock()
		fresh := published
		published = nil
		return fresh
	}
	client := dispatch.New(board.url, api.DaemonAPIVersion(), nil)
	ctx := t.Context()
	read := func(issue, what string) dispatch.WorkflowSnapshot {
		t.Helper()
		status, raw := boardAnswer(t, board, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil)
		if status != http.StatusOK {
			t.Fatalf("%s: GET the workflow of %s = %d %s", what, issue, status, raw)
		}
		if faults := contract.check("IssueWorkflowSnapshot", raw); len(faults) != 0 {
			t.Fatalf("%s: the workflow of %s breaks the IssueWorkflowSnapshot contract:\n%s\nanswer: %s", what, issue, strings.Join(faults, "\n"), raw)
		}
		snapshot, err := client.WorkflowSnapshot(ctx, issue)
		if err != nil {
			t.Fatalf("%s: the daemon's client reads the workflow of %s: %v", what, issue, err)
		}
		return snapshot
	}
	slotOf := func(snapshot dispatch.WorkflowSnapshot, task string) dispatch.WorkflowTaskSlot {
		t.Helper()
		for _, slot := range snapshot.Tasks {
			if slot.Key == task {
				return slot
			}
		}
		t.Fatalf("the workflow of %s holds no slot %s: %+v", snapshot.Issue, task, snapshot.Tasks)
		return dispatch.WorkflowTaskSlot{}
	}
	answers := func(name, method, path string, body any) {
		t.Helper()
		status, raw := boardAnswer(t, board, method, path, body)
		if status != http.StatusOK {
			t.Fatalf("%s %s = %d %s, want 200", method, path, status, raw)
		}
		if faults := contract.check(name, raw); len(faults) != 0 {
			t.Fatalf("%s %s breaks the %s contract:\n%s\nanswer: %s", method, path, name, strings.Join(faults, "\n"), raw)
		}
	}
	refused := func(what string, err error, status int, code string) {
		t.Helper()
		if !dispatchRefusalIs(err, status, code) {
			t.Fatalf("%s: got %v, want %d %s", what, err, status, code)
		}
	}
	// changePublished checks that a custody change of issue's implementer task published its workflow.task.changed
	// event, as Dispatch's outbox does, and answers the event's id and revision.
	changePublished := func(what, issue string, sent liveBoardPublication) (int64, int64) {
		t.Helper()
		var event struct {
			ID       int64  `json:"id"`
			IssueKey string `json:"issue_key"`
			Seq      int64  `json:"seq"`
			Type     string `json:"type"`
			Payload  struct {
				Task string `json:"task"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(sent.payload), &event); err != nil {
			t.Fatalf("%s: decode the published event %s: %v", what, sent.payload, err)
		}
		board.mu.Lock()
		held := board.events[issue][event.ID] != nil
		board.mu.Unlock()
		if sent.subject != "notifications.dispatch.issue."+issue+"."+report.TaskChangedEvent || sent.eventID != fmt.Sprintf("dispatch-%d", event.ID) ||
			sent.dedupeKey != sent.eventID || event.IssueKey != issue || event.Type != report.TaskChangedEvent || event.Payload.Task != "implementer" || !held {
			t.Fatalf("%s published %+v (held in the history: %t), want the workflow.task.changed event of %s's implementer task on its own subject, stored in its history",
				what, sent, held, issue)
		}
		return event.ID, event.Seq
	}

	ready := slotOf(read(key, "the selected plan"), "implementer")
	if !ready.Ready || ready.LaunchReady || ready.ReadinessRevision != 1 || ready.Attempt != "" || ready.Role != "implementer" {
		t.Fatalf("the selected task's slot is %+v, want ready at readiness revision 1 and held by no team", ready)
	}
	team, request := uuid.NewString(), uuid.NewString()
	_, err := client.TakeTask(ctx, key, "implementer", dispatch.TaskTake{TeamRun: team, RequestID: request, ReadinessRevision: 2})
	refused("a take at a readiness revision the slot is not at", err, http.StatusConflict, "RUN_REPORT_CONFLICT")
	_, err = client.TakeTask(ctx, key, "implementer", dispatch.TaskTake{TeamRun: "team", RequestID: request, ReadinessRevision: 1})
	refused("a take by a team that is no UUID", err, http.StatusBadRequest, "RUN_REPORT_INPUT")
	_, err = client.TakeTask(ctx, key, "reviewer", dispatch.TaskTake{TeamRun: team, RequestID: request, ReadinessRevision: 1})
	refused("a take of a task the plan does not hold", err, http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	before := read(key, "before the take").Revision
	answers("TaskGrant", http.MethodPost, "/api/v2/issues/"+key+"/tasks/implementer/take",
		report.TaskTake{TeamRun: team, RequestID: request, ReadinessRevision: 1})
	sent := newlyPublished()
	if len(sent) != 1 {
		t.Fatalf("the take published %+v, want its workflow.task.changed event alone: %s has no ancestor to wake", sent, key)
	}
	_, changedAt := changePublished("the take", key, sent[0])
	grant, err := client.TakeTask(ctx, key, "implementer", dispatch.TaskTake{TeamRun: team, RequestID: request, ReadinessRevision: 1})
	if err != nil {
		t.Fatalf("the take's replay: %v", err)
	}
	_, err = client.TakeTask(ctx, key, "implementer", dispatch.TaskTake{TeamRun: uuid.NewString(), RequestID: uuid.NewString(), ReadinessRevision: 2})
	refused("another team's take of the held task", err, http.StatusConflict, "RUN_REPORT_CONFLICT")
	taken := read(key, "the take")
	held := slotOf(taken, "implementer")
	if held.Ready || !held.LaunchReady || held.Attempt != grant.Attempt || held.TeamRun != team || held.ReadinessRevision != 2 || taken.Revision <= before {
		t.Fatalf("the taken slot is %+v at revision %d (before %d), want launch-ready, held by attempt %s of team %s at readiness revision 2 at a later revision",
			held, taken.Revision, before, grant.Attempt, team)
	}
	if again := newlyPublished(); taken.Revision != changedAt || len(again) != 0 {
		t.Fatalf("the workflow after the take is at revision %d and the replay and refusals published %+v, want revision %d of the published change and nothing more",
			taken.Revision, again, changedAt)
	}
	attempt, found := taskAttemptOf(taken, grant.Attempt)
	if !found || !attempt.Current || attempt.TaskKey != "implementer" || attempt.TeamRun != team || attempt.Definition.Agent != "implementer" {
		t.Fatalf("the taken attempt is %+v (found %t), want the current attempt of team %s of the task", attempt, found, team)
	}

	binding := report.Binding{TeamRun: team, BindingID: uuid.NewString(), AgentKey: "implementer", Repository: liveRepo, ReadinessRevision: 1}
	_, err = client.ConfirmTaskLaunch(ctx, key, grant.Attempt, 1, binding)
	refused("a confirmation at a stale readiness revision", err, http.StatusConflict, "RUN_REPORT_CONFLICT")
	binding.ReadinessRevision = held.ReadinessRevision
	_, err = client.ConfirmTaskLaunch(ctx, key, grant.Attempt, 2, binding)
	refused("a confirmation of a launch past the attempt's next one", err, http.StatusConflict, "RUN_REPORT_CONFLICT")
	answers("Confirmation", http.MethodPut, "/api/v2/issues/"+key+"/runs/"+grant.Attempt+"/launches/1?report_write_route=reports", binding)
	confirmed, err := client.ConfirmTaskLaunch(ctx, key, grant.Attempt, 1, binding)
	want := report.Placement{Workspace: "issue", PlaceKey: key, Repository: liveRepo}
	if err != nil || confirmed.Placement == nil || *confirmed.Placement != want || confirmed.TaskText == nil {
		t.Fatalf("the first launch's confirmation = %+v, %v; want the issue's own workspace %+v and the launch's task text", confirmed, err, want)
	}
	binding.Session = "ses-implementer"
	if again, err := client.ConfirmTaskLaunch(ctx, key, grant.Attempt, 1, binding); err != nil || *again.Placement != want {
		t.Fatalf("the confirmation with the session = %+v, %v; want the stored placement %+v", again, err, want)
	}
	other := binding
	other.Session = "ses-other"
	_, err = client.ConfirmTaskLaunch(ctx, key, grant.Attempt, 1, other)
	refused("another session's confirmation of the bound launch", err, http.StatusConflict, "RUN_REPORT_CONFLICT")
	launch := claim.TaskLaunch{Issue: key, Task: "implementer", Attempt: grant.Attempt, Launch: 1}
	_, err = client.TaskLaunchText(ctx, launch, binding.Session, claim.TaskLaunchProof{TeamRun: team, BindingID: uuid.NewString()})
	refused("an authorization with another binding", err, http.StatusForbidden, "RUN_REPORT_FORBIDDEN")
	if word, err := client.TaskLaunchText(ctx, launch, binding.Session, claim.TaskLaunchProof{TeamRun: team, BindingID: binding.BindingID}); err != nil || !word.Eligible {
		t.Fatalf("the bound launch's authorization = %+v, %v; want eligible", word, err)
	}
	ended := time.Now().UTC().Truncate(time.Microsecond)
	if err := client.PutTaskLaunchExecution(ctx, key, grant.Attempt, 1, report.LaunchExecution{TeamRun: team, BindingID: binding.BindingID, EndedAt: &ended}); err != nil {
		t.Fatalf("record the launch's end: %v", err)
	}
	// A write that records something new appends the task's change by the launch-execution system actor, and a replay
	// appends nothing (execution+put.go:79-89).
	sent = newlyPublished()
	if len(sent) != 1 {
		t.Fatalf("the launch's end published %+v, want its workflow.task.changed event alone", sent)
	}
	changePublished("the launch's end", key, sent[0])
	var by struct {
		Actor map[string]string `json:"actor"`
	}
	if err := json.Unmarshal([]byte(sent[0].payload), &by); err != nil || by.Actor["kind"] != "system" || by.Actor["id"] != "legion-launch-execution" {
		t.Fatalf("the launch's end appended its change by %v (%v), want the launch-execution system actor", by.Actor, err)
	}
	if err := client.PutTaskLaunchExecution(ctx, key, grant.Attempt, 1, report.LaunchExecution{TeamRun: team, BindingID: binding.BindingID, EndedAt: &ended}); err != nil {
		t.Fatalf("replay the launch's end: %v", err)
	}
	later := ended.Add(time.Second)
	err = client.PutTaskLaunchExecution(ctx, key, grant.Attempt, 1, report.LaunchExecution{TeamRun: team, BindingID: binding.BindingID, EndedAt: &later})
	refused("another end of the ended launch", err, http.StatusConflict, "RUN_REPORT_CONFLICT")
	err = client.PutTaskLaunchExecution(ctx, key, grant.Attempt, 1, report.LaunchExecution{TeamRun: team, BindingID: binding.BindingID,
		ScopeEnd: &report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: "ses-other", Generation: 1, At: ended}})
	refused("scope evidence of another session", err, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if again := newlyPublished(); len(again) != 0 {
		t.Fatalf("the end's replay and the refused writes published %+v, want nothing", again)
	}
	stopped := report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: binding.Session, Generation: 1, At: ended}
	if err := client.PutTaskLaunchExecution(ctx, key, grant.Attempt, 1, report.LaunchExecution{TeamRun: team, BindingID: binding.BindingID, ScopeEnd: &stopped}); err != nil {
		t.Fatalf("record the launch's stopped scope: %v", err)
	}
	if sent := newlyPublished(); len(sent) != 1 {
		t.Fatalf("the launch's stopped scope published %+v, want its workflow.task.changed event alone", sent)
	} else {
		changePublished("the launch's stopped scope", key, sent[0])
	}
	if scoped, _ := taskAttemptOf(read(key, "the stopped scope"), grant.Attempt); len(scoped.Launches) != 1 || scoped.Launches[0].ScopeEndedAt == nil ||
		!scoped.Launches[0].ScopeEndedAt.Equal(ended) || scoped.Launches[0].EndedAt == nil || !scoped.Launches[0].EndedAt.Equal(ended) {
		t.Fatalf("the launch with its stopped scope is %+v, want its end and its scope's end at %s", scoped.Launches, ended)
	}

	release := uuid.NewString()
	_, err = client.CloseTaskRelease(ctx, key, "implementer", dispatch.TaskReleaseClose{TeamRun: uuid.NewString(), Attempt: grant.Attempt, ReleaseID: release})
	refused("a close by a team that does not hold the task", err, http.StatusConflict, "RUN_REPORT_CONFLICT")
	answers("TaskRelease", http.MethodPost, "/api/v2/issues/"+key+"/tasks/implementer/release/close",
		dispatch.TaskReleaseClose{TeamRun: team, Attempt: grant.Attempt, ReleaseID: release})
	closed, err := client.CloseTaskRelease(ctx, key, "implementer", dispatch.TaskReleaseClose{TeamRun: team, Attempt: grant.Attempt, ReleaseID: release})
	if wantEnds := []dispatch.TaskLaunchEnd{{Attempt: grant.Attempt, Number: 1}}; err != nil || closed.ClosedAt == nil || closed.ReleaseID != release ||
		!slices.Equal(closed.Launches, wantEnds) {
		t.Fatalf("the close and its replay = %+v, %v; want closed by release %s naming the launches %+v", closed, err, release, wantEnds)
	}
	_, err = client.OpenTaskRelease(ctx, key, "implementer", dispatch.TaskReleaseOpen{TeamRun: team, ReleaseID: release, Ended: []dispatch.TaskLaunchEnd{}})
	refused("an open whose end proof names no launch", err, http.StatusConflict, "RUN_REPORT_CONFLICT")
	proof := []dispatch.TaskLaunchEnd{{Attempt: grant.Attempt, Number: 1, BindingID: binding.BindingID}}
	opened, err := client.OpenTaskRelease(ctx, key, "implementer", dispatch.TaskReleaseOpen{TeamRun: team, ReleaseID: release, Ended: proof})
	if err != nil || opened.ClosedAt != nil || opened.ReleaseID != release {
		t.Fatalf("the open = %+v, %v; want the release %s opened", opened, err, release)
	}
	free := read(key, "the open")
	if slot := slotOf(free, "implementer"); !slot.Ready || slot.LaunchReady || slot.Attempt != "" || slot.ReadinessRevision != 4 {
		t.Fatalf("the opened slot is %+v, want ready again, held by no team, at readiness revision 4", slot)
	}
	if retired, _ := taskAttemptOf(free, grant.Attempt); retired.Current || len(retired.Launches) != 1 || !retired.Launches[0].Retired {
		t.Fatalf("the released attempt is %+v, want no longer current and its launch retired", retired)
	}

	// The task's next attempt reports from its confirmed launch, as a worker does (reportTask), and Dispatch accepts the
	// report of an implementer (workflow_tasks.go taskReportFor, workflow_reports.go acceptRunReport).
	reporting, err := client.TakeTask(ctx, key, "implementer", dispatch.TaskTake{TeamRun: team, RequestID: uuid.NewString(),
		ReadinessRevision: slotOf(free, "implementer").ReadinessRevision})
	if err != nil {
		t.Fatalf("the second take: %v", err)
	}
	reportingLaunch := report.Binding{TeamRun: team, BindingID: uuid.NewString(), AgentKey: "implementer", Repository: liveRepo,
		ReadinessRevision: slotOf(read(key, "the second take"), "implementer").ReadinessRevision, Session: "ses-reporter"}
	if _, err := client.ConfirmTaskLaunch(ctx, key, reporting.Attempt, 1, reportingLaunch); err != nil {
		t.Fatalf("confirm the second attempt's launch: %v", err)
	}
	unreported := read(key, "before the report")
	if attempt, _ := taskAttemptOf(unreported, reporting.Attempt); attempt.PassStands || attempt.Report != nil || attempt.Decision != "" {
		t.Fatalf("the unreported attempt is %+v, want no report, no decision and no standing pass", attempt)
	}
	launched := slotOf(unreported, "implementer")
	newlyPublished()
	const head = "0123456789abcdef0123456789abcdef01234567"
	receipt := board.reportTask(t, key, "implementer", head)
	if receipt.Commit != head || receipt.Run != reporting.Attempt || receipt.Launch != 1 || receipt.Session != "ses-reporter" ||
		receipt.Status != report.Accepted || receipt.HandoffID == "" || receipt.HandoffVersion != 1 || report.ValidateBody(receipt.Body) != nil {
		t.Fatalf("the report's receipt is %+v, want accepted for launch 1 of attempt %s at commit %s, with handoff version 1 and a body of one JSON object",
			receipt, reporting.Attempt, head)
	}
	board.mu.Lock()
	handoff := board.handoffs[receipt.ID]
	board.mu.Unlock()
	if handoff["id"] != receipt.HandoffID || handoff["phase"] != report.HandoffPhase("implementer") || handoff["body"] != receipt.Body {
		t.Fatalf("the board holds the handoff %v for the report, want the implement handoff %s with the report's body", handoff, receipt.HandoffID)
	}
	reported := read(key, "the report")
	if slot := slotOf(reported, "implementer"); slot.Ready || slot.LaunchReady || slot.ReadinessRevision != launched.ReadinessRevision+1 {
		t.Fatalf("the reported slot is %+v, want neither ready nor launch-ready, at readiness revision %d", slot, launched.ReadinessRevision+1)
	}
	if attempt, _ := taskAttemptOf(reported, reporting.Attempt); attempt.Report == nil || attempt.Report.ID != receipt.ID || attempt.Report.Commit != head ||
		attempt.Decision != string(report.TaskPass) || !attempt.PassStands {
		t.Fatalf("the reported attempt is %+v, want its report %s, the decision pass and its pass standing", attempt, receipt.ID)
	}
	if first, _ := taskAttemptOf(reported, grant.Attempt); first.PassStands {
		t.Fatalf("the first attempt, which never reported, is %+v, want no standing pass", first)
	}
	answers("Receipt", http.MethodGet, "/api/v2/issues/"+key+"/runs/"+reporting.Attempt+"/report", nil)
	if got, err := client.RunReport(ctx, key, reporting.Attempt); err != nil || got.ID != receipt.ID || got.Commit != head ||
		got.HandoffID != receipt.HandoffID || got.Body != receipt.Body {
		t.Fatalf("the run's report = %+v, %v; want the receipt %+v", got, err, receipt)
	}
	events, err := client.EventsAfter(ctx, key, unreported.Revision)
	if err != nil || len(events) != 2 {
		t.Fatalf("the history of %s after revision %d holds %d events, %v; want the handoff's and the report's", key, unreported.Revision, len(events), err)
	}
	for i, want := range []string{"handoff.recorded", report.Event} {
		var header struct {
			Seq  int64  `json:"seq"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal(events[i], &header); err != nil || header.Seq != unreported.Revision+int64(i)+1 || header.Type != want {
			t.Fatalf("event %d after the report is %s (%v), want %s at revision %d", i, events[i], err, want, unreported.Revision+int64(i)+1)
		}
	}
	type handoffRecorded struct {
		HandoffID string `json:"handoff_id"`
		Phase     string `json:"phase"`
		Version   int    `json:"version"`
	}
	var recorded struct {
		Payload handoffRecorded `json:"payload"`
	}
	if want := (handoffRecorded{HandoffID: receipt.HandoffID, Phase: "implement", Version: 1}); json.Unmarshal(events[0], &recorded) != nil || recorded.Payload != want {
		t.Fatalf("the handoff.recorded event is %s, want the payload %+v", events[0], want)
	}
	if fact, _, err := intake.DecodeDispatchEvent("ACME", key, events[1]); err != nil ||
		fact != intake.Fact(intake.DispatchReport{Issue: key, Run: reporting.Attempt, Receipt: receipt.ID}) {
		t.Fatalf("the daemon decodes the report event as %#v, %v; want the report %s of run %s", fact, err, receipt.ID, reporting.Attempt)
	}
	if sent := newlyPublished(); len(sent) != 2 || sent[0].subject != "notifications.dispatch.issue."+key+".handoff.recorded" ||
		sent[1].subject != "notifications.dispatch.issue."+key+"."+report.Event || sent[1].payload != string(events[1]) {
		t.Fatalf("the report published %+v, want its handoff.recorded and %s events on the own subject of %s", sent, report.Event, key)
	}
	reportingLaunch.ReadinessRevision = slotOf(reported, "implementer").ReadinessRevision
	_, err = client.ConfirmTaskLaunch(ctx, key, reporting.Attempt, 1, reportingLaunch)
	refused("the same confirmation of the reported attempt's launch at the current readiness revision", err, http.StatusConflict, "RUN_REPORT_CONFLICT")
	reportRelease := uuid.NewString()
	if _, err := client.CloseTaskRelease(ctx, key, "implementer", dispatch.TaskReleaseClose{TeamRun: team, Attempt: reporting.Attempt, ReleaseID: reportRelease}); err != nil {
		t.Fatalf("close the reported attempt's release: %v", err)
	}
	if _, err := client.OpenTaskRelease(ctx, key, "implementer", dispatch.TaskReleaseOpen{TeamRun: team, ReleaseID: reportRelease,
		Ended: []dispatch.TaskLaunchEnd{{Attempt: reporting.Attempt, Number: 1, BindingID: reportingLaunch.BindingID}}}); err != nil {
		t.Fatalf("open the reported attempt's release: %v", err)
	}
	kept := read(key, "the reported attempt's release")
	if slot := slotOf(kept, "implementer"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("the released slot whose result's pass stands is %+v, want held by no team and not ready", slot)
	}
	if result, _ := taskAttemptOf(kept, reporting.Attempt); result.Current || !result.PassStands {
		t.Fatalf("the released reported attempt is %+v, want no longer current and its pass standing as the slot's result", result)
	}

	// A task that merges its pull request answers pass_stands as any other task does: Dispatch's merge exception holds
	// only for a generated production check (task_snapshot.go:1771-1773; task_generated_roles.go:221-233).
	const merging = "ACME-4"
	board.create(merging, "in_progress", "", true)
	mergingTask := implementer()
	mergingTask.Merges = new(true)
	board.selectTaskPlan(merging, []dispatch.WorkflowTask{mergingTask})
	mergeGrant, err := client.TakeTask(ctx, merging, "implementer", dispatch.TaskTake{TeamRun: team, RequestID: uuid.NewString(), ReadinessRevision: 1})
	if err != nil {
		t.Fatalf("take the merging task: %v", err)
	}
	mergeLaunch := report.Binding{TeamRun: team, BindingID: uuid.NewString(), AgentKey: "implementer", Repository: liveRepo,
		ReadinessRevision: slotOf(read(merging, "the merging task's take"), "implementer").ReadinessRevision, Session: "ses-merging"}
	if _, err := client.ConfirmTaskLaunch(ctx, merging, mergeGrant.Attempt, 1, mergeLaunch); err != nil {
		t.Fatalf("confirm the merging task's launch: %v", err)
	}
	board.reportTask(t, merging, "implementer", head)
	if attempt, _ := taskAttemptOf(read(merging, "the merging task's report"), mergeGrant.Attempt); !attempt.PassStands || attempt.Delivered {
		t.Fatalf("the reported merging attempt is %+v, want its pass standing and its merge not delivered", attempt)
	}
	newlyPublished()

	waiting := read(parent, "a parent whose child is open")
	if slot := slotOf(waiting, "implementer"); slot.Ready || slot.ReadinessRevision != 1 {
		t.Fatalf("the parent's own task is %+v while its child is open, want not ready at readiness revision 1", slot)
	}
	if delegation := slotOf(waiting, "default/child-1"); delegation.Ready || delegation.Child == nil || delegation.Child.Issue != child || !delegation.Child.Open {
		t.Fatalf("the parent's delegation is %+v, want never ready and naming its open child %s", delegation, child)
	}
	_, err = client.TakeTask(ctx, parent, "default/child-1", dispatch.TaskTake{TeamRun: uuid.NewString(), RequestID: uuid.NewString(), ReadinessRevision: 1})
	refused("a take of the parent's delegation, which is never ready", err, http.StatusConflict, "RUN_REPORT_CONFLICT")
	if len(waiting.Children) != 1 || waiting.Children[0].Issue != child || waiting.Children[0].TaskKey != "default/child-1" {
		t.Fatalf("the parent's children are %+v, want %s bound to default/child-1", waiting.Children, child)
	}
	if bound := read(child, "the parent's child").Parent; bound == nil || *bound != (dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "default/child-1"}) {
		t.Fatalf("the child's parent is %+v, want %s's task default/child-1", bound, parent)
	}
	newlyPublished()
	childTake := report.TaskTake{TeamRun: uuid.NewString(), RequestID: uuid.NewString(),
		ReadinessRevision: slotOf(read(child, "the child's own task"), "implementer").ReadinessRevision}
	answers("TaskGrant", http.MethodPost, "/api/v2/issues/"+child+"/tasks/implementer/take", childTake)
	sent = newlyPublished()
	if len(sent) != 2 {
		t.Fatalf("the child's take published %+v, want its workflow.task.changed event and the task dependency wake of its parent %s", sent, parent)
	}
	changed, _ := changePublished("the child's take", child, sent[0])
	wake, err := json.Marshal(report.NewTaskDependencyWake(changed, parent, "ACME"))
	if err != nil {
		t.Fatal(err)
	}
	if want := (liveBoardPublication{subject: "notifications.dispatch.issue.ACME." + parent + "." + report.TaskDependencyChangedEvent,
		eventID: sent[0].eventID, dedupeKey: sent[0].eventID + ":dependency:" + parent, payload: string(wake)}); sent[1] != want {
		t.Fatalf("the child's take sent %+v after its change, want the task dependency wake of its parent %+v", sent[1], want)
	}
	// The child's report sends its parent a task dependency wake too, for its workflow.report.accepted event
	// (outbox/publisher.go:1499-1501); its handoff.recorded event wakes no ancestor.
	childSlot := slotOf(read(child, "the child's take"), "implementer")
	childLaunch := report.Binding{TeamRun: childTake.TeamRun, BindingID: uuid.NewString(), AgentKey: "implementer", Repository: liveRepo,
		ReadinessRevision: childSlot.ReadinessRevision, Session: "ses-child"}
	if _, err := client.ConfirmTaskLaunch(ctx, child, childSlot.Attempt, 1, childLaunch); err != nil {
		t.Fatalf("confirm the child's launch: %v", err)
	}
	newlyPublished()
	board.reportTask(t, child, "implementer", head)
	sent = newlyPublished()
	if len(sent) != 3 || sent[0].subject != "notifications.dispatch.issue."+child+".handoff.recorded" ||
		sent[1].subject != "notifications.dispatch.issue."+child+"."+report.Event {
		t.Fatalf("the child's report published %+v, want its handoff.recorded and %s events and the task dependency wake of its parent %s", sent, report.Event, parent)
	}
	var accepted struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(sent[1].payload), &accepted); err != nil {
		t.Fatalf("decode the child's published report event %s: %v", sent[1].payload, err)
	}
	if wake, err = json.Marshal(report.NewTaskDependencyWake(accepted.ID, parent, "ACME")); err != nil {
		t.Fatal(err)
	}
	if want := (liveBoardPublication{subject: "notifications.dispatch.issue.ACME." + parent + "." + report.TaskDependencyChangedEvent,
		eventID: sent[1].eventID, dedupeKey: sent[1].eventID + ":dependency:" + parent, payload: string(wake)}); sent[2] != want {
		t.Fatalf("the child's report sent %+v after its report event, want the task dependency wake of its parent %+v", sent[2], want)
	}
	board.place(child, record.DoneStatus, parent, false)
	if slot := slotOf(read(parent, "a parent whose child closed"), "implementer"); !slot.Ready || slot.ReadinessRevision != 2 {
		t.Fatalf("the parent's own task is %+v once its child closed, want ready at readiness revision 2", slot)
	}
}

// TestTheBoardStoresAndPublishesADelegatedChildsClose checks the close of a child that its parent's task plan
// delegates a task to, as Dispatch writes and sends it. A status write that makes an issue done appends issue.closed
// with an ordinary close mark by its writer (envoy dispatch/api/core/issue_patch.go:1270-1273, 1293-1301;
// issue_close.go:176-178), and the outbox sends the event on the child's own subject and as a task dependency wake to
// each ancestor (outbox/publisher.go:1499-1501, 1436-1451). A status that closes nothing publishes nothing, and the
// board leaves the close of a child no plan delegates to to the test that places it.
func TestTheBoardStoresAndPublishesADelegatedChildsClose(t *testing.T) {
	t.Parallel()
	board := newLiveDispatch(t, "ACME")
	const root, parent, child, loose = "ACME-1", "ACME-2", "ACME-3", "ACME-4"
	board.create(root, "in_progress", "", true)
	board.create(parent, "in_progress", root, false)
	board.create(child, "in_progress", parent, false)
	board.create(loose, "in_progress", root, false)
	board.selectTaskPlan(parent, []dispatch.WorkflowTask{
		{ID: "child-1", Role: "implementer", Type: "implementation", Needs: []string{}, ChildIssue: child, Merges: new(false)},
		{ID: "implementer", BlockID: "implementer", Role: "implementer", Agent: "implementer", Type: "implementation",
			Needs: []string{"child-1"}, Merges: new(false)},
	})
	// The board calls its publish hook while it holds its lock, so the test reads what it published under that lock.
	var published []liveBoardPublication
	board.publish = func(subject, eventID, dedupeKey, payload string) error {
		published = append(published, liveBoardPublication{subject: subject, eventID: eventID, dedupeKey: dedupeKey, payload: payload})
		return nil
	}
	newlyPublished := func() []liveBoardPublication {
		board.mu.Lock()
		defer board.mu.Unlock()
		fresh := published
		published = nil
		return fresh
	}
	client := dispatch.New(board.url, api.DaemonAPIVersion(), nil)
	ctx := t.Context()

	board.place(child, "testing", parent, false)
	board.place(loose, record.DoneStatus, root, false)
	if sent := newlyPublished(); len(sent) != 0 {
		t.Fatalf("a status that closes no delegated child published %+v, want nothing", sent)
	}
	board.place(child, record.DoneStatus, parent, false)
	events, err := client.EventsAfter(ctx, child, 1)
	if err != nil || len(events) != 1 {
		t.Fatalf("the history of %s after its creation holds %d events, %v; want its issue.closed alone", child, len(events), err)
	}
	var closed struct {
		ID      int64             `json:"id"`
		Seq     int64             `json:"seq"`
		Type    string            `json:"type"`
		Actor   map[string]string `json:"actor"`
		Payload struct {
			Status  string   `json:"status"`
			Parent  string   `json:"parent"`
			Changed []string `json:"changed"`
			Close   struct {
				Disposition string            `json:"disposition"`
				RequestID   *string           `json:"request_id"`
				Actor       map[string]string `json:"actor"`
			} `json:"close"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(events[0], &closed); err != nil || closed.Type != "issue.closed" || closed.Seq != 2 ||
		closed.Payload.Status != record.DoneStatus || closed.Payload.Parent != parent || !slices.Equal(closed.Payload.Changed, []string{"status"}) ||
		closed.Payload.Close.Disposition != "ordinary" || closed.Payload.Close.RequestID != nil || closed.Actor["kind"] == "" ||
		closed.Payload.Close.Actor["kind"] != closed.Actor["kind"] || closed.Payload.Close.Actor["id"] != closed.Actor["id"] {
		t.Fatalf("the close of %s stored %s (%v), want issue.closed at revision 2, done under %s, its status changed, with an ordinary close mark by its writer",
			child, events[0], err, parent)
	}
	if fact, _, err := intake.DecodeDispatchEvent("ACME", child, events[0]); err != nil {
		t.Fatalf("the daemon decodes the close of %s: %v", child, err)
	} else if issue, ok := fact.(intake.DispatchIssue); !ok || issue.Key != child || issue.Type != "issue.closed" || issue.Status != record.DoneStatus || issue.Seq != 2 {
		t.Fatalf("the daemon decodes the close of %s as %#v, want the issue done at revision 2", child, fact)
	}
	sent := newlyPublished()
	eventID := fmt.Sprintf("dispatch-%d", closed.ID)
	if len(sent) != 3 || sent[0] != (liveBoardPublication{subject: "notifications.dispatch.issue." + child + ".issue.closed", eventID: eventID,
		dedupeKey: eventID, payload: string(events[0])}) {
		t.Fatalf("the close published %+v, want its issue.closed on the own subject of %s and a task dependency wake of each of its two ancestors", sent, child)
	}
	for i, ancestor := range []string{parent, root} {
		wake, err := json.Marshal(report.NewTaskDependencyWake(closed.ID, ancestor, "ACME"))
		if err != nil {
			t.Fatal(err)
		}
		if want := (liveBoardPublication{subject: "notifications.dispatch.issue.ACME." + ancestor + "." + report.TaskDependencyChangedEvent,
			eventID: eventID, dedupeKey: eventID + ":dependency:" + ancestor, payload: string(wake)}); sent[i+1] != want {
			t.Fatalf("the close sent %+v, want the task dependency wake of %s %+v", sent[i+1], ancestor, want)
		}
	}
	board.place(child, record.DoneStatus, parent, false)
	if sent := newlyPublished(); len(sent) != 0 {
		t.Fatalf("placing the closed %s done again published %+v, want nothing", child, sent)
	}
}
