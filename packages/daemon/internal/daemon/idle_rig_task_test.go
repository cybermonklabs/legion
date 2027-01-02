package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type idleRigTaskWork struct {
	rig         *idleWakeRig
	t           *testing.T
	fail        func(format string, args ...any)
	publish     func(subject string, data []byte)
	project     string
	mu          sync.Mutex
	held        map[string][]idleRigTaskGiven
	runs        map[string]string
	folds       map[string]int
	launches    map[string][]dispatch.WorkflowLaunch
	attempts    map[string]string
	teams       map[string]string
	slots       map[string]idleRigTaskSlot
	takes       map[string]idleRigTaskTake
	executions  map[string]idleRigTaskExecution
	reports     map[string]report.Receipt
	reportsRead map[string]int
	holdLaunch  func(*http.Request, string, string, uint64) bool
}

type idleRigTaskGiven struct {
	key, attempt, team string
	earlier            []string
	revision           int64
	definition         dispatch.WorkflowTask
	dependencies       []dispatch.WorkflowDependencyInput
	pull               *dispatch.WorkflowPull
}

type idleRigTaskTake struct {
	attempt, team string
	revision      int64
	dependencies  []dispatch.WorkflowDependencyInput
}

type idleRigTaskRelease struct {
	TeamRun   string                   `json:"team_run"`
	Attempt   string                   `json:"attempt"`
	ReleaseID string                   `json:"release_id"`
	Ended     []dispatch.TaskLaunchEnd `json:"ended"`
}

func newIdleRigTaskWork(r *idleWakeRig) *idleRigTaskWork {
	r.t.Helper()
	work := &idleRigTaskWork{rig: r, t: r.t, fail: r.t.Errorf, project: r.cfg.Project, held: map[string][]idleRigTaskGiven{}, runs: map[string]string{}, folds: map[string]int{},
		launches: map[string][]dispatch.WorkflowLaunch{}, attempts: map[string]string{}, teams: map[string]string{}, slots: map[string]idleRigTaskSlot{},
		takes: map[string]idleRigTaskTake{}, executions: map[string]idleRigTaskExecution{}}
	work.publish = func(subject string, data []byte) {
		if _, err := r.js.Publish(context.Background(), subject, data); err != nil {
			work.fail("publish %s: %v", subject, err)
		}
	}
	front := httptest.NewServer(http.HandlerFunc(work.serve))
	r.t.Cleanup(front.Close)
	r.cfg.DispatchURL = front.URL
	return work
}

func (w *idleRigTaskWork) launchOf(path string) (string, string, uint64, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for run, issue := range w.runs {
		tail, ours := strings.CutPrefix(path, run)
		if !ours {
			continue
		}
		number, err := strconv.ParseUint(tail, 10, 64)
		if err != nil || number == 0 {
			continue
		}
		attempt := strings.TrimSuffix(strings.TrimPrefix(run, "/api/v2/issues/"+issue+"/runs/"), "/launches/")
		return issue, attempt, number, true
	}
	return "", "", 0, false
}

func (w *idleRigTaskWork) launchesOf(issue, attempt string) []dispatch.WorkflowLaunch {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.launches[issue+"/"+attempt])
}

func (w *idleRigTaskWork) givenTo(issue string) []idleRigTaskGiven {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.held[issue])
}

func (w *idleRigTaskWork) currentAttempt(issue string, role claim.Role) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, given := range w.held[issue] {
		if given.key == string(role) {
			return given.attempt
		}
	}
	return ""
}

func (w *idleRigTaskWork) earlierAttempts(issue string, role claim.Role) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, given := range w.held[issue] {
		if given.key == string(role) {
			return slices.Clone(given.earlier)
		}
	}
	return nil
}

func (w *idleRigTaskWork) foldsOf(issue, attempt string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.folds[issue+"/"+attempt]
}

// reportTask has Dispatch hold an accepted report of the role's current attempt, for the launch the
// daemon bound last, and announces the change of the issue's task. It returns the attempt, or why it
// reported nothing: the rig holds no current attempt of the task, or the daemon bound no launch of it.
func (w *idleRigTaskWork) reportTask(issue string, role claim.Role) (attempt, none string) {
	w.mu.Lock()
	at := slices.IndexFunc(w.held[issue], func(given idleRigTaskGiven) bool { return given.key == string(role) })
	if at < 0 || w.held[issue][at].attempt == "" {
		w.mu.Unlock()
		return "", fmt.Sprintf("the rig holds no current attempt of the %s task of %s", role, issue)
	}
	attempt = w.held[issue][at].attempt
	rows := w.launches[issue+"/"+attempt]
	if len(rows) == 0 {
		w.mu.Unlock()
		return "", fmt.Sprintf("the daemon bound no launch of attempt %s of the %s task of %s", attempt, role, issue)
	}
	last := rows[len(rows)-1]
	if w.reports == nil {
		w.reports, w.reportsRead = map[string]report.Receipt{}, map[string]int{}
	}
	w.reports[issue+"/"+attempt] = report.Receipt{ID: "report-" + attempt, Issue: issue, Run: attempt, Launch: last.Number,
		Session: last.Session, Status: report.Accepted}
	publish := w.taskChangedLocked(issue, string(role), map[string]string{"kind": "system", "id": "task-workflow"})
	w.mu.Unlock()
	publish()
	return attempt, ""
}

