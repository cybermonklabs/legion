//go:build e2e

package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const parentWaitsTreeHead = "0123456789abcdef0123456789abcdef01234567"

var parentWaitsDispatchActor = map[string]any{"kind": "system", "id": "dispatch"}

type treeTask struct {
	def         dispatch.WorkflowTask
	key         string
	attempt     string
	team        string
	readiness   int64
	planID      string
	planVersion int
	passed      bool
	closed      *time.Time
	release     string
}

type treeIssue struct {
	key    string
	parent *dispatch.WorkflowTaskReference
	plan   dispatch.WorkflowPlan
	tasks  []*treeTask
}

func treeTaskKey(issue, id string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(issue+"/"+id)).String()
}

func (i *treeIssue) selectPlan(plan dispatch.WorkflowPlan) {
	held := make(map[string]*treeTask, len(i.tasks))
	for _, task := range i.tasks {
		held[task.def.ID] = task
	}
	i.plan, i.tasks = plan, nil
	for _, def := range plan.Tasks {
		task, kept := held[def.ID]
		if !kept {
			task = &treeTask{key: treeTaskKey(i.key, def.ID)}
		}
		task.def = def
		i.tasks = append(i.tasks, task)
	}
}

func (i *treeIssue) task(id string) *treeTask {
	for _, task := range i.tasks {
		if task.def.ID == id || task.key == id {
			return task
		}
	}
	return nil
}

func (i *treeIssue) attemptOf(attempt string) *treeTask {
	for _, task := range i.tasks {
		if attempt != "" && task.attempt == attempt {
			return task
		}
	}
	return nil
}

func (i *treeIssue) openNeed(task *treeTask, statuses map[string]string) string {
	for _, need := range task.def.Needs {
		other := i.task(need)
		switch {
		case other == nil:
			return need
		case other.def.ChildIssue != "":
			if statuses[other.def.ChildIssue] != record.DoneStatus {
				return other.def.ChildIssue
			}
		case !other.passed:
			return need
		}
	}
	return ""
}

type treeTake struct {
	Issue, Task string
	Ready       bool
	Blocker     string
	Revision    int64
}

type treeClose struct {
	Issue     string
	RequestID string
	Expected  int64
	Reason    string
	Code      string
	Children  []string
	Event     int64
}

type taskFront struct {
	r                   *busRig
	mu                  sync.Mutex
	issues              map[string]*treeIssue
	takes               []treeTake
	bindings            map[string][]report.Binding
	closes              []treeClose
	answered            map[string]treeClose
	reads               map[string]int
	refusesOpenChildren bool
	afterClose          map[string]func()
	staleRows           map[string]map[string]any
	pubMu               sync.Mutex
	holding             map[string]bool
	queued              []heldPublish
	fates               []heldFate
	relays              map[int64]int64
}

type heldPublish struct {
	key, kind string
	id        int64
	raw       json.RawMessage
}

type heldFate struct {
	key, fate string
	id        int64
}

func newTaskFront(r *busRig) *taskFront {
	f := &taskFront{r: r, issues: map[string]*treeIssue{}, bindings: map[string][]report.Binding{},
		answered: map[string]treeClose{}, reads: map[string]int{}, refusesOpenChildren: true, afterClose: map[string]func(){},
		staleRows: map[string]map[string]any{}, holding: map[string]bool{}, relays: map[int64]int64{}}
	cutoverBoard(r, f.serve)
	return f
}

func (f *taskFront) model(key string, parent *dispatch.WorkflowTaskReference, plan dispatch.WorkflowPlan) {
	f.mu.Lock()
	defer f.mu.Unlock()
	issue := &treeIssue{key: key, parent: parent}
	issue.selectPlan(plan)
	f.issues[key] = issue
}

func (f *taskFront) models(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, held := f.issues[key]
	return held
}

func (f *taskFront) serve(w http.ResponseWriter, req *http.Request) bool {
	if req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues" && req.URL.Query().Get("project") != "" {
		return f.listing(w, req)
	}
	key := issueOfDispatchPath(req.URL.Path)
	if key == "" || !f.models(key) {
		return false
	}
	path, v2, internal := req.URL.Path, "/api/v2/issues/"+key, "/api/internal/issues/"+key
	tasks, isTask := strings.CutPrefix(path, v2+"/tasks/")
	taken, isTaken := strings.CutPrefix(path, internal+"/tasks/")
	launch, _ := calledLaunchPath(req)
	_, launchOfRun, _ := strings.Cut(path, "/runs/")
	switch {
	case req.Method == http.MethodGet && path == internal+"/workflow":
		f.mu.Lock()
		snapshot, _ := f.snapshotLocked(key)
		f.reads[key]++
		f.mu.Unlock()
		f.answer(w, req, snapshot)
	case req.Method == http.MethodPost && isTaken && strings.HasSuffix(taken, "/take"):
		f.take(w, req, key, strings.TrimSuffix(taken, "/take"))
	case req.Method == http.MethodPost && isTask && strings.HasSuffix(tasks, "/release/close"):
		f.release(w, req, key, strings.TrimSuffix(tasks, "/release/close"))
	case req.Method == http.MethodPost && isTask && strings.HasSuffix(tasks, "/release/open"):
		f.reopen(w, req, key, strings.TrimSuffix(tasks, "/release/open"))
	case strings.HasPrefix(launch, v2+"/runs/") && strings.Contains(launch, "/launches/"):
		f.launch(w, req, key, launchOfRun)
	case req.Method == http.MethodPost && path == v2+"/close":
		f.close(w, req, key)
	case req.Method == http.MethodPatch && path == "/api/v1/issues/"+key:
		before, seq := f.boardState(key)
		f.r.board.ServeHTTP(w, req)
		after, now := f.boardState(key)
		if now > seq {
			f.publishLatest(key)
		}
		if after.status != before.status {
			f.childMoved(key, before.status, after.status)
		}
	default:
		return false
	}
	return true
}

func (f *taskFront) answer(w http.ResponseWriter, req *http.Request, body any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil && !clientGone(req, err) {
		f.r.t.Errorf("write the Dispatch answer to %s %s: %v", req.Method, req.URL.Path, err)
	}
}

func (f *taskFront) boardState(key string) (liveDispatchIssue, int64) {
	b := f.r.board
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.issues[key], b.lastSeq(key)
}

