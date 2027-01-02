//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	liveCustodyCase        = "task-custody"
	liveCustodyStartBound  = 30 * time.Second
	liveCustodyLaunchBound = 20 * time.Second
)

var (
	liveCustodyConfirmationPath = regexp.MustCompile(`^/api/v2/issues/([^/]+)/runs/([^/]+)/launches/([0-9]+)$`)
	liveCustodyTakePath         = regexp.MustCompile(`^/api/v2/issues/([^/]+)/tasks/(.+)/take$`)
)

func liveCustodySelected(t *testing.T) {
	t.Helper()
	if os.Getenv(liveNATSURLEnv) == "" && !slices.Contains(strings.Split(os.Getenv("LEGION_E2E_COMPOSED_CASES"), ","), liveCustodyCase) {
		t.Skip("set LEGION_E2E_COMPOSED_CASES=task-custody, as the //packages/daemon/internal/daemon:composed_task_custody_*_test targets do")
	}
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		evidence := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if evidence == "" {
			evidence = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", evidence)
	}
}

type liveCustodyRig struct {
	*composedOutside
	gate          *liveCustodyGate
	execs         map[*personHandoverRig]*liveCustodyExecs
	queues        map[*personHandoverRig]*atomic.Pointer[taskIssueQueue]
	pool          *pgxpool.Pool
	first, second composedTeam
	counted       map[int]bool
}

func newLiveCustodyRig(t *testing.T, name string) *liveCustodyRig {
	t.Helper()
	return newLiveCustodyRigWith(t, name, nil)
}

func newLiveCustodyRigWith(t *testing.T, name string, prepare func(*composedOutside)) *liveCustodyRig {
	t.Helper()
	f := newComposedOutside(t, name)
	f.sourceApp(f.home, f.other)
	gate := newLiveCustodyGate(t, f.board.base)
	f.proxy.forward(gate.url)
	execs := map[*personHandoverRig]*liveCustodyExecs{f.home: newLiveCustodyExecs(t), f.other: newLiveCustodyExecs(t)}
	f.decorateRuntime = func(r *personHandoverRig, w *composedWorkerRuntime) runtime.Runtime {
		return &liveCustodyExecRuntime{composedWorkerRuntime: w, execs: execs[r]}
	}
	queues := map[*personHandoverRig]*atomic.Pointer[taskIssueQueue]{f.home: {}, f.other: {}}
	for r, queue := range queues {
		tune := r.tune
		r.tune = func(o *overrides) {
			if tune != nil {
				tune(o)
			}
			taskQueue := o.taskQueue
			o.taskQueue = func(q *taskIssueQueue) {
				if taskQueue != nil {
					taskQueue(q)
				}
				queue.Store(q)
			}
		}
	}
	pool, err := pgxpool.New(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if prepare != nil {
		prepare(f)
	}
	f.home.boot()
	f.other.boot()
	return &liveCustodyRig{
		composedOutside: f, gate: gate, execs: execs, queues: queues, pool: pool, counted: map[int]bool{},
		first:  f.team(f.other, "First team that wants the original task"),
		second: f.team(f.home, "Second team that wants the original task"),
	}
}

func (c *liveCustodyRig) openTask(title string) (scratchIssue, composedOutsideSlot) {
	c.t.Helper()
	source, open := c.openTasks(title, "work")
	return source, open[0]
}

func (c *liveCustodyRig) openTasks(title string, ids ...string) (scratchIssue, []composedOutsideSlot) {
	c.t.Helper()
	source := c.issue(c.home, title, "backlog", "")
	c.holdSpec(source)
	tasks := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		tasks = append(tasks, composedOutsideTask(id))
	}
	c.ownerPlan("plan-"+source.Key, source.Key, c.document(source.Key, ids...), 1, tasks...)
	c.home.approve(source.PrimaryArtifactID)
	view := c.workflow("open-"+source.Key, source.Key)
	open := make([]composedOutsideSlot, 0, len(ids))
	for _, id := range ids {
		slot := view.slot(c.t, id)
		if !slot.Ready || slot.Attempt != "" {
			c.t.Fatalf("the task %s of the backlogged %s is not open: %+v", id, source.Key, slot)
		}
		open = append(open, slot)
	}
	return source, open
}

