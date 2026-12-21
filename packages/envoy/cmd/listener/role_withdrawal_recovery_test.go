package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runWithdrawalRecoveryCases(t *testing.T) {
	t.Helper()
	for _, name := range []string{"named_dispatch_recovery_before_kept_drain", "named_dispatch_kept_drain_before_recovery"} {
		t.Run(name, func(t *testing.T) {
			rig := newCrashRig(t)
			const a, b, role, key = "ses_named_original", "ses_named_current", "named-recovery", "named-event"
			rig.gone(a)
			rig.gone(b)
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
			production := os.Getenv("WITHDRAWAL_MARK_SOURCE") == "production"
			if production {
				// The production setup hands the role back, which the release route does for the
				// process instance that claimed it.
				if recorder := rig.claimThrough(rig.away, a, role, lateForwardProcess); recorder.Code != http.StatusOK {
					t.Fatalf("%s claims %s: status %d %s; want 200", a, role, recorder.Code, recorder.Body.String())
				}
			} else {
				rig.claim(rig.away, a, role)
			}
			first := indexMarkedSend(t, rig, a, role, key)
			if first.Code != http.StatusOK {
				t.Fatalf("initial marked send: %d %s", first.Code, first.Body.String())
			}
			original, err := rig.harness.client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(a))
			if err != nil {
				t.Fatal(err)
			}
			var e1 contracts.Envelope
			if err := json.Unmarshal(original.Data, &e1); err != nil {
				t.Fatal(err)
			}
			if production {
				productionPromptWithdrawal(t, rig, a, role, original, e1)
				subject, _ := withdrawalIndexSubject(role, original.Sequence)
				stored, found, err := rig.harness.client.ExactStoredMessage(testwait.Context(t), subject)
				if err != nil || !found {
					t.Fatalf("production prompt withdrawal did not store its fact: found=%t %v", found, err)
				}
				storedAt := rig.cfg().takeoverFaults.frameStoredAt(original.Subject, original.Sequence, original.Time)
				if _, err := decodeWithdrawalFact(stored, e1, role, original.Sequence, storedAt); err != nil {
					t.Fatal(err)
				}
			} else {
				indexFixture(t, rig.harness.client, rig.cfg().takeoverFaults, original, nil)
			}
			release, ok := rig.cfg().roleKeepDrains.hold(testwait.Context(t), role)
			if !ok {
				t.Fatal("hold the kept drain's write order")
			}
			release = sync.OnceFunc(release)
			t.Cleanup(release)
			rig.claim(rig.away, b, role)
			keptAnswer := indexMarkedSend(t, rig, a, role, key)
			if keptAnswer.Code != http.StatusAccepted {
				t.Fatalf("moved marked send: %d %s", keptAnswer.Code, keptAnswer.Body.String())
			}
			kept, err := rig.harness.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role))
			if err != nil {
				t.Fatal(err)
			}
			var e2 contracts.Envelope
			if err := json.Unmarshal(kept.Data, &e2); err != nil {
				t.Fatal(err)
			}
			if e1.EventID == e2.EventID || e1.DedupeKey != e2.DedupeKey || e2.KeptAt != nil {
				t.Fatalf("not two envelopes of one named event: original=%+v kept=%+v", e1, e2)
			}
			records, err := rig.cfg().client.TakeoverRecords(testwait.Context(t), role)
			if err != nil || len(records) != 1 {
				t.Fatalf("takeover records: %+v %v", records, err)
			}
			if name == "named_dispatch_kept_drain_before_recovery" {
				release()
				rig.idle(rig.cfg(), role)
			}
			result, err := runTakeoverPass(testwait.Context(t), rig.cfg(), records[0])
			if err != nil || result.record.Record.Next <= original.Sequence {
				t.Fatalf("validated recovery did not advance past the withdrawn original: next=%d original=%d err=%v", result.record.Record.Next, original.Sequence, err)
			}
			if name == "named_dispatch_recovery_before_kept_drain" {
				release()
				rig.idle(rig.cfg(), role)
			}
			copies := rig.stored(contracts.LegacyAgentSubject(b))
			if len(copies) != 1 {
				t.Fatalf("named event stored %d canonical holder copies, want one", len(copies))
			}
			winner := e1
			if name == "named_dispatch_kept_drain_before_recovery" {
				winner = e2
			}
			actual, err := rig.harness.client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(b))
			if err != nil {
				t.Fatal(err)
			}
			forward := roleForward{item: winner, sessionID: b}
			if actual.MsgID != forward.msgID(actual.Subject) || copies[0].item.EventID != winner.EventID {
				t.Fatalf("wrong canonical stored winner: %+v want event=%s id=%s", actual, winner.EventID, forward.msgID(actual.Subject))
			}
			stand := rig.relayed(b, answerDone)
			got := framesOf(rig.throughMarker(stand, b), "the named role event")
			if len(got) != 1 || got[0].item.EventID != winner.EventID {
				t.Fatalf("actual consumer received %v, want winner %s exactly once", frameEvents(got), winner.EventID)
			}
			old := rig.relayed(a, answerDone)
			if got := framesOf(rig.throughMarker(old, a), "the named role event"); len(got) != 0 {
				t.Fatalf("withdrawn original was delivered: %v", frameEvents(got))
			}
			awaitAcked(t, rig.consumers, a, original.Sequence)
			cursor, err := rig.cfg().client.ReadKeptRoleCursor(testwait.Context(t), role)
			if err != nil || cursor.Cursor.Kept < kept.Sequence {
				t.Fatalf("kept cursor did not finish the canonical duplicate: %+v %v", cursor, err)
			}
			if strings.Contains(rig.harness.logs.String(), "dead letter") {
				t.Fatal("canonical duplicate produced a false dead letter")
			}
		})
	}
	t.Run("event_id_root_recovery", func(t *testing.T) {
		for _, order := range []string{"relay_before_kept_walk", "kept_walk_before_relay", "forward_past_before_relay"} {
			t.Run(order, func(t *testing.T) { runEventRootRecovery(t, order) })
		}
	})
	t.Run("timed_original_recovery", runTimedOriginalRecovery)
	for _, name := range []string{"recovery crosses the resolution fence", "recovery past the fence keeps a holder that still holds the role", "an edge listener's recovery past the fence stays unsettled"} {
		t.Run(name, func(t *testing.T) { runRecoveryResolutionFence(t, name) })
	}
	for _, name := range []string{"late duplicate winner the holder read", "late duplicate winner the holder has not read"} {
		t.Run(name, func(t *testing.T) { runLateDuplicateWinner(t, name == "late duplicate winner the holder read") })
	}
	t.Run("marked_late_recovery_winner", runMarkedLateRecoveryWinner)
	t.Run("fence_return_late_winner", func(t *testing.T) {
		for _, order := range []string{"mark_first", "copy_first"} {
			t.Run(order, func(t *testing.T) { runFenceReturnLateWinner(t, order == "mark_first") })
		}
	})
	t.Run("consumed_while_away", func(t *testing.T) {
		t.Run("fresh_late_winner", func(t *testing.T) { runConsumedWhileAway(t, false) })
		t.Run("fence_return", func(t *testing.T) { runConsumedWhileAway(t, true) })
	})
}

