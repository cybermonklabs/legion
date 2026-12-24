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

	"github.com/jackc/pgx/v5"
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
	role        claim.Role
	state       supervise.ClaimState
	session     bool
	inPod       bool
	contract    int
	round       string
	reasons     string
	repository  string
	signalled   bool
	unasked     bool
	left        string
	pod         string
	suspendedBy supervise.SuspendSource
	serving     uint64
	given       int64
	agent       claim.Role
}

func readyWorker(role claim.Role) podUpdateRole {
	return podUpdateRole{role: role, state: supervise.StateReady, session: true, inPod: true, contract: api.DaemonAPIVersion()}
}

type podUpdateRig struct {
	t         *testing.T
	ctx       context.Context
	s         *supervision
	sup       *supervisor
	rt        *fake.Runtime
	pool      *store.Pool
	records   record.Store
	clock     *heldClock
	conns     *fake.Conns
	workers   map[claim.Role]*fake.Conn
	tokens    map[claim.Role]claim.Token
	st        *store.Store
	logs      *syncBuffer
	log       *slog.Logger
	engine    *workflow.Engine
	listener  *holderPublisher
	lane      *outbox
	asked     map[int64]askedRow
	second    map[string]bool
	keptSince time.Time
	wakePace  func(supervise.Clock) supervise.WakePace
	pod       podFacts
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
	pauseStopped   func(context.Context, supervise.Claim, supervise.PauseStop) error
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
			Generation: 1, State: role.state, PluginContract: role.contract, SuspendedBy: role.suspendedBy,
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
			PodUpdateGrace: podUpdateGrace, WorkerSilence: podUpdateSilence},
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
		Limits:             supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:           supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract:     api.DaemonAPIVersion(),
		PluginRelaunchable: true,
		NoPluginInstall:    func(c supervise.Claim) bool { return noPluginInstall(s.cfg)(c) },
		RefreshGate:        supervise.NewRefreshGate(0),
		WakePace:           pace,
		Paused:             opts.paused,
		PauseStopped:       opts.pauseStopped,
		Worker:             func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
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
	rig.lane = &outbox{pool: pool, records: records, project: podUpdateProject, dispatchProject: "LEGION", notices: rig.listener, supervisor: sup, log: log,
		now: clock.Now, alerts: noTopicAlerts(t, log), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}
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
		if role.round == "" || roundOnRequest(role.reasons) {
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

func (r *podUpdateRig) drifts(texts ...string) {
	r.t.Helper()
	r.driftsBy(breaking(texts...)...)
}

func (r *podUpdateRig) driftsBy(reasons ...runtime.DriftReason) {
	r.t.Helper()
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
	claims, err := snapshotClaims(r.ctx, r.st, r.sup.project)
	if err != nil {
		r.t.Fatalf("read the claims for the sweep: %v", err)
	}
	r.s.reconcilePodUpdates(r.ctx, claims)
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

func (r *podUpdateRig) awaitAsked(role claim.Role, round string) supervise.Claim {
	r.t.Helper()
	token, ok := r.tokens[role]
	if !ok {
		r.t.Fatalf("the rig has no %s", role)
	}
	return r.awaitAskedOf(token, round)
}

func (r *podUpdateRig) awaitAskedOf(token claim.Token, round string) supervise.Claim {
	r.t.Helper()
	marked := func() bool {
		c := r.machineClaim(token)
		return c.UpdateRound == round && c.UpdateTaskedAt != nil
	}
	landing := true
	testwait.Eventually(r.t, fmt.Sprintf("%s: the ask of the update round %s to reach its session", token, round), func() bool {
		if marked() {
			return true
		}
		if landing {
			landing = false
			return false
		}
		r.tick()
		r.runLane()
		return marked()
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
	finished := false
	testwait.Eventually(r.t, fmt.Sprintf("update ask %d to finish or be kept", row.ID), func() bool {
		r.settleAll()
		err := r.lane.execute(r.ctx, row)
		if errors.Is(err, wait.ErrWaiting) {
			if r.keptAsk(row) {
				return true
			}
			r.takeAsk(row, deliveredBy(r.listener))
			return false
		}
		if err != nil {
			r.t.Fatalf("run update ask %d: %v", row.ID, err)
		}
		finished = true
		return true
	})
	if !finished {
		return
	}
	if _, err := r.pool.Exec(r.ctx, "delete from outbox where id = $1", row.ID); err != nil {
		r.t.Fatalf("finish update ask %d: %v", row.ID, err)
	}
}

func (r *podUpdateRig) keptAsk(row record.OutboxRow) bool {
	for _, p := range r.listener.keptCopies() {
		if id, ok := record.NoticeRowOfKey(p.key); ok && id == row.ID {
			return true
		}
	}
	return false
}

func (r *podUpdateRig) takeAsk(row record.OutboxRow, publishes []outboxPublish) {
	r.t.Helper()
	for _, p := range publishes {
		if id, ok := record.NoticeRowOfKey(p.key); !ok || id != row.ID {
			continue
		}
		report := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: strings.TrimPrefix(p.topic, notify.RoleTopicPrefix), Key: p.key,
			At: r.clock.Now().UTC(), Report: fmt.Sprintf("taken-%s-%d", p.topic, row.ID)}
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := noticeReports{r: r.lane}.Apply(ctx, tx, report)
			return err
		}); err != nil {
			r.t.Fatalf("apply Envoy's receipt of update ask %d: %v", row.ID, err)
		}
		return
	}
}

func (r *podUpdateRig) handKept(role claim.Role) {
	r.t.Helper()
	kept := r.listener.keptCopies()
	for _, row := range r.rows(record.OutboxKindUpdateAsk) {
		for _, p := range kept {
			if id, ok := record.NoticeRowOfKey(p.key); ok && id == row.ID && p.topic == r.roleTopic(role) {
				r.takeAsk(row, []outboxPublish{p})
			}
		}
	}
	r.runLane()
}

func (r *podUpdateRig) askCopiesTo(role claim.Role) int {
	n := r.deliveredTo(role)
	for _, p := range r.listener.keptCopies() {
		if p.topic == r.roleTopic(role) {
			n++
		}
	}
	return n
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
	if r.claimOf(role).State == supervise.StateLaunchUncertain {
		if _, err := m.ReleaseUncertainLaunch(r.ctx); err != nil {
			r.t.Fatalf("release the %s's unfinished launch: %v", role, err)
		}
	}
	r.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, pod)})
	r.launcherStarts(pod)
	r.handle(role, supervise.RequestSpawn{Claim: token})
	r.registerInto(role, pod)
}

func (r *podUpdateRig) launcherStarts(pod string) {
	r.t.Helper()
	if r.keptSince.IsZero() {
		return
	}
	if err := r.st.StartKeptPod(r.ctx, podUpdateProject, podUpdateIssue, pod, r.keptSince); err != nil {
		r.t.Fatalf("the launcher of pod %s asked the store to record its start in a pod of the kept volume: %v", pod, err)
	}
}

