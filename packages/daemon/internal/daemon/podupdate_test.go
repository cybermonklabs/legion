package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	podUpdateContract       = 46
	podUpdateProject        = "legion"
	podUpdateIssue          = "LEGION-484"
	podUpdatePod            = "9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22"
	podUpdateRound          = "pod:" + podUpdatePod
	podUpdateGrace          = 30 * time.Minute
	podUpdateRepo           = "acme/widgets"
	podUpdateSilence        = 30 * time.Minute
	podUpdateDrift          = "account default, now legion-worker"
	podUpdateKeptDrift      = "role_config_files.architect /etc/legion-operator-extra/fallback.yml (unset), now volume operator-roles from ConfigMap legion-operator-roles items []"
	podUpdateReplacementPod = "4c7e1b60-8d92-4f03-a1c5-73b0e2d9f481"
	podUpdatePreviousPod    = "f1a9c3d7-5e84-4b20-9c61-0d8a7f26b4e3"
	podUpdateTwoReasons     = "image legion-worker:v19.50.0, now legion-worker:v19.51.0"
)

var podUpdateStart = time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC)

type podUpdateRole struct {
	role       claim.Role
	state      supervise.ClaimState
	session    bool
	inPod      bool
	contract   int
	round      string
	reasons    string
	repository string
	signalled  bool
	unasked    bool
	left       string
	pod        string
	serving    uint64
	given      int64
	agent      claim.Role
	// owes gives the claim a task its process has not taken.
	owes bool
}

func readyWorker(role claim.Role) podUpdateRole {
	return podUpdateRole{role: role, state: supervise.StateReady, session: true, inPod: true, contract: api.DaemonAPIVersion()}
}

type podUpdateRig struct {
	t          *testing.T
	ctx        context.Context
	s          *supervision
	sup        *supervisor
	rt         *fake.Runtime
	pool       *store.Pool
	records    record.Store
	clock      *heldClock
	conns      *fake.Conns
	workers    map[claim.Role]*fake.Conn
	tokens     map[claim.Role]claim.Token
	st         *store.Store
	logs       *syncBuffer
	log        *slog.Logger
	engine     *workflow.Engine
	listener   *holderPublisher
	lane       *outbox
	asked      map[int64]askedRow
	second     map[string]bool
	wakePace   func(supervise.Clock) supervise.WakePace
	pod        podFacts
	podAwaited bool
}

type askedRow struct {
	issue string
	ask   record.UpdateAsk
}

func newPodUpdateRig(t *testing.T, roles ...podUpdateRole) *podUpdateRig {
	t.Helper()
	return newPodUpdateRigWith(t, podUpdateRigOptions{}, roles...)
}

type podUpdateRigOptions struct {
	beforeDecision func(claim.Token, supervise.Event)
	wakePace       func(supervise.Clock) supervise.WakePace
	paused         func() (int64, bool)
	pod            podFacts
	claimStore     func(supervise.Store) supervise.Store
}

func newPodUpdateRigWith(t *testing.T, opts podUpdateRigOptions, roles ...podUpdateRole) *podUpdateRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	dsn := pool.Config().ConnString()
	tokens := map[claim.Role]claim.Token{}
	claims := make([]supervise.Claim, 0, len(roles))
	for _, role := range roles {
		token := mustClaimToken(t, podUpdateIssue, cmp.Or(role.agent, role.role))
		tokens[role.role] = token
		c := supervise.Claim{
			Token: token, Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue, Role: role.role,
			Generation: 1, State: role.state, PluginContract: role.contract,
			ServingGeneration: role.serving, GivenEntry: role.given,
		}
		if role.session {
			c.Session = "ses_" + string(role.role)
			c.SessionFile = "/sessions/" + string(role.role) + ".jsonl"
		}
		if pod := role.pod; pod != "" || role.inPod {
			if pod == "" {
				pod = podUpdatePod
			}
			c.Locator = podUpdateLocator(token, podUpdateIssue, pod)
		}
		if role.round != "" {
			opened := podUpdateStart
			c.UpdateRound, c.UpdateReasons, c.UpdateOpenedAt = role.round, role.reasons, &opened
			if role.repository != "" {
				c.UpdateRepository = ghrepo.MustParse(role.repository)
			}
			c.UpdateLeftRound = role.left
			if !role.unasked {
				c.UpdateTaskedAt = &opened
			}
			if role.signalled {
				signalled := podUpdateStart
				c.UpdateSignalledAt = &signalled
			}
		}
		if role.owes {
			c.Pending = owedTask(token)
		}
		claims = append(claims, c)
	}
	seedWorkflowTree(t, dsn, podUpdateProject, record.Issue{
		Key: podUpdateIssue, Repo: podUpdateRepo, DefaultBranch: "main", GitHubRepo: podUpdateRepo,
		Project: "LEGION", Tree: podUpdateIssue, Title: "The update round", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U",
	}, claims...)

	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	clock := &heldClock{at: podUpdateStart}
	rt := fake.NewRuntime()
	rt.Now = clock.Now
	conns := fake.NewConns()
	records := record.NewStore()
	sup := newSupervisor(ctx, st, podUpdateProject, "LEGION", t.TempDir(), quietLogger())
	sup.beforeDecision = opts.beforeDecision
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	w := podUpdateWorkflow(pool, records, clock, log)
	swept := opts.pod.over(rt)
	s := &supervision{
		cfg: config.Config{Project: "LEGION", Runtime: config.Runtime{Name: "kubernetes"},
			PodUpdateGrace: podUpdateGrace},
		log: log,
		plan: plan{clock: clock, project: podUpdateProject, pluginRelaunchable: true, orphanSweep: orphanSweepInterval,
			enqueue: w.enqueueOutbox, recordedRepository: recordedRepositoryOf(w.recordedIssue), stepStands: w.stepStands},
		runtime: swept, supervisor: sup,
		refreshGate: supervise.NewRefreshGate(0),
		planRole:    planRoleOf(st),
	}
	rt.RoundPodEnds = s.roundPodEndsAtLaunch
	var pace supervise.WakePace
	if opts.wakePace != nil {
		pace = opts.wakePace(clock)
	}
	sup.deps = supervise.Deps{
		Runtime: swept, Conns: conns, Store: st, Specs: recordSpecs{read: w.recordedIssue}, Clock: clock, Log: quietLogger(),
		StepStands:         w.stepStands,
		ClaimActivity:      st.ClaimActivity,
		PodUpdateWithdrawn: st.PodUpdateWithdrawn,
		Limits:             supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:           supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract:     api.DaemonAPIVersion(),
		PluginRelaunchable: true,
		NoPluginInstall:    func(c supervise.Claim) bool { return noPluginInstall(s.cfg)(c) },
		RefreshGate:        supervise.NewRefreshGate(0),
		WakePace:           pace,
		Paused:             opts.paused,
		Worker:             func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
		PodRoundWanted:     sup.wantPodRound,
	}
	if opts.claimStore != nil {
		sup.deps.Store = opts.claimStore(st)
	}
	t.Cleanup(sup.stop)
	stored, err := sup.EveryClaimOfProject(ctx)
	if err != nil {
		t.Fatalf("read the seeded claims: %v", err)
	}
	if _, err := sup.restore(ctx, stored); err != nil {
		t.Fatalf("restore the seeded claims: %v", err)
	}
	rig := &podUpdateRig{t: t, ctx: pg.Worker(ctx, pg.ClassSupervise), s: s, sup: sup, rt: rt, pool: pool, records: records, clock: clock, conns: conns,
		workers: map[claim.Role]*fake.Conn{}, tokens: tokens, st: st, logs: logs, log: log, engine: w.engine,
		listener: &holderPublisher{}, asked: map[int64]askedRow{},
		second: map[string]bool{}, wakePace: opts.wakePace, pod: opts.pod}
	rig.lane = &outbox{pool: pool, records: records, project: podUpdateProject, notices: rig.listener, supervisor: sup, log: log, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	for _, role := range roles {
		if !role.session {
			continue
		}
		conn := fake.NewConn()
		conns.Register(tokens[role.role], conn)
		rig.workers[role.role] = conn
	}
	for _, token := range tokens {
		rt.ScriptPodRepository(token, podUpdateRepo)
	}
	for _, role := range roles {
		if role.round != "" && role.signalled {
			rig.reportsNothingRunning(role.role)
		}
	}
	for _, role := range roles {
		if role.round == "" || controllerAskedRound(role.reasons) {
			continue
		}
		seeded := breaking(cmp.Or(role.reasons, podUpdateDrift))
		rt.ScriptPodDrift(tokens[role.role], seeded...)
		rt.ScriptIssuePodDrift(podUpdateIssue, seeded...)
	}
	return rig
}

func podUpdateWorkflow(pool *store.Pool, records record.Store, clock *heldClock, log *slog.Logger) *workflowRuntime {
	engine := workflow.New(records, workflow.Config{Project: podUpdateProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: clock.Now}, log, workflowtest.Core)
	return &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION", log: log, engine: engine, handlers: []intake.Handler{engine}}
}

func podUpdateLocator(token claim.Token, issue, pod string) *runtime.Locator {
	return &runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, 1),
		Sandbox: &runtime.SandboxLocator{
			Namespace: "legion", Name: "legion-" + strings.ToLower(issue), PodUID: pod,
			Container: runtime.IssuePodContainer, Generation: 1,
		},
	}
}

func (r *podUpdateRig) nextPodUpdateLocator(role claim.Role, pod string) *runtime.Locator {
	r.t.Helper()
	c := r.claimOf(role)
	loc := podUpdateLocator(c.Token, c.Issue, pod)
	loc.Sandbox.Generation = c.Generation + 1
	loc.Incarnation = runtime.SandboxIncarnation(pod, loc.Sandbox.Generation)
	return loc
}

func (r *podUpdateRig) drifts(texts ...string) {
	r.t.Helper()
	r.driftsBy(breaking(texts...)...)
}

func (r *podUpdateRig) driftsBy(reasons ...runtime.DriftReason) {
	r.t.Helper()
	r.podAwaited = true
	for _, token := range r.tokens {
		r.rt.ScriptPodDrift(token, reasons...)
	}
}

func breaking(texts ...string) []runtime.DriftReason {
	if len(texts) == 0 {
		return nil
	}
	reasons := make([]runtime.DriftReason, len(texts))
	for i, text := range texts {
		reasons[i] = runtime.DriftReason{Kind: runtime.DriftAccount, Text: strings.TrimPrefix(text, runtime.BreakingDrift)}
	}
	return reasons
}

func recordedReasons(texts ...string) string {
	return runtime.DriftReasons(breaking(texts...)).String()
}

func (r *podUpdateRig) worker() context.Context {
	return pg.Worker(r.ctx, pg.ClassSupervise)
}

func (r *podUpdateRig) tick() {
	r.t.Helper()
	r.s.reconcilePodUpdates(r.ctx, r.sweptClaims())
}

// sweptClaims reads the claims a sweep of the rig reconciles.
func (r *podUpdateRig) sweptClaims() []supervise.Claim {
	r.t.Helper()
	claims, err := snapshotClaims(r.ctx, r.st, r.sup.project)
	if err != nil {
		r.t.Fatalf("read the claims for the sweep: %v", err)
	}
	if r.podAwaited {
		claims = withPodsAwaited(r.t, claims)
	}
	return claims
}

