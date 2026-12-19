package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A failed read cannot decide whether the withdrawal mark or a takeover copy won.
// The lane must retain its pin and slot until a later read settles that question.
func withdrawalReadFailureKeepsTheCopiedForward(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role, message = "ses_markread_a", "ses_markread_b", "markread", "a takeover copy whose withdrawal read fails"
	previous := rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	next := rig.relayed(b, answerDone)
	held, release, _ := laneForwardsOf(rig, message)
	loseFirstAcknowledgementOf(rig, message, nil)

	copied := make(chan struct{})
	var copiedOnce sync.Once
	letWithdraw := func() { copiedOnce.Do(func() { close(copied) }) }
	t.Cleanup(letWithdraw)
	var reads, heldAtRecovery atomic.Int32
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
		beforeWithdraw: func(r string, _ uint64) {
			if r == role {
				<-copied
			}
		},
		keptMarkRead: func(r string, _ uint64) error {
			if r != role {
				return nil
			}
			if reads.Add(1) == 1 {
				return errors.New("the withdrawal mark's read did not answer")
			}
			heldAtRecovery.Store(int32(rig.cfg().roleForwards.outstanding()))
			return nil
		},
	})

	item := rig.onLane(role, message)
	testwait.Receive(t, "the first forward to wait before its store", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(roles.ForwardFenceAge + listenerLaneForwardTimeout)
	release()
	testwait.Eventually(t, "the former holder's relay to copy the frame before its withdrawal", func() bool {
		return keptCopiesOf(t, rig, role, item.EventID) == 1
	})
	letWithdraw()
	rig.cfg().roleForwards.settled(t)
	rig.idle(rig.cfg(), role)

	// Check the store first: treating the failed read as withdrawn makes a second copy here.
	requireOneCopyOn(t, rig, b, item.EventID, true, "the takeover copy after the failed withdrawal read")
	if reads.Load() < 2 || heldAtRecovery.Load() != 1 {
		t.Fatalf("the withdrawal had %d reads and held %d messages at recovery, want a repeated read with the one unsettled message still counted", reads.Load(), heldAtRecovery.Load())
	}
	oldFrames := rig.throughHandover(previous, a, role)
	frames := framesOf(rig.throughHandover(next, b, role), message)
	if len(frames) != 1 || frames[0].item.EventID != item.EventID {
		t.Fatalf("the current holder received the message under %v, want one relay delivery of %s", frameEvents(frames), item.EventID)
	}
	awaitAcked(t, rig.consumers, b, frames[0].seq)
	if got := framesOf(oldFrames, message); len(got) != 0 {
		t.Fatalf("the former holder received %d copies, want none", len(got))
	}
	requireOneCopyOn(t, rig, a, item.EventID, false, "the original forward after the failed withdrawal read")
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 0 {
		t.Fatalf("the kept lane holds %d withdrawal marks, want none: the takeover copy won", marks)
	}
}

