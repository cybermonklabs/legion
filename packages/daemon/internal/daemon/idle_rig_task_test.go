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
	fillers  map[string]map[int64]idleRigFiller
}

type idleRigFiller struct {
	id  int64
	raw json.RawMessage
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
		takes: map[string]idleRigTaskTake{}}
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
	if filler := w.fillerAsked(key, req); filler != nil {
		w.answer(rw, req, []json.RawMessage{filler})
		return
	}
	switch {
	case ours && execution && req.Method == http.MethodPut:
		rw.WriteHeader(http.StatusNoContent)
	case ours && !execution && req.Method == http.MethodGet:
		w.answer(rw, req, map[string]any{"eligible": true})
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
	case req.Method == http.MethodGet && key != "" && req.URL.Path == "/api/v1/issues/"+key+"/events" &&
		req.URL.Query().Has("after") && len(w.givenTo(key)) != 0 && !w.rig.board.feeds(key):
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
	if err != nil || after < 0 || limitErr != nil || limit < 1 || limit > liveEventPage {
		http.Error(rw, "bad request", http.StatusBadRequest)
		return
	}
	w.mu.Lock()
	filled := maps.Clone(w.fillers[key])
	w.mu.Unlock()
	board := w.rig.board
	board.mu.Lock()
	through := board.lastSeq(key)
	held := map[int64]json.RawMessage{}
	for _, raw := range board.events[key] {
		held[liveEventSeq(t, key, raw)] = raw
	}
	ids := map[int64]int64{}
	for seq := after + 1; seq <= through && seq <= after+int64(limit); seq++ {
		if _, stored := held[seq]; !stored && filled[seq].raw == nil {
			ids[seq] = board.nextEventIDLocked()
		}
	}
	body, project := board.issueBody(key), board.project
	board.mu.Unlock()
	at := time.Now().UTC().Format(time.RFC3339Nano)
	made := map[int64]idleRigFiller{}
	for seq, id := range ids {
		filler := issueUpdatedEvent(project, key, int(seq), priorityBody(maps.Clone(body), int(seq), at), at)
		filler["id"] = id
		raw, err := json.Marshal(filler)
		if err != nil {
			t.Errorf("encode the filler event of %s at %d: %v", key, seq, err)
			http.Error(rw, "unavailable", http.StatusServiceUnavailable)
			return
		}
		made[seq] = idleRigFiller{id: id, raw: raw}
	}
	w.mu.Lock()
	if w.fillers == nil {
		w.fillers = map[string]map[int64]idleRigFiller{}
	}
	if w.fillers[key] == nil {
		w.fillers[key] = map[int64]idleRigFiller{}
	}
	for seq, filler := range made {
		if _, kept := w.fillers[key][seq]; !kept {
			w.fillers[key][seq] = filler
		}
	}
	filled = maps.Clone(w.fillers[key])
	w.mu.Unlock()
	page := []json.RawMessage{}
	for seq := after + 1; seq <= through && len(page) < limit; seq++ {
		if raw, stored := held[seq]; stored {
			page = append(page, raw)
			continue
		}
		page = append(page, filled[seq].raw)
	}
	w.answer(rw, req, page)
}

func (w *idleRigTaskWork) fillerAsked(key string, req *http.Request) json.RawMessage {
	ids := req.URL.Query()["ids"]
	if req.Method != http.MethodGet || key == "" || req.URL.Path != "/api/v1/issues/"+key+"/events" || len(ids) != 1 {
		return nil
	}
	id, err := strconv.ParseInt(ids[0], 10, 64)
	if err != nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, filler := range w.fillers[key] {
		if filler.id == id {
			return filler.raw
		}
	}
	return nil
}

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
	var asked struct {
		ReleaseID string                   `json:"release_id"`
		Ended     []dispatch.TaskLaunchEnd `json:"ended"`
	}
	if err := json.NewDecoder(req.Body).Decode(&asked); err != nil {
		w.t.Errorf("decode the %s of the release of the %s task of %s: %v", operation, task, key, err)
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	slot := w.slots[key+"/"+task]
	if operation == "close" {
		answer := dispatch.TaskRelease{Task: task, ReleaseID: slot.releaseID, Launches: w.unretiredOf(key, task, false), ScopeEndCensus: true}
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
	if refused := taskFakeOpenRefusal(slot, asked.ReleaseID, asked.Ended, w.unretiredOf(key, task, true)); refused != "" {
		w.refuse(rw, req, http.StatusConflict, refused)
		return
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
		w.custodyChanged(key, task)
	}
	w.answer(rw, req, dispatch.TaskRelease{Task: task, ReleaseID: slot.releaseID, Launches: []dispatch.TaskLaunchEnd{}})
}

func (w *idleRigTaskWork) custodyChanged(key, task string) {
	for i := range w.held[key] {
		if w.held[key][i].key == task {
			w.held[key][i].revision++
		}
	}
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
	w.mu.Lock()
	defer w.mu.Unlock()
	at := slices.IndexFunc(w.held[key], func(given idleRigTaskGiven) bool { return given.key == task })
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
	w.custodyChanged(key, task)
	w.runs["/api/v2/issues/"+key+"/runs/"+attempt+"/launches/"] = key
	w.attempts[key+"/"+attempt] = task
	w.takes[key+"/"+take.RequestID] = idleRigTaskTake{attempt: attempt, team: take.TeamRun, revision: take.ReadinessRevision}
	w.answer(rw, req, dispatch.TaskGrant{Task: task, Attempt: attempt, TeamRun: take.TeamRun})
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
	code := "RUN_REPORT_CONFLICT"
	if status == http.StatusNotFound {
		code = "RUN_REPORT_NOT_FOUND"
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
				TaskKey: task.key, Definition: task.definition, TeamRun: task.team, TeamProject: w.project,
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
	agent := string(role)
	if role == claim.RoleArchitect {
		agent = "owner"
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.held[issue] = append(w.held[issue], idleRigTaskGiven{key: task, attempt: attempt, team: take.TeamRun, revision: revision,
		definition: dispatch.WorkflowTask{ID: task, Role: string(role), Type: "implementation", Agent: agent}})
	w.runs["/api/v2/issues/"+issue+"/runs/"+attempt+"/launches/"] = issue
	w.attempts[issue+"/"+attempt] = task
}

func (w *idleRigTaskWork) renew(ctx context.Context, st *store.Store, issue string, role claim.Role, text string) string {
	t := w.rig.t
	t.Helper()
	board := w.rig.board
	board.mu.Lock()
	held := board.issues[issue]
	held.listedSeq = board.lastSeq(issue) + 1
	revision := held.listedSeq
	board.issues[issue] = held
	board.mu.Unlock()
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
