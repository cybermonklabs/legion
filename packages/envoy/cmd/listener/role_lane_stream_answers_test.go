package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fullStreamMaxBytes is the byte limit of the small stream these tests fill (bus.WithStreamMaxBytes):
// a stream the listener creates with a limit refuses new messages once full (DiscardNew).
const fullStreamMaxBytes = 64 << 10

// emptyFill purges what bustest.FillStream stored, so the stream has room again.
func emptyFill(t *testing.T, client *bus.Client) {
	t.Helper()
	if err := client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: "notifications.github.fill.>"}); err != nil {
		t.Fatalf("purge the fill: %v", err)
	}
}

// A role forward that a full stream refuses is held, not ended: the stream answers 10077 "maximum
// bytes exceeded", which the bus names bus.ErrStreamFull, and the same forward is stored once the
// stream has room. The forward is the listener's own (startRoleForward) to a real stream with a
// 64 KiB byte limit. Once the fill is purged, the holder's agent subject holds the one copy, the
// listener logs one forwarded line and no failed one, and no exception is published.
func TestRoleLaneHoldsAForwardAFullStreamRefusesUntilItHasRoom(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithStreamMaxBytes(fullStreamMaxBytes)))
	const (
		role   = "full-stream"
		holder = "ses_full_stream"
	)
	claimFor(t, harness, role, holder)
	bustest.FillStream(t, harness.client)
	cfg := wireTestRoleForwarder(t, harness.config)
	handler := coreNATSDeliveryHandler(cfg)
	item, msg := laneMessage(t, role, "full-stream")
	probe := exceptionProbe(t, harness.client)

	handler(msg)
	waitFor(t, "the forward a full stream refused to be held", func() bool {
		for _, record := range linesIn(harness.logs.String(), roleHeldLine, map[string]any{"event_id": item.EventID}) {
			if strings.Contains(fmt.Sprint(record["error"]), bus.ErrStreamFull.Error()) {
				return true
			}
		}
		return false
	})
	emptyFill(t, harness.client)
	cfg.roleForwards.settled(t)

	logs := harness.logs.String()
	if countLogged(logs, hourForwardLine, item.EventID) != 1 || strings.Contains(logs, `"msg":"listener role forward failed"`) {
		t.Fatalf("want one forwarded line and no failed line:\n%s", logs)
	}
	if stored := storedOnSubjects(t, harness.client, contracts.LegacyAgentSubject(holder), holder); stored != 1 {
		t.Fatalf("the holder's agent subject holds %d copies, want 1", stored)
	}
	noException(t, probe)
}

// A publish to a role with no live holder whose keep fails on NATS - here a full stream - is
// answered the bus-unavailable 503, which a sender retries, not the 404 that says nothing could be
// kept: a sender that treats 404 as final (the stall teller) would drop a message the next keep
// stores. The controls: the same publish with keep: false is still the 404, and once the stream has
// room the same publish is kept and answered 202.
func TestAPublishWhoseKeepFailsOnNATSIsAnsweredUnavailable(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t, bus.WithStreamMaxBytes(fullStreamMaxBytes))
	registry, sessions := setupSessionsTest(t, nil, nil)
	d := withPublishRoute(t, &listenerDeps{client: client, registry: registry, sessions: sessions})
	const (
		role   = "kept-on-a-full-stream"
		sender = "ses_kept_sender"
	)
	if err := sessions.Put(sender, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register the publishing session: %v", err)
	}
	body := func(keep string) string {
		return `{"topic":"` + contracts.RoleTopicPrefix + role + `","source":"agent","source_session":"` + sender + `","message":"wait for the next holder"` + keep + `}`
	}
	bustest.FillStream(t, client)

	recorder, _ := publishThrough(d, body(""))
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") == "" {
		t.Fatalf("publish to an unheld role whose keep a full stream refused: status %d, Retry-After %q, body %s; want 503 with Retry-After",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), streamFullPrefix) {
		t.Fatalf("the 503's body %q does not name the full stream (%s)", recorder.Body.String(), streamFullPrefix)
	}
	recorder, _ = publishThrough(d, body(`,"keep":false`))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("publish with keep: false on a full stream: status %d, body %s; want the 404 that keeps nothing", recorder.Code, recorder.Body.String())
	}

	emptyFill(t, client)
	recorder, _ = publishThrough(d, body(""))
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("publish once the stream has room: status %d, body %s; want 202 kept", recorder.Code, recorder.Body.String())
	}
	var answer keptPublishAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || !answer.Kept {
		t.Fatalf("publish once the stream has room: answer %s (%v), want kept", recorder.Body.String(), err)
	}
}

