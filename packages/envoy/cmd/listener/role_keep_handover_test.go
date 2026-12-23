package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keptHandover is one forward a drain of a kept lane made: the session it reached, the dedupe
// key it carried and the Nats-Msg-Id it went under, which is what keeps one message to one
// stored copy per holder however often it is forwarded (bus.ForwardMsgID, roleForward.msgID).
type keptHandover struct {
	holder string
	key    string
	msgID  string
}

// keptLaneUnderClaim is one listener's kept lane under test: the harness's stores, a delivery
// config whose role forwards the test stands in for, and the /v1/roles/set route over them. A
// drain is started in one of the ways production starts one - by a claim through that route, by a
// keep (keepForNextHolder) or by the sweep (sweepKeptRoleLanes) - rather than by calling the drain
// itself, since what these tests are about is what happens after one walk of the lane ends. A test
// that drives the handover's pauses (clock) or sets its walk's bounds (keptDrainMax) sets them on
// deps.delivery before the claim, since the claim route hands its handover a copy of it.
type keptLaneUnderClaim struct {
	harness listenerDeliveryHarness
	deps    *listenerDeps

	mu     sync.Mutex
	handed []keptHandover
	// forwards carries each forward as it is made, so a test waits for the copies it expects
	// rather than for a drain whose rounds it cannot see.
	forwards chan keptHandover
}

// newKeptLaneUnderClaim builds the lane over harness. forward stands in for the holder: it is
// called with the number of the forward being attempted, counting from 1, the session it is
// addressed to and the envelope, and a forward it fails is one the drain could not make.
//
// A forward it does not fail is published on the holder's agent subject, through the harness's
// own client and under the Nats-Msg-Id this records, before it is recorded: that is what the
// real forward does (startRoleForward), and a test about what the holder's host is handed - the
// comment under one key, and under which - can read it nowhere else, the recorded handover
// saying only what the drain meant to send. No holder is waited for, the stand-in being the
// holder here and no session answering a forward at all, so the publish costs the drain one
// round trip to the stream and nothing more; the stream collapses two forwards of one message
// to one holder, as it does in production, since they carry one id.
func newKeptLaneUnderClaim(t *testing.T, harness listenerDeliveryHarness, forward func(attempt int, holder string, item contracts.Envelope) error) *keptLaneUnderClaim {
	t.Helper()
	lane := &keptLaneUnderClaim{harness: harness, forwards: make(chan keptHandover, 64)}
	var attempts atomic.Int32
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(subject string, item contracts.Envelope, msgID string, _ time.Duration) error {
		holder := strings.TrimPrefix(subject, contracts.AgentTopicPrefix)
		if err := forward(int(attempts.Add(1)), holder, item); err != nil {
			return err
		}
		body, err := json.Marshal(item)
		if err != nil {
			return fmt.Errorf("marshal the forward to %s: %w", holder, err)
		}
		if err := harness.client.Conn.PublishMsg(&natsgo.Msg{
			Subject: subject, Data: body, Header: natsgo.Header{natsgo.MsgIdHdr: []string{msgID}},
		}); err != nil {
			return fmt.Errorf("publish the forward to %s: %w", holder, err)
		}
		handed := keptHandover{holder: holder, key: item.DedupeKey, msgID: msgID}
		lane.mu.Lock()
		lane.handed = append(lane.handed, handed)
		lane.mu.Unlock()
		lane.forwards <- handed
		return nil
	})
	lane.deps = holdRouteBounds(&listenerDeps{
		client:    harness.client,
		registry:  harness.registry,
		sessions:  harness.sessions,
		delivery:  &cfg,
		confirmed: newConfirmedRecord(t),
	})
	return lane
}

// keep stores count copies on role's kept lane, as the listener's own give-up paths store one
// (keepRoleMessage), and returns the dedupe keys a drain forwards them under, in the order they
// were kept.
func (l *keptLaneUnderClaim) keep(t *testing.T, role, prefix string, count int) []string {
	t.Helper()
	keys := make([]string, 0, count)
	for index := range count {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("%s-%02d", prefix, index))
		if _, err := keepRoleMessage(l.harness.config, role, item, bus.Keep{}); err != nil {
			t.Fatalf("keep copy %d; the listener log says why:\n%s", index, l.harness.logs.String())
		}
		keys = append(keys, roleForwardDedupePrefix+item.DedupeKey)
	}
	return keys
}

// deliver hands item to the role lane as a core message, the way a client publishes a role topic
// straight onto NATS. It is this lane's own delivery configuration rather than the harness's,
// because the keep the lane makes for a role with no live holder hands that lane over in a
// goroutine of its own (keepForNextHolder): that handover resolves whoever holds the role by
// the time it runs, so it must forward through the stand-in this rig records, and not through
// the harness's own forward to a session nothing stands in for.
func (l *keptLaneUnderClaim) deliver(t *testing.T, item contracts.Envelope) {
	t.Helper()
	coreNATSDeliveryHandler(*l.deps.delivery)(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
}

// register registers sessionID as the live self-subscribed session a drain forwards to.
func (l *keptLaneUnderClaim) register(t *testing.T, sessionID string) {
	t.Helper()
	if err := l.harness.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
}

// claim takes role for sessionID through POST /v1/roles/set, the route a session claims a role
// through and the one that hands the claimant the role's kept lane.
func (l *keptLaneUnderClaim) claim(t *testing.T, sessionID, role string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	roleSetHandler(l.deps, "test-machine", logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/roles/set",
		strings.NewReader(`{"session_id":"`+sessionID+`","role":"`+role+`"}`)))
	if recorder.Code != http.StatusOK {
		t.Fatalf("claim of %s for %s: status %d, body %s", role, sessionID, recorder.Code, recorder.Body.String())
	}
}

// await collects the next count forwards, each through the shared wait, which fails naming how
// many had arrived; the harness prints the listener's log for a test that failed.
func (l *keptLaneUnderClaim) await(t *testing.T, count int) []keptHandover {
	t.Helper()
	collected := make([]keptHandover, 0, count)
	for len(collected) < count {
		collected = append(collected, testwait.Receive(t,
			fmt.Sprintf("forward %d of the %d copies the drain hands over, after %+v", len(collected)+1, count, collected), l.forwards))
	}
	return collected
}

// awaitHandoverPause waits until the handover under test has armed its pause of pause on clk, the
// clock of its configuration (handOverKeptRole waits each pause with cfg.clk().Sleep), a pause
// begun at clk's present. Use it only when no read can arm a bound of the same duration, or after
// the test has seen the work the pause follows. Claim pauses use endedOrClaimPaused because
// discovery arms roleKeepDrainWindow, which is as long as bus.KeptRoleClaimWindow.
func awaitHandoverPause(t *testing.T, clk *clocktest.Fake, pause time.Duration) {
	t.Helper()
	clk.AwaitArmedAt(t, fmt.Sprintf("the handover's pause of %s before its next walk", pause), clk.Now().Add(pause))
}

// passHandoverPause waits until the handover under test has armed its pause of pause on clk
// (awaitHandoverPause), then moves clk to that pause's end, so the handover walks the lane again.
func passHandoverPause(t *testing.T, clk *clocktest.Fake, pause time.Duration) {
	t.Helper()
	awaitHandoverPause(t, clk, pause)
	clk.Advance(pause)
}