// reportReadsOf is how many workflow snapshots that hold the report of the attempt Dispatch served.
func (w *idleRigTaskWork) reportReadsOf(issue, attempt string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.reportsRead[issue+"/"+attempt]
}

func (w *idleRigTaskWork) serve(rw http.ResponseWriter, req *http.Request) {
	path, execution := strings.CutSuffix(req.URL.Path, "/execution")
	issue, attempt, number, ours := w.launchOf(path)
	key := issueOfDispatchPath(req.URL.Path)
	switch {
	case ours && execution && req.Method == http.MethodPut:
		w.recordExecution(issue, attempt, number, rw, req)
	case ours && !execution && req.Method == http.MethodGet:
		w.answerEligibility(issue, attempt, number, rw, req)
	case ours && !execution && req.Method == http.MethodPut:
		w.confirmLaunch(issue, attempt, number, rw, req)
	case ours && !execution && req.Method == http.MethodDelete:
		w.retireLaunch(issue, attempt, number, rw, req)
	case req.Method == http.MethodGet && key != "" && req.URL.Path == "/api/v2/issues/"+key+"/workflow" && len(w.givenTo(key)) != 0:
		w.serveWorkflow(key, rw, req)
	case req.Method == http.MethodPost && key != "" && w.takeOf(key, req.URL.Path) != "":
		w.takeTask(key, w.takeOf(key, req.URL.Path), rw, req)
	case req.Method == http.MethodPost && key != "" && w.releaseOf(key, req.URL.Path) != "":
		task, operation, _ := strings.Cut(w.releaseOf(key, req.URL.Path), " ")
		w.answerRelease(key, task, operation, rw, req)
	case req.Method == http.MethodGet && key != "" && req.URL.Path == "/api/v2/issues/"+key+"/events" &&
		req.URL.Query().Has("after") && !req.URL.Query().Has("ids") && len(w.givenTo(key)) != 0 && !w.rig.board.feeds(key):
		w.serveEventLog(key, rw, req)
	default:
		w.rig.board.ServeHTTP(rw, req)
	}
}

func (w *idleRigTaskWork) serveEventLog(key string, rw http.ResponseWriter, req *http.Request) {
	t := w.t
	t.Helper()
	after, err := strconv.ParseInt(cmp.Or(req.URL.Query().Get("after"), "0"), 10, 64)
	limit, limitErr := strconv.Atoi(cmp.Or(req.URL.Query().Get("limit"), strconv.Itoa(liveEventPage)))
	if err != nil || after < 0 || after > liveLastEventPosition || limitErr != nil || limit < 1 || limit > liveEventPage {
		http.Error(rw, "bad request", http.StatusBadRequest)
		return
	}
	board := w.rig.board
	board.mu.Lock()
	through := board.lastSeq(key)
	held := map[int64]json.RawMessage{}
	for _, raw := range board.events[key] {
		held[liveEventSeq(t, key, raw)] = raw
	}
	body, at := board.issueBody(key), time.Now().UTC().Format(time.RFC3339Nano)
	page := []json.RawMessage{}
	for seq := after + 1; seq <= through && len(page) < limit; seq++ {
		if raw, stored := held[seq]; stored {
			page = append(page, raw)
			continue
		}
		raw, err := board.fillLocked(key, seq, func(id int64) (json.RawMessage, error) {
			filler := issueUpdatedEvent(board.project, key, int(seq), priorityBody(maps.Clone(body), int(seq), at), at)
			filler["id"] = id
			return json.Marshal(filler)
		})
		if err != nil {
			board.mu.Unlock()
			t.Errorf("encode the filler event of %s at %d: %v", key, seq, err)
			http.Error(rw, "unavailable", http.StatusServiceUnavailable)
			return
		}
		page = append(page, raw)
	}
	board.mu.Unlock()
	w.answer(rw, req, dispatchtest.Page(req.URL.Query(), page))
}

const liveLastEventPosition = 1<<31 - 1