// The publish route cannot answer a failed withdrawal read as a definite withdrawal.
// Its 503 asks the sender to retry; that resend reaches the new holder once under its own event id.
func withdrawalReadFailureAnswersUnavailable(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role, message = "ses_route_markread_a", "ses_route_markread_b", "route-markread", "a publish whose withdrawal read fails"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	next := rig.relayed(b, answerDone)
	body := keyedRoleMessage(t, role, crashSender, message)
	var reads atomic.Int32
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
		beforeWithdraw: func(r string, _ uint64) {
			if r == role {
				rig.sweep(rig.cfg(), role)
			}
		},
		keptMarkRead: func(r string, _ uint64) error {
			if r == role {
				reads.Add(1)
				return errors.New("the withdrawal mark's read did not answer")
			}
			return nil
		},
	})
	held, release := rig.holdForward(message)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the publish's forward to wait before its store", held)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(56 * time.Minute)
	release()
	first := testwait.Receive(t, "the publish's answer after the failed withdrawal read", answered)
	if reads.Load() == 0 {
		t.Fatal("the publish never read its withdrawal mark")
	}
	if first.Code != http.StatusServiceUnavailable {
		t.Errorf("the publish with an unread withdrawal answered %d %s, want 503 maybe_stored", first.Code, first.Body.String())
	} else {
		var refusal listenerwire.APIError
		if err := json.Unmarshal(first.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeMaybeStored || first.Header().Get("Retry-After") != "1" {
			t.Errorf("the unread withdrawal answered %s with Retry-After %q, want maybe_stored with Retry-After 1", first.Body.String(), first.Header().Get("Retry-After"))
		}
	}
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{})
	original := firstFrameOf(t, rig, a, message)
	retry := requireAnswered(t, "the resend once the withdrawal can be read", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), b)
	if retry.EventID == original.item.EventID {
		t.Fatalf("the resend names the original event %s, want its own event for the new holder", retry.EventID)
	}
	rig.sweep(rig.cfg(), role)
	rig.sweep(rig.cfg(), role)
	frames := framesOf(rig.throughHandover(next, b, role), message)
	var originalDeliveries, resendDeliveries int
	var last uint64
	for _, frame := range frames {
		last = max(last, frame.seq)
		switch frame.item.EventID {
		case original.item.EventID:
			originalDeliveries++
		case retry.EventID:
			resendDeliveries++
		default:
			t.Errorf("the new holder received unexpected event %s", frame.item.EventID)
		}
	}
	if originalDeliveries != 1 || resendDeliveries != 1 {
		t.Fatalf("the new holder received the takeover copy %d times and the resend %d times, want once each", originalDeliveries, resendDeliveries)
	}
	awaitAcked(t, rig.consumers, b, last)
	requireOneCopyOn(t, rig, b, retry.EventID, false, "the resend after the unread withdrawal")
}

// A duplicate can spend the rest of the hold bound reading its withdrawal mark.
// Observe actual publishes, not entry into forwardRole, which may itself refuse a start.
func withdrawalReadCrossesTheHoldBound(t *testing.T) {
	t.Parallel()
	const role, holder = "withdrawal-crosses-bound", "ses_withdrawal_crosses_bound"
	proxy := startStallProxy(t, testnats.URL(t))
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.url))
	r := newBoundRig(t, harness, role, holder, nil)
	r.item.IssuedAt = r.took.Add(-lateFrameAge).UnixMilli()
	r.msg.Data = marshalListenerEnvelope(t, r.item)
	forward := roleForward{item: r.item, sessionID: holder}
	subject := contracts.LegacyAgentSubject(holder)
	ack, err := harness.client.PublishStoredAck(testwait.Context(t), subject, forward.forwarded(), forward.msgID(subject))
	if err != nil || ack.Duplicate {
		t.Fatalf("store the frame the lane will meet: %+v, %v", ack, err)
	}
	moveRole(t, harness, role, "ses_withdrawal_crosses_bound_other")
	if withdrawn, err := withdrawLateForward(testwait.Context(t), r.cfg, role, holder, forward.forwarded(), ack.Sequence, bus.Keep{}); err != nil || !withdrawn {
		t.Fatalf("withdraw the stored frame before the role returns: withdrawn %t, error %v", withdrawn, err)
	}
	moveRole(t, harness, role, holder)

	reading := make(chan struct{})
	var readOnce sync.Once
	setTakeoverFaults(t, r.cfg, takeoverFaultSet{keptMarkRead: func(readRole string, _ uint64) error {
		if readRole == role {
			readOnce.Do(func() {
				r.now.Set(r.bound().Add(roleHoldFirst))
				close(reading)
			})
		}
		return nil
	}})
	proxy.stallWith(func(op natsClientOp) stallAct {
		if op.subject() == subject {
			r.mu.Lock()
			r.forwards = append(r.forwards, boundForward{at: r.now.Now(), window: listenerLaneForwardTimeout})
			r.mu.Unlock()
		}
		return stallPass
	})
	r.cfg.forwardRole = startRoleForward(harness.client, r.waits)
	r.cfg = wireTestRoleForwarder(t, r.cfg)
	t.Cleanup(func() {
		r.cfg.roleForwards.stopHolding()
		r.cfg.roleForwards.keepHeldNow()
		r.cfg.roleForwards.settled(t)
	})
	r.take()
	testwait.Receive(t, "the withdrawal read to move the clock past the hold bound", reading)
	r.awaitNextHold(t, "the refusal of the forward past the mark after the hold bound", 2*roleHoldFirst)
	requireUnresolvedAtTheBound(t, r, 1)
}

