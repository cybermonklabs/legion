package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	// testProject is the claim project token (Options.Project): claim tokens, tree lifecycles and
	// the controller record are keyed by it.
	testProject = "legion"
	// testDispatchProject is the Dispatch project key (Options.DispatchProject) the same project's
	// issues and mirror rows are filed under. It deliberately differs from testProject, as a
	// deployment's two always do — Dispatch keys are uppercase and the claim token is their
	// lowercase — so a route that reads a Dispatch-keyed row with the claim token finds nothing
	// and its test fails instead of passing on one string that happens to serve as both.
	testDispatchProject = "LEGION"
	testOperatorToken   = "operator-bearer-for-tests"
)

// testPromptAgents is what the harness's server answers as the task agents a role's prompts
// dispatch (Options.PromptAgents).
var testPromptAgents = []string{"deep-worker", "oracle", "plan-gap-analyst"}

// testStore is a migrated database of the test's own on the devbox or CI Postgres, cloned from
// the package's template: the routes are held to what a real store records, and tests never see
// each other's rows.
func testStore(t *testing.T) *store.Store {
	t.Helper()
	return testpg.CloneStore(t, "legion_api_test")
}

func snapshotClaims(ctx context.Context, st *store.Store, project string) ([]supervise.Claim, error) {
	return testpg.ClaimSnapshot(ctx, st, project)
}

func snapshotClaimsTx(ctx context.Context, st *store.Store, tx pgx.Tx, project string) ([]supervise.Claim, error) {
	return testpg.ClaimSnapshotTx(ctx, st, tx, project)
}

// stillClock is time that never moves: a machine's timers are armed and never fire, so a route
// test sees only what its own requests did.
type stillClock struct{}

func (stillClock) Now() time.Time { return time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC) }

func (stillClock) AfterFunc(time.Duration, func()) supervise.Cancel { return stopped{} }

func (stillClock) At(time.Time, func()) supervise.Cancel { return stopped{} }

func (stillClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

type stopped struct{}

func (stopped) Stop() bool { return true }

// fixedSpecs is a launch the fake runtime accepts: the machine fills in who it is for.
type fixedSpecs struct{}

func (fixedSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Prompt: runtime.PromptParts{RolePromptPaths: []string{"/dev/null"}}}, nil
}

// testSupervisor is the daemon's claim directory as the routes see it, over real machines and a
// real store.
type testSupervisor struct {
	ctx      context.Context
	deps     supervise.Deps
	store    *store.Store
	mu       sync.Mutex
	machines map[claim.Token]*supervise.Machine
	prompts  map[claim.Token]string
	// stepErr is what the step read answers instead of the store's record, for a test about a
	// refused read (refuseStep); nil while the store answers.
	stepErr error
	// read is each claims read a route made of the store, in order, as `<read>(<arguments>)`: what
	// a test holds a route to, beside the answer it gives (claimsReads).
	read []string
	// beforeCreate and beforeMachine, when set, run once, before the next Create and the next
	// Machine lookup: a test about a route whose read of the record a fact overtakes commits that
	// fact there, between the route's read and the claim it acts on.
	beforeCreate, beforeMachine func()
	onRelease                   func()
}

// raisedRefresh is one stale-plugin refresh a route raised (Options.RaiseStaleRefresh): the claim
// and the trigger.
type raisedRefresh struct {
	token   claim.Token
	trigger string
}

// noteRead records one claims read a route made (testSupervisor.read).
func (s *testSupervisor) noteRead(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = append(s.read, fmt.Sprintf(format, args...))
}

// claimsReads is every claims read the routes made of the store since the last call, and forgets
// them.
func (s *testSupervisor) claimsReads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	read := s.read
	s.read = nil
	return read
}

// once takes the hook *at, clearing it, under the supervisor's lock, so it runs on one call alone.
func (s *testSupervisor) once(at *func()) func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	hook := *at
	*at = nil
	return hook
}