func (f *taskFront) snapshotLocked(key string) (dispatch.WorkflowSnapshot, map[string]string) {
	issue := f.issues[key]
	b := f.r.board
	b.mu.Lock()
	held := b.issues[key]
	revision := b.lastSeq(key)
	statuses := map[string]string{}
	children := []dispatch.WorkflowChild{}
	for _, child := range slices.Sorted(maps.Keys(b.issues)) {
		state := b.issues[child]
		if state.parent != key {
			continue
		}
		statuses[child] = state.status
		children = append(children, dispatch.WorkflowChild{Labeled: state.handed, WorkflowIssueState: dispatch.WorkflowIssueState{
			Issue: child, Status: state.status, Open: state.status != record.DoneStatus,
		}})
	}
	b.mu.Unlock()
	open := held.status != record.DoneStatus
	inFlight := slices.Contains([]string{"in_progress", "testing", "needs_review"}, held.status)
	admits := slices.Contains([]string{"todo", "in_progress", "testing", "needs_review", "retro"}, held.status)
	plan := issue.plan
	plan.Tasks = slices.Clone(plan.Tasks)
	snapshot := dispatch.WorkflowSnapshot{
		Issue: key, Project: f.r.cfg.Project, Revision: revision, Repository: new(liveRepo), Open: open, Status: held.status,
		Labeled: held.handed, Parent: issue.parent, Children: children, Plan: &plan,
		Admission: dispatch.WorkflowAdmission{Eligible: open && held.handed && admits},
		Tasks:     []dispatch.WorkflowTaskSlot{}, Attempts: []dispatch.WorkflowAttempt{},
	}
	for i := range snapshot.Children {
		for _, task := range issue.tasks {
			if task.def.ChildIssue == snapshot.Children[i].Issue {
				snapshot.Children[i].TaskKey = task.key
			}
		}
	}
	for _, task := range issue.tasks {
		slot := dispatch.WorkflowTaskSlot{ID: task.def.ID, Key: task.key, Role: task.def.Role, ReadinessRevision: revision}
		switch {
		case task.def.ChildIssue != "":
			status := statuses[task.def.ChildIssue]
			slot.Child = &dispatch.WorkflowIssueState{Issue: task.def.ChildIssue, Status: status, Open: status != record.DoneStatus}
		case task.attempt == "":
			slot.Ready = open && inFlight && issue.openNeed(task, statuses) == ""
		default:
			slot.Attempt, slot.TeamRun, slot.LaunchReady = task.attempt, task.team, open && !task.passed && task.closed == nil
			slot.ClosedAt, slot.ReleaseID, slot.ReadinessRevision = task.closed, task.release, task.readiness
			attempt := dispatch.WorkflowAttempt{ID: task.attempt, Task: task.def.ID, TaskKey: task.key, TeamRun: task.team,
				TeamProject: f.r.cfg.Project, PlanID: task.planID, PlanVersion: task.planVersion, Definition: task.def, Current: true,
				Inputs: []dispatch.WorkflowInput{}}
			if task.passed {
				attempt.Decision, attempt.PassStands = "pass", true
				attempt.Report = &report.Receipt{ID: treeTaskKey(task.attempt, "report"), Issue: key, Run: task.attempt, Launch: 1,
					Status: report.Accepted}
			}
			snapshot.Attempts = append(snapshot.Attempts, attempt)
		}
		snapshot.Tasks = append(snapshot.Tasks, slot)
	}
	return snapshot, statuses
}

func (f *taskFront) take(w http.ResponseWriter, req *http.Request, key, id string) {
	var take dispatch.TaskTake
	if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.TeamRun == "" || take.RequestID == "" {
		f.r.t.Errorf("the take of %s task %s = %+v (%v), want a team run and a request id", key, id, take, err)
		answerRefusal(w, http.StatusBadRequest, "TASK_TAKE_INPUT", "a take names its team run and request")
		return
	}
	f.mu.Lock()
	issue := f.issues[key]
	task := issue.task(id)
	if task == nil {
		f.mu.Unlock()
		answerRefusal(w, http.StatusNotFound, "TASK_NOT_FOUND", "no task "+id+" in the selected plan of "+key)
		return
	}
	snapshot, statuses := f.snapshotLocked(key)
	ready := slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == task.key && slot.Ready })
	f.takes = append(f.takes, treeTake{Issue: key, Task: task.def.ID, Ready: ready, Blocker: issue.openNeed(task, statuses), Revision: snapshot.Revision})
	changed := false
	switch {
	case task.attempt != "" && task.team == take.TeamRun:
	case task.attempt != "" || !ready:
		f.mu.Unlock()
		answerRefusal(w, http.StatusConflict, "TASK_NOT_READY", fmt.Sprintf("task %s of %s is not ready at revision %d", task.def.ID, key, snapshot.Revision))
		return
	default:
		task.attempt, task.team, task.readiness, changed = uuid.NewString(), take.TeamRun, snapshot.Revision+1, true
		task.planID, task.planVersion = issue.plan.ID, int(issue.plan.Generation)
	}
	grant := dispatch.TaskGrant{Task: task.key, Attempt: task.attempt, TeamRun: task.team}
	f.mu.Unlock()
	if changed {
		f.emit(key, report.TaskChangedEvent, parentWaitsDispatchActor, map[string]any{"task": task.def.ID})
	}
	f.answer(w, req, grant)
}

func (f *taskFront) release(w http.ResponseWriter, req *http.Request, key, id string) {
	var input dispatch.TaskReleaseClose
	if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
		answerRefusal(w, http.StatusBadRequest, "TASK_RELEASE_INPUT", err.Error())
		return
	}
	f.mu.Lock()
	task := f.issues[key].task(id)
	if task == nil || task.attempt == "" {
		f.mu.Unlock()
		answerRefusal(w, http.StatusConflict, "TASK_NOT_HELD", "task "+id+" of "+key+" is not taken")
		return
	}
	if task.closed == nil {
		now := time.Now().UTC()
		task.closed, task.release = &now, cmp.Or(input.ReleaseID, uuid.NewString())
	}
	released := dispatch.TaskRelease{Task: task.key, ReleaseID: task.release, ClosedAt: task.closed, Launches: []dispatch.TaskLaunchEnd{}}
	f.mu.Unlock()
	f.answer(w, req, released)
}

func (f *taskFront) reopen(w http.ResponseWriter, req *http.Request, key, id string) {
	var input dispatch.TaskReleaseOpen
	if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
		answerRefusal(w, http.StatusBadRequest, "TASK_RELEASE_INPUT", err.Error())
		return
	}
	f.mu.Lock()
	task := f.issues[key].task(id)
	if task == nil || task.release == "" || task.release != input.ReleaseID {
		f.mu.Unlock()
		answerRefusal(w, http.StatusConflict, "TASK_RELEASE_NOT_HELD", "task "+id+" of "+key+" holds no release "+input.ReleaseID)
		return
	}
	task.closed = nil
	opened := dispatch.TaskRelease{Task: task.key, ReleaseID: task.release, Launches: []dispatch.TaskLaunchEnd{}}
	f.mu.Unlock()
	f.answer(w, req, opened)
}

func (f *taskFront) launch(w http.ResponseWriter, req *http.Request, key, rest string) {
	attempt, tail, _ := strings.Cut(rest, "/")
	number, execution := strings.CutSuffix(strings.TrimPrefix(tail, "launches/"), "/execution")
	f.mu.Lock()
	task := f.issues[key].attemptOf(attempt)
	f.mu.Unlock()
	if task == nil || number == "" || strings.Trim(number, "0123456789") != "" {
		f.r.board.ServeHTTP(w, req)
		return
	}
	switch {
	case execution && req.Method == http.MethodPut:
		w.WriteHeader(http.StatusNoContent)
	case !execution && req.Method == http.MethodGet:
		f.answer(w, req, map[string]any{"eligible": true})
	case !execution && req.Method == http.MethodPut:
		var binding report.Binding
		if err := json.NewDecoder(req.Body).Decode(&binding); err != nil {
			f.r.t.Errorf("decode the launch binding of %s attempt %s: %v", key, attempt, err)
			answerRefusal(w, http.StatusBadRequest, "LAUNCH_INPUT", err.Error())
			return
		}
		f.mu.Lock()
		f.bindings[attempt] = append(f.bindings[attempt], binding)
		f.mu.Unlock()
		f.answer(w, req, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{
			Workspace: "issue", PlaceKey: key, Repository: liveRepo, Revision: parentWaitsTreeHead,
		}})
	default:
		f.r.board.ServeHTTP(w, req)
	}
}

