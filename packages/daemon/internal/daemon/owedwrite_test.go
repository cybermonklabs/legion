package daemon

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	owedProject         = "legion"
	owedIssue           = "LEGION-1132"
	owedPod             = "0f2d4a6b-8c1e-4f33-9a57-1d2b3c4e5f60"
	owedWriteFailedLine = "supervise: a claim write the database did not take"
	owedWriteMadeLine   = "supervise: a claim write the database did not take was made"
)

const unmeasuredClaimWrite = 250 * time.Millisecond

func loggedMessage(line string) string { return `"msg":"` + line + `"` }

type owedRole struct {
	role  claim.Role
	state supervise.ClaimState
}

type switchStore struct {
	mu     sync.Mutex
	target supervise.Store
}

func (s *switchStore) use(target supervise.Store) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.target = target
}

func (s *switchStore) now() supervise.Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.target
}

func (s *switchStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	return s.now().AdmitClaim(ctx, c)
}

func (s *switchStore) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	return s.now().CheckLaunch(ctx, c)
}

func (s *switchStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	return s.now().PutClaim(ctx, c)
}

func (s *switchStore) PutDelivery(ctx context.Context, token claim.Token, d supervise.Delivery) error {
	return s.now().PutDelivery(ctx, token, d)
}

func (s *switchStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	return s.now().PutClaimAndDelivery(ctx, c, d)
}

func (s *switchStore) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) (bool, error) {
	return s.now().RetireDelivery(ctx, c, deliveryID)
}

func (s *switchStore) MarkDeliveryRan(ctx context.Context, token claim.Token, deliveryID string) error {
	return s.now().MarkDeliveryRan(ctx, token, deliveryID)
}

func (s *switchStore) PutClaimStep(ctx context.Context, token claim.Token, step supervise.StepRecord) (bool, error) {
	return s.now().PutClaimStep(ctx, token, step)
}

func (s *switchStore) HoldPodReplacement(ctx context.Context, token claim.Token, round string, opened time.Time, hold supervise.PodReplacementHold) (bool, error) {
	return s.now().HoldPodReplacement(ctx, token, round, opened, hold)
}

func (s *switchStore) ReleasePodReplacement(ctx context.Context, token claim.Token, hold supervise.PodReplacementHold) error {
	return s.now().ReleasePodReplacement(ctx, token, hold)
}

func (s *switchStore) HoldSessions(ctx context.Context, project string, token claim.Token, holds []supervise.Hold) ([]claim.Token, error) {
	return s.now().HoldSessions(ctx, project, token, holds)
}

func (s *switchStore) ClaimHolds(ctx context.Context, project string, token claim.Token) ([]supervise.Hold, error) {
	return s.now().ClaimHolds(ctx, project, token)
}

func (s *switchStore) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, bool, error) {
	return s.now().ReleaseHolds(ctx, c, holds)
}

func (s *switchStore) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	return s.now().ReadClaim(ctx, token)
}

type detachedWrites struct{ supervise.Store }

func (s detachedWrites) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	var over bool
	err := withoutTheClaimWriteDeadline(ctx, func(ctx context.Context) (err error) {
		over, err = s.Store.PutClaim(ctx, c)
		return err
	})
	return over, err
}

func (s detachedWrites) PutDelivery(ctx context.Context, token claim.Token, d supervise.Delivery) error {
	return withoutTheClaimWriteDeadline(ctx, func(ctx context.Context) error { return s.Store.PutDelivery(ctx, token, d) })
}

func (s detachedWrites) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	var over bool
	err := withoutTheClaimWriteDeadline(ctx, func(ctx context.Context) (err error) {
		over, err = s.Store.PutClaimAndDelivery(ctx, c, d)
		return err
	})
	return over, err
}

func (s detachedWrites) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) (bool, error) {
	var over bool
	err := withoutTheClaimWriteDeadline(ctx, func(ctx context.Context) (err error) {
		over, err = s.Store.RetireDelivery(ctx, c, deliveryID)
		return err
	})
	return over, err
}

func (s detachedWrites) MarkDeliveryRan(ctx context.Context, token claim.Token, deliveryID string) error {
	return withoutTheClaimWriteDeadline(ctx, func(ctx context.Context) error { return s.Store.MarkDeliveryRan(ctx, token, deliveryID) })
}

