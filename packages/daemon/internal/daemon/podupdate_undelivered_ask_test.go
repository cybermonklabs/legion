package daemon

// An update round's ask counts once it was given (dispatch://INFRA-4109 R4, dispatch://INFRA-4131
// R4, verification's c-undelivered-ask-asked-again). The sweep enqueues the ask and marks nothing;
// the outbox's row publishes it through the notice core under the claim's own lock and marks the
// claim asked when a session took the publish or Envoy kept it for the role's next session (updateAsk,
// supervise's Machine.PublishUpdateAsk). Restated for the notice core (dispatch://INFRA-6532 L19):
// before it, an ask that found no live holder on the role's topic was lost and left the claim
// unasked, so a later sweep asked again. Under the core no ask is lost: Envoy keeps it, the claim is
// marked, and the role's next session reads it, so a role reads one ask of the round whatever other
// row of the round runs before or after it, and the round ends once it answers, long before its bound.
//
// These cases drive the pod-update rig of podupdate_test.go, whose role-message lane runs each ask
// row the sweep wrote through the outbox's own executor, against a listener that keeps a publish to
// a topic no live session holds as the real one does (holderPublisher, notice_routing_test.go).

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

// updateAskCutover is the migration that clears the ask mark an earlier release wrote when it
// queued an ask still queued at the deploy (store's 20261117200337).
const updateAskCutover = 20261117200337

// migrate runs the embedded migration of version over the rig's database again, as the deploy's
// Migrate runs it once over a database the earlier release left. The rig's database was built
// from every embedded migration before any claim was seeded, so this is the one run that finds
// the state the migration is for.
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

// A deploy stops the earlier release with an ask it queued, and marked asked at the enqueue, still
// in the outbox. This release reads the mark as an ask that reached a session, so its row would
// publish nothing. The cutover migration clears that mark, so after the deploy the row publishes
// the ask, which reaches the session and marks the claim, and no sweep asks again: the role reads
// the ask once.
//
// The negative control is the same deploy without the migration: the row finds the earlier
// release's mark and publishes nothing, so the role is never asked and the round waits for its
// bound. It is run by leaving the migrate call out.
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

// deliveredTo is how many asks the rig's listener delivered to role's topic.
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

// askedOf is how many update-ask rows the sweep has written for role, finished or not.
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

// A round opens over two ready roles. The implementer's fresh session has not claimed its topic
// yet, so Envoy keeps its first ask for that session; the tester's first ask is delivered. Each ask
// is given: each claim is marked asked, and no sweep asks either again. Once the implementer's
// session holds the topic, Envoy hands it the kept ask. Each role then answers, and the pod is
// replaced minutes after the round opened, long before its thirty-minute bound and with no bound
// named on the replacement's line.
//
// Restated for the notice core: before it, the ask that found no holder ended undelivered and left
// the implementer unasked, so a later sweep asked again and the implementer was asked twice. Under
// the core the ask is kept, so the implementer is asked once and reads that ask.
//
// The negative control is the rule of main before INFRA-4109 R4, BET-1291's planner and BET-690's
// reviewer on 2026-11-17: the sweep marked the claim asked when it enqueued the ask, the row that
// found no holder finished with nothing kept, and nothing reached the role, so the round waited
// for its bound.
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
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		if c := rig.claimOf(role); c.UpdateTaskedAt == nil {
			t.Fatalf("the %s's ask was given, and its claim records no ask; want it marked", role)
		}
	}
	if n := rig.deliveredTo(claim.RoleImplementer); n != 0 {
		t.Fatalf("the implementer's topic was delivered %d asks while no session held it, want none: Envoy keeps it", n)
	}

	// The implementer's session now holds its topic, as a ready session does inside its first
	// turn or at the first-turn bound (supervise.SaidReady), and Envoy hands it the kept ask.
	rig.listener.setAbsent()
	rig.handKept(claim.RoleImplementer)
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

// The row can run as soon as the enqueue commits, before the sweep takes its next step. Here the
// lane runs it inside the enqueue itself, and the role's topic has no holder: Envoy keeps the ask
// for the role's next session, and the row marks the claim under its lock, so nothing the sweep
// does after the enqueue asks it again. Once the session holds the topic, Envoy hands it the ask.
//
// Restated for the notice core: before it, the ask was lost there, the claim stayed unasked, and
// the next sweep asked again. The negative control is a mark made after the enqueue, which is where
// the sweep made it on main: the lost row finished, the sweep's mark stood, and nothing reached the
// role.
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
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateTaskedAt == nil {
		t.Fatalf("Envoy kept the implementer's ask before the sweep moved on, and its claim records no ask; want it marked")
	}

	rig.listener.setAbsent()
	rig.handKept(claim.RoleImplementer)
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