// startDrain starts a handover of role's kept lane (drainKeptRole) on cfg under ctx, with now as
// the walk's clock (the clock a copy's hour and another walk's claim are judged on), on a goroutine
// of its own, and returns the channel its error comes on once it has returned.
func startDrain(ctx context.Context, cfg listenerDeliveryHandlerConfig, role string, now func() time.Time) <-chan error {
	ended := make(chan error, 1)
	go func() { ended <- drainKeptRole(ctx, cfg, role, now) }()
	return ended
}

// handoverEnd is what endedOrPaused found: the handover returned with err, or it is waiting in
// the pause it armed (paused), and the deadlines armed on its clock at that reading.
type handoverEnd struct {
	paused bool
	err    error
	armed  []time.Time
}

// endedOrPaused waits until the handover whose error comes on ended has returned, or has armed
// its pause of pause on clk (awaitHandoverPause), whichever it does, and reports which. No pause
// on clk ends until the test moves clk, so a handover that returned took no pause; and pause is
// not a bound a read can arm at the same moment. Use endedOrClaimPaused for a claim pause when
// the handover discovers lanes. A handover found paused is still waiting in that pause.
func endedOrPaused(t *testing.T, clk *clocktest.Fake, pause time.Duration, ended <-chan error) handoverEnd {
	t.Helper()
	if pause == roleHolderReadTimeout {
		t.Fatalf("endedOrPaused cannot tell a pause of %s from a read bounded by roleHolderReadTimeout", pause)
	}
	at := clk.Now().Add(pause)
	return testwait.Until(t, fmt.Sprintf("the handover to end or to arm its pause of %s", pause), func() (handoverEnd, bool) {
		select {
		case err := <-ended:
			return handoverEnd{err: err}, true
		default:
		}
		armed := clk.Armed()
		return handoverEnd{paused: slices.Contains(armed, at), armed: armed}, slices.Contains(armed, at)
	})
}

// claimPauseClock signals a Sleep for a busy claim, not a read with the same timeout.
type claimPauseClock struct {
	*clocktest.Fake
	paused chan struct{}
}

func newClaimPauseClock() *claimPauseClock {
	return &claimPauseClock{Fake: clocktest.New(time.Now()), paused: make(chan struct{})}
}

func (c *claimPauseClock) Sleep(ctx context.Context, pause time.Duration) error {
	if pause != bus.KeptRoleClaimWindow {
		return c.Fake.Sleep(ctx, pause)
	}
	select {
	case c.paused <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	return c.Fake.Sleep(ctx, pause)
}

// endedOrClaimPaused is for a test that cancels the handover once it starts its busy-claim
// pause. The clock signals entry into Sleep, before arming its timer.
func endedOrClaimPaused(t *testing.T, clk *claimPauseClock, ended <-chan error) handoverEnd {
	t.Helper()
	return testwait.Until(t, "the handover to end or begin its busy-claim pause", func() (handoverEnd, bool) {
		select {
		case err := <-ended:
			return handoverEnd{err: err}, true
		case <-clk.paused:
			return handoverEnd{paused: true}, true
		default:
			return handoverEnd{}, false
		}
	})
}

// keys is the dedupe key of each forward made so far, in order.
func (l *keptLaneUnderClaim) keys() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	keys := make([]string, 0, len(l.handed))
	for _, handed := range l.handed {
		keys = append(keys, handed.key)
	}
	return keys
}

// A role's kept lane is handed over whole, from the one claim that started it. One walk of the
// lane forwards at most the configuration's drain bound of copies (keptDrainBound,
// roleKeepDrainMax in the listener), and nothing starts another drain while the holder stays live:
// a keep happens only while a role has no live holder, a live holder claims no second time, and a
// heartbeat of a holder that was live already starts no handover, since only the registration that
// makes a holder live again (subscribeHandler) and the claim route's refresh of a claimant that
// was not live (roleSetHandler) start one. A lane of more copies than one walk forwards therefore
// used to strand every copy past the walk's last until it aged out unread, with every sender
// answered 202 kept. The walk here forwards a few copies (keptDrainMax), so a lane one walk's
// budget and five longer is ten copies rather than roleKeepDrainMax and five.
func TestOneClaimHandsOverAKeptLaneLongerThanOneWalkOfIt(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-handover-budget"
		holder = "ses_kept_handover_budget"
		walk   = 5
		copies = walk + 5
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	lane.deps.delivery.keptDrainMax = walk
	keys := lane.keep(t, role, "kept-handover-budget", copies)
	lane.register(t, holder)

	lane.claim(t, holder, role)
	handed := lane.await(t, copies)

	for _, forwarded := range handed {
		if forwarded.holder != holder {
			t.Fatalf("a copy under %s reached %s, want the role's one holder %s", forwarded.key, forwarded.holder, holder)
		}
	}
	if forwarded := lane.keys(); !slices.Equal(forwarded, keys) {
		t.Fatalf("the claim handed over %v, want every kept copy once and in the order it was kept: %v", forwarded, keys)
	}
}

// A copy whose forward failed is left on the lane for the role's next drain, and while the role's
// holder stays live nothing but the sweep starts one: no claim follows a holder that already holds
// the role, no keep follows a role that has one, and a heartbeat of a holder that was live already
// starts none (subscribeHandler). The handover walks the lane again itself, after a back-off, so
// the copy reaches the holder its sender was told it was kept for. The back-off is waited on the
// handover's clock, which the test moves past it once the handover has armed it.
func TestAKeptCopyWhoseForwardFailedReachesTheHolderWithNoSecondClaim(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-handover-retry"
		holder = "ses_kept_handover_retry"
	)
	failed := make(chan int, 1)
	lane := newKeptLaneUnderClaim(t, harness, func(attempt int, _ string, _ contracts.Envelope) error {
		if attempt == 1 {
			failed <- attempt
			return fmt.Errorf("the forward this listener's first walk of the lane ended on")
		}
		return nil
	})
	clk := clocktest.New(time.Now())
	lane.deps.delivery.clock = clk
	keys := lane.keep(t, role, "kept-handover-retry", 1)
	lane.register(t, holder)

	lane.claim(t, holder, role)
	testwait.Receive(t, "the first walk's forward, which fails", failed)
	passHandoverPause(t, clk, roleKeepDrainRetryPause)
	handed := lane.await(t, 1)

	if handed[0].holder != holder || handed[0].key != keys[0] {
		t.Fatalf("the copy that reached a holder is %+v, want %s to %s", handed[0], keys[0], holder)
	}
}