func (w *idleRigTaskWork) releaseOf(key, path string) string {
	tail, ok := strings.CutPrefix(path, "/api/v2/issues/"+key+"/tasks/")
	if !ok {
		return ""
	}
	task, operation, split := strings.Cut(tail, "/release/")
	if !split || operation != "close" && operation != "open" || len(w.givenTo(key)) == 0 {
		return ""
	}
	return task + " " + operation
}

func (w *idleRigTaskWork) answerRelease(key, task, operation string, rw http.ResponseWriter, req *http.Request) {
	var asked idleRigTaskRelease
	if err := json.NewDecoder(req.Body).Decode(&asked); err != nil {
		w.t.Errorf("decode the %s of the release of the %s task of %s: %v", operation, task, key, err)
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	released, status, refused, published := w.release(key, task, operation, asked)
	if refused != "" {
		w.refuse(rw, req, status, refused)
		return
	}
	published()
	w.answer(rw, req, released)
}

func (w *idleRigTaskWork) release(key, task, operation string, asked idleRigTaskRelease) (dispatch.TaskRelease, int, string, func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	given := idleRigTaskGiven{key: task}
	at := slices.IndexFunc(w.held[key], func(held idleRigTaskGiven) bool { return held.key == task })
	if at >= 0 {
		given = w.held[key][at]
	}
	slot, published := w.slots[key+"/"+task], func() {}
	status, refused := taskFakeReleaseRefusal(operation, given, slot, asked.TeamRun, asked.Attempt, asked.ReleaseID)
	if at < 0 && status != http.StatusBadRequest {
		// Dispatch checks a release's input before it looks up the task (workflow_tasks.go, closeTask and openTask).
		status, refused = http.StatusNotFound, "no task or attempt with that identity"
	}
	if refused != "" {
		return dispatch.TaskRelease{}, status, refused, published
	}
	if operation == "close" {
		answer := dispatch.TaskRelease{Task: task, ReleaseID: slot.releaseID, Launches: w.unretiredOf(key, task, false), ScopeEndCensus: true}
		if !slot.closed && (asked.ReleaseID == "" || asked.ReleaseID != slot.releaseID) {
			at := time.Now().UTC()
			slot = idleRigTaskSlot{closed: true, releaseID: cmp.Or(asked.ReleaseID, uuid.NewString()), closedAt: &at}
			w.slots[key+"/"+task] = slot
			published = w.custodyChanged(key, task)
			answer.ReleaseID = slot.releaseID
		}
		if slot.closed {
			answer.ClosedAt = slot.closedAt
		}
		return answer, http.StatusOK, "", published
	}
	if refused := taskFakeOpenRefusal(slot, asked.ReleaseID, asked.Ended, w.unretiredOf(key, task, true)); refused != "" {
		return dispatch.TaskRelease{}, http.StatusConflict, refused, published
	}
	if slot.closed {
		for attempt, of := range w.attempts {
			issue, run, _ := strings.Cut(attempt, "/")
			if issue != key || of != task {
				continue
			}
			rows := w.launches[key+"/"+run]
			for i := range rows {
				rows[i].Retired = true
			}
		}
		for i, given := range w.held[key] {
			if given.key != task || given.attempt == "" {
				continue
			}
			given.earlier = append(slices.Clone(given.earlier), given.attempt)
			given.attempt = ""
			w.held[key][i] = given
		}
		slot.closed, slot.closedAt = false, nil
		w.slots[key+"/"+task] = slot
		published = w.custodyChanged(key, task)
	}
	return dispatch.TaskRelease{Task: task, ReleaseID: slot.releaseID, Launches: []dispatch.TaskLaunchEnd{}}, http.StatusOK, "", published
}

func (w *idleRigTaskWork) custodyChanged(key, task string) func() {
	for i := range w.held[key] {
		if w.held[key][i].key == task {
			w.held[key][i].revision++
		}
	}
	return w.taskChangedLocked(key, task, map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)})
}

func (w *idleRigTaskWork) taskChangedLocked(issue, task string, actor map[string]string) func() {
	_, stored, eventID := w.rig.board.storeNextOf(issue, func(seq int64) map[string]any {
		if snapshot, shown := w.rig.board.workflows[issue]; shown && !snapshot.Open {
			snapshot.Revision = seq
			snapshot.Attempts = slices.Clone(snapshot.Attempts)
			for i, attempt := range snapshot.Attempts {
				if attempt.TaskKey == task {
					snapshot.Attempts[i].Launches = slices.Clone(w.launches[issue+"/"+attempt.ID])
					if receipt, reported := w.reports[issue+"/"+attempt.ID]; reported {
						snapshot.Attempts[i].Report = &receipt
					}
				}
			}
			w.rig.board.workflows[issue] = snapshot
		}
		changed := idleRigTaskChanged(w.project, issue, seq, task)
		changed["actor"] = actor
		return changed
	})
	return func() { w.publishChanged(issue, eventID, stored) }
}