func (s detachedWrites) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, bool, error) {
	var freed []supervise.Hold
	var over bool
	err := withoutTheClaimWriteDeadline(ctx, func(ctx context.Context) (err error) {
		freed, over, err = s.Store.ReleaseHolds(ctx, c, holds)
		return err
	})
	return freed, over, err
}

func withoutTheClaimWriteDeadline(ctx context.Context, call func(context.Context) error) error {
	writing, cancel := context.WithCancel(pg.WithoutWriteBound(context.WithoutCancel(ctx)))
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		if ctx.Err() != context.DeadlineExceeded {
			cancel()
		}
	})
	defer stop()
	return call(writing)
}

type claimWriteFault struct {
	supervise.Store
	token claim.Token
	fault func(context.Context) error
}

func (s *claimWriteFault) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if c.Token == s.token {
		return false, s.fault(ctx)
	}
	return s.Store.PutClaim(ctx, c)
}

func (s *claimWriteFault) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	if c.Token == s.token {
		return false, s.fault(ctx)
	}
	return s.Store.PutClaimAndDelivery(ctx, c, d)
}

func (s *claimWriteFault) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) (bool, error) {
	if c.Token == s.token {
		return false, s.fault(ctx)
	}
	return s.Store.RetireDelivery(ctx, c, deliveryID)
}

func refusing(behind supervise.Store, token claim.Token, err error) *claimWriteFault {
	return &claimWriteFault{Store: behind, token: token, fault: func(context.Context) error { return err }}
}

func blocked(t *testing.T, behind supervise.Store, token claim.Token) *claimWriteFault {
	t.Helper()
	outage := testdb.Outage(t, "postgres://legion@127.0.0.1:1/legion?sslmode=disable")
	outage.Silence()
	config, err := pg.PoolConfig(outage.DSN)
	if err != nil {
		t.Fatalf("configure a pool on the database that never answers: %v", err)
	}
	if err := testpool.Size(config); err != nil {
		t.Fatalf("size the pool on the database that never answers: %v", err)
	}
	raw, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool on the database that never answers: %v", err)
	}
	pool := testpg.ForProject(raw).(*store.Pool)
	t.Cleanup(pool.Close)
	return &claimWriteFault{Store: behind, token: token, fault: func(ctx context.Context) error {
		return store.Transact(pg.Worker(ctx, pg.ClassSupervise), pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "select 1")
			return err
		})
	}}
}

func brokenConnection() *pgconn.PgError {
	return &pgconn.PgError{Code: "08006", Message: "server closed the connection unexpectedly", Severity: "FATAL"}
}

type slowClaimWrite struct {
	supervise.Store
	pool  *store.Pool
	token claim.Token
	by    time.Duration
}

func (s slowClaimWrite) wait(ctx context.Context, token claim.Token) error {
	if token != s.token {
		return nil
	}
	_, err := s.pool.Exec(ctx, "select pg_sleep($1)", s.by.Seconds())
	return err
}

func (s slowClaimWrite) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if err := s.wait(ctx, c.Token); err != nil {
		return false, err
	}
	return s.Store.PutClaim(ctx, c)
}

func (s slowClaimWrite) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	if err := s.wait(ctx, c.Token); err != nil {
		return false, err
	}
	return s.Store.PutClaimAndDelivery(ctx, c, d)
}

func (s slowClaimWrite) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) (bool, error) {
	if err := s.wait(ctx, c.Token); err != nil {
		return false, err
	}
	return s.Store.RetireDelivery(ctx, c, deliveryID)
}

type owedWriteRig struct {
	t      *testing.T
	ctx    context.Context
	pool   *store.Pool
	st     *store.Store
	sup    *supervisor
	store  *switchStore
	real   supervise.Store
	tokens map[claim.Role]claim.Token
	logs   *syncBuffer
	write  time.Duration
	extend func(*supervise.Deps)
}

func newOwedWriteRig(t *testing.T, write time.Duration, roles ...owedRole) *owedWriteRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	dsn := pool.Config().ConnString()
	tokens := map[claim.Role]claim.Token{}
	claims := make([]supervise.Claim, 0, len(roles))
	for _, role := range roles {
		token := mustClaimToken(t, owedIssue, role.role)
		tokens[role.role] = token
		claims = append(claims, supervise.Claim{
			Token: token, Project: owedProject, Tree: owedIssue, Issue: owedIssue, Role: role.role,
			Generation: 1, State: role.state, PluginContract: api.DaemonAPIVersion(),
			Session: "ses_" + string(role.role), SessionFile: "/sessions/" + string(role.role) + ".jsonl",
			Locator: podUpdateLocator(token, owedIssue, owedPod),
		})
	}
	seedWorkflowTree(t, dsn, owedProject, record.Issue{
		Key: owedIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: owedIssue, Title: "The claim write the database did not take",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U",
	}, claims...)
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	rig := &owedWriteRig{t: t, ctx: ctx, pool: pool, st: st, tokens: tokens, write: write}
	rig.real = detachedWrites{Store: st}
	rig.boot()
	return rig
}