// runTimedOriginalRecovery recovers a withdrawn prompt original its holder's subject holds with
// the keep headers of a send that asked for two hours (bus.KeepFor). A takeover pass meets the
// original, its valid fact withdraws it, and recovery forwards it to the role's live holder: the
// replacement on that holder's agent subject carries the original's keep headers (bus.KeepOf). The
// role then moves on, and the next takeover pass copies the unread replacement to the role's
// 2-hour lane, the lane of its keep, and to no other, and the role's last holder receives the
// message once.
func runTimedOriginalRecovery(t *testing.T) {
	rig := newCrashRig(t)
	const holder, next, last, role = "ses_timed_original", "ses_timed_replacement", "ses_timed_last", "timed-recovery"
	timed := keptLane{role: role, keepFor: 2 * time.Hour}
	rig.gone(holder)
	rig.gone(next)
	rig.gone(last)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	rig.claim(rig.away, holder, role)
	ctx := testwait.Context(t)
	client := rig.cfg().client
	item, original := indexOriginalKeptFor(t, client, holder, role, timed.keepFor)
	indexFixture(t, client, rig.cfg().takeoverFaults, original, nil)
	pass := func(previous string) {
		t.Helper()
		records, err := client.TakeoverRecords(ctx, role)
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range records {
			if record.Record.Previous != previous {
				continue
			}
			if _, err := runTakeoverPass(ctx, rig.cfg(), record); err != nil {
				t.Fatalf("the takeover pass of %s's subject: %v", previous, err)
			}
			return
		}
		t.Fatalf("no takeover record of role %s names %s: %+v", role, previous, records)
	}
	rig.claim(rig.away, next, role)
	pass(holder)
	replacements := rig.stored(contracts.LegacyAgentSubject(next))
	if len(replacements) != 1 || replacements[0].item.EventID != item.EventID {
		t.Fatalf("recovery stored %d frames on %s's subject, want one replacement of event %s", len(replacements), next, item.EventID)
	}
	replacement, err := client.JS().GetMsg(bus.Stream, replacements[0].seq)
	if err != nil {
		t.Fatal(err)
	}
	if keep := bus.KeepOf(replacement.Header); keep != original.Keep {
		t.Fatalf("the replacement on %s's subject keeps %+v, want the original's keep %+v", next, keep, original.Keep)
	}
	rig.claim(rig.away, last, role)
	pass(next)
	ofEvent := func(stored bus.StoredMessage) bool {
		frame, err := readRoleFrame(stored.Data)
		return err == nil && frame.envelope().EventID == item.EventID
	}
	onTimed, onDefault := countStoredMatching(t, client, timed.subject(), ofEvent), countStoredMatching(t, client, bus.KeptRoleSubject(role), ofEvent)
	if onTimed != 1 || onDefault != 0 {
		t.Fatalf("the takeover copied the replacement %d times to %s and %d times to %s, want once, to the lane of its keep", onTimed, timed.subject(), onDefault, bus.KeptRoleSubject(role))
	}
	runKeptRoleDrain(ctx, rig.cfg(), role)
	stand := rig.relayed(last, answerDone)
	if got := framesOf(rig.throughHandover(stand, last, role), item.PayloadSummary); len(got) != 1 || got[0].item.EventID != item.EventID {
		t.Fatalf("%s, the role's last holder, received %v, want event %s once", last, frameEvents(got), item.EventID)
	}
}

// runEventRootRecovery recovers a withdrawn prompt original that a role-lane forward stored under
// its event-id root (roleForward.msgID: the name of a forward whose key its sender chose, a key
// that names no upstream event). The real session relay and the real kept walk meet it in each
// order, and once with a forward past the original already stored under the original's own
// forward key, as a kept walk that withdraws prompt originals stores it. Recovery removes exactly
// the one routing prefix, so every path settles on one stored replacement under the forward key
// the role lane gave the original, and the recipient gets it once.
func runEventRootRecovery(t *testing.T, order string) {
	t.Helper()
	rig := newCrashRig(t)
	const holder, role, message = "ses_event_root", "event-root", "the event-root role event"
	rig.gone(holder)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	rig.claim(rig.away, holder, role)
	ctx := testwait.Context(t)
	fields := roleMessage(role, crashSender, message)
	fields["idempotency_key"] = "an-arbitrary-sender-key"
	item := publishedEnvelope(t, string(mustJSON(t, fields)))
	if contracts.DedupeKeyNamesTheUpstreamEvent(item) {
		t.Fatalf("the row's key %q names its upstream event, so a role-lane forward would be named by the key", item.DedupeKey)
	}
	// The original as the role lane forwards it to the holder (roleForward.forwarded and msgID),
	// an explicitly identified fixture.
	forward := roleForward{item: item, sessionID: holder}
	subject := contracts.LegacyAgentSubject(holder)
	ack, err := rig.cfg().client.PublishStoredAck(ctx, subject, forward.forwarded(), forward.msgID(subject))
	if err != nil {
		t.Fatal(err)
	}
	original, err := readStoredAt(ctx, rig.cfg().client, subject, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if original.MsgID != bus.ForwardMsgID(item.EventID, subject) {
		t.Fatalf("the original is stored under %q, want its event-id root %q", original.MsgID, bus.ForwardMsgID(item.EventID, subject))
	}
	indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
	kept, err := rig.cfg().client.PublishStoredAck(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role))
	if err != nil {
		t.Fatal(err)
	}
	past := withdrawnForwardMsgID(original.MsgID, original.Sequence)
	var stand *sessionStandIn
	var got []relayedFrame
	relay := func() {
		stand = rig.relayed(holder, answerDone)
		got = append(got, framesOf(rig.throughHandover(stand, holder, role), message)...)
	}
	walk := func() {
		// A walk whose recovery does not settle fails, and its handover waits out a pause on its
		// clock: the drain runs on a fake clock, and the row reads the lane's cursor once the
		// handover returned or armed that pause.
		clk := clocktest.New(time.Now())
		cfg := rig.cfg()
		cfg.clock = clk
		handover, stop := context.WithCancel(ctx)
		ended := startDrain(handover, cfg, role, time.Now)
		end := endedOrPaused(t, clk, roleKeepDrainRetryPause, ended)
		stop()
		if end.paused {
			testwait.Receive(t, "the paused kept handover to end", ended)
		}
		cursor, err := rig.cfg().client.ReadKeptRoleCursor(ctx, role)
		if err != nil || cursor.Cursor.Kept < kept.Sequence {
			t.Fatalf("the kept walk did not settle on the stored replacement: cursor=%+v err=%v paused=%t", cursor, err, end.paused)
		}
	}
	switch order {
	case "relay_before_kept_walk":
		relay()
		walk()
	case "kept_walk_before_relay":
		walk()
		relay()
	case "forward_past_before_relay":
		frame, err := readRoleFrame(original.Data)
		if err != nil {
			t.Fatal(err)
		}
		// The original's own envelope under the next id of its chain, as a kept walk forwards
		// past a withdrawn original (forwardPastLateFrame's withdrawn hop).
		if _, err := rig.cfg().client.PublishStoredAck(ctx, subject, frame.envelope(), past); err != nil {
			t.Fatal(err)
		}
		relay()
		walk()
	}
	got = append(got, framesOf(rig.throughMarker(stand, holder), message)...)
	keys := make([]string, len(got))
	for i, frame := range got {
		keys[i] = frame.item.DedupeKey
	}
	if len(got) != 1 || got[0].item.EventID != item.EventID || got[0].item.DedupeKey != forward.forwarded().DedupeKey || got[0].seq == original.Sequence {
		t.Fatalf("the recipient got %v under keys %q, want one replacement of event %s under the forward key %q", frameEvents(got), keys, item.EventID, forward.forwarded().DedupeKey)
	}
	ofEvent := func(stored bus.StoredMessage) bool {
		frame, err := readRoleFrame(stored.Data)
		return err == nil && frame.envelope().EventID == item.EventID
	}
	replacements := countStoredMatching(t, rig.cfg().client, subject, func(stored bus.StoredMessage) bool { return stored.MsgID == past })
	if events := countStoredMatching(t, rig.cfg().client, subject, ofEvent); replacements != 1 || events != 2 || got[0].seq <= original.Sequence {
		t.Fatalf("relay and walk did not settle on one stored replacement: %d stored under %s, %d copies of the event, delivered at %d", replacements, past, events, got[0].seq)
	}
	if floor := processedAckFloor(t, rig, holder); floor < original.Sequence {
		t.Fatalf("the relay did not acknowledge the recovered original: floor=%d original=%d", floor, original.Sequence)
	}
}

