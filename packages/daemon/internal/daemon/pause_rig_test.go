package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	pauseRigTick           = 100 * time.Millisecond
	pauseRigPodUpdateGrace = 15 * time.Minute
	pauseRigOutboxSweep    = time.Second
)

const (
	pausePausedLine     = "pause: the project is paused"
	pauseStoppedLine    = "outbox pause stop ended its stop row"
	pauseOwedLaunchLine = "supervise: the launch owed by the pause was recorded with the claim's end"
	pauseReleasedLine   = pause.HeldRowReleasedMessage
)

const pauseRigReason = "the model provider is refusing every request"

type rigTrace struct {
	mu     sync.Mutex
	now    func() time.Time
	ticks  []time.Time
	lanes  map[record.LaneKey]*lanePasses
	unread string
}

type lanePasses struct{ listed, ended int }

// tracedQuery is a query the trace counts: a marker that names it, and the parameters it reads,
// each at the number the query's own text gives it, so a change to the query's parameters is read
// rather than missed.
type tracedQuery struct {
	marker string
	params []*regexp.Regexp
}

var (
	traceKinds          = regexp.MustCompile(`kind = any\(\$(\d+)::text\[\]\)`)
	tracePodPass        = tracedQuery{"select i.key from issues i join issues root on root.key = i.tree", nil}
	traceDueRowsOfIssue = tracedQuery{"(select * from outbox where issue = $", []*regexp.Regexp{regexp.MustCompile(`\(select \* from outbox where issue = \$(\d+)::text`), traceKinds}}
	traceNextDue        = tracedQuery{"select min(next_at) from outbox", []*regexp.Regexp{regexp.MustCompile(`where issue = \$(\d+)`), traceKinds}}
)

func (q tracedQuery) args(data pgx.TraceQueryStartData) ([]any, bool) {
	read := make([]any, len(q.params))
	for i, param := range q.params {
		m := param.FindStringSubmatch(data.SQL)
		if m == nil {
			return nil, false
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || n < 1 || n > len(data.Args) {
			return nil, false
		}
		read[i] = data.Args[n-1]
	}
	return read, true
}

func (tr *rigTrace) read(data pgx.TraceQueryStartData) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	switch {
	case strings.Contains(data.SQL, tracePodPass.marker):
		tr.ticks = append(tr.ticks, tr.now())
	case strings.Contains(data.SQL, traceDueRowsOfIssue.marker):
		if passes := tr.laneLocked(traceDueRowsOfIssue, data); passes != nil {
			passes.listed++
		}
	case strings.Contains(data.SQL, traceNextDue.marker):
		if passes := tr.laneLocked(traceNextDue, data); passes != nil {
			passes.ended = passes.listed
		}
	}
}

func (tr *rigTrace) laneLocked(query tracedQuery, data pgx.TraceQueryStartData) *lanePasses {
	args, ok := query.args(data)
	var key string
	var names []string
	if ok {
		key, ok = args[0].(string)
	}
	if ok {
		names, ok = args[1].([]string)
	}
	if !ok {
		tr.unreadLocked(data.SQL)
		return nil
	}
	if len(names) == 0 {
		return nil
	}
	lane := record.LaneKey{Issue: key, Lane: record.LaneOf(record.OutboxKind(names[0]))}
	if tr.lanes == nil {
		tr.lanes = map[record.LaneKey]*lanePasses{}
	}
	if tr.lanes[lane] == nil {
		tr.lanes[lane] = &lanePasses{}
	}
	return tr.lanes[lane]
}

func (tr *rigTrace) unreadLocked(query string) {
	if tr.unread == "" {
		tr.unread = query
	}
}

// readable fails t at once when the trace met a query it counts and could not read its parameters:
// its counts would stand still, and every wait on them would run out its bound.
func (tr *rigTrace) readable(t testing.TB) {
	t.Helper()
	tr.mu.Lock()
	unread := tr.unread
	tr.mu.Unlock()
	if unread != "" {
		t.Fatalf("the rig's trace cannot read the parameters of a query it counts, so its counts stand still: %s", unread)
	}
}

func (tr *rigTrace) tickedSince(at time.Time) int {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	n := 0
	for _, read := range tr.ticks {
		if !read.Before(at) {
			n++
		}
	}
	return n
}