// A drain forwards to the session it was started for, so a role that changes holder under it
// would have the rest of its lane forwarded to a session that no longer holds it - the two-holder
// case the kept lane exists to avoid. The drain reads the role's claim record before each copy
// instead, leaves the lane when the record no longer names its own session, and the handover walks
// it again for the holder it finds then.
func TestADrainStopsWhenTheRoleChangesHolderUnderIt(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role    = "kept-handover-moved"
		first   = "ses_kept_handover_first"
		second  = "ses_kept_handover_second"
		copies  = 4
		changed = 2
	)
	lane := newKeptLaneUnderClaim(t, harness, func(attempt int, _ string, _ contracts.Envelope) error {
		if attempt == changed {
			// The role moves to its second holder exactly here, with half the lane still on it:
			// a claim another listener took, which this listener's drain reads but did not make.
			if _, _, err := harness.registry.SetRole(second, "test-machine", role, false); err != nil {
				t.Errorf("claim %s for %s: %v", role, second, err)
			}
		}
		return nil
	})
	keys := lane.keep(t, role, "kept-handover-moved", copies)
	lane.register(t, first)
	lane.register(t, second)

	lane.claim(t, first, role)
	handed := lane.await(t, copies)

	for index, forwarded := range handed {
		want := first
		if index >= changed {
			want = second
		}
		if forwarded.holder != want || forwarded.key != keys[index] {
			t.Fatalf("copy %d is %+v, want %s to %s: the copies kept after the role changed holder are the new holder's",
				index, forwarded, keys[index], want)
		}
	}
}

// A lane of copies past roleKeepWindow is walked through rather than given up on. A walk that only
// drops or passes copies over forwards nothing, and a handover that read such walks as idle gave
// the lane up after roleKeepDrainIdleRounds of them: a role left unheld for long enough gathers
// more expired copies than those walks read, and every copy behind them - each with a sender
// answered 202 kept and a live holder waiting - was stranded until it expired too. A walk that
// moved the role's cursor made progress, so the handover goes on to the copies behind them. Each
// walk here reads a few copies (keptScanMax), so more expired copies than its idle walks read is
// a few dozen rather than roleKeepScanMax for each walk.
func TestAHandoverWalksPastMoreExpiredCopiesThanItsIdleWalksAllow(t *testing.T) {
	t.Parallel()
	walkPastExpiredCopies(t, "kept-handover-expired", false)
}

// The same lane, where one copy is judged twice: the first copy names a sender session, so its
// expiry ends with a dead letter, and the dead letter's first publish fails. That walk ends with
// the copy's claim left, and the walk after the handover's pause takes the claim over and judges
// the copy again, as a walk whose window ends inside a copy's writes, or whose write a lost
// connection cut, does. A copy judged past the keep window is past it on any later judgement, so
// the same copies are forwarded. The row wants the dead letter published twice, which only a
// second judgement of the copy does, so it cannot pass without one.
//
// The control is a walk clock that counts its own reads and answers each read by its place in the
// count rather than by the copy's age: the second judgement and the read of the claim's age move
// the count, the last expired copies are judged fresh and forwarded, and the row fails at its
// check of the forwards.
func TestAHandoverWalksPastExpiredCopiesThoughOneIsJudgedTwice(t *testing.T) {
	t.Parallel()
	walkPastExpiredCopies(t, "kept-handover-expired-rejudged", true)
}

// walkPastExpiredCopies keeps more expired copies of role than a handover's idle walks read and a
// few fresh ones behind them, hands the lane over, and wants the fresh ones forwarded, and only
// they. With rejudge set, the first copy's dead letter fails its first publish, so that copy is
// judged twice.
func walkPastExpiredCopies(t *testing.T, role string, rejudge bool) {
	t.Helper()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		scan    = 4
		expired = (roleKeepDrainIdleRounds + 1) * scan
		fresh   = 3
	)
	holder := "ses_" + strings.ReplaceAll(role, "-", "_")
	cfg := harness.config
	cfg.keptScanMax = scan
	var forwarded []string
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		forwarded = append(forwarded, item.DedupeKey)
		return nil
	})
	var letters atomic.Int32
	if rejudge {
		cfg.publishDeadLetter = func(context.Context, string, contracts.Envelope, string) error {
			if letters.Add(1) == 1 {
				return errors.New("the dead letter's first publish, which ends the walk that judged its copy")
			}
			return nil
		}
	}
	ctx := testwait.Context(t)
	key := func(i int) string { return fmt.Sprintf("%s-%04d", role, i) }
	keep := func(i int) bus.StoredMessage {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, key(i))
		if rejudge && i == 0 {
			item.SourceSession = holder + "_sender"
		}
		kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
		if err != nil {
			t.Fatalf("keep copy %d; the listener log says why:\n%s", i, harness.logs.String())
		}
		stored, err := harness.client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
		if err != nil || stored.Sequence != kept.sequence {
			t.Fatalf("read copy %d back from role %s's kept lane: sequence %d, %v; want sequence %d", i, role, stored.Sequence, err, kept.sequence)
		}
		return stored
	}
	var lastExpired bus.StoredMessage
	for i := range expired {
		lastExpired = keep(i)
	}
	firstFresh := keep(expired)
	want := []string{roleForwardDedupePrefix + key(expired)}
	for i := expired + 1; i < expired+fresh; i++ {
		keep(i)
		want = append(want, roleForwardDedupePrefix+key(i))
	}
	// The age of a copy is the stream's own store time, which no caller may choose, so the clock
	// moves rather than the copies aging. Every read of it is the end of the first fresh copy's
	// keep window: each copy stored before that copy is past its own window then, and each copy
	// from it on is inside its own, so every judgement of a copy reads the copy's own age however
	// many times that copy is judged.
	at := keptCopyDeadline(firstFresh)
	if !keptCopyExpired(at, lastExpired) {
		t.Fatalf("the stream stored the last expired copy at %s and the first fresh one at %s: no reading of the clock is past the first's keep window and inside the second's",
			lastExpired.Time, firstFresh.Time)
	}
	now := func() time.Time { return at }
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})

	if err := drainKeptRole(ctx, cfg, role, now); err != nil {
		t.Fatalf("drain role %s's kept lane: %v", role, err)
	}

	if !slices.Equal(forwarded, want) {
		t.Fatalf("the handover forwarded %v, want the %d copies lying behind %d expired ones: %v", forwarded, fresh, expired, want)
	}
	if got := letters.Load(); rejudge && got != 2 {
		t.Fatalf("the first copy's dead letter was published %d times, want 2: the first publish fails and ends its walk, and the next walk judges the copy again and publishes it once more", got)
	}
}

// A handover does not spend its budget of walks that made no progress on walks that failed. A bus
// that is not answering is a reason to walk the lane again rather than to leave it: the copies on
// it have senders answered 202 kept and a live holder waiting, and no claim and no keep will start
// another handover while that holder holds the role. The handover retries on a cadence that widens
// instead (roleKeepDrainBackoff), for longer than roleKeepDrainIdleRounds walks. Each pause of that
// cadence is waited on the handover's clock, which the test moves past it once the walk before it
// has failed and the handover has armed it.
func TestAHandoverRetriesMoreFailedWalksThanItsIdleWalksAllow(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role     = "kept-handover-failures"
		holder   = "ses_kept_handover_failures"
		failures = roleKeepDrainIdleRounds + 1
	)
	failed := make(chan int, failures)
	lane := newKeptLaneUnderClaim(t, harness, func(attempt int, _ string, _ contracts.Envelope) error {
		if attempt <= failures {
			failed <- attempt
			return fmt.Errorf("forward %d, which this listener's bus did not take", attempt)
		}
		return nil
	})
	clk := clocktest.New(time.Now())
	lane.deps.delivery.clock = clk
	keys := lane.keep(t, role, "kept-handover-failures", 1)
	lane.register(t, holder)

	lane.claim(t, holder, role)
	var pause time.Duration
	for walk := 1; walk <= failures; walk++ {
		testwait.Receive(t, fmt.Sprintf("the forward of failed walk %d of %d", walk, failures), failed)
		pause = roleKeepDrainBackoff(pause)
		passHandoverPause(t, clk, pause)
	}
	handed := lane.await(t, 1)

	if handed[0].holder != holder || handed[0].key != keys[0] {
		t.Fatalf("the copy that reached a holder is %+v, want %s to %s after %d failed walks", handed[0], keys[0], holder, failures)
	}
}