func withPodsAwaited(t *testing.T, claims []supervise.Claim) []supervise.Claim {
	t.Helper()
	awaited := map[string]bool{}
	for _, c := range claims {
		if pod := podOf(c.Locator); pod != "" && !awaited[c.Issue] {
			awaited[c.Issue] = true
			token := mustClaimToken(t, c.Issue, "waiter")
			claims = append(claims, supervise.Claim{
				Token: token, Project: c.Project, Tree: c.Tree, Issue: c.Issue, Role: "waiter", State: supervise.StateFailed,
				AwaitsPod: podUpdateLocator(token, c.Issue, pod), AwaitsPodSince: podUpdateStart,
			})
		}
	}
	return claims
}

func (r *podUpdateRig) claimOf(role claim.Role) supervise.Claim {
	r.t.Helper()
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	return m.Claim()
}

func (r *podUpdateRig) awaitClaim(role claim.Role, what string, want func(supervise.Claim) bool) supervise.Claim {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%s: %s", role, what), func() bool { return want(r.claimOf(role)) })
	return r.claimOf(role)
}

func (r *podUpdateRig) awaitRound(role claim.Role, round string) supervise.Claim {
	r.t.Helper()
	return r.awaitClaim(role, "the update round "+round, func(c supervise.Claim) bool {
		return c.UpdateRound == round
	})
}

func (r *podUpdateRig) awaitInRound(role claim.Role, round string) supervise.Claim {
	r.t.Helper()
	token, ok := r.tokens[role]
	if !ok {
		r.t.Fatalf("the rig has no %s", role)
	}
	return r.awaitInRoundOf(token, round)
}

// awaitInRoundOf waits, sweeping, until the claim records the update round. The round asks the
// claim nothing. It sweeps only when the claim has decided what the sweep before posted: a sweep
// replaces the pod of an open round that nothing holds, which ends the round.
func (r *podUpdateRig) awaitInRoundOf(token claim.Token, round string) supervise.Claim {
	r.t.Helper()
	recorded := func() bool { return r.machineClaim(token).UpdateRound == round }
	testwait.Eventually(r.t, fmt.Sprintf("%s: the update round %s on its claim", token, round), func() bool {
		if recorded() {
			return true
		}
		r.awaitPostedOf(token, string(token))
		if recorded() {
			return true
		}
		r.tick()
		return recorded()
	})
	return r.machineClaim(token)
}

func (r *podUpdateRig) awaitAskQueued(role claim.Role, round string) record.OutboxRow {
	r.t.Helper()
	var queued record.OutboxRow
	found := func() bool {
		for _, row := range r.rows(record.OutboxKindUpdateAsk) {
			var ask record.UpdateAsk
			if err := json.Unmarshal(row.Payload, &ask); err != nil {
				r.t.Fatalf("decode update ask %d: %v", row.ID, err)
			}
			if ask.Role == role && ask.Round == round {
				queued = row
				return true
			}
		}
		return false
	}
	landing := true
	testwait.Eventually(r.t, fmt.Sprintf("%s: an ask of the update round %s queued", role, round), func() bool {
		if found() {
			return true
		}
		if landing {
			landing = false
			return false
		}
		r.tick()
		return found()
	})
	return queued
}

func (r *podUpdateRig) roleTopic(role claim.Role) string {
	return notify.RoleTopicPrefix + string(r.tokens[role])
}

func (r *podUpdateRig) runLane() {
	r.t.Helper()
	for _, row := range r.rows(record.OutboxKindUpdateAsk) {
		r.runAsk(row)
	}
}

func (r *podUpdateRig) runAsk(row record.OutboxRow) {
	r.t.Helper()
	r.asks()
	testwait.Eventually(r.t, fmt.Sprintf("update ask %d to finish", row.ID), func() bool {
		r.settleAll()
		err := r.lane.execute(r.ctx, row)
		if errors.Is(err, wait.ErrWaiting) {
			return false
		}
		if err != nil {
			r.t.Fatalf("run update ask %d: %v", row.ID, err)
		}
		return true
	})
	if _, err := r.pool.Exec(r.ctx, "delete from outbox where id = $1", row.ID); err != nil {
		r.t.Fatalf("finish update ask %d: %v", row.ID, err)
	}
}

func (r *podUpdateRig) awaitSwept(role claim.Role, what string, want func(supervise.Claim) bool) supervise.Claim {
	r.t.Helper()
	landing := true
	testwait.Eventually(r.t, fmt.Sprintf("%s: %s", role, what), func() bool {
		if want(r.claimOf(role)) {
			return true
		}
		if landing {
			landing = false
			return false
		}
		r.tick()
		return want(r.claimOf(role))
	})
	return r.claimOf(role)
}

func (r *podUpdateRig) signal(role claim.Role, head string) {
	r.t.Helper()
	r.answersWithoutReport(role, head)
	r.reportsNothingRunning(role)
}

func (r *podUpdateRig) handle(role claim.Role, ev supervise.Event) {
	r.t.Helper()
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	if err := m.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("%s handled %T: %v", role, ev, err)
	}
}

func (r *podUpdateRig) endTurn(role claim.Role, delivery string) {
	r.t.Helper()
	token := r.tokens[role]
	r.handle(role, supervise.StreamTurnEnd{Claim: token})
	r.handle(role, supervise.StreamPromptResult{Claim: token, DeliveryID: delivery, AgentInvoked: true})
}

func (r *podUpdateRig) startInPod(role claim.Role, pod string) {
	r.t.Helper()
	token := r.tokens[role]
	m, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	conn := fake.NewConn()
	r.conns.Register(token, conn)
	r.workers[role] = conn
	if r.claimOf(role).State == supervise.StateLaunching {
		if _, err := m.ReleaseUnfinishedLaunch(r.ctx); err != nil {
			r.t.Fatalf("release the %s's unfinished launch: %v", role, err)
		}
	}
	r.rt.ScriptSpawn(fake.SpawnResult{Locator: *r.nextPodUpdateLocator(role, pod)})
	r.handle(role, supervise.RequestSpawn{Claim: token})
	r.registerInto(role, pod)
}

func (r *podUpdateRig) displacedInto(role claim.Role, pod string) {
	r.t.Helper()
	ended := r.claimOf(role).Locator
	if ended == nil {
		r.t.Fatalf("the %s records no process to end with its pod", role)
	}
	if err := r.rt.Stop(r.ctx, *ended); err != nil {
		r.t.Fatal(err)
	}
	r.displacedFor(role, r.nextPodUpdateLocator(role, pod))
	r.registerInto(role, pod)
}

func (r *podUpdateRig) displacedFor(role claim.Role, next *runtime.Locator) {
	r.t.Helper()
	token := r.tokens[role]
	ended := r.claimOf(role).Locator
	if ended == nil {
		r.t.Fatalf("the %s records no process to end with its pod", role)
	}
	conn := fake.NewConn()
	r.conns.Register(token, conn)
	r.workers[role] = conn
	r.rt.ScriptResume(fake.SpawnResult{Locator: *next})
	r.handle(role, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true,
	}})
}

func (r *podUpdateRig) registerInto(role claim.Role, pod string) {
	r.t.Helper()
	token := r.tokens[role]
	generation := r.claimOf(role).Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses_" + string(role),
			SessionFile: "/sessions/" + string(role) + ".jsonl", CapabilityHash: []byte(role), PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses_" + string(role)},
	} {
		r.handle(role, ev)
	}
	if c := r.claimOf(role); c.State != supervise.StateReady || podOf(c.Locator) != pod {
		r.t.Fatalf("the %s is %s at %+v, want it ready in pod %s", role, c.State, c.Locator, pod)
	}
}

func (r *podUpdateRig) rows(kind record.OutboxKind) []record.OutboxRow {
	r.t.Helper()
	query, err := r.pool.Query(r.ctx, "select id, kind, issue, payload from outbox where kind = $1 order by id", string(kind))
	if err != nil {
		r.t.Fatalf("read the %s rows: %v", kind, err)
	}
	defer query.Close()
	var rows []record.OutboxRow
	for query.Next() {
		var row record.OutboxRow
		if err := query.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			r.t.Fatalf("read a %s row: %v", kind, err)
		}
		rows = append(rows, row)
	}
	if err := query.Err(); err != nil {
		r.t.Fatalf("read the %s rows: %v", kind, err)
	}
	return rows
}

func (r *podUpdateRig) notices() []record.ControllerNotice {
	r.t.Helper()
	var notices []record.ControllerNotice
	for _, row := range r.rows(record.OutboxKindControllerNotice) {
		var notice record.ControllerNotice
		if err := json.Unmarshal(row.Payload, &notice); err != nil {
			r.t.Fatalf("decode controller notice %d: %v", row.ID, err)
		}
		if row.Issue != podUpdateIssue {
			r.t.Fatalf("controller notice %d is on %s, want %s", row.ID, row.Issue, podUpdateIssue)
		}
		notices = append(notices, notice)
	}
	return notices
}

func (r *podUpdateRig) architectNotices() []string {
	r.t.Helper()
	var reasons []string
	for _, row := range r.rows(record.OutboxKindNotice) {
		var notice record.Notice
		if err := json.Unmarshal(row.Payload, &notice); err != nil {
			r.t.Fatalf("decode notice %d: %v", row.ID, err)
		}
		if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect {
			continue
		}
		if row.Issue != podUpdateIssue {
			r.t.Fatalf("architect notice %d is on %s, want %s", row.ID, row.Issue, podUpdateIssue)
		}
		reasons = append(reasons, notice.Reason)
	}
	return reasons
}

func (r *podUpdateRig) stallNotices() []string {
	r.t.Helper()
	r.wantNoControllerNotice("the round")
	return r.architectNotices()
}

func (r *podUpdateRig) wantNoControllerNotice(what string) {
	r.t.Helper()
	if notices := r.notices(); len(notices) != 0 {
		r.t.Errorf("%s: the controller was told %+v, want nothing", what, notices)
	}
}

func (r *podUpdateRig) messages() []string {
	r.t.Helper()
	var bodies []string
	for _, row := range r.rows(record.OutboxKindDispatchMessage) {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			r.t.Fatalf("decode message %d: %v", row.ID, err)
		}
		bodies = append(bodies, payload.(record.MessagePost).Body)
	}
	return bodies
}

func (r *podUpdateRig) replacements() []fake.Call {
	return r.rt.CallsOf("ReplacePod")
}

func (r *podUpdateRig) awaitReplacement(n int, what string) []fake.Call {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%d replacement(s) of the pod %s", n, what), func() bool {
		if len(r.replacements()) >= n {
			return true
		}
		r.tick()
		return len(r.replacements()) >= n
	})
	calls := r.replacements()
	if len(calls) != n {
		r.t.Fatalf("the pod was replaced %d times %s, want %d", len(calls), what, n)
	}
	return calls
}

func TestPodUpdateReplacesThePodOnlyOnceEveryBlockingClaimHasAnswered(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		readyWorker(claim.RoleTester),
		podUpdateRole{role: claim.RolePlanner, state: supervise.StateQueued},
	)
	rig.drifts(podUpdateDrift)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.reportsBackgroundWork(role, "subagent")
	}

	rig.tick()

	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		c := rig.awaitRound(role, podUpdateRound)
		if want := recordedReasons(podUpdateDrift); c.UpdateReasons != want {
			t.Errorf("%s UpdateReasons = %q, want %q", role, c.UpdateReasons, want)
		}
		if c.Pending != nil {
			t.Errorf("%s pending = %+v, want no task: the round's ask is a message on the role's topic", role, c.Pending)
		}
	}
	if c := rig.claimOf(claim.RolePlanner); c.UpdateRound != "" {
		t.Errorf("the planner, which never had a worker, is in round %q; want none", c.UpdateRound)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while both workers' subagents ran", len(calls))
	}

	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.tick()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while the tester's subagent ran", len(calls))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateHead != "a1b2c3d" {
		t.Errorf("the implementer's reported head = %q, want a1b2c3d", c.UpdateHead)
	}

	rig.signal(claim.RoleTester, "")
	rig.tick()

	calls := rig.replacements()
	if len(calls) != 1 {
		t.Fatalf("ReplacePod called %d times once no worker held the pod, want once", len(calls))
	}
	if calls[0].Pod.Locator == nil || calls[0].Pod.Locator.Sandbox.PodUID != podUpdatePod {
		t.Fatalf("ReplacePod called with %+v, want a process of pod %s", calls[0].Pod, podUpdatePod)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool {
			return c.UpdateRound == "" && c.UpdateSignalledAt == nil
		})
	}
}

