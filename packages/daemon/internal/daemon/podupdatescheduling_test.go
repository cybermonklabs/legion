package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestPodUpdateActiveReplacementKeepsItsRecordAndAsksLateClaim(t *testing.T) {
	t.Parallel()
	var opens atomic.Int32
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{beforeDecision: func(_ claim.Token, event supervise.Event) {
		if _, opening := event.(supervise.PodUpdateOpen); opening {
			opens.Add(1)
		}
	}}, readyWorker(claim.RoleImplementer), suspendedRole(claim.RoleTester, supervise.SuspendedByReleased))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.settleAll()
	before := opens.Load()

	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	rig.rt.HoldReplacePod(func() { close(entered); <-release })
	claims := rig.snapshot()
	go func() {
		defer close(finished)
		rig.s.walkNow(rig.worker(), claims)
	}()
	t.Cleanup(func() { letGo(); <-finished })
	testwait.Receive(t, "the replacement call before its runtime turn", entered)
	standing, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(standing) != 1 {
		t.Fatalf("active records = %+v, error %v, want one before the runtime turn", standing, err)
	}

	rig.wakesInto(claim.RoleTester, podUpdatePod)
	for range 2 {
		if operations := rig.s.walkPodUpdates(rig.ctx, rig.snapshot(), true); len(operations) != 0 {
			t.Fatalf("an active issue was redecided: %+v", operations)
		}
	}
	rig.settleAll()
	if got := opens.Load(); got != before {
		t.Fatalf("active issue received %d more PodUpdateOpen posts, want none", got-before)
	}
	after, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(after) != 1 || after[0].Operation != standing[0].Operation {
		t.Fatalf("recovery changed active record: before %+v, after %+v, error %v", standing, after, err)
	}
	rig.runLane()
	if c := rig.claimOf(claim.RoleTester); c.UpdateTaskedAt == nil || c.UpdateRound != podUpdateRound {
		t.Fatalf("late ready claim was not asked during active replacement: %+v", c)
	}
	if n := rig.askedOf(claim.RoleTester); n != 1 {
		t.Fatalf("late claim asks = %d, want exactly one", n)
	}
	letGo()
	<-finished
	if len(rig.notDue()) != 1 || len(rig.replacements()) != 0 {
		t.Fatal("the runtime's fresh last word must refuse the early replacement for the late unanswered claim")
	}
	if n := rig.s.podOperationCount(); n != 0 {
		t.Fatalf("completed call kept active registration: %d operations", n)
	}
}

func TestPodUpdateAskSettleDoesNotOpenOrReopenRounds(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("ask-only pass opened a round: %+v", c)
	}
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	claims := rig.snapshot()
	for range 2 {
		rig.s.settlePodUpdateAsks(rig.ctx, claims)
	}
	if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 1 {
		t.Fatalf("settle asks = %d, want exactly one committed row", len(rows))
	}
	release := rig.holdInDecision(claim.RoleImplementer)
	rig.s.endPodUpdates(podUpdateIssue, claims, podUpdateRound)
	rig.s.settlePodUpdateAsks(rig.ctx, claims)
	if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 1 {
		t.Fatalf("pending end was asked again: %d rows", len(rows))
	}
	release()
	rig.awaitClaim(claim.RoleImplementer, "the pending end to land", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.s.settlePodUpdateAsks(rig.ctx, claims)
	rig.settleAll()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("ask-only pass reopened an ended round: %+v", c)
	}
}

func TestPodUpdateDecisionLogFollowsFreshHoldsAndPrecedesWorkspaceRead(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), suspendedRole(claim.RoleTester, supervise.SuspendedByOperator))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.clock.advance(podUpdateGrace + time.Minute)
	replace := podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: recordedReasons(podUpdateDrift)}
	rig.s.replacePodForRound(rig.ctx, replace)
	const decided = "supervise: pod update replacement decided"
	if lines := loggedLines(t, rig.logs.String(), decided); len(lines) != 0 || rig.workspaceReads() != 0 {
		t.Fatalf("a fresh holding suspension produced a decision or workspace read: %v", lines)
	}
	rig.intoPod(claim.RoleTester, podUpdatePod)
	rig.handle(claim.RoleTester, supervise.RequestResume{Claim: rig.tokens[claim.RoleTester], By: supervise.SuspendedByOperator})
	rig.registerInto(claim.RoleTester, podUpdatePod)
	rig.settleAll()
	rig.rt.OnWorkspaceWork(func() {
		lines := loggedLines(t, rig.logs.String(), decided)
		if len(lines) != 1 || lines[0]["atTheBound"] != true || len(rig.replacements()) != 0 {
			t.Errorf("workspace read saw decisions %+v, want one bound decision before any runtime replacement", lines)
		}
	})
	rig.s.replacePodForRound(rig.ctx, replace)
	lines := loggedLines(t, rig.logs.String(), decided)
	if len(lines) != 1 || lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) {
		t.Fatalf("decision must identify the existing bound: %+v", lines)
	}
	rows, ok := lines[0]["unanswered"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("decision unanswered identities = %+v, want both fresh unanswered claims", lines[0]["unanswered"])
	}
	states := map[string]string{}
	for _, row := range rows {
		c := row.(map[string]any)
		states[c["claim"].(string)] = c["deliveryState"].(string)
		if c["session"] == "" || c["lastReady"] == nil {
			t.Fatalf("decision lacks fresh identity/readiness: %+v", c)
		}
	}
	if states[string(rig.tokens[claim.RoleImplementer])] != "delivered" || states[string(rig.tokens[claim.RoleTester])] != "unasked" {
		t.Fatalf("fresh delivery states = %v, want delivered implementer and unasked tester", states)
	}
}

func TestPodUpdateAskDeliveryReadFailureDoesNotHoldReplacement(t *testing.T) {
	t.Parallel()
	delivered := onRecord(readyWorker(claim.RoleImplementer))
	unmarked := onRecord(readyWorker(claim.RoleTester))
	unmarked.unasked = true
	rig := newPodUpdateRig(t, delivered, unmarked)
	rig.settleAll()
	rig.clockAt(podUpdateBound)
	enqueueOutbox(t, rig.pool, rig.records, record.OutboxRow{
		Kind: record.OutboxKindUpdateAsk, Issue: podUpdateIssue, NextAt: rig.clock.Now(),
		Payload: []byte(`{"round":"` + podUpdateRound + `"}`),
	})
	_, readErr := rig.st.QueuedUpdateAsks(rig.ctx, podUpdateIssue, podUpdateRound)
	if readErr == nil {
		t.Fatal("the malformed queued ask must fail the delivery-state read")
	}
	const decided = "supervise: pod update replacement decided"
	rig.rt.OnWorkspaceWork(func() {
		if lines := loggedLines(t, rig.logs.String(), decided); len(lines) != 1 || len(rig.replacements()) != 0 {
			t.Errorf("workspace read saw decisions %+v, want one decision before any runtime replacement", lines)
		}
	})

	rig.s.replacePodForRound(rig.ctx, podReplacement{
		issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: recordedReasons(podUpdateDrift),
	})

	if reads, calls := rig.workspaceReads(), rig.replacements(); reads != 1 || len(calls) != 1 || len(rig.notDue()) != 0 {
		t.Fatalf("delivery-state read failure held an authorized replacement: workspace reads %d, replacements %+v, logs:\n%s",
			reads, calls, rig.logs.String())
	}
	lines := loggedLines(t, rig.logs.String(), decided)
	if len(lines) != 1 || lines[0]["deliveryStateError"] != readErr.Error() ||
		lines[0]["issue"] != podUpdateIssue || lines[0]["round"] != podUpdateRound || lines[0]["pod"] != podUpdatePod ||
		lines[0]["decidedAt"] != podUpdateBound.Format(time.RFC3339Nano) ||
		lines[0]["roundOpenedAt"] != podUpdateStart.Format(time.RFC3339Nano) ||
		lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) || lines[0]["atTheBound"] != true {
		t.Fatalf("decision must retain identity, timing and the delivery-state error: %+v", lines)
	}
	rows, ok := lines[0]["unanswered"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("decision unanswered identities = %+v, want both unanswered claims", lines[0]["unanswered"])
	}
	states := map[string]string{}
	for _, row := range rows {
		c := row.(map[string]any)
		states[c["claim"].(string)] = c["deliveryState"].(string)
	}
	if states[string(rig.tokens[claim.RoleImplementer])] != "delivered" || states[string(rig.tokens[claim.RoleTester])] != "unknown" {
		t.Fatalf("delivery states = %v, want known delivered implementer and unknown tester", states)
	}
	failed := loggedLines(t, rig.logs.String(), "supervise: read ask delivery state before the update round's replacement decision")
	if len(failed) != 1 || failed[0]["level"] != "ERROR" || failed[0]["error"] != readErr.Error() {
		t.Fatalf("the delivery-state read error must remain visible: %+v", failed)
	}
	rig.awaitClaim(claim.RoleTester, "the authorized replacement to end its round", func(c supervise.Claim) bool {
		return c.UpdateRound == ""
	})
}

type staleDriftRuntime struct {
	*fake.Runtime
	mu    sync.Mutex
	stale map[claim.Token]error
}

