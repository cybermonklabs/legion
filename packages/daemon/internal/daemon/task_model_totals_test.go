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
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
	machine *supervise.Machine
	conn    *fake.Conn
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

// working returns a worker whose bound launch carries its session and process, with the launch's
// delivery in an open turn: the point where the supervisor records the first model it answers with.
func (m *taskModelRig) working(name string, key claim.TaskLaunch) taskModelWorker {
	t := m.t
	t.Helper()
	ctx := t.Context()
	worker, machine, conn := readyExecutionWorker(t, m.r, m.epoch, name)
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
	if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: worker, ID: launch.BindingID, Task: "Run the bound task.",
		TaskLaunch: &key, TaskLaunchProof: launch.TaskLaunchProof}); err != nil {
		t.Fatal(err)
	}
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: worker, DeliveryID: launch.BindingID}); err != nil {
		t.Fatal(err)
	}
	return taskModelWorker{token: worker, machine: machine, conn: conn, key: key, launch: launch}
}

func (m *taskModelRig) answer(w taskModelWorker, model string) {
	m.t.Helper()
	executionAnswer(m.t, w.machine, w.token, w.machine.Claim().Generation, w.conn.Sequence(), model)
}

// replayAnswer writes the model observation a supervisor makes for this exact launch, as a
// restarted daemon writes it again: supervise.Delivery.ObservedTaskModel is not stored, so the
// launch row's own guard is all that stands between a replay and a second count.
func (m *taskModelRig) replayAnswer(w taskModelWorker, model string) {
	m.t.Helper()
	c := w.machine.Claim()
	if c.Locator == nil {
		m.t.Fatalf("worker %s holds no process to replay an answer from", w.token)
	}
	c.TaskModelAnswer = &supervise.TaskModelAnswer{TaskLaunch: w.key, TaskLaunchProof: w.launch.TaskLaunchProof,
		Session: c.Session, Generation: c.Generation, Incarnation: c.Locator.Incarnation, Model: model}
	if _, err := m.st.PutClaim(m.t.Context(), c); err != nil {
		m.t.Fatalf("replay the model answer of %s: %v", w.token, err)
	}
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
	return fmt.Sprintf("/api/internal/issues/%s/runs/%s/launches/%d/execution", key.Issue, key.Attempt, key.Launch)
}

func (m *taskModelRig) sender(url string, now time.Time) *outbox {
	return &outbox{pool: m.st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", project: "legion",
		log: quietLogger(), now: func() time.Time { return now }, dispatch: dispatch.New(url, api.DaemonAPIVersion(), http.DefaultTransport)}
}

func (m *taskModelRig) drain(sender *outbox) {
	m.t.Helper()
	if drained, _ := sender.drain(m.t.Context(), custodyTestIssue, []record.OutboxKind{taskExecutionKind}); !drained {
		m.t.Fatal("the executing team's lane could not drain its due observations")
	}
}