func (w *idleRigTaskWork) publishChanged(issue, eventID string, stored json.RawMessage) {
	if w.publish == nil {
		return
	}
	subject := "notifications.dispatch.issue." + issue + "." + report.TaskChangedEvent
	envelope, err := idleRigNotification(subject, "dispatch", eventID, string(stored))
	if err != nil {
		w.fail("encode the %s envelope: %v", subject, err)
		return
	}
	w.publish(subject, envelope)
}

func (w *idleRigTaskWork) takeOf(key, path string) string {
	tail, ok := strings.CutPrefix(path, "/api/v2/issues/"+key+"/tasks/")
	if !ok {
		return ""
	}
	task, take := strings.CutSuffix(tail, "/take")
	if !take || !slices.ContainsFunc(w.givenTo(key), func(given idleRigTaskGiven) bool { return given.key == task }) {
		return ""
	}
	return task
}

func (w *idleRigTaskWork) takeTask(key, task string, rw http.ResponseWriter, req *http.Request) {
	var take dispatch.TaskTake
	if err := json.NewDecoder(req.Body).Decode(&take); err != nil || take.RequestID == "" || take.TeamRun == "" {
		w.t.Errorf("decode the take of the %s task of %s: %v", task, key, err)
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	grant, refused, published := w.take(key, task, take)
	if refused != "" {
		w.refuse(rw, req, http.StatusConflict, refused)
		return
	}
	published()
	w.answer(rw, req, grant)
}

func (w *idleRigTaskWork) take(key, task string, take dispatch.TaskTake) (dispatch.TaskGrant, string, func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	at := slices.IndexFunc(w.held[key], func(given idleRigTaskGiven) bool { return given.key == task })
	given, slot := w.held[key][at], w.slots[key+"/"+task]
	if took, taken := w.takes[key+"/"+take.RequestID]; taken {
		if slot.closed || took.attempt != given.attempt || took.revision != take.ReadinessRevision || took.team != take.TeamRun ||
			!slices.Equal(took.dependencies, take.DependencyInputs) {
			return dispatch.TaskGrant{}, fmt.Sprintf("the take %s of the %s task is no repeat of the take that granted the attempt %s while the task holds it", take.RequestID, task, took.attempt), nil
		}
		return dispatch.TaskGrant{Task: task, Attempt: took.attempt, TeamRun: took.team}, "", func() {}
	}
	if refused := taskFakeTakeRefusal(slot, given.attempt, given.revision, take.ReadinessRevision, given.dependencies, take.DependencyInputs); refused != "" {
		return dispatch.TaskGrant{}, refused, nil
	}
	attempt := uuid.NewString()
	given.attempt, given.team = attempt, take.TeamRun
	w.held[key][at] = given
	published := w.custodyChanged(key, task)
	w.runs["/api/v2/issues/"+key+"/runs/"+attempt+"/launches/"] = key
	w.attempts[key+"/"+attempt] = task
	w.teams[key+"/"+attempt] = take.TeamRun
	w.takes[key+"/"+take.RequestID] = idleRigTaskTake{attempt: attempt, team: take.TeamRun, revision: take.ReadinessRevision,
		dependencies: slices.Clone(take.DependencyInputs)}
	return dispatch.TaskGrant{Task: task, Attempt: attempt, TeamRun: take.TeamRun}, "", published
}

func (w *idleRigTaskWork) unretiredOf(key, task string, bound bool) []dispatch.TaskLaunchEnd {
	ends := []dispatch.TaskLaunchEnd{}
	for attempt, of := range w.attempts {
		issue, run, _ := strings.Cut(attempt, "/")
		if issue == key && of == task {
			ends = append(ends, taskFakeUnretired(run, w.launches[attempt], bound)...)
		}
	}
	slices.SortFunc(ends, func(a, b dispatch.TaskLaunchEnd) int {
		return cmp.Or(strings.Compare(a.Attempt, b.Attempt), cmp.Compare(a.Number, b.Number))
	})
	return ends
}

func (w *idleRigTaskWork) refuse(rw http.ResponseWriter, req *http.Request, status int, refused string) {
	code := map[int]string{http.StatusBadRequest: "RUN_REPORT_INPUT", http.StatusForbidden: "RUN_REPORT_FORBIDDEN", http.StatusNotFound: "RUN_REPORT_NOT_FOUND"}[status]
	if code == "" {
		code = "RUN_REPORT_CONFLICT"
	}
	w.write(rw, req, status, map[string]string{"code": code, "error": refused})
}

func (w *idleRigTaskWork) answer(rw http.ResponseWriter, req *http.Request, body any) bool {
	return w.write(rw, req, http.StatusOK, body)
}

func (w *idleRigTaskWork) write(rw http.ResponseWriter, req *http.Request, status int, body any) bool {
	encoded, err := json.Marshal(body)
	if err != nil {
		w.fail("encode the Dispatch answer to %s %s: %v", req.Method, req.URL.Path, err)
		http.Error(rw, "unavailable", http.StatusServiceUnavailable)
		return false
	}
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(status)
	if _, err := rw.Write(encoded); err != nil {
		if req.Context().Err() == nil && !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET) {
			w.fail("write the Dispatch answer to %s %s: %v", req.Method, req.URL.Path, err)
		}
		return false
	}
	return req.Context().Err() == nil
}