// Two rows of one round for one claim: an older row and a newer one, both queued before the
// sweep asks — what a daemon before this change could leave, a row whose mark the store refused
// beside the row the next sweep wrote for the same claim. Whichever order they meet a holder in,
// the role reads one ask: the row that gives it (a session takes it, or Envoy keeps it for the
// role's next session) marks the claim under its lock, and the other finds the mark and publishes
// nothing. The sweep asks no claim while an ask of it waits in the outbox, and none once an ask of
// it was given.
//
// Restated for the notice core: before it, an older row that found no holder was lost, and the
// newer row's delivery was the one ask; under the core the older row's ask is kept and is the one.
//
// The negative control is 74ab1cd3's take-back: the older row that found no holder cleared the
// mark the sweep had made for the newer row, the newer row's delivery left the claim unmarked,
// and the next sweep asked the session again. On main, with no take-back, every queued row
// publishes, and a session the first row reached is asked by the second as well.
func TestPodUpdateAskNoHolderOfAnOlderRowLeavesOneDeliveredAskOfTheRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// unheld is whether the older row runs while the role's topic has no holder.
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

			if tc.unheld {
				rig.listener.setAbsent(rig.roleTopic(claim.RoleImplementer))
			}
			rig.runAsk(rows[0])
			if tc.unheld {
				// Try the duplicate before the first row has received a take. Declining
				// the new row must not make the first row finish on storage alone.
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

// Two claims of one issue can hold one role: the agent implementer's claim on the tester's step,
// beside the tester's own claim of an earlier version of the plan. An ask of the round still
// queued for the one is no ask of the other, so the sweep asks the tester's own claim while the
// keyed claim's ask, which names that claim (record.UpdateAsk.Claim), waits in the outbox (store's
// QueuedUpdateAsks, read by the claim each row is for). A row that names no claim, as the sweep
// writes the tester's own claim's and as the release before wrote every row, is that claim's own
// ask, so the sweep asks the tester's own claim nothing more while it waits.
//
// A row is read by the role it was queued for, never by the role its claim holds now. The
// implementer's own claim took the tester's role after its ask was queued, so that row names no
// claim and the implementer's role, and the outbox delivers it to that claim (record.ClaimOrOwn
// with the row's role): the sweep asks the claim nothing more while it waits. Read by the claim's
// role now, the row would be the tester's own claim's, and each sweep would queue this claim
// another ask.
func TestPodUpdateAsksAClaimWhileAnotherClaimOfItsRoleHasAnAskQueued(t *testing.T) {
	t.Parallel()
	keyed := mustClaimToken(t, podUpdateIssue, claim.RoleImplementer)
	for _, tc := range []struct {
		name string
		// agent is the role whose own token the asked claim holds, the tester's where it is "". The
		// claim holds the tester's role in every case.
		agent claim.Role
		// role is the role the row already queued is for, and queued the claim it names, "" for
		// that role's own claim.
		role   claim.Role
		queued claim.Token
		// asked is how many asks the sweep writes the asked claim.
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

// The ask is published and marked under the claim's own lock, and that lock is taken without
// waiting (supervise's Machine.PublishUpdateAsk). An issue's role-message lane runs one row at a
// time (record.LaneKey), and a Sandbox relaunch holds a claim's lock for minutes while the runtime
// waits out its pod, so a row that waited for that lock would hold every hook prompt, merge
// forward's message and ask of that issue behind one relaunch. Here the claim's machine is held
// inside a Resume: the row returns a wait at once, having published nothing and marked nothing,
// and the row's next attempt once the relaunch is over publishes the ask, which is delivered once
// in all.
//
// The negative control is a row that takes the lock with waiting: the run below does not return
// while the relaunch is held inside its Resume, and the wait for its answer gives up by name at the
// test binary's deadline (testwait.Receive). On 74ab1cd3, which published with no lock held, the
// row publishes while the relaunch holds the claim.
func TestPodUpdateAskWaitsWhileItsClaimsLockIsHeldAndIsDeliveredOnce(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	row := rig.awaitAskQueued(claim.RoleImplementer, podUpdateRound)
	rig.settleAll()

	// The implementer's machine is held inside a Resume: it holds its own lock for the whole
	// call, as a relaunch into a pod being built does.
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

// stoppingPublisher delivers through the listener and then cancels the context its row runs
// under, as a daemon stop does while a row is in its publish. Its role read is the wrapped
// listener's, and cancels nothing.
type stoppingPublisher struct {
	outboxNotices
	cancel context.CancelFunc
}

func (p stoppingPublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (string, error) {
	holder, err := p.outboxNotices.Publish(ctx, topic, message, payload, key)
	p.cancel()
	return holder, err
}

func (p stoppingPublisher) PublishKeptNotice(ctx context.Context, topic, message string, payload any, key string, keepFor time.Duration) (notify.Delivery, error) {
	delivery, err := p.outboxNotices.PublishKeptNotice(ctx, topic, message, payload, key, keepFor)
	p.cancel()
	return delivery, err
}

// A daemon stop that cancels the lane while its row is in a delivered publish still leaves the
// mark written: the mark's write runs under context.WithoutCancel, bounded by the claim-write
// deadline (supervise's Machine.PublishUpdateAsk), as the outbox's own settle takes a fresh
// context. Otherwise every ordinary stop after a delivered publish would leave the stored claim
// unmarked, and the next boot would ask the role again. The negative control is dc009ea4, which
// wrote the mark under the lane's context: the store refused the write as cancelled, and the
// stored claim held no mark.
//
// Before the notice core, the row finished at the publish. Under it, a delivered ask is held until
// Envoy's receipt that a session took it, so the run answers either the stop or that wait, and the
// row runs again at the next boot, where the machine finds the mark and publishes nothing new.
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
	// The machine may be busy before the publish. Once the publisher stops the daemon, the
	// publish can be stored without a take receipt having reached the runner.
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

// An ask of a round reaches a role's agent only while its claim holds no answer of that round,
// read under the claim's own lock where the ask is published (supervise's
// Machine.PublishUpdateAsk). The sweep reads the claims before the ask is published, so a role
// that answers in between is told nothing, and the row ends on its own line (askAnsweredLine). A
// role asked first and answering after is told once, and that line is not written.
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
