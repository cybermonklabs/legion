package daemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const stoppedIssue = "LEGION-208"

var stoppedRoles = []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester}

type stoppingRuntime struct {
	*fake.Runtime
	mu      sync.Mutex
	asked   []claim.Token
	held    map[claim.Token]chan struct{}
	refusal map[claim.Token]error
}

func (r *stoppingRuntime) end(token claim.Token) error {
	r.mu.Lock()
	r.asked = append(r.asked, token)
	held, refusal := r.held[token], r.refusal[token]
	delete(r.refusal, token)
	r.mu.Unlock()
	if held != nil {
		<-held
	}
	return refusal
}

func (r *stoppingRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	if err := r.end(loc.Claim); err != nil {
		return err
	}
	return r.Runtime.Stop(ctx, loc)
}

func (r *stoppingRuntime) Release(ctx context.Context, k runtime.Known) error {
	if err := r.end(k.Claim); err != nil {
		return err
	}
	return r.Runtime.Release(ctx, k)
}

func (r *stoppingRuntime) askedOf(token claim.Token) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, asked := range r.asked {
		if asked == token {
			n++
		}
	}
	return n
}

func (r *stoppingRuntime) hold(token claim.Token) (release func()) {
	held := make(chan struct{})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.held[token] = held
	return sync.OnceFunc(func() { close(held) })
}

type stopRig struct {
	t       *testing.T
	pool    *store.Pool
	runtime *stoppingRuntime
	runner  *outbox
	clock   *heldClock
	mu      sync.Mutex
	begun   []int64
}

func newStopRig(t *testing.T, pool *store.Pool, clock *heldClock) *stopRig {
	t.Helper()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	rig := &stopRig{t: t, pool: pool, clock: clock,
		runtime: &stoppingRuntime{Runtime: rt, held: map[claim.Token]chan struct{}{}, refusal: map[claim.Token]error{}}}
	sup.deps.Runtime = rig.runtime
	rig.runner = &outbox{pool: pool, records: record.NewStore(), supervisor: sup, trees: outboxTreeStore(t, pool), permits: newLanePermits(4),
		project: "legion", dispatchProject: "LEGION", log: quietLogger(), now: clock.Now, hold: rig.note,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: clock.Now}
	for _, role := range append(slices.Clone(stoppedRoles), claim.RoleReviewer) {
		token := launchedClaim(t, sup, stoppedIssue, stoppedIssue, role)
		machine, _ := sup.Machine(token)
		if err := machine.Handle(t.Context(), supervise.StreamTurnStart{Claim: token}); err != nil {
			t.Fatalf("start the turn of the %s: %v", role, err)
		}
	}
	return rig
}

func stoppedIssuePool(t *testing.T) *store.Pool {
	t.Helper()
	pool := isolatedOutboxPool(t)
	putOutboxIssue(t, pool, record.NewStore(), record.Issue{Key: stoppedIssue, Tree: stoppedIssue, Project: "LEGION", Title: "Stopped",
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing, Generation: 1, Status: "backlog", Rank: "V"})
	return pool
}

func (r *stopRig) note(row record.OutboxRow) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.begun = append(r.begun, row.ID)
	return false
}

func (r *stopRig) rowsBegun() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.begun)
}

func (r *stopRig) end(role claim.Role, cutsTurn bool) record.OutboxRow {
	r.t.Helper()
	return mustOutboxRow(r.t, stoppedIssue, record.SuperviseRequest{Op: "end_session", Tree: stoppedIssue, Role: role, Claim: mustClaimToken(r.t, stoppedIssue, role),
		Generation: 1, Reason: stoppedIssue + " moved to Backlog", CutsTurn: cutsTurn}, r.clock.Now())
}

func (r *stopRig) stop(roles ...claim.Role) []record.OutboxRow {
	r.t.Helper()
	var rows []record.OutboxRow
	for _, role := range roles {
		rows = append(rows, r.end(role, true))
	}
	return rows
}

func (r *stopRig) left(n int) {
	r.t.Helper()
	testwait.Eventually(r.t, "the rows that are delivered have left the outbox", func() bool { return outboxRows(r.t, r.pool) == n })
}