func (r *podUpdateRig) displacedInto(role claim.Role, pod string) {
	r.t.Helper()
	token := r.tokens[role]
	ended := r.claimOf(role).Locator
	if ended == nil {
		r.t.Fatalf("the %s records no process to end with its pod", role)
	}
	conn := fake.NewConn()
	r.conns.Register(token, conn)
	r.workers[role] = conn
	r.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, pod)})
	r.launcherStarts(pod)
	r.handle(role, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended, Kind: runtime.Gone, At: r.clock.Now(), Displaced: true,
	}})
	r.registerInto(role, pod)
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
	query, err := r.pool.Query(r.ctx, "select id, kind, issue, payload, created_at from outbox where kind = $1 order by id", string(kind))
	if err != nil {
		r.t.Fatalf("read the %s rows: %v", kind, err)
	}
	defer query.Close()
	var rows []record.OutboxRow
	for query.Next() {
		var row record.OutboxRow
		if err := query.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.CreatedAt); err != nil {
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
	return r.noticesTo(record.OutboxKindNotice)
}

func (r *podUpdateRig) noticesTo(wantKind record.OutboxKind) []record.ControllerNotice {
	r.t.Helper()
	var notices []record.ControllerNotice
	for _, kind := range []record.OutboxKind{record.OutboxKindNotice, record.OutboxKindControllerNotice} {
		for _, row := range r.rows(kind) {
			var notice record.ControllerNotice
			if err := json.Unmarshal(row.Payload, &notice); err != nil {
				r.t.Fatalf("decode %s row %d: %v", kind, row.ID, err)
			}
			if notice.Kind != record.UpdateStalledNotice && notice.Kind != record.PodWaitHeldNotice {
				continue
			}
			if kind != wantKind {
				r.t.Fatalf("notice %d of kind %s was queued as %s, want %s", row.ID, notice.Kind, kind, wantKind)
			}
			if row.Issue != podUpdateIssue {
				r.t.Fatalf("notice %d is on %s, want %s", row.ID, row.Issue, podUpdateIssue)
			}
			if kind == record.OutboxKindNotice && notice.Role == "" {
				r.t.Fatalf("notice %d of kind %s names no role, want the role its reader is routed by", row.ID, notice.Kind)
			}
			if kind == record.OutboxKindControllerNotice && notice.Role != "" {
				r.t.Fatalf("controller notice %d of kind %s names role %q, want no waiting role", row.ID, notice.Kind, notice.Role)
			}
			notices = append(notices, notice)
		}
	}
	return notices
}

func (r *podUpdateRig) podOpeningHoldReasons() []string {
	r.t.Helper()
	var reasons []string
	for _, notice := range r.noticesTo(record.OutboxKindControllerNotice) {
		if notice.Kind != record.PodWaitHeldNotice {
			r.t.Fatalf("the controller got a %s notice, want %s", notice.Kind, record.PodWaitHeldNotice)
		}
		reasons = append(reasons, notice.Reason)
	}
	return reasons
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
		t.Fatalf("ReplacePod called %d times before any worker answered", len(calls))
	}

	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.tick()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while the tester had not answered", len(calls))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateHead != "a1b2c3d" {
		t.Errorf("the implementer's reported head = %q, want a1b2c3d", c.UpdateHead)
	}

	rig.signal(claim.RoleTester, "")
	rig.tick()

	calls := rig.replacements()
	if len(calls) != 1 {
		t.Fatalf("ReplacePod called %d times once every worker answered, want once", len(calls))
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

	rig.tick()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times while the round had asked the tester nothing; the disk it holds carries work no worker was told to push",
			len(calls))
	}
	c := rig.awaitRound(claim.RoleTester, podUpdateRound)
	if c.UpdateLeftRound != "" {
		t.Errorf("the tester in this round left %q, want the earlier round's record cleared with it", c.UpdateLeftRound)
	}

	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.tick()

	calls := rig.awaitReplacement(1, "once the claim the round had not reached answered")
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

	rig.tick()

	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if c := rig.claimOf(claim.RoleArchitect); c.UpdateRound != "" {
		t.Fatalf("the architect, which no launch has started, is in round %q; want none", c.UpdateRound)
	}

	rig.startInPod(claim.RoleArchitect, podUpdatePod)
	rig.tick()

	degraded := rig.awaitRound(claim.RoleArchitect, podUpdateRound)
	if want := recordedReasons(podUpdateKeptDrift); degraded.UpdateReasons != want {
		t.Errorf("the degraded architect was asked for %q, want the drift its pod was kept for %q", degraded.UpdateReasons, want)
	}

	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.tick()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while the degraded architect had not answered", len(calls))
	}

	rig.signal(claim.RoleArchitect, "e4f5a6b")
	rig.tick()

	calls := rig.awaitReplacement(1, "once the degraded architect answered")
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

func TestPodUpdateToldOnceAtTheBoundOfARoundAnOperatorsSuspensionHolds(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateSuspended, session: true,
			contract: api.DaemonAPIVersion(), suspendedBy: supervise.SuspendedByOperator},
		readyWorker(claim.RoleTester),
	)
	rig.drifts(podUpdateDrift, "disk")

	rig.tick()
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)

	rig.clockAt(podUpdateBound.Add(-5 * time.Minute))
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.tick()
	rig.clockAt(podUpdateBound.Add(-time.Minute))
	rig.tick()

	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("at %s, a minute before the bound %s, the controller was told %d times, want none", rig.clock.Now(), podUpdateBound, len(notices))
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("at %s ReplacePod was called %d times with an operator-suspended claim pinning the round", rig.clock.Now(), len(calls))
	}

	rig.clockAt(podUpdateBound)
	rig.tick()

	notices := rig.notices()
	if len(notices) != 1 {
		t.Fatalf("at the bound %s the controller was told %d times, want once", rig.clock.Now(), len(notices))
	}
	notice := notices[0]
	if notice.Kind != record.UpdateStalledNotice || notice.Update == nil {
		t.Fatalf("the notice is %+v, want an update-stalled notice carrying its round", notice)
	}
	if notice.Update.Round != podUpdateRound || notice.Update.Pod != podUpdatePod {
		t.Errorf("the notice names round %q of pod %q, want %q of %q", notice.Update.Round, notice.Update.Pod, podUpdateRound, podUpdatePod)
	}
	if want := recordedReasons(podUpdateDrift, "disk"); notice.Update.Reasons != want {
		t.Errorf("the notice names reasons %q, want %q", notice.Update.Reasons, want)
	}
	if !strings.Contains(notice.Reason, "An operator suspended") || !strings.Contains(notice.Reason, string(claim.RoleImplementer)) {
		t.Errorf("the notice says %q, want it to name the operator's suspension of the implementer", notice.Reason)
	}
	wantWaiting(t, notice, map[claim.Role]bool{claim.RoleImplementer: false, claim.RoleTester: true})
	wantNoRefusedNotice(t, rig)

	rig.clockAt(podUpdateBound.Add(time.Hour))
	rig.tick()
	rig.tick()

	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("at %s the architect had been told %d times, want once per round", rig.clock.Now(), len(notices))
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("at %s, an hour past the bound, ReplacePod was called %d times under an operator's suspension", rig.clock.Now(), len(calls))
	}
}