func (c *liveCustodyRig) send(client *http.Client, label, method, path, key string, input any) (int, []byte, http.Header) {
	c.t.Helper()
	body, err := json.Marshal(input)
	if err != nil {
		c.t.Fatal(err)
	}
	base := c.origin
	if client == nil {
		base, client = c.board.base, &http.Client{Timeout: 30 * time.Second}
	}
	request, err := http.NewRequestWithContext(c.t.Context(), method, base+path, bytes.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	if base == c.board.base {
		signedInAsThePerson(request)
	}
	response, err := client.Do(request)
	if err != nil {
		c.t.Fatalf("%s %s %s: %v", label, method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	composedCapture(c.t, c.name+"-"+label+".json", map[string]any{"method": method, "path": path, "status": response.StatusCode, "body": string(answer)})
	return response.StatusCode, bytes.TrimSpace(answer), response.Header
}

func (c *liveCustodyRig) revoke(source scratchIssue) {
	c.t.Helper()
	status, answer := dispatchAnswerWith(c.t, c.board.base, http.MethodPost, "/api/v1/artifacts/"+source.PrimaryArtifactID+"/reviews",
		map[string]any{"state": "changes_requested", "reason": "Recheck the scope of the original task."}, signedInAsThePerson)
	if status != http.StatusCreated {
		c.t.Fatalf("request changes to the spec of %s = HTTP %d %s, want 201", source.Key, status, answer)
	}
}

type liveCustodyTake struct {
	status int
	body   []byte
	taken  api.TaskTakeResponse
	err    error
}

func (c *liveCustodyRig) daemonTake(team composedTeam, issue, task string) <-chan liveCustodyTake {
	c.t.Helper()
	architect, ok := team.rig.architects[team.issue]
	if !ok || architect.session == "" || architect.secret == "" {
		c.t.Fatalf("no authenticated architect of %s", team.issue)
	}
	body, err := json.Marshal(map[string]any{
		"grantId": sessionGrants(c.t, team.rig.d, architect.session, architect.secret, team.issue)(),
		"issue":   issue, "task": task,
	})
	if err != nil {
		c.t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(c.t.Context(), http.MethodPost, team.rig.d.base+"/legion/v1/tasks/take", bytes.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	client := team.rig.d.client
	answer := make(chan liveCustodyTake, 1)
	go func() {
		var got liveCustodyTake
		defer func() { answer <- got }()
		response, err := client.Do(request)
		if err != nil {
			got.err = err
			return
		}
		defer response.Body.Close()
		got.status = response.StatusCode
		body, err := io.ReadAll(response.Body)
		got.body, got.err = bytes.TrimSpace(body), err
		if got.err == nil && got.status == http.StatusOK {
			got.err = json.Unmarshal(got.body, &got.taken)
		}
	}()
	return answer
}

type liveCustodyTakeRecord struct {
	RequestID string
	TeamRun   string
	Attempt   string
	Readiness int64
}

type liveCustodyAttempt struct {
	ID       string
	TeamRun  string
	Launches []liveCustodyLaunch
}

type liveCustodyLaunch struct {
	Number     int64
	Readiness  int64
	BindingID  string
	Session    string
	Retired    bool
	Ended      bool
	ScopeEnded bool
}

type liveCustodyState struct {
	Attempt   string
	Closed    bool
	ReleaseID string
	Readiness int64
	Attempts  []liveCustodyAttempt
	Takes     []liveCustodyTakeRecord
}

func (c *liveCustodyRig) custody(issue, task string) liveCustodyState {
	c.t.Helper()
	ctx := c.t.Context()
	var state liveCustodyState
	if err := c.pool.QueryRow(ctx, `select coalesce(attempt::text, ''), closed_at is not null, coalesce(release_id::text, ''), readiness_revision
		from workflow_task_slots where issue_key = $1 and task_key = $2`, issue, task).
		Scan(&state.Attempt, &state.Closed, &state.ReleaseID, &state.Readiness); err != nil {
		c.t.Fatalf("read Dispatch's slot %s of %s: %v", task, issue, err)
	}
	rows, err := c.pool.Query(ctx, `select a.id::text, a.team_run::text from workflow_task_attempts a
		where a.issue_key = $1 and a.task_key = $2 order by a.id`, issue, task)
	if err != nil {
		c.t.Fatalf("read Dispatch's attempts of %s: %v", task, err)
	}
	for rows.Next() {
		var attempt liveCustodyAttempt
		if err := rows.Scan(&attempt.ID, &attempt.TeamRun); err != nil {
			c.t.Fatal(err)
		}
		state.Attempts = append(state.Attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		c.t.Fatal(err)
	}
	for i := range state.Attempts {
		launches, err := c.pool.Query(ctx, `select launch, coalesce(readiness_revision, 0), binding_id::text, coalesce(session, ''), retired, ended_at is not null, scope_end is not null
			from workflow_run_launches where issue_key = $1 and run_id = $2::uuid order by launch`, issue, state.Attempts[i].ID)
		if err != nil {
			c.t.Fatalf("read Dispatch's launches of %s: %v", state.Attempts[i].ID, err)
		}
		for launches.Next() {
			var launch liveCustodyLaunch
			if err := launches.Scan(&launch.Number, &launch.Readiness, &launch.BindingID, &launch.Session, &launch.Retired, &launch.Ended, &launch.ScopeEnded); err != nil {
				c.t.Fatal(err)
			}
			state.Attempts[i].Launches = append(state.Attempts[i].Launches, launch)
		}
		if err := launches.Err(); err != nil {
			c.t.Fatal(err)
		}
	}
	takes, err := c.pool.Query(ctx, `select request_id::text, team_run::text, coalesce(attempt::text, ''), readiness_revision
		from workflow_task_take_requests where issue_key = $1 and task_key = $2 order by request_id`, issue, task)
	if err != nil {
		c.t.Fatalf("read Dispatch's take records of %s: %v", task, err)
	}
	for takes.Next() {
		var take liveCustodyTakeRecord
		if err := takes.Scan(&take.RequestID, &take.TeamRun, &take.Attempt, &take.Readiness); err != nil {
			c.t.Fatal(err)
		}
		state.Takes = append(state.Takes, take)
	}
	if err := takes.Err(); err != nil {
		c.t.Fatal(err)
	}
	return state
}

func (s liveCustodyState) takeOf(request string) (liveCustodyTakeRecord, bool) {
	for _, take := range s.Takes {
		if take.RequestID == request {
			return take, true
		}
	}
	return liveCustodyTakeRecord{}, false
}

func (s liveCustodyState) attemptOf(id string) (liveCustodyAttempt, bool) {
	for _, attempt := range s.Attempts {
		if attempt.ID == id {
			return attempt, true
		}
	}
	return liveCustodyAttempt{}, false
}

func (c *liveCustodyRig) requireUnreleased(stage, issue, task string, state liveCustodyState, holder ...composedTeam) {
	c.t.Helper()
	if state.Closed || state.ReleaseID != "" {
		c.t.Errorf("%s: Dispatch shows a release of %s (closed %t, release %q), want none", stage, task, state.Closed, state.ReleaseID)
	}
	var history []string
	for _, attempt := range state.Attempts {
		history = append(history, attempt.TeamRun)
	}
	var want []string
	for _, team := range holder {
		want = append(want, team.run)
	}
	if !slices.Equal(history, want) {
		c.t.Errorf("%s: the custody history of %s holds the team runs %v, want %v (%+v)", stage, task, history, want, state)
	}
}

func (c *liveCustodyRig) taskExecs(r *personHandoverRig, issue string) []liveCustodyExec {
	var tasks []liveCustodyExec
	for _, started := range c.execs[r].all() {
		if started.Source == issue || started.Source == "" && started.Role != claim.RoleArchitect {
			tasks = append(tasks, started)
		}
	}
	return tasks
}

func (c *liveCustodyRig) sourceExecs(issue string) []liveCustodyExec {
	return append(c.taskExecs(c.first.rig, issue), c.taskExecs(c.second.rig, issue)...)
}

func (c *liveCustodyRig) newExecs(r *personHandoverRig, issue string) []liveCustodyExec {
	var fresh []liveCustodyExec
	for _, started := range c.taskExecs(r, issue) {
		if !c.counted[started.PID] {
			fresh = append(fresh, started)
		}
	}
	return fresh
}

func (c *liveCustodyRig) requireTeamWorkOnly(stage string, team composedTeam, issue string) {
	c.t.Helper()
	for _, started := range c.execs[team.rig].all() {
		switch {
		case started.Source == issue:
		case started.Source == "" && started.Role == claim.RoleArchitect && started.Executing == team.issue:
		case started.Source == team.issue && started.Executing == team.issue && started.Attempt != "":
		default:
			c.t.Errorf("%s: the daemon of %s started an unexpected process %s", stage, team.issue, started)
		}
	}
}

func liveCustodyTrace(execs []liveCustodyExec) string {
	if len(execs) == 0 {
		return "none"
	}
	var trace []string
	for _, started := range execs {
		trace = append(trace, started.String())
	}
	return strings.Join(trace, "; ")
}

func (c *liveCustodyRig) storedLaunch(r *personHandoverRig, issue, task, attempt string) (store.SavedTaskLaunch, bool) {
	c.t.Helper()
	built := c.streams[r]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	saved, found, err := launchStore.LatestTaskLaunch(c.t.Context(), issue, task, attempt)
	if err != nil {
		c.t.Fatal(err)
	}
	return saved, found
}

func (c *liveCustodyRig) grantLaunches(r *personHandoverRig, teamRun, issue, task string) []store.SavedTaskLaunch {
	c.t.Helper()
	built := c.streams[r]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	launches, err := launchStore.TaskGrantLaunches(c.t.Context(), issue, task, teamRun)
	if err != nil {
		c.t.Fatal(err)
	}
	return launches
}

func (c *liveCustodyRig) requireOneStart(stage string, starter, idle composedTeam, issue, attempt string, readiness int64) liveCustodyExec {
	c.t.Helper()
	testwait.Holds(liveCustodyLaunchBound, testwait.Poll, func() bool { return len(c.newExecs(starter.rig, issue)) != 0 })
	first := c.newExecs(starter.rig, issue)
	if len(first) == 0 {
		c.t.Fatalf("%s: the daemon of %s started %d task processes (%s), want exactly one of attempt %q of %s for team run %s at readiness %d or later",
			stage, starter.issue, len(first), liveCustodyTrace(first), attempt, issue, starter.run, readiness)
	}
	task := first[0].Task
	for _, started := range first {
		if started.Attempt == attempt {
			task = started.Task
		}
	}
	var saved store.SavedTaskLaunch
	var found bool
	var one liveCustodyExec
	bound := func() bool {
		saved, found = c.storedLaunch(starter.rig, issue, task, attempt)
		if !found || saved.TeamRun != starter.run || saved.ProcessLocator == nil {
			return false
		}
		for _, started := range c.newExecs(starter.rig, issue) {
			if saved.Claim == started.Claim && saved.ProcessGeneration == started.Generation &&
				composedProcessOf(*saved.ProcessLocator) == composedProcessOf(started.Locator) {
				one = started
				return true
			}
		}
		return false
	}
	if !testwait.Holds(liveCustodyLaunchBound, testwait.Poll, bound) {
		c.t.Fatalf("%s: the daemon of %s bound its launch %+v (found %t), want one of the started processes %s",
			stage, starter.issue, saved, found, liveCustodyTrace(c.newExecs(starter.rig, issue)))
	}
	c.settle(stage, issue)
	started, other := c.newExecs(starter.rig, issue), c.newExecs(idle.rig, issue)
	if len(started) != 1 || started[0].PID != one.PID || !one.boundTo(issue, attempt, starter) || one.Readiness < readiness {
		c.t.Fatalf("%s: the daemon of %s started %d task processes (%s), want exactly one of attempt %q of %s for team run %s at readiness %d or later",
			stage, starter.issue, len(started), liveCustodyTrace(started), attempt, issue, starter.run, readiness)
	}
	if len(other) != 0 {
		c.t.Fatalf("%s: the daemon of %s started %d task processes (%s), want none", stage, idle.issue, len(other), liveCustodyTrace(other))
	}
	if ticks, running, err := startTicks(one.PID); err != nil || !running || ticks != one.StartTicks {
		c.t.Fatalf("%s: pid %d has start tick %d (running %t, %v), want the started process %s", stage, one.PID, ticks, running, err, one)
	}
	state := c.custody(issue, one.Task)
	held, _ := state.attemptOf(attempt)
	launch, confirmed := held.launch(int64(saved.Launch))
	if state.Attempt != attempt || !confirmed || launch.Readiness < readiness || launch.Readiness < one.Readiness {
		c.t.Fatalf("%s: Dispatch holds %s as %+v, want attempt %s with the started process's launch %d confirmed at readiness %d or later",
			stage, issue, state, attempt, saved.Launch, max(readiness, one.Readiness))
	}
	c.requireTeamWorkOnly(stage, starter, issue)
	c.requireTeamWorkOnly(stage, idle, issue)
	c.counted[one.PID] = true
	c.t.Logf("%s: the daemon of %s started %s for launch %d confirmed at readiness %d; the daemon of %s started no task process",
		stage, starter.issue, one, saved.Launch, launch.Readiness, idle.issue)
	return one
}

func (a liveCustodyAttempt) launch(number int64) (liveCustodyLaunch, bool) {
	for _, launch := range a.Launches {
		if launch.Number == number {
			return launch, true
		}
	}
	return liveCustodyLaunch{}, false
}

func (c *liveCustodyRig) settle(stage, issue string) {
	c.t.Helper()
	var snapshot struct {
		Revision int64 `json:"revision"`
	}
	if err := json.Unmarshal(c.call("settle-"+issue, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK), &snapshot); err != nil {
		c.t.Fatal(err)
	}
	hint := intake.IssueHint{Issue: issue, Revision: snapshot.Revision, Reload: true}
	settled := make(chan error, len(c.queues))
	for r, queue := range c.queues {
		q := queue.Load()
		if q == nil {
			c.t.Fatalf("%s: the daemon of %s has no task queue", stage, r.cfg.Project)
		}
		testwait.WithinPolling(c.t, liveCustodyStartBound, testwait.Poll, stage+": the daemon of "+r.cfg.Project+" to take a reconcile of "+issue, func() bool {
			return q.offer(c.t.Context(), hint, func(err error) { settled <- err })
		})
	}
	for range c.queues {
		if err := testwait.ReceiveWithin(c.t, liveCustodyStartBound, stage+": both daemons to reconcile "+issue,
			"each daemon's work for the issue ends before the rig counts its processes", settled); err != nil {
			c.t.Logf("%s: a daemon's reconcile of %s at revision %d ended with %v", stage, issue, snapshot.Revision, err)
		}
	}
	c.t.Logf("%s: both daemons reconciled %s at revision %d", stage, issue, snapshot.Revision)
}

type liveCustodyExec struct {
	Method     string
	PID        int
	StartTicks uint64
	Started    time.Time
	Claim      claim.Token
	Generation uint64
	Role       claim.Role
	Executing  string
	Source     string
	Task       string
	Attempt    string
	TeamRun    string
	Readiness  int64
	Locator    runtime.Locator
	stdin      io.WriteCloser
	exited     chan struct{}
}

func (e liveCustodyExec) exit() {
	_ = e.stdin.Close()
}

func (e liveCustodyExec) running() bool {
	select {
	case <-e.exited:
		return false
	default:
		return true
	}
}

func (e liveCustodyExec) String() string {
	return fmt.Sprintf("%s pid %d (start tick %d at %s) of %s on %s for %s task %q attempt %q team run %q at readiness %d under %s generation %d",
		e.Method, e.PID, e.StartTicks, e.Started.Format(time.RFC3339Nano), e.Role, e.Executing, e.Source, e.Task, e.Attempt, e.TeamRun, e.Readiness, e.Claim, e.Generation)
}

func (e liveCustodyExec) boundTo(issue, attempt string, team composedTeam) bool {
	return e.PID > 0 && e.StartTicks != 0 && e.Source == issue && e.Task != "" && e.Attempt == attempt && e.TeamRun == team.run && e.Executing == team.issue
}

type liveCustodyExecs struct {
	mu      sync.Mutex
	started []liveCustodyExec
	running map[composedProcessKey][]*exec.Cmd
}

func newLiveCustodyExecs(t *testing.T) *liveCustodyExecs {
	e := &liveCustodyExecs{running: map[composedProcessKey][]*exec.Cmd{}}
	t.Cleanup(func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		for key := range e.running {
			e.kill(key)
		}
	})
	return e
}

func (e *liveCustodyExecs) all() []liveCustodyExec {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.started)
}

func (e *liveCustodyExecs) exec(ctx context.Context, method string, spec runtime.SpawnSpec, loc runtime.Locator) error {
	started := liveCustodyExec{Method: method, Claim: spec.Claim, Generation: spec.Generation, Role: spec.Role, Executing: spec.Issue, Locator: loc}
	if task, ok := taskLaunchFrom(ctx); ok {
		started.Source, started.Executing = task.Snapshot.Issue, task.WorkerIssue
		for _, a := range task.Snapshot.Attempts {
			if !a.Current || a.Definition.ID != task.Definition.ID || a.Definition.BlockID != task.Definition.BlockID {
				continue
			}
			if started.Attempt != "" {
				started.Task, started.Attempt, started.TeamRun = "", "", ""
				break
			}
			started.Task, started.Attempt, started.TeamRun = a.TaskKey, a.ID, a.TeamRun
		}
		for _, slot := range task.Snapshot.Tasks {
			if started.Task != "" && slot.Key == started.Task {
				started.Readiness = slot.ReadinessRevision
			}
		}
	}
	command := exec.Command("cat")
	stdin, err := command.StdinPipe()
	if err != nil {
		return err
	}
	if err := command.Start(); err != nil {
		return fmt.Errorf("the fixture could not start the process of %s: %w", spec.Claim, err)
	}
	started.PID, started.Started, started.stdin, started.exited = command.Process.Pid, time.Now(), stdin, make(chan struct{})
	started.StartTicks, _, _ = startTicks(started.PID)
	go func(exited chan struct{}) {
		_ = command.Wait()
		close(exited)
	}(started.exited)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.started = append(e.started, started)
	key := composedProcessOf(loc)
	e.running[key] = append(e.running[key], command)
	return nil
}

func (e *liveCustodyExecs) exitedAt(loc runtime.Locator) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i := len(e.started) - 1; i >= 0; i-- {
		if composedProcessOf(e.started[i].Locator) == composedProcessOf(loc) {
			return !e.started[i].running()
		}
	}
	return false
}

func (e *liveCustodyExecs) stop(loc runtime.Locator) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.kill(composedProcessOf(loc))
}

func (e *liveCustodyExecs) kill(key composedProcessKey) {
	for _, command := range e.running[key] {
		_ = command.Process.Kill()
	}
	delete(e.running, key)
}

type liveCustodyExecRuntime struct {
	*composedWorkerRuntime
	execs *liveCustodyExecs
}

func (r *liveCustodyExecRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.composedWorkerRuntime.Spawn(ctx, spec)
	if err != nil {
		return loc, err
	}
	return loc, r.execs.exec(ctx, "Spawn", spec, loc)
}

func (r *liveCustodyExecRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.composedWorkerRuntime.Resume(ctx, previous, spec)
	if err != nil {
		return loc, err
	}
	return loc, r.execs.exec(ctx, "Resume", spec, loc)
}

func (r *liveCustodyExecRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	observed, err := r.composedWorkerRuntime.Probe(ctx, loc)
	if err == nil && r.execs.exitedAt(loc) {
		observed.Kind = runtime.Gone
	}
	return observed, err
}

func (r *liveCustodyExecRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	r.execs.stop(loc)
	return r.composedWorkerRuntime.Stop(ctx, loc)
}

func (r *liveCustodyExecRuntime) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	r.execs.stop(loc)
	return r.composedWorkerRuntime.StopTaskScope(ctx, loc, generation)
}

type liveCustodyMode int

const (
	liveCustodyHold liveCustodyMode = iota + 1
	liveCustodyLoseReply
	liveCustodyDisconnect
)

type liveCustodyExchange struct {
	Seq        int
	Kind       string
	Issue      string
	Attempt    string
	Launch     int64
	RequestID  string
	Readiness  int64
	Held       string
	TeamRun    string
	Gated      bool
	Fate       string
	Received   bool
	Status     int
	Answered   time.Time
	Failure    string
	Cut        bool
	CutFailure string
	Answer     string
	Done       bool
	Body       string
	URI        string
}

type liveCustodyReceipt struct {
	received bool
	status   int
	answered time.Time
	failure  error
	cutTried bool
	cutErr   error
}

type liveCustodyReceiptKey struct{}

func liveCustodyReceiptOf(ctx context.Context) *liveCustodyReceipt {
	receipt, _ := ctx.Value(liveCustodyReceiptKey{}).(*liveCustodyReceipt)
	return receipt
}

type liveCustodyRule struct {
	match   func(liveCustodyExchange) bool
	mode    liveCustodyMode
	left    int
	barrier int
	held    int
	open    chan struct{}
	opened  sync.Once
}

func (r *liveCustodyRule) release() {
	r.opened.Do(func() { close(r.open) })
}

type liveCustodyGate struct {
	url       string
	forward   *httputil.ReverseProxy
	closing   chan struct{}
	mu        sync.Mutex
	rule      *liveCustodyRule
	exchanges []liveCustodyExchange
}

func newLiveCustodyGate(t *testing.T, base string) *liveCustodyGate {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	gate := &liveCustodyGate{closing: make(chan struct{}), forward: &httputil.ReverseProxy{
		Rewrite:       func(out *httputil.ProxyRequest) { out.SetURL(target) },
		FlushInterval: -1,
		ModifyResponse: func(response *http.Response) error {
			if receipt := liveCustodyReceiptOf(response.Request.Context()); receipt != nil {
				receipt.received, receipt.status, receipt.answered = true, response.StatusCode, time.Now()
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if receipt := liveCustodyReceiptOf(r.Context()); receipt != nil && !receipt.received {
				receipt.failure = err
			}
			w.WriteHeader(http.StatusBadGateway)
		},
	}}
	server := httptest.NewServer(gate)
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(gate.closing) })
	gate.url = server.URL
	return gate
}