// runRecoveryResolutionFence holds the live session snapshot inside recovery's resolution.
// The resolution must not acquire a fresh fence when that old snapshot finally returns.
func runRecoveryResolutionFence(t *testing.T, name string) {
	t.Helper()
	edge := name == "an edge listener's recovery past the fence stays unsettled"
	stillHolds := name == "recovery past the fence keeps a holder that still holds the role"
	rig := newCrashRig(t, func(s *crashRigSettings) {
		if edge {
			s.edge = &edgeGrant{}
		}
	})
	const origin, holder, next, role = "ses_fence_original", "ses_fence_resolved", "ses_fence_current", "recovery-fence"
	rig.gone(origin)
	rig.gone(holder)
	rig.gone(next)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	cfg, ctx := rig.cfg(), testwait.Context(t)
	claimMux, passCfg := rig.away, cfg
	if edge {
		hubDeps, hubMux := rig.listenerOn(rig.url, "hub-machine")
		claimMux, passCfg = hubMux, *hubDeps.delivery
	}
	rig.claim(claimMux, origin, role)
	item, original := indexOriginal(t, cfg.client, origin, role)
	indexFixture(t, cfg.client, cfg.takeoverFaults, original, nil)
	rig.claim(claimMux, holder, role)
	held, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	var paused sync.Once
	var started atomic.Bool
	setTakeoverFaults(t, cfg, takeoverFaultSet{
		skipClaimHandover: func(string) bool { return true },
		recoveryHolderLive: func(r, h string) {
			if r == role && h == holder {
				paused.Do(func() {
					started.Store(true)
					close(held)
					<-gate
				})
			}
		},
		withdrawalRead: func(r string, seq uint64) error {
			if edge && r == role && seq == original.Sequence && started.Load() {
				// Keep a later redelivery from replacing this row's first, unsettled attempt.
				return errors.New("the first edge recovery is the attempt under observation")
			}
			return nil
		},
	})
	old := rig.relayed(origin, answerDone)
	testwait.Receive(t, "recovery's live holder snapshot before its resolution returns", held)
	if !stillHolds {
		storeSessionHeartbeat(t, cfg.client, holder, rig.harness.sessionClock.Now().Add(-session.GoneHorizon-time.Minute))
		rig.claim(claimMux, next, role)
	}
	rig.clock.advance(takeoverRecordLife + time.Minute)
	if !stillHolds {
		records, err := passCfg.client.TakeoverRecords(ctx, role)
		if err != nil {
			t.Fatal(err)
		}
		finished := false
		for _, record := range records {
			if record.Record.Previous != holder {
				continue
			}
			result, err := runTakeoverPass(ctx, passCfg, record)
			if err != nil || !result.record.Record.Finished {
				t.Fatalf("the former holder's takeover record did not finish before the replacement: %+v %v", result.record, err)
			}
			finished = true
		}
		if !finished {
			t.Fatal("no takeover record names the resolved former holder")
		}
	}
	type progress struct {
		stored bool
		frames []relayedFrame
	}
	steps := make(chan progress, 2)
	finalGate := make(chan struct{})
	releaseFinal := sync.OnceFunc(func() { close(finalGate) })
	defer releaseFinal()
	var forwards atomic.Int32
	wantForward := int32(2)
	if stillHolds {
		wantForward = 1
	}
	rig.afterStoreOf(func(_ contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if !edge && forwards.Add(1) == wantForward {
			steps <- progress{stored: true}
			<-finalGate
		}
		return ack, nil
	})
	go func() { steps <- progress{frames: rig.throughMarker(old, origin)} }()
	release()
	first := testwait.Receive(t, "the final replacement's store or the original reader's completed attempt", steps)
	if first.stored {
		info, err := rig.consumers.Info(ctx, origin)
		if err != nil {
			t.Fatal(err)
		}
		if info.AckFloor.Stream >= original.Sequence {
			t.Fatal("the original was acknowledged before the final replacement was accepted")
		}
		releaseFinal()
		first = testwait.Receive(t, "the original reader after the final replacement's acceptance", steps)
	}
	if got := framesOf(first.frames, item.PayloadSummary); len(got) != 0 {
		t.Fatalf("the withdrawn original reached its old recipient: %v", frameEvents(got))
	}
	if edge {
		if floor := processedAckFloor(t, rig, origin); floor >= original.Sequence {
			t.Fatalf("an edge recovery past the fence acknowledged the unsettled original: floor=%d original=%d", floor, original.Sequence)
		}
		if marks := legacyWithdrawalMarks(t, rig, role, item.EventID); marks != 0 {
			t.Fatalf("an edge recovery wrote %d withdrawal marks", marks)
		}
		if !strings.Contains(rig.harness.logs.String(), errLateFrameUnsettled.Error()) {
			t.Fatal("the edge recovery did not report its replacement as unsettled")
		}
		return
	}
	recipient := next
	if stillHolds {
		recipient = holder
	}
	stand := rig.relayed(recipient, answerDone)
	if got := framesOf(rig.throughHandover(stand, recipient, role), item.PayloadSummary); len(got) != 1 || got[0].item.EventID != item.EventID {
		t.Fatalf("recovery past the resolution fence delivered %v to the current holder, want event %s exactly once", frameEvents(got), item.EventID)
	}
	awaitAcked(t, rig.consumers, origin, original.Sequence)
	replacement, err := readStoredAt(ctx, cfg.client, contracts.LegacyAgentSubject(holder), rig.seqOn(contracts.LegacyAgentSubject(holder), item.EventID))
	if err != nil {
		t.Fatal(err)
	}
	if !frameStoredLate(item, cfg.takeoverFaults.frameStoredAt(replacement.Subject, replacement.Sequence, replacement.Time)) {
		t.Fatal("the paused resolution did not store a late replacement on the resolved holder's subject")
	}
	wantMarks := 1
	if stillHolds {
		wantMarks = 0
	}
	if marks := legacyWithdrawalMarks(t, rig, role, item.EventID); marks != wantMarks {
		t.Fatalf("recovery wrote %d legacy marks, want %d", marks, wantMarks)
	}
}