func (tr *rigTrace) passes(key record.LaneKey) lanePasses {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if passes := tr.lanes[key]; passes != nil {
		return *passes
	}
	return lanePasses{}
}

type rigTracer struct {
	trace *rigTrace
	also  pgx.QueryTracer
}

func (t rigTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.trace.read(data)
	if t.also != nil {
		return t.also.TraceQueryStart(ctx, conn, data)
	}
	return ctx
}

func (t rigTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if t.also != nil {
		t.also.TraceQueryEnd(ctx, conn, data)
	}
}

type pauseRuntime struct {
	*fake.Runtime
	clock     *waveClock
	mu        sync.Mutex
	runs      []waveLaunch
	sandboxes map[string]bool
	deleted   []string
	stopGates map[claim.Token]*stopGate
}

type stopGate struct {
	entered, release chan struct{}
	once             sync.Once
}

func newPauseRuntime(clock *waveClock) *pauseRuntime {
	rt := &pauseRuntime{Runtime: fake.NewRuntime(), clock: clock, sandboxes: map[string]bool{},
		stopGates: map[claim.Token]*stopGate{}}
	rt.InPod = true
	rt.Now = clock.Now
	return rt
}

func (r *pauseRuntime) gateStop(t *testing.T, token claim.Token) (entered <-chan struct{}, release func()) {
	t.Helper()
	gate := &stopGate{entered: make(chan struct{}), release: make(chan struct{})}
	r.mu.Lock()
	r.stopGates[token] = gate
	r.mu.Unlock()
	release = func() { gate.once.Do(func() { close(gate.release) }) }
	t.Cleanup(release)
	return gate.entered, release
}

func (r *pauseRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	r.mu.Lock()
	gate := r.stopGates[loc.Claim]
	delete(r.stopGates, loc.Claim)
	r.mu.Unlock()
	if gate != nil {
		close(gate.entered)
		select {
		case <-gate.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.Runtime.Stop(ctx, loc)
}

func (r *pauseRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	at := r.clock.Now()
	loc, err := r.Runtime.Spawn(ctx, spec)
	r.record(spec.Claim, at, false)
	return loc, err
}

func (r *pauseRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	at := r.clock.Now()
	loc, err := r.Runtime.Resume(ctx, prev, spec)
	r.record(spec.Claim, at, true)
	return loc, err
}

func (r *pauseRuntime) record(token claim.Token, at time.Time, resumed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runs = append(r.runs, waveLaunch{claim: token, at: at, resumed: resumed})
}

func (r *pauseRuntime) launches() []waveLaunch {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.runs)
}

func (r *pauseRuntime) launchesOf(token claim.Token) []waveLaunch {
	var of []waveLaunch
	for _, launch := range r.launches() {
		if launch.claim == token {
			of = append(of, launch)
		}
	}
	return of
}

func (r *pauseRuntime) holdPod(issue string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sandboxes[issue] = true
}

func (r *pauseRuntime) IssueSandbox(issue string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return "sandbox-" + strings.ToLower(issue), r.sandboxes[issue]
}

func (r *pauseRuntime) IssuePod(issue string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.sandboxes[issue] {
		return "", true
	}
	return "pod-" + strings.ToLower(issue), true
}

func (r *pauseRuntime) SuspendIssue(ctx context.Context, issue, _ string, authorize func(context.Context) (bool, error),
	_ ...func(context.Context, runtime.ActRead) error) error {
	act, err := authorize(ctx)
	if err != nil || !act {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deleted = append(r.deleted, issue)
	r.sandboxes[issue] = false
	return nil
}

func (r *pauseRuntime) deletedPods() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.deleted)
}

func (r *pauseRuntime) podReads() (deleted, read []string) {
	for _, call := range r.CallsOf("WorkspaceWork") {
		read = append(read, call.Issue)
	}
	for _, call := range r.CallsOf("PodWorkspaceWork") {
		read = append(read, call.Issue)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.deleted), read
}

func (r *pauseRuntime) suspendedOf(token claim.Token) int {
	count := 0
	for _, call := range r.CallsOf("Stop") {
		if call.Locator.Claim == token {
			count++
		}
	}
	return count
}

type pauseEnvoy struct {
	clock       *waveClock
	url         string
	mu          sync.Mutex
	held        map[string]bool
	goneTopics  map[string]bool
	sent        []pauseEnvoyPublish
	direct      []pauseDirectSend
	storeDirect func(pauseDirectSend) error
	sendStatus  int
	sendReply   string
	holder      map[string]string
}

