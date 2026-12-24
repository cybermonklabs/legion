package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const updateAskCutover = 20261117200337

func (r *podUpdateRig) migrate(version int) {
	r.t.Helper()
	all, err := migrations.All()
	if err != nil {
		r.t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == version {
			if _, err := r.pool.Exec(r.ctx, migration.SQL); err != nil {
				r.t.Fatalf("run %s: %v", migration.Name, err)
			}
			return
		}
	}
	r.t.Fatalf("no embedded migration has version %d", version)
}

func TestPodUpdateAskTheEarlierReleaseQueuedAndMarkedIsDeliveredOnceAfterTheCutover(t *testing.T) {
	t.Parallel()
	earlier := readyWorker(claim.RoleImplementer)
	earlier.round, earlier.reasons = podUpdateRound, podUpdateDrift
	rig := newPodUpdateRig(t, earlier)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateTaskedAt == nil {
		t.Fatalf("the implementer holds no ask mark, want the earlier release's mark written at the enqueue")
	}
	if written, err := rig.s.plan.enqueue(rig.ctx, podUpdateIssue, record.UpdateAsk{
		Role: claim.RoleImplementer, Round: podUpdateRound, Pod: podUpdatePod,
		Text: supervise.UpdateTask(podUpdateRound, podUpdateDrift, podUpdateBound),
	}); err != nil || !written {
		t.Fatalf("queue the earlier release's ask = %t, %v; want it written", written, err)
	}

	rig.migrate(updateAskCutover)
	next := rig.restart()
	next.drifts(podUpdateDrift)
	next.runLane()
	if n := next.deliveredTo(claim.RoleImplementer); n != 1 {
		t.Fatalf("the implementer's topic was delivered %d asks after the deploy, want the queued one", n)
	}
	if c := next.claimOf(claim.RoleImplementer); c.UpdateTaskedAt == nil {
		t.Fatalf("the implementer records no ask after its queued ask was delivered, want it marked")
	}
	for range 3 {
		next.clock.advance(time.Minute)
		next.tick()
		next.runLane()
	}
	if n := next.deliveredTo(claim.RoleImplementer); n != 1 {
		t.Errorf("the implementer's topic was delivered %d asks, want one in all", n)
	}
	if n := next.askedOf(claim.RoleImplementer); n != 1 {
		t.Errorf("the implementer was asked %d times, want the one the earlier release queued", n)
	}
}

func (r *podUpdateRig) deliveredTo(role claim.Role) int {
	r.listener.mu.Lock()
	defer r.listener.mu.Unlock()
	n := 0
	for _, publish := range r.listener.delivered {
		if publish.topic == r.roleTopic(role) {
			n++
		}
	}
	return n
}

func (r *podUpdateRig) askedOf(role claim.Role) int {
	r.t.Helper()
	n := 0
	for _, ask := range r.asks() {
		if ask.Role == role {
			n++
		}
	}
	return n
}

func (r *podUpdateRig) dropAsks() {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, "delete from outbox where kind = $1", string(record.OutboxKindUpdateAsk)); err != nil {
		r.t.Fatalf("drop the queued asks: %v", err)
	}
}