// A 10158 answer leaves an earlier publish unsettled. Its resend has the same hold bound.
// Swallow the first publish and answer its real inbox with that refusal, through the server.
func inProcessResendCrossesTheHoldBound(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	proxy := startStallProxy(t, uri)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.url))
	const role, holder = "in-process-crosses-bound", "ses_in_process_crosses_bound"
	r := newBoundRig(t, harness, role, holder, nil)
	r.cfg.forwardRole = startRoleForward(harness.client, r.waits)
	r.cfg = wireTestRoleForwarder(t, r.cfg)
	t.Cleanup(func() {
		r.cfg.roleForwards.stopHolding()
		r.cfg.roleForwards.keepHeldNow()
		r.cfg.roleForwards.settled(t)
	})
	inbox := make(chan string, 1)
	proxy.stallWith(func(op natsClientOp) stallAct {
		if op.subject() != contracts.LegacyAgentSubject(holder) {
			return stallPass
		}
		r.mu.Lock()
		r.forwards = append(r.forwards, boundForward{at: r.now.Now(), window: listenerLaneForwardTimeout})
		first := len(r.forwards) == 1
		r.mu.Unlock()
		if first {
			inbox <- op.reply()
			return stallSwallow
		}
		return stallPass
	})
	r.take()
	reply := testwait.Receive(t, "the first forward's reply inbox at the proxy", inbox)
	if err := harness.client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("install the first forward's reply subscription before its in-process answer: %v", err)
	}
	r.now.Set(r.bound().Add(roleHoldFirst))
	server := testnats.Connect(t, uri)
	t.Cleanup(server.Close)
	if err := server.Publish(reply, []byte(`{"error":{"code":409,"err_code":10158,"description":"duplicate message id is in process"}}`)); err != nil {
		t.Fatalf("answer the forward as still in process: %v", err)
	}
	if err := server.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the in-process answer: %v", err)
	}
	r.awaitNextHold(t, "the refusal of the in-process resend after the hold bound", 2*roleHoldFirst)
	requireUnresolvedAtTheBound(t, r, 1)
}

func requireUnresolvedAtTheBound(t *testing.T, r *boundRig, forwards int) {
	t.Helper()
	r.requireNoForwardPastTheBound(t)
	if held := r.cfg.roleForwards.outstanding(); held != 1 {
		t.Fatalf("the lane holds %d messages after refusing the attempt past the bound, want the one unsettled message", held)
	}
	if kept := countLogged(r.harness.logs.String(), keptLine, r.item.EventID); kept != 0 {
		t.Fatalf("the unsettled message was kept %d times, want no keep beside its possible forward", kept)
	}
	noException(t, r.probe)
	r.cfg.roleForwards.stopHolding()
	r.cfg.roleForwards.keepHeldNow()
	r.cfg.roleForwards.settled(t)
	logs := r.harness.logs.String()
	if kept := countLogged(logs, keptLine, r.item.EventID); kept != 0 {
		t.Fatalf("the stop kept the unsettled message %d times, want none", kept)
	}
	ends := linesIn(logs, roleHeldUnkeptLine, map[string]any{"event_id": r.item.EventID})
	if len(ends) != 1 || ends[0]["delivery_status"] != roleStopUnknownStatus {
		t.Fatalf("the unsettled message's stop lines are %v, want one %s end", ends, roleStopUnknownStatus)
	}
	if got := len(r.published()); got != forwards {
		t.Fatalf("the lane published %d forwards, want %d before the bound", got, forwards)
	}
	if copies := keptCopiesOf(t, &crashRig{t: t, ctx: testwait.Context(t), harness: r.harness}, r.role, r.item.EventID); copies != 0 {
		t.Fatalf("the kept lane holds %d copies of the unsettled message, want none", copies)
	}
	noException(t, r.probe)
}