func TestPodUpdateWaitsForAClaimThatLeftAnEarlierRound(t *testing.T) {
	t.Parallel()
	previous := supervise.PodRound(podUpdatePreviousPod)
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, inPod: true,
			contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: podUpdateDrift, signalled: true},
		podUpdateRole{role: claim.RoleTester, state: supervise.StateReady, session: true, inPod: true,
			contract: api.DaemonAPIVersion(), round: previous, reasons: podUpdateDrift, left: previous},
	)
	rig.drifts(podUpdateDrift)
	rig.reportsBackgroundWork(claim.RoleTester, "subagent")

	rig.tick()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while the subagent of the tester, which left an earlier round, ran", len(calls))
	}
	c := rig.awaitRound(claim.RoleTester, podUpdateRound)
	if c.UpdateLeftRound != "" {
		t.Errorf("the tester in this round left %q, want the earlier round's record cleared with it", c.UpdateLeftRound)
	}

	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.tick()

	calls := rig.awaitReplacement(1, "once the claim that left an earlier round let the pod go")
	if calls[0].Pod.Locator == nil || calls[0].Pod.Locator.Sandbox.PodUID != podUpdatePod {
		t.Fatalf("ReplacePod called with %+v, want a process of pod %s", calls[0].Pod, podUpdatePod)
	}
}

func TestPodUpdateEndsTheRoundOnceTheRoleStartedIntoTheKeptPodAnswers(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		podUpdateRole{role: claim.RoleArchitect, state: supervise.StateQueued},
	)
	rig.drifts(podUpdateKeptDrift)
	rig.reportsBackgroundWork(claim.RoleImplementer, "subagent")

	rig.tick()

	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if c := rig.claimOf(claim.RoleArchitect); c.UpdateRound != "" {
		t.Fatalf("the architect, which no launch has started, is in round %q; want none", c.UpdateRound)
	}

	rig.startInPod(claim.RoleArchitect, podUpdatePod)
	rig.reportsBackgroundWork(claim.RoleArchitect, "subagent")
	rig.tick()

	degraded := rig.awaitRound(claim.RoleArchitect, podUpdateRound)
	if want := recordedReasons(podUpdateKeptDrift); degraded.UpdateReasons != want {
		t.Errorf("the degraded architect was asked for %q, want the drift its pod was kept for %q", degraded.UpdateReasons, want)
	}

	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.tick()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while the degraded architect's subagent ran", len(calls))
	}

	rig.signal(claim.RoleArchitect, "e4f5a6b")
	rig.tick()

	calls := rig.awaitReplacement(1, "once the degraded architect let the pod go")
	if calls[0].Pod.Locator == nil || calls[0].Pod.Locator.Sandbox.PodUID != podUpdatePod {
		t.Fatalf("ReplacePod called with %+v, want a process of the kept pod %s", calls[0].Pod, podUpdatePod)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleArchitect} {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool {
			return c.UpdateRound == "" && c.UpdateSignalledAt == nil
		})
	}
}

func TestPodUpdateHoldsTheReplacementWhileAClaimIsWorking(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateWorking, session: true, inPod: true, contract: api.DaemonAPIVersion()},
		readyWorker(claim.RoleTester),
	)
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.tick()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while the implementer ran a turn", len(calls))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("the implementer's round = %q, want it still open while it works", c.UpdateRound)
	}

	rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: rig.tokens[claim.RoleImplementer]})
	rig.tick()

	rig.awaitReplacement(1, "once the turn ended")
}

func TestPodUpdateReplacesThePodWithoutWaitingForAFailedClaim(t *testing.T) {
	t.Parallel()
	behind := podUpdateContract - 1
	answering := []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester}
	roles := []podUpdateRole{{role: claim.RolePlanner, state: supervise.StateFailed, session: true, contract: 41}}
	for _, role := range answering {
		roles = append(roles, podUpdateRole{role: role, state: supervise.StateReady, session: true, inPod: true, contract: behind})
	}
	rig := newPodUpdateRig(t, roles...)
	rig.drifts(podUpdateDrift)

	rig.tick()
	for _, role := range answering {
		rig.awaitRound(role, podUpdateRound)
		rig.signal(role, "")
	}
	if planner := rig.claimOf(claim.RolePlanner); planner.State != supervise.StateFailed || planner.UpdateSignalledAt != nil {
		t.Fatalf("the planner = %s with answer %v, want it failed and never answering", planner.State, planner.UpdateSignalledAt)
	}

	rig.tick()

	rig.awaitReplacement(1, "once every claim but the failed one answered")
	for _, role := range answering {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
}

func TestPodUpdateReplacesThePodOnReadyForUpdateAnswersWithOneReplacePod(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	for _, role := range roles {
		rig.awaitInRound(role, podUpdateRound)
	}

	before := len(rig.rt.Calls())
	for _, role := range roles {
		rig.signal(role, "a1b2c3d")
	}
	rig.awaitReplacement(1, "once every role answered with the ready_for_update call")
	rig.drifts()
	for _, role := range roles {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	rig.tick()
	rig.tick()

	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("the pod was replaced %d times, want once", len(calls))
	}
	if notDue := rig.notDue(); len(notDue) != 0 {
		t.Errorf("the replacement was refused inside ReplacePod %d times, want none", len(notDue))
	}
	var asked []string
	for _, call := range rig.rt.Calls()[before:] {
		asked = append(asked, call.Method)
		switch call.Method {
		case "ReplacePod", "PodDrift", "PodRepository", "Probe", "Observe", "ReconcileOrphans":
		default:
			t.Errorf("the runtime was called %s for the round, want only the sweep's reads and one ReplacePod: %v", call.Method, asked)
		}
	}
	if notices := rig.stallNotices(); len(notices) != 0 {
		t.Fatalf("the issue's architect was told %+v; a round that finishes by itself needs no one", notices)
	}
}

const podUpdateAccountDrift = runtime.BreakingDrift + "account default, now legion-worker"

func TestPodUpdateCarriesAnAccountDriftedPodToItsReplacement(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleArchitect, claim.RoleImplementer}
	rig := newPodUpdateRig(t, readyWorker(claim.RoleArchitect), readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateAccountDrift)

	rig.tick()
	for _, role := range roles {
		asked := rig.awaitRound(role, podUpdateRound)
		if want := recordedReasons(podUpdateAccountDrift); asked.UpdateReasons != want {
			t.Errorf("%s UpdateReasons = %q, want the account reason %q and nothing else",
				role, asked.UpdateReasons, want)
		}
		rig.signal(role, "")
		rig.awaitClaim(role, "its answer to the round the account opened", func(c supervise.Claim) bool {
			return c.UpdateRound == podUpdateRound && c.UpdateSignalledAt != nil
		})
	}

	calls := rig.awaitReplacement(1, "once every worker of the account-drifted pod answered")
	if calls[0].Pod.Locator == nil || calls[0].Pod.Locator.Sandbox.PodUID != podUpdatePod {
		t.Fatalf("ReplacePod called with %+v, want a process of the account-drifted pod %s", calls[0].Pod, podUpdatePod)
	}
	for _, role := range roles {
		rig.awaitClaim(role, "its round to end with the replacement", func(c supervise.Claim) bool {
			return c.UpdateRound == "" && c.UpdateSignalledAt == nil
		})
	}
}

func TestPodUpdateReplacesThePodWhenTheDriftClearsUnderAnOpenRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")

	rig.drifts()
	rig.tick()

	rig.awaitReplacement(1, "once the drift had gone away: the one replacement the round was opened for")
	rig.awaitClaim(claim.RoleImplementer, "its round to end with the replacement", func(c supervise.Claim) bool {
		return c.UpdateRound == ""
	})
}

func TestPodUpdateEndsAnUnansweredRoundWhenItsPodDisappears(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")

	rig.tickBackIn(podUpdateReplacementPod)

	assertImplementerLost(t, rig, recordedReasons(podUpdateDrift), false, podUpdateRepo)
}

func TestAPodDisappearanceReportsOnlyTheRetainedVolume(t *testing.T) {
	t.Parallel()
	before, after := podUpdateStart.Add(-time.Hour), podUpdateStart.Add(time.Minute)
	for _, tc := range []struct {
		name               string
		created            time.Time
		drifted, corrected bool
		kept               bool
	}{
		{"a kept volume made before the round opened", before, true, false, true},
		{"a kept volume made after the round opened", after, true, false, false},
		{"an ephemeral volume", time.Time{}, true, false, false},
		{"a kept volume of a repository the issue has left", before, false, true, true},
		{"a kept volume of a repository the issue has left, with another drift", before, true, true, true},
		{"an ephemeral volume of a repository the issue has left", time.Time{}, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			var reasons []string
			if tc.drifted {
				rig.drifts(podUpdateDrift)
				reasons = append(reasons, runtime.BreakingDrift+podUpdateDrift)
			}
			if tc.corrected {
				rig.corrects(podUpdateCorrectedRepo, podUpdateCorrectedBranch)
				reasons = append(reasons, podUpdateRepositoryReason)
			}
			if !tc.created.IsZero() {
				rig.rt.ScriptKeptVolume(podUpdateIssue, tc.created)
			}
			destination := podUpdateRepo
			if tc.corrected {
				destination = podUpdateCorrectedRepo
			}

			rig.tick()
			rig.awaitRound(claim.RoleImplementer, podUpdateRound)
			rig.awaitRound(claim.RoleTester, podUpdateRound)
			rig.signal(claim.RoleTester, "a1b2c3d")
			rig.tickBackIn(podUpdateReplacementPod)

			assertImplementerLost(t, rig, runtime.RoundReasons(reasons), tc.kept, destination)
		})
	}
}

const podUpdateOldWorkspace = "/legion/workspaces/acme/widgets/legion-484"

const podUpdateKeptVolumeStays = "The pod's disk is a kept volume, and the volume is still there. " +
	"Work that these roles did not push is on that volume. " +
	"The next pod of this issue mounts the volume."

const podUpdateDiskLost = "The pod's disk went with the pod. Work that these roles did not push is lost."

// lineNames reads a logged list of claim names, such as a round line's inPod.
func lineNames(line map[string]any, field string) []string {
	values, _ := line[field].([]any)
	names := make([]string, 0, len(values))
	for _, value := range values {
		if name, ok := value.(string); ok {
			names = append(names, name)
		}
	}
	return names
}

func assertNoticeFacts(t *testing.T, notice string, facts ...string) {
	t.Helper()
	remaining := notice
	for _, fact := range facts {
		_, after, found := strings.Cut(remaining, fact)
		if !found {
			t.Fatalf("notice is missing or misorders %q:\n%s", fact, notice)
		}
		remaining = after
	}
}

