package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	mu       sync.Mutex
	held     map[string][]idleRigTaskGiven
	runs     map[string]string
	folds    map[string]int
	launches map[string][]dispatch.WorkflowLaunch
}

type idleRigTaskGiven struct {
	key, attempt, team string
	revision           int64
	definition         dispatch.WorkflowTask
}

func newIdleRigTaskWork(r *idleWakeRig) *idleRigTaskWork {
	r.t.Helper()
	work := &idleRigTaskWork{rig: r, held: map[string][]idleRigTaskGiven{}, runs: map[string]string{}, folds: map[string]int{},
		launches: map[string][]dispatch.WorkflowLaunch{}}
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

// launchesOf answers the launches the rig confirmed for the attempt, as Dispatch's workflow names
// every launch of an attempt it confirmed, with the binding and the placement it gave each one.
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

// foldsOf counts the workflow reads the rig answered for the issue with that attempt in its task slot.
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
		rw.WriteHeader(http.StatusNoContent)
	case ours && !execution && req.Method == http.MethodGet:
		writeOutsideTaskTestJSON(w.rig.t, rw, map[string]any{"eligible": true})
	case ours && !execution && req.Method == http.MethodPut:
		w.confirmLaunch(issue, attempt, number, rw, req)
	case ours && !execution && req.Method == http.MethodDelete:
		w.retireLaunch(issue, attempt, number, rw, req)
	case req.Method == http.MethodGet && key != "" && req.URL.Path == "/api/v2/issues/"+key+"/workflow" && len(w.givenTo(key)) != 0:
		w.serveWorkflow(key, rw, req)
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
	t := w.rig.t
	t.Helper()
	after, err := strconv.ParseInt(cmp.Or(req.URL.Query().Get("after"), "0"), 10, 64)
	limit, limitErr := strconv.Atoi(cmp.Or(req.URL.Query().Get("limit"), strconv.Itoa(liveEventPage)))
	if err != nil || after < 0 || limitErr != nil || limit < 1 || limit > liveEventPage {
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
	body, project := board.issueBody(key), board.project
	board.mu.Unlock()
	at := time.Now().UTC().Format(time.RFC3339Nano)
	page := []json.RawMessage{}
	for seq := after + 1; seq <= through && len(page) < limit; seq++ {
		if raw, stored := held[seq]; stored {
			page = append(page, raw)
			continue
		}
		filler := issueUpdatedEvent(project, key, int(seq), priorityBody(maps.Clone(body), int(seq), at), at)
		filler["id"] = idleRigFillerEvents + seq
		raw, err := json.Marshal(filler)
		if err != nil {
			t.Errorf("encode the filler event of %s at %d: %v", key, seq, err)
			http.Error(rw, "unavailable", http.StatusServiceUnavailable)
			return
		}
		page = append(page, raw)
	}
	writeOutsideTaskTestJSON(t, rw, page)
}

const idleRigFillerEvents = 9_000_000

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
		ReleaseID string `json:"release_id"`
	}
	if err := json.NewDecoder(req.Body).Decode(&asked); err != nil {
		w.rig.t.Errorf("decode the %s of the release of the %s task of %s: %v", operation, task, key, err)
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	answer := dispatch.TaskRelease{Task: task, ReleaseID: cmp.Or(asked.ReleaseID, uuid.NewString()), Launches: []dispatch.TaskLaunchEnd{}}
	if operation == "close" {
		at := time.Now().UTC()
		answer.ClosedAt = &at
	}
	writeOutsideTaskTestJSON(w.rig.t, rw, answer)
}

func (w *idleRigTaskWork) confirmLaunch(issue, attempt string, number uint64, rw http.ResponseWriter, req *http.Request) {
	var binding report.Binding
	if err := json.NewDecoder(req.Body).Decode(&binding); err != nil {
		w.rig.t.Errorf("decode the launch binding of %s: %v", issue, err)
		rw.WriteHeader(http.StatusBadRequest)
		return
	}
	placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: liveRepo}
	w.recordLaunch(issue, attempt, number, binding, placement)
	writeOutsideTaskTestJSON(w.rig.t, rw, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &placement})
}