func runLateDuplicateWinner(t *testing.T, alreadyRead bool) {
	t.Helper()
	rig := newCrashRig(t)
	const holder, role = "ses_late_winner", "late-winner"
	rig.gone(holder)
	rig.claim(rig.away, holder, role)
	cfg, ctx := rig.cfg(), testwait.Context(t)
	item, original := indexOriginal(t, cfg.client, holder, role)
	indexFixture(t, cfg.client, cfg.takeoverFaults, original, nil)
	rig.clock.advance(lateFrameAge + time.Minute)
	msgID := withdrawnForwardMsgID(original.MsgID, original.Sequence)
	// An earlier attempt stored W late under the exact id recovery will use. It has no mark.
	winner, err := cfg.forwardAndWait(ctx, original.Subject, item, msgID, roleForwardBound(), original.Keep, holdBound{})
	if err != nil || winner.Duplicate {
		t.Fatalf("store the earlier late winner: %+v %v", winner, err)
	}
	var read atomic.Bool
	setTakeoverFaults(t, cfg, takeoverFaultSet{
		skipClaimHandover: func(string) bool { return true },
		withdrawalRead: func(r string, seq uint64) error {
			if alreadyRead && r == role && seq == original.Sequence && !read.Load() {
				return errors.New("the original waits for the holder to read W")
			}
			return nil
		},
	})
	held, gate := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	var once sync.Once
	rig.afterStoreOf(func(_ contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if ack.Duplicate && ack.Sequence == winner.Sequence {
			once.Do(func() {
				close(held)
				<-gate
			})
		}
		return ack, nil
	})
	stand := rig.relayed(holder, answerDone)
	var got []relayedFrame
	if alreadyRead {
		got = framesOf(rig.throughMarker(stand, holder), item.PayloadSummary)
		if len(got) != 1 || got[0].seq != winner.Sequence {
			t.Fatalf("the holder did not read W before recovery: %v", frameEvents(got))
		}
		read.Store(true)
	}
	testwait.Receive(t, "recovery to meet W as a duplicate", held)
	info, err := rig.consumers.Info(ctx, holder)
	if err != nil {
		t.Fatal(err)
	}
	if info.AckFloor.Stream >= original.Sequence {
		t.Fatal("the original was acknowledged before recovery accepted W")
	}
	release()
	awaitAcked(t, rig.consumers, holder, original.Sequence)
	got = append(got, framesOf(rig.throughHandover(stand, holder, role), item.PayloadSummary)...)
	if len(got) != 1 || got[0].item.EventID != item.EventID || got[0].seq != winner.Sequence {
		t.Fatalf("the validated late duplicate winner delivered %v, want W at %d exactly once", frameEvents(got), winner.Sequence)
	}
	if copies := countStoredMatching(t, cfg.client, bus.KeptRoleSubject(role), anyStored); copies != 0 {
		t.Fatalf("recovery stored %d kept-lane copies of the accepted late winner, want none", copies)
	}
}