func (r *stopRig) wantEnds(want int, roles ...claim.Role) {
	r.t.Helper()
	for _, role := range roles {
		if got := r.runtime.askedOf(mustClaimToken(r.t, stoppedIssue, role)); got != want {
			r.t.Errorf("the process of the %s was ended %d times, want %d", role, got, want)
		}
	}
}

func TestAStopReachesEachAgentOfItsIssueBeforeOneHasEnded(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, stoppedIssuePool(t), microClock())
	var releases []func()
	for _, role := range stoppedRoles {
		releases = append(releases, rig.runtime.hold(mustClaimToken(t, stoppedIssue, role)))
	}
	runLanes(t, rig.runner, rig.clock, releases...)
	commitRows(t, rig.pool, wakingRecords(rig.runner), "stop", rig.stop(stoppedRoles...)...)
	testwait.Eventually(t, "each agent is being ended while none has ended", func() bool {
		return !slices.ContainsFunc(stoppedRoles, func(role claim.Role) bool { return rig.runtime.askedOf(mustClaimToken(t, stoppedIssue, role)) != 1 })
	})
	if ended := len(rig.runtime.CallsOf("Stop")); ended != 0 || outboxRows(t, rig.pool) != len(stoppedRoles) {
		t.Fatalf("%d processes ended and %d rows are left, want none ended and a row of each", ended, outboxRows(t, rig.pool))
	}
	for i, release := range releases {
		release()
		rig.left(len(stoppedRoles) - i - 1)
	}
	rig.wantEnds(1, stoppedRoles...)
}

func TestTheEndsOfAStopWaitForTheirLeasesAtTheSameTime(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, stoppedIssuePool(t), microClock())
	stopped := stoppedRoles[:2]
	commitRows(t, rig.pool, wakingRecords(rig.runner), "stop", rig.stop(stopped...)...)
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "lock table outbox in share mode"); err != nil {
			return err
		}
		runLanes(t, rig.runner, rig.clock)
		testwait.Eventually(t, "the end of each agent waits for its row's lease", func() bool {
			var waiting int
			err := rig.pool.QueryRow(t.Context(), lockwaittest.CountWaiting).Scan(&waiting)
			return err == nil && waiting == len(stopped)
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rig.left(0)
	rig.wantEnds(1, stopped...)
}

func TestAPersonsBacklogReachesEachAgentOfTheIssueBeforeOneHasEnded(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	holding := &stoppingRuntime{Runtime: rig.rt, held: map[claim.Token]chan struct{}{}, refusal: map[claim.Token]error{}}
	rig.sup.deps.Runtime = holding
	rig.runner.permits = newLanePermits(4)
	roles := []claim.Role{claim.RolePlanner, claim.RoleTester, claim.RoleReviewer}
	var releases []func()
	var tokens []claim.Token
	for _, role := range roles {
		token := launchedClaim(t, rig.sup, doorRoot, doorRoot, role)
		tokens, releases = append(tokens, token), append(releases, holding.hold(token))
	}
	rig.apply("root-backlog", rootMoved(rig, doorRoot, "root", "U", "backlog"))
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		rig.runner.drain(pg.Worker(rig.ctx, pg.ClassOutbox), doorRoot, record.LaneKinds(record.LaneLifecycle))
	}()
	t.Cleanup(func() {
		for _, release := range releases {
			release()
		}
		<-drained
	})
	testwait.Eventually(t, "each agent is being ended while none has ended", func() bool {
		return !slices.ContainsFunc(tokens, func(token claim.Token) bool { return holding.askedOf(token) != 1 })
	})
	for _, release := range releases {
		release()
	}
	testwait.Receive(t, "the lane to end", drained)
	released := map[claim.Token]int{}
	for _, call := range rig.rt.CallsOf("Release") {
		released[call.Released.Claim]++
	}
	for _, token := range tokens {
		if released[token] != 1 {
			t.Errorf("the process of %s was released %d times, want once", token, released[token])
		}
	}
}