func TestPodUpdateNamesTheControllersHoldsInTheNotice(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateSuspended, session: true,
			contract: api.DaemonAPIVersion(), suspendedBy: supervise.SuspendedByController},
		podUpdateRole{role: claim.RoleReviewer, state: supervise.StateSuspended, session: true,
			contract: api.DaemonAPIVersion(), suspendedBy: supervise.SuspendedByController},
		readyWorker(claim.RoleTester),
	)
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleReviewer, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.clockAt(podUpdateBound)
	rig.tick()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("at the bound %s ReplacePod was called %d times under the controller's holds", podUpdateBound, len(calls))
	}
	notices := rig.notices()
	if len(notices) != 1 {
		t.Fatalf("at the bound %s the architect was told %d times, want once", podUpdateBound, len(notices))
	}
	if rows := rig.rows(record.OutboxKindControllerNotice); len(rows) != 0 {
		t.Fatalf("the sweep wrote %d controller notices, want none: the issue's architect is told of a held round", len(rows))
	}
	if notices[0].Role != claim.RoleArchitect {
		t.Errorf("the notice is of %q, want the architect", notices[0].Role)
	}
	reason := notices[0].Reason
	implementer, reviewer := holdName(t, claim.RoleImplementer), holdName(t, claim.RoleReviewer)
	for _, want := range []string{
		"The controller suspended " + implementer + " (suspended), " + reviewer + " (suspended). Only the controller can resume them.",
		"ask the controller to resume them with the `legion` tool's `escalate`",
		"The daemon does not replace the pod until a resume lifts each of these suspensions.",
	} {
		if !strings.Contains(reason, want) {
			t.Errorf("the notice says %q, want it to say %q", reason, want)
		}
	}
	if strings.Contains(strings.ToLower(reason), "operator") {
		t.Errorf("the notice says %q, which names the operator for holds the controller placed", reason)
	}
	wantWaiting(t, notices[0], map[claim.Role]bool{claim.RoleImplementer: false, claim.RoleReviewer: false, claim.RoleTester: true})
	wantNoRefusedNotice(t, rig)

	lines := loggedLines(t, rig.logs.String(), "a suspension that only a resume lifts holds this update round")
	if len(lines) == 0 {
		t.Fatalf("the walk logged no line of the hold, want one naming each hold")
	}
	held, _ := lines[0]["held"].([]any)
	if want := []any{"the controller's suspension holds " + implementer, "the controller's suspension holds " + reviewer}; !slices.Equal(held, want) {
		t.Errorf("the walk's line names the holds %v, want %v", held, want)
	}
}

func TestPodUpdateReplacesThePodWithoutWaitingForAFailedClaim(t *testing.T) {
	t.Parallel()
	behind := supervise.PodUpdateContract - 1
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
		rig.awaitAsked(role, podUpdateRound)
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
	reads := 0
	for _, call := range rig.rt.Calls()[before:] {
		asked = append(asked, call.Method)
		switch call.Method {
		case "WorkspaceWork":
			reads++
		case "ReplacePod", "PodDrift", "PodRepository", "Probe", "Observe", "ReconcileOrphans":
		default:
			t.Errorf("the runtime was called %s for the round, want nothing but the sweep's reads, one read of the workspace and one ReplacePod: %v", call.Method, asked)
		}
	}
	if reads != 1 {
		t.Errorf("the workspace was read %d times for the round, want once before the replacement: %v", reads, asked)
	}
	if lines := loggedLines(t, rig.logs.String(), podUpdateBoundLine); len(lines) != 0 {
		t.Errorf("the sweep logged a bounded end %+v for a round its answers ended", lines)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v; a round that finishes by itself needs no one", notices)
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

func TestPodUpdateWritesOnTheIssueWhenThePodWentWithoutItsRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")

	rig.tickBackIn(podUpdateReplacementPod)

	messages := rig.messages()
	if len(messages) != 1 {
		t.Fatalf("the issue was written on %d times, want once for the pod that went", len(messages))
	}
	if !strings.Contains(messages[0], podUpdateRound) {
		t.Errorf("the message does not name the round %s: %s", podUpdateRound, messages[0])
	}
	if !strings.Contains(messages[0], string(claim.RoleImplementer)) {
		t.Errorf("the message does not name the implementer, which had not answered: %s", messages[0])
	}
	if strings.Contains(messages[0], string(claim.RoleTester)) {
		t.Errorf("the message names the tester, which had answered and lost nothing: %s", messages[0])
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.awaitClaim(role, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times for a pod that is already gone", len(calls))
	}
}

func TestAPodGoneFromAKeptVolumeSaysTheWorkStays(t *testing.T) {
	t.Parallel()
	moved := keptVolumeMovedTo(podUpdateCorrectedRepo)
	before, after := podUpdateStart.Add(-time.Hour), podUpdateStart.Add(time.Minute)
	for _, tc := range []struct {
		name               string
		created            time.Time
		drifted, corrected bool
		disk               string
	}{
		{"a kept volume made before the round opened", before, true, false, podUpdateKeptVolumeStays},
		{"a kept volume made after the round opened", after, true, false, podUpdateDiskLost},
		{"an ephemeral volume", time.Time{}, true, false, podUpdateDiskLost},
		{"a kept volume of a repository the issue has left", before, false, true, moved},
		{"a kept volume of a repository the issue has left, with another drift",
			before, true, true, moved},
		{"an ephemeral volume of a repository the issue has left", time.Time{}, false, true, podUpdateDiskLost},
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
			pushed := podUpdateAtOrigin
			if tc.corrected {
				pushed = pushedMovedTo(podUpdateCorrectedRepo)
			}
			want := implementerLostWith(runtime.RoundReasons(reasons), tc.disk, pushed)

			rig.tick()
			rig.awaitRound(claim.RoleImplementer, podUpdateRound)
			rig.awaitRound(claim.RoleTester, podUpdateRound)
			rig.signal(claim.RoleTester, "a1b2c3d")
			rig.tickBackIn(podUpdateReplacementPod)

			messages := rig.messages()
			if len(messages) != 1 {
				t.Fatalf("the issue was written on %d times, want once for the pod that went", len(messages))
			}
			if messages[0] != want {
				t.Fatalf("the message on the issue =\n%s\nwant\n%s", messages[0], want)
			}
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				rig.awaitClaim(role, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			}
		})
	}
}