// runMarkedLateRecoveryWinner recovers a withdrawn prompt original F through its relay while the
// role moves from holder, which recovery resolved, to next and back. That resolution is held while
// next claims the role and the clock passes the resolution's fence, so the replacement W stores
// late on holder's subject and the late-forward rule marks it (withdrawLateForward). Recovery's
// forward past W to next stores nothing and the relay gives F back. holder claims the role again,
// and the relay's next recovery of F meets W as its forward's duplicate. holder's relay sends no
// late frame whose mark stands (relayFrameWithdrawn), so the message reaches holder only past W:
// recovery's copy check finds W's mark and forwards past it. The replacement past W is late too,
// so holder's consumer receives the message once or twice under its event id, from its relay and
// from the kept walk's forward of that replacement's arbitration copy, and never W; F is
// acknowledged only after that replacement is stored.
func runMarkedLateRecoveryWinner(t *testing.T) {
	rig := newCrashRig(t)
	const origin, holder, next, role = "ses_marked_original", "ses_marked_holder", "ses_marked_next", "marked-winner"
	rig.gone(origin)
	rig.gone(holder)
	rig.gone(next)
	cfg, ctx := rig.cfg(), testwait.Context(t)
	setTakeoverFaults(t, cfg, takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	rig.claim(rig.away, origin, role)
	item, original := indexOriginal(t, cfg.client, origin, role)
	indexFixture(t, cfg.client, cfg.takeoverFaults, original, nil)
	rig.claim(rig.away, holder, role)
	ackFloor := func() uint64 {
		t.Helper()
		info, err := rig.consumers.Info(ctx, origin)
		if err != nil {
			t.Fatal(err)
		}
		return info.AckFloor.Stream
	}

	resolving, resolve := make(chan struct{}), make(chan struct{})
	letResolve := sync.OnceFunc(func() { close(resolve) })
	defer letResolve()
	redelivered, reread := make(chan struct{}), make(chan struct{})
	letReread := sync.OnceFunc(func() { close(reread) })
	defer letReread()
	var paused sync.Once
	var reads atomic.Int32
	setTakeoverFaults(t, cfg, takeoverFaultSet{
		skipClaimHandover: func(string) bool { return true },
		recoveryHolderLive: func(r, h string) {
			if r == role && h == holder {
				paused.Do(func() {
					close(resolving)
					<-resolve
				})
			}
		},
		beforeRelayRead: func(s string, seq uint64) {
			if s == origin && seq == original.Sequence && reads.Add(1) == 2 {
				close(redelivered)
				<-reread
			}
		},
	})
	var winner atomic.Uint64
	var failNext atomic.Bool
	var failed atomic.Int32
	rig.unsentOf(func(forwarded contracts.Envelope) error {
		if forwarded.PayloadSummary != item.PayloadSummary || !failNext.CompareAndSwap(true, false) {
			return nil
		}
		failed.Add(1)
		return fmt.Errorf("%w: the flush after the publish failed", bus.ErrForwardNotStored)
	})
	met, proceed := make(chan struct{}), make(chan struct{})
	letProceed := sync.OnceFunc(func() { close(proceed) })
	defer letProceed()
	var meeting sync.Once
	var replaced struct {
		sync.Mutex
		seq, floor uint64
		err        error
	}
	rig.afterStoreOf(func(forwarded contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if forwarded.PayloadSummary != item.PayloadSummary {
			return ack, nil
		}
		w := winner.Load()
		switch {
		case w == 0 && !ack.Duplicate:
			winner.Store(ack.Sequence)
			failNext.Store(true)
		case ack.Duplicate && ack.Sequence == w:
			meeting.Do(func() {
				close(met)
				<-proceed
			})
		case !ack.Duplicate && ack.Sequence > w:
			replaced.Lock()
			if replaced.seq == 0 {
				replaced.seq = ack.Sequence
				if info, err := rig.consumers.Info(ctx, origin); err != nil {
					replaced.err = err
				} else {
					replaced.floor = info.AckFloor.Stream
				}
			}
			replaced.Unlock()
		}
		return ack, nil
	})

	old := rig.relayed(origin, answerDone)
	testwait.Receive(t, "recovery's live holder snapshot of "+holder+" before its resolution returns", resolving)
	rig.claim(rig.away, next, role)
	rig.clock.advance(takeoverRecordLife + time.Minute)
	letResolve()
	testwait.Receive(t, "the original's next delivery to its relay, once recovery's forward past W stored nothing", redelivered)
	w := winner.Load()
	if w == 0 {
		t.Fatalf("recovery stored no replacement on %s's subject", holder)
	}
	stored, err := readStoredAt(ctx, cfg.client, contracts.LegacyAgentSubject(holder), w)
	if err != nil {
		t.Fatalf("read W at %d on %s's subject: %v", w, holder, err)
	}
	if !frameStoredLate(item, cfg.takeoverFaults.frameStoredAt(stored.Subject, stored.Sequence, stored.Time)) {
		t.Fatalf("W at %d on %s's subject was not stored late", w, holder)
	}
	if marks := legacyWithdrawalMarks(t, rig, role, item.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of W, want the late-forward rule's one", marks)
	}
	if got := failed.Load(); got != 1 {
		t.Fatalf("recovery's forward past W to %s failed %d times, want once", next, got)
	}
	if copies := copiesOn(rig, next, item.EventID); len(copies) != 0 {
		t.Fatalf("%s's subject holds %d copies of the message, want none: recovery's one forward past W stored nothing", next, len(copies))
	}
	if floor := ackFloor(); floor >= original.Sequence {
		t.Fatalf("the original was acknowledged though its recovery past W failed: floor=%d original=%d", floor, original.Sequence)
	}
	rig.claim(rig.away, holder, role)
	if got := rig.holder(role); got != holder {
		t.Fatalf("the claim of %s names %q, want %s back", role, got, holder)
	}
	letReread()
	testwait.Receive(t, "the next recovery's forward to "+holder+" to meet W as its duplicate", met)
	if floor := ackFloor(); floor >= original.Sequence {
		t.Fatalf("the original was acknowledged before its next recovery settled: floor=%d original=%d", floor, original.Sequence)
	}
	letProceed()
	awaitAcked(t, rig.consumers, origin, original.Sequence)
	if got := framesOf(rig.throughMarker(old, origin), item.PayloadSummary); len(got) != 0 {
		t.Fatalf("the withdrawn original reached its old recipient: %v", frameEvents(got))
	}
	stand := rig.relayed(holder, answerDone)
	got := framesOf(rig.throughHandover(stand, holder, role), item.PayloadSummary)
	requireOnceOrTwice(t, holder+"'s consumer", got, item.EventID, w)
	replaced.Lock()
	past, floor, readErr := replaced.seq, replaced.floor, replaced.err
	replaced.Unlock()
	if readErr != nil || past == 0 || floor >= original.Sequence {
		t.Fatalf("the replacement past W: stored at %d with the original's floor at %d (%v), want it stored before the original at %d was acknowledged",
			past, floor, readErr, original.Sequence)
	}
	requireLateAcceptance(t, rig, role, holder, storedOn(t, rig, holder, item.EventID, past), []string{holder})
}

// TestAFreshLateWinnerTheLaneMarksOutlivesALaneCrash holds a role message pinned to B, has a
// recovery store a fresh late replacement W, and has the lane's attempt to mark W meet recovery's
// copy check in each order before the lane crashes. A relay's recovery of the message's withdrawn
// prompt original on A's subject resolves B and stores W on B's subject under the lane's own
// forward id: late by the message's age, prompt for the recovery's own resolution, and held
// between its acknowledgement and its acceptance. B hands the role back and loses its session
// record, and C claims the role from no claim, which writes no takeover record. The lane's next
// attempt meets W as its forward's duplicate on the subject of a holder with no record and tries
// to mark it (withdrawPinnedCopy). The crash is a step that never runs: a mark sends the lane on
// to a forward to C, which waits in the rig's forward, and no stop, keep or settle of the
// forwarder runs before the count. Mark first, the attempt lands before recovery's copy check,
// which goes past W to C. Copy first, recovery accepts W before the attempt, which meets the copy
// that check stored and marks nothing. B then returns, and another listener sweeps the role's kept
// lane. The row counts the message's deliveries to B and C while the forward to C is still held,
// since a count after its release would include the forward a crash never makes: once or twice,
// under its event id, and never the marked W.
func TestAFreshLateWinnerTheLaneMarksOutlivesALaneCrash(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"mark_first", "copy_first"} {
		t.Run(order, func(t *testing.T) { runFreshLateWinnerLaneCrash(t, order == "mark_first") })
	}
}

func runFreshLateWinnerLaneCrash(t *testing.T, markFirst bool) {
	rig := newCrashRig(t)
	const a, b, c, role, message = "ses_freshlate_a", "ses_freshlate_b", "ses_freshlate_c", "fresh-late", "a lane message whose fresh late winner the lane marks"
	next := rig.relayed(c, answerDone)
	lane := startPinnedLateWinner(t, rig, a, b, role, message, false)
	lane.moveTo(t, c)
	withdrawn := uint64(0)
	if markFirst {
		testwait.Receive(t, "the lane's forward to "+c+" once it marked W, the step its crash never makes", lane.attempt(c))
		lane.requireMarked(t)
		withdrawn = lane.w.seq
		lane.resume()
		awaitAcked(t, rig.consumers, a, lane.original.Sequence)
	} else {
		lane.resume()
		awaitAcked(t, rig.consumers, a, lane.original.Sequence)
		rig.idle(rig.cfg(), role)
		lane.attempt(c)
		lane.judged(t)
	}
	rig.idle(rig.cfg(), role)

	back := startSessionStandIn(t, rig.url, b, answerDone)
	rig.register(rig.mux, b, "epoch-2")
	rig.sweep(rig.anotherListener(), role)
	toB := framesOf(rig.throughMarker(back, b), message)
	toC := framesOf(rig.throughHandover(next, c, role), message)
	requireOnceOrTwice(t, fmt.Sprintf("%s's consumer (%v) and %s's (%v)", b, framesAt(toB), c, framesAt(toC)),
		append(append([]relayedFrame(nil), toB...), toC...), lane.item.EventID, withdrawn)
	wantMarks := 0
	if markFirst {
		wantMarks = 1
	}
	if marks := legacyWithdrawalMarks(t, rig, role, lane.item.EventID); marks != wantMarks {
		t.Errorf("the kept lane holds %d withdrawal marks of W, want %d", marks, wantMarks)
	}
	accepted, on := lane.w, b
	if markFirst {
		past := forwardsOn(rig, c, lane.item.EventID, 0)
		if len(past) != 1 {
			t.Fatalf("%s's subject holds %d of recovery's forwards past W, want one", c, len(past))
		}
		accepted, on = past[0], c
	}
	var deliveredTo []string
	if len(toB) > 0 {
		deliveredTo = append(deliveredTo, b)
	}
	if len(toC) > 0 {
		deliveredTo = append(deliveredTo, c)
	}
	requireLateAcceptance(t, rig, role, on, accepted, deliveredTo)
}

