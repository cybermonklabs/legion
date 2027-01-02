package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	taskModelSource = "SOURCE-11"
	taskModelTask   = "build"
)

var taskModelLaunch = claim.TaskLaunch{Issue: taskModelSource, Task: taskModelTask, Attempt: custodyTestAttempt, Launch: 1}

// taskModelRig holds one executing team whose workers run an outside task: the new daemon's task
// launch record (task_agent_launches) and its Dispatch observation (task_launch_execution) are the
// only places a task worker's model is kept.
type taskModelRig struct {
	t     *testing.T
	st    *store.Store
	r     *issueRig
	epoch uint64
	team  string
}

type taskModelWorker struct {
	token   claim.Token
	session string
	key     claim.TaskLaunch
	launch  store.SavedTaskLaunch
}

func newTaskModelRig(t *testing.T) *taskModelRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = configuredExecutionSpecs{}
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	clock := &heldClock{}
	r.sup.deps.Clock = clock
	r.rt.Now = func() time.Time { return clock.Now().Add(-time.Millisecond) }
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	team, err := st.ReserveTaskTake(ctx, custodyTestIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	basis, err := json.Marshal(dispatch.TaskTake{TeamIssue: custodyTestIssue,
		Capability: &dispatch.TaskCapability{Repository: "owner/repository", Role: "implementer"}})
	if err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveOutsideTaskTake(ctx, custodyTestIssue, team.TeamRun, taskModelSource, taskModelTask, 7, string(basis))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	return &taskModelRig{t: t, st: st, r: r, epoch: life.Epoch, team: team.TeamRun}
}

// working returns a worker whose bound launch carries its session and process, in an open turn.
func (m *taskModelRig) working(name string, key claim.TaskLaunch) taskModelWorker {
	t := m.t
	t.Helper()
	ctx := t.Context()
	worker, machine, _ := readyExecutionWorker(t, m.r, m.epoch, name)
	c := machine.Claim()
	launch, err := m.st.ReserveTaskLaunch(ctx, key, m.team, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.st.RecordTaskSession(ctx, launch, c.Session); err != nil {
		t.Fatal(err)
	}
	if err := m.st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	return taskModelWorker{token: worker, session: c.Session, key: key, launch: launch}
}

func (m *taskModelRig) turnEnds(w taskModelWorker, number uint64, model string) bool {
	m.t.Helper()
	return turnEndsOn(m.t, m.st, w.token, w.session, number, model, w.launch)
}

func (m *taskModelRig) queuedExecutions() []record.TaskLaunchExecution {
	m.t.Helper()
	rows, err := m.st.Pool().Query(m.t.Context(), `select payload from outbox where kind = $1 order by id`, taskExecutionKind)
	if err != nil {
		m.t.Fatal(err)
	}
	defer rows.Close()
	var queued []record.TaskLaunchExecution
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			m.t.Fatal(err)
		}
		var value record.TaskLaunchExecution
		if err := json.Unmarshal(payload, &value); err != nil {
			m.t.Fatalf("decode a queued launch execution %s: %v", payload, err)
		}
		queued = append(queued, value)
	}
	if err := rows.Err(); err != nil {
		m.t.Fatal(err)
	}
	return queued
}

// assertCountedOnce asserts the launch row keeps model and the outbox holds exactly one
// observation, for this launch, binding and team, that carries model and no end.
func (m *taskModelRig) assertCountedOnce(w taskModelWorker, model string) {
	m.t.Helper()
	var stored *string
	if err := m.st.Pool().QueryRow(m.t.Context(), `select execution_model from task_agent_launches where binding_id = $1::uuid`,
		w.launch.BindingID).Scan(&stored); err != nil {
		m.t.Fatal(err)
	}
	if stored == nil || *stored != model {
		m.t.Fatalf("launch %s/%d keeps model %v, want %q", w.key.Attempt, w.key.Launch, stored, model)
	}
	queued := m.queuedExecutions()
	if len(queued) != 1 {
		m.t.Fatalf("the outbox holds %d launch observations %+v, want exactly one", len(queued), queued)
	}
	got := queued[0]
	if got.SourceIssue != w.key.Issue || got.Attempt != w.key.Attempt || got.Launch != w.key.Launch ||
		got.Execution.BindingID != w.launch.BindingID || got.Execution.TeamRun != m.team ||
		got.Execution.ExecutionModel == nil || *got.Execution.ExecutionModel != model || got.Execution.EndedAt != nil {
		m.t.Fatalf("queued observation %+v, want launch %s/%s/%d, binding %s, team %s, model %q and no end",
			got, w.key.Issue, w.key.Attempt, w.key.Launch, w.launch.BindingID, m.team, model)
	}
}

func (m *taskModelRig) executionPath(key claim.TaskLaunch) string {
	return fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d/execution", key.Issue, key.Attempt, key.Launch)
}

func (m *taskModelRig) sender(url string, now time.Time) *outbox {
	return &outbox{pool: m.st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", project: "legion",
		log: quietLogger(), now: func() time.Time { return now }, dispatch: dispatch.New(url, http.DefaultTransport)}
}