const podUpdateOldWorkspace = "/legion/workspaces/acme/widgets/legion-484"

const (
	podUpdateKeptVolumeStays = "The pod's disk is a kept volume, and the volume is still there. " +
		"Work that these roles did not push is on that volume. " +
		"The next pod of this issue mounts the volume."
	podUpdateDiskLost = "The pod's disk went with the pod. Work that these roles did not push is lost."
	podUpdateAtOrigin = "Each role must read its task's branch at origin " +
		"to see the work that it pushed."
)

func implementerLostWith(reasons, disk, pushed string) string {
	return "The pod that ran this issue's roles is gone. " +
		"The daemon opened an update round over that pod (" + podUpdateRound + "). " +
		"The reasons were: " + reasons + ". " +
		"The pod went before the round was over.\n\n" +
		"These roles did not answer the update round before the pod went: " +
		"implementer legion-legion-legion-484-implementer (ready). " + disk +
		"\n\nThe daemon starts each role again, in the same session, on a new pod. " + pushed
}

func keptVolumeMovedTo(to string) string {
	return "The pod's disk is a kept volume, and the volume is still there. " +
		keptWorkMovedTo("Work that these roles did not push", to)
}

func keptWorkMovedTo(unpushed, to string) string {
	return "This issue moved from the repository `" + podUpdateRepo + "` " +
		"to the repository `" + to + "`. " +
		unpushed + " is on that volume, " +
		"in the workspace of `" + podUpdateRepo + "` at `" + podUpdateOldWorkspace + "`. " +
		"The next pod of this issue mounts the volume. " +
		"That pod makes a new workspace of `" + to + "`. " +
		"Every role works in that new workspace. " +
		"No role works in the workspace of `" + podUpdateRepo + "` again. " +
		"To keep that work, read it at `" + podUpdateOldWorkspace + "` in the next pod. " +
		"Put that work on the branch of the working copy that held it in the new workspace. Then push that branch."
}

func pushedMovedTo(to string) string {
	return "Work that each role pushed before the pod went " +
		"is on its task's branch in the repository `" + podUpdateRepo + "`. " +
		"In the new pod, origin is the repository `" + to + "`. " +
		"To see that work, each role must read its task's branch in the repository `" +
		podUpdateRepo + "`."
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

	messages := rig.messages()
	if len(messages) != 1 {
		t.Fatalf("the issue was written on %d times at the sweep that read the pod gone, want once for the pod that went", len(messages))
	}
	if !strings.Contains(messages[0], podUpdateRound) {
		t.Errorf("the message does not name the round %s: %s", podUpdateRound, messages[0])
	}
	if !strings.Contains(messages[0], string(claim.RoleImplementer)) {
		t.Errorf("the message does not name the implementer, which had not answered: %s", messages[0])
	}
	if strings.Contains(messages[0], string(claim.RoleTester)) {
		t.Errorf("the message names the tester, which had answered and lost nothing: %s", messages[0])
	}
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

	if after := rig.messages(); len(after) != 1 {
		t.Fatalf("the issue was written on %d times once a worker answered in the pod that replaced the round's own, want the one report the gone read decided", len(after))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateSignalledAt != nil {
		t.Errorf("the implementer records an answer at %s to a round that is over", c.UpdateSignalledAt)
	}
}

func TestPodUpdateEndsAGonePodsRoundWithNoMessageWhenEveryWorkerAnswered(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
		rig.signal(role, "a1b2c3d")
	}

	rig.podGone()
	rig.tick()

	for _, role := range roles {
		rig.awaitClaim(role, "its round to end at the sweep that read its pod gone",
			func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q; every worker of the round had answered, so the pod took nothing unpushed with it", messages)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v of a round that ended with nothing lost", notices)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times for a pod that is not there", len(calls))
	}
}

func TestPodUpdateKeepsARoundWhoseLiveClaimStopsRecordingItsLivePod(t *testing.T) {
	t.Parallel()
	const replaced = podUpdateReplacedLine
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.settleAll()

	group := rig.snapshot()
	rig.suspendByOperator(claim.RoleImplementer)

	rig.s.reconcilePodUpdates(rig.ctx, group)

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times with no claim recording a process in it", len(calls))
	}
	if lines := loggedLines(t, rig.logs.String(), replaced); len(lines) != 0 {
		t.Fatalf("the sweep logged the pod replaced %d times having replaced nothing: %+v", len(lines), lines)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q of a pod that is still there", messages)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v of a round one sweep away from its replacement", notices)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateSignalledAt == nil {
		t.Fatalf("the claim after the sweep = round %q answered=%t, want the round open on it and its answer standing",
			c.UpdateRound, c.UpdateSignalledAt != nil)
	}

	token := rig.tokens[claim.RoleImplementer]
	conn := fake.NewConn()
	rig.conns.Register(token, conn)
	rig.workers[claim.RoleImplementer] = conn
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdatePod)})
	rig.handle(claim.RoleImplementer, supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
	pod := podOf(rig.claimOf(claim.RoleImplementer).Locator)
	if pod == "" || pod == podUpdatePod {
		t.Fatalf("the operator's resume launched the worker into pod %q, want the pod in place of the round's %s, which nothing holds", pod, podUpdatePod)
	}
	rig.registerInto(claim.RoleImplementer, pod)
	rig.reportsNothingRunning(claim.RoleImplementer)

	rig.awaitSwept(claim.RoleImplementer, "its round to end as the launch's replacement",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if at := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(at) != 1 || at[0].PodUID != podUpdatePod {
		t.Fatalf("the launch replaced %+v, want the round's pod %s once", at, podUpdatePod)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %+v, want none: the launch made the round's replacement", calls)
	}
	if lines := loggedLines(t, rig.logs.String(), replaced); len(lines) != 1 || lines[0]["atLaunch"] != true {
		t.Fatalf("the sweep logged the round's replacement %+v, want once, as made at the launch", lines)
	}
}

func (r *podUpdateRig) suspendByOperator(role claim.Role) {
	r.t.Helper()
	r.suspendBy(role, supervise.SuspendedByOperator)
}

func (r *podUpdateRig) suspendBy(role claim.Role, source supervise.SuspendSource) {
	r.t.Helper()
	r.handle(role, supervise.RequestSuspend{Claim: r.tokens[role], By: source})
	r.awaitClaim(role, "the suspension to let its process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateSuspended && c.Locator == nil
	})
	r.settleAll()
}