func (f *taskFront) close(w http.ResponseWriter, req *http.Request, key string) {
	body, err := io.ReadAll(req.Body)
	var ask struct {
		RequestID string `json:"request_id"`
		Expected  int64  `json:"expected_revision"`
		Reason    string `json:"reason"`
	}
	if err == nil {
		err = json.Unmarshal(body, &ask)
	}
	if err != nil {
		f.r.t.Errorf("decode the close request of %s: %v", key, err)
		answerRefusal(w, http.StatusBadRequest, "CLOSE_INPUT", "invalid close request")
		return
	}
	f.mu.Lock()
	if held, answered := f.answered[ask.RequestID]; answered && held.Code != "" {
		f.mu.Unlock()
		answerRefusal(w, http.StatusConflict, held.Code, "the close request "+ask.RequestID+" of "+key+" was answered "+held.Code)
		return
	}
	asked := treeClose{Issue: key, RequestID: ask.RequestID, Expected: ask.Expected, Reason: ask.Reason, Children: f.openChildren(key)}
	if len(asked.Children) > 0 && f.refusesOpenChildren {
		asked.Code = "CLOSE_CHILD_OPEN"
		f.closes = append(f.closes, asked)
		f.answered[ask.RequestID] = asked
		f.mu.Unlock()
		answerRefusal(w, http.StatusConflict, asked.Code, fmt.Sprintf("%s has a direct child that is not done, so it stays open: %s",
			key, strings.Join(asked.Children, ", ")))
		return
	}
	then := f.afterClose[key]
	if then == nil {
		f.mu.Unlock()
	}
	before, _ := f.boardState(key)
	req.Body = io.NopCloser(bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	f.r.board.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(recorder.Body.Bytes(), &refusal)
		asked.Code = cmp.Or(refusal.Code, fmt.Sprintf("HTTP_%d", recorder.Code))
	}
	after, _ := f.boardState(key)
	moved := asked.Code == "" && after.status != before.status
	var closing heldPublish
	if moved {
		closing = f.latest(key)
		asked.Event = closing.id
	}
	switch {
	case then != nil:
		if moved {
			f.announce(closing, before.status, after.status)
			delete(f.afterClose, key)
			then()
		}
		f.closes = append(f.closes, asked)
		f.answered[ask.RequestID] = asked
		f.mu.Unlock()
	case !moved:
		f.mu.Lock()
		f.closes = append(f.closes, asked)
		f.answered[ask.RequestID] = asked
		f.mu.Unlock()
	}
	for name, values := range recorder.Header() {
		w.Header()[name] = values
	}
	w.WriteHeader(recorder.Code)
	_, _ = w.Write(recorder.Body.Bytes())
	if then == nil && moved {
		f.announce(closing, before.status, after.status)
		f.mu.Lock()
		f.closes = append(f.closes, asked)
		f.answered[ask.RequestID] = asked
		f.mu.Unlock()
	}
}

func (f *taskFront) openChildren(key string) []string {
	b := f.r.board
	b.mu.Lock()
	defer b.mu.Unlock()
	var open []string
	for _, child := range slices.Sorted(maps.Keys(b.issues)) {
		if state := b.issues[child]; state.parent == key && state.status != record.DoneStatus {
			open = append(open, child)
		}
	}
	return open
}

func (f *taskFront) emit(key, kind string, actor, payload map[string]any) busEvent {
	var e busEvent
	f.r.board.storeAtNext(key, func(seq int64) (int64, json.RawMessage) {
		e = busEvent{ID: f.r.board.nextEventIDLocked(), Key: key, Type: kind, Seq: seq, Actor: actor, Payload: maps.Clone(payload),
			At: time.Now().UTC().Truncate(time.Microsecond)}
		if kind == "issue.updated" || kind == "issue.closed" {
			e.Payload["last_seq"] = seq
		}
		return e.ID, e.raw()
	})
	f.publishRaw(key, kind, e.ID, e.raw())
	return e
}

func (f *taskFront) latest(key string) heldPublish {
	b := f.r.board
	b.mu.Lock()
	seq := b.lastSeq(key)
	latest := heldPublish{key: key}
	for held, event := range b.events[key] {
		if liveEventSeq(b.t, key, event) == seq {
			latest.id, latest.raw = held, event
		}
	}
	b.mu.Unlock()
	if latest.raw == nil {
		f.r.t.Errorf("the board holds no event of %s at its revision %d to publish", key, seq)
		return latest
	}
	var header struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(latest.raw, &header); err != nil {
		f.r.t.Errorf("read the type of %s's event at %d: %v", key, seq, err)
		return heldPublish{key: key}
	}
	latest.kind = header.Type
	return latest
}

func (f *taskFront) publishLatest(key string) {
	if latest := f.latest(key); latest.raw != nil {
		f.publishRaw(key, latest.kind, latest.id, latest.raw)
	}
}

func (f *taskFront) announce(event heldPublish, from, to string) {
	if event.raw != nil {
		f.publishRaw(event.key, event.kind, event.id, event.raw)
	}
	f.relay(event.id, f.childMoved(event.key, from, to))
}

func (f *taskFront) relay(event, parent int64) {
	f.pubMu.Lock()
	defer f.pubMu.Unlock()
	if parent != 0 {
		f.relays[event] = parent
	}
}

func (f *taskFront) publishRaw(key, kind string, id int64, raw json.RawMessage) {
	f.pubMu.Lock()
	if f.holding[key] && slices.Contains([]string{"issue.updated", "issue.closed", "child.status"}, kind) {
		f.queued = append(f.queued, heldPublish{key: key, kind: kind, id: id, raw: raw})
		f.fates = append(f.fates, heldFate{key: key, fate: "queued", id: id})
		f.pubMu.Unlock()
		return
	}
	f.pubMu.Unlock()
	f.send(key, kind, id, raw)
}

func (f *taskFront) send(key, kind string, id int64, raw json.RawMessage) {
	subject := dispatchSubject(key, kind)
	encoded, err := json.Marshal(dispatchEnvelope(subject, id, raw))
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err = f.r.js.Publish(ctx, subject, encoded)
		cancel()
	}
	if err != nil {
		f.r.t.Errorf("publish %s event %d on %s: %v", key, id, subject, err)
	}
}

func (f *taskFront) childMoved(key, from, to string) int64 {
	held, _ := f.boardState(key)
	if held.parent == "" || !f.r.board.feeds(held.parent) {
		return 0
	}
	return f.emit(held.parent, "child.status", parentWaitsDispatchActor, map[string]any{"child_key": key, "from": from, "to": to}).ID
}

func (f *taskFront) pass(key, id string) {
	f.r.t.Helper()
	f.mu.Lock()
	task := f.issues[key].task(id)
	if task == nil || task.attempt == "" {
		f.mu.Unlock()
		f.r.t.Fatalf("pass %s task %s, which is not taken", key, id)
	}
	task.passed = true
	f.mu.Unlock()
	f.r.note("Dispatch accepted the report of %s task %s on attempt %s and its pass stands", key, id, task.attempt)
	f.emit(key, report.TaskChangedEvent, parentWaitsDispatchActor, map[string]any{"task": id})
}

func (f *taskFront) selectPlan(key string, plan dispatch.WorkflowPlan) {
	f.mu.Lock()
	f.issues[key].selectPlan(plan)
	f.mu.Unlock()
	f.r.note("Dispatch selected plan %s generation %d of %s, tasks %s", plan.ID, plan.Generation, key, treeTaskIDs(plan))
	f.emit(key, report.TaskChangedEvent, parentWaitsDispatchActor, map[string]any{"plan": plan.ID})
}

func (f *taskFront) move(key, status string, actor map[string]any, handed bool) busEvent {
	f.r.t.Helper()
	b := f.r.board
	b.mu.Lock()
	held, ok := b.issues[key]
	if !ok {
		b.mu.Unlock()
		f.r.t.Fatalf("move %s, an issue the board does not hold", key)
	}
	before := held.status
	held.status, held.handed = status, handed
	b.issues[key] = held
	b.mu.Unlock()
	var parent any
	if held.parent != "" {
		parent = held.parent
	}
	kind := "issue.updated"
	if status == record.DoneStatus {
		kind = "issue.closed"
	}
	e := f.emit(key, kind, actor, map[string]any{
		"key": key, "status": status, "title": key, "rank": "A1", "labels": liveDispatchLabels(handed), "parent": parent,
		"resolved_repo": liveRepo, "changed": []string{"status"}, "blocked_by": []string{}, "claim": nil,
	})
	f.r.note("drove Dispatch's %s of %s: %s -> %s by %s at sequence %d, event %d", kind, key, before, status, actorName(actor), e.Seq, e.ID)
	if before != status {
		f.relay(e.ID, f.childMoved(key, before, status))
	}
	return e
}