func (w *idleRigTaskWork) confirmLaunch(issue, attempt string, number uint64, rw http.ResponseWriter, req *http.Request) {
	var binding report.Binding
	if err := json.NewDecoder(req.Body).Decode(&binding); err != nil {
		w.t.Errorf("decode the launch binding of %s: %v", issue, err)
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	durable := req.URL.Query().Get("report_write_route") == report.DurableWriteRoute
	placement, refused := w.recordLaunch(issue, attempt, number, binding, durable)
	if refused != "" {
		w.refuse(rw, req, http.StatusConflict, refused)
		return
	}
	if w.holdLaunch != nil && w.holdLaunch(req, issue, attempt, number) {
		return
	}
	confirmation := report.Confirmation{Placement: &placement}
	if durable {
		confirmation.ReportWriteRoute = report.DurableWriteRoute
	}
	w.answer(rw, req, confirmation)
}

func (w *idleRigTaskWork) recordLaunch(issue, attempt string, number uint64, binding report.Binding, durable bool) (report.Placement, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	key := issue + "/" + attempt
	task := w.attempts[key]
	given := slices.IndexFunc(w.held[issue], func(given idleRigTaskGiven) bool { return given.key == task })
	if given < 0 {
		return report.Placement{}, fmt.Sprintf("the attempt %s is no attempt of a task the fake holds", attempt)
	}
	if refused := taskFakeBindStale(w.held[issue][given], attempt, binding); refused != "" {
		return report.Placement{}, refused
	}
	rows := w.launches[key]
	if refused := taskFakeBindRefusal(rows, number); refused != "" {
		return report.Placement{}, refused
	}
	at := slices.IndexFunc(rows, func(row dispatch.WorkflowLaunch) bool { return row.Number == number })
	route := ""
	if durable {
		route = report.DurableWriteRoute
	}
	if at < 0 {
		placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: liveRepo, Revision: binding.Revision}
		rows = append(rows, dispatch.WorkflowLaunch{Number: number, Session: binding.Session, Agent: binding.AgentKey,
			BindingID: binding.BindingID, Placement: &placement, ReportWriteRoute: route})
		slices.SortFunc(rows, func(a, b dispatch.WorkflowLaunch) int { return cmp.Compare(a.Number, b.Number) })
		w.launches[key] = rows
		return placement, ""
	}
	row := rows[at]
	if refused := taskFakeRebindStale(row, binding); refused != "" {
		return report.Placement{}, refused
	}
	if row.BindingID != binding.BindingID || row.ReportWriteRoute != route || row.Session != "" && binding.Session != "" && row.Session != binding.Session ||
		row.Agent != "" && binding.AgentKey != "" && row.Agent != binding.AgentKey {
		return report.Placement{}, fmt.Sprintf("launch %d is bound as %s for the session %q, not as %s for %q", number, row.BindingID, row.Session, binding.BindingID, binding.Session)
	}
	if row.Session == "" && binding.Session != "" {
		row.Session, row.Agent = binding.Session, binding.AgentKey
	}
	rows[at] = row
	return *row.Placement, ""
}