type pauseDirectSend struct {
	Target  string `json:"target_session"`
	Source  string `json:"source_session"`
	Text    string `json:"message"`
	Key     string `json:"idempotency_key"`
	Handoff *bool  `json:"handoff"`
	Live    bool   `json:"connected_only"`
}

func (e *pauseEnvoy) sentDirect() []pauseDirectSend {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.direct)
}

func (e *pauseEnvoy) registered(token claim.Token, session string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.holder == nil {
		e.holder = make(map[string]string)
	}
	e.holder[string(token)] = session
	e.held[notify.RoleTopicPrefix+string(token)] = true
}

type pauseEnvoyPublish struct {
	listenerPublish
	at time.Time
}

func newPauseEnvoy(t *testing.T, clock *waveClock) *pauseEnvoy {
	t.Helper()
	e := &pauseEnvoy{clock: clock, held: map[string]bool{}, goneTopics: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(e.serve))
	t.Cleanup(server.Close)
	e.url = server.URL
	return e
}

func (e *pauseEnvoy) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
		e.mu.Lock()
		defer e.mu.Unlock()
		if holder := e.holder[strings.TrimPrefix(r.URL.Path, "/v1/roles/")]; holder != "" {
			_, _ = fmt.Fprintf(w, `{"holder":%q,"holder_state":"live"}`, holder)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"no holder","reason":"unclaimed"}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var body pauseDirectSend
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		e.direct = append(e.direct, body)
		if e.storeDirect != nil {
			if err := e.storeDirect(body); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		if e.sendStatus != 0 {
			w.WriteHeader(e.sendStatus)
			_, _ = io.WriteString(w, `{"error":"send refused"}`)
			return
		}
		if e.sendReply != "" {
			_, _ = io.WriteString(w, e.sendReply)
			return
		}
		_, _ = fmt.Fprintf(w, `{"recipient":%q,"state":"connected","recipient_state":"live"}`, body.Target)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
		var body listenerPublish
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"bad body"}`)
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		if strings.HasPrefix(body.Topic, notify.RoleTopicPrefix) && !e.held[body.Topic] {
			state := notify.StateUnresponsive
			if e.goneTopics[body.Topic] {
				state = "gone"
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprintf(w, `{"error":"the role's holder is not live","reason":"holder_lapsed","holder":"a-stopped-session","holder_state":%q}`, state)
			return
		}
		e.sent = append(e.sent, pauseEnvoyPublish{listenerPublish: body, at: e.clock.Now()})
		if holder := e.holder[strings.TrimPrefix(body.Topic, notify.RoleTopicPrefix)]; holder != "" {
			_, _ = fmt.Fprintf(w, `{"holder":%q}`, holder)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/v1/sessions/"):
		_, _ = io.WriteString(w, `{"deleted":true}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"not found"}`)
	}
}

func (e *pauseEnvoy) hold(token claim.Token) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.held[notify.RoleTopicPrefix+string(token)] = true
}

func (e *pauseEnvoy) gone(token claim.Token) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.goneTopics[notify.RoleTopicPrefix+string(token)] = true
}

func (e *pauseEnvoy) publishedTo(token claim.Token) []pauseEnvoyPublish {
	e.mu.Lock()
	defer e.mu.Unlock()
	var to []pauseEnvoyPublish
	for _, sent := range e.sent {
		if sent.Topic == notify.RoleTopicPrefix+string(token) {
			to = append(to, sent)
		}
	}
	return to
}

func (e *pauseEnvoy) acceptedOn(topic string) []listenerPublish {
	e.mu.Lock()
	defer e.mu.Unlock()
	var accepted []listenerPublish
	for _, sent := range e.sent {
		if sent.Topic == topic {
			accepted = append(accepted, sent.listenerPublish)
		}
	}
	return accepted
}

type pauseDaemonRig struct {
	t       *testing.T
	ctx     context.Context
	cfg     config.Config
	pool    *store.Pool
	st      *store.Store
	records *record.Postgres
	clock   *waveClock
	rt      *pauseRuntime
	envoy   *pauseEnvoy
	board   *liveDispatch
	logs    *syncBuffer
	project string
	built   *built
	o       overrides
	d       *daemon
	waitFor func(what string, holds func() bool)

	mu    sync.Mutex
	sup   *supervisor
	apply func(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error)
}

func newPauseDaemonRig(t *testing.T, tune func(*config.Config)) *pauseDaemonRig {
	t.Helper()
	return pauseRigOn(t, tune, "", "")
}

func pauseRigOn(t *testing.T, tune func(*config.Config), name, database string) *pauseDaemonRig {
	t.Helper()
	ctx := context.Background()
	cfg := workflowConfig(t, workflowNATS(t))
	var pool *store.Pool
	if database == "" {
		pool = isolatedOutboxPool(t)
		cfg.PostgresDSN = pool.Config().ConnString()
	} else {
		cfg.Project, cfg.PostgresDSN = name, database
		cfg.Projects = map[string]config.Project{name: {}}
	}
	board := newLiveDispatch(t, cfg.Project)
	board.lists = true
	cfg.DispatchURL = board.url
	cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
	}}
	cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 8, 1
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	cfg.WorkerBootTimeout = time.Hour
	cfg.ProbeInterval = time.Hour
	cfg.PodUpdateGrace = pauseRigPodUpdateGrace
	cfg.ControllerWakeInterval = time.Second
	clock := newWaveClock()
	envoy := newPauseEnvoy(t, clock)
	cfg.EnvoyURL = envoy.url
	if tune != nil {
		tune(&cfg)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the rig's store: %v", err)
	}
	t.Cleanup(st.Close)
	if pool == nil {
		pool = st.Pool()
	}
	r := &pauseDaemonRig{t: t, ctx: ctx, cfg: cfg, pool: pool, st: st, records: record.NewStore(), clock: clock,
		rt: newPauseRuntime(clock), envoy: envoy, board: board, logs: &syncBuffer{}, project: project, built: &built{}}
	r.o = fakeRuntime(r.rt, r.built)
	r.o.clock = clock
	r.o.idleTick = pauseRigTick
	r.o.orphanSweep = time.Hour
	r.o.outboxSweep = pauseRigOutboxSweep
	r.o.controllerFirstWake = time.Second
	r.o.workflowTokens = idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	r.o.githubAPI = startedAgainGitHub(t)
	r.o.supervising = func(sup *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.sup, r.apply = sup, apply
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the daemon's log, its last lines but the idle passes':\n%s", r.tail(80))
		}
	})
	return r
}

func (r *pauseDaemonRig) issue(n int) string { return fmt.Sprintf("%s-%d", r.cfg.Project, n) }

func (r *pauseDaemonRig) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *pauseDaemonRig) controller() claim.Token { return claim.ControllerToken(r.project) }

func (r *pauseDaemonRig) root(issue string, ph phase.Phase) record.Issue {
	status := "in_progress"
	if ph == phase.Reviewing {
		status = "needs_review"
	}
	return record.Issue{Key: issue, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: r.cfg.Project,
		Tree: issue, Title: "A paused issue", Phase: ph, Generation: 1, Status: status, DispatchStatus: status,
		HandedOver: true, Rank: "U"}
}

func pauseRigPodLocator(token claim.Token, issue string) *runtime.Locator {
	pod := "pod-" + strings.ToLower(issue)
	return &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "sandbox-" + strings.ToLower(issue), PodUID: pod,
			Container: runtime.IssuePodContainer, Generation: 1}}
}

func pauseRigBootToken(token claim.Token) string { return "boot-" + string(token) }

func (r *pauseDaemonRig) running(issue string, role claim.Role, state supervise.ClaimState) supervise.Claim {
	token := r.token(issue, role)
	return supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role, Generation: 1,
		ServingGeneration: 1, State: state, Session: "ses-" + string(token), SessionFile: "/sessions/" + string(token) + ".jsonl",
		PluginContract: api.DaemonAPIVersion(), Locator: pauseRigPodLocator(token, issue),
		BootTokenHash: supervise.HashBootToken(pauseRigBootToken(token))}
}

func (r *pauseDaemonRig) stopped(issue string, role claim.Role) supervise.Claim {
	token := r.token(issue, role)
	return supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role, Generation: 1,
		ServingGeneration: 1, State: supervise.StateQueued,
		Session: "ses-" + string(token), SessionFile: "/sessions/" + string(token) + ".jsonl", PluginContract: api.DaemonAPIVersion()}
}

func (r *pauseDaemonRig) unfinished(issue string, role claim.Role) supervise.Claim {
	token := r.token(issue, role)
	return supervise.Claim{Token: token, Project: r.project, Tree: issue, Issue: issue, Role: role, Generation: 1,
		ServingGeneration: 1, State: supervise.StateLaunching, Session: "ses-" + string(token),
		SessionFile: "/sessions/" + string(token) + ".jsonl", PluginContract: api.DaemonAPIVersion(),
		BootTokenHash: supervise.HashBootToken(pauseRigBootToken(token))}
}

func inPodRound(c supervise.Claim, opened time.Time) supervise.Claim {
	c.UpdateRound = supervise.PodRound("pod-" + strings.ToLower(c.Issue))
	c.UpdateReasons, c.UpdateOpenedAt, c.UpdateTaskedAt = "account default, now legion-worker", &opened, &opened
	return c
}

func (r *pauseDaemonRig) seed(root record.Issue, claims ...supervise.Claim) {
	r.t.Helper()
	seedWorkflowTreeIn(r.t, r.st, r.project, root, claims...)
	r.board.show(root.Key, root.DispatchStatus)
	for _, c := range claims {
		writePrompt(r.t, r.cfg, c.Token)
		if c.UpdateRound != "" {
			drift := runtime.DriftReason{Kind: runtime.DriftAccount, Text: c.UpdateReasons}
			r.rt.ScriptPodDrift(c.Token, drift)
			r.rt.ScriptIssuePodDrift(root.Key, drift)
		}
	}
	r.rt.holdPod(root.Key)
	pod, _ := r.rt.IssuePod(root.Key)
	r.rt.ScriptIssuePod(root.Key, pod)
}

func (r *pauseDaemonRig) boot() {
	r.t.Helper()
	r.mu.Lock()
	r.sup, r.apply = nil, nil
	r.mu.Unlock()
	logger := slog.New(slog.NewJSONHandler(r.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.d = startDaemonLogging(r.t, r.cfg, r.o, logger)
	r.eventually("run to hand the rig its supervisor", func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.sup != nil
	})
}

func (r *pauseDaemonRig) traced() *rigTrace {
	trace := &rigTrace{now: r.clock.Now}
	r.o.storeTracer = rigTracer{trace: trace, also: r.o.storeTracer}
	return trace
}

func (r *pauseDaemonRig) restart() []supervise.Claim {
	r.t.Helper()
	r.d.stop()
	stored, err := r.st.LiveClaims(r.ctx, r.project)
	if err != nil {
		r.t.Fatalf("read the claims the restart boots over: %v", err)
	}
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	return stored
}

func (r *pauseDaemonRig) tail(n int) string {
	var lines []string
	for line := range strings.Lines(r.logs.String()) {
		if strings.Contains(line, `"msg":"left pod close:`) {
			continue
		}
		lines = append(lines, strings.TrimRight(line, "\n"))
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func (r *pauseDaemonRig) supervisor() *supervisor {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sup
}