// runFenceReturnLateWinner has recovery store the replacement W of a role-lane message past its
// resolution's fence on holder's subject and settle while the claim names holder, so it meets W at
// its fence return (withdrawLateForward leaves W standing). The lane, pinned to holder, tries to
// mark W while the role is away from holder, and its forward to other after a mark waits as a
// crash leaves it. Mark first, the role moves to other and back to holder while recovery waits
// between W's acknowledgement and its acceptance, so the attempt lands before recovery's copy
// check, which goes past W to holder. Copy first, recovery accepts W, and the kept walk forwards
// the copy its check stored to holder, before the role moves; the attempt meets that copy and
// marks nothing, and holder claims the role back. holder's relay reads its subject only at the
// end, so in both orders the message reaches holder alone, once or twice under its event id and
// never as the marked W.
func runFenceReturnLateWinner(t *testing.T, markFirst bool) {
	rig := newCrashRig(t)
	const origin, holder, other, role, message = "ses_fence_late_origin", "ses_fence_late_holder", "ses_fence_late_other", "fence-late", "a lane message whose replacement past the fence the lane marks"
	rig.relayed(other, answerDone)
	lane := startPinnedLateWinner(t, rig, origin, holder, role, message, true)
	claimBack := func() {
		rig.register(rig.away, holder, "epoch-2")
		claimAway(t, rig, holder, role)
	}
	withdrawn := uint64(0)
	if markFirst {
		lane.moveTo(t, other)
		testwait.Receive(t, "the lane's forward to "+other+" once it marked W, the step its crash never makes", lane.attempt(other))
		lane.requireMarked(t)
		withdrawn = lane.w.seq
		claimBack()
		lane.resume()
		awaitAcked(t, rig.consumers, origin, lane.original.Sequence)
	} else {
		lane.resume()
		awaitAcked(t, rig.consumers, origin, lane.original.Sequence)
		rig.idle(rig.cfg(), role)
		lane.moveTo(t, other)
		lane.attempt(other)
		lane.judged(t)
		claimBack()
	}
	rig.idle(rig.cfg(), role)

	stand := startSessionStandIn(t, rig.url, holder, answerDone)
	rig.register(rig.mux, holder, "epoch-3")
	got := framesOf(rig.throughHandover(stand, holder, role), message)
	requireOnceOrTwice(t, holder+"'s consumer", got, lane.item.EventID, withdrawn)
	wantMarks := 0
	if markFirst {
		wantMarks = 1
	}
	if marks := legacyWithdrawalMarks(t, rig, role, lane.item.EventID); marks != wantMarks {
		t.Errorf("the kept lane holds %d withdrawal marks of W, want %d", marks, wantMarks)
	}
	accepted := lane.w
	if markFirst {
		past := forwardsOn(rig, holder, lane.item.EventID, lane.w.seq)
		if len(past) != 1 {
			t.Fatalf("%s's subject holds %d of recovery's forwards past W, want one", holder, len(past))
		}
		accepted = past[0]
	}
	requireLateAcceptance(t, rig, role, holder, accepted, []string{holder})
}

// runConsumedWhileAway has production code mark a late replacement W of a role-lane message while
// recovery waits between W's acknowledgement and its acceptance: the lane, pinned to holder, marks
// W while the role is away from holder (withdrawPinnedCopy), and its forward to other after the
// mark waits as a crash leaves it, so the write that marks W makes no onward forward before
// recovery accepts. holder's relay reads W while other holds the role and acknowledges it unsent,
// since its mark stands, and the role returns to holder before recovery settles. With a prompt
// resolution W is a new late replacement, which recovery meets at its ordinary return; past the
// fence, recovery stored W past its resolution's fence and the claim names holder again, so it
// meets W at its fence return. The copy check sends recovery past W, and holder receives the
// message once or twice under its event id, never W.
func runConsumedWhileAway(t *testing.T, pastFence bool) {
	rig := newCrashRig(t)
	const origin, holder, other, role, message = "ses_away_origin", "ses_away_holder", "ses_away_other", "consumed-away", "a lane message whose marked replacement its holder's relay consumed while away"
	rig.relayed(other, answerDone)
	lane := startPinnedLateWinner(t, rig, origin, holder, role, message, pastFence)
	lane.moveTo(t, other)
	testwait.Receive(t, "the lane's forward to "+other+" once it marked W, the step its crash never makes", lane.attempt(other))
	lane.requireMarked(t)
	stand := startSessionStandIn(t, rig.url, holder, answerDone)
	rig.register(rig.mux, holder, "epoch-2")
	awaitAcked(t, rig.consumers, holder, lane.w.seq)
	if got := framesOf(rig.throughMarker(stand, holder), message); len(got) != 0 {
		t.Fatalf("%s's relay sent the message as %v while %s held the role, want W acknowledged unsent", holder, framesAt(got), other)
	}
	rig.claim(rig.mux, holder, role)
	lane.resume()
	awaitAcked(t, rig.consumers, origin, lane.original.Sequence)
	got := framesOf(rig.throughHandover(stand, holder, role), message)
	requireOnceOrTwice(t, holder+"'s consumer", got, lane.item.EventID, lane.w.seq)
}

// pinnedLateWinner is a role-lane message pinned to holder, whose lane's forward once more to
// holder waits at its start (retry), and a relay's recovery of the message's withdrawn prompt
// original on origin's subject, which stored the replacement w late on holder's subject under the
// lane's own forward id and waits between w's acknowledgement and its acceptance (resume).
type pinnedLateWinner struct {
	rig                           *crashRig
	origin, holder, role, message string
	item                          contracts.Envelope
	original                      bus.StoredMessage
	w                             storedEnvelope
	retry, resume                 func()
	unsent, laneMetW              *atomic.Bool
}