func (r *staleDriftRuntime) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	if _, stored := runtime.StoredReads(ctx); stored {
		r.mu.Lock()
		err := r.stale[k.Claim]
		delete(r.stale, k.Claim)
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	return r.Runtime.PodDrift(ctx, k)
}

// Once the API server answers again, the walk that meets each claim's cached failed read refreshes
// every one of them, so the next walk decides the round already past its bound. The walk that
// meets the cached failures reads the pod as unread: it decides nothing and tells the controller
// of the round. The negative control is groupDrift returning at the first claim's failed read,
// which refreshes one claim a walk: the second walk then meets the next claim's cached failure and
// replaces nothing.
func TestPodUpdateCachedClaimFailuresRecoverForTheNextWalk(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(roles[0]), readyWorker(roles[1]), readyWorker(roles[2]))
	rig.drifts(podUpdateDrift)
	rig.tick()
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
	}
	rig.settleAll()
	rig.clockAt(podUpdateBound.Add(time.Minute))
	stale := &staleDriftRuntime{Runtime: rig.rt, stale: map[claim.Token]error{}}
	for _, role := range roles {
		stale.stale[rig.tokens[role]] = fmt.Errorf("the API server did not answer the read of the %s's Secrets", role)
	}
	rig.s.runtime = stale
	walk := func() {
		rig.s.walkAndStart(rig.ctx, rig.snapshot(), make(chan struct{}, 1), func(op func()) { op() }, true)
	}
	const decided = "supervise: pod update replacement decided"

	walk()
	if calls, lines := rig.replacements(), loggedLines(t, rig.logs.String(), decided); len(calls) != 0 || len(lines) != 0 {
		t.Fatalf("the walk that met the cached failed reads replaced the pod %d times and decided %+v, want nothing decided", len(calls), lines)
	}
	if notices := rig.notices(); len(notices) != 1 || notices[0].Update == nil || notices[0].Update.Round != podUpdateRound {
		t.Fatalf("the walk that met the cached failed reads told the controller %+v, want the unread round %s once", notices, podUpdateRound)
	}
	rig.settleAll()

	walk()
	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("the walk after the cached failed reads replaced the pod %d times, want once: the walk before it refreshes every claim's read", len(calls))
	}
	lines := loggedLines(t, rig.logs.String(), decided)
	if len(lines) != 1 || lines[0]["atTheBound"] != true || lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) {
		t.Fatalf("the walk after the cached failed reads decided %+v, want one replacement at the round's bound %s", lines, podUpdateBound)
	}
}

type blockedSchedulingRuntime struct {
	*fake.Runtime
	held          claim.Token
	orphanEntered chan struct{}
	callEntered   chan struct{}
	release       chan struct{}
	orphanOnce    sync.Once
	callOnce      sync.Once
}

func (r *blockedSchedulingRuntime) ReconcileOrphans(ctx context.Context, _ []runtime.Known, _ time.Duration) error {
	r.orphanOnce.Do(func() { close(r.orphanEntered) })
	<-ctx.Done()
	return ctx.Err()
}

func (r *blockedSchedulingRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if k.Claim == r.held {
		r.callOnce.Do(func() { close(r.callEntered) })
		<-r.release
	}
	return r.Runtime.ReplacePod(ctx, k, due)
}

func TestPodUpdateSchedulerDoesNotWaitForOrphansOrAnotherReplacement(t *testing.T) {
	t.Parallel()
	rig := newLimitRig(t, fleetIssueA, fleetIssueB)
	rig.tick()
	rig.awaitRounds("the initial walk", fleetIssueA, fleetIssueB)
	rig.answer(fleetIssueA)
	blocked := &blockedSchedulingRuntime{Runtime: rig.rt, held: rig.tokens[fleetClaim{fleetIssueA, claim.RoleArchitect}],
		orphanEntered: make(chan struct{}), callEntered: make(chan struct{}), release: make(chan struct{})}
	rig.s.runtime = blocked
	rig.s.plan.orphanSweep = time.Second
	rig.s.refreshGate = supervise.NewRefreshGate(0)
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(2)
	go func() { defer rig.s.wg.Done(); rig.s.reconcileOrphans(pg.Worker(ctx, pg.ClassSupervise)) }()
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); close(blocked.release); rig.s.wg.Wait() })
	testwait.Receive(t, "orphan work to block", blocked.orphanEntered)
	testwait.Receive(t, "the first replacement to block independently of orphan work", blocked.callEntered)
	rig.clock.advance(podUpdateGrace + time.Minute)
	testwait.Eventually(t, "the other issue to replace while both calls stay blocked", func() bool {
		for _, call := range rig.rt.CallsOf("ReplacePod") {
			if call.Pod.Claim == rig.tokens[fleetClaim{fleetIssueB, claim.RoleArchitect}] {
				return true
			}
		}
		return false
	})
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, record := range standing {
		found = found || record.Issue == fleetIssueA
	}
	if _, active := rig.s.podOperationEnd(fleetIssueA); !found || !active {
		t.Fatalf("the blocked operation lost its active record: %+v", standing)
	}
}

type slowActRuntime struct {
	*fake.Runtime
	failed  claim.Token
	issue   string
	slow    atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *slowActRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if k.Claim == r.failed {
		return errors.New("the API server timed out on the replacement")
	}
	return r.Runtime.ReplacePod(ctx, k, due)
}

func (r *slowActRuntime) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if issue == r.issue && r.slow.Load() {
		r.once.Do(func() { close(r.entered) })
		select {
		case <-r.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.Runtime.ReadAct(ctx, issue, act, decide)
}

// A replacement record another round's failed call left standing is finished off the scheduler's
// path: while every read of its act waits on the API server, the next walk still decides the
// other issue's round at its bound, and the issue whose record is being finished stays active,
// its record standing. The negative control is the walk reading each standing record's act
// itself, under its turn, before its issues: the other issue's round is then never decided while
// the read waits.
func TestPodUpdateSchedulerDoesNotWaitForAnotherRoundsStandingRecord(t *testing.T) {
	t.Parallel()
	rig := newLimitRig(t, fleetIssueA, fleetIssueB)
	rig.tick()
	rig.awaitRounds("the initial walk", fleetIssueA, fleetIssueB)
	rig.answer(fleetIssueA)
	slow := &slowActRuntime{Runtime: rig.rt, failed: rig.tokens[fleetClaim{fleetIssueA, claim.RoleArchitect}], issue: fleetIssueA,
		entered: make(chan struct{}), release: make(chan struct{})}
	rig.s.runtime = slow
	rig.tick()
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	if len(standing) != 1 || standing[0].Issue != fleetIssueA {
		t.Fatalf("the failed replacement left %+v standing, want the one record of %s", standing, fleetIssueA)
	}
	slow.slow.Store(true)
	rig.s.plan.orphanSweep = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(1)
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); close(slow.release); rig.s.wg.Wait() })
	testwait.Receive(t, "the read of the standing record's act to wait on the API server", slow.entered)
	rig.clock.advance(podUpdateGrace + time.Minute)
	testwait.Eventually(t, "the other issue's round to be replaced at its bound while the read waits", func() bool {
		for _, call := range rig.rt.CallsOf("ReplacePod") {
			if call.Pod.Claim == rig.tokens[fleetClaim{fleetIssueB, claim.RoleArchitect}] {
				return true
			}
		}
		return false
	})
	standing, err = rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, record := range standing {
		found = found || record.Issue == fleetIssueA
	}
	if _, active := rig.s.podOperationEnd(fleetIssueA); !found || !active {
		t.Fatalf("the issue whose record is being finished is active %t with records %+v, want it active with its record standing",
			active, standing)
	}
}

type seamStore struct {
	supervise.Store
	mu           sync.Mutex
	token        claim.Token
	putErr       error
	putOnce      bool
	otherProcess bool
	reads        int
}

func (s *seamStore) PutClaim(ctx context.Context, c supervise.Claim) error {
	s.mu.Lock()
	var err error
	if c.Token == s.token {
		err = s.putErr
		if s.putOnce {
			s.putErr = nil
		}
	}
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.Store.PutClaim(ctx, c)
}

func (s *seamStore) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	row, found, err := s.Store.ReadClaim(ctx, token)
	s.mu.Lock()
	defer s.mu.Unlock()
	if token != s.token {
		return row, found, err
	}
	s.reads++
	if s.otherProcess && found && row.Locator != nil && row.Locator.Sandbox != nil {
		s.otherProcess = false
		other, sandbox := *row.Locator, *row.Locator.Sandbox
		sandbox.Generation++
		other.Sandbox, other.Incarnation = &sandbox, runtime.SandboxIncarnation(sandbox.PodUID, sandbox.Generation)
		row.Locator = &other
	}
	return row, found, err
}

func (s *seamStore) set(update func(*seamStore)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	update(s)
}

func (s *seamStore) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

type seamRuntime struct {
	*fake.Runtime
	unread, pending, repoHeld claim.Token
	release, entered          chan struct{}
	enter                     sync.Once
	mu                        sync.Mutex
	answered                  bool
	landed                    func()
}