// On a three-copy stream whose leader is lost, a forward to a subject the stream captures is
// answered no responders while no member holds the stream's interest (nats.go's own JetStream
// publish retries that answer for this reason). The row stops two members, so the survivor loses
// that interest for a controlled election gap, and takes five messages into the role lane during
// it. The lane holds each forward that is answered no responders and sends it again under the same
// Nats-Msg-Id, so once the stopped members are back, every message is stored once on the holder's
// agent subject and none is reported delivery_failed. The row waits for three such answers before
// it ends the gap, counted off the held lines and the failed lines alike, so a lane that ends them
// is seen too.
func TestRoleLaneHoldsForwardsALeaderChangeAnswersNoResponders(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect to the cluster: %v", err)
	}
	t.Cleanup(client.Close)
	js := cluster.JetStream(t)
	testnats.AwaitSettledStream(t, js, bus.Stream)
	harness := newListenerDeliveryHarnessOn(t, client)
	const (
		role   = "leader-change"
		holder = "ses_leader_change"
	)
	claimFor(t, harness, role, holder)
	cfg := wireTestRoleForwarder(t, harness.config)
	handler := coreNATSDeliveryHandler(cfg)
	rolesInfo, err := js.StreamInfo("KV_" + bus.RoleClaimBucket)
	if err != nil || rolesInfo.Cluster == nil {
		t.Fatalf("read role claim bucket cluster state: %v", err)
	}
	keep := cluster.Member(rolesInfo.Cluster.Leader)
	if keep < 0 {
		t.Fatalf("role claim bucket leader %q is not a cluster member", rolesInfo.Cluster.Leader)
	}
	// Once: the row restarts the stopped members itself after the gap, and the cleanup restarts
	// them only for a row that ended before that, since a member that runs cannot be started.
	restartStopped := sync.OnceFunc(func() {
		for i, srv := range cluster.Servers {
			if i != keep {
				srv.Start(t)
			}
		}
	})
	t.Cleanup(restartStopped)
	for i, srv := range cluster.Servers {
		if i != keep {
			srv.Stop(t)
		}
	}
	holderSubject := contracts.LegacyAgentSubject(holder)
	testwait.Eventually(t, "the surviving cluster member to lose stream interest during the controlled election gap", func() bool {
		return client.Connected() && slices.Contains(cluster.WithoutInterest(holderSubject), cluster.Name(keep))
	})
	noResponders := func() int {
		count := 0
		logs := harness.logs.String()
		for _, name := range []string{roleHeldLine, "listener role forward failed"} {
			for _, record := range linesIn(logs, name, nil) {
				if strings.Contains(fmt.Sprint(record["error"]), natsgo.ErrNoResponders.Error()) {
					count++
				}
			}
		}
		return count
	}
	const sent = 5
	for i := range sent {
		_, msg := laneMessage(t, role, fmt.Sprintf("leader-change-%d", i))
		handler(msg)
	}
	testwait.Until(t, "at least three forwards answered no responders while the election gap stands", func() (int, bool) {
		seen := noResponders()
		return seen, seen >= 3
	})
	seen := noResponders()
	restartStopped()
	cluster.AwaitReady(t)
	// A context of its own: js's connection, which reconnects to nothing, closed if its member was
	// one the gap stopped.
	testnats.AwaitSettledStream(t, cluster.JetStream(t), bus.Stream)
	cfg.roleForwards.settled(t)

	logs := harness.logs.String()
	if failed := linesIn(logs, "listener role forward failed", nil); len(failed) != 0 {
		t.Fatalf("%d forwards reported failed during the election gap, want none: %v", len(failed), failed)
	}
	if stored := storedOnSubjects(t, harness.client, holderSubject, holder); stored != sent {
		t.Fatalf("the holder's agent subject holds %d copies of %d messages, want one each", stored, sent)
	}
	t.Logf("%d messages stored once after controlled election gap; %d forwards answered no responders, each held", sent, seen)
}