func TestPodUpdateAskThatFoundNoHolderIsAskedAgainAndTheRoundEndsLongBeforeItsBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	clocks := rig.replacementClocks()
	rig.listener.setAbsent(rig.roleTopic(claim.RoleImplementer))

	rig.tick()
	rig.awaitAskQueued(claim.RoleImplementer, podUpdateRound)
	rig.awaitAskQueued(claim.RoleTester, podUpdateRound)
	rig.runLane()

	lost := loggedLines(t, rig.logs.String(), `"msg":"`+askNoHolderLine+`"`)
	if len(lost) == 0 {
		t.Fatalf("no line %q in\n%s\nwant the implementer's ask finished undelivered", askNoHolderLine, rig.logs.String())
	}
	for _, line := range lost {
		if line["role"] != string(claim.RoleImplementer) {
			t.Fatalf("line %q = %v, want it for the implementer's ask alone", askNoHolderLine, line)
		}
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateTaskedAt != nil {
		t.Fatalf("the implementer's ask reached no session, and its claim records it asked at %v; want it unasked, so a later sweep asks it again", c.UpdateTaskedAt)
	}
	if c := rig.claimOf(claim.RoleTester); c.UpdateTaskedAt == nil {
		t.Fatalf("the tester's ask was delivered, and its claim records no ask; want it marked")
	}

	rig.listener.setAbsent()
	rig.clock.advance(time.Minute)
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	for range 3 {
		rig.clock.advance(time.Minute)
		rig.tick()
		rig.runLane()
	}

	if n := rig.askedOf(claim.RoleImplementer); n != 2 {
		t.Errorf("the implementer was asked %d times, want twice: once lost, once delivered", n)
	}
	if n := rig.askedOf(claim.RoleTester); n != 1 {
		t.Errorf("the tester was asked %d times, want once: its first ask was delivered", n)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if n := rig.deliveredTo(role); n != 1 {
			t.Errorf("the %s's topic was delivered %d asks, want one", role, n)
		}
	}

	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.signal(claim.RoleTester, "")
	rig.awaitReplacement(1, "once both roles answered")
	at := clocks()
	if len(at) != 1 || !at[0].Before(podUpdateStart.Add(10*time.Minute)) {
		t.Fatalf("the pod was replaced at %v, want once, minutes after the round opened at %s and long before its bound at %s",
			at, podUpdateStart, podUpdateBound)
	}
	if ended := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(ended) != 1 || ended[0]["atTheBound"] != false {
		t.Fatalf("the round's end was logged %+v, want one line that no bound made", ended)
	}
}

func TestPodUpdateAskThatFoundNoHolderBeforeTheSweepMovedOnIsAskedAgain(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.listener.setAbsent(rig.roleTopic(claim.RoleImplementer))
	enqueue := rig.s.plan.enqueue
	rig.s.plan.enqueue = func(ctx context.Context, issue string, payloads ...record.OutboxPayload) (bool, error) {
		written, err := enqueue(ctx, issue, payloads...)
		if err != nil || !written {
			return written, err
		}
		for _, payload := range payloads {
			if _, ask := payload.(record.UpdateAsk); ask {
				rig.runLane()
				break
			}
		}
		return true, nil
	}

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if n := rig.askedOf(claim.RoleImplementer); n != 1 {
		t.Fatalf("the walk that opened the round asked the implementer %d times, want once", n)
	}
	if n := rig.deliveredTo(claim.RoleImplementer); n != 0 {
		t.Fatalf("the implementer's topic was delivered %d asks while no session held it, want none", n)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateTaskedAt != nil {
		t.Fatalf("the implementer's ask was lost before the sweep moved on, and its claim records it asked at %v; want it unasked", c.UpdateTaskedAt)
	}

	rig.listener.setAbsent()
	rig.clock.advance(time.Minute)
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	for range 3 {
		rig.clock.advance(time.Minute)
		rig.tick()
	}
	if n := rig.askedOf(claim.RoleImplementer); n != 2 {
		t.Errorf("the implementer was asked %d times, want twice: once lost, once delivered", n)
	}
	if n := rig.deliveredTo(claim.RoleImplementer); n != 1 {
		t.Errorf("the implementer's topic was delivered %d asks, want one", n)
	}
}

func TestPodUpdateAskNoHolderOfAnOlderRowLeavesOneDeliveredAskOfTheRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		unheld bool
	}{
		{name: "the older row finds no holder, and the newer row the session", unheld: true},
		{name: "both rows find the session", unheld: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitRound(claim.RoleImplementer, podUpdateRound)
			rig.dropAsks()
			text := supervise.UpdateTask(podUpdateRound, podUpdateDrift, podUpdateBound)
			for range 2 {
				if written, err := rig.s.plan.enqueue(rig.ctx, podUpdateIssue, record.UpdateAsk{
					Role: claim.RoleImplementer, Round: podUpdateRound, Pod: podUpdatePod, Text: text,
				}); err != nil || !written {
					t.Fatalf("queue a row of the round = %t, %v; want it written", written, err)
				}
			}
			rig.tick()
			rows := rig.rows(record.OutboxKindUpdateAsk)
			if len(rows) < 2 {
				t.Fatalf("the outbox holds %d asks, want the two queued rows", len(rows))
			}

			if tc.unheld {
				rig.listener.setAbsent(rig.roleTopic(claim.RoleImplementer))
			}
			rig.runAsk(rows[0])
			rig.listener.setAbsent()
			rig.runLane()
			rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
			for range 3 {
				rig.clock.advance(time.Minute)
				rig.tick()
				rig.runLane()
			}

			if n := rig.deliveredTo(claim.RoleImplementer); n != 1 {
				t.Fatalf("the implementer's topic was delivered %d asks of the round, want one", n)
			}
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateTaskedAt == nil {
				t.Fatalf("the implementer records no ask, want the delivered ask marked")
			}
			if n := rig.askedOf(claim.RoleImplementer); n != 2 {
				t.Errorf("the implementer was asked %d times, want the two queued rows alone: the sweep asks no claim an ask of the round reached or waits for", n)
			}
		})
	}
}