// Each walk of a handover forwards to the holder the pass that started it resolved, and that
// resolution is made after the pause before the walk rather than before it. A handover that
// resolved the holder and then waited started its walk for a session read up to
// bus.KeptRoleClaimWindow ago, and a walk that read a role nobody claims as no evidence that its
// session had lost it sent the copies to a session that had released the role, moving the cursor
// past them. The walk also reads the role's claim record before each copy now
// (roleKeepDrainHolds), so either check ends it: no copy reaches the session that released the
// role inside the pause. The pause is waited on the handover's clock: the role is released once
// the handover has armed it and before the test moves the clock past it.
func TestAHandoverResolvesTheHolderOfAWalkAfterThePauseBeforeIt(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-handover-released"
		holder = "ses_kept_handover_released"
		copies = 2
	)
	ctx := testwait.Context(t)
	for i := range copies {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("kept-handover-released-%02d", i))
		if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
			t.Fatalf("keep copy %d; the listener log says why:\n%s", i, harness.logs.String())
		}
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})

	var attempts []string
	failed := make(chan struct{})
	clk := clocktest.New(time.Now())
	cfg := harness.config
	cfg.clock = clk
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		attempts = append(attempts, item.DedupeKey)
		if len(attempts) > 1 {
			return nil
		}
		// The walk ends on this forward, which earns the handover a pause before its next one.
		close(failed)
		return errors.New("the forward this listener's first walk of the lane ended on")
	})
	ended := startDrain(ctx, cfg, role, time.Now)

	testwait.Receive(t, "the first walk's forward, which fails", failed)
	awaitHandoverPause(t, clk, roleKeepDrainRetryPause)
	// The holder releases the role inside that pause, which is where a handover that had resolved
	// its holder before the pause could not see it. Its claim names no process, so the release
	// is the forced one DELETE /v1/interests/<session_id> makes
	// (store.RoleReleaseAuthority.Force).
	if _, err := harness.registry.Remove(ctx, holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
		t.Fatalf("release %s's claim of %s: %v", holder, role, err)
	}
	clk.Advance(roleKeepDrainRetryPause)
	err := testwait.Receive(t, "the handover to end after its pause", ended)

	if len(attempts) != 1 {
		t.Fatalf("the handover forwarded %v; only the first was attempted while %s held the role, and the copies behind it belong to whoever claims it next", attempts, holder)
	}
	// A handover reports the error of its last walk, and its last walk here is the one the pass
	// after the pause made with no live holder, which stops at the first copy still inside its
	// hour and fails nothing, so the handover reports no error.
	if err != nil {
		t.Fatalf("the handover of role %s's kept lane reported %v; want none: its last walk had no live holder and stopped at the copy that waits for the next one", role, err)
	}
	// What shows that its first walk ended on the forward it failed is the cursor that walk left:
	// a claim written, then released, with no copy passed, so the copy the forward never reached
	// is the first one the role's next holder is handed. A walk that ended anywhere else wrote
	// no cursor, or one past a copy.
	stored, err := harness.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatalf("read role %s's drain cursor: %v", role, err)
	}
	if stored.Sequence == 0 || stored.Cursor != (bus.KeptRoleCursor{}) {
		t.Fatalf("role %s's drain cursor is %+v at %d; want its first walk's claim released with no copy passed, so its first walk no longer ends on a forward that failed",
			role, stored.Cursor, stored.Sequence)
	}
}

// sweepOnce makes one pass of the kept-role sweep over cfg, as the first pass of a sweep's loop
// (startKeptRoleSweep), which walks every kept copy the stream holds, and returns once every
// handover the pass started has ended, with the wake report it raises (sweepPassEnded).
func sweepOnce(ctx context.Context, cfg listenerDeliveryHandlerConfig) {
	sweepPassEnded(ctx, cfg, newKeptRoleSweep())
}

// sweepAgain makes one more pass of sweep, one sweep loop's state (newKeptRoleSweep), over cfg, as
// that loop makes each of its passes, walking from where the last pass of that loop that completed
// left off, and returns once every handover the pass started has ended (sweepPassEnded).
func sweepAgain(t *testing.T, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	t.Helper()
	sweepPassEnded(testwait.Context(t), cfg, sweep)
}

// sweepPassEnded makes one pass of sweep over cfg and returns once every handover the pass started
// has ended, with the wake report it raises: it takes back every slot of the sweep's pool, which a
// handover the sweep started gives back as its last act, after its walks, after the role's guard it
// gives back before the wake read, and after that wake read and the report it raises
// (sweepKeptRoleLanes). It then gives the slots back, for the loop's next pass.
func sweepPassEnded(ctx context.Context, cfg listenerDeliveryHandlerConfig, sweep *keptRoleSweep) {
	sweepKeptRoleLanes(ctx, cfg, sweep)
	for range roleKeepSweepHandovers {
		sweep.slots <- struct{}{}
	}
	for range roleKeepSweepHandovers {
		<-sweep.slots
	}
}

// sweptRoleWakes is every wake report the stream holds for role that a sweep raised: the reports
// on bus.LegionWakeTopic named by an interval of role's (sweptRoleWakeID), in the order the
// stream stored them. A test's stream is its own (testnats.URL), so it holds that test's reports
// alone.
func sweptRoleWakes(t *testing.T, client *bus.Client, role string) []contracts.Envelope {
	t.Helper()
	reports, err := readStored(testwait.Context(t), client, bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("read the wake reports: %v", err)
	}
	var found []contracts.Envelope
	for _, stored := range reports {
		var item contracts.Envelope
		if err := json.Unmarshal(stored.Data, &item); err != nil {
			t.Fatalf("decode the wake report stored at %d: %v", stored.Sequence, err)
		}
		if strings.HasPrefix(item.DedupeKey, "legion.wake.role."+role+".") {
			found = append(found, item)
		}
	}
	return found
}

