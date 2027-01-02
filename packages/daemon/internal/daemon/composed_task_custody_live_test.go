//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	liveCustodyCase          = "task-custody"
	liveCustodyRefusedLaunch = "Dispatch refused a task launch"
	liveCustodyStartBound    = 30 * time.Second
	liveCustodyQuietBound    = 5 * time.Second
)

var liveCustodyLaunchPath = regexp.MustCompile(`/launches/[0-9]+$`)

// TestComposedTaskCustodyLive proves, on real Dispatch with two project daemons and their fake runtimes,
// that two teams racing to take one open task of a backlogged issue commit exactly one grant and start
// exactly one process, the losing daemon starting nothing, and that a take whose required pass is revoked
// after its claimant read it starts nothing until readiness returns: then the team that holds the task
// starts it, and where nobody holds it, the other team takes it and starts it. No grant is released.
//
//nolint:paralleltest // Each case owns its Dispatch, NATS server and evidence directory.
func TestComposedTaskCustodyLive(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" && !slices.Contains(strings.Split(os.Getenv("LEGION_E2E_COMPOSED_CASES"), ","), liveCustodyCase) {
		t.Skip("select the composed workflow case or run scripts/e2e/composed-workflows.sh")
	}
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		evidence := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if evidence == "" {
			evidence = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", evidence)
	}
	t.Run("race", liveCustodyRace)
	t.Run("readiness-held", liveCustodyReadinessHeld)
	t.Run("readiness-unheld", liveCustodyReadinessUnheld)
}