func (s *testSupervisor) Machine(token claim.Token) (*supervise.Machine, bool) {
	if hook := s.once(&s.beforeMachine); hook != nil {
		hook()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.machines[token]
	return m, ok
}

func (s *testSupervisor) MachineOf(_ context.Context, token claim.Token) (*supervise.Machine, func(), bool, error) {
	m, ok := s.Machine(token)
	if !ok {
		return nil, nil, false, nil
	}
	return m, func() {
		s.mu.Lock()
		hook := s.onRelease
		s.mu.Unlock()
		if hook != nil {
			hook()
		}
	}, true, nil
}

func (s *testSupervisor) Create(ctx context.Context, c supervise.Claim, rolePrompt string) (*supervise.Machine, func(), bool, error) {
	if hook := s.once(&s.beforeCreate); hook != nil {
		hook()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if m, ok := s.machines[c.Token]; ok {
		return m, func() {}, false, nil
	}
	bound, err := s.deps.Store.AdmitClaim(ctx, c)
	if err != nil {
		return nil, nil, false, err
	}
	c = bound
	m, err := supervise.NewMachine(s.ctx, s.deps, c)
	if err != nil {
		return nil, nil, false, err
	}
	s.machines[c.Token] = m
	s.prompts[c.Token] = rolePrompt
	return m, func() {}, true, nil
}

// restart rebuilds a claim's machine from the store, as a daemon restart re-adopting it does:
// everything the machine held only in memory is gone.
func (s *testSupervisor) restart(t *testing.T, token claim.Token) *supervise.Machine {
	t.Helper()
	c, found, err := s.store.ClaimOfProject(s.ctx, testProject, token)
	if err != nil {
		t.Fatalf("read the claims: %v", err)
	}
	if !found {
		t.Fatalf("no stored claim for %s", token)
	}
	m, err := supervise.NewMachine(s.ctx, s.deps, c)
	if err != nil {
		t.Fatalf("rebuild the machine: %v", err)
	}
	s.mu.Lock()
	s.machines[token] = m
	s.mu.Unlock()
	return m
}

// The claims reads, each the store's own with the harness's project in SQL, as the daemon's
// supervisor reads them (internal/daemon's supervisor), and each recorded (noteRead).

func (s *testSupervisor) ShownClaims(ctx context.Context) ([]supervise.Claim, error) {
	s.noteRead("ShownClaims()")
	return s.store.ShownClaims(ctx, testProject, testDispatchProject, time.Now().UTC())
}

func (s *testSupervisor) ShownClaimsPage(ctx context.Context, after claim.Token, limit int) ([]supervise.Claim, bool, error) {
	s.noteRead("ShownClaimsPage(%s, %d)", after, limit)
	return s.store.ShownClaimsPage(ctx, testProject, testDispatchProject, time.Now().UTC(), after, limit)
}

func (s *testSupervisor) ClaimOfProject(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.noteRead("ClaimOfProject(%s)", token)
	return s.store.ClaimOfProject(ctx, testProject, token)
}

func (s *testSupervisor) IssueClaims(ctx context.Context, issue string) ([]supervise.Claim, error) {
	s.noteRead("IssueClaims(%s)", issue)
	return s.store.IssueClaims(ctx, testProject, issue)
}

func (s *testSupervisor) TreeLiveClaims(ctx context.Context, tree string) ([]supervise.Claim, error) {
	s.noteRead("TreeLiveClaims(%s)", tree)
	return s.store.TreeLiveClaims(ctx, testProject, tree)
}

func (s *testSupervisor) GrantClaim(ctx context.Context, issue, tree, session string) (supervise.Claim, bool, error) {
	s.noteRead("GrantClaim(%s, %s, %s)", issue, tree, session)
	return s.store.GrantClaim(ctx, testProject, issue, tree, session)
}

func (s *testSupervisor) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.noteRead("ReadClaim(%s)", token)
	return s.store.ReadClaim(ctx, token)
}

// Step is the narrow read behind every operator answer about one claim, the store's own
// (store.Store.ClaimStep), unless a test has had the store refuse it (refuseStep).
func (s *testSupervisor) Step(ctx context.Context, token claim.Token) (supervise.StepRecord, error) {
	s.mu.Lock()
	refused := s.stepErr
	s.mu.Unlock()
	if refused != nil {
		return supervise.StepRecord{}, refused
	}
	return s.store.ClaimStep(ctx, token)
}

// refuseStep has every later read of one claim's step record fail with err, as a store that
// refuses that narrow read does. The claims read the listing makes is a different read and is
// left alone: a route about one claim makes this one and no other.
func (s *testSupervisor) refuseStep(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stepErr = err
}

type harness struct {
	t          *testing.T
	ctx        context.Context
	store      *store.Store
	runtime    *fake.Runtime
	conns      *fake.Conns
	tokens     *BootTokens
	supervisor *testSupervisor
	handler    http.Handler
	// rankHandlers is the server's handler chain used to answer rank asks after a request.
	rankHandlers []intake.Handler
	// readied is each claim ClaimReady was told of, in order.
	readied *[]supervise.Claim
	// reported is each capability report CapabilityReported was told of, in order, and
	// reportedContextErr the Err of the context each was told on, so a test can see whether that
	// context was the agent's request's or one that outlives its connection.
	reported           *[]capabilities.Report
	reportedContextErr *[]error
	// roleHolders is each claim RoleHoldersChanged was told of, in order, as the route handed it
	// over, and roleHoldersErr what the hook answers: nil takes the call, an error is a queue the
	// store refused.
	roleHolders    *[]supervise.Claim
	roleHoldersErr *error
	// podUpdateRounds is what Options.PodUpdateRounds answers, which a test writes before it lists
	// the claims: the sweep that fills it in production is the daemon's, which this package has
	// none of.
	podUpdateRounds *PodUpdateRounds
	// handoffs is the Dispatch a completion route's harness writes handoff records to
	// (newHandoffHarness), which keeps each record it wrote; nil for a harness serving no completion.
	handoffs *statusRecorder
	// completions is the workflow core's runner the harness's server applies a completion through
	// (Options.Completions), which a test that applies a completion itself applies it through too
	// (applyCompletion); nil for a harness whose server has none.
	completions workflowcore.CompletionRunner
	// serverLog is every line the server's own logger wrote (Options.Log), as text.
	serverLog *lockedLog
	// raised is each stale-plugin refresh a route raised (Options.RaiseStaleRefresh), in order. The
	// daemon's raise posts the claim's machine its refresh; this one hands it to no machine, so a
	// test reads what the route asked of the daemon, and no decision of the machine's follows.
	raised *[]raisedRefresh
}

// lockedLog is a text log a handler writes while a test reads it.
type lockedLog struct {
	testlog.Buffer
}

// lines is every line of the log that holds each of parts.
func (l *lockedLog) lines(parts ...string) []string {
	var matched []string
	for _, line := range strings.Split(l.String(), "\n") {
		hit := line != ""
		for _, part := range parts {
			hit = hit && strings.Contains(line, part)
		}
		if hit {
			matched = append(matched, line)
		}
	}
	return matched
}

func newHarness(t *testing.T) *harness {
	return newHarnessDeps(t, true)
}

// newHarnessUnrelaunchable is newHarness's negative control for the stale-caller refusals
// (LEGION-164): its supervise deps can relaunch nothing (Kubernetes's degraded mode, no
// plugin source known), so the server's own PluginRelaunchable is false too — the claim it names
// is never refused on this account, whatever contract it is recorded at.
func newHarnessUnrelaunchable(t *testing.T) *harness {
	return newHarnessDeps(t, false)
}

// newHarnessDeps is newHarness with control over whether this daemon can relaunch a stale-plugin
// claim at all (PluginRelaunchable, wired identically onto supervise.Deps and Options so the two
// always agree, as daemon_supervision.go and daemon_api.go wire them in production). PluginContract
// is always this daemon's own (DaemonAPIVersion): the stale-plugin trigger lives in
// internal/supervise, exercised by its own tests.
func newHarnessDeps(t *testing.T, relaunchable bool) *harness {
	return newHarnessIn(t, relaunchable, plan.Deployment{})
}

// newHarnessIn is newHarnessDeps for a deployment that defines the roles of deployment beside
// Legion's own (Options.Deployment); the zero deployment is Legion's own roles alone, as
// newHarness has it.
func newHarnessIn(t *testing.T, relaunchable bool, deployment plan.Deployment) *harness {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st := testStore(t)
	tokens := NewBootTokens(st)
	rt, conns := fake.NewRuntime(), fake.NewConns()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	sup := &testSupervisor{
		ctx: ctx,
		deps: supervise.Deps{
			Runtime: rt, Conns: conns, Store: tokens.Recording(st), Specs: fixedSpecs{}, Clock: stillClock{}, Log: quiet,
			Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2},
			Timeouts: supervise.Timeouts{
				Boot: time.Minute, RegistrationIntervals: 3, RPC: 5 * time.Second, Probe: 30 * time.Second, Stop: 10 * time.Second, LaunchBackoff: time.Millisecond,
			},
			PluginContract:     DaemonAPIVersion(),
			PluginRelaunchable: relaunchable,
			RefreshGate:        supervise.NewRefreshGate(0),
			// The daemon's own wiring: a tree a workflow issue backs does not close here.
			TreeClosable: func(ctx context.Context, c supervise.Claim) (bool, error) {
				var issue *record.Issue
				if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					var err error
					issue, err = record.NewStore().Issue(ctx, tx, c.Tree)
					return err
				}); err != nil {
					return false, err
				}
				return issue == nil, nil
			},
		},
		store:    st,
		machines: map[claim.Token]*supervise.Machine{},
		prompts:  map[claim.Token]string{},
	}
	readied := &[]supervise.Claim{}
	reported, reportedContextErr := &[]capabilities.Report{}, &[]error{}
	roleHolders, roleHoldersErr := &[]supervise.Claim{}, new(error)
	rounds := &PodUpdateRounds{}
	serverLog := &lockedLog{}
	raised := &[]raisedRefresh{}
	h := &harness{
		t: t, ctx: ctx, store: st, runtime: rt, conns: conns, tokens: tokens, supervisor: sup,
		readied:            readied,
		reported:           reported,
		reportedContextErr: reportedContextErr,
		roleHolders:        roleHolders,
		roleHoldersErr:     roleHoldersErr,
		podUpdateRounds:    rounds,
		serverLog:          serverLog,
		raised:             raised,
	}
	server := NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: sup, BootTokens: tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: st,
		Log:  slog.New(slog.NewTextHandler(serverLog, nil)),
		Pool: st.Pool(), Record: record.NewStore(), Releaser: rt, Trees: st, ReleaseRecords: st, ClaimActivity: st,
		PluginRelaunchable: relaunchable, Deployment: deployment,
		ClaimReady:      func(c supervise.Claim) { *readied = append(*readied, c) },
		PromptAgents:    testPromptAgents,
		PodUpdateRounds: func() PodUpdateRounds { return *rounds },
		RaiseStaleRefresh: func(_ context.Context, token claim.Token, trigger string) {
			*raised = append(*raised, raisedRefresh{token: token, trigger: trigger})
		},
		CapabilityReported: func(ctx context.Context, _ supervise.Claim, report capabilities.Report) {
			*reported = append(*reported, report)
			*reportedContextErr = append(*reportedContextErr, ctx.Err())
		},
		RoleHoldersChanged: func(_ context.Context, c supervise.Claim) error {
			*roleHolders = append(*roleHolders, c)
			return *roleHoldersErr
		},
	})
	h.handler = server.Handler
	return h
}