func TestPodUpdateAsksAClaimWhileAnotherClaimOfItsRoleHasAnAskQueued(t *testing.T) {
	t.Parallel()
	keyed := mustClaimToken(t, podUpdateIssue, claim.RoleImplementer)
	for _, tc := range []struct {
		name   string
		agent  claim.Role
		role   claim.Role
		queued claim.Token
		asked  int
	}{
		{name: "a row naming the keyed claim", role: claim.RoleTester, queued: keyed, asked: 1},
		{name: "a row naming no claim", role: claim.RoleTester, asked: 0},
		{name: "a row of the role the claim held when its ask was queued", agent: claim.RoleImplementer, role: claim.RoleImplementer, asked: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := readyWorker(claim.RoleTester)
			worker.agent = tc.agent
			rig := newPodUpdateRig(t, worker)
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitRound(claim.RoleTester, podUpdateRound)
			rig.dropAsks()
			text := supervise.UpdateTask(podUpdateRound, podUpdateDrift, podUpdateBound)
			if written, err := rig.s.plan.enqueue(rig.ctx, podUpdateIssue, record.UpdateAsk{
				Role: tc.role, Claim: tc.queued, Round: podUpdateRound, Pod: podUpdatePod, Text: text,
			}); err != nil || !written {
				t.Fatalf("queue the ask of the round = %t, %v; want it written", written, err)
			}
			own := rig.tokens[claim.RoleTester]
			ownAsks := func() int {
				n := 0
				for _, ask := range rig.asks() {
					if to, err := record.ClaimOrOwn(podUpdateProject, podUpdateIssue, ask.Role, ask.Claim); err == nil && to == own {
						n++
					}
				}
				return n
			}
			before := ownAsks()
			rig.tick()

			if n := ownAsks() - before; n != tc.asked {
				t.Fatalf("the sweep wrote %d asks of the round to the claim %s while an ask of the %s naming %q waited, want %d",
					n, own, tc.role, tc.queued, tc.asked)
			}
		})
	}
}

func TestPodUpdateAskWaitsWhileItsClaimsLockIsHeldAndIsDeliveredOnce(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	row := rig.awaitAskQueued(claim.RoleImplementer, podUpdateRound)
	rig.settleAll()

	inside, held := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	defer release()
	rig.rt.HoldResume(func() {
		rig.rt.HoldResume(nil)
		close(inside)
		<-held
	})
	m, _ := rig.sup.Machine(rig.tokens[claim.RoleImplementer])
	gone := supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *rig.claimOf(claim.RoleImplementer).Locator, Kind: runtime.Gone, Detail: "the process ended",
	}}
	go func() { _ = m.Handle(rig.worker(), gone) }()
	testwait.Receive(t, "the relaunch to reach its Resume", inside)

	ran := make(chan error, 1)
	go func() { ran <- rig.lane.execute(rig.worker(), row) }()
	err := testwait.Receive(t, "the ask's answer while its claim's machine is inside a Resume; a row that waits on the lock gives none", ran)
	if !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the ask over a held claim = %v, want a wait that keeps the row", err)
	}
	t.Logf("the row waits: %v", err)
	if n := rig.deliveredTo(claim.RoleImplementer); n != 0 {
		t.Fatalf("the ask was delivered %d times while the claim's lock was held, want none: the publish and its mark are one step under that lock", n)
	}
	if v := m.View(); v.UpdateTaskedAt != nil {
		t.Fatalf("the claim records an ask at %v while its lock was held, want none", v.UpdateTaskedAt)
	}

	release()
	rig.runAsk(row)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateTaskedAt == nil {
		t.Fatalf("the claim records no ask after the row's next attempt, want the delivered ask marked")
	}
	for range 3 {
		rig.clock.advance(time.Minute)
		rig.tick()
		rig.runLane()
	}
	if n := rig.deliveredTo(claim.RoleImplementer); n != 1 {
		t.Errorf("the implementer's topic was delivered %d asks, want one in all", n)
	}
	if n := rig.askedOf(claim.RoleImplementer); n != 1 {
		t.Errorf("the implementer was asked %d times, want once", n)
	}
}