func (r *owedWriteRig) boot() {
	r.t.Helper()
	if _, err := r.st.HoldRecordedSessions(r.ctx, owedProject, "LEGION", time.Now().UTC()); err != nil {
		r.t.Fatalf("hold the recorded session names: %v", err)
	}
	logs := &syncBuffer{}
	switcher := &switchStore{target: r.real}
	sup := newSupervisor(r.ctx, r.st, owedProject, "LEGION", r.t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: fake.NewRuntime(), Conns: fake.NewConns(), Store: switcher, Specs: outboxSpecs{},
		Clock: stillClock{}, Log: slog.New(slog.NewJSONHandler(logs, nil)),
		Limits: supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts: supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second,
			Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond, ClaimWrite: r.write},
		BoundWrite:     pg.BoundAfterAcquire,
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	if r.extend != nil {
		r.extend(&sup.deps)
	}
	r.t.Cleanup(sup.stop)
	stored, err := sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	r.sup, r.store, r.logs = sup, switcher, logs
}

func (r *owedWriteRig) token(role claim.Role) claim.Token {
	r.t.Helper()
	token, ok := r.tokens[role]
	if !ok {
		r.t.Fatalf("no claim was seeded for the %s", role)
	}
	return token
}

func (r *owedWriteRig) machine(role claim.Role) *supervise.Machine {
	r.t.Helper()
	m, ok := r.sup.Machine(r.token(role))
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	return m
}

func (r *owedWriteRig) handle(role claim.Role, ev supervise.Event) error {
	r.t.Helper()
	return r.machine(role).Handle(r.ctx, ev)
}

func (r *owedWriteRig) turnStart(role claim.Role) supervise.Event {
	r.t.Helper()
	return supervise.StreamTurnStart{Claim: r.token(role)}
}

func (r *owedWriteRig) nudge(role claim.Role) supervise.Event {
	r.t.Helper()
	return supervise.StreamPromptResult{Claim: r.token(role), DeliveryID: "no delivery of this claim", AgentInvoked: true}
}

func (r *owedWriteRig) held(role claim.Role) supervise.ClaimState {
	r.t.Helper()
	return r.machine(role).Claim().State
}

func (r *owedWriteRig) stored(role claim.Role) supervise.ClaimState {
	r.t.Helper()
	return storedClaimState(r.t, r.pool, r.token(role))
}

func (r *owedWriteRig) refuse(role claim.Role, err error) {
	r.t.Helper()
	r.store.use(refusing(r.real, r.token(role), err))
}

func (r *owedWriteRig) block(role claim.Role) {
	r.t.Helper()
	r.store.use(blocked(r.t, r.real, r.token(role)))
}

func (r *owedWriteRig) answers() {
	r.t.Helper()
	r.store.use(r.real)
}

func (r *owedWriteRig) slow(role claim.Role, by time.Duration) {
	r.t.Helper()
	r.store.use(detachedWrites{Store: slowClaimWrite{Store: r.st, pool: r.pool, token: r.token(role), by: by}})
}

func (r *owedWriteRig) owedTurnStart(role claim.Role) {
	r.t.Helper()
	before := r.stored(role)
	if err := r.handle(role, r.turnStart(role)); err == nil {
		r.t.Fatalf("the %s's turn start, whose claim write the store refused, returned no error", role)
	}
	if got := r.held(role); got != supervise.StateWorking {
		r.t.Fatalf("the %s stands %s after its turn started, want working: nothing is put back", role, got)
	}
	if got := r.stored(role); got != before {
		r.t.Fatalf("the %s's row reads %s, want the %s the refused write left", role, got, before)
	}
}