// serveWith installs a server whose rank asks the harness also answers, and whose completion
// runner a test applies its own completions through (applyCompletion).
func (h *harness) serveWith(options Options) {
	h.rankHandlers = options.Handlers
	h.completions = options.Completions
	h.handler = NewServer("127.0.0.1", 8437, options).Handler
}

// workflowCompletions is the workflow core's runner over engine's writes and records on h's store,
// as the daemon wires it into Options.Completions.
func workflowCompletions(h *harness, records record.Store, engine *workflow.Engine) workflowcore.CompletionRunner {
	return coreRunner(h.store.Pool(), records, engine)
}

// coreRunner is the workflow core's runner over engine's writes and records on pool. engine raises
// its own events through the door it was built with (workflowtest.Core), which applies the same core
// in the fact's transaction.
func coreRunner(pool *store.Pool, records record.Store, engine *workflow.Engine) workflowcore.CompletionRunner {
	return workflowcore.Runner(pool, workflowcore.New(records, engine))
}

// applyCompletion applies fact under key as the completion route applies it (answerCompletion):
// through h's completion runner (workflowcore.Completion), then handlers, in one fact.
func (h *harness) applyCompletion(key string, fact intake.HandoffComplete, handlers ...intake.Handler) (intake.Result, error) {
	h.t.Helper()
	if h.completions == nil {
		h.t.Fatal("the harness's server has no completion runner to apply a completion through")
	}
	return intake.ApplyFact(context.Background(), h.store.Pool(), "api", key, fact,
		append([]intake.Handler{workflowcore.Completion(h.completions, key)}, handlers...)...)
}