func (r *seamRuntime) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	switch k.Claim {
	case r.unread:
		return nil, errors.New("the API server did not answer the read of the pod")
	case r.pending:
		landed, stored := runtime.StoredReads(ctx)
		if !stored {
			select {
			case <-r.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			break
		}
		r.mu.Lock()
		answered := r.answered
		if !answered && r.landed == nil {
			r.landed = landed
		}
		r.mu.Unlock()
		if !answered {
			return nil, runtime.ErrReadPending
		}
	}
	return r.Runtime.PodDrift(ctx, k)
}

func (r *seamRuntime) PodRepository(ctx context.Context, k runtime.Known) (string, error) {
	if _, stored := runtime.StoredReads(ctx); k.Claim == r.repoHeld && !stored {
		r.enter.Do(func() { close(r.entered) })
		select {
		case <-r.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return r.Runtime.PodRepository(ctx, k)
}

func (r *seamRuntime) answer() {
	r.mu.Lock()
	r.answered = true
	landed := r.landed
	r.mu.Unlock()
	if landed != nil {
		landed()
	}
}

type seamCase struct {
	t       *testing.T
	rig     *fleetRig
	store   *seamStore
	rt      *seamRuntime
	a, c    claim.Token
	rewalk  chan struct{}
	request chan error
	reread  chan struct{}
}

func (sc *seamCase) updateStalledOf() []string {
	sc.t.Helper()
	var issues []string
	for _, row := range sc.rig.rows(record.OutboxKindControllerNotice) {
		var notice record.ControllerNotice
		if err := json.Unmarshal(row.Payload, &notice); err != nil {
			sc.t.Fatalf("decode controller notice %d: %v", row.ID, err)
		}
		if notice.Kind == record.UpdateStalledNotice {
			issues = append(issues, row.Issue)
		}
	}
	return issues
}

func (sc *seamCase) toldMarkLands(what string) {
	sc.t.Helper()
	testwait.Eventually(sc.t, what, func() bool {
		sc.rig.tick()
		return sc.rig.claimOf(fleetIssueA, claim.RoleArchitect).UpdateToldAt != nil
	})
}

// The pod-update scheduler waits on no seam of another component's work or lock. While a row holds
// its seam, issue B's round, a minute past its bound, is decided at the walk (R2), and issue C's
// round, which that walk opens, is asked at the next ask-only pass (R1). The row then releases its
// seam and requires what the seam owes to be made on its owner's path. In the rows lock, owedwrite
// and refusedmark, no read of A's pod is answered, so the walk tells the controller of A's round and
// tries the told mark on A's architect:
//
//   - lock: the architect's machine is held in a decision, and the mark takes its lock without
//     waiting (supervise's Machine.PodUpdateTold). A walk after release writes the mark.
//   - owedwrite: the architect's claim write is owed, and its owed report would wait on the
//     workflow, held here, so the mark settles no owed write. After release, the architect's next
//     decision lands the owed write, and a walk then writes the mark.
//   - refusedmark: the store refuses the mark's write, and the read of the claim's row that the
//     refusal owes answers another process, whose stop the runtime holds: the read and the stop are
//     the machine's own (supervise's deferRefusal), made at its reread timer. A walk after release
//     writes the mark.
//   - pendingsecret: A's drift read waits on a read off the walk (runtime.ErrReadPending), so A's
//     round is decided nothing, told nothing and stays open. Before the bounds, a walk first finds
//     the read pending, and the ask-only pass after it asks A's ready architect once. The read's
//     answer asks for a walk (runtime.WithStoredReads' landed), which replaces A's pod.
//   - request: a controller request for C holds the walk's turn inside its read of C's pod's
//     repository, and gives the turn back at its bound (decideRequestedPodUpdate's waits) with a
//     busy answer and no round opened, so the walk runs.
//
// The negative controls take the bound away, one row each: markRound waiting for the lock (lock),
// markRound without its owed-write check (owedwrite), the refusal settled at the mark's own unlock
// (refusedmark), the walk read without runtime.WithStoredReads (pendingsecret), and the request
// deciding under its own context (request). Each fails its row on B's decision, but pendingsecret's
// fails sooner, on the walk before the bounds, which then waits on A's read. Two more take away
// what a seam owes: deferRefusal arming no reread timer fails refusedmark on A's machine reading its
// claim, and a walk whose landed asks for no walk fails pendingsecret on that walk.
func TestThePodUpdateSchedulerWaitsOnNoSeam(t *testing.T) {
	t.Parallel()
	const fleetIssueC = "LEGION-421"
	for _, row := range []struct {
		name        string
		beforeBound func(sc *seamCase)
		seam        func(sc *seamCase) func()
		tells       bool
		held        func(sc *seamCase)
		after       func(sc *seamCase)
	}{
		{
			name:  "lock",
			tells: true,
			seam: func(sc *seamCase) func() {
				sc.rt.unread = sc.a
				return sc.rig.holdInDecision(fleetIssueA, claim.RoleArchitect)
			},
			after: func(sc *seamCase) { sc.toldMarkLands("a walk with A's machine free to write the told mark") },
		},
		{
			name:  "owedwrite",
			tells: true,
			seam: func(sc *seamCase) func() {
				sc.rt.unread = sc.a
				sc.store.set(func(s *seamStore) {
					s.token, s.putOnce = sc.a, true
					s.putErr = &pgconn.PgError{Code: "08006", Message: "server closed the connection unexpectedly", Severity: "FATAL"}
				})
				m := sc.rig.machineOf(fleetIssueA, claim.RoleArchitect)
				if err := m.Handle(sc.rig.ctx, supervise.StreamTurnStart{Claim: sc.a}); err == nil {
					sc.t.Fatal("setup: the turn start whose claim write failed returned no error")
				}
				hold := make(chan struct{})
				m.OnDurableState(func(supervise.Claim, supervise.ClaimState) { <-hold })
				return sync.OnceFunc(func() { close(hold) })
			},
			after: func(sc *seamCase) {
				sc.rig.handle(fleetIssueA, claim.RoleArchitect, supervise.StreamTurnEnd{Claim: sc.a})
				sc.toldMarkLands("a walk after A's owed write landed to write the told mark")
			},
		},
		{
			name:  "refusedmark",
			tells: true,
			seam: func(sc *seamCase) func() {
				sc.rt.unread = sc.a
				sc.store.set(func(s *seamStore) {
					s.token, s.otherProcess = sc.a, true
					s.putErr = &pgconn.PgError{Code: "23514", Message: `new row for relation "claims" violates check constraint "claims_state_check"`,
						Severity: "ERROR", ConstraintName: "claims_state_check"}
				})
				hold, a := make(chan struct{}), sc.a
				sc.rig.rt.HoldSuspend(func(loc runtime.Locator) {
					if loc.Claim == a {
						<-hold
					}
				})
				return sync.OnceFunc(func() {
					sc.store.set(func(s *seamStore) { s.putErr = nil })
					close(hold)
				})
			},
			held: func(sc *seamCase) {
				go func() {
					defer close(sc.reread)
					sc.rig.clock.fireKind(supervise.TimerReread)
				}()
				testwait.Eventually(sc.t, "A's machine to read its claim again at its reread timer after the refused mark", func() bool {
					return sc.store.readCount() > 0
				})
			},
			after: func(sc *seamCase) {
				testwait.Receive(sc.t, "A's machine to end its rebuild once the runtime stopped the process its row does not record", sc.reread)
				sc.rig.clock.advance(time.Second)
				sc.toldMarkLands("a walk after A's machine rebuilt over its row to write the told mark")
			},
		},
		{
			name: "pendingsecret",
			beforeBound: func(sc *seamCase) {
				sc.rt.pending = sc.a
				c := sc.rig.claimOf(fleetIssueA, claim.RoleArchitect)
				if c.State != supervise.StateReady || c.UpdateOpenedAt == nil || c.UpdateTaskedAt != nil ||
					sc.rig.clock.Now().After(c.UpdateOpenedAt.Add(2*time.Minute)) {
					sc.t.Fatalf("setup: A's architect is not ready and unasked within two minutes of its round's opening: %+v", c)
				}
				claims, err := sc.rig.sup.EveryClaimOfProject(sc.rig.ctx)
				if err != nil {
					sc.t.Fatalf("read the claims for the walk before the bounds: %v", err)
				}
				ctx, cancel := context.WithCancel(sc.rig.ctx)
				walked := make(chan struct{})
				sc.t.Cleanup(func() {
					cancel()
					<-walked
				})
				go func() {
					defer close(walked)
					sc.rig.s.walkAndStart(ctx, claims, sc.rewalk, func(op func()) { op() }, true)
				}()
				testwait.Receive(sc.t, "the walk before the bounds to end while A's drift read is pending", walked)
				sc.rig.s.settlePodUpdateAsks(sc.rig.ctx, claims)
				if asks := sc.rig.askRowsOf(fleetIssueA, claim.RoleArchitect); len(asks) != 1 {
					sc.t.Fatalf("the ask pass before the bounds asked A's architect %d times while its pod's drift read is pending, want once", len(asks))
				}
				if c := sc.rig.claimOf(fleetIssueA, claim.RoleArchitect); c.UpdateRound != sc.rig.round(fleetIssueA) || c.UpdateToldAt != nil {
					sc.t.Fatalf("A's architect is in round %q, told at %v, after the walk that found its drift read pending, want the round %s open and untold",
						c.UpdateRound, c.UpdateToldAt, sc.rig.round(fleetIssueA))
				}
				if calls := sc.rig.replacementsOf(sc.rig.pods[fleetIssueA]); len(calls) != 0 {
					sc.t.Fatalf("the walk before the bounds replaced A's pod %d times while its drift read is pending, want never", len(calls))
				}
				if told := sc.updateStalledOf(); len(told) != 0 {
					sc.t.Fatalf("the walk before the bounds told the controller of the rounds of %v, want none", told)
				}
			},
			seam: func(sc *seamCase) func() {
				return sync.OnceFunc(func() {
					close(sc.rt.release)
					sc.rt.answer()
				})
			},
			held: func(sc *seamCase) {
				if c := sc.rig.claimOf(fleetIssueA, claim.RoleArchitect); c.UpdateRound == "" {
					sc.t.Fatal("A's architect records no round while its pod's drift read is pending, want its round open: a read in flight decides nothing")
				}
			},
			after: func(sc *seamCase) {
				testwait.Receive(sc.t, "the read that landed to ask for a walk", sc.rewalk)
				claims, err := sc.rig.sup.EveryClaimOfProject(sc.rig.ctx)
				if err != nil {
					sc.t.Fatalf("read the claims for the walk the landed read asked for: %v", err)
				}
				sc.rig.s.walkAndStart(sc.rig.ctx, claims, sc.rewalk, func(op func()) { op() }, false)
				if calls := sc.rig.replacementsOf(sc.rig.pods[fleetIssueA]); len(calls) != 1 {
					sc.t.Fatalf("the walk the landed read asked for replaced A's pod %d times, want once: A's round is past its bound", len(calls))
				}
			},
		},
		{
			name:  "request",
			tells: true,
			seam: func(sc *seamCase) func() {
				sc.rt.unread, sc.rt.repoHeld = sc.a, sc.c
				sc.rig.s.podRoundRecordBound = 2 * time.Second
				go func() {
					_, _, err := sc.rig.s.postRequestedPodUpdate(pg.Worker(context.Background(), pg.ClassSupervise), fleetIssueC)
					sc.request <- err
				}()
				testwait.Receive(sc.t, "the request for C to hold the walk's turn in its read of C's pod's repository", sc.rt.entered)
				return sync.OnceFunc(func() { close(sc.rt.release) })
			},
			held: func(sc *seamCase) {
				err := testwait.Receive(sc.t, "the request for C to answer", sc.request)
				var refused *api.PodUpdateRefused
				if !errors.As(err, &refused) || refused.Refusal != api.PodUpdateBusy {
					sc.t.Fatalf("the request whose read outlasted its bound answered %v, want POD_UPDATE_BUSY", err)
				}
				if c := sc.rig.claimOf(fleetIssueC, claim.RoleArchitect); c.UpdateReasons == requestedPodUpdateReasons {
					sc.t.Fatalf("C's architect records the round the busy request asked for, %q, want the drift's round alone: a busy answer opens nothing", c.UpdateRound)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store := &seamStore{}
			rig := newFleetRigOver(t, func(st supervise.Store) supervise.Store {
				store.Store = st
				return store
			}, limitIssue(1, fleetIssueA), limitIssue(2, fleetIssueB), limitIssue(3, fleetIssueC))
			sc := &seamCase{t: t, rig: rig, store: store, a: rig.token(fleetIssueA, claim.RoleArchitect), c: rig.token(fleetIssueC, claim.RoleArchitect),
				rewalk: make(chan struct{}, 1), request: make(chan error, 1), reread: make(chan struct{})}
			rig.drifts(fleetIssueA, limitDrift)
			rig.drifts(fleetIssueB, limitDrift)
			rig.tick()
			rig.awaitRounds("the first walk", fleetIssueA, fleetIssueB)
			sc.rt = &seamRuntime{Runtime: rig.rt, release: make(chan struct{}), entered: make(chan struct{})}
			rig.s.runtime = sc.rt
			if row.beforeBound != nil {
				row.beforeBound(sc)
			}
			rig.drifts(fleetIssueC, limitDrift)
			rig.clock.advance(podUpdateGrace + time.Minute)
			claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
			if err != nil {
				t.Fatalf("read the claims for the walk: %v", err)
			}

			walked, started := make(chan struct{}), false
			t.Cleanup(func() {
				if started {
					<-walked
				}
			})
			release := row.seam(sc)
			t.Cleanup(release)
			started = true
			go func() {
				defer close(walked)
				rig.s.walkAndStart(pg.Worker(context.Background(), pg.ClassSupervise), claims, sc.rewalk, func(op func()) { op() }, true)
			}()
			testwait.Eventually(t, "B's round to be decided at its bound while the seam holds", func() bool {
				return len(rig.replacementsOf(rig.pods[fleetIssueB])) == 1
			})
			testwait.Receive(t, "the walk past the bounds to end while the seam holds", walked)

			rig.awaitRound(fleetIssueC, claim.RoleArchitect)
			claims, err = rig.sup.EveryClaimOfProject(rig.ctx)
			if err != nil {
				t.Fatalf("read the claims for the ask pass: %v", err)
			}
			rig.s.settlePodUpdateAsks(rig.ctx, claims)
			if asks := rig.askRowsOf(fleetIssueC, claim.RoleArchitect); len(asks) != 1 {
				t.Fatalf("the ask pass while the seam holds asked C's architect %d times, want once", len(asks))
			}
			switch told := sc.updateStalledOf(); {
			case row.tells && !slices.Equal(told, []string{fleetIssueA}):
				t.Fatalf("the walk past the bounds told the controller of the rounds of %v, want A's once", told)
			case !row.tells && len(told) != 0:
				t.Fatalf("the walk past the bounds told the controller of the rounds of %v, want none: a read in flight tells nobody", told)
			}
			if row.held != nil {
				row.held(sc)
			}

			release()
			if row.after != nil {
				row.after(sc)
			}
		})
	}
}

type sideBySideReads struct {
	*fake.Runtime
	pool      *pg.Pool
	holder    string
	held      chan struct{}
	otherDone chan struct{}
}

func (r *sideBySideReads) ReadAct(ctx context.Context, issue string, _ runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if issue != r.holder {
		defer close(r.otherDone)
		select {
		case <-r.held:
		case <-time.After(time.Minute):
			return errors.New("the other operation's read held no connection within a minute")
		}
		return decide(ctx, runtime.ActNotMade)
	}
	conn, release, err := r.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	close(r.held)
	select {
	case <-r.otherDone:
	case <-time.After(time.Minute):
	}
	conn.Release()
	release()
	return decide(ctx, runtime.ActNotMade)
}

// Two operations of one walk take connections of the store's pool side by side: while one
// operation's read holds a connection, the other's read forgets its record through the store.
// The negative control is one guard mark shared by every operation of the walk: the pool then
// refuses the second connection as a nested acquire, and that record stands.
func TestPodUpdateOperationsOfOneWalkTakeConnectionsSideBySide(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	const other = "LEGION-485"
	for _, issue := range []string{podUpdateIssue, other} {
		recorded, err := launchRecordOf(runtime.TakenPod{Operation: "launch-" + issue, Claim: rig.tokens[claim.RoleImplementer], Issue: issue,
			Why: "the launch replaces what the issue's Sandbox holds", Act: runtime.VolumeAct("uid-sandbox-" + issue), Work: roundUnpushed})
		writeStanding(t, rig, recorded, err)
	}
	rig.s.runtime = &sideBySideReads{Runtime: rig.rt, pool: rig.s.supervisor.store.PG(), holder: podUpdateIssue,
		held: make(chan struct{}), otherDone: make(chan struct{})}
	var operations sync.WaitGroup
	rig.s.walkAndStart(rig.ctx, rig.snapshot(), make(chan struct{}, 1), func(op func()) {
		operations.Add(1)
		go func() {
			defer operations.Done()
			op()
		}()
	}, true)
	operations.Wait()
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("%d records stand after both operations, want none: each read forgot its record", records)
	}
}

// A finish that leaves no record of its issue standing has the scheduler walk again at once,
// outside its alternation, so a round whose failed call took nothing is tried again right after
// the finish, as when the walk finished its issues' records itself, not at the walk a sweep later.
// The negative control is a finish that sends nothing on rewalk: the pass after the walk that
// handed the record on is then the ask-only pass, and the retry waits for the walk after it.
func TestPodUpdateSchedulerWalksAgainOnceAFinishClearsItsIssue(t *testing.T) {
	t.Parallel()
	rig := newLimitRig(t, fleetIssueA)
	rig.tick()
	rig.awaitRounds("the initial walk", fleetIssueA)
	rig.answer(fleetIssueA)
	rig.rt.FailReplacePod(errors.New("the API server timed out on the replacement"))
	rig.tick()
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	if len(standing) != 1 || standing[0].Issue != fleetIssueA {
		t.Fatalf("the failed replacement left %+v standing, want the one record of %s", standing, fleetIssueA)
	}
	rig.rt.FailReplacePod(nil)
	calls := len(rig.rt.CallsOf("ReplacePod"))
	logs := &syncBuffer{}
	rig.s.log = slog.New(slog.NewJSONHandler(logs, nil))
	rig.s.plan.orphanSweep = 2 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(1)
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); rig.s.wg.Wait() })

	testwait.Eventually(t, "the round whose call failed to be tried again", func() bool {
		return len(rig.rt.CallsOf("ReplacePod")) > calls
	})
	var modes []string
	testwait.Eventually(t, "two walks to be logged", func() bool {
		modes = modes[:0]
		walks := 0
		for _, line := range loggedMessages(t, logs.String(), "supervise: pod update scheduling pass completed") {
			mode := fmt.Sprint(line["mode"])
			modes = append(modes, mode)
			if mode == "walk" {
				walks++
			}
		}
		return walks >= 2
	})
	if first := slices.Index(modes, "walk"); modes[first+1] != "walk" {
		t.Fatalf("the passes ran %v, want the walk that handed the record on followed at once by another walk", modes)
	}
}