// startPinnedLateWinner starts pinnedLateWinner's schedule. The lane's first forward to holder
// stores nothing and leaves its outcome unknown, so the lane pins the message to holder. The
// original is the message as the lane forwards it to origin, an explicitly identified fixture with
// its index fact, so recovery's forward to holder takes the lane's forward id there and the lane's
// next attempt meets w as its duplicate. w is late by the message's age. pastFence holds recovery
// inside its resolution of holder while the clock passes the resolution's fence, so w is stored
// past that fence too; otherwise recovery's own resolution is prompt.
func startPinnedLateWinner(t *testing.T, rig *crashRig, origin, holder, role, message string, pastFence bool) *pinnedLateWinner {
	t.Helper()
	cfg, ctx := rig.cfg(), testwait.Context(t)
	s := &pinnedLateWinner{rig: rig, origin: origin, holder: holder, role: role, message: message, unsent: &atomic.Bool{}, laneMetW: &atomic.Bool{}}
	rig.gone(origin)
	rig.gone(holder)
	claimAway(t, rig, holder, role)
	var forwardsToHolder atomic.Int32
	retried, releaseRetry := rig.holdForwardTo(contracts.LegacyAgentSubject(holder), func(item contracts.Envelope) bool {
		return item.PayloadSummary == message && item.KeptAt == nil && forwardsToHolder.Add(1) == 2
	})
	s.retry = releaseRetry
	s.unsent.Store(true)
	rig.unsentOf(func(item contracts.Envelope) error {
		if item.PayloadSummary != message || item.KeptAt != nil || !s.unsent.CompareAndSwap(true, false) {
			return nil
		}
		return fmt.Errorf("%w: the flush after the publish failed", bus.ErrForwardNotStored)
	})
	var winner atomic.Uint64
	stored, resume := make(chan struct{}), make(chan struct{})
	s.resume = sync.OnceFunc(func() { close(resume) })
	t.Cleanup(s.resume)
	rig.afterStoreOf(func(item contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if item.PayloadSummary != message || item.KeptAt != nil {
			return ack, nil
		}
		switch {
		case !ack.Duplicate && winner.CompareAndSwap(0, ack.Sequence):
			close(stored)
			<-resume
		case ack.Duplicate && ack.Sequence == winner.Load():
			s.laneMetW.Store(true)
		}
		return ack, nil
	})

	s.item = rig.onLane(role, message)
	testwait.Receive(t, "the lane's forward once more to "+holder+" after its first forward's outcome was unknown", retried)
	subject := contracts.LegacyAgentSubject(origin)
	forward := roleForward{item: s.item, sessionID: origin}
	ack, err := cfg.client.PublishStoredAck(ctx, subject, forward.forwarded(), forward.msgID(subject))
	if err != nil {
		t.Fatal(err)
	}
	if s.original, err = readStoredAt(ctx, cfg.client, subject, ack.Sequence); err != nil {
		t.Fatal(err)
	}
	indexFixture(t, cfg.client, cfg.takeoverFaults, s.original, nil)
	if pastFence {
		resolving, resolve := make(chan struct{}), make(chan struct{})
		letResolve := sync.OnceFunc(func() { close(resolve) })
		t.Cleanup(letResolve)
		var paused sync.Once
		setTakeoverFaults(t, cfg, takeoverFaultSet{recoveryHolderLive: func(r, h string) {
			if r == role && h == holder {
				paused.Do(func() {
					close(resolving)
					<-resolve
				})
			}
		}})
		rig.relayed(origin, answerDone)
		testwait.Receive(t, "recovery's live holder snapshot of "+holder+" before its resolution returns", resolving)
		rig.clock.advance(takeoverRecordLife + time.Minute)
		letResolve()
	} else {
		rig.clock.advance(lateFrameAge + time.Minute)
		rig.relayed(origin, answerDone)
	}
	testwait.Receive(t, "recovery's replacement W on "+holder+"'s subject, before recovery reads its receipt", stored)
	s.w = storedOn(t, rig, holder, s.item.EventID, winner.Load())
	if !frameStoredLate(s.item, cfg.takeoverFaults.frameStoredAt(contracts.LegacyAgentSubject(holder), s.w.seq, s.w.at)) {
		t.Fatalf("W at %d on %s's subject was not stored late by the message's age", s.w.seq, holder)
	}
	return s
}

// moveTo hands the role from holder to other: holder hands it back and loses its session record,
// and other claims it from no claim, which writes no takeover record, so no takeover pass copies w
// and the lane's next attempt finds a pinned holder with no record.
func (s *pinnedLateWinner) moveTo(t *testing.T, other string) {
	t.Helper()
	releaseRoleThrough(t, s.rig.away, s.rig.harness.registry, s.holder, s.role, lateForwardProcess)
	deleteSessionRecord(t, s.rig, s.holder)
	s.rig.claim(s.rig.mux, other, s.role)
	if records, err := s.rig.cfg().client.TakeoverRecords(testwait.Context(t), s.role); err != nil || len(records) != 0 {
		t.Fatalf("%s's claim from no claim left takeover records %+v (%v), want none", other, records, err)
	}
}

// attempt lets the lane's waiting forward to holder go. That forward was made while holder still
// had its session record, so it stores nothing (unsent): the attempt that meets w is then the
// forward once more for a pinned holder with no record (settleBeforeTheDrop), whose mark is
// withdrawPinnedCopy's. The lane's first forward to other, the one a mark sends it on to, waits at
// its start as the lane's crash leaves it, and held closes once it waits; recovery's own forward
// to other comes after it and goes on, and so does a kept copy's forward, which carries KeptAt.
func (s *pinnedLateWinner) attempt(other string) (held <-chan struct{}) {
	var forwards atomic.Int32
	held, _ = s.rig.holdForwardTo(contracts.LegacyAgentSubject(other), func(item contracts.Envelope) bool {
		return item.PayloadSummary == s.message && item.KeptAt == nil && forwards.Add(1) == 1
	})
	s.unsent.Store(true)
	s.retry()
	return held
}

// requireMetW fails t unless the lane's attempt met w as its forward's duplicate.
func (s *pinnedLateWinner) requireMetW(t *testing.T) {
	t.Helper()
	if !s.laneMetW.Load() {
		t.Fatalf("the lane's forward once more to %s did not meet W at %d as its duplicate", s.holder, s.w.seq)
	}
}

// requireMarked fails t unless the lane's attempt met w and its mark of w stands.
func (s *pinnedLateWinner) requireMarked(t *testing.T) {
	t.Helper()
	s.requireMetW(t)
	if marks := legacyWithdrawalMarks(t, s.rig, s.role, s.item.EventID); marks != 1 {
		t.Fatalf("the kept lane holds %d withdrawal marks of W, want the lane's one", marks)
	}
}

// judged waits for the lane's judgement of w for a pinned holder with no record
// (roleStoredCopyLine), which it logs whether its mark or a copy stood first, so the wait ends
// whichever wins, and fails t unless that attempt met w.
func (s *pinnedLateWinner) judged(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the lane's judgement of W on "+s.holder+"'s subject", func() ([]map[string]any, bool) {
		lines := linesIn(s.rig.harness.logs.String(), roleStoredCopyLine, map[string]any{"event_id": s.item.EventID, "pinned_holder_gone": true})
		return lines, len(lines) > 0
	})
	s.requireMetW(t)
}

