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
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type idleRigTaskWork struct {
	rig      *idleWakeRig
	t        *testing.T
	fail     func(format string, args ...any)
	project  string
	mu       sync.Mutex
	held     map[string][]idleRigTaskGiven
	runs     map[string]string
	folds    map[string]int
	launches map[string][]dispatch.WorkflowLaunch
	attempts map[string]string
	slots    map[string]idleRigTaskSlot
	takes    map[string]idleRigTaskTake
	// teams holds the team run of each attempt by issue/attempt. Dispatch keeps an attempt's team on
	// the attempt, so an earlier attempt keeps its own team after another team takes the task.
	teams map[string]string
	// executions holds what the daemon observed of each launch by issue/attempt/number, beside the
	// end time and scope end time its launch row shows.
	executions map[string]idleRigTaskExecution
	// opening, when set, runs inside the open of a closed release after the task's launches retire
	// and before its attempt becomes an earlier one, under the lock that keeps the open whole.
	opening func()
}

type idleRigTaskExecution struct {
	model    *string
	scopeEnd *report.TaskScopeEnd
}

type idleRigTaskGiven struct {
	key, attempt, team string
	earlier            []string
	revision           int64
	definition         dispatch.WorkflowTask
}

type idleRigTaskTake struct {
	attempt, team string
	revision      int64
}

func newIdleRigTaskWork(r *idleWakeRig) *idleRigTaskWork {
	r.t.Helper()
	work := &idleRigTaskWork{rig: r, t: r.t, fail: r.t.Errorf, project: r.cfg.Project, held: map[string][]idleRigTaskGiven{}, runs: map[string]string{}, folds: map[string]int{},
		launches: map[string][]dispatch.WorkflowLaunch{}, attempts: map[string]string{}, slots: map[string]idleRigTaskSlot{},
		takes: map[string]idleRigTaskTake{}, teams: map[string]string{}, executions: map[string]idleRigTaskExecution{}}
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
	task, operation := w.taskPathOf(key, req.URL.Path)
	switch {
	case ours && execution && req.Method == http.MethodPut:
		w.recordExecution(issue, attempt, number, rw, req)
	case ours && !execution && req.Method == http.MethodGet:
		w.answerLaunchWord(issue, attempt, number, rw, req)
	case ours && !execution && req.Method == http.MethodPut:
		w.confirmLaunch(issue, attempt, number, rw, req)
	case ours && !execution && req.Method == http.MethodDelete:
		w.retireLaunch(issue, attempt, number, rw, req)
	case req.Method == http.MethodGet && key != "" && req.URL.Path == "/api/v2/issues/"+key+"/workflow" && len(w.givenTo(key)) != 0:
		w.serveWorkflow(key, rw, req)
	case req.Method == http.MethodPost && operation == "take":
		w.takeTask(key, task, rw, req)
	case req.Method == http.MethodPost && operation != "":
		w.answerRelease(key, task, operation, rw, req)
	case req.Method == http.MethodGet && key != "" && req.URL.Path == "/api/v1/issues/"+key+"/events" &&
		req.URL.Query().Has("after") && !req.URL.Query().Has("ids") && len(w.givenTo(key)) != 0 && !w.rig.board.feeds(key):
		w.serveEventLog(key, rw, req)
	default:
		w.rig.board.ServeHTTP(rw, req)
	}
}

// taskPathOf names the task and the operation, take, close or open, of a task route on an issue the
// rig gave tasks. It names a task the issue does not hold too, so the fake refuses it as Dispatch does.
func (w *idleRigTaskWork) taskPathOf(key, path string) (task, operation string) {
	tail, ok := strings.CutPrefix(path, "/api/v2/issues/"+key+"/tasks/")
	if key == "" || !ok || len(w.givenTo(key)) == 0 {
		return "", ""
	}
	if task, take := strings.CutSuffix(tail, "/take"); take && task != "" && !strings.Contains(task, "/") {
		return task, "take"
	}
	task, operation, split := strings.Cut(tail, "/release/")
	if !split || task == "" || strings.Contains(task, "/") || operation != "close" && operation != "open" {
		return "", ""
	}
	return task, operation
}