type staggeredActs struct {
	*fake.Runtime
	mu      sync.Mutex
	reads   map[string]int
	entered map[string]chan struct{}
	release map[string]chan struct{}
	once    map[string]*sync.Once
}

func newStaggeredActs(rt *fake.Runtime, issues ...string) *staggeredActs {
	r := &staggeredActs{Runtime: rt, reads: map[string]int{}, entered: map[string]chan struct{}{},
		release: map[string]chan struct{}{}, once: map[string]*sync.Once{}}
	for _, issue := range issues {
		r.entered[issue], r.release[issue], r.once[issue] = make(chan struct{}), make(chan struct{}), &sync.Once{}
	}
	return r
}

func (r *staggeredActs) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	r.mu.Lock()
	release, held := r.release[issue]
	if !held {
		r.mu.Unlock()
		return r.Runtime.ReadAct(ctx, issue, act, decide)
	}
	r.reads[issue]++
	first := r.reads[issue] == 1
	r.mu.Unlock()
	if first {
		close(r.entered[issue])
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return decide(ctx, runtime.ActUncertain)
}

func (r *staggeredActs) letGo(issue string) { r.once[issue].Do(func() { close(r.release[issue]) }) }

func (r *staggeredActs) readsOf(issue string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads[issue]
}

// Two issues whose launch records keep reading uncertain do not keep the scheduler walking. A
// launch's record names no round, so a finish that leaves it standing marks its issue and asks for
// a walk at once (runPodOperation), and that walk hands no records on (walkPodUpdates): each record
// is read again only by the next periodic walk. Here the two issues' first reads end apart, each
// after the walk the other's finish asked for has passed, so the two asks for a walk never merge
// into one. Once the walk B's finish asked for has passed, no further walk runs and no record is
// read again until the next periodic walk, which reads each once more.
//
// The negative control is a walk a finish asks for that hands records on as the periodic walk
// does: the walk B's finish asks for hands A's record on again, and the two finishes then start
// each other again, one act read apart, with no periodic walk between.
func TestPodUpdateTwoIssuesWhoseLaunchRecordsReadUncertainDoNotKeepTheSchedulerWalking(t *testing.T) {
	t.Parallel()
	rig := newFleetRig(t, limitIssue(1, fleetIssueA), limitIssue(2, fleetIssueB))
	for _, issue := range []string{fleetIssueA, fleetIssueB} {
		recorded, err := launchRecordOf(runtime.TakenPod{Operation: "launch-" + issue, Claim: rig.tokens[fleetClaim{issue, claim.RoleArchitect}],
			Issue: issue, Why: "the launch replaces what the issue's Sandbox holds", Act: runtime.VolumeAct("uid-sandbox-" + issue), Work: roundUnpushed})
		if err == nil {
			err = rig.sup.store.RecordPodReplacement(rig.ctx, podUpdateProject, recorded, false)
		}
		if err != nil {
			t.Fatalf("record the launch's replacement of %s's Sandbox: %v", issue, err)
		}
	}
	acts := newStaggeredActs(rig.rt, fleetIssueA, fleetIssueB)
	rig.s.runtime = acts
	logs := &syncBuffer{}
	rig.s.log = slog.New(slog.NewJSONHandler(logs, nil))
	walks := func() int {
		n := 0
		for _, line := range loggedMessages(t, logs.String(), "supervise: pod update scheduling pass completed") {
			if line["mode"] == "walk" {
				n++
			}
		}
		return n
	}
	rig.s.plan.orphanSweep = 20 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(1)
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); acts.letGo(fleetIssueA); acts.letGo(fleetIssueB); rig.s.wg.Wait() })

	testwait.Receive(t, "the first periodic walk to hand A's record to a finish", acts.entered[fleetIssueA])
	testwait.Receive(t, "the first periodic walk to hand B's record to a finish", acts.entered[fleetIssueB])
	testwait.Eventually(t, "the first periodic walk to pass", func() bool { return walks() == 1 })
	acts.letGo(fleetIssueA)
	testwait.Eventually(t, "the walk A's finish asks for to pass", func() bool { return walks() == 2 })
	acts.letGo(fleetIssueB)
	testwait.Eventually(t, "the walk B's finish asks for to pass", func() bool { return walks() == 3 })
	if testwait.Holds(inFlightWindow, testwait.Poll, func() bool {
		return walks() > 3 || acts.readsOf(fleetIssueA) > 1 || acts.readsOf(fleetIssueB) > 1
	}) {
		t.Fatalf("after the walk B's finish asked for, %d walks ran in all, A's record was read %d times and B's %d times, want 3 walks and one read each: a walk a finish asked for handed a record on",
			walks(), acts.readsOf(fleetIssueA), acts.readsOf(fleetIssueB))
	}
	testwait.Eventually(t, "the next periodic walk to read each record once more", func() bool {
		return acts.readsOf(fleetIssueA) >= 2 && acts.readsOf(fleetIssueB) >= 2
	})
}