// request sends one request through the server's own handler. A nil body sends none; a string is
// sent as it is, anything else as its JSON.
// After the server answers, the harness settles owed passes and answers the chain's rank asks.
func (h *harness) request(method, target string, body any, header http.Header) *httptest.ResponseRecorder {
	h.t.Helper()
	recorder := h.requestUnsettled(method, target, body, header)
	settleOwedPasses(h.t, h.store.Pool(), h.rankHandlers...)
	testrank.Drain(h.t, h.store.Pool(), h.rankHandlers...)
	return recorder
}

// requestUnsettled runs the route without the timer's or rank reader's work.
func (h *harness) requestUnsettled(method, target string, body any, header http.Header) *httptest.ResponseRecorder {
	h.t.Helper()
	var reader io.Reader
	switch body := body.(type) {
	case nil:
	case string:
		reader = bytes.NewBufferString(body)
	default:
		encoded, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("encode the request body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	req := httptest.NewRequest(method, target, reader)
	for name, values := range header {
		req.Header[name] = values
	}
	recorder := httptest.NewRecorder()
	h.handler.ServeHTTP(recorder, req)
	return recorder
}

func (h *harness) operator(method, target string, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(method, target, body, http.Header{"Authorization": {"Bearer " + testOperatorToken}})
}

// treeCleanup is whether tree's cleanup was reserved, and whether it was confirmed.
func (h *harness) treeCleanup(tree string) (started, confirmed bool) {
	h.t.Helper()
	if err := h.store.Pool().QueryRow(h.ctx, `select cleanup_started, cleanup_confirmed_at is not null from tree_lifecycles
		where project = $1 and tree = $2`, testProject, tree).Scan(&started, &confirmed); err != nil {
		h.t.Fatalf("read the lifecycle of %s: %v", tree, err)
	}
	return started, confirmed
}

// launch creates a claim the way the spawn route does and launches it, returning its token and
// the boot token its launch minted.
func (h *harness) launch(issue string, role claim.Role) (claim.Token, string) {
	h.t.Helper()
	return h.launchIn(issue, issue, role)
}

// launchIn is launch for an issue of tree: a sub-architect or a worker on a child. The tree's
// lifecycle is opened first under the workflow's own authority, as admission's promotion of the
// root opens it: that row is what says the tree runs (record.TreeLive), so a fixture whose tree
// must be live opens it the way the daemon does. A test about a tree the operator holds opens
// its own row under that authority instead.
func (h *harness) launchIn(tree, issue string, role claim.Role) (claim.Token, string) {
	h.t.Helper()
	token, err := claim.NewToken(testProject, issue, role)
	if err != nil {
		h.t.Fatalf("token: %v", err)
	}
	return h.launchAs(tree, issue, role, token)
}

// launchAs is launchIn of the claim token of role on issue, which may be another agent's of the
// role than the role's own, such as a numbered agent's (claim.AgentToken).
func (h *harness) launchAs(tree, issue string, role claim.Role, token claim.Token) (claim.Token, string) {
	h.t.Helper()
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, tree, treelifecycle.AuthorityWorkflow); err != nil {
		h.t.Fatalf("open the lifecycle of %s: %v", tree, err)
	}
	m, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Tree: tree, Issue: issue, Role: role, State: supervise.StateQueued,
	}, "role prompt")
	if err != nil {
		h.t.Fatalf("create %s: %v", token, err)
	}
	if err := m.Handle(h.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		h.t.Fatalf("spawn %s: %v", token, err)
	}
	return token, h.bootToken(token)
}

