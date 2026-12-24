package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type ownedWaitStore struct {
	*outboxClaimStore
	admitUnanswered atomic.Bool
}

func (s *ownedWaitStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if s.admitUnanswered.Load() {
		return supervise.Claim{}, fmt.Errorf("admit claim %s: %w", c.Token, context.DeadlineExceeded)
	}
	return s.outboxClaimStore.AdmitClaim(ctx, c)
}

func claimCheckRefusal() error {
	return &pgconn.PgError{Code: "23514", Message: `new row for relation "claims" violates check constraint "claims_state_check"`,
		Severity: "ERROR", ConstraintName: "claims_state_check"}
}

type ownedWaitRig struct {
	t          *testing.T
	ctx        context.Context
	pool       *store.Pool
	records    record.Store
	issue      record.Issue
	store      *ownedWaitStore
	clock      *heldClock
	sup        *supervisor
	rt         *fake.Runtime
	runner     *outbox
	token      claim.Token
	machine    *supervise.Machine
	given      int64
	stepUnread atomic.Bool
}

func newOwnedWaitRig(t *testing.T, task string) *ownedWaitRig {
	t.Helper()
	return newOwnedWaitRigOn(t, task, nil)
}

func newOwnedWaitRigOn(t *testing.T, task string, wrap func(*fake.Runtime) runtime.Runtime) *ownedWaitRig {
	t.Helper()
	r := &ownedWaitRig{t: t, ctx: context.Background(), pool: isolatedOutboxPool(t), records: record.NewStore(),
		store: &ownedWaitStore{outboxClaimStore: &outboxClaimStore{}}, clock: &heldClock{at: time.Now().UTC().Truncate(time.Microsecond)}}
	r.issue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, r.pool, r.records, r.issue)
	openTree(t, r.pool, "LEGION", r.issue.Tree)
	holdSlot(t, r.pool, r.issue.Key)
	r.token = mustClaimToken(t, r.issue.Key, claim.RoleImplementer)
	r.sup, r.rt = r.boot()
	if wrap != nil {
		r.sup.deps.Runtime = wrap(r.rt)
	}
	m, _, err := createPinnedForTest(t, r.sup, r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: r.issue.Tree, Issue: r.issue.Key,
		Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create the implementer claim: %v", err)
	}
	r.machine = m
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, r.issue.Key, record.SuperviseRequest{Op: "start", Tree: r.issue.Tree,
		Role: claim.RoleImplementer, Generation: r.issue.Generation, Phase: r.issue.Phase, Task: task}, r.clock.Now()))
	return r
}

func (r *ownedWaitRig) boot() (*supervisor, *fake.Runtime) {
	sup, rt := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	sup.deps.Store, sup.deps.Clock = r.store, r.clock
	stands := (&workflowRuntime{pool: r.pool, records: r.records}).stepStands
	sup.deps.StepStands = func(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
		if r.stepUnread.Load() {
			return false, errors.New("read the step of LEGION-208: connection refused")
		}
		return stands(ctx, c, d)
	}
	r.runner = &outbox{log: quietLogger(), pool: r.pool, dispatchProject: "LEGION", records: r.records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: r.t.TempDir(), now: r.clock.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: r.t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
	}
	return sup, rt
}

func (r *ownedWaitRig) refuseAnotherWrite() {
	r.t.Helper()
	r.given++
	refusal := claimCheckRefusal()
	r.store.refuse(refusal)
	err := r.machine.EntryGiven(r.ctx, claim.RoleImplementer, r.given)
	r.store.refuse(nil)
	if !errors.Is(err, refusal) {
		r.t.Fatalf("the entry's record whose write the store refused answered %v, want the store's refusal", err)
	}
}

func (r *ownedWaitRig) runOutbox() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
	r.machine.Wait()
}

func (r *ownedWaitRig) startRow() (attempts int, due time.Time, held bool) {
	r.t.Helper()
	err := r.pool.QueryRow(r.ctx, `select attempts, next_at from outbox where issue = $1 and kind = $2
		and payload->>'op' = 'start'`, r.issue.Key, string(record.OutboxKindSupervise)).Scan(&attempts, &due)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, false
	}
	if err != nil {
		r.t.Fatalf("read the start row: %v", err)
	}
	return attempts, due, true
}

func (r *ownedWaitRig) startRetriedInTheWindow() {
	r.t.Helper()
	r.stepUnread.Store(true)
	r.runOutbox()
	r.stepUnread.Store(false)
	attempts, due, held := r.startRow()
	if !held || attempts != 1 {
		r.t.Fatalf("after its failed step read the start row is held %t with %d attempts, want it kept for its retry", held, attempts)
	}
	if wait := due.Sub(r.clock.Now()); wait > 0 {
		r.clock.advance(wait)
	}
	r.refuseAnotherWrite()
	r.runOutbox()
	if attempts, _, held := r.startRow(); held && attempts < 2 {
		r.t.Fatalf("the start row holds %d attempts after its retry fell due inside the window, want the retry run", attempts)
	}
	if n, calls := r.launches(r.rt); n != 0 {
		r.t.Fatalf("inside the window the claim started %d processes (%v), want none", n, calls)
	}
}