// The sweep is the backstop under which no kept copy waits past its hour, and it hands over every
// lane its walk finds with copies left, whether or not a session claims the role. A handover runs in a
// goroutine of the process that started it, so a listener restarted or replaced mid-handover ends
// it with copies behind its cursor, and nothing starts another: a keep happens only while a role
// has no live holder, a live holder claims no second time, and a heartbeat of a holder that was
// live already starts no handover, since only the registration that makes a holder live again
// (subscribeHandler) and the claim route's refresh of a claimant that was not live
// (roleSetHandler) start one. One pass of the sweep hands such a lane to the role's live holder
// with no claim and no keep behind it. The same pass walks a lane whose role no session claims:
// its copy, inside its hour, reaches nobody, and it wakes its role again (raiseKeptRoleWake),
// where the claimed lane, whose holder is live, wakes nothing.
func TestTheSweepHandsOverALaneNoHandoverIsDraining(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-sweep-stranded"
		unheld = "kept-sweep-unheld"
		holder = "ses_kept_sweep_stranded"
		copies = 3
	)
	cfg := harness.config
	forwards := make(chan string, 16)
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		forwards <- item.DedupeKey
		return nil
	})
	var keys []string
	for i := range copies {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("kept-sweep-%02d", i))
		if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
			t.Fatalf("keep copy %d; the listener log says why:\n%s", i, harness.logs.String())
		}
		keys = append(keys, roleForwardDedupePrefix+item.DedupeKey)
	}
	unheldItem := listenerTestEnvelope(contracts.RoleTopicPrefix+unheld, "kept-sweep-unheld-00")
	if _, err := keepRoleMessage(cfg, unheld, unheldItem, bus.Keep{}); err != nil {
		t.Fatalf("keep the copy of the role no session claims; the listener log says why:\n%s", harness.logs.String())
	}
	ctx := testwait.Context(t)
	first, err := harness.client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), 1)
	if err != nil {
		t.Fatalf("read the first copy on role %s's kept lane: %v", role, err)
	}
	// The cursor a listener that ended mid-handover leaves: it is finished with the first copy
	// and the copies behind that one are nobody's. It is written as the bytes a drain writes
	// rather than through a drain, so no handover of this role has run in this process.
	cursor := []byte(fmt.Sprintf(`{"kept":%d,"claiming":0}`, first.Sequence))
	if _, err := harness.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), cursor, 0); err != nil {
		t.Fatalf("write the cursor role %s's ended handover left: %v", role, err)
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})

	sweepOnce(ctx, cfg)

	// sweepOnce returns once every handover its pass started has ended, so every forward the pass
	// made is on forwards already.
	left := map[string]bool{keys[1]: true, keys[2]: true}
	for len(left) > 0 {
		key := testwait.Receive(t, fmt.Sprintf("the sweep's forwards of the %d copies left behind role %s's cursor", len(left), role), forwards)
		if key == keys[0] {
			t.Fatalf("the sweep's handover forwarded %s, the copy the cursor was already finished with", key)
		}
		delete(left, key)
	}
	select {
	case key := <-forwards:
		t.Fatalf("the sweep forwarded %s as well, want only the two copies behind role %s's cursor:\n%s", key, role, harness.logs.String())
	default:
	}
	if wakes := sweptRoleWakes(t, harness.client, unheld); len(wakes) != 1 {
		t.Fatalf("the sweep raised %d wake reports for role %s, which no session claims and whose copy is young, want one: the sweep passed its lane over:\n%s",
			len(wakes), unheld, harness.logs.String())
	}
	if wakes := sweptRoleWakes(t, harness.client, role); len(wakes) != 0 {
		t.Fatalf("the sweep raised %d wake reports for role %s, whose holder is live, want none", len(wakes), role)
	}
}

// A handover of a role whose kept lane holds nothing resolves no holder at all. Every claim the
// claim route grants starts one and most roles have nothing kept for them, so a pass that resolved
// the holder before it read the lane spent a claim read and a session read on every such claim -
// and made them from a goroutine the claim's own answer had already outlived, which is how a
// claim's handover came to read the session registry under a test that was replacing it. The pass
// opens with the lane instead, and ends there when the lane holds nothing.
func TestAHandoverOfAnEmptyKeptLaneResolvesNoHolder(t *testing.T) {
	t.Parallel()
	harness, held := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		empty  = "kept-empty-lane"
		full   = "kept-filled-lane"
		holder = "ses_kept_empty_lane"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	ctx := testwait.Context(t)
	// The holder is registered through a session registry of its own, with this listener's cache
	// no longer watching the bucket, so resolving either role's holder must read the session
	// bucket itself: the read a handover of a lane with nothing on it is not to make.
	claimRoleBeyondTheSessionCacheOn(t, harness, held.Now, holder, empty, full)
	keys := lane.keep(t, full, "kept-filled", 1)
	reads := countSessionBucketReads(t, nil, harness.sessions)

	if err := drainKeptRole(ctx, *lane.deps.delivery, empty, time.Now); err != nil {
		t.Fatalf("hand over role %s's empty kept lane: %v\n%s", empty, err, harness.logs.String())
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("the handover of role %s, whose kept lane holds nothing, read the session bucket %d times; want no resolution at all:\n%s",
			empty, got, harness.logs.String())
	}

	// The same counter over a lane that does hold a copy: the pass resolves the holder, reads the
	// bucket for it and hands the copy over, so the count above is this handover's own work and
	// not a counter that counts nothing.
	if err := drainKeptRole(ctx, *lane.deps.delivery, full, time.Now); err != nil {
		t.Fatalf("hand over role %s's kept lane: %v\n%s", full, err, harness.logs.String())
	}
	if got := reads.Load(); got == 0 {
		t.Fatalf("the handover of role %s, whose kept lane holds a copy, read the session bucket %d times; want the holder resolved:\n%s",
			full, got, harness.logs.String())
	}
	if handed := lane.keys(); !slices.Equal(handed, keys) {
		t.Fatalf("the handover forwarded %v, want %v:\n%s", handed, keys, harness.logs.String())
	}
}

// A role topic published straight onto the role lane as a core message is sent once: NATS
// accepting it is a flush with no receipt behind it, and its sender reads no no_holder exception
// and never sends it again. The role lane keeps every message it finds no live holder for, so the
// listener keeps this one, and the role's next live holder is handed it inside its hour.
func TestADispatchRoleRoutedEventToAnUnheldRoleReachesTheNextHolder(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-dispatch-route"
		holder = "ses_kept_dispatch_route"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })

	// The shape publishRoute hands the bus for a role route: the event's own envelope, on the
	// role topic.
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "dispatch-route-1")
	lane.deliver(t, item)
	waitForKeptRoleMessage(t, harness.client, role, item.EventID)

	lane.register(t, holder)
	lane.claim(t, holder, role)

	handed := lane.await(t, 1)
	if handed[0].holder != holder || handed[0].key != roleForwardDedupePrefix+item.DedupeKey {
		t.Fatalf("the Dispatch event reached %+v, want %s to %s", handed[0], roleForwardDedupePrefix+item.DedupeKey, holder)
	}
}