// bootToken is the boot token the claim's latest launch carried.
func (h *harness) bootToken(token claim.Token) string {
	h.t.Helper()
	calls := h.runtime.Calls()
	for i := len(calls) - 1; i >= 0; i-- {
		if (calls[i].Method == "Spawn" || calls[i].Method == "Resume") && calls[i].Spec.Claim == token {
			return calls[i].Spec.BootToken
		}
	}
	h.t.Fatalf("no launch of %s was made", token)
	return ""
}

// relaunch has the claim's process found gone, so the machine launches it again at the next
// generation, and returns the new launch's boot token.
func (h *harness) relaunch(token claim.Token) string {
	h.t.Helper()
	m, _ := h.supervisor.Machine(token)
	loc := m.Claim().Locator
	if loc == nil {
		h.t.Fatalf("%s has no process to lose", token)
	}
	if err := m.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *loc, Kind: runtime.Gone}}); err != nil {
		h.t.Fatalf("lose %s's process: %v", token, err)
	}
	return h.bootToken(token)
}

// stored is token's claim as the store holds it, whatever claim project it is written under.
func (h *harness) stored(token claim.Token) supervise.Claim {
	h.t.Helper()
	c, found, err := h.store.ReadClaim(h.ctx, token)
	if err != nil {
		h.t.Fatalf("read claim %s: %v", token, err)
	}
	if !found {
		h.t.Fatalf("the store holds no claim %s", token)
	}
	return c
}

