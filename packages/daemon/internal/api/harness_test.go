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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/capabilities"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testrank"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const (
	testProject         = "legion"
	testDispatchProject = "LEGION"
	testOperatorToken   = "operator-bearer-for-tests"
)

var testPromptAgents = []string{"deep-worker", "oracle", "plan-gap-analyst"}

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

type stillClock struct{}

func (stillClock) Now() time.Time { return time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC) }

func (stillClock) AfterFunc(time.Duration, func()) supervise.Cancel { return stopped{} }

func (stillClock) At(time.Time, func()) supervise.Cancel { return stopped{} }

func (stillClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

type stopped struct{}

func (stopped) Stop() bool { return true }

type fixedSpecs struct{}

func (fixedSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Prompt: runtime.PromptParts{RolePromptPaths: []string{"/dev/null"}}}, nil
}

type testSupervisor struct {
	ctx                         context.Context
	deps                        supervise.Deps
	store                       *store.Store
	mu                          sync.Mutex
	machines                    map[claim.Token]*supervise.Machine
	stepErr                     error
	read                        []string
	beforeCreate, beforeMachine func()
	onRelease                   func()
}

func (s *testSupervisor) noteRead(format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.read = append(s.read, fmt.Sprintf(format, args...))
}

func (s *testSupervisor) claimsReads() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	read := s.read
	s.read = nil
	return read
}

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

func (s *testSupervisor) KeyHolders(thumbprint string) []claim.Token {
	s.mu.Lock()
	defer s.mu.Unlock()
	var holders []claim.Token
	for token, m := range s.machines {
		if m.ProcessKey() == thumbprint {
			holders = append(holders, token)
		}
	}
	return holders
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

func (s *testSupervisor) Create(ctx context.Context, c supervise.Claim) (*supervise.Machine, func(), bool, error) {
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
	return m, func() {}, true, nil
}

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

func (s *testSupervisor) Step(ctx context.Context, token claim.Token) (supervise.StepRecord, error) {
	s.mu.Lock()
	refused := s.stepErr
	s.mu.Unlock()
	if refused != nil {
		return supervise.StepRecord{}, refused
	}
	return s.store.ClaimStep(ctx, token)
}

func (s *testSupervisor) refuseStep(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stepErr = err
}

type harness struct {
	t                  *testing.T
	ctx                context.Context
	store              *store.Store
	runtime            *fake.Runtime
	conns              *fake.Conns
	tokens             *BootTokens
	supervisor         *testSupervisor
	handler            http.Handler
	rankHandlers       []intake.Handler
	readied            *[]supervise.Claim
	reported           *[]capabilities.Report
	reportedContextErr *[]error
	roleHolders        *[]supervise.Claim
	roleHoldersErr     *error
	podUpdateRounds    *PodUpdateRounds
	handoffs           *statusRecorder
	completions        workflowcore.CompletionRunner
	serverLog          *lockedLog
}

type lockedLog struct {
	testlog.Buffer
	mu      sync.Mutex
	changed chan struct{}
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.Buffer.Write(p)
	if l.changed != nil {
		close(l.changed)
		l.changed = nil
	}
	return n, err
}

func (l *lockedLog) waitLines(t *testing.T, ctx context.Context, parts ...string) []string {
	t.Helper()
	for {
		l.mu.Lock()
		if lines := l.lines(parts...); len(lines) != 0 {
			l.mu.Unlock()
			return lines
		}
		if l.changed == nil {
			l.changed = make(chan struct{})
		}
		changed := l.changed
		l.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			t.Fatalf("wait for log line containing %q: %v", parts, ctx.Err())
		}
	}
}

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

func newHarnessUnrelaunchable(t *testing.T) *harness {
	return newHarnessDeps(t, false)
}

func newHarnessDeps(t *testing.T, relaunchable bool) *harness {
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
	}
	readied := &[]supervise.Claim{}
	reported, reportedContextErr := &[]capabilities.Report{}, &[]error{}
	roleHolders, roleHoldersErr := &[]supervise.Claim{}, new(error)
	rounds := &PodUpdateRounds{}
	serverLog := &lockedLog{}
	h := &harness{
		t: t, ctx: ctx, store: st, runtime: rt, conns: conns, tokens: tokens, supervisor: sup,
		readied:            readied,
		reported:           reported,
		reportedContextErr: reportedContextErr,
		roleHolders:        roleHolders,
		roleHoldersErr:     roleHoldersErr,
		podUpdateRounds:    rounds,
		serverLog:          serverLog,
	}
	server := NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: sup, BootTokens: tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: st,
		Log:  slog.New(slog.NewTextHandler(serverLog, &slog.HandlerOptions{Level: slog.LevelDebug})),
		Pool: st.Pool(), Record: record.NewStore(), Releaser: rt, Trees: st, ClaimActivity: st,
		PluginRelaunchable: relaunchable,
		ClaimReady:         func(c supervise.Claim) { *readied = append(*readied, c) },
		PromptAgents:       testPromptAgents,
		PodUpdateRounds:    func() PodUpdateRounds { return *rounds },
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

