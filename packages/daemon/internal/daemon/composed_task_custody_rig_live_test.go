//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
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
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	liveCustodyCase          = "task-custody"
	liveCustodyRefusedLaunch = "Dispatch refused a task launch"
	liveCustodyStartBound    = 30 * time.Second
	liveCustodyLaunchBound   = 20 * time.Second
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
	pool          *pgxpool.Pool
	first, second composedTeam
}

func newLiveCustodyRig(t *testing.T, name string) *liveCustodyRig {
	t.Helper()
	f := newComposedOutside(t, name)
	f.sourceApp(f.home, f.other)
	gate := newLiveCustodyGate(t, f.board.base)
	f.proxy.forward(gate.url)
	execs := map[*personHandoverRig]*liveCustodyExecs{f.home: newLiveCustodyExecs(t), f.other: newLiveCustodyExecs(t)}
	f.decorateRuntime = func(r *personHandoverRig, w *composedWorkerRuntime) runtime.Runtime {
		return &liveCustodyExecRuntime{composedWorkerRuntime: w, execs: execs[r]}
	}
	pool, err := pgxpool.New(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	f.home.boot()
	f.other.boot()
	return &liveCustodyRig{
		composedOutside: f, gate: gate, execs: execs, pool: pool,
		first:  f.team(f.other, "First team that wants the original task"),
		second: f.team(f.home, "Second team that wants the original task"),
	}
}

func (c *liveCustodyRig) openTask(title string) (scratchIssue, composedOutsideSlot) {
	c.t.Helper()
	source := c.issue(c.home, title, "backlog", "")
	c.holdSpec(source)
	c.ownerPlan("plan-"+source.Key, source.Key, c.document(source.Key, "work"), 1, composedOutsideTask("work"))
	c.home.approve(source.PrimaryArtifactID)
	open := c.workflow("open-"+source.Key, source.Key).slot(c.t, "work")
	if !open.Ready || open.Attempt != "" {
		c.t.Fatalf("the task of the backlogged %s is not open: %+v", source.Key, open)
	}
	return source, open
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
		if got.body, got.err = io.ReadAll(response.Body); got.err == nil && got.status == http.StatusOK {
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
	Number    int64
	Readiness int64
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
	rows, err := c.pool.Query(ctx, `select a.id::text, a.team_run::text,
			coalesce(array_agg(l.launch order by l.launch) filter (where l.launch is not null), '{}'),
			coalesce(array_agg(coalesce(l.readiness_revision, 0) order by l.launch) filter (where l.launch is not null), '{}')
		from workflow_task_attempts a left join workflow_run_launches l on l.issue_key = a.issue_key and l.run_id = a.id
		where a.issue_key = $1 and a.task_key = $2 group by a.id, a.team_run order by a.id`, issue, task)
	if err != nil {
		c.t.Fatalf("read Dispatch's attempts of %s: %v", task, err)
	}
	for rows.Next() {
		var attempt liveCustodyAttempt
		var numbers, readiness []int64
		if err := rows.Scan(&attempt.ID, &attempt.TeamRun, &numbers, &readiness); err != nil {
			c.t.Fatal(err)
		}
		for i := range numbers {
			attempt.Launches = append(attempt.Launches, liveCustodyLaunch{Number: numbers[i], Readiness: readiness[i]})
		}
		state.Attempts = append(state.Attempts, attempt)
	}
	if err := rows.Err(); err != nil {
		c.t.Fatal(err)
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

func (c *liveCustodyRig) refusals(r *personHandoverRig, attempt string) []map[string]any {
	var refused []map[string]any
	for _, line := range loggedLines(c.t, r.logs.String(), liveCustodyRefusedLaunch) {
		if line["attempt"] == attempt {
			refused = append(refused, line)
		}
	}
	return refused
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

func (c *liveCustodyRig) requireOneStart(stage string, starter, idle composedTeam, issue, attempt string, readiness int64) {
	c.t.Helper()
	testwait.Holds(liveCustodyLaunchBound, testwait.Poll, func() bool { return len(c.taskExecs(starter.rig, issue)) != 0 })
	started := c.taskExecs(starter.rig, issue)
	if len(started) != 1 || !started[0].boundTo(issue, attempt, starter) {
		c.t.Fatalf("%s: the daemon of %s started %d task processes (%s), want exactly one of attempt %q of %s for team run %s",
			stage, starter.issue, len(started), liveCustodyTrace(started), attempt, issue, starter.run)
	}
	one := started[0]
	built := c.streams[starter.rig]
	built.mu.Lock()
	launchStore := built.store
	built.mu.Unlock()
	var saved store.SavedTaskLaunch
	var found bool
	bound := func() bool {
		var err error
		if saved, found, err = launchStore.LatestTaskLaunch(c.t.Context(), issue, one.Task, one.Attempt); err != nil {
			c.t.Fatal(err)
		}
		return found && saved.Claim == one.Claim && saved.ProcessGeneration == one.Generation && saved.TeamRun == starter.run &&
			saved.ProcessLocator != nil && composedProcessOf(*saved.ProcessLocator) == composedProcessOf(one.Locator)
	}
	if !testwait.Holds(liveCustodyLaunchBound, testwait.Poll, bound) {
		c.t.Fatalf("%s: the daemon of %s bound its launch %+v (found %t), want the started process %s", stage, starter.issue, saved, found, one)
	}
	state := c.custody(issue, one.Task)
	held, ok := state.attemptOf(attempt)
	if state.Attempt != attempt || !ok || len(held.Launches) != 1 || held.Launches[0].Number != int64(saved.Launch) || held.Launches[0].Readiness < readiness {
		c.t.Fatalf("%s: Dispatch holds %s as %+v, want attempt %s with the one confirmed launch %d at readiness %d or later",
			stage, issue, state, attempt, saved.Launch, readiness)
	}
	if other := c.taskExecs(idle.rig, issue); len(other) != 0 {
		c.t.Fatalf("%s: the daemon of %s started %d task processes (%s), want none", stage, idle.issue, len(other), liveCustodyTrace(other))
	}
	c.requireTeamWorkOnly(stage, starter, issue)
	c.requireTeamWorkOnly(stage, idle, issue)
	c.t.Logf("%s: the daemon of %s started %s for launch %d confirmed at readiness %d; the daemon of %s started no task process",
		stage, starter.issue, one, saved.Launch, held.Launches[0].Readiness, idle.issue)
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
	Locator    runtime.Locator
}

func (e liveCustodyExec) String() string {
	return fmt.Sprintf("%s pid %d (start tick %d at %s) of %s on %s for %s task %q attempt %q team run %q under %s generation %d",
		e.Method, e.PID, e.StartTicks, e.Started.Format(time.RFC3339Nano), e.Role, e.Executing, e.Source, e.Task, e.Attempt, e.TeamRun, e.Claim, e.Generation)
}

func (e liveCustodyExec) boundTo(issue, attempt string, team composedTeam) bool {
	return e.PID > 0 && e.Source == issue && e.Task != "" && e.Attempt == attempt && e.TeamRun == team.run && e.Executing == team.issue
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
	}
	command := exec.Command("sleep", "600")
	if err := command.Start(); err != nil {
		return fmt.Errorf("the fixture could not start the process of %s: %w", spec.Claim, err)
	}
	started.PID, started.Started = command.Process.Pid, time.Now()
	if stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", started.PID)); err == nil {
		if end := bytes.LastIndexByte(stat, ')'); end >= 0 {
			if fields := strings.Fields(string(stat[end+1:])); len(fields) > 19 {
				started.StartTicks, _ = strconv.ParseUint(fields[19], 10, 64)
			}
		}
	}
	go func() { _ = command.Wait() }()
	e.mu.Lock()
	defer e.mu.Unlock()
	e.started = append(e.started, started)
	key := composedProcessOf(loc)
	e.running[key] = append(e.running[key], command)
	return nil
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
	Kind      string
	Issue     string
	Attempt   string
	Launch    int64
	RequestID string
	Readiness int64
	Held      string
	TeamRun   string
	Fate      string
	Status    int
	Answer    string
	Done      bool
	Body      string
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
	x.Body = string(body)
	return x, true
}

func (g *liveCustodyGate) settle(index int, fate string, status int, answer []byte) {
	g.mu.Lock()
	defer g.mu.Unlock()
	x := &g.exchanges[index]
	x.Fate, x.Status, x.Answer, x.Done = fate, status, string(answer), true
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
	g.exchanges = append(g.exchanges, x)
	rule := g.rule
	applies := rule != nil && rule.left != 0 && rule.match(x)
	if applies {
		if rule.left > 0 {
			rule.left--
		}
		g.exchanges[index].Fate = "held"
		if rule.mode == liveCustodyHold {
			rule.held++
			if rule.barrier > 0 && rule.held >= rule.barrier {
				rule.release()
			}
		}
	}
	g.mu.Unlock()
	if !applies {
		answer := &answerRecorder{ResponseWriter: w}
		g.forward.ServeHTTP(answer, r)
		g.settle(index, "forwarded", cmpStatus(answer.status), answer.plain())
		return
	}
	switch rule.mode {
	case liveCustodyHold:
		select {
		case <-rule.open:
		case <-g.closing:
			http.Error(w, "the rig closed before it released the held request", http.StatusServiceUnavailable)
			g.settle(index, "closed while held", 0, nil)
			return
		case <-r.Context().Done():
			g.settle(index, "abandoned by the caller while held", 0, nil)
			return
		}
		answer := &answerRecorder{ResponseWriter: w}
		g.forward.ServeHTTP(answer, r)
		g.settle(index, "held, then forwarded", cmpStatus(answer.status), answer.plain())
	case liveCustodyLoseReply:
		recorded := httptest.NewRecorder()
		g.forward.ServeHTTP(recorded, r)
		liveCustodyBreak(w, recorded.Code, recorded.Body.Len())
		g.settle(index, "forwarded, reply lost", recorded.Code, recorded.Body.Bytes())
	case liveCustodyDisconnect:
		liveCustodyBreak(w, http.StatusServiceUnavailable, 0)
		g.settle(index, "disconnected before Dispatch", 0, nil)
	}
}

func cmpStatus(status int) int {
	if status == 0 {
		return http.StatusOK
	}
	return status
}

func liveCustodyBreak(w http.ResponseWriter, status, length int) {
	conn, buffered, err := http.NewResponseController(w).Hijack()
	if err != nil {
		http.Error(w, "the rig could not break the connection: "+err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = fmt.Fprintf(buffered, "HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n",
		status, http.StatusText(status), length+64)
	_ = buffered.Flush()
	_ = conn.Close()
}