// recordIssue writes a workflow issue standing at its Phase, as the workflow's moves would have
// left it there (recordtest.SeedAt).
func (h *harness) recordIssue(issue record.Issue) {
	h.t.Helper()
	recordtest.Seed(h.t, h.store.Pool(), issue, issue.Phase)
}

func (h *harness) register(bootToken, session string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: bootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: "agent-" + session, PluginContract: DaemonAPIVersion(),
	}, nil)
}

// registered registers session on the launch bootToken names and returns what the agent learned.
func (h *harness) registered(bootToken, session string) claim.RegisterResponse {
	h.t.Helper()
	recorder := h.register(bootToken, session)
	if recorder.Code != http.StatusOK {
		h.t.Fatalf("register %s = %d, want 200; body %s", session, recorder.Code, recorder.Body)
	}
	var response claim.RegisterResponse
	decodeInto(h.t, recorder, &response)
	return response
}

// ready registers session on the claim's latest launch and has its agent say it is ready, at the
// generation that launch carried.
func (h *harness) ready(token claim.Token, session string, generation uint64) {
	h.t.Helper()
	registered := h.registered(h.bootToken(token), session)
	if recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: generation,
	}, nil); recorder.Code != http.StatusNoContent {
		h.t.Fatalf("ready %s at generation %d = %d; body %s", token, generation, recorder.Code, recorder.Body)
	}
}

// registerContract registers session on the launch bootToken names, declaring contract as the
// plugin's. A current contract (DaemonAPIVersion) is accepted, returning what the agent learned,
// exactly as registered does. A contract that differs is recorded too — register writes
// PluginContract before supervise.staleRegistration decides anything — but a harness whose
// supervise deps can relaunch it (relaunchable true) relaunches that claim onto the current
// contract at once and refuses the registration itself with the 409 pi-legion exits on, so the
// caller gets no secret for it; a harness built with no relaunch (newHarnessUnrelaunchable)
// records the stale contract and answers 200 instead, since nothing here relaunches it.
func (h *harness) registerContract(bootToken, session string, contract int, relaunchable bool) claim.RegisterResponse {
	h.t.Helper()
	recorder := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: bootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: "agent-" + session, PluginContract: contract,
	}, nil)
	want := http.StatusOK
	if contract != DaemonAPIVersion() && relaunchable {
		want = http.StatusConflict
	}
	if recorder.Code != want {
		h.t.Fatalf("register %s at contract %d = %d, want %d; body %s", session, contract, recorder.Code, want, recorder.Body)
	}
	if want != http.StatusOK {
		return claim.RegisterResponse{}
	}
	var response claim.RegisterResponse
	decodeInto(h.t, recorder, &response)
	return response
}