// After a finish that leaves only a launch's record of no round standing, whose every read fails,
// the controller's request opens the issue's round, and the walk decides that round at its bound.
func TestPodUpdateTheControllerAsksForBesideAStandingLaunchRecordIsDecidedAtTheBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	launchRecord(runtime.VolumeAct(standingVolume), false)(t, rig)
	rig.s.runtime = &actReads{Runtime: rig.rt, answers: map[string]actAnswer{standingVolume: readFails}}
	rig.tick()
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records after the finish, want the launch's one standing", records)
	}
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.answered(podUpdateIssue, requestedRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.clock.advance(podUpdateGrace + time.Minute)
	for range 3 {
		rig.tick()
	}
	if len(rig.replacements()) == 0 {
		t.Fatalf("no replacement 3 walks after the bound of the round the controller asked for; records standing: %d", rig.replacementRecords())
	}
}

// A round whose pod a launch replaced as the round's own ends at the walk, beside an earlier
// launch's record of the issue's volume whose act the runtime cannot say was made: the walk ends
// that round itself, with no read, so the volume record holds nothing of it. The control subtest
// has no such record.
func TestPodUpdateALaunchReplacedRoundEndsBesideAStandingLaunchRecord(t *testing.T) {
	t.Parallel()
	for _, standing := range []bool{false, true} {
		name := "alone"
		if standing {
			name = "beside a standing launch record"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			launching := releasedUnasked(claim.RoleTester)
			heldAsk := podlessMember(claim.RoleImplementer, supervise.StateLaunchUncertain, "", false)
			launching.reasons, heldAsk.reasons = roundBreakingDrift, roundBreakingDrift
			rig := newPodUpdateRig(t, launching, heldAsk)
			rig.drifts(roundBreakingDrift)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
			rig.clockAt(podUpdateBound.Add(time.Minute))
			if ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, rig.tokens[claim.RoleTester], podUpdatePod, roundTestRepository); err != nil || !ends {
				t.Fatalf("the launch's reading of the round = %t, %v; want the pod replaced", ends, err)
			}
			rig.rt.ScriptIssuePod(podUpdateIssue, "")
			if standing {
				if err := rig.s.recordLaunchTakes(rig.ctx, volumeResetTaken(rig, "earlier-launch-record", "")); err != nil {
					t.Fatalf("record the launch's replacement of the Sandbox and its volume: %v", err)
				}
				rig.s.runtime = &actReads{Runtime: rig.rt, answers: map[string]actAnswer{keptSandboxUID: readUncertain}}
			}
			for range 10 {
				rig.tick()
			}
			rig.settleAll()
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				if c := rig.claimOf(role); c.UpdateRound != "" {
					t.Fatalf("after 10 walks the %s still records round %q; standing records=%d", role, c.UpdateRound, rig.replacementRecords())
				}
			}
		})
	}
}

func cacheHeldRig(t *testing.T) (*podUpdateRig, *podUpdateCacheRuntime) {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	gate := &podUpdateCacheRuntime{Runtime: rig.rt, ready: map[ghrepo.Repository]bool{roundTestRepository: true}}
	rig.s.runtime = gate
	rig.drifts(roundBreakingDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.settleAll()
	return rig, gate
}

func keepCapableColdRig(t *testing.T) (*podUpdateRig, *podUpdateCacheRuntime) {
	t.Helper()
	worker, held := readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester)
	worker.round, worker.reasons = podUpdateRound, requestedPodUpdateReasons
	held.round, held.reasons = podUpdateRound, requestedPodUpdateReasons
	rig := newPodUpdateRig(t, worker, held)
	gate := &podUpdateCacheRuntime{Runtime: rig.rt}
	rig.s.runtime = gate
	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.reportsNothingRunning(claim.RoleImplementer)
	rig.reportsNothingRunning(claim.RoleTester)
	return rig, gate
}