func (f *taskFront) attempt(key, id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if task := f.issues[key].task(id); task != nil {
		return task.attempt
	}
	return ""
}

func (f *taskFront) takesOf(key, id string) []treeTake {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(f.takes), func(take treeTake) bool { return take.Issue != key || take.Task != id })
}

func (f *taskFront) closesOf(key string) []treeClose {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(f.closes), func(asked treeClose) bool { return asked.Issue != key })
}

func (f *taskFront) dump() {
	f.mu.Lock()
	defer f.mu.Unlock()
	fmt.Printf("   stand-in record: takes %+v\n", f.takes)
	fmt.Printf("   stand-in record: closes %+v\n", f.closes)
	fmt.Printf("   stand-in record: workflow reads %v\n", f.reads)
	fmt.Printf("   stand-in record: launch bindings %d\n", len(f.bindings))
	for _, key := range slices.Sorted(maps.Keys(f.issues)) {
		snapshot, _ := f.snapshotLocked(key)
		encoded, _ := json.Marshal(map[string]any{"revision": snapshot.Revision, "status": snapshot.Status, "tasks": snapshot.Tasks})
		fmt.Printf("   stand-in record: %s %s\n", key, encoded)
	}
}

func treeTaskIDs(plan dispatch.WorkflowPlan) string {
	ids := make([]string, 0, len(plan.Tasks))
	for _, task := range plan.Tasks {
		needs := ""
		if len(task.Needs) > 0 {
			needs = " needs " + strings.Join(task.Needs, ",")
		}
		bound := ""
		if task.ChildIssue != "" {
			bound = " bound to " + task.ChildIssue
		}
		ids = append(ids, fmt.Sprintf("%s(%s%s%s)", task.ID, cmp.Or(task.Role, "no role"), bound, needs))
	}
	return strings.Join(ids, " ")
}

func treePlan(issue, source string, generation int64, tasks ...dispatch.WorkflowTask) dispatch.WorkflowPlan {
	return dispatch.WorkflowPlan{ID: treeTaskKey(issue, fmt.Sprintf("plan/%d", generation)), Generation: generation, Source: source, Tasks: tasks}
}

func settledClose(asked treeClose) bool {
	return asked.RequestID == uuid.NewSHA1(closeRequestNamespace, fmt.Appendf(nil, "task/%s/%d", asked.Issue, asked.Expected)).String()
}

func treeWork(id, role string, needs ...string) dispatch.WorkflowTask {
	return dispatch.WorkflowTask{ID: id, Role: role, Needs: append([]string{}, needs...), Merges: new(false)}
}

func treeDelegated(id, child string) dispatch.WorkflowTask {
	return dispatch.WorkflowTask{ID: id, Role: "implementer", Needs: []string{}, ChildIssue: child, Merges: new(false)}
}

type parentWaitsTree struct {
	*busRig
	front *taskFront
}

func newParentWaitsTree(t *testing.T) *parentWaitsTree {
	t.Helper()
	r := newBusRigOn(newLiveProof(t, "scripts/e2e/parent-waits.sh"))
	r.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	r.cfg.AdmissionCap = 8
	p := &parentWaitsTree{busRig: r, front: newTaskFront(r)}
	recordOutboxWrites(t, r.st.Pool())
	t.Cleanup(func() {
		if t.Failed() {
			p.front.dump()
			p.dumpSpawns()
			p.dumpLog()
		}
	})
	return p
}

func (p *parentWaitsTree) seedTaskRoot(key string, plan dispatch.WorkflowPlan) {
	p.t.Helper()
	p.seedRoot(p.rootAt(key, phase.Admitted), record.DesignGate{
		Step: record.DesignStepSpec, ArtifactID: "spec-" + key, LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true,
	})
	p.seed("the admission slot of "+key, func(ctx context.Context, tx pgx.Tx) error { return p.admit(ctx, tx, key) })
	p.board.feed(key, 2)
	p.store(p.issueUpdated(key, "in_progress", 2).with(map[string]any{"changed": []string{"title"}}))
	p.front.model(key, nil, plan)
	p.note("seeded: %s in_progress, admitted with its design gate approved and holding a slot; Dispatch serves its selected %s plan %s",
		key, plan.Source, treeTaskIDs(plan))
}

func (p *parentWaitsTree) seedChild(key, parent string, bound bool, plan dispatch.WorkflowPlan) {
	p.t.Helper()
	p.board.place(key, "backlog", parent, false)
	p.board.feed(key, 1)
	if bound {
		p.front.model(key, &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: treeTaskKey(parent, "delegated")}, plan)
	}
	p.note("seeded: %s backlog under %s, unlabelled, bound to a task of its parent: %t", key, parent, bound)
}

func (p *parentWaitsTree) spawns(issue string, role claim.Role) []fake.Call {
	return slices.DeleteFunc(p.rt.Calls(), func(call fake.Call) bool {
		return call.Method != "Spawn" || call.Spec.Issue != issue || call.Spec.Role != role
	})
}

func (p *parentWaitsTree) waitSpawn(issue string, role claim.Role) fake.Call {
	p.t.Helper()
	testwait.Eventually(p.t, fmt.Sprintf("a %s process for %s", role, issue), func() bool { return len(p.spawns(issue, role)) > 0 })
	call := p.spawns(issue, role)[0]
	p.note("read back: the daemon started a %s process for %s, claim %s", role, issue, call.Spec.Claim)
	return call
}

func (p *parentWaitsTree) slotted(issue string) bool {
	p.t.Helper()
	return taskAdmissionSlot(context.Background(), p.t, p.busRig, issue)
}

type treeOutboxRow struct {
	ID      int64
	Kind    string
	Payload string
}

func (p *parentWaitsTree) outboxOf(issue string) []treeOutboxRow {
	p.t.Helper()
	rows, err := p.st.Pool().Query(context.Background(), `select id, kind, payload::text from outbox_written
		where issue = $1 or payload->>'issue' = $1 order by id`, issue)
	if err != nil {
		p.t.Fatalf("read the durable effects of %s: %v", issue, err)
	}
	defer rows.Close()
	var written []treeOutboxRow
	for rows.Next() {
		var row treeOutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Payload); err != nil {
			p.t.Fatalf("read the durable effects of %s: %v", issue, err)
		}
		written = append(written, row)
	}
	if err := rows.Err(); err != nil {
		p.t.Fatalf("read the durable effects of %s: %v", issue, err)
	}
	return written
}

func (p *parentWaitsTree) noBlanketWait(issue string) {
	p.t.Helper()
	recorded := p.recorded(issue)
	if recorded.Phase == phase.AwaitingChildren || recorded.WaitsOnChildren() || recorded.ReleasedForWaitAt != nil || !p.slotted(issue) {
		p.t.Fatalf("%s stands at %s, children wait %+v, released for a wait at %v, slot held %t; want no wait on its open child and its slot kept",
			issue, recorded.Phase, recorded.ChildrenWait, recorded.ReleasedForWaitAt, p.slotted(issue))
	}
	for _, row := range p.outboxOf(issue) {
		if row.Kind == string(record.OutboxKindPhaseEnded) || strings.Contains(row.Payload, "awaiting-children") ||
			strings.Contains(row.Payload, "awaiting_children") {
			p.t.Fatalf("the daemon queued a whole-parent wait effect for %s: outbox row %d %s %s", issue, row.ID, row.Kind, row.Payload)
		}
	}
	state := p.d.state()
	for _, held := range state.Admission.Held {
		if held.Issue == issue {
			p.t.Fatalf("admission holds %s: %+v", issue, held)
		}
	}
	if !slices.Contains(state.Admission.Active, issue) {
		p.t.Fatalf("admission.active = %v, want %s in it", state.Admission.Active, issue)
	}
}