// makeStale seeds token's claim as the API's stale-caller rule reads it: recorded at contract
// rather than the daemon's own, live and holding a capability — exactly the window between the
// daemon finding a process stale (at boot, or at the registration that recorded the mismatch) and
// its relaunch taking effect (supervise.refreshPlugin, supervise.staleRegistration), before
// Machine.persist clears the capability a relaunched claim never keeps (supervise.HoldsCapability). The
// claim is written to the store directly and the machine rebuilt from it (testSupervisor.restart),
// as a daemon restart re-adopting a claim recorded this way would.
func (h *harness) makeStale(t *testing.T, token claim.Token, session, secret string, contract int) {
	t.Helper()
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	c := machine.Claim()
	c.Session = session
	c.CapabilityHash = secretHash(secret)
	c.PluginContract = contract
	if err := h.store.PutClaim(context.Background(), c); err != nil {
		t.Fatalf("seed a stale claim for %s: %v", token, err)
	}
	h.supervisor.restart(t, token)
}

func decodeInto(t *testing.T, recorder *httptest.ResponseRecorder, into any) {
	t.Helper()
	decoder := json.NewDecoder(recorder.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		t.Fatalf("decode the body: %v", err)
	}
}

// wantRefusal holds a response to the status and the sentence of one refusal.
func wantRefusal(t *testing.T, recorder *httptest.ResponseRecorder, status int, message string) {
	t.Helper()
	if recorder.Code != status {
		t.Fatalf("status = %d, want %d; body %s", recorder.Code, status, recorder.Body)
	}
	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode the refusal %s: %v", recorder.Body, err)
	}
	if body["error"] != message {
		t.Fatalf("refusal = %q, want %q", body["error"], message)
	}
	if len(body) != 1 {
		t.Fatalf("refusal body %s carries more than its sentence", recorder.Body)
	}
}

func sortedTokens(claims []OperatorClaim) []string {
	tokens := make([]string, len(claims))
	for i, c := range claims {
		tokens[i] = string(c.Token)
	}
	sort.Strings(tokens)
	return tokens
}

// openTree opens tree's lifecycle under the workflow's authority, as admission's promotion of a
// root does. That row, and not a slot, is what says a tree runs (record.TreeLive) now that a
// slot counts one issue at work, so every fixture that seeds a running tree opens it. project is
// the Dispatch project key the tree's issues are recorded under.
func (h *harness) openTree(t *testing.T, project, tree string) {
	t.Helper()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatalf("project token of %s: %v", project, err)
	}
	if err := store.TransactScoped(context.Background(), h.store.Pool(), "open a tree", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().OpenTreeLifecycle(ctx, tx, token, tree, treelifecycle.AuthorityWorkflow)
		return err
	}); err != nil {
		t.Fatalf("open the tree lifecycle of %s: %v", tree, err)
	}
}

var owedPassDelivery atomic.Uint64

// settleOwedPasses applies the timer's fact for fixtures that run no daemon timer.
func settleOwedPasses(t testing.TB, pool store.TxPool, handlers ...intake.Handler) {
	t.Helper()
	for _, handler := range handlers {
		a, ok := handler.(*admit.Admission)
		if !ok {
			continue
		}
		for applied := 0; ; applied++ {
			owed, paid, last := a.OwedPasses()
			if owed <= paid {
				break
			}
			if applied == 3 {
				t.Fatalf("owed passes did not settle: owed %d, paid %d", owed, paid)
			}
			id := fmt.Sprintf("owed-pass:test:%d", owedPassDelivery.Add(1))
			if _, err := intake.ApplyFact(pg.Worker(t.Context(), pg.ClassAPI), pool, "owed-pass", id, intake.OwedPass{Since: last.Began}, handlers...); err != nil {
				t.Fatalf("apply %s: %v", id, err)
			}
		}
	}
}