func (r *podUpdateRig) resumeInPod(role claim.Role) {
	r.t.Helper()
	token := r.tokens[role]
	conn := fake.NewConn()
	r.conns.Register(token, conn)
	r.workers[role] = conn
	r.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdatePod)})
	r.handle(role, supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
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
		r.t.Fatalf("the %s its operator resumed is %s at %+v, want it ready in the round's own pod %s",
			role, c.State, c.Locator, podUpdatePod)
	}
}

func TestPodUpdateEndsTheRoundWhenTheRuntimeSaysItsUnrecordedPodIsGone(t *testing.T) {
	t.Parallel()
	const overAGonePod = "supervise: the pod of this issue's update round is not there, and every claim of the round had answered; nothing was lost and the round is over"
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.settleAll()
	rig.clockAt(podUpdateBound.Add(time.Hour))

	group := rig.snapshot()
	rig.suspendByOperator(claim.RoleImplementer)
	rig.s.runtime = &podGoneAfterTheDriftRead{Runtime: rig.rt}

	rig.s.reconcilePodUpdates(rig.ctx, group)

	rig.awaitClaim(claim.RoleImplementer, "its round to end with the pod that is not there",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if lines := loggedLines(t, rig.logs.String(), overAGonePod); len(lines) != 1 {
		t.Fatalf("the sweep ended the round over a gone pod %d times, want once: %+v", len(lines), lines)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q; every worker of the round had answered, so the pod took nothing unpushed with it", messages)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v of a round that ended with nothing lost", notices)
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

// (TestAReplacedPhaseWorkerGetsItsUnfinishedTaskOnceWhenItsNewProcessIsReady). This rig
// binds no ready as a fact, so what it reads is the end of the round alone.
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

	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitAsked(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")

	next := rig.restart()

	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		c := next.claimOf(role)
		if c.UpdateRound != podUpdateRound || c.UpdateOpenedAt == nil || c.UpdateTaskedAt == nil {
			t.Fatalf("%s after the restart = %+v, want its open round read back from the store", role, c)
		}
	}
	if c := next.claimOf(claim.RoleImplementer); c.UpdateSignalledAt == nil || c.UpdateHead != "a1b2c3d" {
		t.Fatalf("the implementer's answer did not survive the restart: %+v", c)
	}

	next.drifts(podUpdateDrift)
	next.tick()
	if calls := next.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while the tester had not answered", len(calls))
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
	sup.deps.Runtime, sup.deps.Conns, sup.deps.Store = swept, conns, st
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
		if c.UpdateRound == "" || c.Issue != podUpdateIssue || roundOnRequest(c.UpdateReasons) {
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
		listener: r.listener, asked: r.asked, second: r.second, keptSince: r.keptSince, wakePace: r.wakePace, pod: r.pod}
	next.lane = &outbox{pool: r.pool, records: r.records, project: podUpdateProject, dispatchProject: "LEGION", notices: next.listener, supervisor: sup, log: r.log,
		now: r.clock.Now, alerts: noTopicAlerts(r.t, r.log), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now}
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

func TestPodUpdateIgnoresARetiredClaimsLeftoverRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		podUpdateRole{role: claim.RoleTester, state: supervise.StateRetired, session: true,
			contract: api.DaemonAPIVersion(), round: supervise.PodRound(podUpdatePreviousPod), reasons: podUpdateDrift},
	)
	rig.drifts(podUpdateDrift)

	rig.tick()

	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written on %d times for a retired claim's leftover round: %q", len(messages), messages)
	}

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
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %d times about a retired claim's leftover round", len(notices))
	}
}

func TestPodUpdateWaitsWhileNoClaimRecordsThePod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)

	rig.handle(claim.RoleImplementer, supervise.RequestSuspend{
		Claim: rig.tokens[claim.RoleImplementer], By: supervise.SuspendedByOperator,
	})
	rig.awaitClaim(claim.RoleImplementer, "the operator's suspension to let its process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateSuspended && c.Locator == nil
	})

	rig.tick()
	rig.clock.advance(podUpdateGrace)
	rig.tick()

	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written on %d times while no claim recorded a pod: %q", len(messages), messages)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times with no pod recorded", len(calls))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("the suspended claim's round = %q, want it still open: only the operator's resume ends this wait", c.UpdateRound)
	}
}

func TestPodUpdateDoesNotCallALaunchingClaimUnableToAnswer(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		podUpdateRole{role: claim.RoleTester, state: supervise.StateLaunching, session: true,
			contract: supervise.PodUpdateContract - 1},
	)
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.tick()

	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %d times about a claim that is still launching: %+v", len(notices), notices)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was told to drain the pod for a claim that is still launching: %q", messages)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times while the tester had not answered", len(calls))
	}
}

func TestPodUpdateRevivesNoSuspendedClaimForTheRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		podUpdateRole{role: claim.RoleTester, state: supervise.StateSuspended, session: true,
			contract: supervise.PodUpdateContract - 1, suspendedBy: supervise.SuspendedByDaemon},
	)
	clocks := rig.replacementClocks()
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	for range 3 {
		rig.tick()
	}

	c := rig.claimOf(claim.RoleTester)
	if c.State != supervise.StateSuspended {
		t.Fatalf("the suspended claim is %s after the round's sweeps, want it still suspended", c.State)
	}
	if c.UpdateTaskedAt != nil {
		t.Fatalf("the suspended claim records an ask at %v, want none: the round passes it over", c.UpdateTaskedAt)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the pod was replaced %d times before the implementer answered", len(calls))
	}

	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.awaitReplacement(1, "once the one worker the round asks answered")
	for _, at := range clocks() {
		if !at.Before(podUpdateBound) {
			t.Fatalf("the replacement was made at %s, want it before the bound %s: the round does not wait for the suspended claim", at, podUpdateBound)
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
	if c := rig.claimOf(claim.RoleTester); c.State != supervise.StateSuspended {
		t.Fatalf("the suspended claim is %s after the replacement, want it still suspended", c.State)
	}
}

func TestPodUpdateReadsAReleasedPodAsNoPodRatherThanAPodThatWent(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateSuspended, session: true,
			contract: api.DaemonAPIVersion(), suspendedBy: supervise.SuspendedByReleased},
		podUpdateRole{role: claim.RoleTester, state: supervise.StateSuspended, session: true,
			contract: api.DaemonAPIVersion(), suspendedBy: supervise.SuspendedByReleased},
	)
	rig.drifts(podUpdateDrift)

	rig.tick()

	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Errorf("%s records round %q, want no round over a pod that is already released", role, c.UpdateRound)
		}
	}
	if calls := rig.rt.CallsOf("PodDrift"); len(calls) != 0 {
		t.Errorf("the sweep asked the runtime about a released pod %d times, want none", len(calls))
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Errorf("the issue was told a released pod went with unpushed work: %q", messages)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Errorf("the controller was told about a released pod: %+v", notices)
	}
}