func (r *podUpdateRig) schedulerPasses() {
	r.t.Helper()
	r.s.walkAndStart(r.ctx, r.snapshot(), make(chan struct{}, 1), func(op func()) { op() }, true)
	r.settleAll()
	r.s.settlePodUpdateAsks(r.ctx, r.snapshot())
	r.settleAll()
}

func (r *podUpdateRig) walkHeld(hold func(during func()), what string) (free func(), finished <-chan struct{}) {
	r.t.Helper()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var enter, letGo sync.Once
	free = func() { letGo.Do(func() { close(release) }) }
	hold(func() {
		enter.Do(func() { close(entered) })
		<-release
	})
	claims := r.snapshot()
	go func() {
		defer close(done)
		r.s.walkAndStart(r.ctx, claims, make(chan struct{}, 1), func(op func()) { op() }, true)
	}()
	r.t.Cleanup(func() { free(); <-done })
	testwait.Receive(r.t, what, entered)
	return free, done
}

func (r *podUpdateRig) fireCacheWatch() {
	r.t.Helper()
	r.awaitCacheWatch()
	r.clock.fireKind(podUpdateCacheTimer)
}

func (r *podUpdateRig) fireHeldCacheWatch() {
	r.t.Helper()
	r.fireCacheWatch()
	testwait.Eventually(r.t, "the held watch tick to arm the next watch or decide", func() bool {
		return r.clock.liveOfKind(podUpdateCacheTimer) == 1 || len(r.decisions()) > 0
	})
	if lines := r.decisions(); len(lines) > 0 {
		r.t.Fatalf("a watch tick under a hold logged decisions %+v, want none", lines)
	}
}

func (r *podUpdateRig) awaitCacheWatch() {
	r.t.Helper()
	testwait.Eventually(r.t, "the cache watch armed", func() bool { return r.clock.liveOfKind(podUpdateCacheTimer) == 1 })
	if delays := r.clock.delaysOfKind(podUpdateCacheTimer); delays[0] != orphanSweepInterval/2 {
		r.t.Fatalf("the cache watch is armed for %s, want half the sweep interval, %s", delays[0], orphanSweepInterval/2)
	}
}

func (r *podUpdateRig) decisions() []map[string]any {
	r.t.Helper()
	return loggedLines(r.t, r.logs.String(), "supervise: pod update replacement decided")
}

func (r *podUpdateRig) operations() []map[string]any {
	r.t.Helper()
	return loggedLines(r.t, r.logs.String(), "supervise: pod update replacement operation completed")
}

func (r *podUpdateRig) lastOutcome() any {
	r.t.Helper()
	ops := r.operations()
	if len(ops) == 0 {
		return nil
	}
	return ops[len(ops)-1]["outcome"]
}

func (r *podUpdateRig) runtimeCalls() int {
	return len(r.rt.CallsOf("ReplacePod")) + len(r.rt.CallsOf("ReplacePodNotDue")) + len(r.rt.CallsOf("ReplacePodNoPod"))
}

func (r *podUpdateRig) wantDecidedWithinTwoMinutesOf(line map[string]any, cleared, bound time.Time) {
	r.t.Helper()
	if line["effectiveBound"] != bound.Format(time.RFC3339Nano) {
		r.t.Fatalf("decision %+v, want the round's effective bound %s", line, bound.Format(time.RFC3339Nano))
	}
	decided, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["decidedAt"]))
	if err != nil || decided.Before(cleared) || decided.After(cleared.Add(2*time.Minute)) {
		r.t.Fatalf("decision at %v (%v), want within two minutes after the hold cleared at %s", line["decidedAt"], err, cleared)
	}
}

func (r *podUpdateRig) askRowsOf(role claim.Role, round string) []record.OutboxRow {
	r.t.Helper()
	var of []record.OutboxRow
	for _, row := range r.rows(record.OutboxKindUpdateAsk) {
		var ask record.UpdateAsk
		if err := json.Unmarshal(row.Payload, &ask); err != nil {
			r.t.Fatalf("decode update ask %d: %v", row.ID, err)
		}
		if ask.Role == role && ask.Round == round {
			of = append(of, row)
		}
	}
	return of
}

func (r *podUpdateRig) wantAskPublished(role claim.Role, round string, row record.OutboxRow) {
	r.t.Helper()
	if err := r.lane.execute(r.ctx, row); !errors.Is(err, wait.ErrWaiting) {
		r.t.Fatalf("the ask of the %s ran before its open landed and ended %v, want it to wait for the open", role, err)
	}
	r.listener.mu.Lock()
	early := r.deliveredToLocked(role)
	r.listener.mu.Unlock()
	if early != 0 {
		r.t.Fatalf("the %s's topic was delivered %d asks before its open landed, want none", role, early)
	}
}

func (r *podUpdateRig) deliveredToLocked(role claim.Role) int {
	n := 0
	for _, publish := range r.listener.delivered {
		if publish.topic == r.roleTopic(role) {
			n++
		}
	}
	return n
}

func (r *podUpdateRig) wantAskedOnce(role claim.Role, round string) {
	r.t.Helper()
	if n := r.deliveredTo(role); n != 1 {
		r.t.Fatalf("the %s's topic was delivered %d asks, want one", role, n)
	}
	if c := r.claimOf(role); c.UpdateRound != round || c.UpdateTaskedAt == nil {
		r.t.Fatalf("the %s records round %q, asked at %v, want round %s marked asked", role, c.UpdateRound, c.UpdateTaskedAt, round)
	}
}

func TestPodUpdateACacheHoldDecidesNothingUntilItClears(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal error
		before  int
	}{
		{name: "the informer reads the cache cold"},
		{name: "the last word's live check refuses", refusal: errors.New("the cache Sandbox is being deleted"), before: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, gate := cacheHeldRig(t)
			asks := len(rig.rows(record.OutboxKindUpdateAsk))
			gate.setReady(roundTestRepository, tc.refusal != nil)
			gate.setRefusal(tc.refusal)
			rig.clock.advance(podUpdateGrace + time.Minute)
			for range 4 {
				rig.schedulerPasses()
				rig.clock.advance(time.Minute)
			}
			if lines, calls := rig.decisions(), rig.runtimeCalls(); len(lines) != tc.before || calls != tc.before {
				t.Fatalf("walks past the bound under the hold logged %d decisions and made %d runtime calls, want %d of each", len(lines), calls, tc.before)
			}
			if n := len(rig.rows(record.OutboxKindUpdateAsk)); n != asks {
				t.Fatalf("walks under the hold left %d asks, want the %d written before it", n, asks)
			}
			if notices := rig.notices(); len(notices) != 1 {
				t.Fatalf("late notices under the hold = %+v, want one", notices)
			}
			gate.setReady(roundTestRepository, true)
			gate.setRefusal(nil)
			cleared := rig.clock.Now()
			rig.schedulerPasses()
			lines := rig.decisions()
			if len(lines) != tc.before+1 {
				t.Fatalf("decisions after the hold cleared = %+v, want one more", lines)
			}
			rig.wantDecidedWithinTwoMinutesOf(lines[tc.before], cleared, podUpdateBound)
			if n := len(rig.replacements()); n != 1 {
				t.Fatalf("replacements after the hold cleared = %d, want one", n)
			}
		})
	}
}

