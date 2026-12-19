package main

import (
	"context"
	"encoding/json"
	"errors"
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