func TestStalePluginLeavesEveryClaimInARoundToThatRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, inPod: true,
			contract: supervise.PodUpdateContract - 1, round: podUpdateRound, reasons: podUpdateDrift},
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

func TestPodUpdateTellsTheControllerWhenTheReplacementKeepsFailing(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.rt.FailReplacePod(errors.New("the api server refused the suspension"))
	rig.tick()

	rig.awaitReplacement(1, "for the one attempt that failed")
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("at %s, before the bound %s, the controller was told %d times", rig.clock.Now(), podUpdateBound, len(notices))
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("the round = %q after a failed replacement, want it still open", c.UpdateRound)
	}

	rig.clockAt(podUpdateBound)
	rig.tick()

	notices := rig.notices()
	if len(notices) != 1 {
		t.Fatalf("at the bound %s the controller was told %d times about a replacement that keeps failing, want once", rig.clock.Now(), len(notices))
	}
	if !strings.Contains(notices[0].Reason, "The pod replacement failed.") || !strings.Contains(notices[0].Reason, "the api server refused the suspension") {
		t.Errorf("the notice says %q, want the failure and the error the runtime gave", notices[0].Reason)
	}
	wantAnswered(t, notices[0], claim.RoleImplementer)
	wantNoRefusedNotice(t, rig)

	rig.tick()
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("after a second refusal past the bound the controller had been told %d times, want once per round", len(notices))
	}
}

func TestPodUpdateNoticeKeepsTheReasonsWhole(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, podUpdateRole{
		role: claim.RoleImplementer, state: supervise.StateReady, session: true, inPod: true,
		contract: api.DaemonAPIVersion(), round: podUpdateRound,
		reasons: recordedReasons(podUpdateTwoReasons),
	})
	rig.rt.FailReplacePod(errors.New("the api server refused the suspension"))

	rig.tick()
	rig.awaitPosted(claim.RoleImplementer)
	rig.clockAt(podUpdateBound)
	rig.tick()

	notices := rig.notices()
	if len(notices) != 1 {
		var calls []string
		for _, call := range rig.rt.Calls() {
			calls = append(calls, call.Method)
		}
		t.Fatalf("the architect was told %d times, want once past the round's bound\nthe runtime's calls: %s\nthe sweep's log:\n%s",
			len(notices), strings.Join(calls, " "), rig.logs.String())
	}
	if notices[0].Update == nil {
		t.Fatalf("the notice %+v carries no account of the round", notices[0])
	}
	if got, want := notices[0].Update.Reasons, recordedReasons(podUpdateTwoReasons); got != want {
		t.Fatalf("the notice carries reasons %q, want the one string the round records, %q", got, want)
	}
}

func wantAnswered(t *testing.T, notice record.ControllerNotice, roles ...claim.Role) {
	t.Helper()
	if notice.Update == nil || len(notice.Update.Waiting) != len(roles) {
		t.Fatalf("the notice waits on %+v, want %v", notice.Update, roles)
	}
	for i, role := range roles {
		if got := notice.Update.Waiting[i]; got.Role != role || !got.Answered {
			t.Errorf("the notice lists %+v, want the %s marked as having answered", got, role)
		}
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

func TestPodUpdateTellsTheControllerWhenNoClaimRecordsThePod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.handle(claim.RoleImplementer, supervise.RequestSuspend{
		Claim: rig.tokens[claim.RoleImplementer], By: supervise.SuspendedByOperator,
	})
	rig.awaitClaim(claim.RoleImplementer, "the operator's suspension to let its process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateSuspended && c.Locator == nil
	})

	rig.clockAt(podUpdateBound.Add(-time.Minute))
	rig.tick()

	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("at %s, a minute before the bound, the controller was told %d times", rig.clock.Now(), len(notices))
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times for a round no claim records a pod of", len(calls))
	}

	rig.clockAt(podUpdateBound)
	rig.tick()

	notices := rig.notices()
	if len(notices) != 1 {
		t.Fatalf("at the bound %s the controller was told %d times about a round whose issue records no pod, want once", rig.clock.Now(), len(notices))
	}
	if notices[0].Update == nil || notices[0].Update.Round != podUpdateRound {
		t.Fatalf("the notice carries %+v, want the round it is of", notices[0].Update)
	}
	if waiting := notices[0].Update.Waiting; len(waiting) != 1 ||
		waiting[0].Role != claim.RoleImplementer || waiting[0].State != string(supervise.StateSuspended) {
		t.Fatalf("the notice waits on %+v, want the suspended implementer alone", notices[0].Update.Waiting)
	}
	if !strings.Contains(notices[0].Reason, "An operator suspended") || !strings.Contains(notices[0].Reason, string(claim.RoleImplementer)) {
		t.Errorf("the notice says %q, want it to name the operator's suspension of the implementer", notices[0].Reason)
	}
	wantNoRefusedNotice(t, rig)
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written on %d times: %q. The operator reads this round through the notice", len(messages), messages)
	}

	rig.clockAt(podUpdateBound.Add(time.Hour))
	rig.tick()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("at %s ReplacePod called %d times under the operator's suspension", rig.clock.Now(), len(calls))
	}

	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("the controller was told %d times over two bounds, want once per round", len(notices))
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
					contract: supervise.PodUpdateContract - 1},
				podUpdateRole{role: claim.RoleTester, state: supervise.StateReady, session: true, inPod: true,
					contract: supervise.PodUpdateContract - 1},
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

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")

	group := rig.snapshotWithout(claim.RoleTester)

	rig.settleAll()
	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		rig.startInPod(claim.RoleTester, podUpdatePod)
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
		t.Fatalf("the pod was replaced %d times while the role of the next phase had not answered", len(calls))
	}

	rig.signal(claim.RoleTester, "e4f5a6b")
	rig.tick()

	rig.awaitReplacement(1, "once every worker of the issue answered")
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
		t.Fatalf("the pod was replaced at %s, want it before the bound %s: every answer stood", now, podUpdateBound)
	}
}

func TestStalePluginLeavesAClaudeWorkerBelowTheContractToItsRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, inPod: true,
			contract: supervise.PodUpdateContract - 1},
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
		CapabilityHash: []byte(claim.RoleImplementer), PluginContract: supervise.PodUpdateContract - 1,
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
	asked := rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	if asked.Pending != nil {
		t.Fatalf("the Claude Code worker holds %+v, want no task: the round's ask is a message on its topic", asked.Pending)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %+v about a worker the round carries by itself", notices)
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
	rig.handle(claim.RoleImplementer, supervise.RequestSuspend{
		Claim: rig.tokens[claim.RoleImplementer], By: supervise.SuspendedByDaemon,
	})
	rig.awaitClaim(claim.RoleImplementer, "the suspension to let its process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateSuspended && c.Locator == nil
	})

	replaced := rig.awaitIssueReplacement("once every worker of the round answered and none runs in the pod")
	if replaced.Issue != podUpdateIssue || replaced.PodUID != podUpdatePod {
		t.Fatalf("the pod was replaced by issue as %+v, want issue %s and the round's pod %s", replaced, podUpdateIssue, podUpdatePod)
	}
	rig.awaitClaim(claim.RoleImplementer, "its round to end with the replacement by issue",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	wantPodlessEnd(t, rig, false, nil, claim.RoleImplementer)

	for range 2 {
		rig.clock.advance(podUpdateGrace)
		rig.tick()
	}

	if notices := rig.notices(); len(notices) != 0 {
		t.Fatalf("the controller was told %d times about a round every worker answered: %+v", len(notices), notices)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written on %d times: %q", len(messages), messages)
	}
	if calls := rig.issueReplacements(); len(calls) != 1 {
		t.Fatalf("the pod was replaced by issue %d times over the round and two bounds after it, want once", len(calls))
	}
}