// executionDispatch answers launch execution PUTs as Dispatch does: 404 and the code of refusal until
// the launch is confirmed there, then success. It keeps every request it refused and accepted.
type executionDispatch struct {
	mu        sync.Mutex
	confirmed bool
	refusal   string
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
		answerRefusal(w, http.StatusNotFound, d.refusal, "the observation reaches no launch")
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

// A fact on an issue whose task worker is blocked does not wait on that worker's shim: the fact
// path reads the totals of the issue's step agents only, and a worker holding a task launch and no
// open step run is not one of them. The blocked worker's model comes from its own answer through
// the task launch record, once, and is not lost to the fact that skipped it.
func TestABlockedTaskWorkerIsNotReadByAFactAndItsModelCountsOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := newTaskModelRig(t)
	blocked := m.working("blocked-worker", taskModelLaunch)

	planner, err := claim.AgentToken(m.r.project, custodyTestIssue, claim.Agent("step-planner"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := createPinnedForTest(t, m.r.sup, ctx, supervise.Claim{Token: planner, Project: m.r.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, Role: claim.RolePlanner, State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	// A worker that holds a task launch and still holds an open step run keeps its fact-time read:
	// the step run's end needs it.
	stepping, _, _ := readyExecutionWorker(t, m.r, m.epoch, "stepping-worker")
	if _, err := m.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: taskModelSource, Task: "review",
		Attempt: "6f0d43a5-3c1e-4e5b-9a57-2f1d0c8b7e41", Launch: 1}, m.team, stepping); err != nil {
		t.Fatal(err)
	}
	if _, err := m.st.Pool().Exec(ctx, `insert into step_starts (issue, task, kind, attempt.place, attempt.starts, claim, run, generation, role, entry, branch)
		values ($1, 'build', 'step', 1, 1, $2, 'open', 1, 'implementer', 13, 'legion/LEGION-209')`, custodyTestIssue, stepping); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var asked [][]claim.Token
	read := func(_ string, discover workflow.FactAgents) *workflow.FactTotals {
		agents, err := discover(ctx)
		if err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		asked = append(asked, slices.Sorted(slices.Values(agents)))
		mu.Unlock()
		if slices.Contains(agents, blocked.token) {
			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
		return nil
	}
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", ReadTotals: read}, quietLogger(), workflowtest.Core)
	fact := intake.DispatchIssue{Key: custodyTestIssue, Title: "Build the fixture again"}
	engine.ReadFact(ctx, m.st.Pool(), fact)
	m.answer(blocked, "observed/blocked-worker")
	m.answer(blocked, "observed/after-the-block")
	engine.ReadFact(ctx, m.st.Pool(), fact)

	want := slices.Sorted(slices.Values([]claim.Token{planner, stepping}))
	mu.Lock()
	got := slices.Clone(asked)
	mu.Unlock()
	if len(got) != 2 || !slices.Equal(got[0], want) || !slices.Equal(got[1], want) {
		t.Fatalf("the facts read the totals of %v; want %v for each fact, and never the task worker %s", got, want, blocked.token)
	}
	m.assertCountedOnce(blocked, "observed/blocked-worker")
}

// A replayed model observation counts once. The first write is the control: the hand-made answer
// is the write the supervisor makes, so it records on a launch with no model. The exact replay, a
// replay naming another model, and a restarted machine's own answer (it holds no
// ObservedTaskModel for the launch) each leave the one observation and the launch row as they were,
// and Dispatch receives that one observation.
func TestAReplayedTaskModelAnswerCountsOnce(t *testing.T) {
	t.Parallel()
	m := newTaskModelRig(t)
	w := m.working("replayed-worker", taskModelLaunch)

	m.replayAnswer(w, "observed/first-answer")
	m.assertCountedOnce(w, "observed/first-answer")
	m.replayAnswer(w, "observed/first-answer")
	m.assertCountedOnce(w, "observed/first-answer")
	m.replayAnswer(w, "observed/replayed-after-restart")
	m.assertCountedOnce(w, "observed/first-answer")
	m.answer(w, "observed/restarted-machine")
	m.answer(w, "observed/restarted-machine-again")
	m.assertCountedOnce(w, "observed/first-answer")

	board := &executionDispatch{confirmed: true}
	server := httptest.NewServer(board)
	t.Cleanup(server.Close)
	m.drain(m.sender(server.URL, time.Now().UTC().Add(time.Hour)))
	assertExecutionCount(t, m.st, 0)
	refused, accepted := board.seen()
	want := executionRequest{Path: m.executionPath(w.key), Binding: w.launch.BindingID, Team: m.team, Model: "observed/first-answer"}
	if len(refused) != 0 || !slices.Equal(accepted, []executionRequest{want}) {
		t.Fatalf("Dispatch refused %+v and accepted %+v; want exactly %+v", refused, accepted, want)
	}
}

// A launch Dispatch confirms after its worker's model was observed still gets that model: the
// observation queued before the confirmation is refused as RUN_REPORT_NOT_FOUND, stays queued, and
// lands once the launch is there. It is the same observation both times. A Dispatch that does not
// serve the call keeps the observation queued in the same way.
func TestATaskModelObservedBeforeDispatchConfirmsTheLaunchStillLands(t *testing.T) {
	t.Parallel()
	for _, refusal := range []string{"RUN_REPORT_NOT_FOUND", "NO_ROUTE"} {
		t.Run(refusal, func(t *testing.T) {
			t.Parallel()
			m := newTaskModelRig(t)
			w := m.working("late-launch-worker", taskModelLaunch)
			m.answer(w, "observed/late-launch")
			m.assertCountedOnce(w, "observed/late-launch")

			board := &executionDispatch{refusal: refusal}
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
		})
	}
}