func (w *idleRigTaskWork) retireLaunch(issue, attempt string, number uint64, rw http.ResponseWriter, req *http.Request) {
	if w.holdLaunch != nil && w.holdLaunch(req, issue, attempt, number) {
		return
	}
	result, cancel := req.URL.Query().Get("result"), req.URL.Query().Get("cancel") == "true"
	w.mu.Lock()
	defer w.mu.Unlock()
	rows := w.launches[issue+"/"+attempt]
	at := slices.IndexFunc(rows, func(row dispatch.WorkflowLaunch) bool { return row.Number == number })
	if at < 0 {
		w.refuse(rw, req, http.StatusNotFound, fmt.Sprintf("attempt %s of %s holds no launch %d", attempt, issue, number))
		return
	}
	row := rows[at]
	stale := ""
	switch binding := req.Header.Get("X-Dispatch-Task-Binding"); {
	case result == "":
	case row.Placement == nil:
		stale = fmt.Sprintf("launch %d has no placement, so the retirement with the result %q is stale", number, result)
	case binding != row.BindingID:
		stale = fmt.Sprintf("the retirement of launch %d names the binding %q, not the launch's %q", number, binding, row.BindingID)
	case row.Retired && row.EndResult != result:
		stale = fmt.Sprintf("launch %d is retired with the result %q, so the retirement with the result %q is stale", number, row.EndResult, result)
	}
	if stale != "" {
		w.refuse(rw, req, http.StatusConflict, stale)
		return
	}
	if row.Retired {
		w.answer(rw, req, report.Retirement{Result: row.EndResult})
		return
	}
	if receipt, standing := w.rig.board.standingReport(issue, attempt); standing && !cancel && receipt.Launch == number {
		w.answer(rw, req, report.Retirement{Receipt: &receipt})
		return
	}
	if refused := taskFakeCheckoutMismatchRefusal(row, result); refused != "" {
		w.refuse(rw, req, http.StatusConflict, refused)
		return
	}
	row.Retired, row.EndResult = true, result
	rows[at] = row
	w.answer(rw, req, report.Retirement{Result: result})
}

func (w *idleRigTaskWork) answerEligibility(issue, attempt string, number uint64, rw http.ResponseWriter, req *http.Request) {
	status, refused := w.eligibility(issue, attempt, number, req.URL.Query().Get("task"), req.Header)
	if refused != "" {
		w.refuse(rw, req, status, refused)
		return
	}
	w.answer(rw, req, report.TaskLaunchEligibility{Eligible: true})
}

func (w *idleRigTaskWork) eligibility(issue, attempt string, number uint64, task string, headers http.Header) (int, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	of := w.attempts[issue+"/"+attempt]
	if refused := taskFakeLaunchMissing(of, task); refused != "" {
		return http.StatusNotFound, refused
	}
	given := idleRigTaskGiven{key: of}
	if at := slices.IndexFunc(w.held[issue], func(held idleRigTaskGiven) bool { return held.key == of }); at >= 0 {
		given = w.held[issue][at]
	}
	rows := w.launches[issue+"/"+attempt]
	if refused := taskFakeLaunchStale(given, w.slots[issue+"/"+of], attempt, rows, number); refused != "" {
		return http.StatusConflict, refused
	}
	if refused := taskFakeLaunchSessionRefusal(w.teams[issue+"/"+attempt], rows, headers); refused != "" {
		return http.StatusForbidden, refused
	}
	return http.StatusOK, ""
}