func TestPodUpdatePodlessNoticeMarksWhichWorkersAnswered(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.suspendByOperator(role)
	}

	rig.clockAt(podUpdateBound)
	rig.tick()

	notices := rig.notices()
	if len(notices) != 1 {
		t.Fatalf("at the bound %s the controller was told %d times about a podless round an operator holds, want once", rig.clock.Now(), len(notices))
	}
	wantWaiting(t, notices[0], map[claim.Role]bool{claim.RoleImplementer: true, claim.RoleTester: false})
	for _, want := range []string{"No claim of this issue records a process in a pod", "An operator suspended", string(claim.RoleTester)} {
		if !strings.Contains(notices[0].Reason, want) {
			t.Errorf("the notice says %q, want it to say %q", notices[0].Reason, want)
		}
	}
	wantNoRefusedNotice(t, rig)
}

func TestPodUpdateReadsAClaimMidRelaunchWithoutWaitingAndCountsItUnanswered(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.settleAll()

	released := make(chan struct{})
	read := make(chan []supervise.Claim, 1)
	rig.rt.HoldResume(func() {
		rig.rt.HoldResume(nil)
		_, live := rig.s.liveGroup(rig.snapshot())
		read <- live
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
	live := testwait.Receive(t, "the live read while a claim's machine is inside a Resume; a read that waits on the decision gives none", read)
	release()

	var answered []claim.Role
	for _, c := range live {
		if c.UpdateSignalledAt != nil {
			answered = append(answered, c.Role)
		}
	}
	if len(answered) != 1 || answered[0] != claim.RoleImplementer {
		t.Fatalf("the live read counts %v as answered, want the implementer alone: a claim whose machine is deciding has not answered", answered)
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

func TestPodUpdateNamesOnlyTheRoundsOwnMembersAsHavingLostWork(t *testing.T) {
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

	messages := rig.messages()
	if len(messages) != 1 {
		t.Fatalf("the issue was written on %d times, want once for the pod that went: %q", len(messages), messages)
	}
	if !strings.Contains(messages[0], string(claim.RoleImplementer)) {
		t.Errorf("the message does not name the implementer, which had not answered when the pod went: %s", messages[0])
	}
	if strings.Contains(messages[0], string(claim.RoleTester)) {
		t.Errorf("the message names the tester, which answered before the pod went and whose round has already ended: %s", messages[0])
	}
	if strings.Contains(messages[0], string(claim.RoleReviewer)) {
		t.Errorf("the message names the reviewer, which was first started in the pod that replaced the round's own: %s", messages[0])
	}
	rig.awaitClaim(claim.RoleImplementer, "its round to end with the report",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times for a pod that is already gone", len(calls))
	}
}

func TestPodUpdateRefusesALateAnswerFromAClaimSuspendedAfterItLeftTheRound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)

	rig.displacedInto(claim.RoleImplementer, podUpdateReplacementPod)
	token := rig.tokens[claim.RoleImplementer]
	rig.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: token})
	held, _ := rig.sup.Machine(token)
	if err := held.Handle(rig.ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByOperator}); !errors.Is(err, supervise.ErrSuspendHeld) {
		t.Fatalf("the operator's suspension during the turn returned %v, want it held for that turn", err)
	}
	rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: token})
	suspended := rig.awaitClaim(claim.RoleImplementer, "the suspension to take its process",
		func(c supervise.Claim) bool { return c.State == supervise.StateSuspended && c.Locator == nil })
	if suspended.UpdateLeftRound != podUpdateRound || suspended.UpdateSignalledAt != nil {
		t.Fatalf("the suspended claim left %q with answered=%t, want the round it left standing unanswered",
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
		t.Fatalf("the late answer from the suspended claim returned %v, want the refusal of a claim that left the round", err)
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
	const held = "supervise: every worker of this update round has answered; the replacement waits for the turns still running"
	const overAGonePod = "supervise: the pod this issue's update round was opened over is gone; the round is over"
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
	if notices := rig.notices(); len(notices) != 0 {
		t.Errorf("the controller was told %q, over %+v: the round it names is of a pod that is gone, and nothing of that round waits on a turn",
			notices[0].Reason, notices[0].Update)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Errorf("the issue was written %q; every worker of the round had answered before its pod went", messages)
	}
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
	recorded := rig.claimOf(claim.RoleImplementer).Session

	rig.handle(claim.RoleImplementer, supervise.RequestSuspend{Claim: token, Reason: "fresh session",
		By: supervise.SuspendedByOperator, NeverHold: true})
	rig.awaitClaim(claim.RoleImplementer, "the fresh session's suspension to let its process go",
		func(c supervise.Claim) bool { return c.State == supervise.StateSuspended && c.Locator == nil })
	rig.handle(claim.RoleImplementer, supervise.RequestForgetSession{Claim: token, Session: recorded, By: supervise.SuspendedByOperator})
	conn := fake.NewConn()
	rig.conns.Register(token, conn)
	rig.workers[claim.RoleImplementer] = conn
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdateReplacementPod)})
	rig.handle(claim.RoleImplementer, supervise.RequestResume{Claim: token, By: supervise.SuspendedByOperator})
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
		waits = "supervise: no claim of this issue records a pod; its update round waits for one to run again"
		ended = "supervise: no claim of this issue records a pod, and the issue's Sandbox no longer holds the pod its update round was opened over"
		lost  = "supervise: the pod of an open update round is gone; the roles that had not answered lost what they had not pushed"
	)
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for name, now := range map[string]string{
		"the issue's Sandbox holds another pod": podUpdateReplacementPod,
		"the issue's Sandbox holds no pod":      "",
	} {
		t.Run(name, func(t *testing.T) {
			rig := newPodUpdateRig(t,
				podUpdateRole{role: claim.RoleImplementer, state: supervise.StateSuspended, session: true, contract: api.DaemonAPIVersion(),
					round: podUpdateRound, reasons: podUpdateDrift, suspendedBy: supervise.SuspendedByOperator},
				podUpdateRole{role: claim.RoleTester, state: supervise.StateSuspended, session: true, contract: api.DaemonAPIVersion(),
					round: podUpdateRound, reasons: podUpdateDrift, signalled: true, suspendedBy: supervise.SuspendedByDaemon},
			)
			rig.drifts(podUpdateDrift)

			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.tick()
			rig.settleAll()
			for _, role := range roles {
				if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
					t.Fatalf("the %s is in round %q while the issue's Sandbox holds the round's own pod, want the round waiting", role, c.UpdateRound)
				}
			}
			if calls := rig.rt.CallsOf("IssuePod"); len(calls) != 1 || calls[0].Issue != podUpdateIssue {
				t.Fatalf("the sweep asked the runtime about the issue's pod %+v, want once about %s", calls, podUpdateIssue)
			}
			if lines := loggedLines(t, rig.logs.String(), waits); len(lines) != 1 {
				t.Errorf("the sweep logged the podless round's wait %d times, want once: %+v", len(lines), lines)
			}
			if lines := loggedLines(t, rig.logs.String(), ended); len(lines) != 0 {
				t.Errorf("the sweep ended a round whose pod the issue's Sandbox still holds: %+v", lines)
			}
			if messages := rig.messages(); len(messages) != 0 {
				t.Fatalf("the issue was written %q of a pod that is still there", messages)
			}
			if asked := rig.byIssueAsks(); len(asked) != 0 {
				t.Fatalf("the runtime was asked to replace the pod by issue %+v under an operator's suspension, want nothing", asked)
			}

			rig.rt.ScriptIssuePod(podUpdateIssue, now)
			rig.tick()

			for _, role := range roles {
				rig.awaitClaim(role, "its round to end with its pod gone",
					func(c supervise.Claim) bool { return c.UpdateRound == "" })
			}
			if lines := loggedLines(t, rig.logs.String(), ended); len(lines) != 1 || lines[0]["sandboxPod"] != now {
				t.Errorf("the sweep logged the podless round's reading %d times, want once naming the pod %q the Sandbox holds: %+v",
					len(lines), now, lines)
			}
			if lines := loggedLines(t, rig.logs.String(), lost); len(lines) != 1 || lines[0]["pod"] != podUpdatePod {
				t.Errorf("the sweep logged the end of the podless round %d times, want once naming the round's own pod %s: %+v",
					len(lines), podUpdatePod, lines)
			}
			messages := rig.messages()
			if len(messages) != 1 {
				t.Fatalf("the issue was written on %d times, want once for the pod that went: %q", len(messages), messages)
			}
			if !strings.Contains(messages[0], string(claim.RoleImplementer)) || strings.Contains(messages[0], string(claim.RoleTester)) {
				t.Errorf("the message does not name the implementer alone, the one member that had not answered: %s", messages[0])
			}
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
				t.Errorf("ReplacePod called %d times while the tester had not answered", len(calls))
			}
			if calls := rig.rt.CallsOf("IssuePod"); len(calls) != 0 {
				t.Errorf("the sweep asked the runtime about the issue's Sandbox %+v, want nothing of a round whose claims record its pod", calls)
			}
		})
	}
}