func (w *idleRigTaskWork) recordLaunch(issue, attempt string, number uint64, binding report.Binding, placement report.Placement) {
	w.mu.Lock()
	defer w.mu.Unlock()
	key := issue + "/" + attempt
	rows := w.launches[key]
	at := slices.IndexFunc(rows, func(row dispatch.WorkflowLaunch) bool { return row.Number == number })
	row := dispatch.WorkflowLaunch{Number: number}
	if at >= 0 {
		row = rows[at]
	}
	row.Session = cmp.Or(binding.Session, row.Session)
	row.Agent = cmp.Or(binding.AgentKey, row.Agent)
	row.BindingID = cmp.Or(binding.BindingID, row.BindingID)
	row.Placement = &placement
	row.ReportWriteRoute = report.DurableWriteRoute
	if at >= 0 {
		rows[at] = row
	} else {
		rows = append(rows, row)
		slices.SortFunc(rows, func(a, b dispatch.WorkflowLaunch) int { return cmp.Compare(a.Number, b.Number) })
	}
	w.launches[key] = rows
}

func (w *idleRigTaskWork) retireLaunch(issue, attempt string, number uint64, rw http.ResponseWriter, req *http.Request) {
	result := req.URL.Query().Get("result")
	ended := time.Now().UTC()
	w.mu.Lock()
	rows := w.launches[issue+"/"+attempt]
	for i, row := range rows {
		if row.Number != number {
			continue
		}
		row.Retired, row.EndResult = true, result
		if row.EndedAt == nil {
			row.EndedAt = &ended
		}
		rows[i] = row
	}
	w.mu.Unlock()
	writeOutsideTaskTestJSON(w.rig.t, rw, report.Retirement{Result: result, Retired: true})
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
		w.rig.t.Errorf("read the workflow of %s the board answered: %v", key, err)
		http.Error(rw, "unavailable", http.StatusServiceUnavailable)
		return
	}
	w.foldTasks(key, &snapshot)
	writeOutsideTaskTestJSON(w.rig.t, rw, snapshot)
}

func (w *idleRigTaskWork) foldTasks(key string, snapshot *dispatch.WorkflowSnapshot) {
	given := w.givenTo(key)
	if len(given) == 0 || !snapshot.Open || !slices.Contains(liveInFlight, snapshot.Status) {
		return
	}
	plan := dispatch.WorkflowPlan{ID: idleRigTaskPlanID(key), Generation: 1, Source: "owner"}
	for _, task := range given {
		plan.Tasks = append(plan.Tasks, task.definition)
	}
	for _, task := range given {
		snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: task.key, Key: task.key,
			TeamRun: task.team, Attempt: task.attempt, ReadinessRevision: task.revision, LaunchReady: true})
		snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: task.attempt, Task: task.key,
			TaskKey: task.key, Definition: task.definition, TeamRun: task.team, TeamProject: w.rig.cfg.Project,
			PlanID: plan.ID, Current: true, Launches: w.launchesOf(key, task.attempt)})
	}
	w.mu.Lock()
	for _, task := range given {
		w.folds[key+"/"+task.attempt]++
	}
	w.mu.Unlock()
	snapshot.Plan = &plan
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
}

// renew gives the issue's task of that role a new attempt at a newer revision, as Dispatch does when work
// arrives for a task that already ran, and returns the attempt it shows from then on.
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
		w.held[issue][i] = idleRigTaskGiven{key: task, attempt: attempt, team: take.TeamRun, revision: revision, definition: definition}
		w.runs["/api/v2/issues/"+issue+"/runs/"+attempt+"/launches/"] = issue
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
