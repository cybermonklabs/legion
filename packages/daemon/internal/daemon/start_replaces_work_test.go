//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

type startReplacesWork struct {
	revision int64
	plan     *dispatch.WorkflowPlan
	ready    map[string]int64
	attempts []dispatch.WorkflowAttempt
}

func (r *startReplacesRig) giveWork(issue string) {
	r.t.Helper()
	js, err := jetstream.New(testnats.Connect(r.t, r.cfg.NatsURLs[0]))
	if err != nil {
		r.t.Fatalf("open JetStream for Dispatch's events: %v", err)
	}
	r.board.mu.Lock()
	defer r.board.mu.Unlock()
	if r.board.works == nil {
		r.board.works = map[string]*startReplacesWork{}
	}
	r.board.works[issue] = &startReplacesWork{revision: 1, ready: map[string]int64{}}
	r.board.publish = func(subject, id, payload string) {
		if err := putEnvelopeOn(js, subject, "dispatch", id, payload); err != nil {
			r.t.Errorf("publish Dispatch's event %s: %v", id, err)
		}
	}
	r.board.board.feed(issue, 1)
}

func (b *startReplacesBoard) taken(issue, task string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	work := b.works[issue]
	return work != nil && work.attemptOf(task) != nil
}

func (w *startReplacesWork) attemptOf(task string) *dispatch.WorkflowAttempt {
	at := slices.IndexFunc(w.attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.TaskKey == task })
	if at < 0 {
		return nil
	}
	return &w.attempts[at]
}

func (b *startReplacesBoard) finish(issue, task string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	work := b.works[issue]
	if work == nil {
		return fmt.Errorf("the stand-in Dispatch holds no work of %s", issue)
	}
	attempt := work.attemptOf(task)
	if attempt == nil {
		return fmt.Errorf("task %s of %s was never taken", task, issue)
	}
	at := slices.IndexFunc(attempt.Launches, func(launch dispatch.WorkflowLaunch) bool { return !launch.Retired && launch.Session != "" })
	if at < 0 {
		return fmt.Errorf("task %s of %s has no launch with a session: %+v", task, issue, attempt.Launches)
	}
	now := time.Now().UTC()
	attempt.Report = &report.Receipt{ID: startReplacesID("report of " + task + " of " + issue), Issue: issue, Run: attempt.ID, Launch: attempt.Launches[at].Number,
		Session: attempt.Launches[at].Session, Status: report.Applied, ReceivedAt: &now}
	attempt.Decision, attempt.PassStands, attempt.Delivered = "pass", true, true
	work.revision++
	b.board.feed(issue, work.revision)
	stored, event := b.board.storeNext(map[string]any{"issue_key": issue, "project": b.board.project, "seq": work.revision, "type": "task.readiness_changed",
		"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(issue)}, "notify": false,
		"created_at": now.Format(time.RFC3339Nano), "payload": report.TaskChanged{Task: task}})
	b.publish("notifications.dispatch.issue."+issue+".task.readiness_changed", event, string(stored))
	return nil
}

func (w *startReplacesWork) readyRevision(task string) (int64, bool) {
	revision, ready := w.ready[task]
	return revision, ready
}

func (w *startReplacesWork) snapshot(issue, project string) dispatch.WorkflowSnapshot {
	repository := startReplacesRepository.String()
	shown := dispatch.WorkflowSnapshot{Issue: issue, Project: project, Revision: w.revision, Repository: &repository, Open: true, Labeled: true,
		Status: "in_progress", Approval: dispatch.WorkflowApprovalBasis{Required: true, Approved: true, Revision: 1},
		Admission: dispatch.WorkflowAdmission{Eligible: true}, Plan: w.plan, Attempts: slices.Clone(w.attempts),
		PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Role: string(claim.RolePlanner), ReadinessRevision: 1}}
	if w.plan == nil {
		return shown
	}
	for _, task := range w.plan.Tasks {
		slot := dispatch.WorkflowTaskSlot{ID: task.ID, Key: task.ID, Role: task.Role}
		revision, ready := w.readyRevision(task.ID)
		slot.ReadinessRevision = revision
		if attempt := w.attemptOf(task.ID); attempt != nil {
			slot.Attempt, slot.TeamRun, slot.LaunchReady = attempt.ID, attempt.TeamRun, true
		} else {
			slot.Ready = ready
		}
		shown.Tasks = append(shown.Tasks, slot)
	}
	return shown
}

func (b *startReplacesBoard) serveWork(w http.ResponseWriter, req *http.Request) bool {
	rest, ok := strings.CutPrefix(req.URL.Path, "/api/v2/issues/")
	issue, below, _ := strings.Cut(rest, "/")
	b.mu.Lock()
	defer b.mu.Unlock()
	work := b.works[issue]
	if !ok || work == nil {
		return false
	}
	at := strings.Split(below, "/")
	switch {
	case req.Method == http.MethodGet && below == "workflow":
		startReplacesAnswerJSON(w, http.StatusOK, work.snapshot(issue, b.board.project))
	case req.Method == http.MethodPut && len(at) == 2 && at[0] == "plans":
		b.selectPlan(w, req, issue, at[1], work)
	case req.Method == http.MethodPost && len(at) == 3 && at[0] == "tasks" && at[2] == "take":
		b.takeTask(w, req, issue, at[1], work)
	case len(at) >= 4 && at[0] == "runs" && at[2] == "launches":
		return work.serveLaunch(w, req, issue, at[1], at[3], len(at) == 5 && at[4] == "execution")
	default:
		return false
	}
	return true
}