func TestPodUpdateTellsTheIssueNothingWhenAnAnsweredWorkerTakesATurnInTheNewPod(t *testing.T) {
	t.Parallel()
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
	token := rig.tokens[claim.RoleImplementer]
	rig.envoyTurn(claim.RoleImplementer)
	rig.handle(claim.RoleImplementer, supervise.StreamTurnEnd{Claim: token})
	rig.settleAll()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateSignalledAt == nil || c.UpdateLeftRound != podUpdateRound {
		t.Fatalf("the relaunched worker after a turn of its own = answered=%t, left %q; want its answer to the dead pod's round standing",
			c.UpdateSignalledAt != nil, c.UpdateLeftRound)
	}

	rig.tick()

	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q; every worker of the round had answered before its pod went", messages)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Errorf("the controller was told %+v of a round that ended with nothing lost", notices)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Errorf("ReplacePod called %d times for a pod that is already gone", len(calls))
	}
	for _, role := range roles {
		rig.awaitClaim(role, "its round to end over the pod that is gone",
			func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
}

func TestPodUpdateTellsTheIssueNothingWhenTheReplacementTimesOutAfterItsSuspensionLanded(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)

	rig.tick()
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
		rig.signal(role, "a1b2c3d")
	}
	rig.rt.FailReplacePod(fmt.Errorf("wait for the pod of the suspended sandbox to go: %w", context.DeadlineExceeded))

	rig.awaitReplacement(1, "once every worker answered")

	for _, role := range roles {
		if c := rig.claimOf(role); c.UpdateRound != podUpdateRound || c.UpdateSignalledAt == nil {
			t.Fatalf("the %s after the replacement failed = round %q answered=%t, want the round open with its answer standing",
				role, c.UpdateRound, c.UpdateSignalledAt != nil)
		}
		rig.displacedInto(role, podUpdateReplacementPod)
	}
	token := rig.tokens[claim.RoleTester]
	rig.envoyTurn(claim.RoleTester)
	rig.handle(claim.RoleTester, supervise.StreamTurnEnd{Claim: token})
	rig.settleAll()

	rig.tick()

	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q; every worker of the round had answered before the replacement took its pod", messages)
	}
	if notices := rig.notices(); len(notices) != 0 {
		t.Errorf("the controller was told %+v of a round whose pod the replacement took", notices)
	}
	if calls := rig.replacements(); len(calls) != 1 {
		t.Errorf("the pod was replaced %d times, want the one call that timed out: the pod it names is gone", len(calls))
	}
	for _, role := range roles {
		rig.awaitClaim(role, "its round to end over the pod the replacement took",
			func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
}

func TestPodUpdateTellsTheIssueOnceOfAWorkerThatAnswersOnlyInTheNewPod(t *testing.T) {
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

	messages := rig.messages()
	if len(messages) != 1 {
		t.Fatalf("the issue was written on %d times, want once for the pod that went: %q", len(messages), messages)
	}
	if !strings.Contains(messages[0], string(claim.RoleImplementer)) {
		t.Errorf("the message does not name the implementer, which had answered nothing when the pod went: %s", messages[0])
	}
	if strings.Contains(messages[0], string(claim.RoleTester)) {
		t.Errorf("the message names the tester, which answered before the pod went: %s", messages[0])
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Errorf("ReplacePod called %d times for a pod that is already gone", len(calls))
	}
	for _, role := range roles {
		rig.awaitClaim(role, "its round to end with the report",
			func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}

	rig.tick()

	if after := rig.messages(); len(after) != 1 {
		t.Fatalf("the issue was written on %d times over two sweeps, want the one report the round's end decided: %q", len(after), after)
	}
}