func (m *taskModelRig) drain(sender *outbox) {
	m.t.Helper()
	if drained, _ := sender.drain(m.t.Context(), custodyTestIssue, []record.OutboxKind{taskExecutionKind}); !drained {
		m.t.Fatal("the executing team's lane could not drain its due observations")
	}
}

// executionDispatch answers launch execution PUTs as Dispatch does: RUN_REPORT_NOT_FOUND until the
// launch is confirmed there, then success. It keeps every request it refused and accepted.
type executionDispatch struct {
	mu        sync.Mutex
	confirmed bool
	refused   []executionRequest
	accepted  []executionRequest
}

func (d *executionDispatch) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	var proof report.LaunchExecution
	if req.Method != http.MethodPut || json.NewDecoder(req.Body).Decode(&proof) != nil {
		http.Error(w, "invalid launch execution request", http.StatusBadRequest)
		return
	}
	seen := executionRequest{Path: req.URL.Path, Binding: proof.BindingID, Team: proof.TeamRun}
	if proof.ExecutionModel != nil {
		seen.Model = *proof.ExecutionModel
	}
	if proof.ScopeEnd != nil {
		seen.Scope = *proof.ScopeEnd
		seen.Scope.At = seen.Scope.At.UTC()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.confirmed {
		d.refused = append(d.refused, seen)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"RUN_REPORT_NOT_FOUND","error":"this issue and run hold no matching launch or report receipt"}`))
		return
	}
	d.accepted = append(d.accepted, seen)
	w.WriteHeader(http.StatusOK)
}

func (d *executionDispatch) seen() (refused, accepted []executionRequest) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.refused), slices.Clone(d.accepted)
}

func (d *executionDispatch) confirm() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.confirmed = true
}

// The model of a launch counts once. The first turn that worked on the launch records its model. The launcher
// sends the end of a turn again until the daemon answers, so the same end comes twice, and the later turns of
// the launch name other models. Each leaves the one observation and the launch row as they were, and Dispatch
// receives that one observation.
func TestTheModelOfATaskLaunchCountsOnce(t *testing.T) {
	t.Parallel()
	m := newTaskModelRig(t)
	w := m.working("replayed-worker", taskModelLaunch)

	if !m.turnEnds(w, 1, "observed/first-turn") {
		t.Fatal("the store did not save the first end of the turn")
	}
	m.assertCountedOnce(w, "observed/first-turn")
	for _, model := range []string{"observed/first-turn", "observed/replayed-after-restart"} {
		if m.turnEnds(w, 1, model) {
			t.Fatalf("the store saved the end of turn 1 again, with model %q", model)
		}
		m.assertCountedOnce(w, "observed/first-turn")
	}
	m.turnEnds(w, 2, "observed/second-turn")
	m.assertCountedOnce(w, "observed/first-turn")

	board := &executionDispatch{confirmed: true}
	server := httptest.NewServer(board)
	t.Cleanup(server.Close)
	m.drain(m.sender(server.URL, time.Now().UTC().Add(time.Hour)))
	assertExecutionCount(t, m.st, 0)
	refused, accepted := board.seen()
	want := executionRequest{Path: m.executionPath(w.key), Binding: w.launch.BindingID, Team: m.team, Model: "observed/first-turn"}
	if len(refused) != 0 || !slices.Equal(accepted, []executionRequest{want}) {
		t.Fatalf("Dispatch refused %+v and accepted %+v; want exactly %+v", refused, accepted, want)
	}
}

// A launch Dispatch confirms after its worker's model was observed still gets that model: the
// observation queued before the confirmation is refused as RUN_REPORT_NOT_FOUND, stays queued, and
// lands once the launch is there. It is the same observation both times.
func TestATaskModelObservedBeforeDispatchConfirmsTheLaunchStillLands(t *testing.T) {
	t.Parallel()
	m := newTaskModelRig(t)
	w := m.working("late-launch-worker", taskModelLaunch)
	m.turnEnds(w, 1, "observed/late-launch")
	m.assertCountedOnce(w, "observed/late-launch")

	board := &executionDispatch{}
	server := httptest.NewServer(board)
	t.Cleanup(server.Close)
	now := time.Now().UTC().Add(time.Hour)
	m.drain(m.sender(server.URL, now))
	assertExecutionCount(t, m.st, 1)
	want := executionRequest{Path: m.executionPath(w.key), Binding: w.launch.BindingID, Team: m.team, Model: "observed/late-launch"}
	refused, accepted := board.seen()
	if !slices.Equal(refused, []executionRequest{want}) || len(accepted) != 0 {
		t.Fatalf("before the confirmation Dispatch refused %+v and accepted %+v; want one refusal of %+v", refused, accepted, want)
	}

	board.confirm()
	m.drain(m.sender(server.URL, now.Add(time.Hour)))
	assertExecutionCount(t, m.st, 0)
	refused, accepted = board.seen()
	if !slices.Equal(refused, []executionRequest{want}) || !slices.Equal(accepted, []executionRequest{want}) {
		t.Fatalf("after the confirmation Dispatch refused %+v and accepted %+v; want the same observation %+v accepted once", refused, accepted, want)
	}
}