// A lane-head read that did not answer says nothing about the role's holder, so what decides
// whether the handover reads that lane again is the role's claim record. A cursor body no read
// can decode - which any NATS user whose grant covers notifications.> can write - is such a read
// that no retry ever gets past, made deterministic.
//
// A claim naming a session is a lane whose copies have a holder waiting, each with a sender
// answered 202 kept: the read is retried after a pause of its own and the failure is carried out
// of the handover. A handover that ended on the first such read returned nil, so the line every
// start of a handover writes for one that failed (reportKeptRoleDrain) was never written, and
// the lane waited for the sweep with nothing above Debug said about it.
//
// A role no claim names is the keep's own case, a copy kept for a role nobody holds
// (keepForNextHolder), and the handover ends on its first read. Retrying that one instead spent
// the whole of roleKeepHandoverWindow - about twenty-five reads, each writing its own Debug line
// - on a lane no claim was coming for, while every further keep for that role queued one more
// goroutine on its guard. It ends with one WARN that it left the lane to the role's next claim,
// naming the read that failed; the claimed row, whose lane is not left, writes none.
func TestAHandoverRetriesALaneHeadReadThatFailedOnlyForAClaimedRole(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		claimed        bool
		wantErr        bool
		wantRetried    bool
		wantErrorLines int
		wantLeftLines  int
	}{
		{name: "claimed", claimed: true, wantErr: true, wantRetried: true, wantErrorLines: 1},
		{name: "unclaimed", wantLeftLines: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			role := "kept-head-read-" + test.name
			holder := "ses_kept_head_read_" + test.name
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-00")
			if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
				t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
			}
			ctx := testwait.Context(t)
			cursorSeq, writeErr := harness.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), []byte("{"), 0)
			if writeErr != nil {
				t.Fatalf("write the cursor no read can decode: %v", writeErr)
			}
			if test.claimed {
				claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
			}

			// Every read fails, so a handover that retries is ended by its own window. The window
			// runs on the handover's clock, as its pauses do, and is two of its first pause: once
			// that pause is armed the test moves the clock over it and the window's end in one step,
			// which reaches nothing a read after the pause arms (its reads' bound and the pause after
			// it), so whether the handover reads again before it finds its window ended or not, it
			// ends on a read that failed. A handover that does not retry ends on its first read, with
			// no pause armed.
			clk := clocktest.New(time.Now())
			cfg := harness.config
			cfg.clock = clk
			window := 2 * roleKeepDrainRetryPause
			handoverCtx, cancelHandover := clk.WithTimeout(ctx, window)
			defer cancelHandover()
			ended := startDrain(handoverCtx, cfg, role, time.Now)

			end := endedOrPaused(t, clk, roleKeepDrainRetryPause, ended)
			err := end.err
			if end.paused {
				clk.Advance(window)
				err = testwait.Receive(t, "the handover to end with its window", ended)
			}

			if (err != nil) != test.wantErr {
				t.Fatalf("the handover of role %s reported %v, want an error reported: %v\n%s",
					role, err, test.wantErr, harness.logs.String())
			}
			if end.paused != test.wantRetried {
				t.Fatalf("the handover of role %s armed its first pause of %s, so it read the lane again: %v (its clock held %v); want %v",
					role, roleKeepDrainRetryPause, end.paused, end.armed, test.wantRetried)
			}
			// What that error is for: the one line every start of a handover writes for one that
			// failed, which is the whole of what either handover says at Error.
			reportKeptRoleDrain(harness.config, role, err)
			if said := len(errorLine.FindAllString(harness.logs.String(), -1)); said != test.wantErrorLines {
				t.Fatalf("the handover of role %s is reported at Error %d times, want %d:\n%s",
					role, said, test.wantErrorLines, harness.logs.String())
			}
			requireLeftLines(t, harness.logs.String(), role, test.wantLeftLines, map[string]any{
				"read":              "listener kept role message could not read the role's kept lane",
				"bound":             float64(roleKeepDrainWindow),
				"claim_read_failed": false,
			}, "read role "+role+"'s kept-lane cursor stored at")
			// Nothing was walked: a walk writes the role's cursor before it forwards a copy or
			// passes one over, so a cursor still stored where this test wrote it is a lane whole
			// for the role's next claim or the sweep.
			stored, err := harness.client.LastStoredMessage(ctx, bus.KeptRoleCursorSubject(role))
			if err != nil {
				t.Fatalf("read role %s's drain cursor: %v", role, err)
			}
			if stored.Sequence != cursorSeq {
				t.Fatalf("role %s's drain cursor moved from %d to %d, so a walk ran on a lane no read of which answered:\n%s",
					role, cursorSeq, stored.Sequence, harness.logs.String())
			}
		})
	}
}

// claimRoleBeyondTheSessionCache registers holder and claims each of roles for it with this
// listener's session cache no longer watching the bucket, so every resolution of those roles'
// holder reads the session bucket itself (session.SessionRegistry.Refresh, or RefreshFromLeader
// for a resolution through cachedThenLeaderHolderSessions): the read these tests fail. The holder
// is registered through a registry of its own, since the cache this listener has stopped would
// otherwise answer for it. That registry stamps the registration on the real clock, the one a
// harness's session registry runs on unless its test holds one (claimRoleBeyondTheSessionCacheOn).
func claimRoleBeyondTheSessionCache(t *testing.T, harness listenerDeliveryHarness, holder string, roles ...string) {
	t.Helper()
	claimRoleBeyondTheSessionCacheOn(t, harness, time.Now, holder, roles...)
}

// claimRoleBeyondTheSessionCacheOn is claimRoleBeyondTheSessionCache for a harness whose session
// registry runs on now (heldSessionHarness): the registry of its own stamps the registration on
// now, the clock the harness's registry judges it on, so a holder registered live is read live
// however long the row takes.
func claimRoleBeyondTheSessionCacheOn(t *testing.T, harness listenerDeliveryHarness, now func() time.Time, holder string, roles ...string) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := harness.sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("warm the session cache: %v", err)
	}
	harness.sessions.StopWatch()
	writer, err := session.OpenSessionRegistry(t.Context(), harness.client.Conn, session.WithSessionReplicas(1), session.WithSessionClock(now))
	if err != nil {
		t.Fatalf("open the registry that registers the holder: %v", err)
	}
	if err := writer.Put(holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", holder, err)
	}
	for _, role := range roles {
		if _, _, err := harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
			t.Fatalf("claim %s for %s: %v", role, holder, err)
		}
	}
}

// A resolution of the role's holder that did not answer is a bus that missed a read, not a role
// nobody holds: roles.ResolveHolder answers a role no claim names with roles.Unclaimed and no
// error at all. A claim's handover, whose role was claimed a moment ago, used to end on the first
// such failure all the same - at Debug, reporting nothing - and the copies it left behind waited
// for the five-minute sweep, whose own handover could end the same way, until they aged past
// roleKeepWindow. The role's claim record names the session that claimed it, so the read is
// retried and the copy reaches the holder its sender was told it was kept for.
func TestAHandoverOfAClaimedRoleRetriesAHolderResolutionThatFailed(t *testing.T) {
	t.Parallel()
	harness, held := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-holder-read-failed"
		holder = "ses_kept_holder_read_failed"
	)
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	keys := lane.keep(t, role, "kept-holder-read", 1)
	claimRoleBeyondTheSessionCacheOn(t, harness, held.Now, holder, role)
	failed := failTheNextSessionRead(t, nil, harness.sessions)

	clk := clocktest.New(time.Now())
	cfg := *lane.deps.delivery
	cfg.clock = clk
	ended := startDrain(ctx, cfg, role, time.Now)
	end := endedOrPaused(t, clk, roleKeepDrainRetryPause, ended)

	if !failed.Load() {
		t.Fatalf("the handover of role %s resolved its holder with no bucket read, so no resolution of it failed:\n%s",
			role, harness.logs.String())
	}
	// That a read of the bucket failed is not that this handover's own resolution was the read
	// that took it: any other reader of the session registry could spend that one failure, and
	// the handover would forward the copy below having retried nothing. The pause a failed read
	// earns is the handover's own (roleKeepDrainBackoff), armed on its clock, so a handover that
	// armed one is a handover whose own resolution failed and reads again, and one that ended
	// with none armed retried nothing.
	if !end.paused {
		t.Fatalf("the handover of role %s ended (%v) with no pause armed on its clock, inside the first pause of %s a failed read earns: the read that failed was another reader's, not its own resolution of the holder:\n%s",
			role, end.err, roleKeepDrainRetryPause, harness.logs.String())
	}
	clk.Advance(roleKeepDrainRetryPause)
	if err := testwait.Receive(t, "the handover to end after its pause", ended); err != nil {
		t.Fatalf("hand over role %s's kept lane: %v\n%s", role, err, harness.logs.String())
	}
	if handed := lane.keys(); !slices.Equal(handed, keys) {
		t.Fatalf("the handover forwarded %v, want %v: a resolution that did not answer is retried, not read as a role nobody holds:\n%s",
			handed, keys, harness.logs.String())
	}
}