// A forward past a mark needs the same late-store judgement as the first forward.
// Keep the former holder's relay behind the judgement so it cannot win the withdrawal race.
func lateForwardPastAMarkReachesTheCurrentHolder(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const a, b, role, message = "ses_pastmark_a", "ses_pastmark_b", "pastmark", "a forward past a mark stored after another move"
	previous := rig.relayed(a, answerDone)
	rig.claim(rig.mux, a, role)
	next := rig.relayed(b, answerDone)
	firstHeld, pastHeld := make(chan struct{}), make(chan struct{})
	firstGate, pastGate := make(chan struct{}), make(chan struct{})
	var firstOnce, pastOnce sync.Once
	letFirst := func() { firstOnce.Do(func() { close(firstGate) }) }
	letPast := func() { pastOnce.Do(func() { close(pastGate) }) }
	t.Cleanup(letFirst)
	t.Cleanup(letPast)
	var forwards atomic.Int32
	hold := func(item contracts.Envelope) {
		if item.PayloadSummary != message || item.KeptAt != nil {
			return
		}
		switch forwards.Add(1) {
		case 1:
			close(firstHeld)
			<-firstGate
		case 3:
			close(pastHeld)
			<-pastGate
		}
	}
	rig.hold.Store(&hold)

	relayCopying, marked, judged := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var relayOnce, markedOnce, judgedOnce, backOnce sync.Once
	letCopy := func() { markedOnce.Do(func() { close(marked) }) }
	letPastCopy := func() { judgedOnce.Do(func() { close(judged) }) }
	t.Cleanup(letCopy)
	t.Cleanup(letPastCopy)
	var firstSequence atomic.Uint64
	var claimedBack atomic.Int32
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{
		relayCopy: func(r string, seq uint64) error {
			if r != role {
				return nil
			}
			firstSequence.CompareAndSwap(0, seq)
			if seq == firstSequence.Load() {
				relayOnce.Do(func() { close(relayCopying) })
				<-marked
			} else {
				<-judged
			}
			return nil
		},
		withdrawPublish: func(r string) error {
			if r == role {
				backOnce.Do(func() {
					<-relayCopying
					claimedBack.Store(int32(rig.claimThrough(rig.mux, a, role, "").Code))
				})
			}
			return nil
		},
	})
	item := rig.onLane(role, message)
	testwait.Receive(t, "the original forward to wait", firstHeld)
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(roles.ForwardFenceAge + listenerLaneForwardTimeout)
	letFirst()
	testwait.Eventually(t, "the first frame's withdrawal mark to stand", func() bool {
		return withdrawalMarks(t, rig, role, item.EventID) == 1
	})
	letCopy()
	testwait.Receive(t, "the forward past the withdrawal mark to wait before its store", pastHeld)
	if code := claimedBack.Load(); code != http.StatusOK {
		t.Fatalf("the claim back answered %d, want 200", code)
	}
	rig.claim(rig.mux, b, role)
	rig.idle(rig.cfg(), role)
	rig.clock.advance(takeoverRecordLife + roleWakeInterval)
	for range 3 {
		rig.sweep(rig.cfg(), role)
		allFinished := true
		for _, record := range rig.records(role, a) {
			allFinished = allFinished && record.Finished
		}
		if allFinished {
			break
		}
	}
	for _, record := range rig.records(role, a) {
		if !record.Finished {
			t.Fatalf("the takeover record did not finish while the forward past the mark waited: %+v", record)
		}
	}
	letPast()
	rig.cfg().roleForwards.settled(t)
	letPastCopy()
	var last uint64
	for _, stored := range copiesOn(rig, a, item.EventID) {
		last = max(last, stored.seq)
	}
	awaitAcked(t, rig.consumers, a, last)
	oldFrames := rig.throughHandover(previous, a, role)
	frames := framesOf(rig.throughHandover(next, b, role), message)
	if len(frames) != 1 || frames[0].item.EventID != item.EventID {
		t.Fatalf("the current holder received %d copies after the forward past the mark was stored late, want one of %s; frames %v", len(frames), item.EventID, frameEvents(frames))
	}
	awaitAcked(t, rig.consumers, b, frames[0].seq)
	if got := framesOf(oldFrames, message); len(got) != 0 {
		t.Fatalf("the former holder relayed %d withdrawn copies, want none", len(got))
	}
	requireOneCopyOn(t, rig, b, item.EventID, false, "the current holder's forward past the late store")
}