func TestPodUpdateADeferredDecisionReadsTheRoundsHoldsAgain(t *testing.T) {
	t.Parallel()
	tester := claim.RoleTester
	for _, tc := range []struct {
		name  string
		hold  func(*podUpdateRig, *podUpdateCacheRuntime) (clear func())
		moved time.Duration
	}{
		{name: "the cold cache alone", hold: func(rig *podUpdateRig, gate *podUpdateCacheRuntime) func() {
			return func() { gate.setReady(roundTestRepository, true) }
		}},
		{name: "an operator's suspension starting mid-read", hold: func(rig *podUpdateRig, gate *podUpdateCacheRuntime) func() {
			rig.suspendByOperator(tester)
			gate.setReady(roundTestRepository, true)
			return func() { rig.resumeInPod(tester) }
		}},
		{name: "a project's pause starting mid-read", moved: 3 * time.Minute, hold: func(rig *podUpdateRig, gate *podUpdateCacheRuntime) func() {
			heldAt := rig.clock.Now()
			pause := openLegionPause(rig.t, rig.pool, heldAt)
			holdLegionPod(rig.t, rig.st, pause, podUpdateIssue, heldAt)
			gate.setReady(roundTestRepository, true)
			return func() {
				endedAt := heldAt.Add(3 * time.Minute)
				rig.clockAt(endedAt)
				endLegionPause(rig.t, rig.pool, pause, endedAt)
				if _, err := rig.st.EndPausePodHold(rig.ctx, "LEGION", podUpdateIssue, store.PausePodHoldReady, endedAt); err != nil {
					rig.t.Fatalf("end the pod's hold: %v", err)
				}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, gate := keepCapableColdRig(t)
			free, finished := rig.walkHeld(rig.rt.OnWorkspaceWork, "the workspace read of the round's pod")
			clear := tc.hold(rig, gate)
			rig.fireHeldCacheWatch()
			rig.fireHeldCacheWatch()
			if lines, calls := rig.decisions(), rig.runtimeCalls(); len(lines) != 0 || calls != 0 {
				t.Fatalf("under the hold the watch gave %d decisions and %d runtime calls, want none", len(lines), calls)
			}
			if notices := rig.notices(); len(notices) != 1 {
				t.Fatalf("late notices of the held round past its bound = %+v, want one", notices)
			}
			clear()
			cleared := rig.clock.Now()
			rig.fireCacheWatch()
			testwait.Eventually(t, "the decision once the hold cleared", func() bool { return len(rig.decisions()) == 1 })
			rig.wantDecidedWithinTwoMinutesOf(rig.decisions()[0], cleared, podUpdateBound.Add(tc.moved))
			free()
			<-finished
			rig.settleAll()
			if lines, n := rig.decisions(), len(rig.replacements()); len(lines) != 1 || n != 1 {
				t.Fatalf("after the read, decisions = %d and replacements = %d, want one of each", len(lines), n)
			}
		})
	}
}

func TestPodUpdateADeferredDecisionRunsTheWalksEligibility(t *testing.T) {
	t.Parallel()
	implementer, tester := claim.RoleImplementer, claim.RoleTester
	stopped := func(t *testing.T, rig *podUpdateRig, free func(), finished <-chan struct{}) {
		t.Helper()
		rig.fireCacheWatch()
		free()
		<-finished
		rig.settleAll()
		if outcome := rig.lastOutcome(); outcome != "stopped" {
			t.Fatalf("the operation ended %v, want stopped", outcome)
		}
		if lines, calls := rig.decisions(), rig.runtimeCalls(); len(lines) != 0 || calls != 0 || rig.replacementRecords() != 0 {
			t.Fatalf("a stopped operation gave %d decisions, %d runtime calls and %d replacement records, want none", len(lines), calls, rig.replacementRecords())
		}
	}
	t.Run("the pod's drift goes unread during the read", func(t *testing.T) {
		t.Parallel()
		rig, gate := keepCapableColdRig(t)
		free, finished := rig.walkHeld(rig.rt.OnWorkspaceWork, "the workspace read of the round's pod")
		rig.rt.FailPodDrift(errors.New("the narrowed owners' Secret could not be read"))
		gate.setReady(roundTestRepository, true)
		rig.fireHeldCacheWatch()
		rig.fireHeldCacheWatch()
		rig.rt.FailPodDrift(nil)
		cleared := rig.clock.Now()
		rig.fireCacheWatch()
		testwait.Eventually(t, "the decision once the drift reads again", func() bool { return len(rig.decisions()) == 1 })
		rig.wantDecidedWithinTwoMinutesOf(rig.decisions()[0], cleared, podUpdateBound)
		free()
		<-finished
	})
	t.Run("the pod goes during the read", func(t *testing.T) {
		t.Parallel()
		rig, gate := keepCapableColdRig(t)
		free, finished := rig.walkHeld(rig.rt.OnWorkspaceWork, "the workspace read of the round's pod")
		rig.rt.FailPodDrift(runtime.ErrPodGone)
		gate.setReady(roundTestRepository, true)
		stopped(t, rig, free, finished)
		rig.schedulerPasses()
		rig.awaitClaim(implementer, "the next walk to end the round over the gone pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		if calls := rig.runtimeCalls(); calls != 0 {
			t.Fatalf("the round over a gone pod made %d runtime calls, want none", calls)
		}
	})
	t.Run("the round's last process goes during the read", func(t *testing.T) {
		t.Parallel()
		rig, gate := keepCapableColdRig(t)
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		free, finished := rig.walkHeld(rig.rt.OnWorkspaceWork, "the workspace read of the round's pod")
		rig.suspendBy(implementer, supervise.SuspendedByDaemon)
		rig.suspendBy(tester, supervise.SuspendedByDaemon)
		gate.setReady(roundTestRepository, true)
		stopped(t, rig, free, finished)
		rig.schedulerPasses()
		testwait.Eventually(t, "the next walk to replace the pod by issue", func() bool {
			return len(rig.rt.CallsOf("ReplaceIssuePod")) == 1
		})
	})
}

func TestPodUpdateADecisionAfterALiveRefusalReadsTheGatesAfterTheCheck(t *testing.T) {
	t.Parallel()
	rig, gate := keepCapableColdRig(t)
	gate.setReady(roundTestRepository, true)
	rig.s.rememberCacheRefusal(podUpdateIssue, podUpdateRound)
	free, finished := rig.walkHeld(gate.OnCheck, "the live check of the replacement repository cache")
	rig.suspendByOperator(claim.RoleTester)
	free()
	<-finished
	rig.settleAll()
	if lines, calls := rig.decisions(), rig.runtimeCalls(); len(lines) != 0 || calls != 0 {
		t.Fatalf("a suspension that began during the live check gave %d decisions and %d runtime calls, want none", len(lines), calls)
	}
	if outcome := rig.lastOutcome(); outcome != "held" {
		t.Fatalf("the operation ended %v, want held", outcome)
	}
}

func TestPodUpdateAWalkThatReadsNoMemberKeepsARememberedLiveRefusal(t *testing.T) {
	t.Parallel()
	implementer, tester := claim.RoleImplementer, claim.RoleTester
	rig := newPodUpdateRig(t, readyWorker(implementer), podUpdateRole{role: tester, state: supervise.StateQueued})
	gate := &podUpdateCacheRuntime{Runtime: rig.rt, ready: map[ghrepo.Repository]bool{roundTestRepository: true}}
	rig.s.runtime = gate
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(implementer, podUpdateRound)
	rig.settleAll()
	rig.startInPod(tester, podUpdatePod)
	rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
	rig.awaitRound(tester, podUpdateRound)
	rig.s.rememberCacheRefusal(podUpdateIssue, podUpdateRound)
	rig.s.forgetRoundMemos(map[string][]supervise.Claim{podUpdateIssue: withoutRound(rig.snapshot(), podUpdateRound)})
	gate.setRefusal(errors.New("the cache Sandbox is being deleted"))
	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.schedulerPasses()
	rig.schedulerPasses()
	if lines, calls := rig.decisions(), rig.runtimeCalls(); len(lines) != 0 || calls != 0 {
		t.Fatalf("while the live check refuses, the walks gave %d decisions and %d runtime calls, want none", len(lines), calls)
	}
}

func TestPodUpdateAHoldAfterTheReadDecidesOnTheKeptRead(t *testing.T) {
	t.Parallel()
	tester := claim.RoleTester
	rig, gate := keepCapableColdRig(t)
	rig.schedulerPasses()
	if reads := rig.workspaceReads(); reads != 1 {
		t.Fatalf("the cold read made %d workspace reads, want one", reads)
	}
	rig.suspendByOperator(tester)
	gate.setReady(roundTestRepository, true)
	for range 3 {
		rig.clock.advance(time.Minute)
		rig.schedulerPasses()
	}
	if lines, calls := rig.decisions(), rig.runtimeCalls(); len(lines) != 0 || calls != 0 {
		t.Fatalf("under a hold after the read the walks gave %d decisions and %d runtime calls, want none", len(lines), calls)
	}
	rig.resumeInPod(tester)
	rig.reportsNothingRunning(tester)
	rig.settleAll()
	cleared := rig.clock.Now()
	rig.schedulerPasses()
	lines := rig.decisions()
	if len(lines) != 1 {
		t.Fatalf("decisions after the hold cleared = %+v, want one", lines)
	}
	rig.wantDecidedWithinTwoMinutesOf(lines[0], cleared, podUpdateBound)
	if reads := rig.workspaceReads(); reads != 1 {
		t.Fatalf("the decision after the hold made %d workspace reads in all, want the one kept read", reads)
	}
	if ops := rig.operations(); len(ops) == 0 || ops[0]["outcome"] != "cache-wait" {
		t.Fatalf("operation lines %+v, want the cold read's first, ending cache-wait", ops)
	}
}

func TestPodUpdateAReadThatEndsUnderAHoldIsHeldAndDecidedOnAfterIt(t *testing.T) {
	t.Parallel()
	tester := claim.RoleTester
	rig, gate := keepCapableColdRig(t)
	free, finished := rig.walkHeld(rig.rt.OnWorkspaceWork, "the workspace read of the round's pod")
	rig.suspendByOperator(tester)
	gate.setReady(roundTestRepository, true)
	rig.fireHeldCacheWatch()
	free()
	<-finished
	rig.settleAll()
	if outcome := rig.lastOutcome(); outcome != "held" {
		t.Fatalf("a read that ended under a suspension ended %v, want held", outcome)
	}
	if lines, calls := rig.decisions(), rig.runtimeCalls(); len(lines) != 0 || calls != 0 {
		t.Fatalf("a read that ended under a suspension gave %d decisions and %d runtime calls, want none", len(lines), calls)
	}
	rig.resumeInPod(tester)
	rig.reportsNothingRunning(tester)
	rig.settleAll()
	cleared := rig.clock.Now()
	rig.schedulerPasses()
	lines := rig.decisions()
	if len(lines) != 1 {
		t.Fatalf("decisions after the hold cleared = %+v, want one", lines)
	}
	rig.wantDecidedWithinTwoMinutesOf(lines[0], cleared, podUpdateBound)
	if reads := rig.workspaceReads(); reads != 1 {
		t.Fatalf("the decision after the hold made %d workspace reads in all, want the one kept read", reads)
	}
}

func TestPodUpdateAKeptReadNeedsAPodQuietSinceTheRead(t *testing.T) {
	t.Parallel()
	implementer := claim.RoleImplementer
	for _, tc := range []struct {
		name                              string
		beforeRead, duringRead, afterRead func(*podUpdateRig)
	}{
		{
			name:       "a turn that runs across the read",
			beforeRead: func(rig *podUpdateRig) { rig.envoyTurn(implementer) },
			afterRead: func(rig *podUpdateRig) {
				rig.endTurn(implementer, "")
				rig.reportsNothingRunning(implementer)
			},
		},
		{
			name:       "background work that runs at the read's start and settles during it",
			beforeRead: func(rig *podUpdateRig) { rig.reportsBackgroundWork(implementer, "async-job") },
			duringRead: func(rig *podUpdateRig) {
				rig.clock.advance(time.Second)
				rig.reportsNothingRunning(implementer)
			},
		},
		{
			name: "a role with no report since its turn started",
			beforeRead: func(rig *podUpdateRig) {
				rig.clock.advance(time.Second)
				rig.envoyTurn(implementer)
				rig.clock.advance(time.Second)
				rig.endTurn(implementer, "")
				rig.clock.advance(time.Second)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, gate := keepCapableColdRig(t)
			tc.beforeRead(rig)
			rig.settleAll()
			free, finished := rig.walkHeld(rig.rt.OnWorkspaceWork, "the workspace read of the round's pod")
			if tc.duringRead != nil {
				tc.duringRead(rig)
			}
			free()
			<-finished
			rig.settleAll()
			if reads, outcome := rig.workspaceReads(), rig.lastOutcome(); reads != 1 || outcome != "cache-wait" {
				t.Fatalf("the cold read made %d workspace reads and ended %v, want one ending cache-wait", reads, outcome)
			}
			rig.clock.advance(time.Minute)
			if tc.afterRead != nil {
				tc.afterRead(rig)
			}
			rig.settleAll()
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
			gate.setReady(roundTestRepository, true)
			rig.schedulerPasses()
			if reads := rig.workspaceReads(); reads != 2 {
				t.Fatalf("the walk after the cache warmed made %d workspace reads in all, want a second read", reads)
			}
			if outcome, calls := rig.lastOutcome(), rig.runtimeCalls(); outcome != "kept" || calls != 0 {
				t.Fatalf("the second read ended %v with %d runtime calls, want kept over the work it found, with none", outcome, calls)
			}
		})
	}
}

func TestPodUpdateAKeptReadThatATurnFollowedIsReadAgain(t *testing.T) {
	t.Parallel()
	implementer := claim.RoleImplementer
	rig, gate := keepCapableColdRig(t)
	rig.schedulerPasses()
	if reads := rig.workspaceReads(); reads != 1 {
		t.Fatalf("the cold read made %d workspace reads, want one", reads)
	}
	rig.clock.advance(time.Minute)
	rig.handle(implementer, supervise.StreamTurnStart{Claim: rig.tokens[implementer]})
	rig.endTurn(implementer, "")
	rig.reportsNothingRunning(implementer)
	rig.settleAll()
	gate.setReady(roundTestRepository, true)
	rig.schedulerPasses()
	if reads := rig.workspaceReads(); reads != 2 {
		t.Fatalf("after a turn that followed the kept read the walk made %d workspace reads in all, want a second read", reads)
	}
	if lines := rig.decisions(); len(lines) != 1 {
		t.Fatalf("decisions = %+v, want one, made with the second read", lines)
	}
}

func TestPodUpdateAColdReadThatKeepsLogsItsOperation(t *testing.T) {
	t.Parallel()
	rig, _ := keepCapableColdRig(t)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	var readAt atomic.Value
	rig.rt.OnWorkspaceWork(func() { readAt.CompareAndSwap(nil, time.Now().UTC()) })
	rig.schedulerPasses()
	if lines := rig.decisions(); len(lines) != 0 {
		t.Fatalf("a cold read that kept the pod logged decisions %+v, want none", lines)
	}
	ops := rig.operations()
	if len(ops) != 1 || ops[0]["outcome"] != "kept" {
		t.Fatalf("operation lines %+v, want one ending kept", ops)
	}
	started, err := time.Parse(time.RFC3339Nano, fmt.Sprint(ops[0]["startedAt"]))
	read, _ := readAt.Load().(time.Time)
	if err != nil || read.IsZero() || started.After(read) {
		t.Fatalf("the operation started at %v (%v), want no later than its read at %v", ops[0]["startedAt"], err, read)
	}
}

func TestPodUpdateARoleStartedInTheRoundsPodIsAskedOnceItsOpenLands(t *testing.T) {
	t.Parallel()
	implementer, tester := claim.RoleImplementer, claim.RoleTester
	started := func(t *testing.T) *podUpdateRig {
		rig := newPodUpdateRig(t, readyWorker(implementer), podUpdateRole{role: tester, state: supervise.StateQueued})
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitAsked(implementer, podUpdateRound)
		rig.settleAll()
		return rig
	}
	t.Run("the ask pass, while the issue's replacement runs", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		rig.signal(implementer, "a1b2c3d")
		rig.settleAll()
		rig.walkHeld(rig.rt.HoldReplacePod, "the replacement call before its runtime turn")
		rig.clockAt(podUpdateBound.Add(-20 * time.Second))
		rig.startInPod(tester, podUpdatePod)
		release := rig.holdInDecision(tester)
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		rows := rig.askRowsOf(tester, podUpdateRound)
		if len(rows) != 1 {
			t.Fatalf("two ask passes while the tester's open was pending wrote %d asks, want one", len(rows))
		}
		rig.wantAskPublished(tester, podUpdateRound, rows[0])
		release()
		rig.runAsk(rows[0])
		rig.wantAskedOnce(tester, podUpdateRound)
	})
	t.Run("the walk's open, with no operation running", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		rig.clockAt(podUpdateBound.Add(-20 * time.Second))
		rig.startInPod(tester, podUpdatePod)
		release := rig.holdInDecision(tester)
		rig.s.walkAndStart(rig.ctx, rig.snapshot(), make(chan struct{}, 1), func(op func()) { op() }, true)
		rows := rig.askRowsOf(tester, podUpdateRound)
		if len(rows) != 1 {
			t.Fatalf("the walk that posted the tester's open wrote %d asks for it, want one", len(rows))
		}
		rig.wantAskPublished(tester, podUpdateRound, rows[0])
		release()
		rig.runAsk(rows[0])
		rig.wantAskedOnce(tester, podUpdateRound)
	})
}