func (p *parentWaitsTree) publishedNotices() map[int64]int {
	p.t.Helper()
	published := map[int64]int{}
	for line := range strings.SplitSeq(p.logs.String(), "\n") {
		var logged struct {
			Msg string `json:"msg"`
			Row int64  `json:"row"`
		}
		if json.Unmarshal([]byte(line), &logged) == nil && logged.Msg == "outbox notice published" {
			published[logged.Row]++
		}
	}
	return published
}

func (p *parentWaitsTree) noDuplicateEffects(moved int64, issues ...string) {
	p.t.Helper()
	published := p.publishedNotices()
	for _, issue := range issues {
		seen := map[string]int64{}
		var sent int
		var dropped []int64
		for _, row := range p.outboxOf(issue) {
			if row.Kind != string(record.OutboxKindNotice) {
				continue
			}
			if published[row.ID] == 0 {
				dropped = append(dropped, row.ID)
				continue
			}
			if published[row.ID] > 1 {
				p.t.Fatalf("the daemon published notice row %d for %s %d times: %s", row.ID, issue, published[row.ID], row.Payload)
			}
			input := "the first input"
			if moved > 0 && row.ID > moved {
				input = "the person's move"
			}
			if held, twice := seen[input+" "+row.Payload]; twice {
				p.t.Fatalf("the daemon published the same notice for %s twice for %s, outbox rows %d and %d: %s", issue, input, held, row.ID, row.Payload)
			}
			seen[input+" "+row.Payload] = row.ID
			sent++
		}
		p.note("read back: the daemon published %d notices for %s, none twice for one input; notice rows it wrote and never published: %v", sent, issue, dropped)
	}
}

func (p *parentWaitsTree) starts(issue string, role claim.Role) int {
	p.t.Helper()
	var n int
	if err := p.st.Pool().QueryRow(context.Background(), `select count(*) from outbox_written
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2`, issue, string(role)).Scan(&n); err != nil {
		p.t.Fatalf("count the %s starts of %s: %v", role, issue, err)
	}
	return n
}

func (p *parentWaitsTree) dumpSpawns() {
	for _, call := range p.rt.Calls() {
		if call.Method == "Spawn" || call.Method == "Resume" {
			fmt.Printf("   runtime: %s %s %s claim %s\n", call.Method, call.Spec.Issue, call.Spec.Role, call.Spec.Claim)
		}
	}
}

func (p *parentWaitsTree) dumpLog() {
	shown := 0
	for line := range strings.SplitSeq(p.logs.String(), "\n") {
		if !strings.Contains(line, `"level":"WARN"`) && !strings.Contains(line, `"level":"ERROR"`) {
			continue
		}
		if shown++; shown > 120 {
			fmt.Println("   daemon log: more warnings follow")
			return
		}
		if len(line) > 600 {
			line = line[:600] + "..."
		}
		fmt.Printf("   daemon log: %s\n", line)
	}
}

type busArchitect struct {
	root, session, secret string
	shim                  *shim
}

func (r *busRig) architectClaim(key string) {
	r.t.Helper()
	token, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
		Token: token, Project: r.project, Tree: key, Issue: key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(r.t)),
	}); err != nil {
		r.t.Fatalf("record the architect's unfinished launch on %s: %v", key, err)
	}
	writePrompt(r.t, r.cfg, token)
}

func (r *busRig) registerArchitect(key string) busArchitect {
	t := r.t
	t.Helper()
	token, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launch of "+string(token), func() bool {
		return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token
		})
	})
	launch := lastLaunch(t, r.rt, token)
	shim := dialShim(t, r.built.address, launch.BootToken)
	session := parentWaitArchitectSession(key)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	return busArchitect{root: key, session: session, secret: registered.Secret, shim: shim}
}

func parentWaitArchitectSession(issue string) string {
	return "ses_" + strings.ToLower(strings.ReplaceAll(issue, "-", "_"))
}

func (p *parentWaitsTree) closeRoot(architect busArchitect, reason string) {
	p.t.Helper()
	status, answer := p.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: architect.session, Secret: architect.secret, Tree: architect.root, Issue: architect.root}, false)
	if status != http.StatusOK {
		p.t.Fatalf("the architect's grant on %s = %d %s, want 200", architect.root, status, answer)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(answer, &granted); err != nil {
		p.t.Fatalf("decode the grant: %v", err)
	}
	status, answer = p.d.request(http.MethodPost, "/legion/v1/roots/close",
		map[string]any{"grantId": granted.GrantID, "issue": architect.root, "reason": reason}, false)
	if status != http.StatusOK {
		p.t.Fatalf("close_root of %s = %d %s, want 200: the daemon queues the verified close request and Dispatch decides", architect.root, status, answer)
	}
	p.note("drove the architect's close_root of %s: %d", architect.root, status)
}

func (p *parentWaitsTree) waitClose(issue, code string) treeClose {
	p.t.Helper()
	var found treeClose
	testwait.Eventually(p.t, fmt.Sprintf("a close request of %s answered %q", issue, code), func() bool {
		for _, asked := range p.front.closesOf(issue) {
			if asked.Code == code {
				found = asked
				return true
			}
		}
		return false
	})
	p.note("read back: Dispatch answered the close request %s of %s at revision %d %q (open children %v, reason %q)",
		found.RequestID, issue, found.Expected, cmp.Or(found.Code, "closed"), found.Children, found.Reason)
	return found
}

func (p *parentWaitsTree) takenOnlyWhenReady(issue, id string) {
	p.t.Helper()
	for _, take := range p.front.takesOf(issue, id) {
		if !take.Ready || take.Blocker != "" {
			p.t.Fatalf("the daemon asked to take %s task %s at revision %d while it was not ready, waiting on %s", issue, id, take.Revision, take.Blocker)
		}
	}
}

func closeOutcome(asked treeClose) string {
	who := "other"
	if settledClose(asked) {
		who = "own"
	}
	return who + " " + cmp.Or(asked.Code, "closed")
}

func (f *taskFront) ledgerDiffers(takes map[string]int, closes map[string][]string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var differs []string
	taken := map[string]int{}
	for _, take := range f.takes {
		name := take.Issue + "/" + take.Task
		if taken[name]++; taken[name] > takes[name] || !take.Ready {
			differs = append(differs, fmt.Sprintf("take %d of %s at revision %d (ready %t, waiting on %q) is not one the case advertises",
				taken[name], name, take.Revision, take.Ready, take.Blocker))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(takes)) {
		if taken[name] < takes[name] {
			differs = append(differs, fmt.Sprintf("%s was taken %d times, want %d", name, taken[name], takes[name]))
		}
	}
	answered := map[string][]string{}
	for issue := range closes {
		answered[issue] = nil
	}
	for _, asked := range f.closes {
		answered[asked.Issue] = append(answered[asked.Issue], closeOutcome(asked))
	}
	for _, issue := range slices.Sorted(maps.Keys(answered)) {
		if !slices.Equal(answered[issue], closes[issue]) {
			differs = append(differs, fmt.Sprintf("Dispatch answered the closes of %s %q, want %q", issue, answered[issue], closes[issue]))
		}
	}
	return differs
}

func (p *parentWaitsTree) finalLedger(takes map[string]int, closes map[string][]string) {
	p.t.Helper()
	var differs []string
	if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
		differs = p.front.ledgerDiffers(takes, closes)
		return len(differs) != 0
	}) {
		p.t.Fatalf("the stand-in's final ledger differs from the takes and closes the case advertises: %s", strings.Join(differs, "; "))
	}
	p.note("read back over 2s: the stand-in's final ledger holds the takes %v and the closes %v, and no other take or close", takes, closes)
}