type stoppingPublisher struct {
	outboxNotices
	cancel context.CancelFunc
}

func (p stoppingPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	holder, err := p.outboxNotices.Publish(ctx, topic, message, payload, key)
	p.cancel()
	return holder, err
}

func (p stoppingPublisher) PublishKept(ctx context.Context, topic, message string, payload any, key string) (bool, string, error) {
	kept, holder, err := p.outboxNotices.PublishKept(ctx, topic, message, payload, key)
	p.cancel()
	return kept, holder, err
}

func TestPodUpdateAskDeliveredAsTheDaemonStopsIsStillMarked(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	row := rig.awaitAskQueued(claim.RoleImplementer, podUpdateRound)
	rig.settleAll()

	stopping, stop := context.WithCancel(rig.ctx)
	defer stop()
	rig.lane.notices = stoppingPublisher{outboxNotices: rig.listener, cancel: stop}
	testwait.Eventually(t, "the ask delivered as the daemon stopped to finish", func() bool {
		err := rig.lane.execute(stopping, row)
		if errors.Is(err, supervise.ErrMachineBusy) {
			return false
		}
		if err != nil {
			t.Fatalf("the ask delivered as the daemon stopped = %v, want the row finished", err)
		}
		return true
	})
	if n := rig.deliveredTo(claim.RoleImplementer); n != 1 {
		t.Fatalf("the implementer's topic was delivered %d asks, want one", n)
	}
	var marked *time.Time
	if err := rig.pool.QueryRow(rig.ctx, "select update_tasked_at from claims where token = $1",
		string(rig.tokens[claim.RoleImplementer])).Scan(&marked); err != nil {
		t.Fatalf("read the implementer's stored claim: %v", err)
	}
	if marked == nil {
		t.Fatal("the ask reached the implementer as the daemon stopped, and the stored claim records no mark; want it marked, so the next boot does not ask again")
	}
}

func TestPodUpdateAskReachesNoRoleThatAnsweredBeforeItsPublish(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		answerFirst bool
		want        int
	}{
		{name: "the answer, then the ask", answerFirst: true, want: 0},
		{name: "the ask, then the answer", answerFirst: false, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			rig.drifts(podUpdateDrift)
			rig.tick()
			row := rig.awaitAskQueued(claim.RoleImplementer, podUpdateRound)
			if tc.answerFirst {
				rig.signal(claim.RoleImplementer, "a1b2c3d")
			}
			rig.runAsk(row)
			if !tc.answerFirst {
				rig.signal(claim.RoleImplementer, "a1b2c3d")
			}
			if n := rig.deliveredTo(claim.RoleImplementer); n != tc.want {
				t.Fatalf("the implementer's topic was delivered %d asks of the round, want %d", n, tc.want)
			}
			lines := loggedLines(t, rig.logs.String(), `"msg":"`+askAnsweredLine+`"`)
			if tc.want == 1 && len(lines) != 0 {
				t.Fatalf("lines %q = %v, want none: the ask reached the role before it answered", askAnsweredLine, lines)
			}
			if tc.want == 0 && (len(lines) != 1 || lines[0]["level"] != "INFO" || lines[0]["row"] != float64(row.ID) || lines[0]["round"] != podUpdateRound) {
				t.Fatalf("lines %q = %v, want one Info line naming row %d and round %s", askAnsweredLine, lines, row.ID, podUpdateRound)
			}
		})
	}
}