func (r *pauseDaemonRig) machine(token claim.Token) *supervise.Machine {
	r.t.Helper()
	m, ok := r.supervisor().Machine(token)
	if !ok {
		r.t.Fatalf("the daemon supervises no claim %s", token)
	}
	return m
}

func (r *pauseDaemonRig) claim(token claim.Token) supervise.Claim {
	r.t.Helper()
	return r.machine(token).View().Claim
}

func (r *pauseDaemonRig) handle(token claim.Token, ev supervise.Event) {
	r.t.Helper()
	if err := r.machine(token).Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("handle %T for %s: %v", ev, token, err)
	}
}

func (r *pauseDaemonRig) applyFact(source, eventID string, fact intake.Fact) {
	r.t.Helper()
	r.mu.Lock()
	apply := r.apply
	r.mu.Unlock()
	result, err := apply(r.ctx, source, eventID, fact)
	if err != nil {
		r.t.Fatalf("apply %T %s: %v", fact, eventID, err)
	}
	if result.Refusal != nil {
		r.t.Fatalf("apply %T %s: refused %+v", fact, eventID, *result.Refusal)
	}
}

func (r *pauseDaemonRig) awaitState(token claim.Token, state supervise.ClaimState, why string) supervise.Claim {
	r.t.Helper()
	var c supervise.Claim
	r.eventually(fmt.Sprintf("%s to be %s: %s", token, state, why), func() bool {
		c = r.claim(token)
		return c.State == state && r.count(`select count(*) from claims where token = $1 and state = $2`, string(token), string(state)) == 1
	})
	return c
}