func (b *startReplacesBoard) selectPlan(w http.ResponseWriter, req *http.Request, issue, id string, work *startReplacesWork) {
	var write dispatch.TaskPlanWrite
	if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
		answerRefusal(w, http.StatusBadRequest, "INVALID_BODY", err.Error())
		return
	}
	work.revision++
	plan := &dispatch.WorkflowPlan{ID: id, Generation: int64(write.Generation), Source: write.Source, Group: write.Group, Tasks: write.Tasks}
	payload := map[string]any{"id": id, "issue": issue, "generation": write.Generation, "source": write.Source, "changed": []string{"tasks"}}
	if document := write.PlanDocument; document != nil {
		plan.ArtifactID, plan.Version = &document.ArtifactID, &document.Version
		payload["version"] = document.Version
		written := b.documents[document.ArtifactID].Versions[document.Version-1]
		for i := range plan.Tasks {
			task := &plan.Tasks[i]
			if from := slices.IndexFunc(written, func(one startReplacesTask) bool { return one.ID == task.ID }); from >= 0 {
				task.Text = written[from].Text
			}
			if _, ready := work.ready[task.ID]; !ready && len(task.Needs) == 0 {
				work.ready[task.ID] = work.revision
			}
		}
	}
	work.plan = plan
	b.board.feed(issue, work.revision)
	stored, event := b.board.storeNext(map[string]any{"issue_key": issue, "project": b.board.project, "seq": work.revision, "type": "plan.recorded",
		"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(issue)}, "notify": false,
		"created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": payload})
	startReplacesAnswerJSON(w, http.StatusOK, plan)
	b.publish("notifications.dispatch.issue."+issue+".plan.recorded", event, string(stored))
}

func (b *startReplacesBoard) takeTask(w http.ResponseWriter, req *http.Request, issue, task string, work *startReplacesWork) {
	var take dispatch.TaskTake
	if err := json.NewDecoder(req.Body).Decode(&take); err != nil {
		answerRefusal(w, http.StatusBadRequest, "INVALID_BODY", err.Error())
		return
	}
	attempt := work.attemptOf(task)
	if attempt == nil {
		revision, ready := work.readyRevision(task)
		if !ready || take.ReadinessRevision != revision {
			answerRefusal(w, http.StatusConflict, "TASK_NOT_READY", "task "+task+" of "+issue+" is not ready at that revision")
			return
		}
		at := slices.IndexFunc(work.plan.Tasks, func(one dispatch.WorkflowTask) bool { return one.ID == task })
		work.attempts = append(work.attempts, dispatch.WorkflowAttempt{ID: startReplacesID("attempt of " + task + " of " + issue), Task: task, TaskKey: task,
			TeamRun: take.TeamRun, TeamProject: b.board.project, PlanID: work.plan.ID, PlanVersion: *work.plan.Version, Definition: work.plan.Tasks[at], Current: true})
		attempt = work.attemptOf(task)
	}
	if attempt.TeamRun != take.TeamRun {
		answerRefusal(w, http.StatusConflict, "TASK_TAKEN", "another team holds task "+task+" of "+issue)
		return
	}
	startReplacesAnswerJSON(w, http.StatusOK, dispatch.TaskGrant{Task: task, Attempt: attempt.ID, TeamRun: attempt.TeamRun})
}

func (w *startReplacesWork) serveLaunch(rw http.ResponseWriter, req *http.Request, issue, run, launch string, execution bool) bool {
	number, err := strconv.ParseUint(launch, 10, 64)
	at := slices.IndexFunc(w.attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.ID == run })
	if err != nil || at < 0 {
		return false
	}
	attempt := &w.attempts[at]
	held := slices.IndexFunc(attempt.Launches, func(one dispatch.WorkflowLaunch) bool { return one.Number == number })
	switch {
	case execution && req.Method == http.MethodPut:
		rw.WriteHeader(http.StatusNoContent)
	case req.Method == http.MethodGet:
		startReplacesAnswerJSON(rw, http.StatusOK, map[string]any{"eligible": held >= 0 && !attempt.Launches[held].Retired})
	case req.Method == http.MethodDelete && held >= 0:
		now := time.Now().UTC()
		attempt.Launches[held].Retired, attempt.Launches[held].EndedAt = true, &now
		startReplacesAnswerJSON(rw, http.StatusOK, report.Retirement{Retired: true})
	case req.Method == http.MethodPut:
		var binding report.Binding
		if err := json.NewDecoder(req.Body).Decode(&binding); err != nil {
			answerRefusal(rw, http.StatusBadRequest, "INVALID_BODY", err.Error())
			return true
		}
		placement := &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: startReplacesRepository.String()}
		if held < 0 {
			attempt.Launches = append(attempt.Launches, dispatch.WorkflowLaunch{Number: number, Placement: placement, ReportWriteRoute: report.DurableWriteRoute})
			held = len(attempt.Launches) - 1
		}
		bound := &attempt.Launches[held]
		if bound.Retired || binding.Session != "" && bound.Session != "" && binding.Session != bound.Session {
			answerRefusal(rw, http.StatusConflict, "RUN_REPORT_CONFLICT", "launch "+launch+" is retired or bound to another session")
			return true
		}
		bound.Agent, bound.BindingID = binding.AgentKey, binding.BindingID
		if binding.Session != "" {
			bound.Session = binding.Session
		}
		startReplacesAnswerJSON(rw, http.StatusOK, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: placement})
	default:
		return false
	}
	return true
}

func startReplacesAnswerJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