// sessionBucketThatStalls is a session bucket whose first read, a direct get or a read from the
// stream's leader, fails at once and whose reads after it answer nothing until done is closed:
// the request a bus leaves unanswered until the context of the handover making it has passed.
// Each read that stalls says so on stalled first, when nothing waits there yet.
type sessionBucketThatStalls struct {
	natsgo.KeyValue
	failed  atomic.Bool
	stalled chan<- struct{}
	done    <-chan struct{}
}

func (kv *sessionBucketThatStalls) Get(string) (natsgo.KeyValueEntry, error) {
	if kv.failed.CompareAndSwap(false, true) {
		return nil, errors.New("the session bucket's read did not answer")
	}
	select {
	case kv.stalled <- struct{}{}:
	default:
	}
	<-kv.done
	return nil, context.DeadlineExceeded
}

func (kv *sessionBucketThatStalls) NewestFromLeader(context.Context, string) (natsgo.KeyValueEntry, error) {
	return kv.Get("")
}

// A read that did not answer is carried out of a claimed role's handover to the one line above
// Debug its start writes (reportKeptRoleDrain): a bus failing a lane whose copies have a holder
// waiting is worth an Error line. A context the listener cancelled is not. The listener's
// shutdown cancels the sweep's handovers (sweepKeptRoleLanes), so a handover cancelled in the
// middle of resolving a role's holder reported `listener kept role drain failed` at Error, and an
// alert on that line would have fired on every deploy. Such a read ends the handover where the
// loop's own ctx checks end it, with nothing above Debug, and a read that genuinely failed is
// still reported.
//
// A deadline is not a shutdown. A read the bus leaves unanswered holds the handover until a
// window passes - roleKeepDrainWindow for a request with no reply, where a pause waits at most
// roleKeepDrainRetryCap - so roleKeepHandoverWindow usually ends inside a read rather than inside
// a pause. Quieting that read too ended ten minutes of a claimed role's lane failing with nothing
// above Debug, where the same failure whose window ended in a pause was reported at Error.
func TestAHandoverReportsAHolderReadThatFailedAndNotOneItsShutdownCancelled(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name           string
		shutdown       bool
		stalled        bool
		wantErr        bool
		wantErrorLines int
	}{
		{name: "failed", wantErr: true, wantErrorLines: 1},
		{name: "cancelled", shutdown: true},
		{name: "stalled", stalled: true, wantErr: true, wantErrorLines: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			role := "kept-shutdown-" + test.name
			holder := "ses_kept_shutdown_" + test.name
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-00")
			if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
				t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
			}
			claimRoleBeyondTheSessionCache(t, harness, holder, role)

			// The window runs on the handover's clock, as its pauses and its reads' bounds do:
			// two of the first pause a failed read earns, which ends before anything the
			// handover's second read arms (that read's bound and the pause after it). The
			// cancelled handover ends its own window from inside the read, as the listener's
			// shutdown cancels a sweep's handover in the middle of one; the failed handover reads
			// once, fails and arms its pause, and the test moves the clock over that pause and the
			// window's end in one step, so whether the handover reads again before it finds its
			// window ended or not, it ends on a read that failed; the stalled handover waits its
			// pause out and is inside its second read when the window ends, which is where a
			// handover's window usually ends.
			clk := clocktest.New(time.Now())
			cfg := harness.config
			cfg.clock = clk
			window := 2 * roleKeepDrainRetryPause
			handoverCtx, cancelHandover := clk.WithTimeout(testwait.Context(t), window)
			defer cancelHandover()
			stalls := make(chan struct{}, 1)
			swapSessionBucket(t, nil, harness.sessions, func(kv natsgo.KeyValue) natsgo.KeyValue {
				switch {
				case test.shutdown:
					return bucketThatFails{KeyValue: kv, before: cancelHandover, err: context.Canceled}
				case test.stalled:
					return &sessionBucketThatStalls{KeyValue: kv, stalled: stalls, done: handoverCtx.Done()}
				}
				return bucketThatFails{KeyValue: kv, err: errors.New("the session bucket's read did not answer")}
			})

			ended := startDrain(handoverCtx, cfg, role, time.Now)
			switch {
			case test.stalled:
				passHandoverPause(t, clk, roleKeepDrainRetryPause)
				testwait.Receive(t, "the handover's second read of its holder's session, which stalls", stalls)
				clk.Advance(window - roleKeepDrainRetryPause)
			case !test.shutdown:
				awaitHandoverPause(t, clk, roleKeepDrainRetryPause)
				clk.Advance(window)
			}
			err := testwait.Receive(t, "the handover to end", ended)

			if (err != nil) != test.wantErr {
				t.Fatalf("the handover of role %s reported %v, want an error reported: %v\n%s",
					role, err, test.wantErr, harness.logs.String())
			}
			reportKeptRoleDrain(harness.config, role, err)
			if said := len(errorLine.FindAllString(harness.logs.String(), -1)); said != test.wantErrorLines {
				t.Fatalf("the handover of role %s is reported at Error %d times, want %d:\n%s",
					role, said, test.wantErrorLines, harness.logs.String())
			}
		})
	}
}

// A keep's handover that finds another handover of the same role already running waits for the
// guard, and that wait ends with its own context. The window a handover waits in is the whole of
// its life (roleKeepHandoverWindow): one that has spent it walks nothing whatever the guard is
// holding, so waiting past it would queue one goroutine per keep behind a handover that is
// spending its window on a bus which is not answering. Before the guard saw a context this wait
// was a plain Lock, and only the handover ahead of it could end it.
func TestAKeptLaneGuardStopsWaitingWhenTheHandoversContextEnds(t *testing.T) {
	t.Parallel()
	// The guard is channels and a context, all inside one synctest bubble, so the test reads
	// whether the second hold is waiting once every goroutine of the bubble is durably blocked
	// (synctest.Wait) rather than holding a span for it.
	testwait.Bubble(t, func(t testing.TB) {
		guards := newRoleKeepGuards()
		const role = "kept-guard-cancel"

		held, taken := guards.hold(context.Background(), role)
		if !taken {
			t.Fatalf("the first hold of role %s's guard did not take it", role)
		}
		defer held()

		ctx, cancel := context.WithCancel(context.Background())
		waited := make(chan bool, 1)
		go func() {
			release, ok := guards.hold(ctx, role)
			if ok {
				release()
			}
			waited <- ok
		}()

		// Every goroutine of the bubble is durably blocked here: a second hold that answered
		// while the first holds the guard has sent its answer by now.
		synctest.Wait()
		select {
		case ok := <-waited:
			t.Fatalf("the second hold answered %v while the first still held the guard, so it never waited", ok)
		default:
		}

		cancel()
		if ok := testwait.Receive(t, "the hold of role "+role+"'s guard to return once its context ended", waited); ok {
			t.Fatalf("the cancelled hold of role %s reported that it took the guard, which the first hold still holds", role)
		}

		// The guard is the first holder's throughout: a release the cancelled wait never made
		// would free a guard it never took, and the next holder would run beside the first.
		if _, free := guards.tryHold(role); free {
			t.Fatalf("role %s's guard is free while its first hold still holds it", role)
		}
	})
}