func liveCustodyTakeOf(issue string) func(liveCustodyExchange) bool {
	return func(x liveCustodyExchange) bool { return x.Kind == "take" && x.Issue == issue }
}

func liveCustodyConfirmationOf(issue string) func(liveCustodyExchange) bool {
	return func(x liveCustodyExchange) bool { return x.Kind == "confirmation" && x.Issue == issue }
}

func (g *liveCustodyGate) arm(match func(liveCustodyExchange) bool, mode liveCustodyMode, times, barrier int) *liveCustodyRule {
	rule := &liveCustodyRule{match: match, mode: mode, left: times, barrier: barrier, open: make(chan struct{})}
	g.mu.Lock()
	g.rule = rule
	g.mu.Unlock()
	return rule
}

func (g *liveCustodyGate) disarm() {
	g.mu.Lock()
	rule := g.rule
	g.rule = nil
	g.mu.Unlock()
	if rule != nil {
		rule.release()
	}
}

func (g *liveCustodyGate) seen(match func(liveCustodyExchange) bool) []liveCustodyExchange {
	g.mu.Lock()
	defer g.mu.Unlock()
	var seen []liveCustodyExchange
	for _, x := range g.exchanges {
		if match(x) {
			seen = append(seen, x)
		}
	}
	return seen
}