// A prompt frame can also have a withdrawal mark: its pinned holder had no record.
// Leave the claim's background walk for later so only the HTTP publish can deliver this retry.
func promptWithdrawalRetryReachesTheReturningHolder(t *testing.T) {
	t.Parallel()
	rig, _ := newLateForwardRig(t)
	const holder, role, message = "ses_prompt_withdrawn", "prompt-withdrawn", "a prompt withdrawn frame retried through HTTP"
	rig.gone(holder)
	if answer := rig.claimThrough(rig.away, holder, role, lateForwardProcess); answer.Code != http.StatusOK {
		t.Fatalf("claim the role before its holder goes: %d %s", answer.Code, answer.Body.String())
	}
	body := keyedRoleMessage(t, role, crashSender, message)
	var request struct {
		Key string `json:"idempotency_key"`
	}
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	item.DedupeKey, item.SourceSession = bus.PublishDedupePrefix+request.Key, crashSender
	proceed := make(chan struct{})
	var proceedOnce sync.Once
	letProceed := func() { proceedOnce.Do(func() { close(proceed) }) }
	t.Cleanup(letProceed)
	loseFirstAcknowledgementOf(rig, message, func() { <-proceed })
	if err := rig.lane.Publish(item.Topic, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("publish the keyed message on the role lane: %v", err)
	}
	frame := rig.awaitStored(contracts.LegacyAgentSubject(holder), item.EventID, "the prompt forward before the holder's record goes")
	releaseRoleThrough(t, rig.away, rig.harness.registry, holder, role, lateForwardProcess)
	deleteSessionRecord(t, rig, holder)
	letProceed()
	rig.cfg().roleForwards.settled(t)
	if frameStoredLate(frame.item, rig.storedAt("", frame.seq, frame.at)) {
		t.Fatal("the setup stored a late frame, want a prompt no-record withdrawal")
	}
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 1 {
		t.Fatalf("the no-record withdrawal left %d marks, want one", marks)
	}
	back := startSessionStandIn(t, rig.url, holder, answerDone)
	rig.register(rig.mux, holder, "epoch-2")
	awaitAcked(t, rig.consumers, holder, frame.seq)
	if got := framesOf(rig.throughHandover(back, holder, role), message); len(got) != 0 {
		t.Fatalf("the returning session relayed %d withdrawn frames before the retry, want none", len(got))
	}
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role }})
	rig.claim(rig.mux, holder, role)
	rig.idle(rig.cfg(), role)
	answer := requireAnswered(t, "the HTTP retry of the prompt withdrawn frame", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), holder)
	frames := framesOf(rig.throughHandover(back, holder, role), message)
	if len(frames) != 1 || frames[0].item.EventID != answer.EventID {
		t.Fatalf("the publish answered 200 for %s but its holder received %d relay deliveries before the marker, want one; frames %v", answer.EventID, len(frames), frameEvents(frames))
	}
	awaitAcked(t, rig.consumers, holder, frames[0].seq)
}