// storedOn is the frame of eventID the stream holds at seq on sessionID's own agent subject.
func storedOn(t *testing.T, rig *crashRig, sessionID, eventID string, seq uint64) storedEnvelope {
	t.Helper()
	for _, stored := range copiesOn(rig, sessionID, eventID) {
		if stored.seq == seq {
			return stored
		}
	}
	t.Fatalf("%s's subject holds no frame of %s at seq %d", sessionID, eventID, seq)
	return storedEnvelope{}
}

// forwardsOn is every frame of eventID on sessionID's own agent subject but the one at except and
// a kept copy's forward, which carries KeptAt.
func forwardsOn(rig *crashRig, sessionID, eventID string, except uint64) []storedEnvelope {
	var found []storedEnvelope
	for _, stored := range copiesOn(rig, sessionID, eventID) {
		if stored.item.KeptAt == nil && stored.seq != except {
			found = append(found, stored)
		}
	}
	return found
}

// requireOnceOrTwice fails t unless got, the frames of the message what received, holds one or
// two, each under eventID and none the replacement at withdrawn whose mark won (zero for none).
func requireOnceOrTwice(t *testing.T, what string, got []relayedFrame, eventID string, withdrawn uint64) {
	t.Helper()
	held := len(got) >= 1 && len(got) <= 2
	for _, frame := range got {
		held = held && frame.item.EventID == eventID && (withdrawn == 0 || frame.seq != withdrawn)
	}
	if !held {
		t.Fatalf("%s received the message as %v, want once or twice, each under %s and never the marked replacement at seq %d", what, framesAt(got), eventID, withdrawn)
	}
}

// requireLateAcceptance fails t unless the stream and the listener tell recovery's one late
// acceptance of accepted, the replacement on session's agent subject, as the spec's R5 has them:
// one arbitration copy of it on role's kept lane; one line of recovery's acceptance under its event
// id naming session and a stored copy, and one acceptance counted stored; and the lines of the
// relay's sends of a late frame to its own holder and of the kept walk's forwards of a copy
// (kept_at), joined by that event id, naming the one session in deliveredTo, the sessions whose
// consumers received the message.
func requireLateAcceptance(t *testing.T, rig *crashRig, role, session string, accepted storedEnvelope, deliveredTo []string) {
	t.Helper()
	eventID := accepted.item.EventID
	arbitration := takenFrameMsgID(frameForwardKey(accepted.item.DedupeKey), role, accepted.seq)
	copies := countStoredMatching(t, rig.harness.client, bus.KeptRoleSubject(role), func(stored bus.StoredMessage) bool {
		frame, err := readRoleFrame(stored.Data)
		return err == nil && stored.MsgID == arbitration && !isWithdrawnFrame(frame.envelope().DedupeKey, stored.MsgID, role)
	})
	if copies != 1 {
		t.Errorf("role %s's kept lane holds %d arbitration copies of the accepted replacement at %d on %s's subject, want one", role, copies, accepted.seq, session)
	}
	logs := rig.harness.logs.String()
	if lines := linesIn(logs, "listener recovery accepted a late replacement", map[string]any{"event_id": eventID}); len(lines) != 1 || lines[0]["session_id"] != session || lines[0]["copy"] != "stored" {
		t.Errorf("recovery's acceptance lines of %s are %v, want one naming %s and a stored copy", eventID, lines, session)
	}
	body := metricsBody(t, rig.harness)
	if stored, stood := counterValue(t, body, `test_role_late_acceptances{copy="stored"}`), counterValue(t, body, `test_role_late_acceptances{copy="stood"}`); stored != 1 || stood > 0 {
		t.Errorf("late acceptances counted stored %d and stood %d, want one stored", stored, stood)
	}
	named := map[string]bool{}
	for _, line := range linesIn(logs, "listener session relay sent a late role message to its own holder", map[string]any{"event_id": eventID}) {
		named[fmt.Sprint(line["session_id"])] = true
	}
	for _, line := range linesIn(logs, "listener role forwarded", map[string]any{"event_id": eventID}) {
		if _, walked := line["kept_at"]; walked {
			named[fmt.Sprint(line["session_id"])] = true
		}
	}
	if len(deliveredTo) != 1 || len(named) != 1 || !named[deliveredTo[0]] {
		t.Errorf("the relay's and the kept walk's lines of %s name %v and the message reached %v, want one session, the same", eventID, named, deliveredTo)
	}
}

// productionPromptWithdrawal has the production writer store e1's withdrawal fact, with no fixture
// write: the role lane forwards another envelope of the same named event to a, under the message
// id e1's frame on a's subject took, so the stream answers it as that frame's duplicate. The
// forward's acknowledgement is lost, so the lane pins the message to a; a hands the role back and
// its session record is deleted. The lane's next attempt finds a with no record and the role's
// claim naming no session, withdraws the frame it met by its index fact (publishPromptWithdrawal)
// and keeps its own envelope for the role's next holder. a then registers again and claims the role
// back, so the ordered cases go on from the state the fixture mode starts in, with the lane's kept
// envelope as the kept lane's one copy of the event.
func productionPromptWithdrawal(t *testing.T, rig *crashRig, a, role string, original bus.StoredMessage, e1 contracts.Envelope) {
	t.Helper()
	lane := e1
	lane.EventID = "evt-" + id.New()
	lane.Topic = contracts.RoleTopicPrefix + role
	lane.DedupeKey = frameForwardKey(e1.DedupeKey)
	forward := roleForward{item: lane, sessionID: a}
	if got := forward.msgID(original.Subject); got != original.MsgID || forward.forwarded().DedupeKey != e1.DedupeKey {
		t.Fatalf("production mark setup: the lane's forward of the named event takes message id %q and key %q, not the original frame's %q and %q",
			got, forward.forwarded().DedupeKey, original.MsgID, e1.DedupeKey)
	}
	reached, proceed := make(chan struct{}), make(chan struct{})
	letProceed := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(letProceed)
	loseFirstAcknowledgementOf(rig, lane.PayloadSummary, func() {
		close(reached)
		<-proceed
	})
	if err := rig.lane.Publish(lane.Topic, marshalListenerEnvelope(t, lane)); err != nil {
		t.Fatalf("production mark setup: publish the named event on the role lane: %v", err)
	}
	testwait.Receive(t, "production mark setup: the lane's first forward of the named event", reached)
	releaseRoleThrough(t, rig.away, rig.harness.registry, a, role, lateForwardProcess)
	deleteSessionRecord(t, rig, a)
	letProceed()
	rig.cfg().roleForwards.settled(t)
	if marks := legacyWithdrawalMarks(t, rig, role, e1.EventID); marks != 0 {
		t.Fatalf("production mark setup: the prompt withdrawal left %d kept-lane marks, want its index fact alone", marks)
	}
	rig.register(rig.away, a, "epoch-2")
	rig.claim(rig.away, a, role)
}