// The claim-write deadline is what ends a decision's wait on a database that has stopped
// answering. With a claim's write already owed and its store blocked — a pool on a listener that
// never answers — the next decision's head is the repair, and the repair is the write: the
// decision returns at the bound and not at the length of the outage, which has no end of its own
// here. The write it could not make is still owed, because a write a deadline cut short is no
// server's refusal, and it lands at the first decision after the database answers again.
//
// Without the bound the machine's lock is held for as long as the connection's own patience,
// which is what every other claim's event and every read of this claim then waits for
// (TestNoDecisionWaitsOnTheClaimWhoseWriteTheDatabaseHasNotTaken).
func TestTheRepairDeadlineEndsADecisionsWaitOnADatabaseThatHasStoppedAnswering(t *testing.T) {
	t.Parallel()
	const claimWrite = 250 * time.Millisecond
	const unbounded = 10 * time.Second
	rig := newOwedWriteRig(t, claimWrite, owedRole{claim.RoleArchitect, supervise.StateReady})
	rig.refuse(claim.RoleArchitect, brokenConnection())
	rig.owedTurnStart(claim.RoleArchitect)

	rig.block(claim.RoleArchitect)
	rig.logs.Reset()
	began := time.Now()
	err := rig.handle(claim.RoleArchitect, rig.nudge(claim.RoleArchitect))
	elapsed := time.Since(began)

	if err != nil {
		t.Fatalf("the decision under the blocked store = %v, want the dropped event's own nil: a repair that fails must not drop the event behind it", err)
	}
	if elapsed < claimWrite {
		t.Fatalf("the decision returned after %s, sooner than the %s bound: its write was never put to the store", elapsed, claimWrite)
	}
	if elapsed > unbounded {
		t.Fatalf("the decision returned after %s, past the %s bound: it waited on the database rather than on the deadline", elapsed, unbounded)
	}
	if logs := rig.logs.String(); !strings.Contains(logs, loggedMessage(owedWriteFailedLine)) || !strings.Contains(logs, `"owed":true`) {
		t.Fatalf("the repair the deadline cut short logged %s, want %q with owed true: a write a deadline cut short is no refusal, and is owed", logs, owedWriteFailedLine)
	}
	if got := rig.stored(claim.RoleArchitect); got != supervise.StateReady {
		t.Fatalf("the row reads %s while the database is away, want the ready row the first failure left", got)
	}

	rig.answers()
	rig.logs.Reset()
	if err := rig.handle(claim.RoleArchitect, rig.nudge(claim.RoleArchitect)); err != nil {
		t.Fatalf("the decision after the database answered again = %v, want none", err)
	}
	if got := rig.stored(claim.RoleArchitect); got != supervise.StateWorking {
		t.Fatalf("the row reads %s after the repair, want the working claim the machine holds", got)
	}
	if logs := rig.logs.String(); !strings.Contains(logs, loggedMessage(owedWriteMadeLine)) {
		t.Fatalf("the repair that landed logged %s, want %q", logs, owedWriteMadeLine)
	}
}

// What the bound buys the rest of the daemon. One claim's writes never answer, so its machine is
// in a decision for the whole of this test; everything else goes on inside the deadline. Another
// claim's turn start is applied and reaches its own row, a read that waits on the held machine's
// lock is answered rather than held for the outage, and the supervisor's stop returns.
//
// This is the whole worth of bounding the write: the machine's lock is what an event of this
// claim, a read of it, and the stop all wait on, and a decision that waits out the connection's
// own patience holds every one of them for the length of the outage.
func TestNoDecisionWaitsOnTheClaimWhoseWriteTheDatabaseHasNotTaken(t *testing.T) {
	t.Parallel()
	const claimWrite = 500 * time.Millisecond
	const answered = 10 * time.Second
	rig := newOwedWriteRig(t, claimWrite,
		owedRole{claim.RoleArchitect, supervise.StateReady},
		owedRole{claim.RoleImplementer, supervise.StateReady})
	rig.refuse(claim.RoleArchitect, brokenConnection())
	rig.owedTurnStart(claim.RoleArchitect)
	rig.block(claim.RoleArchitect)

	architect := rig.token(claim.RoleArchitect)
	const decisions = 20
	for range decisions {
		rig.sup.post(architect, rig.nudge(claim.RoleArchitect))
	}
	testwait.Eventually(t, "the architect's machine to be deciding under the outage", func() bool {
		return rig.machine(claim.RoleArchitect).Deciding() != nil
	})

	began := time.Now()
	implementer := rig.token(claim.RoleImplementer)
	rig.sup.post(implementer, supervise.StreamTurnStart{Claim: implementer})
	testwait.Eventually(t, "the implementer's turn start to reach its row", func() bool {
		return rig.stored(claim.RoleImplementer) == supervise.StateWorking
	})
	if waited := time.Since(began); waited > answered {
		t.Fatalf("the implementer's turn start took %s, past %s: one claim's outage is holding another claim's decision", waited, answered)
	}

	read := make(chan time.Duration, 1)
	machine := rig.machine(claim.RoleArchitect)
	go func() {
		began := time.Now()
		_ = machine.Claim()
		read <- time.Since(began)
	}()
	select {
	case waited := <-read:
		if waited > answered {
			t.Fatalf("the read of the architect's claim waited %s, past %s: it is held for the outage rather than for the deadline", waited, answered)
		}
	case <-time.After(answered):
		t.Fatalf("the read of the architect's claim was not answered within %s: it is held for the outage", answered)
	}

	if got := rig.stored(claim.RoleArchitect); got != supervise.StateReady {
		t.Fatalf("the architect's row reads %s, want the ready row its failed write left: its database answered after all", got)
	}
	if got := rig.held(claim.RoleArchitect); got != supervise.StateWorking {
		t.Fatalf("the architect stands %s, want working", got)
	}

	testwait.Eventually(t, "the architect's machine to be deciding again", func() bool {
		return rig.machine(claim.RoleArchitect).Deciding() != nil
	})
	stopped := make(chan time.Duration, 1)
	go func() {
		began := time.Now()
		rig.sup.stop()
		stopped <- time.Since(began)
	}()
	select {
	case waited := <-stopped:
		if waited > answered {
			t.Fatalf("the supervisor's stop took %s, past %s: it waits the outage out", waited, answered)
		}
	case <-time.After(answered):
		t.Fatalf("the supervisor's stop did not return within %s: it waits the outage out", answered)
	}
}

