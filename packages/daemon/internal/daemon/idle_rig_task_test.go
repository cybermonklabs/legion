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
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type idleRigTaskWork struct {
	rig        *idleWakeRig
	t          *testing.T
	fail       func(format string, args ...any)
	publish    func(subject string, data []byte)
	project    string
	mu         sync.Mutex
	held       map[string][]idleRigTaskGiven
	runs       map[string]string
	folds      map[string]int
	launches   map[string][]dispatch.WorkflowLaunch
	attempts   map[string]string
	teams      map[string]string
	slots      map[string]idleRigTaskSlot
	takes      map[string]idleRigTaskTake
	executions map[string]idleRigTaskExecution
	reports    map[string]report.Receipt
}

type idleRigTaskGiven struct {
	key, attempt, team string
	earlier            []string
	revision           int64
	definition         dispatch.WorkflowTask
	dependencies       []dispatch.WorkflowDependencyInput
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
		takes: map[string]idleRigTaskTake{}, executions: map[string]idleRigTaskExecution{}, reports: map[string]report.Receipt{}}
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
	if at := slices.IndexFunc(w.held[key], func(held idleRigTaskGiven) bool { return held.key == task }); at >= 0 {
		given = w.held[key][at]
	}
	slot, published := w.slots[key+"/"+task], func() {}
	if status, refused := taskFakeReleaseRefusal(operation, given, slot, asked.TeamRun, asked.Attempt, asked.ReleaseID); refused != "" {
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
		changed := idleRigTaskChanged(w.project, issue, seq, task)
		changed["actor"] = actor
		return changed
	})
	return func() { w.publishChanged(issue, eventID, stored) }
}

func (w *idleRigTaskWork) publishChanged(issue, eventID string, stored json.RawMessage) {
	w.publishEvent(issue, report.TaskChangedEvent, eventID, stored)
}