func TestAStopTakesNoMorePermitsThanTheLanesHaveAndGivesThemAllBack(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, stoppedIssuePool(t), microClock())
	rig.runner.permits = newLanePermits(2)
	var releases []func()
	for _, role := range stoppedRoles {
		releases = append(releases, rig.runtime.hold(mustClaimToken(t, stoppedIssue, role)))
	}
	runLanes(t, rig.runner, rig.clock, releases...)
	commitRows(t, rig.pool, wakingRecords(rig.runner), "stop", rig.stop(stoppedRoles...)...)
	testwait.Eventually(t, "two ends run and the third waits for a permit", func() bool {
		asked := 0
		for _, role := range stoppedRoles {
			asked += rig.runtime.askedOf(mustClaimToken(t, stoppedIssue, role))
		}
		rig.runner.permits.mu.Lock()
		defer rig.runner.permits.mu.Unlock()
		return asked == 2 && len(rig.runner.permits.queue) == 1
	})
	for _, release := range releases {
		release()
	}
	rig.left(0)
	testwait.Eventually(t, "each permit is back", func() bool { return rig.runner.permits.running() == 0 })
	rig.wantEnds(1, stoppedRoles...)
}

func TestAStopEndsAnotherTimeOnlyTheAgentWhoseEndFailed(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, stoppedIssuePool(t), microClock())
	failing := mustClaimToken(t, stoppedIssue, claim.RoleImplementer)
	rig.runtime.refusal[failing] = errors.New("the pod does not answer")
	runLanes(t, rig.runner, rig.clock)
	commitRows(t, rig.pool, wakingRecords(rig.runner), "stop", rig.stop(stoppedRoles...)...)
	rig.left(1)
	var left, attempts string
	testwait.Eventually(t, "the failed end waits for its retry", func() bool {
		err := rig.pool.QueryRow(t.Context(), "select payload->>'claim', attempts::text from outbox where issue = $1 and lease_until is null", stoppedIssue).Scan(&left, &attempts)
		return err == nil
	})
	if left != string(failing) || attempts != "1" {
		t.Fatalf("the row left is of %s after %s attempts, want that of %s after 1", left, attempts, failing)
	}
	rig.wantEnds(1, stoppedRoles...)
	rig.clock.advance(time.Minute)
	fireSweep(t, rig.clock)
	rig.left(0)
	rig.wantEnds(2, claim.RoleImplementer)
	rig.wantEnds(1, claim.RolePlanner, claim.RoleTester)
}

func TestNoRowBehindAStopBeginsBeforeTheLastAgentHasEnded(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, stoppedIssuePool(t), microClock())
	slow := rig.runtime.hold(mustClaimToken(t, stoppedIssue, claim.RoleImplementer))
	commitRows(t, rig.pool, wakingRecords(rig.runner), "stop", rig.stop(stoppedRoles...)...)
	commitRows(t, rig.pool, wakingRecords(rig.runner), "start", mustOutboxRow(t, stoppedIssue,
		record.SuperviseRequest{Op: "start", Tree: stoppedIssue, Role: claim.RolePlanner, Generation: 1}, rig.clock.Now()))
	ids := outboxIDs(t, rig.pool)
	start := ids[len(ids)-1]
	began := make(chan int, 1)
	rig.runner.hold = func(row record.OutboxRow) bool {
		if row.ID != start {
			return false
		}
		select {
		case began <- len(rig.runtime.CallsOf("Stop")):
		default:
		}
		return true
	}
	runLanes(t, rig.runner, rig.clock, slow)
	rig.left(2)
	if due := rig.dueRows(); len(due) != 0 {
		t.Fatalf("rows %v are due while an agent of the stop has not ended, want none", due)
	}
	select {
	case ended := <-began:
		t.Fatalf("the start began after %d of %d ends", ended, len(stoppedRoles))
	default:
	}
	slow()
	if ended := testwait.Receive(t, "the start to begin", began); ended != len(stoppedRoles) {
		t.Fatalf("the start began after %d of %d ends", ended, len(stoppedRoles))
	}
}