// wantReportedPodDeparture checks the issue's one departure notice. The round asks no role to push,
// so the notice names every worker that the round's line counts in the pod, and no other claim.
func (r *podUpdateRig) wantReportedPodDeparture(line, round, pod string, _ ...claim.Role) (map[string]any, string) {
	r.t.Helper()
	ended := r.wantGoneRoundLog(line, round, pod)
	rows := r.rows(record.OutboxKindDispatchMessage)
	if len(rows) != 1 || rows[0].Issue != podUpdateIssue {
		r.t.Fatalf("Dispatch messages = %+v, want one on %s", rows, podUpdateIssue)
	}
	payload, err := record.DecodeOutboxPayload(rows[0])
	if err != nil {
		r.t.Fatal(err)
	}
	notice := payload.(record.MessagePost).Body
	assertNoticeFacts(r.t, notice, round)
	inPod := lineNames(ended, "inPod")
	if len(inPod) == 0 {
		r.t.Errorf("the round's line %+v names no worker in the pod, want the workers the notice names", ended)
	}
	for role, token := range r.tokens {
		want := slices.ContainsFunc(inPod, func(name string) bool { return strings.Contains(name, string(token)) })
		if named := strings.Contains(notice, string(token)); named != want {
			r.t.Errorf("the departure notice names %s = %t, want %t: %s", role, named, want, notice)
		}
	}
	return ended, notice
}

func assertImplementerLost(t *testing.T, rig *podUpdateRig, reasons string, kept bool, destination string) {
	t.Helper()
	ended, notice := rig.wantReportedPodDeparture(podWentOverLine, podUpdateRound, podUpdatePod, claim.RoleImplementer)
	if ended["reasons"] != reasons || ended["observedPod"] != podUpdateReplacementPod {
		t.Errorf("round ends = %+v, want reasons %q and observed pod %s", ended, reasons, podUpdateReplacementPod)
	}
	wantRetainedVolume(t, ended, kept)
	implementer := string(rig.tokens[claim.RoleImplementer])
	assertNoticeFacts(t, notice, podUpdateRound, reasons, implementer)

	_, recovery, _ := strings.Cut(notice, implementer)
	if !kept {
		assertNoticeFacts(t, recovery, podUpdateDiskLost)
	}
	switch {
	case destination == podUpdateRepo:
		if strings.Contains(recovery, podUpdateRepo) {
			t.Errorf("the notice reports a repository change for a pod that used %s: %s", podUpdateRepo, notice)
		}
		if kept {
			assertNoticeFacts(t, recovery, podUpdateKeptVolumeStays)
		}
		assertNoticeFacts(t, recovery, "fetch each task's assigned branch at origin", "Fetch any recovery ref separately")
	case destination == "":
		if kept {
			assertNoticeFacts(t, recovery, podUpdateRepo, podUpdateOldWorkspace, "separate checkout and a new recovery branch")
		}
		assertNoticeFacts(t, recovery, "could not read the repository", "fetch each task's assigned branch from the repository `"+podUpdateRepo+"`", "Fetch any recovery ref separately")
	default:
		if kept {
			assertNoticeFacts(t, recovery, podUpdateRepo, destination, podUpdateOldWorkspace, "separate checkout and a new recovery branch")
		}
		assertNoticeFacts(t, recovery, "In the new pod, origin is the repository `"+destination+"`.",
			"fetch each task's assigned branch from the repository `"+podUpdateRepo+"`", "Fetch any recovery ref separately")
	}
	if (!kept || destination == podUpdateRepo) && strings.Contains(recovery, podUpdateOldWorkspace) {
		t.Errorf("the notice directs recovery to %s without a retained checkout in another or unknown repository: %s", podUpdateOldWorkspace, notice)
	}

	event := podWentLostLine
	if kept {
		event = podWentKeptOnVolumeLine
	}
	lines := loggedMessages(t, rig.logs.String(), event)
	if len(lines) != 1 || lines[0]["issue"] != podUpdateIssue || lines[0]["round"] != podUpdateRound || lines[0]["pod"] != podUpdatePod {
		t.Fatalf("departure log = %+v, want round %s of original pod %s and retained disk %t", lines, podUpdateRound, podUpdatePod, kept)
	}
	if lost, inPod := lineNames(lines[0], "lost"), lineNames(ended, "inPod"); !slices.Equal(lost, inPod) || len(lost) == 0 {
		t.Errorf("the departure log names %v as lost, want each worker of the round in the pod, %v: the round asks no role to push", lost, inPod)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Errorf("ReplacePod called for an already departed pod: %+v", calls)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.awaitClaim(role, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
}

func (r *podUpdateRig) tickBackIn(pod string) {
	r.t.Helper()
	claims, err := r.sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the claims for the sweep: %v", err)
	}
	for i := range claims {
		if claims[i].Locator != nil {
			claims[i].Locator = podUpdateLocator(claims[i].Token, podUpdateIssue, pod)
		}
	}
	r.s.reconcilePodUpdates(r.ctx, claims)
}

func (r *podUpdateRig) settle(role claim.Role) {
	r.t.Helper()
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	testwait.Returns(r.t, "the "+string(role)+"'s machine's decisions in flight to end", m.Wait)
}

func (r *podUpdateRig) podGone() {
	r.t.Helper()
	for _, token := range r.tokens {
		r.rt.ScriptPodGone(token, true)
	}
}

func TestPodUpdateEndsTheRoundAtTheFirstReadOfAGonePod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")
	conn := rig.workers[claim.RoleTester]
	before := len(conn.Prompts())

	rig.podGone()
	rig.tick()

	rig.wantReportedPodDeparture(podNotThereOverLine, podUpdateRound, podUpdatePod, claim.RoleImplementer)
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times for a pod that is not there", len(calls))
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.awaitClaim(role, "its round to end at the sweep that read its pod gone",
			func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	rig.settle(claim.RoleTester)
	if sent := conn.Prompts()[before:]; len(sent) != 0 {
		t.Fatalf("the worker that had answered was sent %+v, want nothing: its pod went, and its launch is what starts it again", sent)
	}

	back := rig.claimOf(claim.RoleImplementer)
	m, ok := rig.sup.Machine(back.Token)
	if !ok {
		t.Fatal("the implementer is not supervised")
	}
	if err := m.Handle(rig.ctx, supervise.PodUpdateSignalled{
		Claim: back.Token, Generation: back.Generation, Session: back.Session, Round: podUpdateRound, Head: "e4f5a6b",
	}); err == nil {
		t.Fatal("an answer naming the round of the pod that went was accepted; that round ended with its pod")
	}
	rig.tickBackIn(podUpdateReplacementPod)

	rig.wantReportedPodDeparture(podNotThereOverLine, podUpdateRound, podUpdatePod, claim.RoleImplementer)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateSignalledAt != nil {
		t.Errorf("the implementer records an answer at %s to a round that is over", c.UpdateSignalledAt)
	}
}

func (r *podUpdateRig) endSession(role claim.Role) {
	r.t.Helper()
	r.handle(role, supervise.RequestEnd{Claim: r.tokens[role]})
	r.awaitClaim(role, "the end to let its process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateQueued && c.Locator == nil
	})
	r.settleAll()
}

func (r *podUpdateRig) resumeInPod(role claim.Role) {
	r.t.Helper()
	token := r.tokens[role]
	conn := fake.NewConn()
	r.conns.Register(token, conn)
	r.workers[role] = conn
	r.rt.ScriptResume(fake.SpawnResult{Locator: *r.nextPodUpdateLocator(role, podUpdatePod)})
	r.handle(role, supervise.RequestSpawn{Claim: token, Exempt: true})
	generation := r.claimOf(role).Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses_" + string(role),
			SessionFile: "/sessions/" + string(role) + ".jsonl", CapabilityHash: []byte(role), PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses_" + string(role)},
	} {
		r.handle(role, ev)
	}
	if c := r.claimOf(role); c.State != supervise.StateReady || podOf(c.Locator) != podUpdatePod {
		r.t.Fatalf("the resumed %s is %s at %+v, want it ready in the round's own pod %s",
			role, c.State, c.Locator, podUpdatePod)
	}
}

func TestPodUpdateEndsTheRoundWhenTheRuntimeSaysItsUnrecordedPodIsGone(t *testing.T) {
	t.Parallel()
	const overAGonePod = "supervise: the pod of this issue's update round is not there; the round is over"
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.settleAll()
	rig.clockAt(podUpdateBound.Add(time.Hour))

	group := rig.snapshot()
	rig.endSession(claim.RoleImplementer)
	rig.s.runtime = &podGoneAfterTheDriftRead{Runtime: rig.rt}

	rig.s.reconcilePodUpdates(rig.ctx, group)

	rig.awaitClaim(claim.RoleImplementer, "its round to end with the pod that is not there",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if lines := loggedLines(t, rig.logs.String(), overAGonePod); len(lines) != 1 {
		t.Fatalf("the sweep ended the round over a gone pod %d times, want once: %+v", len(lines), lines)
	}
	rig.wantReportedPodDeparture(podNotThereOverLine, podUpdateRound, podUpdatePod)
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v after the round ended", notices)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times for a pod that is not there", len(calls))
	}
}

type podGoneAfterTheDriftRead struct {
	runtime.Runtime
	reads atomic.Int64
}

func (r *podGoneAfterTheDriftRead) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	if r.reads.Add(1) == 1 {
		return r.Runtime.PodDrift(ctx, k)
	}
	return nil, runtime.ErrPodGone
}

func TestPodUpdateTellsItsWorkerNothingHoweverTheRoundEnds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		roles        []podUpdateRole
		end          func(*podUpdateRig)
		replacements int
	}{
		"the round replaced the pod": {
			roles:        []podUpdateRole{readyWorker(claim.RoleImplementer)},
			end:          func(r *podUpdateRig) { r.tick() },
			replacements: 1,
		},
		"the pod went without its round": {
			roles: []podUpdateRole{readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester)},
			end:   func(r *podUpdateRig) { r.tickBackIn(podUpdateReplacementPod) },
		},
		"the pod went once every worker of the round had answered": {
			roles: []podUpdateRole{readyWorker(claim.RoleImplementer)},
			end:   func(r *podUpdateRig) { r.drifts(); r.tickBackIn(podUpdateReplacementPod) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newPodUpdateRig(t, tc.roles...)
			rig.drifts(podUpdateDrift)
			rig.tick()
			for _, role := range tc.roles {
				rig.awaitRound(role.role, podUpdateRound)
			}
			rig.signal(claim.RoleImplementer, "a1b2c3d")
			conn := rig.workers[claim.RoleImplementer]
			before := len(conn.Prompts())

			tc.end(rig)

			rig.awaitSwept(claim.RoleImplementer, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			rig.settle(claim.RoleImplementer)
			if calls := rig.replacements(); len(calls) != tc.replacements {
				t.Fatalf("ReplacePod called %d times, want %d: this is not the end under test", len(calls), tc.replacements)
			}
			if sent := conn.Prompts()[before:]; len(sent) != 0 {
				t.Fatalf("the worker was sent %+v as the round ended, want nothing: the end of a round prompts nobody",
					sent)
			}
		})
	}
}

func TestPodUpdateResumesAnOpenRoundAfterARestart(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.reportsBackgroundWork(role, "subagent")
	}

	rig.tick()
	rig.awaitInRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitInRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")

	next := rig.restart()

	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		c := next.claimOf(role)
		if c.UpdateRound != podUpdateRound || c.UpdateOpenedAt == nil {
			t.Fatalf("%s after the restart = %+v, want its open round read back from the store", role, c)
		}
	}
	if c := next.claimOf(claim.RoleImplementer); c.UpdateSignalledAt == nil || c.UpdateHead != "a1b2c3d" {
		t.Fatalf("the implementer's answer did not survive the restart: %+v", c)
	}

	next.drifts(podUpdateDrift)
	next.tick()
	if calls := next.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while the tester's subagent, read back from the store, ran", len(calls))
	}
	next.signal(claim.RoleTester, "a1b2c3d")
	next.tick()

	next.awaitReplacement(1, "by the daemon that resumed the round")
}