func (w *idleRigTaskWork) publishEvent(issue, kind, eventID string, stored json.RawMessage) {
	if w.publish == nil {
		return
	}
	subject := "notifications.dispatch.issue." + issue + "." + kind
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
	answered := httptest.NewRecorder()
	w.rig.board.ServeHTTP(answered, req)
	for name, values := range answered.Header() {
		rw.Header()[name] = values
	}
	if answered.Code != http.StatusOK {
		rw.WriteHeader(answered.Code)
		_, _ = rw.Write(answered.Body.Bytes())
		return
	}
	var snapshot dispatch.WorkflowSnapshot
	if err := json.Unmarshal(answered.Body.Bytes(), &snapshot); err != nil {
		w.t.Errorf("read the workflow of %s the board answered: %v", key, err)
		http.Error(rw, "unavailable", http.StatusServiceUnavailable)
		return
	}
	folded := w.foldTasks(key, &snapshot)
	if !w.answer(rw, req, snapshot) {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, attempt := range folded {
		w.folds[key+"/"+attempt]++
	}
}

func (w *idleRigTaskWork) foldTasks(key string, snapshot *dispatch.WorkflowSnapshot) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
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
		reported, holdsReport := w.reports[key+"/"+task.attempt]
		held := dispatch.WorkflowTaskSlot{ID: task.key, Key: task.key, Attempt: task.attempt, ReadinessRevision: task.revision,
			ReleaseID: slot.releaseID, ClosedAt: slot.closedAt, DependencyInputs: slices.Clone(task.dependencies)}
		if task.attempt != "" {
			// The current attempt may confirm a launch until it holds a report (LaunchAllowed, envoy
			// dispatch/workflowstore/task_custody.go:314-319).
			held.TeamRun, held.LaunchReady = task.team, !holdsReport
		} else {
			held.Ready = !slot.closed
		}
		if task.definition.Merges != nil && *task.definition.Merges {
			// Dispatch shows a task that merges its own work as not yet delivered until its merge is finalized
			// (envoy dispatch/workflowstore/task_dependency_results.go:497-520), which the rig never models.
			held.DeliveryReady = new(false)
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
			if holdsReport {
				// A report with no verdict on a task that is no check decides a pass (TaskReportDecision, envoy
				// dispatch/api/core/workflow_tasks.go:246), and the pass of the attempt that holds the slot stands
				// (attemptPassStands, workflowstore/task_snapshot.go:1779-1787): its attempts hold no inputs.
				current.Report, current.Decision, current.PassStands = &reported, string(report.TaskPass), true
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
	t := w.rig.t
	t.Helper()
	if revision < 1 {
		revision = 1
	}
	task, attempt := string(role), uuid.NewString()
	take, err := st.ReserveTaskTake(ctx, issue, task, revision)
	if err != nil {
		t.Fatalf("take the %s task of %s: %v", role, issue, err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatalf("record the take of the %s task of %s: %v", role, issue, err)
	}
	w.rig.board.keepLogOf(issue)
	agent := string(role)
	if role == claim.RoleArchitect {
		agent = "owner"
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	definition := dispatch.WorkflowTask{ID: task, Role: string(role), Type: "implementation", Agent: agent}
	if role == w.rig.options.MergingRole {
		definition.Merges = new(true)
	}
	w.held[issue] = append(w.held[issue], idleRigTaskGiven{key: task, attempt: attempt, team: take.TeamRun, revision: revision, definition: definition})
	w.runs["/api/v2/issues/"+issue+"/runs/"+attempt+"/launches/"] = issue
	w.attempts[issue+"/"+attempt] = task
	w.teams[issue+"/"+attempt] = take.TeamRun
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

// reportable says whether the current attempt of the role's task of issue holds a launch that a live report can bind
// to: its latest launch holds a session and a placement (envoy dispatch/api/issues/workflow_tasks.go:776-799) and a
// binding (workflow_reports.go:904), and is not retired, since Dispatch keeps a retired launch's report only as history
// (workflow_tasks.go:783); and the attempt holds no report yet.
func (w *idleRigTaskWork) reportable(issue string, role claim.Role) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _, refused := w.reportLaunchLocked(issue, role)
	return refused == ""
}

func (w *idleRigTaskWork) reportLaunchLocked(issue string, role claim.Role) (int, dispatch.WorkflowLaunch, string) {
	at := slices.IndexFunc(w.held[issue], func(given idleRigTaskGiven) bool { return given.key == string(role) })
	if at < 0 || w.held[issue][at].attempt == "" {
		return 0, dispatch.WorkflowLaunch{}, "no current attempt of the rig holds it"
	}
	attempt := w.held[issue][at].attempt
	if _, reported := w.reports[issue+"/"+attempt]; reported {
		return 0, dispatch.WorkflowLaunch{}, "its attempt " + attempt + " already holds a report"
	}
	rows := w.launches[issue+"/"+attempt]
	if len(rows) == 0 {
		return 0, dispatch.WorkflowLaunch{}, "its attempt " + attempt + " holds no launch"
	}
	launch := rows[len(rows)-1]
	if launch.Retired || launch.Session == "" || launch.BindingID == "" || launch.Placement == nil {
		return 0, dispatch.WorkflowLaunch{}, fmt.Sprintf("the latest launch of its attempt %s holds no bound, placed launch with a session (%+v)", attempt, launch)
	}
	return at, launch, ""
}

// report holds the report that the worker of the role's task of issue sends from its current launch, as Dispatch
// accepts a task report on an open issue (envoy dispatch/api/issues/workflow_tasks.go taskReportFor and
// workflow_reports.go):
//   - It binds to the current attempt's latest launch (reportable).
//   - Its facts hold a summary (workflow_tasks.go:817-819), the handoff body an implementer's report must carry
//     (:820-829), and the exact commit of a task that produces work (TaskReportDecision, api/core/workflow_tasks.go:204-206):
//     the launch's placed revision, else head.
//   - Dispatch keeps the handoff and sets its ID and version on the receipt (workflow_reports.go:1012-1018), keeps the
//     receipt as accepted (:1020), where a read of the run's report and a retirement of the reported launch find it,
//     records the attempt's decision, which raises the readiness revision of the task's slot (RecordTaskDecision,
//     workflowstore/task_rounds.go:109-119; TaskReadinessChanged, task_plan.go:525-526), and queues a handoff.recorded
//     event (handoffs.go:137-141) and a workflow.report.accepted event that names the run and the receipt
//     (workflow_reports.go:1045).
//
// The rig keeps the receipt where the board's own report routes read it (liveDispatch.submitRunReport), stores both
// events at the issue's next two sequences, and publishes them as Dispatch's outbox does. A failure fails t, the test
// that asked for the report.
func (w *idleRigTaskWork) report(t testing.TB, issue string, role claim.Role, head string) report.Receipt {
	t.Helper()
	phase := report.HandoffPhase(string(role))
	if phase == "" {
		t.Fatalf("report the %s task of %s, a role whose report carries no handoff, which the rig does not model", role, issue)
	}
	w.mu.Lock()
	receipt, author, refused := w.keepReportLocked(issue, role, phase, head)
	w.mu.Unlock()
	if refused != "" {
		t.Fatalf("report the %s task of %s: %s", role, issue, refused)
	}
	for _, event := range []struct {
		kind    string
		payload map[string]any
	}{
		{"handoff.recorded", map[string]any{"handoff_id": receipt.HandoffID, "phase": phase, "version": receipt.HandoffVersion}},
		{report.Event, map[string]any{"run": receipt.Run, "receipt": receipt.ID}},
	} {
		_, stored, eventID := w.rig.board.storeNextOf(issue, func(seq int64) map[string]any {
			return map[string]any{"issue_key": issue, "project": w.project, "seq": seq, "type": event.kind, "actor": author,
				"notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": event.payload}
		})
		w.publishEvent(issue, event.kind, eventID, stored)
	}
	return receipt
}

// keepReportLocked keeps the receipt of report, with its handoff's ID and version, in the rig and on the board, while
// w.mu is held. It takes the board's lock after w.mu, as taskChangedLocked does.
func (w *idleRigTaskWork) keepReportLocked(issue string, role claim.Role, phase, head string) (report.Receipt, map[string]any, string) {
	at, launch, refused := w.reportLaunchLocked(issue, role)
	if refused != "" {
		return report.Receipt{}, nil, refused
	}
	attempt := w.held[issue][at].attempt
	commit := launch.Placement.Revision
	if !commitid.Valid(commit) {
		commit = head
	}
	summary := "The " + string(role) + " task of " + issue + " is done."
	body, err := json.Marshal(map[string]string{"summary": summary, "commit": commit})
	if err != nil {
		return report.Receipt{}, nil, "encode its handoff: " + err.Error()
	}
	receipt := report.Receipt{ID: fmt.Sprintf("00000000-0000-4000-8002-%012d", len(w.reports)+1), Issue: issue, Run: attempt,
		Launch: launch.Number, Session: launch.Session, Status: report.Accepted,
		Facts: report.Facts{Summary: summary, Commit: commit, Body: string(body)}}
	author := map[string]any{"kind": "session", "id": launch.Session,
		"act": map[string]any{"session": dispatch.DaemonSession(issue), "session_proven": true}}
	// The handoff takes the next version of its phase on the board, the count the board's own report path keeps, and
	// the receipt stands as the run's report there, as submitRunReport keeps one.
	receipt.HandoffID = fmt.Sprintf("00000000-0000-4000-8003-%012d", len(w.reports)+1)
	w.rig.board.mu.Lock()
	w.rig.board.handoffVersions[issue+"/"+phase]++
	receipt.HandoffVersion = w.rig.board.handoffVersions[issue+"/"+phase]
	w.rig.board.reportReceipts[receipt.ID] = receipt
	w.rig.board.latestReports["/api/v2/issues/"+issue+"/runs/"+attempt] = receipt.ID
	w.rig.board.mu.Unlock()
	w.reports[issue+"/"+attempt] = receipt
	w.held[issue][at].revision++
	return receipt, author, ""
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

// reportTask stands the role of issue as done with its task: the worker reports it from the launch it took, Dispatch
// holds that report (idleRigTaskWork.report), and the daemon drops the task's delivery. Only that report lets another
// delivery reach the worker: the claim keeps the delivery of its task launch, and refuses every other delivery while
// it does (supervise/delivery.go:398-400), until a workflow read shows the attempt's report for that launch
// (task_launch_delivery.go:27-58; supervise/delivery.go:1049-1055). So the report waits until the claim is idle with
// that delivery, and the wait after it reads the drop itself: the claim holds no delivery.
//
// The caller's own pieces do the reads and the waits, so a failure counts against the caller, under its own name and
// bound: client reads the claim and fails t, the caller's test, when a read fails or the daemon holds no such claim;
// wait(what, done) returns once done holds, and fails the caller's test when its bound runs out first.
func (r *idleWakeRig) reportTask(t *testing.T, client *daemon, issue idleRigIssue, wait func(what string, done func() bool)) {
	t.Helper()
	token := r.token(issue)
	holdsLaunchDelivery := func() bool {
		var held bool
		if err := r.pool.QueryRow(context.Background(), `select exists(select 1 from pending_task_deliveries where claim_token = $1 and task_launch is not null)`,
			string(token)).Scan(&held); err != nil {
			t.Fatalf("read whether %s holds the delivery of a task launch: %v", token, err)
		}
		return held
	}
	wait(fmt.Sprintf("the %s of %s idle with the delivery of the task launch it took, to report the task", issue.role, issue.key), func() bool {
		c := client.claim(token)
		return c.Pending != nil && holdsLaunchDelivery() && claimHeldIn(c, supervise.StateIdle, client.stored(token)) &&
			r.tasks.reportable(issue.key, issue.role)
	})
	receipt := r.tasks.report(t, issue.key, issue.role, idleRigHead(issue.key))
	wait(fmt.Sprintf("the daemon dropping the delivery of the %s task of %s, whose report %s Dispatch holds", issue.role, issue.key, receipt.ID), func() bool {
		return client.claim(token).Pending == nil
	})
}
