package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// adoptionProject is the Dispatch project of every issue here; its claims, its trees and its
// runtime are keyed by the normalized token "legion" (claim.ProjectToken).
const adoptionProject = "LEGION"

// adoptionRig is one daemon's workflow and supervision over a database of its own: the record
// store, the workflow engine and admission as the handlers every fact is applied through, the
// outbox runner, and a supervisor whose claim store is the daemon's own, so the workflow reads each
// claim and its pending task from Postgres where a live daemon leaves them. The supervisor is wired
<<<<<<< ours
// as daemon_supervision.go wires it but for the background read: the App identity and the turn
// answer (adoptingWithNoBackgroundRead), the step check (Deps.StepStands), the root architect's two
// answers (Deps.RootHears, Deps.RootTask), and the ready and failure facts each claim's machine
// reports (workflowRuntime.terminal).
||||||| base
// as daemon.go wires it but for the background read: the App identity and the turn answer
// (adoptingWithNoBackgroundRead), the step check (Deps.StepStands), the root architect's two
// answers (Deps.RootHears, Deps.RootTask), and the ready and failure facts each claim's machine
// reports (workflowRuntime.terminal).
=======
// as daemon.go wires it: the step check (Deps.StepStands), the root architect's two answers
// (Deps.RootHears, Deps.RootTask), and the ready and failure facts each claim's machine reports
// (workflowRuntime.terminal).
>>>>>>> theirs
type adoptionRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	st        *store.Store
	engine    *workflow.Engine
	admission *admit.Admission
	sup       *supervisor
	rt        *fake.Runtime
	runner    *outbox
	// workers is the connection each claim's agent is reached over, made when the rig first boots
	// or restores the claim; it records every prompt the daemon sends that agent.
	workers map[claim.Token]*fake.Conn
	// ran is the newest start row the rig has run.
	ran int64
}

func newAdoptionRig(t *testing.T) *adoptionRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: adoptionProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
	admission := admit.New(records, engine, 2, adoptionProject, quietLogger())
	answers := &workflowRuntime{pool: pool, records: records, handlers: []intake.Handler{engine, admission}, log: quietLogger()}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = st
	sup.deps.StepStands = answers.stepStands
	sup.deps.RootHears = answers.rootHears
	sup.deps.RootTask = answers.rootTask
	sup.OnDurableState(answers.terminal)
	return &adoptionRig{
		t: t, ctx: ctx, pool: pool, records: records, st: st, engine: engine, admission: admission, sup: sup, rt: rt,
		workers: map[claim.Token]*fake.Conn{},
		runner: &outbox{
			log: quietLogger(), pool: pool, dispatchProject: adoptionProject, records: records, supervisor: sup,
			handlers: []intake.Handler{engine, admission}, trees: st, tokens: outboxTokens{}, project: "legion",
			stateDir: t.TempDir(), now: time.Now,
			acts: outboxActs{provision: func(_ context.Context, req workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + req.Issue}, nil
			}},
		},
	}
}

func (r *adoptionRig) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	return mustClaimToken(r.t, issue, role)
}

// put records each issue as the workflow holds it.
func (r *adoptionRig) put(issues ...record.Issue) {
	r.t.Helper()
	for _, issue := range issues {
		putOutboxIssue(r.t, r.pool, r.records, issue)
	}
}

// openTree opens root's tree lifecycle as admission opened it when the tree first ran, which a
// tree keeps through its linger: every claim of it is bound to that lifecycle.
func (r *adoptionRig) openTree(root string) {
	r.t.Helper()
	if _, err := r.st.OpenTreeLifecycle(r.ctx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
}

// adoptionSession is the session the agent of issue's role registers and the file it keeps it in:
// the one a live claim is seeded with, and the one a claim that keeps none boots on.
func adoptionSession(issue string, role claim.Role) (session, file string) {
	return "ses_" + issue + "_" + string(role), "/sessions/" + issue + "-" + string(role) + ".jsonl"
}

// live is the claim of issue's role as a running agent leaves it between turns: launched in tree,
// registered and ready on its session, holding nothing.
func (r *adoptionRig) live(tree, issue string, role claim.Role) supervise.Claim {
	r.t.Helper()
	token := r.token(issue, role)
	session, file := adoptionSession(issue, role)
	return supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue, Role: role, Generation: 1,
		State: supervise.StateReady, Session: session, SessionFile: file,
		PluginContract: r.sup.deps.PluginContract, Locator: workingPane(token)}
}

// suspended is the claim of issue's role as a close or a linger leaves it: suspended by the daemon
// with its session kept, so the start that brings it back resumes that session.
func (r *adoptionRig) suspended(tree, issue string, role claim.Role) supervise.Claim {
	r.t.Helper()
	c := r.live(tree, issue, role)
	c.State, c.SuspendedBy, c.Locator = supervise.StateSuspended, supervise.SuspendedByDaemon, nil
	return c
}

// admitClaims writes each claim as the daemon admits one, bound to its tree's lifecycle.
func (r *adoptionRig) admitClaims(claims ...supervise.Claim) {
	r.t.Helper()
	for _, c := range claims {
		if _, err := r.st.AdmitClaim(r.ctx, c); err != nil {
			r.t.Fatalf("admit %s: %v", c.Token, err)
		}
	}
}