func (c *liveCustodyRig) await(what string, match func(liveCustodyExchange) bool, count int) []liveCustodyExchange {
	c.t.Helper()
	var seen []liveCustodyExchange
	testwait.WithinPolling(c.t, liveCustodyStartBound, testwait.Poll, what, func() bool {
		seen = c.gate.seen(match)
		return len(seen) >= count
	})
	return seen
}

func liveCustodyExchangeOf(r *http.Request, body []byte) (liveCustodyExchange, bool) {
	var x liveCustodyExchange
	if m := liveCustodyConfirmationPath.FindStringSubmatch(r.URL.Path); r.Method == http.MethodPut && m != nil {
		x.Kind, x.Issue, x.Attempt = "confirmation", m[1], m[2]
		x.Launch, _ = strconv.ParseInt(m[3], 10, 64)
	} else if m := liveCustodyTakePath.FindStringSubmatch(r.URL.Path); r.Method == http.MethodPost && m != nil {
		x.Kind, x.Issue = "take", m[1]
	} else {
		return x, false
	}
	var sent struct {
		RequestID string `json:"request_id"`
		Readiness int64  `json:"readiness_revision"`
		Held      string `json:"held_attempt"`
		TeamRun   string `json:"team_run"`
	}
	_ = json.Unmarshal(body, &sent)
	x.RequestID, x.Readiness, x.Held, x.TeamRun = sent.RequestID, sent.Readiness, sent.Held, sent.TeamRun
	x.Body, x.URI = string(body), r.URL.RequestURI()
	return x, true
}