func (r *podUpdateRig) restart() *podUpdateRig {
	r.t.Helper()
	r.sup.stop()
	st, err := testpg.OpenStore(r.ctx, r.pool.Config().ConnString())
	if err != nil {
		r.t.Fatalf("open the store again: %v", err)
	}
	r.t.Cleanup(st.Close)
	rt := fake.NewRuntime()
	rt.Now = r.clock.Now
	swept := r.pod.over(rt)
	conns := fake.NewConns()
	sup := newSupervisor(r.ctx, st, podUpdateProject, "LEGION", r.t.TempDir(), quietLogger())
	sup.beforeDecision = r.sup.beforeDecision
	sup.deps = r.sup.deps
	sup.deps.Runtime, sup.deps.Conns, sup.deps.Store, sup.deps.PodRoundWanted = swept, conns, st, sup.wantPodRound
	sup.deps.PodUpdateWithdrawn = st.PodUpdateWithdrawn
	if r.wakePace != nil {
		sup.deps.WakePace = r.wakePace(r.clock)
	}
	r.t.Cleanup(sup.stop)
	s := &supervision{
		cfg: r.s.cfg, log: quietLogger(), plan: r.s.plan, runtime: swept, supervisor: sup,
		refreshGate: supervise.NewRefreshGate(0),
		planRole:    planRoleOf(st),
	}
	rt.RoundPodEnds = s.roundPodEndsAtLaunch
	stored, err := sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	for _, c := range stored {
		if c.UpdateRound == "" || c.Issue != podUpdateIssue || controllerAskedRound(c.UpdateReasons) {
			continue
		}
		if pod := podOf(c.Locator); pod != "" && pod != supervise.PodOfRound(c.UpdateRound) {
			continue
		}
		seeded := breaking(cmp.Or(c.UpdateReasons, podUpdateDrift))
		rt.ScriptPodDrift(c.Token, seeded...)
		rt.ScriptIssuePodDrift(podUpdateIssue, seeded...)
	}
	workers := map[claim.Role]*fake.Conn{}
	for role, token := range r.tokens {
		if _, had := r.workers[role]; !had {
			continue
		}
		conn := fake.NewConn()
		conns.Register(token, conn)
		workers[role] = conn
	}
	next := &podUpdateRig{t: r.t, ctx: r.ctx, sup: sup, rt: rt, pool: r.pool, records: r.records, clock: r.clock,
		conns: conns, workers: workers, tokens: r.tokens, st: st, logs: r.logs, log: r.log,
		listener: r.listener, asked: r.asked, second: r.second, wakePace: r.wakePace, pod: r.pod, podAwaited: r.podAwaited}
	next.lane = &outbox{pool: r.pool, records: r.records, project: podUpdateProject, notices: next.listener, supervisor: sup, log: r.log, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	next.s = s
	return next
}

func promptsOf(conn *fake.Conn, deliveryID string) []fake.Prompt {
	var of []fake.Prompt
	for _, prompt := range conn.Prompts() {
		if prompt.DeliveryID == deliveryID {
			of = append(of, prompt)
		}
	}
	return of
}

func TestPodUpdateIgnoresTheLeftoverRoundOfAClaimTheRoundPassesOver(t *testing.T) {
	t.Parallel()
	queued := podUpdateRole{role: claim.RoleTester, state: supervise.StateQueued, session: true,
		contract: api.DaemonAPIVersion(), round: supervise.PodRound(podUpdatePreviousPod), reasons: podUpdateDrift}

	t.Run("the round over the gone pod is the queued claim's alone", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), queued)
		if !rig.claimOf(claim.RoleTester).PassedOverByRound() {
			t.Fatalf("premise: the tester is %+v, want a claim the round passes over", rig.claimOf(claim.RoleTester))
		}
		rig.drifts(podUpdateDrift)

		rig.tick()
		if messages := rig.messages(); len(messages) != 0 {
			t.Fatalf("the issue was written on %d times for the leftover round of a claim queued after a launch: %q", len(messages), messages)
		}
		rig.awaitRound(claim.RoleImplementer, podUpdateRound)

		rig.signal(claim.RoleImplementer, "a1b2c3d")
		rig.tick()

		rig.awaitReplacement(1, "once the live worker answered")
		rig.awaitClaim(claim.RoleImplementer, "its round to end with the replacement", func(c supervise.Claim) bool {
			return c.UpdateRound == ""
		})

		for range 3 {
			rig.clock.advance(podUpdateGrace)
			rig.tick()
		}

		if messages := rig.messages(); len(messages) != 0 {
			t.Fatalf("the issue was written on %d times over four ticks: %q", len(messages), messages)
		}
		if notices := rig.stallNotices(); len(notices) != 0 {
			t.Fatalf("the issue's architect was told %d times about the leftover round of a claim queued after a launch", len(notices))
		}
	})

	t.Run("a live claim records the round too", func(t *testing.T) {
		t.Parallel()
		live := readyWorker(claim.RoleImplementer)
		live.round, live.reasons = supervise.PodRound(podUpdatePreviousPod), podUpdateDrift
		rig := newPodUpdateRig(t, live, queued)
		rig.drifts(podUpdateDrift)

		rig.tick()
		rig.wantReportedPodDeparture(podWentOverLine, live.round, podUpdatePreviousPod, claim.RoleImplementer, claim.RoleTester)
		rig.awaitClaim(claim.RoleImplementer, "its old round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	})
}

func TestPodUpdateDoesNotCallALaunchingClaimUnableToAnswer(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		podUpdateRole{role: claim.RoleTester, state: supervise.StateLaunching, session: true,
			contract: podUpdateContract - 1},
	)
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	// The round asks no role. The launching tester runs no turn and has begun no task, and its plugin owes
	// no work, so nothing relaunches it: it holds nothing, and the round replaces the pod.
	rig.awaitReplacement(1, "of a round whose launching claim holds nothing")

	if notices := rig.stallNotices(); len(notices) != 0 {
		t.Fatalf("the issue's architect was told %d times about a claim that is still launching: %+v", len(notices), notices)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was told to drain the pod for a claim that is still launching: %q", messages)
	}
}

func TestPodUpdateRevivesNoSuspendedClaimForTheRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		podUpdateRole{role: claim.RoleTester, state: supervise.StateQueued, session: true,
			contract: podUpdateContract - 1},
	)
	clocks := rig.replacementClocks()
	rig.drifts(podUpdateDrift)
	rig.reportsBackgroundWork(claim.RoleImplementer, "subagent")

	rig.tick()
	rig.awaitInRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	for range 3 {
		rig.tick()
	}

	c := rig.claimOf(claim.RoleTester)
	if c.State != supervise.StateQueued {
		t.Fatalf("the suspended claim is %s after the round's sweeps, want it still suspended", c.State)
	}
	if c.UpdateTaskedAt != nil {
		t.Fatalf("the suspended claim records an ask at %v, want none: the round passes it over", c.UpdateTaskedAt)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while the implementer's subagent ran", len(calls))
	}

	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.awaitReplacement(1, "once the one running worker let the pod go")
	for _, at := range clocks() {
		if !at.Before(podUpdateBound) {
			t.Fatalf("the replacement was made at %s, want it before %s, one grace period after the round opened: the round does not wait for the suspended claim", at, podUpdateBound)
		}
	}
	for _, ask := range rig.asks() {
		if ask.Role == claim.RoleTester {
			t.Fatalf("the round published %+v to the suspended claim's role, want nothing: the round passes it over", ask)
		}
	}
	if resumes := rig.rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Fatalf("the round resumed %d processes, want none: a claim the daemon suspended is woken for nothing", len(resumes))
	}
	if c := rig.claimOf(claim.RoleTester); c.State != supervise.StateQueued {
		t.Fatalf("the suspended claim is %s after the replacement, want it still suspended", c.State)
	}
}

func TestStalePluginLeavesEveryClaimInARoundToThatRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, inPod: true,
			contract: podUpdateContract - 1, round: podUpdateRound, reasons: podUpdateDrift},
		podUpdateRole{role: claim.RoleTester, state: supervise.StateReady, session: true, inPod: true,
			contract: api.DaemonAPIVersion() + 1, round: podUpdateRound, reasons: podUpdateDrift},
	)
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatalf("read the claims for the sweep: %v", err)
	}

	rig.s.refreshStalePlugins(context.Background(), claims, "sweep")
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.settle(role)
	}

	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if c := rig.claimOf(role); c.State != supervise.StateReady {
			t.Errorf("%s is %s, want every claim of the round left to it", role, c.State)
		}
	}
	if resumes := rig.rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Fatalf("the sweep started %d processes for claims a round already carries, want none", len(resumes))
	}
}

func TestPodUpdateReadsTheClaimsAgainBeforeItReplacesThePod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	token := rig.tokens[claim.RoleImplementer]
	rig.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: token})
	rig.signal(claim.RoleTester, "e4f5a6b")

	snapshot, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatalf("read the claims for the sweep: %v", err)
	}
	for _, c := range snapshot {
		if c.UpdateRound != podUpdateRound || c.UpdateSignalledAt == nil || c.State == supervise.StateWorking {
			t.Fatalf("the snapshot holds %s as %s in round %q answered=%t; want every worker answered and idle",
				c.Role, c.State, c.UpdateRound, c.UpdateSignalledAt != nil)
		}
	}
	rig.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})
	if c := rig.claimOf(claim.RoleImplementer); c.State != supervise.StateWorking || c.UpdateSignalledAt == nil {
		t.Fatalf("the implementer after a turn of its own = %s answered=%t, want it working with its answer standing",
			c.State, c.UpdateSignalledAt != nil)
	}

	rig.s.reconcilePodUpdates(rig.ctx, snapshot)

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times from a snapshot the implementer's turn has outrun", len(calls))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("the implementer's round = %q, want it still open: the round waits for its turn to end", c.UpdateRound)
	}
}

func TestStalePluginLeavesAClaudeWorkerAloneUnderKubernetesAndRelaunchesItUnderTmux(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		runtimeName string
		relaunched  []claim.Role
		left        []claim.Role
	}{
		{runtimeName: "kubernetes", relaunched: []claim.Role{claim.RoleTester}, left: []claim.Role{claim.RoleImplementer}},
		{runtimeName: "tmux", relaunched: []claim.Role{claim.RoleImplementer, claim.RoleTester}},
	} {
		t.Run(tc.runtimeName, func(t *testing.T) {
			rig := newPodUpdateRig(t,
				podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, inPod: true,
					contract: podUpdateContract - 1, owes: true},
				podUpdateRole{role: claim.RoleTester, state: supervise.StateReady, session: true, inPod: true,
					contract: podUpdateContract - 1, owes: true},
			)
			rig.s.cfg.Runtime = config.Runtime{Name: tc.runtimeName}
			rig.s.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendClaude}
			claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
			if err != nil {
				t.Fatalf("read the claims for the sweep: %v", err)
			}

			rig.s.refreshStalePlugins(context.Background(), claims, "sweep")

			for _, role := range tc.relaunched {
				rig.awaitClaim(role, "the worker a relaunch can carry past the contract to be relaunched", func(c supervise.Claim) bool {
					return c.State == supervise.StateLaunching
				})
			}
			for _, role := range tc.left {
				if c := rig.claimOf(role); c.State != supervise.StateReady {
					t.Errorf("the Claude Code worker is %s, want it left running for the round over its pod", c.State)
				}
			}
			if resumes := rig.rt.CallsOf("Resume"); len(resumes) != len(tc.relaunched) {
				t.Errorf("the sweep started %d processes under %s, want %d: %v",
					len(resumes), tc.runtimeName, len(tc.relaunched), tc.relaunched)
			}
		})
	}
}