func (h *harness) serveWith(options Options) {
	h.rankHandlers = options.Handlers
	h.completions = options.Completions
	h.handler = NewServer("127.0.0.1", 8437, options).Handler
}

func workflowCompletions(h *harness, records record.Store, engine *workflow.Engine) workflowcore.CompletionRunner {
	return coreRunner(h.store.Pool(), records, engine)
}

func coreRunner(pool *store.Pool, records record.Store, engine *workflow.Engine) workflowcore.CompletionRunner {
	return workflowcore.Runner(pool, workflowcore.New(records, engine))
}

func (h *harness) applyCompletion(key string, fact intake.HandoffComplete, handlers ...intake.Handler) (intake.Result, error) {
	h.t.Helper()
	if h.completions == nil {
		h.t.Fatal("the harness's server has no completion runner to apply a completion through")
	}
	return intake.ApplyFact(context.Background(), h.store.Pool(), "api", key, fact,
		append([]intake.Handler{workflowcore.Completion(h.completions, key)}, handlers...)...)
}

func (h *harness) request(method, target string, body any, header http.Header) *httptest.ResponseRecorder {
	h.t.Helper()
	recorder := h.requestUnsettled(method, target, body, header)
	settleOwedPasses(h.t, h.store.Pool(), h.rankHandlers...)
	testrank.Drain(h.t, h.store.Pool(), h.rankHandlers...)
	return recorder
}

func (h *harness) requestUnsettled(method, target string, body any, header http.Header) *httptest.ResponseRecorder {
	h.t.Helper()
	var reader io.Reader
	switch body := body.(type) {
	case nil:
	case string:
		reader = bytes.NewBufferString(body)
	default:
		var encoded bytes.Buffer
		encoder := json.NewEncoder(&encoded)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(body); err != nil {
			h.t.Fatalf("encode the request body: %v", err)
		}
		reader = &encoded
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
	return h.request(method, target, body, http.Header{
		"Authorization":      {"Bearer " + testOperatorToken},
		pluginContractHeader: {strconv.Itoa(DaemonAPIVersion())},
	})
}

func (h *harness) treeCleanup(tree string) (started, confirmed bool) {
	h.t.Helper()
	if err := h.store.Pool().QueryRow(h.ctx, `select cleanup_started, cleanup_confirmed_at is not null from tree_lifecycles
		where project = $1 and tree = $2`, testProject, tree).Scan(&started, &confirmed); err != nil {
		h.t.Fatalf("read the lifecycle of %s: %v", tree, err)
	}
	return started, confirmed
}

func (h *harness) launch(issue string, role claim.Role) (claim.Token, string) {
	h.t.Helper()
	return h.launchIn(issue, issue, role)
}

func (h *harness) launchIn(tree, issue string, role claim.Role) (claim.Token, string) {
	h.t.Helper()
	token, err := claim.NewToken(testProject, issue, role)
	if err != nil {
		h.t.Fatalf("token: %v", err)
	}
	return h.launchAs(tree, issue, role, token)
}

func (h *harness) launchAs(tree, issue string, role claim.Role, token claim.Token) (claim.Token, string) {
	h.t.Helper()
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, tree, treelifecycle.AuthorityWorkflow); err != nil {
		h.t.Fatalf("open the lifecycle of %s: %v", tree, err)
	}
	m, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Tree: tree, Issue: issue, Role: role, State: supervise.StateQueued,
	})
	if err != nil {
		h.t.Fatalf("create %s: %v", token, err)
	}
	if err := m.Handle(h.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		h.t.Fatalf("spawn %s: %v", token, err)
	}
	return token, h.bootToken(token)
}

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

func (h *harness) ready(token claim.Token, session string, generation uint64) {
	h.t.Helper()
	registered := h.registered(h.bootToken(token), session)
	if recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: generation,
	}, nil); recorder.Code != http.StatusNoContent {
		h.t.Fatalf("ready %s at generation %d = %d; body %s", token, generation, recorder.Code, recorder.Body)
	}
}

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
	if _, err := h.store.PutClaim(context.Background(), c); err != nil {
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
