package daemon

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	rigProject = "legion"
	rigIssue   = "LEGION-484"
	rigRepo    = "acme/widgets"
	rigSilence = 30 * time.Minute
)

var rigStart = time.Date(2026, 10, 29, 9, 0, 0, 0, time.UTC)

// rigWorker is one claim the supervision rig seeds on its issue.
type rigWorker struct {
	role     claim.Role
	state    supervise.ClaimState
	session  bool
	located  bool
	contract int
	serving  uint64
	given    int64
	agent    claim.Role
}

// readyWorker is a claim whose agent runs in the issue's actor with a session, on this build's
// plugin contract.
func readyWorker(role claim.Role) rigWorker {
	return rigWorker{role: role, state: supervise.StateReady, session: true, located: true, contract: api.DaemonAPIVersion()}
}

// supervisionRig is the claims of one issue restored into the daemon's supervisor over the fake
// runtime, with the store and the workflow engine behind them.
type supervisionRig struct {
	t       *testing.T
	ctx     context.Context
	s       *supervision
	sup     *supervisor
	rt      *fake.Runtime
	pool    *store.Pool
	records record.Store
	clock   *heldClock
	conns   *fake.Conns
	workers map[claim.Role]*fake.Conn
	tokens  map[claim.Role]claim.Token
	st      *store.Store
	logs    *syncBuffer
	engine  *workflow.Engine
}

func newSupervisionRig(t *testing.T, workers ...rigWorker) *supervisionRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	dsn := pool.Config().ConnString()
	tokens := map[claim.Role]claim.Token{}
	claims := make([]supervise.Claim, 0, len(workers))
	for _, worker := range workers {
		token := mustClaimToken(t, rigIssue, cmp.Or(worker.agent, worker.role))
		tokens[worker.role] = token
		c := supervise.Claim{
			Token: token, Project: rigProject, Tree: rigIssue, Issue: rigIssue, Role: worker.role,
			Generation: 1, State: worker.state, PluginContract: worker.contract,
			ServingGeneration: worker.serving, GivenEntry: worker.given,
		}
		if worker.session {
			c.Session = "ses_" + string(worker.role)
			c.SessionFile = "/sessions/" + string(worker.role) + ".jsonl"
		}
		if worker.located {
			c.Locator = actorLocator(token, rigIssue, "actor-"+strings.ToLower(rigIssue), worker.role)
		}
		claims = append(claims, c)
	}
	seedWorkflowTree(t, dsn, rigProject, record.Issue{
		Key: rigIssue, Repo: rigRepo, DefaultBranch: "main", GitHubRepo: rigRepo,
		Project: "LEGION", Tree: rigIssue, Title: "The supervised issue", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U",
	}, claims...)

	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	clock := &heldClock{at: rigStart}
	rt := fake.NewRuntime()
	rt.Now = clock.Now
	conns := fake.NewConns()
	records := record.NewStore()
	sup := newSupervisor(ctx, st, rigProject, "LEGION", t.TempDir(), quietLogger())
	logs := &syncBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	w := supervisionWorkflow(pool, records, clock, log)
	s := &supervision{
		cfg: config.Config{Project: "LEGION", Runtime: config.Runtime{Name: "actors"}},
		log: log,
		plan: plan{clock: clock, project: rigProject, pluginRelaunchable: true, orphanSweep: orphanSweepInterval,
			enqueue: w.enqueueOutbox, recordedRepository: recordedRepositoryOf(w.recordedIssue), stepStands: w.stepStands},
		runtime: rt, supervisor: sup,
		refreshGate: supervise.NewRefreshGate(0),
		planRole:    planRoleOf(st),
	}
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: conns, Store: st, Specs: recordSpecs{read: w.recordedIssue}, Clock: clock, Log: quietLogger(),
		StepStands:         w.stepStands,
		ClaimActivity:      st.ClaimActivity,
		Limits:             supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:           supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract:     api.DaemonAPIVersion(),
		PluginRelaunchable: true,
		NoPluginInstall:    func(c supervise.Claim) bool { return noPluginInstall(s.cfg)(c) },
		RefreshGate:        supervise.NewRefreshGate(0),
		Worker:             func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	t.Cleanup(sup.stop)
	stored, err := sup.EveryClaimOfProject(ctx)
	if err != nil {
		t.Fatalf("read the seeded claims: %v", err)
	}
	if _, err := sup.restore(ctx, stored); err != nil {
		t.Fatalf("restore the seeded claims: %v", err)
	}
	rig := &supervisionRig{t: t, ctx: pg.Worker(ctx, pg.ClassSupervise), s: s, sup: sup, rt: rt, pool: pool, records: records, clock: clock,
		conns: conns, workers: map[claim.Role]*fake.Conn{}, tokens: tokens, st: st, logs: logs, engine: w.engine}
	for _, worker := range workers {
		if !worker.session {
			continue
		}
		conn := fake.NewConn()
		conns.Register(tokens[worker.role], conn)
		rig.workers[worker.role] = conn
	}
	return rig
}

func supervisionWorkflow(pool *store.Pool, records record.Store, clock *heldClock, log *slog.Logger) *workflowRuntime {
	engine := workflow.New(records, workflow.Config{Project: rigProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: clock.Now}, log, workflowtest.Core)
	return &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION", log: log, engine: engine, handlers: []intake.Handler{engine}}
}

// actorLocator is the locator of the role's process in the issue's actor uid.
func actorLocator(token claim.Token, issue, uid string, role claim.Role) *runtime.Locator {
	return &runtime.Locator{
		Runtime: runtime.RuntimeActors, Claim: token, Incarnation: runtime.ActorIncarnation(uid, 1),
		Actor: &runtime.ActorLocator{Atespace: "legion", Name: "legion-" + strings.ToLower(issue), UID: uid, Role: role, RoleGeneration: 1},
	}
}

func (r *supervisionRig) handle(role claim.Role, ev supervise.Event) {
	r.t.Helper()
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	if err := m.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("%s handled %T: %v", role, ev, err)
	}
}

func (r *supervisionRig) claimOf(role claim.Role) supervise.Claim {
	r.t.Helper()
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	return m.Claim()
}

func (r *supervisionRig) awaitClaim(role claim.Role, what string, want func(supervise.Claim) bool) supervise.Claim {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%s: %s", role, what), func() bool { return want(r.claimOf(role)) })
	return r.claimOf(role)
}

func (r *supervisionRig) rows(kind record.OutboxKind) []record.OutboxRow {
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