func liveCustodyRace(t *testing.T) {
	c := newLiveCustodyRig(t, "custody-race")
	source, open := c.openTask("Original backlog task that two teams race to take")
	pool, err := pgxpool.New(t.Context(), c.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	lock, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(t.Context())
	if _, err := lock.Exec(t.Context(), `select pg_advisory_xact_lock(x'4F574E52'::int, hashtext($1))`, "issue:"+source.Key); err != nil {
		t.Fatal(err)
	}
	teams := []composedTeam{c.first, c.second}
	answers := make([]<-chan liveCustodyTake, len(teams))
	for i, team := range teams {
		answers[i] = c.daemonTake(team, source.Key, open.Key)
	}
	testwait.Eventually(t, "both daemons' takes of "+source.Key+" to wait on its issue lock", func() bool {
		return c.takesInFlight(source.Key) == len(teams) && liveCustodyLockWaiters(t, pool, source.Key) == len(teams)
	})
	if err := lock.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	var winner, loser composedTeam
	var attempt string
	var grants []string
	for i, team := range teams {
		answer := testwait.Receive(t, "the daemon's answer to the take of "+team.issue, answers[i])
		if answer.err != nil {
			t.Fatalf("the daemon of %s answered its take of %s with %v", team.issue, source.Key, answer.err)
		}
		t.Logf("the daemon of %s answered its take of %s with HTTP %d %s", team.issue, source.Key, answer.status, answer.body)
		if answer.status == http.StatusOK && answer.taken.Attempt != "" {
			grants = append(grants, fmt.Sprintf("%s holds attempt %s", team.issue, answer.taken.Attempt))
			winner, attempt = team, answer.taken.Attempt
			continue
		}
		loser = team
	}
	if len(grants) != 1 {
		t.Fatalf("the race granted %d takes of %s (%v), want exactly one", len(grants), source.Key, grants)
	}
	if held := c.workflow("race-custody", source.Key).slot(t, "work"); held.Attempt != attempt || held.TeamRun != winner.run {
		t.Fatalf("Dispatch holds %s as %+v after the race, want the one grant %s of team run %s", source.Key, held, attempt, winner.run)
	}
	c.requireOneStart("the race", winner, loser, source.Key, attempt)
}

func liveCustodyReadinessHeld(t *testing.T) {
	c := newLiveCustodyRig(t, "custody-readiness-held")
	source, open := c.openTask("Original task whose holder loses its required pass before the launch")
	hold := c.hop.arm(func(r *http.Request) bool {
		return r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v2/issues/"+source.Key+"/runs/") &&
			liveCustodyLaunchPath.MatchString(r.URL.Path)
	})
	taken := c.daemonTake(c.first, source.Key, open.Key)
	testwait.Receive(t, "the first team's launch confirmation to reach the rig's hold", hold.arrived)
	held := c.workflow("taken", source.Key).slot(t, "work")
	if held.Attempt == "" || held.TeamRun != c.first.run {
		t.Fatalf("the first team does not hold %s before its pass is revoked: %+v", source.Key, held)
	}
	c.revoke(source)
	revoked := c.workflow("pass-revoked", source.Key).slot(t, "work")
	hold.release()
	refusal := testwait.Receive(t, "Dispatch's answer to the stale launch confirmation", hold.answered)
	answer := testwait.Receive(t, "the first team's daemon's answer to its take", taken)
	t.Logf("the first team's daemon answered its take with HTTP %d %s (%v)", answer.status, answer.body, answer.err)
	testwait.Holds(liveCustodyStartBound, testwait.Poll, func() bool {
		return len(c.starts(c.first.rig, source.Key)) != 0 || len(c.refusals(c.first.rig, held.Attempt)) != 0
	})
	testwait.Holds(liveCustodyQuietBound, testwait.Poll, func() bool { return len(c.starts(c.first.rig, source.Key)) != 0 })
	t.Logf("the first team's daemon logged the refusals %v of attempt %s", c.refusals(c.first.rig, held.Attempt), held.Attempt)
	if started := append(c.starts(c.first.rig, source.Key), c.starts(c.second.rig, source.Key)...); len(started) != 0 {
		t.Errorf("the stale take of %s started %d processes before readiness returned (%s)", source.Key, len(started), liveCustodyTrace(started))
	}
	if refusal != http.StatusConflict {
		t.Errorf("Dispatch answered the stale launch confirmation of %s with HTTP %d, want 409", source.Key, refusal)
	}
	if revoked.Attempt != held.Attempt || revoked.ReadinessRevision == held.ReadinessRevision {
		t.Errorf("the revoked pass left %s as %+v, want the first team's attempt %s at a readiness other than %d",
			source.Key, revoked, held.Attempt, held.ReadinessRevision)
	}
	c.hop.disarm()
	c.home.approve(source.PrimaryArtifactID)
	c.requireOneStart("after readiness returned to the holder", c.first, c.second, source.Key, held.Attempt)
}

func liveCustodyReadinessUnheld(t *testing.T) {
	c := newLiveCustodyRig(t, "custody-readiness-unheld")
	source, open := c.openTask("Original task whose required pass is revoked before the first take lands")
	hold := c.hop.arm(func(r *http.Request) bool {
		return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v2/issues/"+source.Key+"/tasks/") &&
			strings.HasSuffix(r.URL.Path, "/take")
	})
	stale := c.daemonTake(c.first, source.Key, open.Key)
	testwait.Receive(t, "the first team's take to reach the rig's hold", hold.arrived)
	c.revoke(source)
	hold.release()
	refusal := testwait.Receive(t, "Dispatch's answer to the stale take", hold.answered)
	answer := testwait.Receive(t, "the first team's daemon's answer to its stale take", stale)
	c.hop.disarm()
	after := c.workflow("stale-take", source.Key).slot(t, "work")
	t.Logf("Dispatch answered the stale take with HTTP %d; the first team's daemon answered HTTP %d %s (%v); custody %+v",
		refusal, answer.status, answer.body, answer.err, after)
	if after.Attempt != "" {
		testwait.Holds(liveCustodyQuietBound, testwait.Poll, func() bool { return len(c.starts(c.first.rig, source.Key)) != 0 })
	}
	if started := append(c.starts(c.first.rig, source.Key), c.starts(c.second.rig, source.Key)...); len(started) != 0 {
		t.Errorf("the stale take of %s started %d processes before readiness returned (%s)", source.Key, len(started), liveCustodyTrace(started))
	}
	c.home.approve(source.PrimaryArtifactID)
	if after.Attempt != "" {
		c.requireOneStart("after readiness returned to the holder", c.first, c.second, source.Key, after.Attempt)
		return
	}
	ready := c.workflow("readiness-returned", source.Key).slot(t, "work")
	taken := testwait.Receive(t, "the other team's daemon's answer to its take", c.daemonTake(c.second, source.Key, ready.Key))
	if taken.err != nil || taken.status != http.StatusOK || taken.taken.Attempt == "" {
		t.Errorf("the other team's take of %s after readiness returned = HTTP %d %s (%v), want its grant", source.Key, taken.status, taken.body, taken.err)
	}
	c.requireOneStart("after readiness returned to the other team", c.second, c.first, source.Key, taken.taken.Attempt)
}

type liveCustodyRig struct {
	*composedOutside
	hop           *liveCustodyHop
	first, second composedTeam
}

func newLiveCustodyRig(t *testing.T, name string) *liveCustodyRig {
	t.Helper()
	f := newComposedOutside(t, name)
	f.sourceApp(f.home, f.other)
	hop := newLiveCustodyHop(t, f.board.base)
	f.proxy.forward(hop.url)
	f.home.boot()
	f.other.boot()
	return &liveCustodyRig{
		composedOutside: f, hop: hop,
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

func (c *liveCustodyRig) takesInFlight(issue string) int {
	p := c.proxy
	p.mu.Lock()
	defer p.mu.Unlock()
	waiting := 0
	for index := range p.inFlight {
		record := p.records[index]
		route, _, _ := strings.Cut(record.Route, "?")
		if record.Method == http.MethodPost && strings.HasPrefix(route, "/api/v2/issues/"+issue+"/tasks/") && strings.HasSuffix(route, "/take") {
			waiting++
		}
	}
	return waiting
}

func liveCustodyLockWaiters(t *testing.T, pool *pgxpool.Pool, issue string) int {
	t.Helper()
	var waiting int
	if err := pool.QueryRow(t.Context(), `select count(*) from pg_locks where locktype = 'advisory' and not granted
		and database = (select oid from pg_database where datname = current_database())
		and classid = x'4F574E52'::int::oid and objid = hashtext($1)::oid`, "issue:"+issue).Scan(&waiting); err != nil {
		t.Fatal(err)
	}
	return waiting
}

func (c *liveCustodyRig) starts(r *personHandoverRig, issue string) []composedLaunch {
	var started []composedLaunch
	for _, launch := range c.workerRuntimes[r].launchesFor(issue) {
		if launch.spec.Role != claim.RoleArchitect && launch.locator.Incarnation != "" {
			started = append(started, launch)
		}
	}
	return started
}

func liveCustodyTrace(launches []composedLaunch) string {
	var trace []string
	for _, launch := range launches {
		trace = append(trace, fmt.Sprintf("%s of %s attempt %s under %s", launch.method, launch.spec.Role, launch.attempt, launch.spec.Claim))
	}
	return strings.Join(trace, "; ")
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

func (c *liveCustodyRig) requireOneStart(stage string, starter, idle composedTeam, issue, attempt string) {
	c.t.Helper()
	if attempt != "" {
		testwait.Holds(liveCustodyStartBound, testwait.Poll, func() bool { return len(c.starts(starter.rig, issue)) != 0 })
	}
	if started := c.starts(starter.rig, issue); len(started) != 1 || started[0].attempt != attempt {
		c.t.Fatalf("%s: the daemon of %s started %d processes for %s (%s), want exactly one of attempt %q",
			stage, starter.issue, len(started), issue, liveCustodyTrace(started), attempt)
	}
	w := c.worker(starter.rig, issue, claim.RoleImplementer)
	if w.start.Issue != issue || w.start.Attempt != attempt || w.start.PID <= 0 {
		c.t.Fatalf("%s: the process of %s received %+v, want attempt %s of %s", stage, starter.issue, w.start, attempt, issue)
	}
	if other := c.starts(idle.rig, issue); len(other) != 0 {
		c.t.Fatalf("%s: the daemon of %s started %d processes for %s (%s), want none", stage, idle.issue, len(other), issue, liveCustodyTrace(other))
	}
	if again := c.starts(starter.rig, issue); len(again) != 1 {
		c.t.Fatalf("%s: the daemon of %s started %d processes for %s (%s), want exactly one", stage, starter.issue, len(again), issue, liveCustodyTrace(again))
	}
	c.t.Logf("%s: the daemon of %s started %s; the daemon of %s started nothing for %s", stage, starter.issue, liveCustodyTrace(c.starts(starter.rig, issue)), idle.issue, issue)
	if released := c.releases(issue); len(released) != 0 {
		c.t.Errorf("%s: the rig saw the release requests %v for %s, want none", stage, released, issue)
	}
}

func (c *liveCustodyRig) releases(issue string) []string {
	p := c.proxy
	p.mu.Lock()
	defer p.mu.Unlock()
	var released []string
	for _, record := range p.records {
		route, _, _ := strings.Cut(record.Route, "?")
		if strings.HasPrefix(route, "/api/v2/issues/"+issue+"/") && strings.Contains(route, "/release") {
			released = append(released, fmt.Sprintf("%s %s: HTTP %d", record.Method, route, record.Status))
		}
	}
	return released
}

type liveCustodyHop struct {
	url     string
	forward *httputil.ReverseProxy
	closing chan struct{}
	mu      sync.Mutex
	hold    *liveCustodyHold
}

type liveCustodyHold struct {
	match    func(*http.Request) bool
	arrived  chan struct{}
	open     chan struct{}
	opened   sync.Once
	answered chan int
}

func (h *liveCustodyHold) release() {
	h.opened.Do(func() { close(h.open) })
}

func newLiveCustodyHop(t *testing.T, base string) *liveCustodyHop {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	hop := &liveCustodyHop{closing: make(chan struct{}), forward: &httputil.ReverseProxy{
		Rewrite:       func(out *httputil.ProxyRequest) { out.SetURL(target) },
		FlushInterval: -1,
	}}
	server := httptest.NewServer(hop)
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(hop.closing) })
	hop.url = server.URL
	return hop
}

func (h *liveCustodyHop) arm(match func(*http.Request) bool) *liveCustodyHold {
	hold := &liveCustodyHold{match: match, arrived: make(chan struct{}, 8), open: make(chan struct{}), answered: make(chan int, 8)}
	h.mu.Lock()
	h.hold = hold
	h.mu.Unlock()
	return hold
}

func (h *liveCustodyHop) disarm() {
	h.mu.Lock()
	h.hold = nil
	h.mu.Unlock()
}

func (h *liveCustodyHop) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	hold := h.hold
	h.mu.Unlock()
	if hold == nil || !hold.match(r) {
		h.forward.ServeHTTP(w, r)
		return
	}
	select {
	case hold.arrived <- struct{}{}:
	default:
	}
	select {
	case <-hold.open:
	case <-h.closing:
		http.Error(w, "the rig closed before it released the held request", http.StatusServiceUnavailable)
		return
	case <-r.Context().Done():
		return
	}
	answer := &answerRecorder{ResponseWriter: w}
	h.forward.ServeHTTP(answer, r)
	status := answer.status
	if status == 0 {
		status = http.StatusOK
	}
	select {
	case hold.answered <- status:
	default:
	}
}