// A role message whose keep fails on NATS is held, not given up: the role nobody claims is kept for
// its next holder, but the stream is full, so the keep fails (bus.ErrStreamFull, which
// keepFailureHolds holds for) and the lane holds the message and runs its delivery again. Once the
// stream has room the next run keeps it, under the reason unclaimed, with no no_holder exception.
// Over the three keeps the full stream refuses first, the message logs one ERROR line, its first
// hold's: a held message logs one ERROR, not one per attempt, whether its forwards or its keeps
// failed.
func TestRoleLaneHoldsAMessageWhoseKeepFailedOnNATS(t *testing.T) {
	t.Parallel()
	t.Run("pending_keep_owns_delivery", pendingKeepOwnsDelivery)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithStreamMaxBytes(fullStreamMaxBytes)))
	const role = "kept-on-a-full-stream"
	bustest.FillStream(t, harness.client)
	var keeps atomic.Int32
	cfg := harness.config
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		keeps.Add(1)
		return harness.client.PublishStoredAckKeptFor(ctx, subject, item, msgID, keep)
	}
	cfg = wireTestRoleForwarder(t, cfg)
	handler := coreNATSDeliveryHandler(cfg)
	item, msg := laneMessage(t, role, "kept-on-a-full-stream")
	probe := exceptionProbe(t, harness.client)

	handler(msg)
	waitFor(t, "the message whose keep a full stream refused to be held", func() bool {
		for _, record := range linesIn(harness.logs.String(), roleHeldLine, map[string]any{"event_id": item.EventID}) {
			if strings.Contains(fmt.Sprint(record["error"]), bus.ErrStreamFull.Error()) {
				return true
			}
		}
		return false
	})
	testwait.Until(t, "three keeps the full stream refused", func() (int32, bool) {
		made := keeps.Load()
		return made, made >= 3
	})
	emptyFill(t, harness.client)
	cfg.roleForwards.settled(t)

	if errorLines := errorLinesOf(harness.logs.String(), item.EventID); len(errorLines) != 1 || errorLines[0]["msg"] != roleHeldLine {
		t.Fatalf("ERROR lines for %s over %d keeps: %v, want the first hold's alone:\n%s", item.EventID, keeps.Load(), errorLines, harness.logs.String())
	}

	kept := linesIn(harness.logs.String(), keptLine, map[string]any{"role": role})
	if len(kept) != 1 || kept[0]["reason"] != string(roleKeptUnclaimed) {
		t.Fatalf("the kept lines for role %s are %v, want one naming %s:\n%s", role, kept, roleKeptUnclaimed, harness.logs.String())
	}
	if strings.Contains(harness.logs.String(), `"msg":"listener role has no holder"`) {
		t.Fatalf("a message whose keep failed on NATS was given up as no_holder:\n%s", harness.logs.String())
	}
	noException(t, probe)
}

// pendingKeepEndedLine is the INFO line of a held message whose keep's answer was lost and whose
// copy, met again, had already ended on its kept lane (rolePendingKeepEndedLine).
const pendingKeepEndedLine = "listener role message's pending keep had already ended on its kept lane"

// A keep that stored the message and whose answer was lost owns the message's delivery: the lane
// meets that same keep again before it resolves a holder or keeps the message anew, so neither a
// forward to a live holder nor a new copy goes beside the kept one. Each arm runs one listener on
// crashRig, its sessions on their real consumers and relay, with the lost answer forced through the
// keep's publish (pendingKeep).
func pendingKeepOwnsDelivery(t *testing.T) {
	t.Parallel()
	t.Run("undrained", pendingKeepUndrained)
	t.Run("already_drained", pendingKeepAlreadyDrained)
	t.Run("at_hold_bound", pendingKeepAtHoldBound)
	t.Run("at_stop", pendingKeepAtStop)
	t.Run("unread_receipt_at_stop", pendingKeepUnreadAtStop)
}

// pendingKeep is a crash rig and a delivery configuration of its own, which the row hands the
// message to as the lane's subscription does (deliver), whose keeps of the message go through the
// stream with one answer lost. When unsentFirst says so, the message's first keep sends nothing,
// so the lane holds the message, with its slot, and its retry makes the keep whose answer is lost.
// That keep stores the copy, reports its sequence on stored and waits for proceed before it answers
// bus.ErrUnacknowledged. Each keep publish of the message after it records its message id (after)
// and is answered by the stream, or by answer where the row gives one.
type pendingKeep struct {
	rig     *crashRig
	cfg     listenerDeliveryHandlerConfig
	role    string
	item    contracts.Envelope
	stored  chan uint64
	gate    chan struct{}
	proceed func()
	mu      sync.Mutex
	lost    string
	after   []string
}