// The mark is memory and nothing else: a daemon that stops with a write owed loses it, and loses
// the reports owed with it. That is the spec's own answer — the loss is exactly what a crash
// between a decision and its write has always cost, and no part of this change makes a claim fact
// durable that was not durable before — and the point of holding it is that nothing is wedged by
// it. The next boot reads the stored row, takes the claim up from it, and the claim decides
// again.
func TestAnOwedWriteAcrossARestartIsLostAndTheStoredClaimIsTakenUp(t *testing.T) {
	t.Parallel()
	rig := newOwedWriteRig(t, unmeasuredClaimWrite, owedRole{claim.RoleArchitect, supervise.StateReady})
	rig.refuse(claim.RoleArchitect, brokenConnection())
	rig.owedTurnStart(claim.RoleArchitect)

	rig.sup.stop()
	rig.boot()

	if got := rig.held(claim.RoleArchitect); got != supervise.StateReady {
		t.Fatalf("the restored architect stands %s, want the ready row the failed write left", got)
	}
	if got := rig.stored(claim.RoleArchitect); got != supervise.StateReady {
		t.Fatalf("the architect's row reads %s after the restart, want ready: nothing made the lost write", got)
	}

	if err := rig.handle(claim.RoleArchitect, rig.turnStart(claim.RoleArchitect)); err != nil {
		t.Fatalf("the restored architect's turn start = %v, want none", err)
	}
	if got := rig.stored(claim.RoleArchitect); got != supervise.StateWorking {
		t.Fatalf("the restored architect's row reads %s after a turn started, want working", got)
	}
}