func (r *stopRig) dueRows() []int64 {
	r.t.Helper()
	ids, err := store.ReadOnly(r.t.Context(), r.pool, "list the due rows", func(ctx context.Context, tx pgx.Tx) ([]int64, error) {
		rows, err := record.NewStore().DueRows(ctx, tx, "LEGION", stoppedIssue, record.LaneKinds(record.LaneLifecycle), r.clock.Now())
		var ids []int64
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		return ids, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return ids
}

func TestNoAgentOfAStopIsCutBeforeTheRowsAheadOfIt(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, stoppedIssuePool(t), microClock())
	reviewer := mustClaimToken(t, stoppedIssue, claim.RoleReviewer)
	ahead := rig.runtime.hold(reviewer)
	commitRows(t, rig.pool, wakingRecords(rig.runner), "earlier", rig.end(claim.RoleReviewer, true))
	commitRows(t, rig.pool, wakingRecords(rig.runner), "stop", rig.stop(stoppedRoles...)...)
	ids := outboxIDs(t, rig.pool)
	runLanes(t, rig.runner, rig.clock, ahead)
	testwait.Eventually(t, "the row ahead of the stop runs", func() bool { return rig.runtime.askedOf(reviewer) == 1 })
	if begun, due := rig.rowsBegun(), rig.dueRows(); !slices.Equal(begun, ids[:1]) || len(due) != 0 {
		t.Fatalf("rows %v have begun and %v are due while the row ahead of the stop runs, want only %v begun", begun, due, ids[:1])
	}
	rig.wantEnds(0, stoppedRoles...)
	ahead()
	rig.left(0)
	rig.wantEnds(1, append(slices.Clone(stoppedRoles), claim.RoleReviewer)...)
}

func TestARestartEndsOnlyTheAgentsWhoseEndsTheDaemonBeforeDidNotFinish(t *testing.T) {
	t.Parallel()
	pool := stoppedIssuePool(t)
	before := newStopRig(t, pool, microClock())
	dies := before.runtime.hold(mustClaimToken(t, stoppedIssue, claim.RoleImplementer))
	runLanes(t, before.runner, before.clock, dies)
	commitRows(t, pool, wakingRecords(before.runner), "stop", before.stop(claim.RolePlanner, claim.RoleImplementer)...)
	before.left(1)
	before.wantEnds(1, claim.RolePlanner)

	later := microClock()
	later.advance(time.Hour)
	after := newStopRig(t, pool, later)
	runLanes(t, after.runner, after.clock)
	fireSweep(t, after.clock)
	after.left(0)
	after.wantEnds(1, claim.RoleImplementer)
	after.wantEnds(0, claim.RolePlanner)
}

func TestAnEndThatOutlivesItsLeaseIsNotASecondEnd(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, stoppedIssuePool(t), microClock())
	tester := mustClaimToken(t, stoppedIssue, claim.RoleTester)
	slow := rig.runtime.hold(tester)
	runLanes(t, rig.runner, rig.clock, slow)
	commitRows(t, rig.pool, wakingRecords(rig.runner), "stop", rig.stop(stoppedRoles...)...)
	rig.left(1)
	lease := func() (token string) {
		if err := rig.pool.QueryRow(t.Context(), "select lease_token from outbox where issue = $1", stoppedIssue).Scan(&token); err != nil {
			t.Fatal(err)
		}
		return token
	}
	first := lease()
	rig.clock.advance(outboxLease + time.Second)
	again := make(chan error, 1)
	due := rig.dueRows()
	if len(due) != 1 {
		t.Fatalf("rows %v are due once the lease has run out, want the tester's", due)
	}
	go func() {
		again <- rig.runner.runRow(context.WithoutCancel(t.Context()), record.OutboxRow{ID: due[0], Kind: record.OutboxKindSupervise, Issue: stoppedIssue})
	}()
	testwait.Eventually(t, "the second delivery holds the row", func() bool { return lease() != first })
	slow()
	if err := testwait.Receive(t, "the second delivery to return", again); err != nil {
		t.Fatal(err)
	}
	rig.left(0)
	rig.wantEnds(1, stoppedRoles...)
}