// serveEventLog answers a read of an issue's history past a position, as Dispatch's events route does.
// Dispatch numbers each event when it stores it. The fake gives each position the board moved past
// without storing an event a filler issue.updated event, numbered at its first read and the same at
// each later one. A filler is in no global log: a reader of /api/v1/events/log does not see it.
func (w *idleRigTaskWork) serveEventLog(key string, rw http.ResponseWriter, req *http.Request) {
	t := w.t
	t.Helper()
	query := req.URL.Query()
	if query.Has("exclude_types") {
		w.fail("the daemon read the history of %s past %s with a type filter, which the idle rig's fake does not serve", key, query.Get("after"))
		http.Error(rw, "unavailable", http.StatusServiceUnavailable)
		return
	}
	after, err := strconv.ParseInt(cmp.Or(query.Get("after"), "0"), 10, 64)
	limit, limitErr := strconv.Atoi(cmp.Or(query.Get("limit"), strconv.Itoa(liveEventPage)))
	switch {
	case query.Has("before") || query.Get("order") == "desc":
		answerRefusal(rw, http.StatusBadRequest, "INVALID_QUERY", "after cannot be combined with before or order=desc")
		return
	case err != nil || after < 0 || after > liveLastEventPosition || limitErr != nil || limit < 1 || limit > liveEventPage:
		answerRefusal(rw, http.StatusBadRequest, "INVALID_QUERY", fmt.Sprintf("after must be a position from 0 to %d and limit from 1 to %d", liveLastEventPosition, liveEventPage))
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
	w.answer(rw, req, page)
}

const liveLastEventPosition = 1<<31 - 1

// answerRelease closes or opens a task's release as Dispatch's release routes do. A release by the
// team that holds the task names its team run, and a close names its attempt too; a release that
// names no team releases a task that no attempt holds. An open proves the end of each unretired
// launch under its binding, or bare where the daemon recorded the launch's end time.
func (w *idleRigTaskWork) answerRelease(key, task, operation string, rw http.ResponseWriter, req *http.Request) {
	var asked struct {
		TeamRun   string                   `json:"team_run"`
		Attempt   string                   `json:"attempt"`
		ReleaseID string                   `json:"release_id"`
		Ended     []dispatch.TaskLaunchEnd `json:"ended"`
	}
	if err := json.NewDecoder(req.Body).Decode(&asked); err != nil {
		w.t.Errorf("decode the %s of the release of the %s task of %s: %v", operation, task, key, err)
		w.refuse(rw, req, http.StatusBadRequest, err.Error())
		return
	}
	if refused := taskFakeReleaseInput(operation, asked.TeamRun, asked.Attempt, asked.ReleaseID); refused != "" {
		w.refuse(rw, req, http.StatusBadRequest, refused)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	at := slices.IndexFunc(w.held[key], func(given idleRigTaskGiven) bool { return given.key == task })
	if at < 0 {
		w.refuse(rw, req, http.StatusNotFound, fmt.Sprintf("%s holds no %s task", key, task))
		return
	}
	slot := w.slots[key+"/"+task]
	if refused := taskFakeReleaseHolder(w.held[key][at], slot, asked.TeamRun, asked.Attempt, operation); refused != "" {
		w.refuse(rw, req, http.StatusConflict, refused)
		return
	}
	if operation == "close" {
		answer := dispatch.TaskRelease{Task: task, ReleaseID: slot.releaseID, Launches: w.unretiredOf(key, task), ScopeEndCensus: true}
		if !slot.closed && (asked.ReleaseID == "" || asked.ReleaseID != slot.releaseID) {
			at := time.Now().UTC()
			slot = idleRigTaskSlot{closed: true, releaseID: cmp.Or(asked.ReleaseID, uuid.NewString()), closedAt: &at}
			w.slots[key+"/"+task] = slot
			w.custodyChanged(key, task)
			answer.ReleaseID = slot.releaseID
		}
		if slot.closed {
			answer.ClosedAt = slot.closedAt
		}
		w.answer(rw, req, answer)
		return
	}
	if refused := taskFakeOpenRefusal(slot, asked.ReleaseID, asked.Ended, w.owedLocked(key, task)); refused != "" {
		w.refuse(rw, req, http.StatusConflict, refused)
		return
	}
	recorded := []dispatch.TaskLaunchEnd{}
	if slot.closed {
		for attempt, of := range w.attempts {
			issue, run, _ := strings.Cut(attempt, "/")
			if issue != key || of != task {
				continue
			}
			rows := w.launches[key+"/"+run]
			for i := range rows {
				if rows[i].Retired && rows[i].EndResult != "" {
					recorded = append(recorded, dispatch.TaskLaunchEnd{Attempt: run, Number: rows[i].Number})
				}
				rows[i].Retired = true
			}
		}
		if w.opening != nil {
			w.opening()
		}
		for i, given := range w.held[key] {
			if given.key != task || given.attempt == "" {
				continue
			}
			w.setTeamLocked(key, given.attempt, given.team)
			given.earlier = append(slices.Clone(given.earlier), given.attempt)
			given.attempt = ""
			w.held[key][i] = given
		}
		slot.closed, slot.closedAt = false, nil
		w.slots[key+"/"+task] = slot
		w.custodyChanged(key, task)
	}
	slices.SortFunc(recorded, func(a, b dispatch.TaskLaunchEnd) int {
		return cmp.Or(strings.Compare(a.Attempt, b.Attempt), cmp.Compare(a.Number, b.Number))
	})
	w.answer(rw, req, dispatch.TaskRelease{Task: task, ReleaseID: slot.releaseID, Launches: recorded})
}

// custodyChanged moves the task's readiness revision and, as Dispatch does in the transaction that
// changes custody, appends a workflow.task.changed event to the issue's history, so a reader sees no
// new custody at an old issue revision. The caller holds w.mu; the board takes its own lock under it.
func (w *idleRigTaskWork) custodyChanged(key, task string) {
	for i := range w.held[key] {
		if w.held[key][i].key == task {
			w.held[key][i].revision++
		}
	}
	w.rig.board.taskChanged(key, task, "task-workflow")
}

func (w *idleRigTaskWork) setTeamLocked(issue, attempt, team string) {
	if w.teams == nil {
		w.teams = map[string]string{}
	}
	w.teams[issue+"/"+attempt] = team
}

func (w *idleRigTaskWork) takeTask(key, task string, rw http.ResponseWriter, req *http.Request) {
	var take dispatch.TaskTake
	if err := json.NewDecoder(req.Body).Decode(&take); err != nil {
		w.t.Errorf("decode the take of the %s task of %s: %v", task, key, err)
		w.refuse(rw, req, http.StatusBadRequest, err.Error())
		return
	}
	if refused := taskFakeTakeInput(take); refused != "" {
		w.refuse(rw, req, http.StatusBadRequest, refused)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	at := slices.IndexFunc(w.held[key], func(given idleRigTaskGiven) bool { return given.key == task })
	if at < 0 {
		w.refuse(rw, req, http.StatusNotFound, fmt.Sprintf("%s holds no %s task", key, task))
		return
	}
	given, slot := w.held[key][at], w.slots[key+"/"+task]
	if took, taken := w.takes[key+"/"+take.RequestID]; taken {
		if slot.closed || took.attempt != given.attempt || took.revision != take.ReadinessRevision || took.team != take.TeamRun {
			w.refuse(rw, req, http.StatusConflict, fmt.Sprintf("the take %s of the %s task names the attempt %s, which the task holds no more", take.RequestID, task, took.attempt))
			return
		}
		w.answer(rw, req, dispatch.TaskGrant{Task: task, Attempt: took.attempt, TeamRun: took.team})
		return
	}
	if refused := taskFakeTakeRefusal(slot, given.attempt, given.revision, take.ReadinessRevision); refused != "" {
		w.refuse(rw, req, http.StatusConflict, refused)
		return
	}
	attempt := uuid.NewString()
	given.attempt, given.team = attempt, take.TeamRun
	w.held[key][at] = given
	w.setTeamLocked(key, attempt, take.TeamRun)
	w.custodyChanged(key, task)
	w.runs["/api/v2/issues/"+key+"/runs/"+attempt+"/launches/"] = key
	w.attempts[key+"/"+attempt] = task
	w.takes[key+"/"+take.RequestID] = idleRigTaskTake{attempt: attempt, team: take.TeamRun, revision: take.ReadinessRevision}
	w.answer(rw, req, dispatch.TaskGrant{Task: task, Attempt: attempt, TeamRun: take.TeamRun})
}

// unretiredOf names each unretired launch of the task's attempts with no binding, as a close's census
// of the launches to end does.
func (w *idleRigTaskWork) unretiredOf(key, task string) []dispatch.TaskLaunchEnd {
	ends := []dispatch.TaskLaunchEnd{}
	for _, owed := range w.owedLocked(key, task) {
		ends = append(ends, dispatch.TaskLaunchEnd{Attempt: owed.Attempt, Number: owed.Number})
	}
	return ends
}

// owedLocked names each unretired launch of the task's attempts under its binding, with whether the
// daemon recorded its end time: the ends an open must prove.
func (w *idleRigTaskWork) owedLocked(key, task string) []idleRigTaskOwed {
	owed := []idleRigTaskOwed{}
	for attempt, of := range w.attempts {
		issue, run, _ := strings.Cut(attempt, "/")
		if issue == key && of == task {
			owed = append(owed, taskFakeUnretired(run, w.launches[attempt])...)
		}
	}
	slices.SortFunc(owed, func(a, b idleRigTaskOwed) int {
		return cmp.Or(strings.Compare(a.Attempt, b.Attempt), cmp.Compare(a.Number, b.Number))
	})
	return owed
}

// refuse answers with Dispatch's code for the workflow refusal of each status: an input it cannot
// read, a caller it does not authorize, a record it does not hold, or a request the recorded state
// makes stale.
func (w *idleRigTaskWork) refuse(rw http.ResponseWriter, req *http.Request, status int, refused string) {
	code := map[int]string{http.StatusBadRequest: "RUN_REPORT_INPUT", http.StatusForbidden: "RUN_REPORT_FORBIDDEN",
		http.StatusNotFound: "RUN_REPORT_NOT_FOUND"}[status]
	w.write(rw, req, status, map[string]string{"code": cmp.Or(code, "RUN_REPORT_CONFLICT"), "error": refused})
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
	return w.writeRaw(rw, req, status, encoded)
}

// writeRaw writes an answer whole. It reports a failed write to a live request; a request the daemon
// ended, hung up on or reset is no failure of the fake. It is true when a live request got the answer.
func (w *idleRigTaskWork) writeRaw(rw http.ResponseWriter, req *http.Request, status int, body []byte) bool {
	rw.WriteHeader(status)
	if _, err := rw.Write(body); err != nil {
		if req.Context().Err() == nil && !errors.Is(err, syscall.EPIPE) && !errors.Is(err, syscall.ECONNRESET) {
			w.fail("write the Dispatch answer to %s %s: %v", req.Method, req.URL.Path, err)
		}
		return false
	}
	return req.Context().Err() == nil
}

// answerLaunchWord answers a read of one launch as Dispatch's launch route does: only the latest live
// launch of the current attempt of a task whose release is open may receive work. A read by the daemon
// proves the attempt's team run and the launch's session and binding; a read that proves none comes
// from the launch's bound worker. The fake keeps no task texts, so it names none, as a Dispatch that
// keeps none does. It does not model the stop of an outside team's issue.
func (w *idleRigTaskWork) answerLaunchWord(issue, attempt string, number uint64, rw http.ResponseWriter, req *http.Request) {
	w.mu.Lock()
	status, refused := w.launchWordLocked(issue, attempt, number, req.URL.Query().Get("task"), req.Header)
	w.mu.Unlock()
	if refused != "" {
		w.refuse(rw, req, status, refused)
		return
	}
	w.answer(rw, req, report.TaskLaunchEligibility{Eligible: true})
}

func (w *idleRigTaskWork) launchWordLocked(issue, attempt string, number uint64, task string, headers http.Header) (int, string) {
	key := issue + "/" + attempt
	of := w.attempts[key]
	at := slices.IndexFunc(w.held[issue], func(given idleRigTaskGiven) bool { return given.key == of })
	if task == "" || of != task || at < 0 {
		return http.StatusNotFound, fmt.Sprintf("the attempt %s of %s is no attempt of a %q task the fake holds", attempt, issue, task)
	}
	given, rows := w.held[issue][at], w.launches[key]
	latest := -1
	for i := range rows {
		if latest < 0 || rows[i].Number > rows[latest].Number {
			latest = i
		}
	}
	switch {
	case given.attempt != attempt || w.slots[issue+"/"+task].closed:
		return http.StatusConflict, fmt.Sprintf("the attempt %s is not the current attempt of an open release of the %s task", attempt, task)
	case latest < 0 || rows[latest].Number != number || rows[latest].Retired || rows[latest].ScopeEndedAt != nil:
		return http.StatusConflict, fmt.Sprintf("launch %d is not the latest live launch of the attempt %s", number, attempt)
	}
	row := rows[latest]
	session, team, binding := headers.Get("X-Dispatch-Task-Session"), headers.Get("X-Dispatch-Task-Team"), headers.Get("X-Dispatch-Task-Binding")
	switch {
	case session == "" && team == "" && binding == "":
		if row.Session == "" {
			return http.StatusForbidden, fmt.Sprintf("launch %d has no bound worker to read it", number)
		}
	case team != given.team || session == "" || session != row.Session || binding == "" || binding != row.BindingID:
		return http.StatusForbidden, fmt.Sprintf("the read proves the team run %q, the session %q and the binding %q; launch %d is the team run %q's, bound as %q for the session %q",
			team, session, binding, number, given.team, row.BindingID, row.Session)
	}
	return 0, ""
}

// recordExecution records what the daemon observed of one launch, as Dispatch's execution route
// does. The daemon names the launch's binding and its attempt's team run, and adds a model, an end
// time or scope evidence. Each observation stands once: the same one again is a replay, and another
// is refused. The answer echoes scope evidence at PostgreSQL's microsecond precision, and an
// observation that changes the launch appends a workflow.task.changed event to the issue's history.
func (w *idleRigTaskWork) recordExecution(issue, attempt string, number uint64, rw http.ResponseWriter, req *http.Request) {
	var observed report.LaunchExecution
	if err := json.NewDecoder(req.Body).Decode(&observed); err != nil {
		w.t.Errorf("decode the execution of launch %d of the attempt %s of %s: %v", number, attempt, issue, err)
		w.refuse(rw, req, http.StatusBadRequest, err.Error())
		return
	}
	if refused := taskFakeExecutionInput(observed); refused != "" {
		w.refuse(rw, req, http.StatusBadRequest, refused)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	status, refused, changed := w.observeLocked(issue, attempt, number, observed)
	if refused != "" {
		w.refuse(rw, req, status, refused)
		return
	}
	if changed {
		w.rig.board.taskChanged(issue, w.attempts[issue+"/"+attempt], "legion-launch-execution")
	}
	receipt := report.LaunchExecutionReceipt{}
	if proof := observed.ScopeEnd; proof != nil {
		echo := *proof
		echo.At = echo.At.UTC().Truncate(time.Microsecond)
		receipt.ScopeEnd = &echo
	}
	w.answer(rw, req, receipt)
}

func (w *idleRigTaskWork) observeLocked(issue, attempt string, number uint64, observed report.LaunchExecution) (int, string, bool) {
	rows := w.launches[issue+"/"+attempt]
	at := slices.IndexFunc(rows, func(row dispatch.WorkflowLaunch) bool { return row.Number == number })
	if at < 0 {
		return http.StatusNotFound, fmt.Sprintf("attempt %s of %s holds no launch %d", attempt, issue, number), false
	}
	row, team := rows[at], w.teams[issue+"/"+attempt]
	if given := slices.IndexFunc(w.held[issue], func(given idleRigTaskGiven) bool { return given.attempt == attempt }); team == "" && given >= 0 {
		team = w.held[issue][given].team
	}
	if observed.TeamRun != team || observed.BindingID != row.BindingID {
		return http.StatusConflict, fmt.Sprintf("the observation names the team run %q and the binding %q; launch %d of the attempt %s is the team run %q's, bound as %q",
			observed.TeamRun, observed.BindingID, number, attempt, team, row.BindingID), false
	}
	key := fmt.Sprintf("%s/%s/%d", issue, attempt, number)
	prior := w.executions[key]
	if proof := observed.ScopeEnd; proof != nil {
		if proof.Session != row.Session && (proof.Kind != report.TaskScopeStopped || proof.Session != "") {
			return http.StatusConflict, fmt.Sprintf("the scope evidence names the session %q; launch %d is bound for %q", proof.Session, number, row.Session), false
		}
		bound := *proof
		bound.At, bound.Session = bound.At.UTC().Truncate(time.Microsecond), row.Session
		if p := prior.scopeEnd; p != nil && (p.Kind != bound.Kind || p.Session != bound.Session || p.Generation != bound.Generation || !p.At.Equal(bound.At)) {
			return http.StatusConflict, fmt.Sprintf("launch %d holds the scope evidence %+v, not %+v", number, *p, bound), false
		}
		observed.ScopeEnd = &bound
	}
	if observed.EndedAt != nil {
		ended := observed.EndedAt.UTC().Truncate(time.Microsecond)
		observed.EndedAt = &ended
	}
	if observed.ExecutionModel != nil && prior.model != nil && *observed.ExecutionModel != *prior.model ||
		observed.EndedAt != nil && row.EndedAt != nil && !observed.EndedAt.Equal(*row.EndedAt) {
		return http.StatusConflict, fmt.Sprintf("launch %d holds other execution observations than %+v", number, observed), false
	}
	if (observed.ExecutionModel == nil || prior.model != nil) && (observed.EndedAt == nil || row.EndedAt != nil) &&
		(observed.ScopeEnd == nil || prior.scopeEnd != nil) {
		return 0, "", false
	}
	prior.model = cmp.Or(prior.model, observed.ExecutionModel)
	switch {
	case row.EndedAt != nil:
	case observed.EndedAt != nil:
		row.EndedAt = observed.EndedAt
	case observed.ScopeEnd != nil:
		row.EndedAt = &observed.ScopeEnd.At
	}
	if prior.scopeEnd == nil && observed.ScopeEnd != nil {
		prior.scopeEnd, row.ScopeEndedAt = observed.ScopeEnd, &observed.ScopeEnd.At
	}
	rows[at] = row
	if w.executions == nil {
		w.executions = map[string]idleRigTaskExecution{}
	}
	w.executions[key] = prior
	return 0, "", true
}

func (w *idleRigTaskWork) confirmLaunch(issue, attempt string, number uint64, rw http.ResponseWriter, req *http.Request) {
	var binding report.Binding
	if err := json.NewDecoder(req.Body).Decode(&binding); err != nil {
		w.t.Errorf("decode the launch binding of %s: %v", issue, err)
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	placement, refused := w.recordLaunch(issue, attempt, number, binding)
	if refused != "" {
		w.refuse(rw, req, http.StatusConflict, refused)
		return
	}
	w.answer(rw, req, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &placement})
}

func (w *idleRigTaskWork) recordLaunch(issue, attempt string, number uint64, binding report.Binding) (report.Placement, string) {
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
	if at < 0 {
		placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: liveRepo, Revision: binding.Revision}
		rows = append(rows, dispatch.WorkflowLaunch{Number: number, Session: binding.Session, Agent: binding.AgentKey,
			BindingID: binding.BindingID, Placement: &placement, ReportWriteRoute: report.DurableWriteRoute})
		slices.SortFunc(rows, func(a, b dispatch.WorkflowLaunch) int { return cmp.Compare(a.Number, b.Number) })
		w.launches[key] = rows
		return placement, ""
	}
	row := rows[at]
	if refused := taskFakeRebindStale(row, binding); refused != "" {
		return report.Placement{}, refused
	}
	if row.BindingID != binding.BindingID || row.Session != "" && binding.Session != "" && row.Session != binding.Session ||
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
	result := req.URL.Query().Get("result")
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
	if refused := taskFakeCheckoutMismatchRefusal(row, result); refused != "" {
		w.refuse(rw, req, http.StatusConflict, refused)
		return
	}
	row.Retired, row.EndResult = true, result
	rows[at] = row
	w.answer(rw, req, report.Retirement{Result: result})
}

// idleRigWorkflowReads bounds the reads behind one workflow answer: a read starts again when the
// issue's history moves while it reads, as a custody change moves it.
const idleRigWorkflowReads = 100

// serveWorkflow answers the board's workflow of key with the tasks the rig gave it. Dispatch reads an
// issue's workflow in one repeatable-read transaction, so its revision and its tasks agree. Each
// custody change moves the issue's history under w.mu, so a read whose board revision did not move
// from before the board's answer until w.mu is held folds the tasks of that revision.
func (w *idleRigTaskWork) serveWorkflow(key string, rw http.ResponseWriter, req *http.Request) {
	for range idleRigWorkflowReads {
		before := w.rig.board.revisionOf(key)
		answered := httptest.NewRecorder()
		w.rig.board.ServeHTTP(answered, req)
		if answered.Code != http.StatusOK {
			maps.Copy(rw.Header(), answered.Header())
			w.writeRaw(rw, req, answered.Code, answered.Body.Bytes())
			return
		}
		var snapshot dispatch.WorkflowSnapshot
		if err := json.Unmarshal(answered.Body.Bytes(), &snapshot); err != nil {
			w.t.Errorf("read the workflow of %s the board answered: %v", key, err)
			http.Error(rw, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.mu.Lock()
		if w.rig.board.revisionOf(key) != before {
			w.mu.Unlock()
			continue
		}
		folded := w.foldTasksLocked(key, &snapshot)
		w.mu.Unlock()
		maps.Copy(rw.Header(), answered.Header())
		if !w.answer(rw, req, snapshot) {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		for _, attempt := range folded {
			w.folds[key+"/"+attempt]++
		}
		return
	}
	w.fail("the history of %s moved under each of %d reads of its workflow", key, idleRigWorkflowReads)
	http.Error(rw, "unavailable", http.StatusServiceUnavailable)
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
		held := dispatch.WorkflowTaskSlot{ID: task.key, Key: task.key, Attempt: task.attempt, ReadinessRevision: task.revision,
			ReleaseID: slot.releaseID, ClosedAt: slot.closedAt}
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
			snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: task.attempt, Task: task.key,
				TaskKey: task.key, Definition: task.definition, TeamRun: task.team, TeamProject: w.project,
				PlanID: plan.ID, Current: true, Launches: slices.Clone(w.launches[key+"/"+task.attempt])})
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
	w.held[issue] = append(w.held[issue], idleRigTaskGiven{key: task, attempt: attempt, team: take.TeamRun, revision: revision,
		definition: dispatch.WorkflowTask{ID: task, Role: string(role), Type: "implementation", Agent: agent}})
	w.setTeamLocked(issue, attempt, take.TeamRun)
	w.runs["/api/v2/issues/"+issue+"/runs/"+attempt+"/launches/"] = issue
	w.attempts[issue+"/"+attempt] = task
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

// tookItsDelivery answers whether a claim's pending delivery, if it has one, is the delivery of a task
// launch that the store holds for it, by the delivery's own ID, and the claim works or waits for it.
func (r *idleWakeRig) tookItsDelivery() func(api.OperatorClaim) bool {
	r.t.Helper()
	held := map[string]string{}
	rows, err := r.pool.Query(context.Background(), `select claim_token, delivery_id from pending_task_deliveries where task_launch is not null`)
	if err != nil {
		r.t.Fatalf("read the claims holding the delivery of a task launch: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var token, delivery string
		if err := rows.Scan(&token, &delivery); err != nil {
			r.t.Fatalf("read the claims holding the delivery of a task launch: %v", err)
		}
		held[token] = delivery
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the claims holding the delivery of a task launch: %v", err)
	}
	return func(c api.OperatorClaim) bool {
		return c.Pending == nil || c.Pending.ID != "" && held[string(c.Token)] == c.Pending.ID &&
			(idleRigWorking(c) || claimHeldIn(c, supervise.StateIdle, nil) ||
				c.State == string(api.ClaimQueued) && c.Locator == nil)
	}
}