func newPendingKeep(t *testing.T, role, message string, unsentFirst bool, answer func(bus.StoredAck) bus.StoredAck) *pendingKeep {
	t.Helper()
	p := &pendingKeep{rig: newCrashRig(t), role: role, item: newEnvelope("agent", contracts.RoleTopicPrefix+role, message),
		stored: make(chan uint64, 1), gate: make(chan struct{})}
	lostCall := int32(1)
	if unsentFirst {
		lostCall = 2
	}
	var calls atomic.Int32
	cfg := p.rig.cfg()
	publish := cfg.keepPublish
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		if item.EventID != p.item.EventID {
			return publish(ctx, subject, item, msgID, keep)
		}
		switch call := calls.Add(1); {
		case call < lostCall:
			return bus.StoredAck{}, fmt.Errorf("%w: the connection was not back in time", bus.ErrNotSent)
		case call == lostCall:
			ack, err := publish(ctx, subject, item, msgID, keep)
			if err != nil || ack.Duplicate {
				p.stored <- 0
				return ack, err
			}
			p.mu.Lock()
			p.lost = msgID
			p.mu.Unlock()
			p.stored <- ack.Sequence
			<-p.gate
			return bus.StoredAck{}, fmt.Errorf("%w: the keep's acknowledgement was lost", bus.ErrUnacknowledged)
		}
		p.mu.Lock()
		p.after = append(p.after, msgID)
		p.mu.Unlock()
		ack, err := publish(ctx, subject, item, msgID, keep)
		if err == nil && answer != nil {
			ack = answer(ack)
		}
		return ack, err
	}
	p.cfg = wireTestRoleForwarder(t, cfg)
	p.proceed = sync.OnceFunc(func() { close(p.gate) })
	t.Cleanup(p.proceed)
	return p
}

// deliver hands the message to the configuration's handler on a goroutine of its own, as the role
// lane's subscription does, and returns the channel closed once the handler returns.
func (p *pendingKeep) deliver(t *testing.T) <-chan struct{} {
	t.Helper()
	msg := &natsgo.Msg{Data: marshalListenerEnvelope(t, p.item)}
	handler := coreNATSDeliveryHandler(p.cfg)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		handler(msg)
	}()
	return returned
}

// awaitStored returns the sequence of the copy the keep whose answer is lost stored.
func (p *pendingKeep) awaitStored(t *testing.T) uint64 {
	t.Helper()
	seq := testwait.Receive(t, "the message's keep to store its copy before its answer is lost", p.stored)
	if seq == 0 {
		t.Fatalf("the keep whose answer the row loses stored no new copy of %s:\n%s", p.item.EventID, p.rig.harness.logs.String())
	}
	return seq
}

// drainedTo has holder claim the role, waits until the claim's handover forwarded the copy kept at
// kept to holder, holder's relay acknowledged that forward and the lane's cursor passed the copy,
// and returns holder's deliveries of the message.
func (p *pendingKeep) drainedTo(t *testing.T, standIn *sessionStandIn, holder string, kept uint64) []relayedFrame {
	t.Helper()
	rig := p.rig
	rig.claim(rig.mux, holder, p.role)
	rig.idle(rig.cfg(), p.role)
	got := framesOf(rig.throughMarker(standIn, holder), p.item.PayloadSummary)
	if len(got) != 1 || got[0].item.KeptAt == nil {
		t.Fatalf("%s received the message as %v before the keep's answer, want the kept copy's one forward", holder, framesAt(got))
	}
	awaitAcked(t, rig.consumers, holder, got[0].seq)
	cursor, err := rig.harness.client.ReadKeptRoleCursorAt(rig.ctx, p.role, keptLane{role: p.role}.cursorSubject())
	if err != nil || cursor.Cursor.Kept < kept {
		t.Fatalf("role %s's kept cursor is %+v (%v), want it past the kept copy at %d", p.role, cursor.Cursor, err, kept)
	}
	return got
}

// requireOneDelivery fails t unless the role's holders received the message once, under its own
// event id, in heard.
func (p *pendingKeep) requireOneDelivery(t *testing.T, heard []relayedFrame) {
	t.Helper()
	if len(heard) != 1 || heard[0].item.EventID != p.item.EventID {
		t.Fatalf("the role's holders received the message as %v, want exactly one delivery, under %s:\n%s", framesAt(heard), p.item.EventID, p.rig.harness.logs.String())
	}
}

// requireNoNewKeep fails t unless every keep publish of the message after the one whose answer was
// lost went under that keep's message id, and the role's kept lane holds the one copy it stored.
func (p *pendingKeep) requireNoNewKeep(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	lost, after := p.lost, slices.Clone(p.after)
	p.mu.Unlock()
	for _, msgID := range after {
		if msgID != lost {
			t.Errorf("a keep of %s published under %s after the keep under %s whose answer was lost, want none under a new id", p.item.EventID, msgID, lost)
		}
	}
	if copies := keptCopiesOf(t, p.rig, p.role, p.item.EventID); copies != 1 {
		t.Errorf("role %s's kept lane holds %d copies of %s, want the one the keep whose answer was lost stored", p.role, copies, p.item.EventID)
	}
}

// requireEndedOnce fails t unless the message ended on its pending keep's ended copy, with one line.
func (p *pendingKeep) requireEndedOnce(t *testing.T) {
	t.Helper()
	if ended := countLogged(p.rig.harness.logs.String(), pendingKeepEndedLine, p.item.EventID); ended != 1 {
		t.Errorf("the message logged %q %d times, want once", pendingKeepEndedLine, ended)
	}
}