func (r *ownedWaitRig) pass(d time.Duration) {
	r.t.Helper()
	r.clock.advance(d)
	r.clock.run(func(timer *heldTimer) bool {
		switch timer.kind {
		case supervise.TimerRelaunch, supervise.TimerReread, supervise.TimerWindowEnd, supervise.TimerWake:
			return true
		}
		return false
	})
	r.machine.Wait()
}

func (r *ownedWaitRig) recover() {
	r.t.Helper()
	for range 3 {
		r.pass(time.Hour)
		r.runOutbox()
	}
}

func (r *ownedWaitRig) launches(rt *fake.Runtime) (int, []string) {
	calls := launchesOf(rt, r.token)
	methods := make([]string, 0, len(calls))
	for _, call := range calls {
		methods = append(methods, call.Method)
	}
	return len(calls), methods
}

// A workflow start that the outbox runs again inside the window after a refused claim write waits
// for the window's end, and the start row the outbox holds is what makes it again: here the
// admission made at the window's end gets no answer, and a claim write of another decision the
// store refuses while the start waits builds the machine again over its row, which is queued. The
// claim is launched once, once the store answers.
func TestAStartInTheWindowWhoseAdmissionTheStoreDidNotAnswerLaunchesOnce(t *testing.T) {
	t.Parallel()
	r := newOwnedWaitRig(t, implementTask)
	r.startRetriedInTheWindow()

	r.store.admitUnanswered.Store(true)
	r.pass(2 * time.Second)
	r.runOutbox()
	r.store.admitUnanswered.Store(false)
	r.refuseAnotherWrite()
	r.recover()
	if n, calls := r.launches(r.rt); n != 1 {
		t.Fatalf("after the store answered, the claim whose start met the window started %d processes (%v), want one", n, calls)
	}
}

const implementTask = "Implement LEGION-208."

// A workflow start that the outbox runs again inside the window after a refused claim write waits
// for the window's end, and the daemon restarts while it waits. The start carries no task of its
// own, so no delivery of the row's follows its spawn to keep the row in the outbox: the start row
// the outbox holds is what makes the launch after the restart, and the claim is launched once.
func TestAStartInTheWindowLaunchesOnceAfterARestart(t *testing.T) {
	t.Parallel()
	r := newOwnedWaitRig(t, "")
	r.startRetriedInTheWindow()

	r.sup.stop()
	row, held, err := r.store.ReadClaim(r.ctx, r.token)
	if err != nil || !held {
		t.Fatalf("read the claim back for the restart: held %t, %v", held, err)
	}
	r.clock = &heldClock{at: r.clock.Now()}
	sup, rt := r.boot()
	if _, err := sup.restore(r.ctx, []supervise.Claim{row}); err != nil {
		t.Fatalf("restore: %v", err)
	}
	m, _ := sup.Machine(r.token)
	r.sup, r.machine = sup, m
	r.recover()
	if n, calls := r.launches(rt); n != 1 {
		t.Fatalf("after the restart, the claim whose start met the window started %d processes (%v), want one", n, calls)
	}
}

// The boot releases a claim's unfinished launch, and its relaunch meets a store that does not
// answer its admission, so the boot's relaunch waits. The daemon restarts while it waits. No step
// of the workflow would start the claim: this boot has no workflow, as a claim that is not the
// eligible owner of an open step has none to start it. The restarted daemon's boot relaunches the
// claim, once.
func TestABootRelaunchWaitingAtARestartLaunchesOnce(t *testing.T) {
	t.Parallel()
	st := &ownedWaitStore{outboxClaimStore: &outboxClaimStore{}}
	r := newBootRig(t, 1, st)
	st.admitUnanswered.Store(true)
	if refused := r.s.launchUnfinished(context.Background(), unfinishedOf(r.claims)); len(refused) != 0 {
		t.Fatalf("the relaunch refused %v", refused)
	}
	st.admitUnanswered.Store(false)
	r.wantSpawned()
	r.sup.stop()

	row, held, err := st.ReadClaim(context.Background(), r.claims[0].Token)
	if err != nil || !held {
		t.Fatalf("read the claim back for the restart: held %t, %v", held, err)
	}
	clock := newWaveClock()
	rt := fake.NewRuntime()
	sup := newSupervisor(context.Background(), nil, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: clock, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Hour, RegistrationIntervals: 2, RPC: time.Second, Probe: bootRigProbe, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		WakePace:       wakePaceOf(wakepace.New(testWakeRate, testWakeBurst, nil), clock),
	}
	t.Cleanup(sup.stop)
	unfinished, err := sup.restore(context.Background(), []supervise.Claim{row})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	s := &supervision{log: quietLogger(), supervisor: sup, refreshGate: supervise.NewRefreshGate(0)}
	if refused := s.launchUnfinished(context.Background(), unfinished); len(refused) != 0 {
		t.Fatalf("the restarted boot's relaunch refused %v", refused)
	}
	if n := len(launchesOf(rt, r.claims[0].Token)); n != 1 {
		t.Fatalf("the restarted boot launched the claim whose boot relaunch waited %d times (it held %v to relaunch), want once", n, unfinished)
	}
}