func (r *pauseDaemonRig) parkRelaunch(token claim.Token) {
	r.t.Helper()
	var c supervise.Claim
	testwait.Eventually(r.t, fmt.Sprintf("the boot's launch of %s, which the burst lets out", token), func() bool {
		c = r.claim(token)
		return len(r.rt.launchesOf(token)) == 1 && c.State == supervise.StateLaunching && c.Locator != nil
	})
	r.handle(token, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now()}})
	testwait.Eventually(r.t, fmt.Sprintf("the relaunch of %s to wait in the pacing", token), func() bool {
		return slices.ContainsFunc(r.state().WakesWaiting, func(w api.WakeWaiting) bool { return w.Claim == token })
	})
	if launched := r.rt.launchesOf(token); len(launched) != 1 {
		r.t.Fatalf("%s was launched %d times, want the boot's one launch: its relaunch waits in the pacing", token, len(launched))
	}
}

func (r *pauseDaemonRig) pauseProject() api.PauseView {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: pauseRigReason}, true)
	if status != http.StatusOK {
		r.t.Fatalf("the operator's pause = %d; body %s", status, body)
	}
	var answer api.ProjectPauseResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		r.t.Fatalf("decode the pause %s: %v", body, err)
	}
	return answer.Pause
}

func (r *pauseDaemonRig) openLegacyPauseStop(id int64, token claim.Token) supervise.RequestEnd {
	r.t.Helper()
	pause, err := r.st.PauseByID(r.ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	stop := pauseStopClaimOf(r.claim(token))
	err = store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		opened, err := store.OpenPauseStopTx(ctx, tx, pause, stop, r.clock.Now().UTC())
		if err != nil {
			return err
		}
		if !opened {
			return fmt.Errorf("legacy pause %d had a stop for %s before the fixture opened it", id, token)
		}
		return nil
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return supervise.RequestEnd{Claim: token, Pause: id, Reason: "the earlier daemon requested the stop"}
}

func (r *pauseDaemonRig) runLegacyPauseStop(id int64, token claim.Token) {
	r.t.Helper()
	r.handle(token, r.openLegacyPauseStop(id, token))
	r.awaitState(token, supervise.StateQueued, "the earlier daemon's stop has ended")
	if _, err := r.st.EndPauseStop(r.ctx, id, token, store.PauseStopStopped, r.clock.Now().UTC()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *pauseDaemonRig) resumeProject() api.ProjectResumeResponse {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("the operator's resume = %d; body %s", status, body)
	}
	var answer api.ProjectResumeResponse
	if err := json.Unmarshal(body, &answer); err != nil {
		r.t.Fatalf("decode the resume %s: %v", body, err)
	}
	return answer
}

func (r *pauseDaemonRig) advanceTicked(trace *rigTrace, d time.Duration, broken func() string) {
	r.t.Helper()
	r.clock.advance(d)
	r.awaitPodPass(trace, r.clock.Now())
	var fault string
	if testwait.Holds(2*pauseRigTick, testwait.Poll, func() bool {
		fault = broken()
		return fault != ""
	}) {
		r.t.Fatal(fault)
	}
}

func (r *pauseDaemonRig) awaitPodPass(trace *rigTrace, at time.Time) {
	r.t.Helper()
	r.eventually("a whole pod pass at "+at.UTC().Format(time.RFC3339Nano)+" or later", func() bool {
		trace.readable(r.t)
		return trace.tickedSince(at) >= 2
	})
}

func (r *pauseDaemonRig) awaitLanePass(trace *rigTrace, issue string, kind record.OutboxKind) {
	r.t.Helper()
	key := record.LaneKey{Issue: issue, Lane: record.LaneOf(kind)}
	listed := trace.passes(key).listed
	r.eventually(fmt.Sprintf("a pass of %s's %s lane begun after list %d", issue, key.Lane, listed), func() bool {
		trace.readable(r.t)
		return trace.passes(key).ended > listed
	})
}

func (r *pauseDaemonRig) settled(token claim.Token) {
	r.t.Helper()
	claimSettled(r.t, r.supervisor(), token)
}

func claimSettled(t *testing.T, sup *supervisor, token claim.Token) {
	t.Helper()
	handled := make(chan struct{})
	sup.drained(token, handled)
	testwait.Receive(t, "the events posted to "+string(token)+" handled", handled)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatalf("the daemon supervises no machine of %s", token)
	}
	waited := make(chan struct{})
	go func() {
		machine.Wait()
		close(waited)
	}()
	testwait.Receive(t, "the work of "+string(token)+"'s machine ended", waited)
}