// undrained: no handover walks the role's kept lane while the keep's answer is lost, B claims the
// role, and the lane's retry finds B live. The role then moves to C, and the handovers walk the
// lane. B and C receive the message once between them: a retry that forwarded to B beside the kept
// copy would leave that copy for C.
func pendingKeepUndrained(t *testing.T) {
	t.Parallel()
	p := newPendingKeep(t, "pending-undrained", "a pending keep no handover walked when the role moved", false, nil)
	rig := p.rig
	const b, c = "ses_pending_undrained_b", "ses_pending_undrained_c"
	toB, toC := rig.relayed(b, answerDone), rig.relayed(c, answerDone)
	probe := exceptionProbe(t, rig.harness.client)
	releaseHandovers, held := rig.cfg().roleKeepDrains.hold(rig.ctx, p.role)
	if !held {
		t.Fatalf("take role %s's handover guard", p.role)
	}
	releaseHandovers = sync.OnceFunc(releaseHandovers)
	t.Cleanup(releaseHandovers)

	returned := p.deliver(t)
	p.awaitStored(t)
	rig.claim(rig.mux, b, p.role)
	p.proceed()
	testwait.Receive(t, "the lane's handler to return", returned)
	p.cfg.roleForwards.settled(t)
	heard := framesOf(rig.throughMarker(toB, b), p.item.PayloadSummary)
	for _, frame := range heard {
		awaitAcked(t, rig.consumers, b, frame.seq)
	}
	rig.claim(rig.mux, c, p.role)
	releaseHandovers()
	heard = append(heard, framesOf(rig.throughHandover(toC, c, p.role), p.item.PayloadSummary)...)
	heard = append(heard, framesOf(rig.throughMarker(toB, b), p.item.PayloadSummary)...)

	p.requireOneDelivery(t, heard)
	p.requireNoNewKeep(t)
	noException(t, probe)
}

// already_drained: B's claim hands B the kept copy while the keep's answer is lost, and the role
// moves to C before the lane's retry. The retry meets the copy the cursor passed and ends there,
// with no forward to C and no new copy, which C's handover would hand it.
func pendingKeepAlreadyDrained(t *testing.T) {
	t.Parallel()
	p := newPendingKeep(t, "pending-drained", "a pending keep whose copy reached a holder before its answer", false, nil)
	rig := p.rig
	const b, c = "ses_pending_drained_b", "ses_pending_drained_c"
	toB, toC := rig.relayed(b, answerDone), rig.relayed(c, answerDone)
	probe := exceptionProbe(t, rig.harness.client)

	returned := p.deliver(t)
	heard := p.drainedTo(t, toB, b, p.awaitStored(t))
	rig.claim(rig.mux, c, p.role)
	rig.idle(rig.cfg(), p.role)
	p.proceed()
	testwait.Receive(t, "the lane's handler to return", returned)
	p.cfg.roleForwards.settled(t)
	heard = append(heard, framesOf(rig.throughHandover(toC, c, p.role), p.item.PayloadSummary)...)
	heard = append(heard, framesOf(rig.throughMarker(toB, b), p.item.PayloadSummary)...)

	p.requireOneDelivery(t, heard)
	p.requireNoNewKeep(t)
	p.requireEndedOnce(t)
	noException(t, probe)
}

// at_hold_bound: B's claim hands B the kept copy while the keep's answer is lost, and the lane's
// clock reaches the hold bound before the retry, so the message's end at the bound (keepHeld)
// meets the copy again. It ends there: a new keep at the bound would store a copy under the next
// :after: id.
func pendingKeepAtHoldBound(t *testing.T) {
	t.Parallel()
	p := newPendingKeep(t, "pending-at-bound", "a pending keep whose copy reached a holder before the hold bound", false, nil)
	rig := p.rig
	const b = "ses_pending_bound_b"
	toB := rig.relayed(b, answerDone)
	probe := exceptionProbe(t, rig.harness.client)

	returned := p.deliver(t)
	heard := p.drainedTo(t, toB, b, p.awaitStored(t))
	rig.clock.advance(roleHoldBound)
	p.proceed()
	testwait.Receive(t, "the lane's handler to return", returned)
	p.cfg.roleForwards.settled(t)
	heard = append(heard, framesOf(rig.throughHandover(toB, b, p.role), p.item.PayloadSummary)...)

	p.requireOneDelivery(t, heard)
	p.requireNoNewKeep(t)
	p.requireEndedOnce(t)
	noException(t, probe)
}

