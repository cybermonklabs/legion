package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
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

func TestPodUpdateAskThatFoundNoHolderIsKeptAndTheRoundEndsLongBeforeItsBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	clocks := rig.replacementClocks()
	rig.listener.setAbsent(rig.roleTopic(claim.RoleImplementer))

	rig.tick()
	rig.awaitAskQueued(claim.RoleImplementer, podUpdateRound)
	rig.awaitAskQueued(claim.RoleTester, podUpdateRound)
	rig.runLane()
	if rig.claimOf(claim.RoleImplementer).UpdateTaskedAt != nil || rig.claimOf(claim.RoleTester).UpdateTaskedAt == nil {
		t.Fatal("before the kept ask is taken, only the tester should be marked")
	}
	if n := rig.deliveredTo(claim.RoleImplementer); n != 0 {
		t.Fatalf("the implementer's topic was delivered %d asks while no session held it, want none: Envoy keeps it", n)
	}

	rig.listener.setAbsent()
	rig.handKept(claim.RoleImplementer)
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	for range 3 {
		rig.clock.advance(time.Minute)
		rig.tick()
		rig.runLane()
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if n := rig.askedOf(role); n != 1 {
			t.Errorf("the %s was asked %d times, want once: its ask was given", role, n)
		}
		if n := rig.askCopiesTo(role); n != 1 {
			t.Errorf("the %s's topic holds %d asks, want one", role, n)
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

func TestPodUpdateAskThatFoundNoHolderBeforeTheSweepMovedOnIsKeptForItsSession(t *testing.T) {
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
	rig.tick()
	if n := rig.askedOf(claim.RoleImplementer); n != 1 {
		t.Fatalf("the sweep after the round recorded itself asked the implementer %d times, want once", n)
	}
	if n, copies := rig.deliveredTo(claim.RoleImplementer), rig.askCopiesTo(claim.RoleImplementer); n != 0 || copies != 1 {
		t.Fatalf("the implementer's topic was delivered %d asks and holds %d while no session held it, want none delivered and the one kept", n, copies)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateTaskedAt != nil {
		t.Fatalf("Envoy kept the ask before the sweep moved on; want no take mark, got %v", c.UpdateTaskedAt)
	}

	rig.listener.setAbsent()
	rig.handKept(claim.RoleImplementer)
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	for range 3 {
		rig.clock.advance(time.Minute)
		rig.tick()
	}
	if n := rig.askedOf(claim.RoleImplementer); n != 1 {
		t.Errorf("the implementer was asked %d times, want once: its ask was kept and given", n)
	}
	if n := rig.askCopiesTo(claim.RoleImplementer); n != 1 {
		t.Errorf("the implementer's topic holds %d asks, want one", n)
	}
}

func TestPodUpdateAskNoHolderOfAnOlderRowLeavesOneDeliveredAskOfTheRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string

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
			for _, row := range rows[:2] {
				if want := rowCreatedAt(t, rig.pool, row.ID); !row.CreatedAt.Equal(want) {
					t.Fatalf("ask %d is dated %v in the rig, want its stored time %v", row.ID, row.CreatedAt, want)
				}
			}

			if tc.unheld {
				rig.listener.setAbsent(rig.roleTopic(claim.RoleImplementer))
			}
			rig.runAsk(rows[0])
			if tc.unheld {
				rig.runAsk(rows[1])
				left := rig.rows(record.OutboxKindUpdateAsk)
				if len(left) != 1 || left[0].ID != rows[0].ID {
					t.Fatalf("rows before Envoy's take = %+v, want only the originally kept row %d", left, rows[0].ID)
				}
			}
			rig.listener.setAbsent()
			rig.handKept(claim.RoleImplementer)
			rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
			for range 3 {
				rig.clock.advance(time.Minute)
				rig.tick()
				rig.runLane()
			}

			if n := rig.askCopiesTo(claim.RoleImplementer); n != 1 {
				t.Fatalf("the implementer's topic holds %d asks of the round, want one", n)
			}
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateTaskedAt == nil {
				t.Fatalf("the implementer records no ask, want the given ask marked")
			}
			if n := rig.askedOf(claim.RoleImplementer); n != 2 {
				t.Errorf("the implementer was asked %d times, want the two queued rows alone: the sweep asks no claim an ask of the round was given or waits for", n)
			}
		})
	}
}

func TestPodUpdateAsksAClaimWhileAnotherClaimOfItsRoleHasAnAskQueued(t *testing.T) {
	t.Parallel()
	keyed := mustClaimToken(t, podUpdateIssue, claim.RoleImplementer)
	for _, tc := range []struct {
		name string

		agent claim.Role

		role   claim.Role
		queued claim.Token

		asked int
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

func (p stoppingPublisher) PublishKeptNotice(ctx context.Context, topic, message string, payload any, key string, window notify.NoticeWindow) (notify.Delivery, error) {
	delivery, err := p.outboxNotices.PublishKeptNotice(ctx, topic, message, payload, key, window)
	p.cancel()
	return delivery, err
}

func TestPodUpdateAskStoredAsTheDaemonStopsWaitsForATakeAfterRestart(t *testing.T) {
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
	testwait.Eventually(t, "the ask to reach Envoy as the daemon stops", func() bool {
		err := rig.lane.execute(stopping, row)
		if errors.Is(err, supervise.ErrMachineBusy) || stopping.Err() == nil && errors.Is(err, wait.ErrWaiting) {
			return false
		}
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the ask answered %v; want the stop or the wait for Envoy's receipt", err)
		}
		return stopping.Err() != nil
	})
	if n := rig.deliveredTo(claim.RoleImplementer); n != 1 {
		t.Fatalf("the implementer's topic stored %d asks, want one", n)
	}
	var marked *time.Time
	if err := rig.pool.QueryRow(rig.ctx, "select update_tasked_at from claims where token = $1",
		string(rig.tokens[claim.RoleImplementer])).Scan(&marked); err != nil {
		t.Fatalf("read the implementer's stored claim: %v", err)
	}
	if marked != nil {
		t.Fatalf("the stored claim gained mark %v on a publish without a take", marked)
	}
	next := rig.restart()
	reportTakingSession(t, next.lane, deliveredBy(next.listener)[0], "ses-implementer")
	next.runLane()
	next.awaitAsked(claim.RoleImplementer, podUpdateRound)
	if n := next.deliveredTo(claim.RoleImplementer); n != 1 {
		t.Fatalf("the same ask was published %d times across the restart, want one", n)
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