func TestParentStartupCatchUpOnce(t *testing.T) {
	t.Parallel()
	t.Run("restored-at-boot", func(t *testing.T) { parentStartupCatchUp(t, false) })
	t.Run("saved-by-previous-binary", func(t *testing.T) { parentStartupCatchUp(t, true) })
}

func parentStartupCatchUp(t *testing.T, saved bool) {
	t.Helper()
	r := newBusRigOn(newLiveProofOn(t, testnats.InProcessURL(t)))
	r.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	p := &parentWaitsTree{busRig: r, front: newTaskFront(r)}
	root, child := r.key(1), r.key(2)
	recordOutboxWrites(t, r.st.Pool())
	p.seedTaskRoot(root, treePlan(root, "default", 1, treeWork("preceding", "implementer"), treeDelegated("delegated", child)))
	p.seedChild(child, root, true, treePlan(child, "owner", 1, treeWork("original", "implementer")))
	r.architectClaim(root)
	token, err := claim.NewToken(r.project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	const launch, generation = 2, 1
	engine := workflow.New(r.records, engineConfig(r.cfg, "", nil), quietLogger(), workflowtest.Core)
	var savedStart int64
	if saved {
		r.seed("the previous binary's unmarked architect start", func(ctx context.Context, tx pgx.Tx) error {
			ctx = engine.OpenFact(ctx)
			root, err := r.records.Issue(ctx, tx, root)
			if err != nil {
				return err
			}
			if err := engine.StartArchitect(ctx, tx, *root); err != nil {
				return err
			}
			if err := engine.SettleFact(ctx, tx); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'start' and payload->>'role' = 'architect' and not (payload ? 'reason')`, root.Key).Scan(&savedStart)
		})
	}
	repair := make(chan int64, 1)
	var release atomic.Bool
	r.boot(func(o *overrides) {
		o.holdOutbox = func(row record.OutboxRow) bool {
			if release.Load() || row.Issue != root || row.Kind != record.OutboxKindSupervise {
				return false
			}
			var start record.SuperviseRequest
			if json.Unmarshal(row.Payload, &start) != nil || start.Op != "start" || start.Role != claim.RoleArchitect || start.Entry == 0 {
				return false
			}
			select {
			case repair <- row.ID:
			default:
			}
			return true
		}
	})
	barrier := testwait.Context(t)
	var start int64
	select {
	case start = <-repair:
	case <-barrier.Done():
		t.Fatal("boot did not queue the missing architect entry of the slotted parent")
	}
	if saved && start != savedStart {
		t.Fatalf("boot replaced the saved architect start %d with row %d", savedStart, start)
	}
	session := parentWaitArchitectSession(root)
	r.notices.holds(string(token), session)
	r.notices.refuseUnheldRoles()
	architect := r.registerArchitect(root)
	readyID := fmt.Sprintf("supervise:%s:%d:ready", token, launch)
	startID := fmt.Sprintf("start-running:%s:%d", token, start)
	topic := notify.RoleTopicPrefix + string(token)
	const changed = "parent after the committed answer"
	countCatchUps := func() (toArchitect, elsewhere int, changedKeys []string) {
		r.notices.mu.Lock()
		defer r.notices.mu.Unlock()
		for _, sent := range r.notices.accepted {
			var notice record.Notice
			if json.Unmarshal([]byte(sent.Payload), &notice) != nil || notice.CatchUp == nil {
				continue
			}
			if sent.Topic == topic && notice.Role == claim.RoleArchitect && notice.CatchUp.Generation == generation &&
				notice.CatchUp.Launch == launch && slices.ContainsFunc(notice.CatchUp.Issues, func(i record.CatchUpIssue) bool { return i.Key == root }) {
				toArchitect++
				if slices.ContainsFunc(notice.CatchUp.Issues, func(i record.CatchUpIssue) bool { return i.Key == root && i.Title == changed }) {
					changedKeys = append(changedKeys, sent.DedupeKey)
				}
			} else {
				elsewhere++
			}
		}
		return toArchitect, elsewhere, changedKeys
	}
	catchUpsPending := func() int {
		t.Helper()
		var pending int
		if err := r.st.Pool().QueryRow(barrier, `select count(*) from outbox where id = $2
			or (issue = $1 and kind = 'notice' and payload->>'kind' = 'catch-up')`, root, start).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending
	}
	testwait.Eventually(t, "the supervisor's ready fact to be committed and its catch-up accepted before the repair start runs", func() bool {
		toArchitect, _, _ := countCatchUps()
		return r.processedAs(terminalSource, readyID) && toArchitect > 0 && catchUpsPending() == 1
	})
	release.Store(true)
	prompt := architect.shim.prompt()
	if prompt.DeliveryID != fmt.Sprintf("%s%d", outboxDeliveryPrefix, start) || prompt.Message == "" {
		t.Fatalf("the architect did not receive the distinct entry assignment from repair row %d", start)
	}
	testwait.Eventually(t, "the repair start and every parent catch-up to leave the outbox", func() bool { return catchUpsPending() == 0 })
	oneLaunch := func() {
		t.Helper()
		var actualSession string
		var actualLaunch int
		if err := r.st.Pool().QueryRow(barrier, "select session, generation from claims where token = $1", string(token)).Scan(&actualSession, &actualLaunch); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == claim.RoleArchitect {
				n++
			}
		}
		if n != 1 || actualLaunch != launch || actualSession != session {
			t.Fatalf("architect launches = %d and parent claim = %s/%d, want one launch and the original session at generation %d", n, actualSession, actualLaunch, launch)
		}
	}
	oneLaunch()
	if toArchitect, elsewhere, _ := countCatchUps(); toArchitect != 1 || elsewhere != 0 {
		published := p.publishedNotices()
		ids := slices.Collect(maps.Keys(published))
		var readyRows, startRows int
		if err := r.st.Pool().QueryRow(barrier, `select
			count(*) filter (where e.source = 'supervise' and e.event_id = $3),
			count(*) filter (where e.source = 'outbox' and e.event_id = $4)
			from outbox_written w left join processed_events e on e.xmin = w.xmin
			where w.issue = $1 and w.id = any($2) and w.kind = 'notice' and w.payload->>'kind' = 'catch-up'`,
			root, ids, readyID, startID).Scan(&readyRows, &startRows); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("launch %d at issue generation %d: received %d parent startup catch-ups and %d off-target catch-ups, want 1 and 0 (published rows from supervisor ready: %d, from running repair start: %d)",
			launch, generation, toArchitect, elsewhere, readyRows, startRows)
	}
	t.Log("accepted one startup catch-up and gave the saved handout without another launch")
	if saved {
		return
	}
	sh := architect.shim
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	sh.send(shimwire.AgentEnd{})
	sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
	const askSeq = 3
	ask := uuid.NewString()
	r.openQuestion(root, ask, askSeq)
	r.seed("the parent waiting on the recorded question", func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, root)
		if err != nil {
			return err
		}
		issue.Title = changed
		issue.Awaiting = &record.Awaiting{Ask: ask, Since: record.EventMark{Seq: askSeq}}
		return engine.WriteIssue(ctx, tx, *issue)
	})
	answer := r.askAnswered(root, ask, askSeq+1, busPerson)
	r.store(answer)
	r.board.feed(root, answer.Seq)
	r.handled(r.publish(answer))
	var answerStart int64
	testwait.Eventually(t, "the answered wait to write a start", func() bool {
		if err := r.st.Pool().QueryRow(barrier, `select coalesce(max(id), 0) from outbox_written
			where issue = $1 and kind = 'supervise' and payload->'awaiting'->>'Ask' = $2`, root, ask).Scan(&answerStart); err != nil {
			t.Fatal(err)
		}
		return answerStart != 0
	})
	testwait.Eventually(t, "the answered wait's start and catch-up to leave the outbox", func() bool {
		var pending bool
		if err := r.st.Pool().QueryRow(barrier, `select exists (select 1 from outbox where issue = $1
			and ((kind = 'supervise' and payload->'awaiting'->>'Ask' = $2) or (kind = 'notice' and payload->>'kind' = 'catch-up')))`,
			root, ask).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return !pending
	})
	if toArchitect, elsewhere, keys := countCatchUps(); toArchitect != 2 || elsewhere != 0 || len(keys) != 1 || keys[0] == "" {
		t.Fatalf("answered wait: received %d new parent catch-ups and %d off-target, want one new notice showing the changed input under a publication key",
			toArchitect-1, elsewhere)
	}
	r.handled(r.publish(answer))
	var repeatedStart int64
	r.seed("the answered entry reissued as a new outbox row", func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		issue, err := r.records.Issue(ctx, tx, root)
		if err != nil {
			return err
		}
		rows, err := r.records.Phases(ctx, tx, root)
		if err != nil {
			return err
		}
		if err := engine.SendArchitectStart(ctx, tx, *issue, record.ArchitectRow(rows)); err != nil {
			return err
		}
		if err := engine.SettleFact(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise' and id > $2
			and payload->'awaiting'->>'Ask' = $3`, root, answerStart, ask).Scan(&repeatedStart)
	})
	testwait.Eventually(t, "the new start row for the same answer to commit its effects and drain", func() bool {
		var pending bool
		if err := r.st.Pool().QueryRow(barrier, `select exists (select 1 from outbox where id = $2
			or (issue = $1 and kind = 'notice' and payload->>'kind' = 'catch-up'))`, root, repeatedStart).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return !pending && r.processedAs("outbox", fmt.Sprintf("start-running:%s:%d", token, repeatedStart))
	})
	if toArchitect, elsewhere, _ := countCatchUps(); toArchitect != 2 || elsewhere != 0 {
		t.Fatalf("replayed answer: received %d total parent catch-ups and %d off-target, want two total and zero off-target", toArchitect, elsewhere)
	}
	oneLaunch()
	t.Log("accepted one new catch-up for the recorded answer on the original architect launch")
}

// TestParentWaitsLive runs a whole daemon on the current task wire against the task stand-in
// (taskFront). The stand-in serves what Dispatch serves for an issue whose selected plan names roles:
// each slot's readiness, take, launch binding, release, and the verified close, which refuses to close
// a parent while a child is open (CLOSE_CHILD_OPEN). A slot is ready only when its issue is in flight
// and each need is met; a need on a task bound to a child is met only by that child's close, as
// TestComposedWorkflowOpenChildLive checks on real Dispatch. Each change is an event on the issue's
// log, published on its subject, and a child's status change adds child.status to its parent's log,
// as Dispatch does. The root's default plan has a preceding task, a task bound to the child, and a
// tester that needs the child's result; a later owner plan adds an independent reviewer. At the end
// the stand-in's ledger holds one take of each task that runs, the architect's refused close, the
// parent's own close and the child's close, and no other take or close request.
//
//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names, whose stream ENVOY_NOTIFICATIONS it creates.
func TestParentWaitsLive(t *testing.T) {
	p := newParentWaitsTree(t)
	root, child := p.key(1), p.key(2)
	p.seedTaskRoot(root, treePlan(root, "default", 1,
		treeWork("preceding", "implementer"), treeDelegated("delegated", child), treeWork("waiting", "tester", "delegated")))
	p.seedChild(child, root, true, treePlan(child, "owner", 1, treeWork("original", "implementer")))
	p.architectClaim(root)
	token, err := claim.NewToken(p.project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	p.notices.holds(string(token), parentWaitArchitectSession(root))
	p.boot()
	var architect busArchitect
	var preceding string
	p.step("step1-the-default-plan-starts-its-preceding-task-and-holds-its-declared-consumer", func() {
		p.waitSpawn(root, claim.RoleImplementer)
		architect = p.registerArchitect(root)
		preceding = p.front.attempt(root, "preceding")
		if preceding == "" || len(p.front.takesOf(root, "waiting")) != 0 || !p.slotted(root) {
			t.Fatalf("preceding attempt %q, takes of waiting %+v, slot %t; want the preceding task taken, the consumer of the child not, and the root in its slot",
				preceding, p.front.takesOf(root, "waiting"), p.slotted(root))
		}
		if p.slotted(child) || len(p.spawns(child, claim.RoleImplementer)) != 0 {
			t.Fatalf("%s was admitted or started before its release", child)
		}
		p.note("read back: %s took preceding on attempt %s and holds its slot; waiting is not taken; %s is not admitted", root, preceding, child)
	})
	p.step("step2-the-released-child-starts-once-and-only-its-declared-consumer-waits", func() {
		p.front.move(child, "todo", map[string]any{"kind": "session", "id": architect.session}, true)
		testwait.Eventually(t, child+" admitted into a slot", func() bool { return p.slotted(child) })
		p.waitSpawn(child, claim.RoleImplementer)
		recorded := p.recorded(child)
		if recorded.Parent == nil || *recorded.Parent != root || recorded.Tree != root {
			t.Fatalf("%s is recorded under %v in tree %s, want under %s in its tree", child, recorded.Parent, recorded.Tree, root)
		}
		p.takenOnlyWhenReady(root, "waiting")
		if len(p.front.takesOf(root, "waiting")) != 0 || p.front.attempt(root, "preceding") != preceding {
			t.Fatalf("the release took the consumer %+v or replaced the preceding attempt %s with %s",
				p.front.takesOf(root, "waiting"), preceding, p.front.attempt(root, "preceding"))
		}
		p.noBlanketWait(root)
		p.note("read back: %s admitted and its original task started; %s keeps its slot and its preceding attempt %s; waiting waits on %s alone",
			child, root, preceding, child)
	})
	p.step("step3-a-later-plan-starts-its-independent-task-while-the-child-is-open", func() {
		p.front.selectPlan(root, treePlan(root, "owner", 2, treeWork("preceding", "implementer"), treeDelegated("delegated", child),
			treeWork("waiting", "tester", "delegated"), treeWork("independent", "reviewer")))
		p.waitSpawn(root, claim.RoleReviewer)
		p.takenOnlyWhenReady(root, "waiting")
		if p.front.attempt(root, "preceding") != preceding || len(p.front.takesOf(root, "waiting")) != 0 {
			t.Fatal("the later selection restarted the preceding worker or released its waiting consumer")
		}
		p.noBlanketWait(root)
	})
	var refused treeClose
	p.step("step4-the-architects-close-over-the-open-child-is-refused-and-changes-nothing", func() {
		p.front.pass(root, "preceding")
		p.front.pass(root, "independent")
		p.closeRoot(architect, "the remaining work is moot")
		refused = p.waitClose(root, "CLOSE_CHILD_OPEN")
		if settledClose(refused) || !slices.Equal(refused.Children, []string{child}) || p.board.statusOf(root) == record.DoneStatus {
			t.Fatalf("Dispatch's refusal %+v and %s stands %s, want the architect's close refused naming %s and the parent open",
				refused, root, p.board.statusOf(root), child)
		}
		testwait.Eventually(t, "the daemon to take Dispatch's refusal", func() bool {
			return len(p.lines(closeRefusedLine, map[string]any{"issue": root})) != 0
		})
		for _, asked := range p.front.closesOf(root) {
			if settledClose(asked) {
				t.Fatalf("the daemon asked to close %s on its own while %s is open: %+v", root, child, asked)
			}
		}
		p.takenOnlyWhenReady(root, "waiting")
		p.noBlanketWait(root)
	})
	p.step("step5-the-childs-verified-close-starts-the-consumer-once-and-then-the-parents-own-close", func() {
		p.front.pass(child, "original")
		if closed := p.waitClose(child, ""); !settledClose(closed) {
			t.Fatalf("the close of %s = %+v, want the daemon's own close of its finished work", child, closed)
		}
		p.waitSpawn(root, claim.RoleTester)
		p.takenOnlyWhenReady(root, "waiting")
		p.front.pass(root, "waiting")
		closed := p.waitClose(root, "")
		if !settledClose(closed) || closed.Expected <= refused.Expected || len(closed.Children) != 0 {
			t.Fatalf("the close of %s = %+v, want the daemon's own close at a later revision than the refused %+v, with no open child",
				root, closed, refused)
		}
		testwait.Eventually(t, root+" done in Dispatch", func() bool { return p.board.statusOf(root) == record.DoneStatus })
	})
	p.step("step6-each-start-and-effect-happened-once", func() {
		p.finalLedger(map[string]int{root + "/preceding": 1, root + "/independent": 1, root + "/waiting": 1, child + "/original": 1},
			map[string][]string{root: {"other CLOSE_CHILD_OPEN", "own closed"}, child: {"own closed"}})
		var broken string
		if testwait.Holds(2*time.Second, 100*time.Millisecond, func() bool {
			switch {
			case len(p.spawns(root, claim.RoleImplementer)) != 1, len(p.spawns(root, claim.RoleReviewer)) != 1, len(p.spawns(root, claim.RoleTester)) != 1:
				broken = fmt.Sprintf("%s's implementer, reviewer and tester started %d, %d and %d times, want once each", root,
					len(p.spawns(root, claim.RoleImplementer)), len(p.spawns(root, claim.RoleReviewer)), len(p.spawns(root, claim.RoleTester)))
			case len(p.spawns(child, claim.RoleImplementer)) != 1 || p.starts(child, claim.RoleArchitect) != 1:
				broken = fmt.Sprintf("%s's original task started %d times and its architect start was queued %d times, want once each", child,
					len(p.spawns(child, claim.RoleImplementer)), p.starts(child, claim.RoleArchitect))
			}
			return broken != ""
		}) {
			t.Fatal(broken)
		}
		p.noDuplicateEffects(0, root, child)
		launches := p.spawns(root, claim.RoleArchitect)
		if len(launches) != 1 {
			t.Fatalf("the parent architect started %d times, want once", len(launches))
		}
		var catchUps int
		for _, received := range p.notices.acceptedOn(notify.RoleTopicPrefix + string(token)) {
			var notice record.Notice
			if err := json.Unmarshal([]byte(received.Payload), &notice); err != nil {
				t.Fatalf("decode the parent's accepted notice: %v", err)
			}
			if notice.CatchUp != nil && notice.CatchUp.Launch == launches[0].Spec.Generation && notice.CatchUp.Generation == 1 {
				catchUps++
			}
		}
		if catchUps != 1 {
			t.Fatalf("the registered parent architect accepted %d startup catch-ups at launch %d, want one", catchUps, launches[0].Spec.Generation)
		}
		starts := len(p.spawns(root, claim.RoleImplementer)) + len(p.spawns(root, claim.RoleReviewer)) +
			len(p.spawns(root, claim.RoleTester)) + len(p.spawns(child, claim.RoleImplementer))
		p.note("startup proof: starts=%d catch-ups=%d parent-architect-starts=%d close-requests=%d", starts, catchUps, len(launches),
			len(p.front.closesOf(root))+len(p.front.closesOf(child)))
		p.note("read back over 2s: one start of each task of %s and %s, one architect start of %s, and no notice published twice",
			root, child, child)
	})
}

// TestParentWaitsWithoutAChildInputLive runs the stand-in of TestParentWaitsLive for two parents whose
// plans bind no task to their open child: a default plan of one task, and an owner plan of two
// dependent tasks. Each parent's work starts beside the open child and keeps its slot. Dispatch refuses
// each parent's own close while its child is open, and the child's close starts a new close decision
// at the next revision with no timer. At the end the stand-in's ledger holds one take of each task,
// one refused and one accepted own close of each parent, and no other take or close request.
//
//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names, whose stream ENVOY_NOTIFICATIONS it creates.
func TestParentWaitsWithoutAChildInputLive(t *testing.T) {
	p := newParentWaitsTree(t)
	defaultParent, defaultChild, ownerParent, ownerChild := p.key(1), p.key(2), p.key(3), p.key(4)
	children := map[string]string{defaultParent: defaultChild, ownerParent: ownerChild}
	p.seedTaskRoot(defaultParent, treePlan(defaultParent, "default", 1, treeWork("independent", "implementer")))
	p.seedTaskRoot(ownerParent, treePlan(ownerParent, "owner", 1, treeWork("independent", "implementer"), treeWork("checker", "tester", "independent")))
	for parent, child := range children {
		p.seedChild(child, parent, false, dispatch.WorkflowPlan{})
		p.board.place(child, "in_progress", parent, false)
	}
	p.boot()
	p.step("step1-a-plan-without-a-child-input-starts-its-work-beside-the-open-child", func() {
		p.waitSpawn(defaultParent, claim.RoleImplementer)
		p.waitSpawn(ownerParent, claim.RoleImplementer)
		p.noBlanketWait(defaultParent)
		p.noBlanketWait(ownerParent)
	})
	refused := map[string]treeClose{}
	p.step("step2-the-finished-parent-asks-its-close-and-dispatch-refuses-it-over-the-open-child", func() {
		p.front.pass(defaultParent, "independent")
		p.front.pass(ownerParent, "independent")
		p.waitSpawn(ownerParent, claim.RoleTester)
		p.front.pass(ownerParent, "checker")
		for parent, child := range children {
			asked := p.waitClose(parent, "CLOSE_CHILD_OPEN")
			if !settledClose(asked) || !slices.Equal(asked.Children, []string{child}) || p.board.statusOf(parent) == record.DoneStatus {
				t.Fatalf("the refused close of %s = %+v, status %s; want the daemon's own close refused over %s and the parent open",
					parent, asked, p.board.statusOf(parent), child)
			}
			refused[parent] = asked
			p.noBlanketWait(parent)
		}
	})
	p.step("step3-the-last-childs-close-starts-a-new-close-decision-without-a-timer", func() {
		for _, child := range children {
			p.front.move(child, record.DoneStatus, busPerson, false)
		}
		for parent := range children {
			closed := p.waitClose(parent, "")
			if !settledClose(closed) || closed.RequestID == refused[parent].RequestID || closed.Expected <= refused[parent].Expected {
				t.Fatalf("the close of %s after its child closed = %+v, want the daemon's own new request at a later revision than the refused %+v",
					parent, closed, refused[parent])
			}
			testwait.Eventually(t, parent+" done in Dispatch", func() bool { return p.board.statusOf(parent) == record.DoneStatus })
		}
	})
	p.step("step4-each-take-and-close-happened-once", func() {
		p.finalLedger(map[string]int{defaultParent + "/independent": 1, ownerParent + "/independent": 1, ownerParent + "/checker": 1},
			map[string][]string{defaultParent: {"own CLOSE_CHILD_OPEN", "own closed"}, ownerParent: {"own CLOSE_CHILD_OPEN", "own closed"}})
		p.noDuplicateEffects(0, defaultParent, ownerParent)
	})
}