// at_stop: the message's first keep sent nothing, so the lane holds it, and its retry's keep is
// the one whose answer is lost. B's claim hands B the kept copy, the listener stops, and the
// message parks until the lane has drained (keepWhenTheLaneHasDrained). Its end at the stop meets
// the copy again and ends there, with no stop rule count and no exception: a new keep at the stop
// would store a copy under the next :after: id, which B's handover hands B again.
func pendingKeepAtStop(t *testing.T) {
	t.Parallel()
	p := newPendingKeep(t, "pending-at-stop", "a pending keep whose copy reached a holder before the stop", true, nil)
	rig := p.rig
	const b = "ses_pending_stop_b"
	toB := rig.relayed(b, answerDone)
	probe := exceptionProbe(t, rig.harness.client)
	forwarder := p.cfg.roleForwards

	testwait.Receive(t, "the lane's handler to hold the message its first keep sent nothing of", p.deliver(t))
	heard := p.drainedTo(t, toB, b, p.awaitStored(t))
	forwarder.stopHolding()
	p.proceed()
	waitFor(t, "the held message to park at the stop", func() bool {
		return countLogged(rig.harness.logs.String(), roleParkedLine, p.item.EventID) == 1
	})
	forwarder.keepHeldNow()
	forwarder.settled(t)
	heard = append(heard, framesOf(rig.throughHandover(toB, b, p.role), p.item.PayloadSummary)...)

	p.requireOneDelivery(t, heard)
	p.requireNoNewKeep(t)
	body := metricsBody(t, rig.harness)
	if unstored := counterValue(t, body, deliveredSeries(roleStopUnstoredStatus)); unstored != -1 {
		t.Errorf("the delivery outcome counter counts %s %d (-1: never counted), want none", roleStopUnstoredStatus, unstored)
	}
	p.requireEndedOnce(t)
	noException(t, probe)
}

// unread_receipt_at_stop: the keep at the stop is answered a duplicate whose sequence holds
// another message's copy, so its receipt is never this message's copy. The message ends under the
// stop rule as stop_unknown with no exception, and every keep at the stop goes under the message id
// of the keep whose answer was lost.
func pendingKeepUnreadAtStop(t *testing.T) {
	t.Parallel()
	const role = "pending-unread-at-stop"
	var foreign atomic.Uint64
	p := newPendingKeep(t, role, "a pending keep whose receipt at the stop names another message's copy", true, func(bus.StoredAck) bus.StoredAck {
		return bus.StoredAck{Sequence: foreign.Load(), Duplicate: true}
	})
	rig := p.rig
	other, err := keepRoleMessage(rig.ctx, rig.cfg(), role, newEnvelope("agent", contracts.RoleTopicPrefix+role, "another message kept for the role"), bus.Keep{})
	if err != nil {
		t.Fatalf("keep another message for role %s: %v", role, err)
	}
	foreign.Store(other.sequence)
	probe := exceptionProbe(t, rig.harness.client)
	forwarder := p.cfg.roleForwards

	testwait.Receive(t, "the lane's handler to hold the message its first keep sent nothing of", p.deliver(t))
	p.awaitStored(t)
	forwarder.stopHolding()
	p.proceed()
	waitFor(t, "the held message to park at the stop", func() bool {
		return countLogged(rig.harness.logs.String(), roleParkedLine, p.item.EventID) == 1
	})
	forwarder.keepHeldNow()
	forwarder.settled(t)

	logs := rig.harness.logs.String()
	unkept := linesIn(logs, roleHeldUnkeptLine, map[string]any{"event_id": p.item.EventID})
	if len(unkept) != 1 || unkept[0]["delivery_status"] != roleStopUnknownStatus {
		t.Fatalf("the unkept lines for %s are %v, want one counting %s:\n%s", p.item.EventID, unkept, roleStopUnknownStatus, logs)
	}
	body := metricsBody(t, rig.harness)
	if unknown, unstored := counterValue(t, body, deliveredSeries(roleStopUnknownStatus)), counterValue(t, body, deliveredSeries(roleStopUnstoredStatus)); unknown != 1 || unstored != -1 {
		t.Fatalf("the delivery outcome counter counts %s %d and %s %d (-1: never counted), want 1 and none", roleStopUnknownStatus, unknown, roleStopUnstoredStatus, unstored)
	}
	p.mu.Lock()
	repeats := len(p.after)
	p.mu.Unlock()
	if repeats == 0 {
		t.Errorf("the stop made no keep of %s, want its repeat under the lost keep's id", p.item.EventID)
	}
	p.requireNoNewKeep(t)
	noException(t, probe)
}