func (w *idleRigTaskWork) recordExecution(issue, attempt string, number uint64, rw http.ResponseWriter, req *http.Request) {
	var observed report.LaunchExecution
	if err := json.NewDecoder(req.Body).Decode(&observed); err != nil {
		w.t.Errorf("decode the execution of launch %d of the attempt %s of %s: %v", number, attempt, issue, err)
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	if refused := taskFakeExecutionInput(observed); refused != "" {
		w.refuse(rw, req, http.StatusBadRequest, refused)
		return
	}
	if observed.EndedAt != nil {
		ended := observed.EndedAt.UTC().Truncate(time.Microsecond)
		observed.EndedAt = &ended
	}
	status, refused, published := w.execute(issue, attempt, number, observed)
	if refused != "" {
		w.refuse(rw, req, status, refused)
		return
	}
	receipt := report.LaunchExecutionReceipt{}
	if proof := observed.ScopeEnd; proof != nil {
		echo := *proof
		echo.At = echo.At.UTC().Truncate(time.Microsecond)
		receipt.ScopeEnd = &echo
	}
	published()
	w.answer(rw, req, receipt)
}

func (w *idleRigTaskWork) execute(issue, attempt string, number uint64, observed report.LaunchExecution) (int, string, func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	key := issue + "/" + attempt
	rows := w.launches[key]
	row, at := taskFakeLaunchAt(rows, number)
	if at < 0 {
		return http.StatusNotFound, fmt.Sprintf("attempt %s of %s holds no launch %d", attempt, issue, number), nil
	}
	if refused := taskFakeExecutionStale(w.teams[key], row, observed); refused != "" {
		return http.StatusConflict, refused, nil
	}
	if status, refused := taskFakeExecutionScopeRefusal(row.Session, observed.ScopeEnd); refused != "" {
		return status, refused, nil
	}
	if proof := observed.ScopeEnd; proof != nil {
		bound := *proof
		bound.At, bound.Session = bound.At.UTC().Truncate(time.Microsecond), row.Session
		observed.ScopeEnd = &bound
	}
	launch := key + "/" + strconv.FormatUint(number, 10)
	held := w.executions[launch]
	if refused := taskFakeExecutionConflict(held, observed); refused != "" {
		return http.StatusConflict, refused, nil
	}
	if (observed.ExecutionModel == nil || held.model != nil) && (observed.EndedAt == nil || held.ended != nil) && (observed.ScopeEnd == nil || held.scope != nil) {
		return http.StatusOK, "", func() {}
	}
	var scoped *time.Time
	if observed.ScopeEnd != nil {
		scoped = &observed.ScopeEnd.At
	}
	held.model, held.ended, held.scope = cmp.Or(held.model, observed.ExecutionModel), cmp.Or(held.ended, observed.EndedAt, scoped), cmp.Or(held.scope, observed.ScopeEnd)
	w.executions[launch] = held
	row.EndedAt = held.ended
	if held.scope != nil {
		row.ScopeEndedAt = &held.scope.At
	}
	rows[at] = row
	return http.StatusOK, "", w.taskChangedLocked(issue, w.attempts[key], map[string]string{"kind": "system", "id": "legion-launch-execution"})
}

func (w *idleRigTaskWork) serveWorkflow(key string, rw http.ResponseWriter, req *http.Request) {
	answered, snapshot, folded, err := w.readWorkflow(key, req)
	for name, values := range answered.Header() {
		rw.Header()[name] = values
	}
	if answered.Code != http.StatusOK {
		rw.WriteHeader(answered.Code)
		_, _ = rw.Write(answered.Body.Bytes())
		return
	}
	if err != nil {
		w.t.Errorf("read the workflow of %s the board answered: %v", key, err)
		http.Error(rw, "unavailable", http.StatusServiceUnavailable)
		return
	}
	if !w.answer(rw, req, snapshot) {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, attempt := range folded {
		w.folds[key+"/"+attempt]++
	}
}

// readWorkflow reads the board's workflow of key and folds the fake's tasks into it under one hold of w.mu. Dispatch
// reads the issue's revision and its task slots in one repeatable-read transaction, and a release holds w.mu while it
// appends its task change to the board, so the answer shows a release whole or not at all.
func (w *idleRigTaskWork) readWorkflow(key string, req *http.Request) (*httptest.ResponseRecorder, dispatch.WorkflowSnapshot, []string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	answered := httptest.NewRecorder()
	w.rig.board.ServeHTTP(answered, req)
	var snapshot dispatch.WorkflowSnapshot
	if answered.Code != http.StatusOK {
		return answered, snapshot, nil, nil
	}
	if err := json.Unmarshal(answered.Body.Bytes(), &snapshot); err != nil {
		return answered, snapshot, nil, err
	}
	return answered, snapshot, w.foldTasksLocked(key, &snapshot), nil
}

func (w *idleRigTaskWork) foldTasks(key string, snapshot *dispatch.WorkflowSnapshot) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.foldTasksLocked(key, snapshot)
}

func (w *idleRigTaskWork) foldTasksLocked(key string, snapshot *dispatch.WorkflowSnapshot) []string {
	given := w.held[key]
	if len(given) == 0 || !snapshot.Open || !slices.Contains(liveInFlight, snapshot.Status) {
		return nil
	}
	plan := dispatch.WorkflowPlan{ID: idleRigTaskPlanID(key), Generation: 1, Source: "owner"}
	for _, task := range given {
		plan.Tasks = append(plan.Tasks, task.definition)
	}
	var folded []string
	for _, task := range given {
		slot := w.slots[key+"/"+task.key]
		if task.pull != nil {
			snapshot.PullRequests = append(snapshot.PullRequests, *task.pull)
		}
		held := dispatch.WorkflowTaskSlot{ID: task.key, Key: task.key, Attempt: task.attempt, ReadinessRevision: task.revision,
			ReleaseID: slot.releaseID, ClosedAt: slot.closedAt, DependencyInputs: slices.Clone(task.dependencies)}
		if task.attempt != "" {
			held.TeamRun, held.LaunchReady = task.team, true
		} else {
			held.Ready = !slot.closed
		}
		snapshot.Tasks = append(snapshot.Tasks, held)
		for _, earlier := range task.earlier {
			snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: earlier, Task: task.key,
				TaskKey: task.key, Definition: task.definition, TeamRun: w.teams[key+"/"+earlier], TeamProject: w.project,
				PlanID: plan.ID, Launches: slices.Clone(w.launches[key+"/"+earlier])})
		}
		folded = append(folded, task.earlier...)
		if task.attempt != "" {
			current := dispatch.WorkflowAttempt{ID: task.attempt, Task: task.key,
				TaskKey: task.key, Definition: task.definition, TeamRun: task.team, TeamProject: w.project,
				PlanID: plan.ID, Current: true, Launches: slices.Clone(w.launches[key+"/"+task.attempt])}
			if receipt, reported := w.reports[key+"/"+task.attempt]; reported {
				current.Report = &receipt
				w.reportsRead[key+"/"+task.attempt]++
			}
			snapshot.Attempts = append(snapshot.Attempts, current)
			folded = append(folded, task.attempt)
		}
	}
	snapshot.Plan = &plan
	return folded
}