// A shutdown made while a handover is under way ends the handover and waits for it to return, with
// what it owes reported: the walk's forward ends with the context the set hands the handover
// (roleKeepGuards.run), which the stop's end cancels (roleKeepGuards.end), and the stop's wait
// (roleKeepGuards.await) returns only once the handover has, the refused copy's report run by then
// (keptRoleGuard.letGo). The forward is held until its context ends, and then until the stop's
// wait begins (roleKeepGuards.awaiting), so the handover is still running, whatever the machine's
// pace, at every moment before that wait. Every wait of the row is bounded only by the test's
// give-up.
//
// The controls are roleKeepGuards.run handing the handover a context the end does not cancel: the
// forward is held for good, and the row fails at its check of the stop's wait; and the row's end
// with no wait after it: nothing lets the forward go, the handover still runs, and the row fails
// at its check that no handover runs.
func TestAShutdownMidHandoverEndsItAndKeepsItsReports(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	guards := newRoleKeepGuards()
	cfg.roleKeepDrains = guards
	const (
		role   = "kept-shutdown-mid-handover"
		holder = "ses_kept_shutdown_mid_handover"
	)
	refused := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-refused")
	refused.Payload = `{"delivery":{"mode":"steer"}}`
	for _, item := range []contracts.Envelope{refused, listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-1")} {
		if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
			t.Fatalf("keep %s; the listener log says why:\n%s", item.DedupeKey, harness.logs.String())
		}
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"btw"}})
	exceptions := subscribeRoleExceptions(t, harness.client.Conn, role)
	forwarding, waiting := make(chan struct{}), make(chan struct{})
	var entered sync.Once
	letGo := sync.OnceFunc(func() { close(waiting) })
	t.Cleanup(letGo)
	guards.awaiting = letGo
	cfg.forwardRole = func(ctx context.Context, _ string, _ contracts.Envelope, _ string, _ time.Duration, _ bus.Keep) (func() (bus.StoredAck, error), error) {
		return func() (bus.StoredAck, error) {
			entered.Do(func() { close(forwarding) })
			<-ctx.Done()
			<-waiting
			return bus.StoredAck{}, ctx.Err()
		}, nil
	}

	startHandover(cfg, role, runKeptRoleDrain)
	testwait.Receive(t, "the walk's forward of the copy after the refused one", forwarding)
	guards.end()
	if !guards.await(testwait.Context(t)) {
		t.Fatalf("the handover had not returned by the test's give-up after the stop ended it; log:\n%s", harness.logs.String())
	}
	assertDeliveryException(t, exceptions, refused, "delivery_failed")
	guards.running.mu.Lock()
	running := guards.running.n
	guards.running.mu.Unlock()
	if running != 0 {
		t.Fatalf("the stop's wait returned with %d handovers still running", running)
	}
}

// A kept copy the role's holder refuses for its delivery mode is reported - its line, its count
// and its delivery_failed exception - before the copies that follow it on the lane are forwarded:
// the walk owes the report once its cursor write has landed, and the handover runs it at once, off
// the guard (keptRoleGuard.owe), while the walk goes on. The row holds the forward of the next copy
// until the refusal's exception has gone out, bounded only by the test's give-up, and then reads
// the order of the lines.
//
// The control is owe holding each report until the handover lets the guard go (letGo,
// awaitReports): the exception does not go out while the next forward waits for it, and the row
// fails at its check of that forward once the test's give-up has ended the wait.
func TestAKeptCopysRefusalIsReportedBeforeTheForwardsThatFollowIt(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	const (
		role   = "kept-report-order"
		holder = "ses_kept_report_order"
	)
	refused := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-refused")
	refused.Payload = `{"delivery":{"mode":"steer"}}`
	for _, item := range []contracts.Envelope{
		refused,
		listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-1"),
		listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-2"),
		listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-3"),
	} {
		if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
			t.Fatalf("keep %s; the listener log says why:\n%s", item.DedupeKey, harness.logs.String())
		}
	}
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Capabilities: []string{"btw"}})
	exceptions := subscribeRoleExceptions(t, harness.client.Conn, role)
	var (
		first     sync.Once
		reported  atomic.Bool
		forwarded atomic.Int32
	)
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		first.Do(func() {
			if _, err := exceptions.NextMsgWithContext(testwait.Context(t)); err == nil {
				reported.Store(true)
			}
		})
		forwarded.Add(1)
		return nil
	})

	err := drainKeptRole(testwait.Context(t), cfg, role, time.Now)
	// The order is read first: a handover that held the report while its forward waited for it
	// runs out the test's give-up there, and its answer says only that.
	if !reported.Load() {
		t.Fatalf("the refused copy's exception had not gone out when the next copy was forwarded, by the test's give-up (the handover answered %v); log:\n%s", err, harness.logs.String())
	}
	if err != nil {
		t.Fatalf("the handover answered %v", err)
	}
	logs := harness.logs.String()
	refusal := strings.Index(logs, keptRoleRefusalLines.modeUnadvertised)
	forward := strings.Index(logs, "listener role forwarded")
	if n := forwarded.Load(); refusal < 0 || forward < 0 || refusal > forward || n != 3 {
		t.Fatalf("the refusal's line is at %d and the first forward's at %d, with %d copies forwarded; want the refusal first and 3 forwarded:\n%s", refusal, forward, n, logs)
	}
}

// The reports a handover owes run as they are owed (keptRoleGuard.owe), with the guard still
// held, so what the handover holds back does not grow with the copies its walks end: each of a
// hundred reports runs before the next is owed. The wait for each is bounded only by the test's
// give-up.
//
// The control is owe holding each report until the handover lets the guard go (letGo,
// awaitReports): the first report never runs, and the row fails at its wait for it.
func TestAHandoversReportsRunAsTheyAreOwed(t *testing.T) {
	t.Parallel()
	guard := newKeptRoleGuard(newRoleKeepGuards(), "kept-reports-as-owed", logging.New("test"), true)
	for i := range 100 {
		ran := make(chan struct{})
		guard.owe(func() { close(ran) })
		testwait.Receive(t, fmt.Sprintf("report %d to run before the next is owed", i), ran)
	}
	guard.awaitReports()
}

// subscribeRoleExceptions subscribes on conn to the exceptions of role's messages, and flushes the
// subscription so none published after it returns is missed.
func subscribeRoleExceptions(t *testing.T, conn *natsgo.Conn, role string) *natsgo.Subscription {
	t.Helper()
	exceptions, err := conn.SubscribeSync(bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + role)
	if err != nil {
		t.Fatalf("subscribe to role %s's exceptions: %v", role, err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the exception subscription: %v", err)
	}
	return exceptions
}