func (r *podUpdateRig) snapshotWithout(role claim.Role) []supervise.Claim {
	r.t.Helper()
	claims, err := r.sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the claims for the sweep: %v", err)
	}
	var kept []supervise.Claim
	for _, c := range claims {
		if c.Role != role {
			kept = append(kept, c)
		}
	}
	return kept
}

func (r *podUpdateRig) notDue() []fake.Call { return r.rt.CallsOf("ReplacePodNotDue") }

func TestPodUpdateAbortsTheReplacementForAClaimTheGroupNeverHeld(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		podUpdateRole{role: claim.RoleTester, state: supervise.StateQueued},
	)
	rig.drifts(podUpdateDrift)
	rig.reportsBackgroundWork(claim.RoleImplementer, "subagent")

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")

	group := rig.snapshotWithout(claim.RoleTester)

	rig.settleAll()
	// The tester starts into the pod while the replacement is under way, and its subagent runs: the
	// replacement's last word reads it, though the group the sweep decided on never held it.
	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		rig.startInPod(claim.RoleTester, podUpdatePod)
		rig.reportsBackgroundWork(claim.RoleTester, "subagent")
	})
	rig.s.reconcilePodUpdates(rig.ctx, group)

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times under a role the group never held", len(calls))
	}
	if refused := rig.notDue(); len(refused) != 1 {
		t.Fatalf("the runtime was told the replacement was no longer due %d times, want once", len(refused))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("the implementer's round = %q, want it left open for the next sweep", c.UpdateRound)
	}
	if c := rig.claimOf(claim.RoleTester); c.State != supervise.StateReady || podOf(c.Locator) != podUpdatePod {
		t.Fatalf("the role started into the kept pod is %s at %+v, want it running there", c.State, c.Locator)
	}

	rig.tick()
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while the subagent of the role of the next phase ran", len(calls))
	}

	rig.signal(claim.RoleTester, "e4f5a6b")
	rig.tick()

	rig.awaitReplacement(1, "once no worker of the issue held the pod")
}

func TestPodUpdateDoesNotCutATurnThatStartsWhileTheReplacementWaits(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	token := rig.tokens[claim.RoleImplementer]
	rig.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: token})
	rig.signal(claim.RoleTester, "e4f5a6b")

	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		rig.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})
	})

	rig.tick()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times with a turn running in it", len(calls))
	}
	if refused := rig.notDue(); len(refused) != 1 {
		t.Fatalf("the runtime was told the replacement was no longer due %d times, want once", len(refused))
	}
	cut := rig.claimOf(claim.RoleImplementer)
	if cut.State != supervise.StateWorking {
		t.Fatalf("the worker whose turn started inside the wait is %s, want it still %s: its turn was not this round's to cut",
			cut.State, supervise.StateWorking)
	}
	if cut.UpdateRound != podUpdateRound || cut.UpdateSignalledAt == nil {
		t.Fatalf("the worker after its own turn started = round %q answered=%t, want the round open and its answer standing",
			cut.UpdateRound, cut.UpdateSignalledAt != nil)
	}

	rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: token})
	rig.tick()

	rig.awaitReplacement(1, "once the turn that started in the wait ended")
	if now := rig.clock.Now(); !now.Before(podUpdateBound) {
		t.Fatalf("the pod was replaced at %s, want it before %s, one grace period after the round opened: every answer stood", now, podUpdateBound)
	}
}

func TestStalePluginLeavesAClaudeWorkerBelowTheContractToItsRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, inPod: true,
			contract: podUpdateContract - 1},
		readyWorker(claim.RoleTester),
	)
	rig.s.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendClaude}
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatalf("read the claims for the sweep: %v", err)
	}

	rig.s.refreshStalePlugins(context.Background(), claims, "boot")
	rig.s.refreshStalePlugins(context.Background(), claims, "sweep")
	m, ok := rig.sup.Machine(rig.tokens[claim.RoleImplementer])
	if !ok {
		t.Fatal("the Claude Code worker is not supervised")
	}
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", m.Wait)

	if c := rig.claimOf(claim.RoleImplementer); c.State != supervise.StateReady {
		t.Fatalf("the Claude Code worker is %s outside every round, want it left running for the round over its pod", c.State)
	}
	if resumes := rig.rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Fatalf("the boot pass and the sweep started %d processes, want none: no launch of this deployment installs its plugin", len(resumes))
	}

	before := rig.claimOf(claim.RoleImplementer)
	if err := m.Handle(rig.ctx, supervise.RequestRegister{
		Claim: before.Token, Generation: before.Generation, Session: before.Session, SessionFile: before.SessionFile,
		CapabilityHash: []byte(claim.RoleImplementer), PluginContract: podUpdateContract - 1,
	}); err != nil {
		t.Fatalf("the registration of a worker no launch can take past the contract = %v, want it accepted", err)
	}
	after := rig.claimOf(claim.RoleImplementer)
	if after.State != supervise.StateReady {
		t.Fatalf("the claim after its stale registration is %s, want it left running", after.State)
	}
	if after.Budgets != (supervise.Budgets{}) || after.PluginRelaunchFor != 0 {
		t.Fatalf("the stale registration left budgets %+v and a relaunch mark for %d, want neither charged",
			after.Budgets, after.PluginRelaunchFor)
	}
	if resumes := rig.rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Fatalf("the stale registration started %d processes, want none", len(resumes))
	}

	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	asked := rig.awaitInRound(claim.RoleImplementer, podUpdateRound)
	if asked.Pending != nil {
		t.Fatalf("the Claude Code worker holds %+v, want no task: the round's ask is a message on its topic", asked.Pending)
	}
	if notices := rig.stallNotices(); len(notices) != 0 {
		t.Fatalf("the issue's architect was told %+v about a worker the round carries by itself", notices)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q, want no drain asked of anybody", messages)
	}
	if resumes := rig.rt.CallsOf("Resume"); len(resumes) != 0 {
		t.Fatalf("%d processes were started for a claim no launch of this deployment can take past the contract, want none",
			len(resumes))
	}
}

func TestPodUpdateTellsNobodyOfAPodlessRoundEveryWorkerHasAnswered(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.handle(claim.RoleImplementer, supervise.RequestEnd{
		Claim: rig.tokens[claim.RoleImplementer],
	})
	rig.awaitClaim(claim.RoleImplementer, "the suspension to let its process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateQueued && c.Locator == nil
	})

	replaced := rig.awaitIssueReplacement("once every worker of the round answered and none runs in the pod")
	if replaced.Issue != podUpdateIssue || replaced.PodUID != podUpdatePod {
		t.Fatalf("the pod was replaced by issue as %+v, want issue %s and the round's pod %s", replaced, podUpdateIssue, podUpdatePod)
	}
	rig.awaitClaim(claim.RoleImplementer, "its round to end with the replacement by issue",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	wantPodlessEnd(t, rig)

	for range 2 {
		rig.clock.advance(podUpdateGrace)
		rig.tick()
	}

	if notices := rig.stallNotices(); len(notices) != 0 {
		t.Fatalf("the issue's architect was told %d times about a round every worker answered: %+v", len(notices), notices)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written on %d times: %q", len(messages), messages)
	}
	if calls := rig.issueReplacements(); len(calls) != 1 {
		t.Fatalf("the pod was replaced by issue %d times over the round and two grace periods after it, want once", len(calls))
	}
}

func TestPodUpdateHoldsThePodWhileAMachineOfTheIssueDecides(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.settleAll()

	released := make(chan struct{})
	read := make(chan roundHolds, 1)
	rig.rt.HoldResume(func() {
		rig.rt.HoldResume(nil)
		read <- rig.s.readRoundHolds(rig.ctx, rig.snapshot(), podUpdateRound, rig.s.roundClockNow())
		<-released
	})
	relaunching := rig.tokens[claim.RoleTester]
	go func() {
		m, _ := rig.sup.Machine(relaunching)
		_ = m.Handle(rig.worker(), supervise.RuntimeObservation{
			Observation: runtime.Observation{Locator: *rig.claimOf(claim.RoleTester).Locator, Kind: runtime.Gone, Detail: "the process ended"},
		})
	}()

	release := sync.OnceFunc(func() { close(released) })
	defer release()
	holds := testwait.Receive(t, "the read of the round's holds while a claim's machine is inside a Resume; a read that waits on the decision gives none", read)
	release()

	if want := []string{holdName(t, claim.RoleTester)}; !slices.Equal(holds.deciding, want) || !holds.hold() {
		t.Fatalf("the round's holds name %v deciding, hold=%t; want %v: a machine in a decision keeps the pod", holds.deciding, holds.hold(), want)
	}
	rig.settleAll()
	if holds := rig.s.readRoundHolds(rig.ctx, rig.snapshot(), podUpdateRound, rig.s.roundClockNow()); len(holds.deciding) != 0 {
		t.Fatalf("the round's holds name %v deciding once every machine has decided, want none", holds.deciding)
	}
}

func (r *podUpdateRig) snapshot() []supervise.Claim {
	r.t.Helper()
	claims, err := r.sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the claims for the sweep: %v", err)
	}
	var group []supervise.Claim
	for _, c := range claims {
		if c.Issue == podUpdateIssue {
			group = append(group, c)
		}
	}
	return group
}

func (r *podUpdateRig) settleAll() {
	r.t.Helper()
	for role, token := range r.tokens {
		m, ok := r.sup.Machine(token)
		if !ok {
			continue
		}
		drained := make(chan struct{})
		r.sup.drained(token, drained)
		testwait.Receive(r.t, "the "+string(role)+"'s feed to hand its machine every event posted to it", drained)
		testwait.Returns(r.t, "the "+string(role)+"'s machine's decisions in flight to end", m.Wait)
		testwait.Eventually(r.t, string(role)+" to be deciding nothing", func() bool { return m.Deciding() == nil })
	}
}

func (r *podUpdateRig) holdInDecision(role claim.Role) (release func()) {
	r.t.Helper()
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	return holdMachineInDecision(r.t, r.ctx, r.rt, m, r.tokens[role], "the "+string(role))
}

func (r *fleetRig) holdInDecision(issue string, role claim.Role) (release func()) {
	r.t.Helper()
	return holdMachineInDecision(r.t, r.ctx, r.rt, r.machineOf(issue, role), r.token(issue, role), issue+"'s "+string(role))
}

func holdMachineInDecision(t *testing.T, ctx context.Context, rt *fake.Runtime, m *supervise.Machine, token claim.Token, who string) (release func()) {
	t.Helper()
	inside, held := make(chan struct{}), make(chan struct{})
	rt.HoldProbe(func(loc runtime.Locator) {
		if loc.Claim != token {
			return
		}
		rt.HoldProbe(nil)
		close(inside)
		<-held
	})
	decided := make(chan error, 1)
	released := false
	release = func() {
		if released {
			return
		}
		released = true
		close(held)
		if err := testwait.Receive(t, who+"'s held decision to end", decided); err != nil {
			t.Errorf("%s's held decision ended with %v, want nil: the probe found the process alive", who, err)
		}
	}
	t.Cleanup(release)
	go func() { decided <- m.Handle(pg.Worker(ctx, pg.ClassSupervise), supervise.StreamClosed{Claim: token}) }()
	testwait.Receive(t, fmt.Sprintf("%s's probe to wait inside the runtime", who), inside)
	if m.Deciding() == nil {
		t.Fatalf("%s's machine is deciding nothing while its probe waits, want the closed connection's decision", who)
	}
	return release
}