// No write that reaches the real database in this file is decided by a clock the rig sets, and
// nothing else in the file pins that: every other row puts a store in the way that withholds its
// answer, so the bound those rows name is measured against that store and never against the
// database. Here the database is only slow — it answers, four times later than the bound the row
// names — and the turn start whose write it takes must still be taken whole.
//
// This is the restart row with a slow database rather than a fresh rig with one, because that is
// the shape CI met the defect in: the first decision write after a boot. The refusal, the stop
// and the boot before the measured write cost a fifth of a second and leave the claim restored
// ready, which a fresh rig would leave too.
//
// The row reads the clock as well as the claim, and that reading is the row's own guard: a turn
// start that returns quickly never reached the slow database, so the write it made proves
// nothing about a bound, and the row says so rather than passing. slowClaimWrite waits on all
// three of a token's claim writes, so no decision of this shape can step past it, and the
// reading catches a fourth path if one is ever added.
//
// The 250 ms is the incident's own figure, and this is the only row where it bounds a write a
// real database takes: the 250 ms at unmeasuredClaimWrite is a figure nothing waits out, and the
// one in TestTheRepairDeadlineEndsADecisionsWaitOnADatabaseThatHasStoppedAnswering is measured
// against a store that never answers. It is what makes this row red with the detach removed,
// whatever bound the other rows name. A row taking production's own 5 s default instead would
// swallow the delay and prove nothing.
func TestARealWriteTheDatabaseIsSlowToTakeIsNotCutShortByTheRowsBound(t *testing.T) {
	t.Parallel()
	const claimWrite = 250 * time.Millisecond
	const slow = 4 * claimWrite
	rig := newOwedWriteRig(t, claimWrite, owedRole{claim.RoleArchitect, supervise.StateReady})
	rig.refuse(claim.RoleArchitect, brokenConnection())
	rig.owedTurnStart(claim.RoleArchitect)

	rig.sup.stop()
	rig.boot()
	rig.slow(claim.RoleArchitect, slow)

	began := time.Now()
	err := rig.handle(claim.RoleArchitect, rig.turnStart(claim.RoleArchitect))
	took := time.Since(began)

	if err != nil {
		t.Fatalf("the restored architect's turn start, whose write the database took %s over = %v, want none: a bound of the rig's cut a healthy write short", slow, err)
	}
	if took < slow {
		t.Fatalf("the restored architect's turn start returned after %s, sooner than the %s the slow database holds a claim write: its write never reached that database, so this row measured nothing", took, slow)
	}
	if got := rig.stored(claim.RoleArchitect); got != supervise.StateWorking {
		t.Fatalf("the restored architect's row reads %s after a turn started, want working", got)
	}
}

// The report a decision owed reaches the daemon itself, and not only the machine's callback. A
// claim whose ready the store did not take tells the daemon nothing at the time — the fact the
// daemon would act on is one the row does not hold — and once the repair has made the write, the
// report travels the daemon's own path: Machine.OnDurableState to supervisor.durableState to
// workflowRuntime.claimDurableState, which applies the claim's ready as a workflow fact
// (applyTerminal). The fact's own row is what this reads, because that row is what the daemon
// did with the report: written in the transaction that applies the fact, keyed on the claim and
// the generation the report named (terminalEventID), and never written by anything else.
func TestTheOwedReportsReachTheDaemonOnceTheRepairLands(t *testing.T) {
	t.Parallel()
	rig := newOwedWriteRig(t, unmeasuredClaimWrite, owedRole{claim.RoleArchitect, supervise.StateRegistered})
	workflow := &workflowRuntime{pool: rig.pool, records: record.NewStore(), log: quietLogger()}
	rig.sup.OnDurableState(workflow.claimDurableState)
	architect := rig.machine(claim.RoleArchitect).Claim()
	readyFact := terminalEventID(architect, supervise.StateReady)

	rig.refuse(claim.RoleArchitect, brokenConnection())
	if err := rig.handle(claim.RoleArchitect, supervise.RequestReady{
		Claim: architect.Token, Generation: architect.Generation, Session: architect.Session,
	}); err == nil {
		t.Fatal("the ready whose claim write the store refused returned no error")
	}
	if got := rig.held(claim.RoleArchitect); got != supervise.StateReady {
		t.Fatalf("the architect stands %s after it said it was ready, want ready", got)
	}
	if got := rig.stored(claim.RoleArchitect); got != supervise.StateRegistered {
		t.Fatalf("the architect's row reads %s, want the registered row the refused write left", got)
	}
	if rig.applied(readyFact) {
		t.Fatalf("the daemon applied %s while the claim write was owed: it was told a claim fact the store does not hold", readyFact)
	}

	rig.answers()
	if err := rig.handle(claim.RoleArchitect, rig.nudge(claim.RoleArchitect)); err != nil {
		t.Fatalf("the decision after the database answered again = %v, want none", err)
	}
	if got := rig.stored(claim.RoleArchitect); got != supervise.StateReady {
		t.Fatalf("the architect's row reads %s after the repair, want ready", got)
	}
	if !rig.applied(readyFact) {
		t.Fatalf("the daemon never applied %s: the report the owed write skipped never reached claimDurableState", readyFact)
	}
}

func (r *owedWriteRig) applied(eventID string) bool {
	r.t.Helper()
	var applied bool
	if err := r.pool.QueryRow(r.ctx,
		"select exists (select 1 from processed_events where source = $1 and event_id = $2)",
		terminalSource, eventID).Scan(&applied); err != nil {
		r.t.Fatalf("read whether the daemon applied %s: %v", eventID, err)
	}
	return applied
}