// restoreClaims builds the machine of every claim the store holds, as a boot restores them, each
// with its agent's connection.
func (r *adoptionRig) restoreClaims() {
	r.t.Helper()
	claims, err := r.st.EveryClaimOfProject(r.ctx, "legion")
	if err != nil {
		r.t.Fatalf("read the seeded claims: %v", err)
	}
	if _, err := r.sup.restore(r.ctx, claims); err != nil {
		r.t.Fatalf("restore the seeded claims: %v", err)
	}
	for _, c := range claims {
		r.worker(c.Token)
	}
}

// worker is the connection the agent of token's claim is reached over, registered the first time
// it is asked for.
func (r *adoptionRig) worker(token claim.Token) *fake.Conn {
	if conn, ok := r.workers[token]; ok {
		return conn
	}
	conn := fake.NewConn()
	r.sup.deps.Conns.(*fake.Conns).Register(token, conn)
	r.workers[token] = conn
	return conn
}

// apply is one fact as the daemon applies it: through the engine and admission, in one transaction
// keyed by its id.
func (r *adoptionRig) apply(id string, fact intake.Fact) {
	r.t.Helper()
	applyFact(r.t, r.pool, "test", id, fact, r.engine, r.admission)
}

// run runs every start row the outbox holds past the last one the rig ran, oldest first, as the
// supervise lane runs one — leased, executed and finished — and waits for every send that started.
// These are the rows the builders wrote; nothing here writes one.
func (r *adoptionRig) run() {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind, issue, payload from outbox
		where kind = 'supervise' and payload->>'op' = 'start' and id > $1 order by id`, r.ran)
	if err != nil {
		r.t.Fatalf("read the start rows: %v", err)
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
	})
	if err != nil {
		r.t.Fatalf("scan the start rows: %v", err)
	}
	if len(queued) == 0 {
		r.t.Fatalf("no start row past row %d: the builder wrote none", r.ran)
	}
	for _, row := range queued {
		row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
		if err := r.runner.execute(r.ctx, row); err != nil {
			r.t.Fatalf("run the start row %d of %s: %v", row.ID, row.Issue, err)
		}
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.FinishOutbox(r.ctx, tx, row.ID, row.LeaseToken)
		}); err != nil {
			r.t.Fatalf("finish the start row %d: %v", row.ID, err)
		}
		r.ran = row.ID
	}
	r.settle()
}

// settle waits for every send any machine started to have had its outcome handled.
func (r *adoptionRig) settle() {
	for _, m := range r.sup.supervised() {
		m.Wait()
	}
}

func (r *adoptionRig) machine(issue string, role claim.Role) *supervise.Machine {
	r.t.Helper()
	m, ok := r.sup.Machine(r.token(issue, role))
	if !ok {
		r.t.Fatalf("%s holds no claim of its %s", issue, role)
	}
	return m
}

func (r *adoptionRig) claimOf(issue string, role claim.Role) supervise.Claim {
	r.t.Helper()
	return r.machine(issue, role).Claim()
}

// handle hands the claim of issue's role ev, as a source that hands a machine its event directly
// does, and waits for the send it may start.
func (r *adoptionRig) handle(issue string, role claim.Role, ev supervise.Event) {
	r.t.Helper()
	m := r.machine(issue, role)
	if err := m.Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("%s's %s handled %T: %v", issue, role, ev, err)
	}
	m.Wait()
}

// boot is the agent of issue's role coming up on the launch its claim stands at: the shim's hello,
// the agent's registration and its ready, on the session the claim keeps, or a fresh one for a
// claim that has none. The ready is what sends a task the claim holds.
func (r *adoptionRig) boot(issue string, role claim.Role) {
	r.t.Helper()
	token := r.token(issue, role)
	r.worker(token)
	c := r.claimOf(issue, role)
	session, file := c.Session, c.SessionFile
	if session == "" {
		session, file = adoptionSession(issue, role)
	}
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: c.Generation},
		supervise.RequestRegister{Claim: token, Generation: c.Generation, Session: session, SessionFile: file},
		supervise.RequestReady{Claim: token, Generation: c.Generation, Session: session},
	} {
		r.handle(issue, role, ev)
	}
	if got := r.claimOf(issue, role).State; !supervise.SaidReady(got) {
		r.t.Fatalf("%s's %s after its ready is %s, want a claim that can be prompted", issue, role, got)
	}
}

// delivered is the delivery id of every prompt the agent of issue's role was sent, in order.
func (r *adoptionRig) delivered(issue string, role claim.Role) []string {
	r.t.Helper()
	conn, ok := r.workers[r.token(issue, role)]
	if !ok {
		return nil
	}
	var ids []string
	for _, prompt := range conn.Prompts() {
		ids = append(ids, prompt.DeliveryID)
	}
	return ids
}

// wantNothingSent holds issue's role to nothing at all: no task held and no prompt.
func (r *adoptionRig) wantNothingSent(issue string, role claim.Role) {
	r.t.Helper()
	if held := r.claimOf(issue, role).Pending; held != nil {
		r.t.Errorf("%s's %s holds %+v, want no task", issue, role, held)
	}
	if got := r.delivered(issue, role); len(got) != 0 {
		r.t.Errorf("%s's %s was prompted with %v, want nothing sent", issue, role, got)
	}
}