// A held role message the listener's stop cannot keep either - the stream is full - leaves no copy
// anywhere the listener knows of, and ends under the stop rule: one ERROR line that names its
// event id, its message id and its role, with the reason held_at_shutdown, and one count. Its
// forwards failed on the connection, so the stream may hold one of them: the count is
// stop_unknown, and no exception is published. However many attempts the lane made while it held
// the message, it logged the hold at ERROR once: the row stops the listener only once the lane has
// held the message twice and started its third attempt.
func TestARoleMessageHeldAtShutdownThatCannotBeKeptIsLoggedAtError(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithStreamMaxBytes(fullStreamMaxBytes)))
	const (
		role   = "unkept-at-shutdown"
		holder = "ses_unkept_at_shutdown"
	)
	claimFor(t, harness, role, holder)
	var forwards atomic.Int32
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		forwards.Add(1)
		return errors.New("nats: connection closed")
	})
	cfg = wireTestRoleForwarder(t, cfg)
	handler := coreNATSDeliveryHandler(cfg)
	item, msg := laneMessage(t, role, "unkept-at-shutdown")
	probe := exceptionProbe(t, harness.client)

	handler(msg)
	testwait.Until(t, "the lane's third attempt at the held message", func() (int32, bool) {
		made := forwards.Load()
		return made, made >= 3
	})
	bustest.FillStream(t, harness.client)
	cfg.roleForwards.stopHolding()
	cfg.roleForwards.keepHeldNow()
	cfg.roleForwards.settled(t)

	logs := harness.logs.String()
	held := linesIn(logs, roleHeldLine, map[string]any{"event_id": item.EventID})
	if len(held) != 1 || held[0]["level"] != "ERROR" || held[0]["attempt"] != float64(1) {
		t.Fatalf("held lines %v after %d attempts, want one at ERROR for the first and none for the rest:\n%s", held, forwards.Load(), logs)
	}
	unkept := linesIn(logs, roleHeldUnkeptLine, map[string]any{"event_id": item.EventID})
	if len(unkept) != 1 || unkept[0]["level"] != "ERROR" || unkept[0]["reason"] != string(roleKeptAtShutdown) ||
		unkept[0]["delivery_status"] != roleStopUnknownStatus || unkept[0]["role"] != role || unkept[0]["msg_id"] != bus.KeptMsgID(item.DedupeKey, role) {
		t.Fatalf("the unkept lines for %s are %v, want one ERROR naming %s, delivery_status %s, role %s and msg_id %s:\n%s",
			item.EventID, unkept, roleKeptAtShutdown, roleStopUnknownStatus, role, bus.KeptMsgID(item.DedupeKey, role), logs)
	}
	body := metricsBody(t, harness)
	if unknown, unstored := counterValue(t, body, deliveredSeries(roleStopUnknownStatus)), counterValue(t, body, deliveredSeries(roleStopUnstoredStatus)); unknown != 1 || unstored != -1 {
		t.Fatalf("the delivery outcome counter counts %s %d and %s %d (-1: never counted), want 1 and none:\n%s",
			roleStopUnknownStatus, unknown, roleStopUnstoredStatus, unstored, body)
	}
	noException(t, probe)
	assertNothingKept(t, harness.client, role)
}

// A keep that a stream refuses for the message itself - a sealed stream, which no attempt gets
// past - ends the message as the same answer ends a forward (bus.StreamRefusesMessage), not as a
// keep that failed on NATS: the role lane gives a message to a role nobody claims up as no_holder,
// with its exception and no hold, and the publish route answers its 404 that keeps nothing, not
// the 503 that has its sender send again.
func TestAKeepASealedStreamRefusesEndsTheMessage(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "kept-on-a-sealed-stream"
	info, err := harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	config := info.Config
	config.Sealed = true
	if _, err := harness.client.JS().UpdateStream(&config); err != nil {
		t.Fatalf("seal the stream: %v", err)
	}
	cfg := wireTestRoleForwarder(t, harness.config)
	handler := coreNATSDeliveryHandler(cfg)
	item, msg := laneMessage(t, role, "kept-on-a-sealed-stream")
	probe := exceptionProbe(t, harness.client)

	handler(msg)
	assertDeliveryException(t, probe, item, "no_holder")
	cfg.roleForwards.settled(t)
	if held := countLogged(harness.logs.String(), roleHeldLine, item.EventID); held != 0 {
		t.Fatalf("a message whose keep a sealed stream refused was held %d times:\n%s", held, harness.logs.String())
	}

	deps := harness.publishDeps(t)
	delivery := *deps.delivery
	realKeep := delivery.keepPublish
	var keepAttempts atomic.Int32
	var keepSealed atomic.Bool
	delivery.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		keepAttempts.Add(1)
		ack, err := realKeep(ctx, subject, item, msgID, keep)
		if err != nil && bus.StreamRefusesMessage(err) {
			keepSealed.Store(true)
		}
		return ack, err
	}
	deps.delivery = &delivery
	recorder, _ := publishThrough(deps,
		`{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","source_session":"ses_sealed_keep_sender","message":"a sealed stream keeps nothing"}`)
	if keepAttempts.Load() == 0 || !keepSealed.Load() {
		t.Fatalf("publish to an unheld role on a sealed stream made %d keep attempt(s) (sealed refusal=%t), want the keep path to hit the sealed stream", keepAttempts.Load(), keepSealed.Load())
	}
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("publish to an unheld role on a sealed stream: status %d, body %s; want the 404 that keeps nothing", recorder.Code, recorder.Body.String())
	}
}