func (g *liveCustodyGate) pass(w http.ResponseWriter, r *http.Request) (*liveCustodyReceipt, []byte) {
	receipt := &liveCustodyReceipt{}
	answer := &answerRecorder{ResponseWriter: w}
	g.forward.ServeHTTP(answer, r.WithContext(context.WithValue(r.Context(), liveCustodyReceiptKey{}, receipt)))
	return receipt, answer.plain()
}

func (g *liveCustodyGate) settle(index int, fate string, receipt *liveCustodyReceipt, answer []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	x := &g.exchanges[index]
	x.Fate, x.Answer, x.Done = fate, string(answer), true
	if receipt == nil {
		return
	}
	x.Received, x.Status, x.Answered = receipt.received, receipt.status, receipt.answered
	if receipt.cutTried {
		x.Cut = receipt.cutErr == nil
		if receipt.cutErr != nil {
			x.CutFailure = receipt.cutErr.Error()
		}
	}
	switch {
	case receipt.received:
		x.Fate += ", answered by Dispatch"
	case receipt.failure != nil:
		x.Fate, x.Failure = fate+", failed before Dispatch answered", receipt.failure.Error()
	default:
		x.Fate = fate + ", no answer from Dispatch"
	}
}

func (g *liveCustodyGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "the rig could not read the request", http.StatusBadGateway)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	x, watched := liveCustodyExchangeOf(r, body)
	if !watched {
		g.forward.ServeHTTP(w, r)
		return
	}
	g.mu.Lock()
	index := len(g.exchanges)
	x.Seq = index
	g.exchanges = append(g.exchanges, x)
	rule := g.rule
	applies := rule != nil && rule.left != 0 && rule.match(x)
	if applies {
		if rule.left > 0 {
			rule.left--
		}
		g.exchanges[index].Gated, g.exchanges[index].Fate = true, "held"
		if rule.mode == liveCustodyHold {
			rule.held++
			if rule.barrier > 0 && rule.held >= rule.barrier {
				rule.release()
			}
		}
	}
	g.mu.Unlock()
	if !applies {
		receipt, answer := g.pass(w, r)
		g.settle(index, "forwarded", receipt, answer)
		return
	}
	switch rule.mode {
	case liveCustodyHold:
		select {
		case <-rule.open:
		case <-g.closing:
			http.Error(w, "the rig closed before it released the held request", http.StatusServiceUnavailable)
			g.settle(index, "closed while held", nil, nil)
			return
		case <-r.Context().Done():
			g.settle(index, "abandoned by the caller while held", nil, nil)
			return
		}
		receipt, answer := g.pass(w, r)
		g.settle(index, "held, then forwarded", receipt, answer)
	case liveCustodyLoseReply:
		recorded := httptest.NewRecorder()
		receipt, answer := g.pass(recorded, r)
		receipt.cutTried, receipt.cutErr = true, liveCustodyBreak(w, recorded.Code, recorded.Body.Len())
		g.settle(index, "forwarded, reply lost", receipt, answer)
	case liveCustodyDisconnect:
		receipt := &liveCustodyReceipt{cutTried: true}
		receipt.cutErr = liveCustodyBreak(w, http.StatusServiceUnavailable, 0)
		g.settle(index, "disconnected before Dispatch", receipt, nil)
	}
}

func liveCustodyBreak(w http.ResponseWriter, status, length int) error {
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "the rig could not break the connection: "+err.Error(), http.StatusInternalServerError)
		return err
	}
	_, err = fmt.Fprintf(buffered, "HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n",
		status, http.StatusText(status), length+64)
	return errors.Join(err, buffered.Flush(), conn.Close())
}