func idleRigTaskPlanID(key string) string { return "idle-rig-plan-" + key }

func (w *idleRigTaskWork) give(ctx context.Context, st *store.Store, issue string, role claim.Role, revision int64) {
	agent := string(role)
	if role == claim.RoleArchitect {
		agent = "owner"
	}
	w.giveDefinition(ctx, st, issue, dispatch.WorkflowTask{ID: string(role), Role: string(role), Type: "implementation", Agent: agent}, nil, revision)
}

func (w *idleRigTaskWork) giveDefinition(ctx context.Context, st *store.Store, issue string, definition dispatch.WorkflowTask, pull *dispatch.WorkflowPull, revision int64) string {
	t := w.rig.t
	t.Helper()
	if revision < 1 {
		revision = 1
	}
	task, attempt := definition.ID, uuid.NewString()
	take, err := st.ReserveTaskTake(ctx, issue, task, revision)
	if err != nil {
		t.Fatalf("take the %s task of %s: %v", task, issue, err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatalf("record the take of the %s task of %s: %v", task, issue, err)
	}
	w.rig.board.keepLogOf(issue)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.held[issue] = append(w.held[issue], idleRigTaskGiven{key: task, attempt: attempt, team: take.TeamRun, revision: revision,
		definition: definition, pull: pull})
	w.runs["/api/v2/issues/"+issue+"/runs/"+attempt+"/launches/"] = issue
	w.attempts[issue+"/"+attempt] = task
	w.teams[issue+"/"+attempt] = take.TeamRun
	return attempt
}

func (w *idleRigTaskWork) renew(ctx context.Context, st *store.Store, issue string, role claim.Role, text string) string {
	t := w.rig.t
	t.Helper()
	revision, _, _ := w.rig.board.storeNextOf(issue, func(seq int64) map[string]any {
		return idleRigTaskChanged(w.project, issue, seq, string(role))
	})
	task, attempt := string(role), uuid.NewString()
	take, err := st.ReserveTaskTake(ctx, issue, task, revision)
	if err != nil {
		t.Fatalf("take the %s task of %s again at revision %d: %v", role, issue, revision, err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatalf("record the newer take of the %s task of %s: %v", role, issue, err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, given := range w.held[issue] {
		if given.key != task {
			continue
		}
		definition := given.definition
		definition.Text = text
		earlier := slices.Clone(given.earlier)
		if given.attempt != "" {
			earlier = append(earlier, given.attempt)
		}
		w.held[issue][i] = idleRigTaskGiven{key: task, attempt: attempt, team: take.TeamRun, earlier: earlier, revision: revision, definition: definition}
		w.runs["/api/v2/issues/"+issue+"/runs/"+attempt+"/launches/"] = issue
		w.attempts[issue+"/"+attempt] = task
		w.teams[issue+"/"+attempt] = take.TeamRun
		return attempt
	}
	t.Fatalf("renew the %s task of %s, which the rig never gave it", role, issue)
	return ""
}

func idleRigTaskChanged(project, issue string, seq int64, task string) map[string]any {
	return map[string]any{
		"issue_key": issue, "project": project, "seq": seq, "type": report.TaskChangedEvent,
		"actor": map[string]string{"kind": "system", "id": "task-workflow"}, "notify": true,
		"created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": map[string]any{"task": task},
	}
}

func (r *idleWakeRig) tookItsDelivery() func(api.OperatorClaim) bool {
	r.t.Helper()
	held := map[string]bool{}
	rows, err := r.pool.Query(context.Background(), `select claim_token from pending_task_deliveries where task_launch is not null`)
	if err != nil {
		r.t.Fatalf("read the claims holding the delivery of a task launch: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var token string
		if err := rows.Scan(&token); err != nil {
			r.t.Fatalf("read the claims holding the delivery of a task launch: %v", err)
		}
		held[token] = true
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the claims holding the delivery of a task launch: %v", err)
	}
	return func(c api.OperatorClaim) bool {
		return c.Pending == nil || held[string(c.Token)] &&
			(idleRigWorking(c) || claimHeldIn(c, supervise.StateIdle, nil) ||
				c.State == string(api.ClaimQueued) && c.Locator == nil)
	}
}