// A forward the stream refuses for the message itself is answered at once, and as a refusal: the
// publish route makes one forward and answers 409 under streamRefusedPrefix, recorded
// stream_refused, with no Retry-After. Retried to the send's window it would answer the 504 that
// a sender re-sends on, so a sealed stream would have every sender re-sending for as long as the
// stream stands. The count of forwards is what holds that: a route that retried the refusal makes
// more than one inside its window, whatever the box's load.
func TestAForwardASealedStreamRefusesIsAnsweredAtOnce(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "forward-on-a-sealed-stream"
		holder = "ses_sealed_forward"
	)
	claimFor(t, harness, role, holder)
	deps := harness.publishDeps(t)
	var forwards atomic.Int32
	delivery := *deps.delivery
	delivery.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		forwards.Add(1)
		return fmt.Errorf("%w: %w", bus.ErrForwardNotStored,
			&natsgo.APIError{Code: 400, ErrorCode: 10109, Description: "invalid operation on sealed stream"})
	})
	deps.delivery = &delivery

	recorder, _ := publishThrough(deps,
		`{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","message":"a sealed stream stores nothing"}`)

	if recorder.Code != http.StatusConflict || recorder.Header().Get("Retry-After") != "" {
		t.Fatalf("publish whose forward a sealed stream refused: status %d, Retry-After %q, body %s; want 409 with no Retry-After",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), streamRefusedPrefix) {
		t.Fatalf("the 409's body %q does not name the stream's refusal (%s)", recorder.Body.String(), streamRefusedPrefix)
	}
	if got := forwards.Load(); got != 1 {
		t.Fatalf("the route made %d forwards, want 1: a refusal is not retried", got)
	}
}

// A role message the lane takes once the listener stopped is kept at once, with no holder resolved
// (deliverRoleMessage): a message to a role nobody claims is kept under held_at_shutdown, not under
// the unclaimed a resolution would name.
func TestARoleMessageTakenAfterTheStopIsKeptWithoutAResolution(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "taken-after-the-stop"
	cfg := wireTestRoleForwarder(t, harness.config)
	handler := coreNATSDeliveryHandler(cfg)
	cfg.roleForwards.stopHolding()
	_, msg := laneMessage(t, role, "taken-after-the-stop")

	handler(msg)
	cfg.roleForwards.settled(t)

	kept := linesIn(harness.logs.String(), keptLine, map[string]any{"role": role})
	if len(kept) != 1 || kept[0]["reason"] != string(roleKeptAtShutdown) {
		t.Fatalf("the kept lines for role %s are %v, want one naming %s:\n%s", role, kept, roleKeptAtShutdown, harness.logs.String())
	}
}

// A role message the lane takes once the listener stopped, to a role token no claim can name, is
// refused by its keep under a rule (errRoleNotKeepable): it was never held, so it is given up as
// delivery_failed with its exception, not reported as a held message no keep could store.
func TestARoleMessageTakenAfterTheStopThatNoKeepTakesIsDeliveryFailed(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "legion-demo-Unkeepable-architect"
	cfg := wireTestRoleForwarder(t, harness.config)
	handler := coreNATSDeliveryHandler(cfg)
	cfg.roleForwards.stopHolding()
	item, msg := laneMessage(t, role, "unkeepable-after-the-stop")
	probe := exceptionProbe(t, harness.client)

	handler(msg)
	assertDeliveryException(t, probe, item, "delivery_failed")
	cfg.roleForwards.settled(t)

	logs := harness.logs.String()
	if strings.Contains(logs, roleHeldUnkeptLine) || countLogged(logs, roleKeepRefusedLine, item.EventID) != 1 {
		t.Fatalf("want one %q line and no %q line:\n%s", roleKeepRefusedLine, roleHeldUnkeptLine, logs)
	}
	assertNothingKept(t, harness.client, role)
}