func TestPodDisappearanceNamesOnlyUnansweredWorkersOfTheOldPod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		readyWorker(claim.RoleTester),
		podUpdateRole{role: claim.RoleReviewer, state: supervise.StateQueued},
	)
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.settleAll()

	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.displacedInto(role, podUpdateReplacementPod)
	}
	if c := rig.claimOf(claim.RoleTester); c.UpdateLeftRound != podUpdateRound || c.UpdateSignalledAt == nil {
		t.Fatalf("the tester left %q with answered=%t, want the round left with its answer standing",
			c.UpdateLeftRound, c.UpdateSignalledAt != nil)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateLeftRound != podUpdateRound || c.UpdateSignalledAt != nil {
		t.Fatalf("the implementer left %q with answered=%t, want the round left unanswered",
			c.UpdateLeftRound, c.UpdateSignalledAt != nil)
	}

	rig.handle(claim.RoleTester, supervise.PodUpdateEnded{Claim: rig.tokens[claim.RoleTester], Round: podUpdateRound})
	rig.awaitClaim(claim.RoleTester, "the end of its round to land", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.startInPod(claim.RoleReviewer, podUpdateReplacementPod)
	rig.settleAll()

	rig.tick()

	_, notice := rig.wantReportedPodDeparture(podWentOverLine, podUpdateRound, podUpdatePod, claim.RoleImplementer)
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		if strings.Contains(notice, string(rig.tokens[role])) {
			t.Errorf("the old pod's notice names the %s: %s", role, notice)
		}
	}
	rig.awaitClaim(claim.RoleImplementer, "its round to end with the old pod",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times for a pod that is already gone", len(calls))
	}
}

func TestPodUpdateRefusesALateAnswerFromAClaimEndedAfterItLeftTheRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)

	rig.displacedInto(claim.RoleImplementer, podUpdateReplacementPod)
	token := rig.tokens[claim.RoleImplementer]
	rig.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})
	held, _ := rig.sup.Machine(token)
	if err := held.Handle(rig.ctx, supervise.RequestEnd{Claim: token}); !errors.Is(err, supervise.ErrInTurn) {
		t.Fatalf("the end during the turn returned %v, want it answered that the claim is in a turn", err)
	}
	rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: token})
	if err := held.Handle(rig.ctx, supervise.RequestEnd{Claim: token}); err != nil {
		t.Fatalf("the end asked again after the turn returned %v, want the session ended", err)
	}
	suspended := rig.awaitClaim(claim.RoleImplementer, "the end to take its process",
		func(c supervise.Claim) bool { return c.State == supervise.StateQueued && c.Locator == nil })
	if suspended.UpdateLeftRound != podUpdateRound || suspended.UpdateSignalledAt != nil {
		t.Fatalf("the ended claim left %q with answered=%t, want the round it left standing unanswered",
			suspended.UpdateLeftRound, suspended.UpdateSignalledAt != nil)
	}

	m, ok := rig.sup.Machine(token)
	if !ok {
		t.Fatal("the implementer is not supervised")
	}
	err := m.Handle(rig.ctx, supervise.PodUpdateSignalled{
		Claim: token, Generation: suspended.Generation, Session: suspended.Session,
		Round: podUpdateRound, Head: "e4f5a6b",
	})

	if !errors.Is(err, supervise.ErrLeftPodRound) {
		t.Fatalf("the late answer from the ended claim returned %v, want the refusal of a claim that left the round", err)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Fatalf("the claim after the refused answer = answered %v head %q, want nothing of that answer recorded",
			c.UpdateSignalledAt, c.UpdateHead)
	}
}

func (r *podUpdateRig) envoyTurn(role claim.Role) {
	r.t.Helper()
	r.handle(role, supervise.StreamTurnStart{Claim: r.tokens[role]})
	if c := r.claimOf(role); c.State != supervise.StateWorking {
		r.t.Fatalf("the %s after a turn of its own is %s, want it %s", role, c.State, supervise.StateWorking)
	}
}

func TestPodUpdateDecidesAGonePodsRoundRatherThanWaitForATurnInThePodThatReplacedIt(t *testing.T) {
	t.Parallel()
	const held = backgroundWaitLine
	const overAGonePod = podWentOverLine
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
		rig.signal(role, "a1b2c3d")
	}
	rig.settleAll()

	for _, role := range roles {
		rig.displacedInto(role, podUpdateReplacementPod)
	}
	rig.envoyTurn(claim.RoleImplementer)
	rig.settleAll()
	rig.clock.advance(podUpdateGrace + time.Hour)

	rig.tick()

	if lines := loggedLines(t, rig.logs.String(), held); len(lines) != 0 {
		t.Errorf("the sweep waited for the turns still running %d times, and that turn is in the pod that replaced this round's own: %+v",
			len(lines), lines)
	}
	if lines := loggedLines(t, rig.logs.String(), overAGonePod); len(lines) != 1 {
		t.Errorf("the sweep ended the round over a gone pod %d times, want once: %+v", len(lines), lines)
	}
	if notices := rig.stallNotices(); len(notices) != 0 {
		t.Errorf("the issue's architect was told %q: the round it names is of a pod that is gone, and nothing of that round waits on a turn",
			notices[0])
	}
	rig.wantReportedPodDeparture(podWentOverLine, podUpdateRound, podUpdatePod)
	if calls := rig.replacements(); len(calls) != 0 {
		t.Errorf("ReplacePod called %d times for a pod that is already gone", len(calls))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.State != supervise.StateWorking {
		t.Errorf("the worker whose turn runs in the pod that replaced the round's own is %s, want it still %s: that turn was never this round's to wait for",
			c.State, supervise.StateWorking)
	}
	for _, role := range roles {
		rig.awaitClaim(role, "its round to end over the pod that is gone",
			func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
}

func TestPodUpdateEndsOnlyTheDeadRoundOfATwoRoundGroup(t *testing.T) {
	t.Parallel()
	const ended = "supervise: the pod this issue's update round was opened over is gone; the round is over"
	live := supervise.PodRound(podUpdateReplacementPod)
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, contract: api.DaemonAPIVersion(),
			pod: podUpdateReplacementPod, round: podUpdateRound, reasons: podUpdateDrift, signalled: true, left: podUpdateRound},
		podUpdateRole{role: claim.RoleTester, state: supervise.StateReady, session: true, contract: api.DaemonAPIVersion(),
			pod: podUpdateReplacementPod, round: live, reasons: podUpdateDrift},
	)
	if dead, other := rig.tokens[claim.RoleImplementer], rig.tokens[claim.RoleTester]; dead >= other {
		t.Fatalf("the dead round's holder %s sorts after %s, want it first, where the sweep reads the group's round from", dead, other)
	}
	rig.drifts(podUpdateDrift)

	rig.tick()

	rig.awaitClaim(claim.RoleImplementer, "the dead round to end on its one member",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.settleAll()
	if c := rig.claimOf(claim.RoleTester); c.UpdateRound != live || c.UpdateTaskedAt == nil || !c.UpdateTaskedAt.Equal(podUpdateStart) {
		t.Fatalf("the tester after the sweep is in round %q asked at %v, want it still in %s with the ask it had at %s",
			c.UpdateRound, c.UpdateTaskedAt, live, podUpdateStart)
	}
	stored, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatalf("read the claims the store holds: %v", err)
	}
	for _, c := range stored {
		want := map[claim.Role]string{claim.RoleImplementer: "", claim.RoleTester: live}[c.Role]
		if c.UpdateRound != want {
			t.Errorf("the store holds the %s in round %q, want %q", c.Role, c.UpdateRound, want)
		}
	}
	if lines := loggedLines(t, rig.logs.String(), ended); len(lines) != 1 || lines[0]["round"] != podUpdateRound {
		t.Errorf("the sweep logged the end of a round over a gone pod %d times, want once for %s: %+v", len(lines), podUpdateRound, lines)
	}
}