func (r *pauseDaemonRig) awaitFullSweep() {
	r.t.Helper()
	before := len(r.rt.CallsOf("ReconcileOrphans"))
	r.eventually("a whole pass of the daemon's sweep after this moment", func() bool {
		return len(r.rt.CallsOf("ReconcileOrphans")) >= before+2
	})
}

func (r *pauseDaemonRig) eventually(what string, holds func() bool) {
	r.t.Helper()
	if r.waitFor != nil {
		r.waitFor(what, holds)
		return
	}
	testwait.Eventually(r.t, what, holds)
}

func (r *pauseDaemonRig) lines(msg string) []map[string]any {
	var found []map[string]any
	for line := range strings.Lines(r.logs.String()) {
		if !strings.Contains(line, msg) {
			continue
		}
		entry := map[string]any{}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			r.t.Fatalf("decode log line %q: %v", line, err)
		}
		if entry["msg"] == msg {
			found = append(found, entry)
		}
	}
	return found
}

func (r *pauseDaemonRig) linesOf(msg string, token claim.Token) []map[string]any {
	var of []map[string]any
	for _, line := range r.lines(msg) {
		if line["claim"] == string(token) {
			of = append(of, line)
		}
	}
	return of
}

func (r *pauseDaemonRig) mark() int { return len(r.logs.String()) }