// The callback's message remains in Subscription.Pending until the callback returns.
// A keep on the main connection can succeed after the lane connection's drain has ended.
func activeHandlerKeepIsNotUntaken(t *testing.T) {
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	holdDeliveryBounds(&cfg)
	const role, messages = "active-keep-after-drain", 5
	keeping, resume := make(chan struct{}), make(chan struct{})
	var keepOnce, resumeOnce sync.Once
	letKeep := func() { resumeOnce.Do(func() { close(resume) }) }
	publish := cfg.keepPublish
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		if subject == bus.KeptRoleSubject(role) {
			keepOnce.Do(func() {
				close(keeping)
				<-resume
			})
		}
		return publish(ctx, subject, item, msgID, keep)
	}
	cfg = wireTestRoleForwarder(t, cfg)
	first := newEnvelope("agent", contracts.RoleTopicPrefix+role, "the keep running when the drain ends")
	handler, handled := returnedFor(coreNATSDeliveryHandler(cfg), first.EventID)
	lane := laneOnHarness(t, harness, handler, cfg.roleForwards)
	t.Cleanup(letKeep)
	publisher := testnats.Connect(t, harness.client.Conn.ConnectedUrl())
	t.Cleanup(publisher.Close)
	probe := exceptionProbe(t, harness.client)
	if err := publisher.Publish(first.Topic, marshalListenerEnvelope(t, first)); err != nil {
		t.Fatalf("publish the message its handler keeps: %v", err)
	}
	for i := 1; i < messages; i++ {
		publishRoleMessage(t, publisher, role, fmt.Sprintf("a message never taken %d", i))
	}
	if err := publisher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the role messages before the drain: %v", err)
	}
	testwait.Receive(t, "the running handler to wait in its keep", keeping)
	testwait.Eventually(t, "the lane subscription to receive every message", func() bool {
		return lane.client.Conn.Stats().InMsgs >= messages
	})
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		lane.drain(cfg.logger, time.Second)
	}()
	testwait.Eventually(t, "the lane drain to report the messages left in its subscription while the active keep still waits", func() bool {
		return len(linesIn(harness.logs.String(), roleLaneUndrainedLine, nil)) == 1
	})
	letKeep()
	testwait.Receive(t, "the active handler to finish its keep after the lane drain", handled)
	testwait.Receive(t, "the role lane's drain to finish", drained)
	logs := harness.logs.String()
	if kept := countLogged(logs, keptLine, first.EventID); kept != 1 {
		t.Fatalf("the active message has %d kept lines, want one after the lane drain", kept)
	}
	if copies := storedOnSubjects(t, harness.client, bus.KeptRoleSubject(role), role); copies != 1 {
		t.Fatalf("the active message left %d kept copies, want one", copies)
	}
	undrained := linesIn(logs, roleLaneUndrainedLine, nil)
	if len(undrained) != 1 || undrained[0]["pending"] != float64(messages-1) {
		t.Fatalf("the drain counted %v, want only the %d messages never taken, not the active message whose keep succeeded", undrained, messages-1)
	}
	body := metricsBody(t, harness)
	if untaken := counterValue(t, body, deliveredSeries(roleStopUntakenStatus)); untaken != messages-1 {
		t.Fatalf("the delivery counter counts %d untaken, want %d messages never taken", untaken, messages-1)
	}
	noException(t, probe)
}