func TestPodUpdateEndsAStaleRoundAfterAFreshSession(t *testing.T) {
	t.Parallel()
	const (
		held  = "outbox:9"
		fresh = "ses_implementer_fresh"
	)
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, contract: api.DaemonAPIVersion(),
			pod: podUpdateReplacementPod, round: podUpdateRound, reasons: podUpdateDrift, signalled: true, left: podUpdateRound},
		podUpdateRole{role: claim.RoleTester, state: supervise.StateReady, session: true, contract: api.DaemonAPIVersion(),
			pod: podUpdateReplacementPod},
	)
	rig.drifts(podUpdateDrift)
	token := rig.tokens[claim.RoleImplementer]

	conn := fake.NewConn()
	rig.conns.Register(token, conn)
	rig.workers[claim.RoleImplementer] = conn
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *rig.nextPodUpdateLocator(claim.RoleImplementer, podUpdateReplacementPod)})
	rig.handle(claim.RoleImplementer, supervise.RequestFreshSession{Claim: token, By: supervise.AskedByOperator})
	generation := rig.claimOf(claim.RoleImplementer).Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: fresh,
			SessionFile: "/sessions/implementer-fresh.jsonl", CapabilityHash: []byte(claim.RoleImplementer), PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: token, Generation: generation, Session: fresh},
	} {
		rig.handle(claim.RoleImplementer, ev)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.State != supervise.StateReady || c.Session != fresh ||
		podOf(c.Locator) != podUpdateReplacementPod || c.UpdateRound != podUpdateRound {
		t.Fatalf("the claim after its fresh session is %s in session %q at %+v in round %q, want it ready in its new session in the pod %s and still in the round %s",
			c.State, c.Session, c.Locator, c.UpdateRound, podUpdateReplacementPod, podUpdateRound)
	}
	if spawns := rig.rt.CallsOf("Spawn"); len(spawns) != 1 {
		t.Fatalf("the fresh session spawned %d agents, want the one new agent of its new session", len(spawns))
	}
	rig.handle(claim.RoleImplementer, supervise.RequestDeliver{Claim: token, ID: held,
		Task: "Carry the implementation on.", Phase: phase.Implementing, Generation: 1})
	rig.settle(claim.RoleImplementer)
	if sent := promptsOf(conn, held); len(sent) != 0 {
		t.Fatalf("the new session was sent %+v while its claim stood in the round over the pod that went, want the task held", sent)
	}

	rig.tick()

	rig.awaitClaim(claim.RoleImplementer, "the stale round to end at the sweep after the fresh session",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.settle(claim.RoleImplementer)
	if sent := promptsOf(conn, held); len(sent) == 0 {
		t.Fatalf("the new session was sent %+v once the stale round ended, want the task the round held back", conn.Prompts())
	}
}

func TestPodUpdateEndsAPodlessRoundWhoseOwnPodIsGone(t *testing.T) {
	t.Parallel()
	const (
		kept  = "supervise: the pod of this update round is kept now the sweep has reached its replacement by issue; nothing was replaced and the round stays open"
		ended = "supervise: no claim of this issue records a pod, and the issue's Sandbox no longer holds the pod its update round was opened over"
	)
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for name, now := range map[string]string{
		"the issue's Sandbox holds another pod": podUpdateReplacementPod,
		"the issue's Sandbox holds no pod":      "",
	} {
		t.Run(name, func(t *testing.T) {
			reasons := recordedReasons(podUpdateDrift)
			rig := newPodUpdateRig(t,
				podUpdateRole{role: claim.RoleImplementer, state: supervise.StateQueued, session: true, contract: api.DaemonAPIVersion(),
					round: podUpdateRound, reasons: reasons},
				podUpdateRole{role: claim.RoleTester, state: supervise.StateQueued, session: true, contract: api.DaemonAPIVersion(),
					round: podUpdateRound, reasons: reasons, signalled: true},
			)
			rig.drifts(podUpdateDrift)

			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			implementer := rig.tokens[claim.RoleImplementer]
			reached, release := rig.holdNextResume(claim.RoleImplementer, podUpdateReplacementPod)
			rig.sup.post(implementer, supervise.RequestSpawn{Claim: implementer, Exempt: true})
			testwait.Receive(t, "the implementer's launch to reach Resume", reached)

			rig.tick()
			for _, role := range roles {
				if round := rig.storedRound(role); round != podUpdateRound {
					t.Fatalf("the %s is in round %q while the issue's Sandbox holds the round's own pod, want the round waiting", role, round)
				}
			}
			if calls := rig.rt.CallsOf("IssuePod"); len(calls) != 1 || calls[0].Issue != podUpdateIssue {
				t.Fatalf("the sweep asked the runtime about the issue's pod %+v, want once about %s", calls, podUpdateIssue)
			}
			if lines := loggedLines(t, rig.logs.String(), kept); len(lines) != 1 ||
				!strings.Contains(fmt.Sprint(lines[0]["reason"]), string(implementer)) {
				t.Errorf("the sweep kept the podless round's pod %d times, want once for the implementer's launch: %+v", len(lines), lines)
			}
			if lines := loggedLines(t, rig.logs.String(), ended); len(lines) != 0 {
				t.Errorf("the sweep ended a round whose pod the issue's Sandbox still holds: %+v", lines)
			}
			if messages := rig.messages(); len(messages) != 0 {
				t.Fatalf("the issue was written %q of a pod that is still there", messages)
			}
			if asked := rig.byIssueAsks(); len(asked) != 0 {
				t.Fatalf("the runtime was asked to replace the pod by issue %+v while a member's launch waits on it, want nothing", asked)
			}

			rig.rt.ScriptIssuePod(podUpdateIssue, now)
			rig.tick()
			release()

			for _, role := range roles {
				rig.awaitClaim(role, "its round to end with its pod gone",
					func(c supervise.Claim) bool { return c.UpdateRound == "" })
			}
			if lines := loggedLines(t, rig.logs.String(), ended); len(lines) != 1 || lines[0]["sandboxPod"] != now {
				t.Errorf("the sweep logged the podless round's reading %d times, want once naming the pod %q the Sandbox holds: %+v",
					len(lines), now, lines)
			}
			rig.wantReportedPodDeparture(podNotThereOverLine, podUpdateRound, podUpdatePod, claim.RoleImplementer)
			if calls := rig.replacements(); len(calls) != 0 {
				t.Errorf("ReplacePod called %d times for a pod that is already gone", len(calls))
			}
		})
	}
}

func TestPodUpdateKeepsARoundOverTheRecordedPod(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for name, drift := range map[string][]string{
		"the pod drifts":                   {podUpdateDrift},
		"the pod has drifted from nothing": nil,
	} {
		t.Run(name, func(t *testing.T) {
			rig := newPodUpdateRig(t,
				podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, inPod: true,
					contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: podUpdateDrift, signalled: true},
				podUpdateRole{role: claim.RoleTester, state: supervise.StateReady, session: true, inPod: true,
					contract: api.DaemonAPIVersion(), round: podUpdateRound, reasons: podUpdateDrift},
			)
			rig.reportsBackgroundWork(claim.RoleTester, "subagent")
			rig.tick()
			rig.settleAll()
			rig.drifts(drift...)

			for range 3 {
				rig.tick()
				rig.settleAll()
			}

			for _, role := range roles {
				if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
					t.Errorf("the %s is in round %q, want the round over the pod its claims record still open", role, c.UpdateRound)
				}
			}
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateSignalledAt == nil {
				t.Errorf("the implementer's answer is gone, want it standing in the open round")
			}
			for _, line := range []string{
				"supervise: the pod this issue's update round was opened over is gone; the round is over",
				"supervise: the pod of this issue's update round is not there",
			} {
				if lines := loggedLines(t, rig.logs.String(), line); len(lines) != 0 {
					t.Errorf("the sweep logged %q for a round over the pod its claims record: %+v", line, lines)
				}
			}
			if messages := rig.messages(); len(messages) != 0 {
				t.Errorf("the issue was written %q of a pod that is still there", messages)
			}
			if calls := rig.replacements(); len(calls) != 0 {
				t.Errorf("ReplacePod called %d times while the tester's subagent ran", len(calls))
			}
			if calls := rig.rt.CallsOf("IssuePod"); len(calls) != 0 {
				t.Errorf("the sweep asked the runtime about the issue's Sandbox %+v, want nothing of a round whose claims record its pod", calls)
			}
		})
	}
}

func TestPodUpdateEndsAnOldRoundOnceWhenAWorkerAnswersInTheNewPod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
	}
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.settleAll()

	for _, role := range roles {
		rig.displacedInto(role, podUpdateReplacementPod)
	}
	back := rig.claimOf(claim.RoleImplementer)
	m, ok := rig.sup.Machine(back.Token)
	if !ok {
		t.Fatal("the implementer is not supervised")
	}
	err := m.Handle(rig.ctx, supervise.PodUpdateSignalled{
		Claim: back.Token, Generation: back.Generation, Session: back.Session, Round: podUpdateRound, Head: "e4f5a6b",
	})
	if !errors.Is(err, supervise.ErrLeftPodRound) {
		t.Fatalf("the answer from the pod that replaced the round's own returned %v, want the refusal of a claim that left the round", err)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateSignalledAt != nil || c.UpdateHead != "" {
		t.Fatalf("the claim after the refused answer = answered %v head %q, want nothing of that answer recorded",
			c.UpdateSignalledAt, c.UpdateHead)
	}
	rig.settleAll()

	rig.tick()

	rig.wantReportedPodDeparture(podWentOverLine, podUpdateRound, podUpdatePod, claim.RoleImplementer)
	if calls := rig.replacements(); len(calls) != 0 {
		t.Errorf("ReplacePod called %d times for a pod that is already gone", len(calls))
	}
	for _, role := range roles {
		rig.awaitClaim(role, "its round to end with the old pod",
			func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}

	rig.tick()

	rig.wantReportedPodDeparture(podWentOverLine, podUpdateRound, podUpdatePod, claim.RoleImplementer)
}

func TestPodUpdateReadsStopsOutsideTheCurrentClaims(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		uid  string
		hold bool
	}{
		{"same pod", podUpdatePod, true},
		{"unlocated", "", true},
		{"different pod", podUpdatePreviousPod, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const role = claim.RoleImplementer
			withPendingStop := func(t *testing.T) *podUpdateRig {
				t.Helper()
				rig := newPodUpdateRig(t, releasedUnasked(role))
				rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
				rig.ownsKeptVolume(roundPodMadeAt)
				stop := runtime.ExecutionScope{Claim: mustClaimToken(t, podUpdateIssue, claim.RoleTester), Generation: 1,
					Project: podUpdateProject, Issue: podUpdateIssue, Tree: podUpdateIssue}
				if tc.uid != "" {
					stop.Locator = podUpdateLocator(stop.Claim, stop.Issue, tc.uid)
				}
				if err := rig.st.RequestExecutionScopeStop(rig.ctx, stop); err != nil {
					t.Fatal(err)
				}
				return rig
			}
			t.Run("replacement by issue", func(t *testing.T) {
				rig := withPendingStop(t)
				rig.s.replaceIssuePodForRound(rig.ctx, podReplacement{
					issue: podUpdateIssue, round: podUpdateRound, wireRound: podUpdateRound,
					pod: podUpdatePod, reasons: podUpdateDrift, by: viaIssue,
				})
				if asks := rig.byIssueAsks(); len(asks) != 1 || asks[0].PodUID != podUpdatePod {
					t.Fatalf("replacement by issue made calls %v, want one against %s", asks, podUpdatePod)
				}
				if replaced := len(rig.issueReplacements()) == 1; replaced == tc.hold {
					t.Errorf("replaced by issue = %t, want hold = %t", replaced, tc.hold)
				}
				if tc.hold && !strings.Contains(rig.logs.String(), "has not confirmed the stop") {
					t.Error("the issue replacement did not name the unconfirmed stop")
				}
			})
			t.Run("replacement at launch", func(t *testing.T) {
				rig := withPendingStop(t)
				token := rig.tokens[role]
				if replace, err := rig.s.roundPodEndsAtLaunch(rig.ctx, token, podUpdatePod, roundTestRepository); err != nil || replace == tc.hold {
					t.Errorf("launch replacement = %t, %v, hold %t", replace, err, tc.hold)
				}
				if tc.hold {
					sweepCapacityRound(rig)
					wantNoCapacityPodAction(t, rig)
				}
			})
		})
	}
}

func TestLaunchRechecksTheScopeAfterTheReplacementDecision(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, releasedUnasked(claim.RoleImplementer))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	token := rig.tokens[claim.RoleImplementer]
	if replace, err := rig.s.roundPodEndsAtLaunch(rig.ctx, token, podUpdatePod, roundTestRepository); err != nil || !replace {
		t.Fatalf("before the stop, launch replacement = %t, %v", replace, err)
	}
	if err := rig.st.RequestExecutionScopeStop(rig.ctx, runtime.ExecutionScope{Claim: token, Generation: 1,
		Project: podUpdateProject, Issue: podUpdateIssue, Tree: podUpdateIssue}); err != nil {
		t.Fatal(err)
	}
	if err := rig.s.roundPodLastWordAtLaunch(rig.ctx, token, podUpdatePod); !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Fatalf("the launch could still replace the pod after a stop: %v", err)
	}
	if rows, err := rig.st.PodReplacements(rig.ctx, podUpdateProject); err != nil || len(rows) != 0 {
		t.Fatalf("refused launch left replacements %+v, %v", rows, err)
	}
}

func TestASweepRechecksStopsAfterEndingAnAuthorizedOutsideScope(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, releasedUnasked(claim.RoleImplementer), answeredThenSuspended(claim.RoleTester))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	worker := rig.claimOf(claim.RoleImplementer)
	worker.Locator = podUpdateLocator(worker.Token, podUpdateIssue, podUpdatePod)
	ended := rig.bindOutsideTask(worker)
	if err := rig.st.OpenExecutionScope(rig.ctx, runtime.ExecutionScope{Claim: worker.Token, Generation: worker.Generation,
		Project: worker.Project, Issue: worker.Issue, Tree: worker.Tree, Locator: worker.Locator}); err != nil {
		t.Fatal(err)
	}
	late := runtime.ExecutionScope{Claim: rig.tokens[claim.RoleTester], Generation: 1,
		Project: podUpdateProject, Issue: podUpdateIssue, Tree: podUpdateIssue}
	rig.s.runtime = &scopeStoppingRuntime{Runtime: rig.rt, stop: func(ctx context.Context, _ runtime.Locator, _ uint64) error {
		return rig.st.RequestExecutionScopeStop(ctx, late)
	}}
	testwait.Eventually(t, "the sweep to reach its authorized outside stop", func() bool {
		sweepCapacityRound(rig)
		return ended() || len(rig.issueReplacements()) != 0
	})
	if !ended() || len(rig.issueReplacements()) != 0 || len(rig.rt.CallsOf("ReplaceIssuePodNotDue")) == 0 {
		t.Fatalf("outside task ended = %t, replacements = %v, want the late stop to keep the pod", ended(), rig.issueReplacements())
	}
}