func (r *pauseDaemonRig) linesAfter(mark int, msg string) []map[string]any {
	var found []map[string]any
	for line := range strings.Lines(r.logs.String()[mark:]) {
		if !strings.Contains(line, msg) {
			continue
		}
		entry := map[string]any{}
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			r.t.Fatalf("decode log line %q: %v", line, err)
		}
		if entry["msg"] == msg {
			found = append(found, entry)
		}
	}
	return found
}

func (r *pauseDaemonRig) dialShim(bootToken string) *shim {
	r.t.Helper()
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	conn, err := net.Dial("tcp", strings.TrimPrefix(address, "tcp://"))
	if err != nil {
		r.t.Fatalf("dial the worker stream %s: %v", address, err)
	}
	r.t.Cleanup(func() { _ = conn.Close() })
	s := &shim{t: r.t, conn: conn, lines: bufio.NewReader(conn), writer: shimwire.NewWriter(conn)}
	s.send(shimwire.Hello2{BootToken: bootToken})
	if frame := s.next(); frame.FrameType() != shimwire.TypeHelloAck {
		r.t.Fatalf("the daemon answered the hello with %#v, want hello_ack", frame)
	}
	return s
}

func (r *pauseDaemonRig) controllerUp() *shim {
	sh, _ := r.controllerUpWithSecret()
	return sh
}

func (r *pauseDaemonRig) controllerUpWithSecret() (*shim, string) {
	r.t.Helper()
	token := r.controller()
	launch := controllerLaunched(r.t, r.rt.Runtime, token)
	sh := r.dialShim(launch.BootToken)
	r.awaitState(token, supervise.StateShimConnected, "the controller's shim said hello")
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_controller", OmpSessionFile: "/sessions/ses_controller.jsonl",
		AgentID: "ses_controller", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		r.t.Fatalf("register the controller = %d; body %s", status, body)
	}
	var registration api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		r.t.Fatalf("decode the controller's registration %s: %v", body, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_controller", Secret: registration.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		r.t.Fatalf("the controller's ready = %d; body %s", status, body)
	}
	r.takeTurn(sh, ControllerStartMessage)
	r.awaitState(token, supervise.StateIdle, "the controller's start turn has ended")
	return sh, registration.Secret
}

func (r *pauseDaemonRig) takeTurn(sh *shim, want string) {
	r.t.Helper()
	prompt := r.startTurn(sh, want)
	sh.send(shimwire.AgentEnd{})
	sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
}