func TestPodUpdateAJoinNeverReopensAnEndedRound(t *testing.T) {
	t.Parallel()
	implementer, tester := claim.RoleImplementer, claim.RoleTester
	started := func(t *testing.T) *podUpdateRig {
		rig := newPodUpdateRig(t, readyWorker(implementer), podUpdateRole{role: tester, state: supervise.StateQueued})
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitAsked(implementer, podUpdateRound)
		rig.settleAll()
		rig.startInPod(tester, podUpdatePod)
		return rig
	}
	t.Run("an end between the ask pass's read and its join", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		read := rig.s.noticeGroup(rig.snapshot())
		rig.s.endPodUpdates(podUpdateIssue, read, podUpdateRound)
		rig.s.postRoundOpen(podUpdateIssue, read, joiningClaims(read, podUpdateRound), supervise.PodUpdateOpen{Round: podUpdateRound, Reasons: podUpdateDrift})
		rig.awaitClaim(implementer, "the end to land", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		rig.settleAll()
		if c := rig.claimOf(tester); c.UpdateRound != "" {
			t.Fatalf("a join after the round's end put the tester in round %q", c.UpdateRound)
		}
	})
	t.Run("an end after the join, from claims read before it", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		stale := rig.snapshot()
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		rig.awaitRound(tester, podUpdateRound)
		rig.s.endPodUpdates(podUpdateIssue, stale, podUpdateRound)
		rig.awaitClaim(tester, "the end to reach the claim that joined", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	})
	t.Run("an end after a walk that read no member while the join's open waited", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		stale := rig.snapshot()
		release := rig.holdInDecision(tester)
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		rig.s.supervisor.post(rig.tokens[implementer], supervise.PodUpdateEnded{Claim: rig.tokens[implementer], Round: podUpdateRound})
		rig.awaitClaim(implementer, "the implementer to leave the round", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		active := rig.s.beginPodOperations([]podOperation{{issue: podUpdateIssue, replace: &podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod}}}, nil)
		if len(active) != 1 {
			t.Fatalf("registered operations %+v, want the issue's one", active)
		}
		rig.s.walkPodUpdates(rig.ctx, rig.snapshot(), true)
		release()
		rig.awaitRound(tester, podUpdateRound)
		rig.s.endPodOperation(podUpdateIssue, false)
		rig.s.endPodUpdates(podUpdateIssue, stale, podUpdateRound)
		rig.awaitClaim(tester, "the end to reach the claim whose open landed after the walk", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	})
}