// A late frame of a message that no withdrawal mark withdrew, on the agent subject of the session
// the role's claim still names, is that session's one delivery of the message (spec R5: one stored
// copy on the holder's agent subject, relayed once). The frame was stored under the lane's own
// forward id before the lane met the message, as a listener of an older build or one that stopped
// leaves it, and the listener reads it as stored late for its issued_at (crashRig.storedAt, the
// store-time seam of the late-frame rows). The holder's session is relayed by this listener and
// holds the role throughout. The lane's first, unpinned forward meets that frame as a duplicate
// (judgeStoredForward, forwardPastLateFrame), and the late judgement (lateFrameWithdrawn) copies
// it to the role's kept lane and finds no mark. The row reads first what the holder's session
// consumer receives, up to a marker once no handover runs (crashRig.throughHandover), and then
// what stands on the holder's subject and on the kept lane.
func lateUnmarkedFrameReachesItsClaimedHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const holder, role, message = "ses_late_unmarked", "late-unmarked", "a late earlier frame no mark withdrew"
	standIn := rig.relayed(holder, answerDone)
	rig.claim(rig.mux, holder, role)
	rig.idle(rig.cfg(), role)

	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, message)
	earlierForward := roleForward{item: item, sessionID: holder}
	subject := contracts.LegacyAgentSubject(holder)
	earlier, err := rig.harness.client.PublishStoredAck(rig.ctx, subject, earlierForward.forwarded(), earlierForward.msgID(subject))
	if err != nil || earlier.Duplicate {
		t.Fatalf("store the earlier frame on %s: %+v, %v", subject, earlier, err)
	}
	// The listener reads this frame as stored lateFrameAge after its issued_at.
	rig.storeOffsets.Store(earlier.Sequence, time.Duration(lateFrameAge))

	held, release, forwards := laneForwardsOf(rig, message)
	if err := rig.lane.Publish(item.Topic, marshalListenerEnvelope(t, item)); err != nil {
		t.Fatalf("publish the message on the role lane: %v", err)
	}
	if err := rig.lane.Flush(); err != nil {
		t.Fatalf("flush the role lane's publish: %v", err)
	}
	testwait.Receive(t, "the lane's forward to "+holder+" to reach the hold", held)
	release()
	rig.cfg().roleForwards.settled(t)

	// 1. What the holder's session consumer receives for the event.
	got := framesOf(rig.throughHandover(standIn, holder, role), message)
	t.Logf("%s's session consumer received the event %d times: %v", holder, len(got), frameEvents(got))
	if len(got) != 1 || got[0].item.EventID != item.EventID {
		t.Errorf("%s's session consumer received the message under %v, want exactly once, under %s", holder, frameEvents(got), item.EventID)
	}
	// 2. What stands on the holder's agent subject, and on the role's kept lane.
	copies := copiesOn(rig, holder, item.EventID)
	shown := make([]string, len(copies))
	for i, stored := range copies {
		shown[i] = fmt.Sprintf("seq %d kept_at %t", stored.seq, stored.item.KeptAt != nil)
	}
	kept, marks := keptCopiesOf(t, rig, role, item.EventID), withdrawalMarks(t, rig, role, item.EventID)
	t.Logf("the stream holds %d frames of %s on %s's subject (%v), and %d copies and %d withdrawal marks of it on role %s's kept lane",
		len(copies), item.EventID, holder, shown, kept, marks, role)
	if len(copies) != 1 || copies[0].seq != earlier.Sequence {
		t.Errorf("the stream holds %d frames of %s on %s's subject (%v), want one, the earlier frame at seq %d", len(copies), item.EventID, holder, shown, earlier.Sequence)
	}
	if marks != 0 {
		t.Errorf("role %s's kept lane holds %d withdrawal marks of %s, want none: the claim named %s throughout", role, marks, item.EventID, holder)
	}
	if kept > 1 {
		t.Errorf("role %s's kept lane holds %d copies of %s, want at most the late judgement's one", role, kept, item.EventID)
	}
	if n := forwards.Load(); n != 1 {
		t.Errorf("the lane made %d forwards of the message, want 1: the first, which met the earlier frame", n)
	}
}