func (r *pauseDaemonRig) startTurn(sh *shim, want string) shimwire.Prompt {
	r.t.Helper()
	prompt := sh.prompt()
	if !strings.HasSuffix(prompt.Message, want) {
		r.t.Fatalf("the agent was prompted %q, want a prompt ending %q", prompt.Message, want)
	}
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{})
	return prompt
}

func (r *pauseDaemonRig) deliver(token claim.Token, task string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver", api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK && status != http.StatusAccepted {
		r.t.Fatalf("the operator's delivery to %s = %d; body %s", token, status, body)
	}
}

func (r *pauseDaemonRig) state() api.State {
	r.t.Helper()
	return r.d.state()
}

func (r *pauseDaemonRig) count(sql string, args ...any) int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, sql, args...).Scan(&n); err != nil {
		r.t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

func (r *pauseDaemonRig) enqueue(issue string, payload record.OutboxPayload) int64 {
	r.t.Helper()
	row, err := record.NewOutboxRow(issue, payload, r.dueNow())
	if err != nil {
		r.t.Fatalf("build the outbox row of %s: %v", issue, err)
	}
	var id int64
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = r.records.EnqueueID(r.ctx, tx, row)
		return err
	}); err != nil {
		r.t.Fatalf("queue the outbox row of %s: %v", issue, err)
	}
	return id
}

func (r *pauseDaemonRig) outboxRows(issue string) map[int64]string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind || '/' || coalesce(payload->>'kind', payload->>'op', '') from outbox where issue = $1`, issue)
	if err != nil {
		r.t.Fatalf("read the outbox rows of %s: %v", issue, err)
	}
	defer rows.Close()
	found := map[int64]string{}
	for rows.Next() {
		var id int64
		var what string
		if err := rows.Scan(&id, &what); err != nil {
			r.t.Fatalf("read the outbox rows of %s: %v", issue, err)
		}
		found[id] = what
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the outbox rows of %s: %v", issue, err)
	}
	return found
}

func (r *pauseDaemonRig) recordOf(key string) *record.Issue {
	r.t.Helper()
	var recorded *record.Issue
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		recorded, err = r.records.Issue(r.ctx, tx, key)
		return err
	}); err != nil {
		r.t.Fatalf("read the record of %s: %v", key, err)
	}
	return recorded
}

func (r *pauseDaemonRig) dueNow() time.Time {
	at := time.Now().UTC()
	if now := r.clock.Now().UTC(); now.Before(at) {
		at = now
	}
	return at
}

func (r *pauseDaemonRig) makeDue(kind record.OutboxKind, issues ...string) int {
	r.t.Helper()
	of := fmt.Sprintf("the %s rows of %s", kind, strings.Join(issues, ", "))
	r.eventually("no lane to hold "+of, func() bool {
		return r.count(`select count(*) from outbox where kind = $1 and issue = any($2) and lease_token <> ''`, string(kind), issues) == 0
	})
	moved, err := r.pool.Exec(r.ctx, `update outbox set next_at = least(now(), $3) - interval '1 minute' where kind = $1 and issue = any($2)`,
		string(kind), issues, r.clock.Now().UTC())
	if err != nil {
		r.t.Fatalf("make %s due: %v", of, err)
	}
	return int(moved.RowsAffected())
}

func (r *pauseDaemonRig) later() time.Time {
	now, wall := r.clock.Now().UTC(), time.Now().UTC()
	if wall.After(now) {
		return wall
	}
	return now
}

func (r *pauseDaemonRig) startRows(issue string, role claim.Role) []string {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select coalesce(payload->>'wakeKind', ''), coalesce(payload->>'pause', '0') from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2 order by id`, issue, string(role))
	if err != nil {
		r.t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	defer rows.Close()
	var starts []string
	for rows.Next() {
		var kind, pause string
		if err := rows.Scan(&kind, &pause); err != nil {
			r.t.Fatal(err)
		}
		starts = append(starts, kind+"/"+pause)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	return starts
}

func heldIn(held []api.PauseHeldView, kind string, issue string) []api.PauseHeldView {
	var of []api.PauseHeldView
	for _, row := range held {
		if row.Issue == issue && row.Kind == kind {
			of = append(of, row)
		}
	}
	return of
}
