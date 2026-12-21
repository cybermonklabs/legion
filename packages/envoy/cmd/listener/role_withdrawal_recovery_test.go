package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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
	t.Run("late_acceptance_answer_lost", func(t *testing.T) {
		for _, variant := range []string{"copy_answer_lost", "stop_before_acknowledgement"} {
			t.Run(variant, func(t *testing.T) { runLateAcceptanceAnswerLost(t, variant == "stop_before_acknowledgement") })
		}
	})
	t.Run("late_acceptance_role_moves_after_relay", runLateAcceptanceRoleMovesAfterRelay)
	t.Run("late_acceptance_role_moves_before_relay", runLateAcceptanceRoleMovesBeforeRelay)
	t.Run("late_acceptance_copy_from_takeover", runLateAcceptanceCopyFromTakeover)
	t.Run("consumed_while_away", func(t *testing.T) {
		t.Run("duplicate_winner", runConsumedWhileAwayDuplicateWinner)
		t.Run("fresh_late_winner", func(t *testing.T) { runConsumedWhileAway(t, false) })
		t.Run("fence_return", func(t *testing.T) { runConsumedWhileAway(t, true) })
	})
	t.Run("relay_sent_before_mark", func(t *testing.T) { runRelaySentBeforeMark(t, false) })
	t.Run("two_mark_chain", func(t *testing.T) { runRelaySentBeforeMark(t, true) })
	t.Run("chain_deadline_after_switch", runChainDeadlineAfterSwitch)
	t.Run("chain_replay", runChainReplay)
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
	requireDeliveries(t, recipient, framesOf(rig.throughHandover(stand, recipient, role), item.PayloadSummary), item.EventID, 1, 2)
	awaitAcked(t, rig.consumers, origin, original.Sequence)
	replacement, err := readStoredAt(ctx, cfg.client, contracts.LegacyAgentSubject(holder), rig.seqOn(contracts.LegacyAgentSubject(holder), item.EventID))
	if err != nil {
		t.Fatal(err)
	}
	if !frameStoredLate(item, cfg.takeoverFaults.frameStoredAt(replacement.Subject, replacement.Sequence, replacement.Time)) {
		t.Fatal("the paused resolution did not store a late replacement on the resolved holder's subject")
	}
	accepted, found := replacementAfter(t, rig, contracts.LegacyAgentSubject(recipient), item.PayloadSummary, 0)
	if !found {
		t.Fatalf("%s's subject holds no replacement of event %s", recipient, item.EventID)
	}
	if copies := arbitrationCopies(t, rig, role, accepted.item, accepted.seq); copies != 1 {
		t.Fatalf("role %s's kept lanes hold %d arbitration copies of the late replacement recovery accepted at %d on %s's subject, want one", role, copies, accepted.seq, recipient)
	}
	wantMarks := 1
	if stillHolds {
		wantMarks = 0
	}
	if marks := legacyWithdrawalMarks(t, rig, role, item.EventID); marks != wantMarks {
		t.Fatalf("recovery wrote %d legacy marks, want %d", marks, wantMarks)
	}
	requireLateAcceptances(t, rig, item.EventID, recipient, "stored")
	if reached := rig.reachedSessions(item.EventID); !slices.Equal(reached, []string{recipient}) {
		t.Fatalf("the lines of event %s name the sessions %v, want %s alone", item.EventID, reached, recipient)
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
	requireDeliveries(t, holder, got, item.EventID, 1, 2)
	kept := 0
	for _, frame := range got {
		switch {
		case frame.item.KeptAt != nil:
			kept++
		case frame.seq != winner.Sequence:
			t.Fatalf("the holder received the message at %d, neither the late duplicate winner W at %d nor a kept copy of it: %v", frame.seq, winner.Sequence, frameEvents(got))
		}
	}
	if kept > 1 {
		t.Fatalf("the kept walk forwarded %d copies of the accepted late winner, want at most one: %v", kept, frameEvents(got))
	}
	if copies, all := arbitrationCopies(t, rig, role, item, winner.Sequence), countStoredMatching(t, cfg.client, bus.KeptRoleSubject(role), anyStored); copies != 1 || all != 1 {
		t.Fatalf("role %s's kept lane holds %d messages, %d of them the arbitration copy of the accepted late winner W at %d; want that copy alone", role, all, copies, winner.Sequence)
	}
	requireLateAcceptances(t, rig, item.EventID, holder, "stored")
	if reached := rig.reachedSessions(item.EventID); !slices.Equal(reached, []string{holder}) {
		t.Fatalf("the lines of event %s name the sessions %v, want %s alone", item.EventID, reached, holder)
	}
}

// The lines and counters of recovery's copy check before a late acceptance, as an operator reads
// them: the listener's line texts, and the two counters under the series names the delivery harness
// registers them by (newListenerDeliveryHarnessAt).
const (
	lateAcceptedLine  = "listener recovery accepted a late replacement"
	markPassedLine    = "listener recovery went past a marked replacement"
	lateRelaySentLine = "listener session relay sent a late role message to its own holder"
	relayKeptCopyLine = "listener session relay copied a role message to the role's kept lane: another session holds the role, or none does"
	relayGaveBackLine = "listener session relay gave a role message back to the server: its withdrawn original has no validated replacement"
	lateStoredSeries  = `test_role_late_acceptances{copy="stored"}`
	lateStoodSeries   = `test_role_late_acceptances{copy="stood"}`
	marksPassedSeries = "test_role_recovery_marks_passed"
)

// counted is what series counts on the rig's listener's metrics, 0 for a series nothing counted.
func (rig *crashRig) counted(series string) int64 {
	rig.t.Helper()
	recorder := httptest.NewRecorder()
	rig.harness.metrics.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return max(counterValue(rig.t, recorder.Body.String(), series), 0)
}

// linesOf is every record the rig's listener logged as name for eventID, in log order.
func (rig *crashRig) linesOf(name, eventID string) []map[string]any {
	return linesIn(rig.harness.logs.String(), name, map[string]any{"event_id": eventID})
}

// reachedSessions is each session that the session relay's lines for a late replacement it sent its
// own holder and the kept walk's lines for a copy it forwarded name for eventID, once each and
// sorted: the sessions the message reached, joined by its event id.
func (rig *crashRig) reachedSessions(eventID string) []string {
	reached := map[string]bool{}
	for _, line := range rig.linesOf(lateRelaySentLine, eventID) {
		reached[fmt.Sprint(line["session_id"])] = true
	}
	for _, line := range rig.linesOf(hourForwardLine, eventID) {
		if _, kept := line["kept_at"]; kept {
			reached[fmt.Sprint(line["session_id"])] = true
		}
	}
	return slices.Sorted(maps.Keys(reached))
}

// markPasses is the stream_seq of each line in which recovery went past a marked replacement of
// eventID, in log order. Each must name session, whose subject holds the marked replacement.
func (rig *crashRig) markPasses(eventID, session string) []uint64 {
	rig.t.Helper()
	var seqs []uint64
	for _, line := range rig.linesOf(markPassedLine, eventID) {
		if line["session_id"] != session {
			rig.t.Fatalf("recovery's go-past line names session %v, want %s, whose subject holds the marked replacement: %v", line["session_id"], session, line)
		}
		seq, _ := line["stream_seq"].(float64)
		seqs = append(seqs, uint64(seq))
	}
	return seqs
}

// chainLength is the measured length of eventID's chain: how many distinct stream_seq values
// recovery's go-past lines of eventID carry, so a replay does not lengthen it.
func (rig *crashRig) chainLength(eventID, session string) int {
	return len(slices.Compact(slices.Sorted(slices.Values(rig.markPasses(eventID, session)))))
}

// requireMarkPasses fails t unless recovery logged one go-past line of eventID naming session for
// each of seqs, the marked replacements' own stream sequences, in that order, and counted each.
func requireMarkPasses(t *testing.T, rig *crashRig, eventID, session string, seqs ...uint64) {
	t.Helper()
	if got := rig.markPasses(eventID, session); !slices.Equal(got, seqs) {
		t.Fatalf("recovery logged going past marked replacements of event %s at %v, want %v", eventID, got, seqs)
	}
	if passed := rig.counted(marksPassedSeries); passed != int64(len(seqs)) {
		t.Fatalf("%s counts %d, want %d", marksPassedSeries, passed, len(seqs))
	}
}

// requireLateAcceptances fails t unless recovery logged one acceptance of a late replacement of
// eventID for each outcome of copies (stored or stood), in that order, each naming session, whose
// agent subject holds the replacement, and counted each by its outcome alone.
func requireLateAcceptances(t *testing.T, rig *crashRig, eventID, session string, copies ...string) {
	t.Helper()
	lines := rig.linesOf(lateAcceptedLine, eventID)
	got := make([]string, len(lines))
	for i, line := range lines {
		got[i] = fmt.Sprint(line["copy"])
		if line["session_id"] != session {
			t.Fatalf("recovery's acceptance of a late replacement of event %s names session %v, want %s: %v", eventID, line["session_id"], session, line)
		}
	}
	if !slices.Equal(got, copies) {
		t.Fatalf("recovery logged its acceptances of a late replacement of event %s with copy %q, want %q", eventID, got, copies)
	}
	want := map[string]int64{}
	for _, outcome := range copies {
		want[outcome]++
	}
	if stored, stood := rig.counted(lateStoredSeries), rig.counted(lateStoodSeries); stored != want["stored"] || stood != want["stood"] {
		t.Fatalf("the late acceptances counted %d stored and %d stood, want %d and %d", stored, stood, want["stored"], want["stood"])
	}
}

// requireDeliveries fails t unless frames, what who received of a message, holds from least to most
// deliveries, each under eventID.
func requireDeliveries(t *testing.T, who string, frames []relayedFrame, eventID string, least, most int) {
	t.Helper()
	ok := len(frames) >= least && len(frames) <= most
	for _, frame := range frames {
		ok = ok && frame.item.EventID == eventID
	}
	if !ok {
		t.Fatalf("%s received the message %d times %v, want %d to %d times, each under event %s", who, len(frames), frameEvents(frames), least, most, eventID)
	}
}

// arbitrationCopies is how many takeover copies of replacement, the frame stored at seq on an agent
// subject, role's kept lanes hold under its arbitration id (takenFrameMsgID); a withdrawal mark under
// that id is no copy.
func arbitrationCopies(t *testing.T, rig *crashRig, role string, replacement contracts.Envelope, seq uint64) int {
	t.Helper()
	id := takenFrameMsgID(strings.TrimPrefix(replacement.DedupeKey, contracts.RoleForwardDedupePrefix), role, seq)
	return countStoredMatching(t, rig.harness.client, bus.KeptTopicPrefix+">", func(stored bus.StoredMessage) bool {
		if stored.MsgID != id {
			return false
		}
		frame, err := readRoleFrame(stored.Data)
		return err == nil && !isWithdrawnFrame(frame.envelope().DedupeKey, stored.MsgID, role)
	})
}

// replacementAfter is the first frame of message that subject holds at a sequence other than skip
// and that carries no KeptAt: a replacement a recovery or a send stored there, not the kept walk's
// forward of a copy.
func replacementAfter(t *testing.T, rig *crashRig, subject, message string, skip uint64) (storedEnvelope, bool) {
	t.Helper()
	for _, stored := range rig.stored(subject) {
		if stored.item.PayloadSummary == message && stored.seq != skip && stored.item.KeptAt == nil {
			return stored, true
		}
	}
	return storedEnvelope{}, false
}

// takeoverRecordOf is the takeover record of role taken from previous, as the listener reads it.
func takeoverRecordOf(t *testing.T, rig *crashRig, role, previous string) bus.StoredTakeoverRecord {
	t.Helper()
	records, err := rig.cfg().client.TakeoverRecords(testwait.Context(t), role)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range records {
		if record.Record.Previous == previous {
			return record
		}
	}
	t.Fatalf("no takeover record of role %s names %s: %+v", role, previous, records)
	return bus.StoredTakeoverRecord{}
}

// awaitFrameOf reads stand's frames until one of message arrives, and returns it.
func awaitFrameOf(t *testing.T, stand *sessionStandIn, who, message string) relayedFrame {
	t.Helper()
	for {
		frame := testwait.Receive(t, who+" to receive a frame of "+message, stand.frames)
		if frame.item.PayloadSummary == message {
			return frame
		}
	}
}

// withdrawalPause holds the publish route's withdrawal of its own late forward (beforeWithdraw) while
// armed, after the stream stored the forward and before the claim read its mark follows, until the
// row resumes it.
type withdrawalPause struct {
	role   string
	armed  atomic.Bool
	held   chan struct{}
	resume chan struct{}
	done   chan struct{}
}

func newWithdrawalPause(t *testing.T, role string) *withdrawalPause {
	pause := &withdrawalPause{role: role, held: make(chan struct{}), resume: make(chan struct{}), done: make(chan struct{})}
	t.Cleanup(func() { close(pause.done) })
	return pause
}

// hold is the beforeWithdraw seam of the pause.
func (p *withdrawalPause) hold(role string, _ uint64) {
	if role != p.role || !p.armed.Load() {
		return
	}
	select {
	case p.held <- struct{}{}:
	case <-p.done:
		return
	}
	select {
	case <-p.resume:
	case <-p.done:
	}
}

// namedOriginal stores the prompt original F of the event body sends on origin's own subject: E1,
// an envelope of its own under the body's key (publishedEnvelope), a key that names its upstream
// event, issued issuedEarlier before now and forwarded to origin as the role lane forwards it, with
// its withdrawal fact, an explicitly identified fixture.
func namedOriginal(t *testing.T, rig *crashRig, origin, body string, issuedEarlier time.Duration) (contracts.Envelope, bus.StoredMessage) {
	t.Helper()
	ctx, client := testwait.Context(t), rig.cfg().client
	item := publishedEnvelope(t, body)
	if !contracts.DedupeKeyNamesTheUpstreamEvent(item) {
		t.Fatalf("the row's key %q names no upstream event", item.DedupeKey)
	}
	item.IssuedAt -= issuedEarlier.Milliseconds()
	forward := roleForward{item: item, sessionID: origin}
	subject := contracts.LegacyAgentSubject(origin)
	ack, err := client.PublishStoredAck(ctx, subject, forward.forwarded(), forward.msgID(subject))
	if err != nil {
		t.Fatal(err)
	}
	original, err := readStoredAt(ctx, client, subject, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	indexFixture(t, client, rig.cfg().takeoverFaults, original, nil)
	return item, original
}

// lateMark is a forward a publish-route operation stored late with its own fresh receipt and then
// marked: its event id, the record the stream holds on the holder's subject, and what the holder's
// relay sent of it before the mark.
type lateMark struct {
	event  string
	stored bus.StoredMessage
	sent   []relayedFrame
}

// markLateForward has the publish route send body to role's holder, store its forward W there late
// with its own fresh receipt and then mark it (answeredLateForward, withdrawLateForward): the forward
// the row selects waits inside the listener until the row's clock passes the route's fence, the route
// pauses before the claim read its withdrawal follows, holder's relay, where stand is it, sends W
// while holder still holds role, the claim moves to other, and the route marks W and answers 504.
// The sender does not send again.
func markLateForward(t *testing.T, rig *crashRig, pause *withdrawalPause, holder, other, role, body, message string, stand *sessionStandIn, forward func(contracts.Envelope) bool) lateMark {
	t.Helper()
	ctx, subject := testwait.Context(t), contracts.LegacyAgentSubject(holder)
	marksBefore := withdrawalMarks(t, rig, role, "")
	held, release := rig.holdForwardOf(forward)
	pause.armed.Store(true)
	defer pause.armed.Store(false)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body) }()
	testwait.Receive(t, "the publish's forward to "+holder+" waiting inside the listener", held)
	rig.clock.advance(56 * time.Minute)
	release()
	testwait.Receive(t, "the publish route's withdrawal of its late forward to "+holder+", before its claim read", pause.held)
	var sent []relayedFrame
	if stand != nil {
		sent = append(sent, awaitFrameOf(t, stand, holder, message))
	}
	rig.claim(rig.away, other, role)
	pause.resume <- struct{}{}
	answer := testwait.Receive(t, "the publish's answer once its late forward was withdrawn", answered)
	var failure listenerwire.RoleSendFailure
	if err := json.Unmarshal(answer.Body.Bytes(), &failure); err != nil || answer.Code != http.StatusGatewayTimeout || failure.Holder != holder || !strings.Contains(failure.Error, roles.ErrForwardStoredTooLate.Error()) {
		t.Fatalf("the publish answered %d %s, want 504 delivery_failed naming %s and %q", answer.Code, answer.Body.String(), holder, roles.ErrForwardStoredTooLate)
	}
	frames := rig.stored(subject)
	for i := len(frames) - 1; i >= 0; i-- {
		if frames[i].item.PayloadSummary != message || frames[i].item.KeptAt != nil {
			continue
		}
		marked, err := readStoredAt(ctx, rig.cfg().client, subject, frames[i].seq)
		if err != nil {
			t.Fatal(err)
		}
		if marks := withdrawalMarks(t, rig, role, ""); marks != marksBefore+1 {
			t.Fatalf("the kept lane holds %d withdrawal marks after the publish's late withdrawal, want %d", marks, marksBefore+1)
		}
		if len(sent) == 1 && sent[0].seq != marked.Sequence {
			t.Fatalf("%s's relay sent the message at %d, want the late forward W at %d", holder, sent[0].seq, marked.Sequence)
		}
		return lateMark{event: frames[i].item.EventID, stored: marked, sent: sent}
	}
	t.Fatalf("%s's subject holds no forward of the publish", holder)
	return lateMark{}
}

// requireSharedForwardID fails t unless W, the publish route's forward to holder of a second
// envelope of first's event, is stored under the message id recovery names its first forward of
// first to holder by, with the original on another session's subject: the forward key
// RoleForwardDedupeKey gives, which is the publish route's prefixed key, on holder's subject.
func requireSharedForwardID(t *testing.T, first contracts.Envelope, holder string, marked bus.StoredMessage) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(holder)
	recovery := roleForward{item: first, sessionID: holder}.msgID(subject)
	if key := contracts.RoleForwardDedupeKey(first, holder); key != contracts.RoleForwardDedupePrefix+first.DedupeKey || marked.MsgID != recovery {
		t.Fatalf("the publish route stored W under %q and recovery names its first forward to %s %q, under the forward key %q: the two ids differ", marked.MsgID, holder, recovery, key)
	}
}

// runConsumedWhileAwayDuplicateWinner is consumed_while_away/duplicate_winner, where the mark a
// recovery meets is the publish route's late withdrawal of its own forward: holder holds role, the
// publish route's forward W of a second envelope E2 of a named event stores late on holder's subject
// past the route's fence, the claim moves to next and the route marks W. holder's relay reads W while
// next holds the role and, W's mark standing, acknowledges it unsent (relayFrameWithdrawn), and the
// claim returns to holder. The relay of origin, whose subject holds the event's prompt original F
// (E1) with a fixture fact, recovers F: its first forward to holder carries W's message id and meets
// W as a plain duplicate. The copy check finds W's mark, recovery goes past it, forwarding W's own
// envelope again to holder, and accepts that late onward replacement on its stored copy. Only the
// onward replacement and its copy reach holder, once or twice, each under E2's event id; F is
// acknowledged only after the onward replacement is stored, which has one arbitration copy, and
// recovery logs and counts its one pass of W's mark and one stored acceptance.
func runConsumedWhileAwayDuplicateWinner(t *testing.T) {
	rig := newCrashRig(t)
	const origin, holder, next, role, message = "ses_marked_origin", "ses_marked_holder", "ses_marked_next", "marked-winner", "the marked late winner's message"
	rig.gone(origin)
	rig.gone(holder)
	rig.gone(next)
	cfg, ctx := rig.cfg(), testwait.Context(t)
	pause := newWithdrawalPause(t, role)
	setTakeoverFaults(t, cfg, takeoverFaultSet{skipClaimHandover: func(string) bool { return true }, beforeWithdraw: pause.hold})
	rig.claim(rig.away, holder, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	first, original := namedOriginal(t, rig, origin, body, 0)
	marked := markLateForward(t, rig, pause, holder, next, role, body, message, nil, func(item contracts.Envelope) bool { return item.PayloadSummary == message })
	requireSharedForwardID(t, first, holder, marked.stored)
	stand := comeBack(t, rig, holder, role, message, marked.stored.Sequence, false)
	rig.claim(rig.mux, holder, role)

	met, proceed := make(chan struct{}), make(chan struct{})
	letProceed := sync.OnceFunc(func() { close(proceed) })
	defer letProceed()
	var meeting sync.Once
	var onward struct {
		sync.Mutex
		seq, floor uint64
		err        error
	}
	rig.afterStoreOf(func(forwarded contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		switch {
		case ack.Duplicate && ack.Sequence == marked.stored.Sequence && forwarded.EventID == first.EventID:
			meeting.Do(func() {
				close(met)
				<-proceed
			})
		case !ack.Duplicate && ack.Sequence > marked.stored.Sequence && forwarded.EventID == marked.event && forwarded.KeptAt == nil:
			onward.Lock()
			if onward.seq == 0 {
				onward.seq = ack.Sequence
				info, err := rig.consumers.Info(ctx, origin)
				if onward.err = err; err == nil {
					onward.floor = info.AckFloor.Stream
				}
			}
			onward.Unlock()
		}
		return ack, nil
	})

	old := rig.relayed(origin, answerDone)
	testwait.Receive(t, "the recovery's first forward to "+holder+" meeting W as its duplicate", met)
	info, err := rig.consumers.Info(ctx, origin)
	if err != nil {
		t.Fatal(err)
	}
	if info.AckFloor.Stream >= original.Sequence {
		t.Fatalf("the original at %d was acknowledged before its recovery settled W", original.Sequence)
	}
	letProceed()
	awaitAcked(t, rig.consumers, origin, original.Sequence)
	if got := framesOf(rig.throughMarker(old, origin), message); len(got) != 0 {
		t.Fatalf("the withdrawn original reached %s: %v", origin, frameEvents(got))
	}
	got := framesOf(rig.throughHandover(stand, holder, role), message)
	requireDeliveries(t, holder, got, marked.event, 1, 2)
	onward.Lock()
	seq, floor, floorErr := onward.seq, onward.floor, onward.err
	onward.Unlock()
	if seq == 0 || floorErr != nil || floor >= original.Sequence {
		t.Fatalf("recovery stored no onward replacement past the marked W at %d before it acknowledged the original at %d: onward replacement at %d, the original's floor then %d (%v)", marked.stored.Sequence, original.Sequence, seq, floor, floorErr)
	}
	if !slices.ContainsFunc(got, func(frame relayedFrame) bool { return frame.seq == seq }) {
		t.Fatalf("%s received %v, never the onward replacement at %d", holder, frameEvents(got), seq)
	}
	replacement := storedEnvelopesFrom(t, ctx, cfg.client, contracts.LegacyAgentSubject(holder), seq)[0]
	if copies := arbitrationCopies(t, rig, role, replacement.item, seq); copies != 1 {
		t.Fatalf("role %s's kept lanes hold %d arbitration copies of the onward replacement at %d, want one", role, copies, seq)
	}
	requireMarkPasses(t, rig, marked.event, holder, marked.stored.Sequence)
	requireLateAcceptances(t, rig, marked.event, holder, "stored")
	if reached := rig.reachedSessions(marked.event); !slices.Equal(reached, []string{holder}) {
		t.Fatalf("the lines of event %s name the sessions %v, want %s alone", marked.event, reached, holder)
	}
}

// runRelaySentBeforeMark is relay_sent_before_mark, and with chain two_mark_chain, where each mark is
// the publish route's late withdrawal of its own forward. holder's relay sends the publish route's
// late forward W of a second envelope E2 of a named event while holder holds role; the claim then
// moves to other, the route marks W, and the claim returns. With chain, the route's repeat of the
// send meets W as its
// duplicate, finds the mark and forwards W's envelope past it; that forward W2 stores late with the
// route's own fresh receipt, holder's relay sends it, the claim moves to other, the route marks W2,
// and the claim returns. The sender sends no more. The relay of origin then recovers the event's
// prompt original F (E1), whose first forward meets W as its duplicate: recovery goes past each mark
// in turn and accepts the late onward replacement on its stored copy. holder receives each marked
// replacement from its relay, the onward replacement and the kept walk's forward of its copy: three
// deliveries, or four with chain, all under E2's event id. Recovery logs one go-past line for each
// mark with the marked replacement's own stream sequence and counts each, and the chain's measured
// length is the number of marks.
func runRelaySentBeforeMark(t *testing.T, chain bool) {
	rig := newCrashRig(t)
	const origin, holder, other, role, message = "ses_sent_origin", "ses_sent_holder", "ses_sent_other", "sent-before-mark", "the message a relay sent before its mark"
	rig.gone(origin)
	rig.gone(other)
	cfg := rig.cfg()
	pause := newWithdrawalPause(t, role)
	setTakeoverFaults(t, cfg, takeoverFaultSet{skipClaimHandover: func(string) bool { return true }, beforeWithdraw: pause.hold})
	stand := rig.relayed(holder, answerDone)
	rig.claim(rig.mux, holder, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	first, original := namedOriginal(t, rig, origin, body, 0)
	marks := []lateMark{markLateForward(t, rig, pause, holder, other, role, body, message, stand, func(item contracts.Envelope) bool { return item.PayloadSummary == message })}
	requireSharedForwardID(t, first, holder, marks[0].stored)
	rig.claim(rig.mux, holder, role)
	if chain {
		w := marks[0]
		marks = append(marks, markLateForward(t, rig, pause, holder, other, role, body, message, stand, func(item contracts.Envelope) bool {
			return item.PayloadSummary == message && item.EventID == w.event
		}))
		if want := withdrawnForwardMsgID(w.stored.MsgID, w.stored.Sequence); marks[1].stored.MsgID != want || marks[1].event != w.event {
			t.Fatalf("the repeat's forward past W stored event %s under %q, want W's event %s under the chain's extension %q", marks[1].event, marks[1].stored.MsgID, w.event, want)
		}
		rig.claim(rig.mux, holder, role)
		// The kept walk judges a copy's keep window by the listener's clock against the stream's
		// own time of the copy's store, which no offset moves (crashRig.storedAt covers forwards
		// alone). Two fences put the clock 112 minutes ahead, past the hour of the copy recovery
		// is about to store, so the row steps it back to the one fence's lead relay_sent_before_mark
		// runs at. W and W2 keep the lateness their stores recorded.
		rig.clock.advance(-56 * time.Minute)
	}
	old := rig.relayed(origin, answerDone)
	awaitAcked(t, rig.consumers, origin, original.Sequence)
	if got := framesOf(rig.throughMarker(old, origin), message); len(got) != 0 {
		t.Fatalf("the withdrawn original reached %s: %v", origin, frameEvents(got))
	}
	event := marks[0].event
	var got []relayedFrame
	seqs := make([]uint64, len(marks))
	for i, mark := range marks {
		got = append(got, mark.sent...)
		seqs[i] = mark.stored.Sequence
	}
	got = append(got, framesOf(rig.throughHandover(stand, holder, role), message)...)
	requireDeliveries(t, holder, got, event, len(marks)+2, len(marks)+2)
	requireMarkPasses(t, rig, event, holder, seqs...)
	if length := rig.chainLength(event, holder); length != len(marks) {
		t.Fatalf("the chain of event %s measures %d, want %d", event, length, len(marks))
	}
	requireLateAcceptances(t, rig, event, holder, "stored")
	if reached := rig.reachedSessions(event); !slices.Equal(reached, []string{holder}) {
		t.Fatalf("the lines of event %s name the sessions %v, want %s alone", event, reached, holder)
	}
}

// runChainDeadlineAfterSwitch is chain_deadline_after_switch where the mark is the publish route's
// late withdrawal of its own forward. The event's prompt original F (E1) was issued ten minutes
// before the publish route's second envelope E2, whose late forward W the route marks on holder's
// subject. holder's relay reads W while other holds the role and acknowledges it undelivered, and
// the claim returns.
// The relay of origin recovers F: its first forward meets W as its duplicate, and once the stream
// answers it the row's clock stands past the hold bound measured from F's IssuedAt and inside the
// one measured from W's. Recovery goes past W's mark and starts no further forward: the relay gives F
// back unsettled, and after the bound nothing is forwarded, nothing is acknowledged, the kept cursor
// does not move, nothing is accepted and no line names a session that received the message.
func runChainDeadlineAfterSwitch(t *testing.T) {
	rig := newCrashRig(t)
	const origin, holder, other, role, message = "ses_deadline_origin", "ses_deadline_holder", "ses_deadline_other", "chain-deadline", "the message whose chain passes its bound"
	rig.gone(origin)
	rig.gone(holder)
	rig.gone(other)
	cfg, ctx := rig.cfg(), testwait.Context(t)
	pause := newWithdrawalPause(t, role)
	var originalSeq atomic.Uint64
	var reads atomic.Int32
	setTakeoverFaults(t, cfg, takeoverFaultSet{
		skipClaimHandover: func(string) bool { return true },
		beforeWithdraw:    pause.hold,
		withdrawalRead: func(r string, seq uint64) error {
			if r == role && seq == originalSeq.Load() && reads.Add(1) > 1 {
				return errors.New("the row observes the original's one recovery past its bound")
			}
			return nil
		},
	})
	rig.claim(rig.away, holder, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	first, original := namedOriginal(t, rig, origin, body, 10*time.Minute)
	originalSeq.Store(original.Sequence)
	marked := markLateForward(t, rig, pause, holder, other, role, body, message, nil, func(item contracts.Envelope) bool { return item.PayloadSummary == message })
	requireSharedForwardID(t, first, holder, marked.stored)
	back := comeBack(t, rig, holder, role, message, marked.stored.Sequence, false)
	rig.claim(rig.mux, holder, role)
	frame, err := readRoleFrame(marked.stored.Data)
	if err != nil {
		t.Fatal(err)
	}
	originalBound := time.UnixMilli(first.IssuedAt).Add(roleHoldBound)
	switchedAt := originalBound.Add(time.Minute)
	if replacementBound := time.UnixMilli(frame.envelope().IssuedAt).Add(roleHoldBound); !switchedAt.Before(replacementBound) {
		t.Fatalf("the row's clock past F's bound %s is not inside W's bound %s", switchedAt, replacementBound)
	}
	cursorBefore, err := cfg.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatal(err)
	}
	var switched sync.Once
	rig.afterStoreOf(func(forwarded contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if ack.Duplicate && ack.Sequence == marked.stored.Sequence && forwarded.EventID == first.EventID {
			switched.Do(func() { rig.clock.set(switchedAt) })
		}
		return ack, nil
	})
	rig.relayed(origin, answerDone)
	testwait.Until(t, "the recovery of the original at "+fmt.Sprint(original.Sequence)+" to end, acknowledged or given back", func() (string, bool) {
		info, err := rig.consumers.Info(ctx, origin)
		if err != nil {
			return err.Error(), false
		}
		gaveBack := linesIn(rig.harness.logs.String(), relayGaveBackLine, map[string]any{"session_id": origin, "stream_seq": float64(original.Sequence)})
		return fmt.Sprintf("floor %d, %d lines giving it back", info.AckFloor.Stream, len(gaveBack)), info.AckFloor.Stream >= original.Sequence || len(gaveBack) > 0
	})
	if onward, forwarded := replacementAfter(t, rig, contracts.LegacyAgentSubject(holder), message, marked.stored.Sequence); forwarded {
		t.Fatalf("recovery forwarded to %s after the hold bound: %s's subject holds the message at %d after W at %d", holder, holder, onward.seq, marked.stored.Sequence)
	}
	info, err := rig.consumers.Info(ctx, origin)
	if err != nil {
		t.Fatal(err)
	}
	if info.AckFloor.Stream >= original.Sequence {
		t.Fatalf("the original at %d was acknowledged after its hold bound: floor %d", original.Sequence, info.AckFloor.Stream)
	}
	gaveBack := linesIn(rig.harness.logs.String(), relayGaveBackLine, map[string]any{"session_id": origin, "stream_seq": float64(original.Sequence)})
	if len(gaveBack) != 1 || !strings.Contains(fmt.Sprint(gaveBack[0]["error"]), "past its recovery bound") {
		t.Fatalf("the relay gave the original at %d back %d times %v, want once, for its recovery bound", original.Sequence, len(gaveBack), gaveBack)
	}
	requireMarkPasses(t, rig, marked.event, holder, marked.stored.Sequence)
	cursorAfter, err := cfg.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatal(err)
	}
	if cursorAfter.Cursor.Kept != cursorBefore.Cursor.Kept {
		t.Fatalf("the kept cursor moved from %d to %d after the hold bound", cursorBefore.Cursor.Kept, cursorAfter.Cursor.Kept)
	}
	requireLateAcceptances(t, rig, marked.event, holder)
	if reached := rig.reachedSessions(marked.event); len(reached) != 0 {
		t.Fatalf("the lines of event %s name the sessions %v after the hold bound, want none", marked.event, reached)
	}
	if got := framesOf(rig.throughHandover(back, holder, role), message); len(got) != 0 {
		t.Fatalf("%s received the message after the hold bound: %v", holder, frameEvents(got))
	}
}

// runChainReplay is chain_replay where the mark is the publish route's late withdrawal of its own
// forward. The relay of origin recovers the event's prompt original F (E1): its first forward meets
// the marked W as its duplicate, recovery goes past W and stores the onward replacement W2, and that
// run ends before it publishes W2's takeover copy (lateCopyPublish), giving F back. The relay's next
// delivery of F runs recovery again from F: it goes past W once more, meets W2 as its duplicate and
// accepts it on its stored copy. The two go-past lines carry W's stream sequence, the counter counts
// both, and the chain's measured length is one. holder's relay reads its subject only once recovery
// settled and sends no marked frame (relayFrameWithdrawn), so holder receives W2 and the kept walk's
// forward of its copy, once or twice, and the lines of the event name holder alone.
func runChainReplay(t *testing.T) {
	rig := newCrashRig(t)
	const origin, holder, other, role, message = "ses_replay_origin", "ses_replay_holder", "ses_replay_other", "chain-replay", "the message whose recovery runs twice"
	rig.gone(origin)
	rig.gone(holder)
	rig.gone(other)
	cfg := rig.cfg()
	pause := newWithdrawalPause(t, role)
	var markedSeq atomic.Uint64
	var ended atomic.Bool
	setTakeoverFaults(t, cfg, takeoverFaultSet{
		skipClaimHandover: func(string) bool { return true },
		beforeWithdraw:    pause.hold,
		lateCopyPublish: func(r string, seq uint64) error {
			if marked := markedSeq.Load(); r == role && marked != 0 && seq != marked && ended.CompareAndSwap(false, true) {
				return errors.New("the recovery run ends before it publishes the onward replacement's takeover copy")
			}
			return nil
		},
	})
	rig.claim(rig.away, holder, role)
	body := keyedRoleMessage(t, role, crashSender, message)
	first, original := namedOriginal(t, rig, origin, body, 0)
	marked := markLateForward(t, rig, pause, holder, other, role, body, message, nil, func(item contracts.Envelope) bool { return item.PayloadSummary == message })
	requireSharedForwardID(t, first, holder, marked.stored)
	markedSeq.Store(marked.stored.Sequence)
	rig.claim(rig.away, holder, role)
	rig.relayed(origin, answerDone)
	awaitAcked(t, rig.consumers, origin, original.Sequence)
	stand := rig.relayed(holder, answerDone)
	requireDeliveries(t, holder, framesOf(rig.throughHandover(stand, holder, role), message), marked.event, 1, 2)
	if length := rig.chainLength(marked.event, holder); length != 1 {
		t.Fatalf("the chain of event %s measures %d, want 1: the replay went past the same W at %d", marked.event, length, marked.stored.Sequence)
	}
	requireMarkPasses(t, rig, marked.event, holder, marked.stored.Sequence, marked.stored.Sequence)
	requireLateAcceptances(t, rig, marked.event, holder, "stored")
	if reached := rig.reachedSessions(marked.event); !slices.Equal(reached, []string{holder}) {
		t.Fatalf("the lines of event %s name the sessions %v, want %s alone", marked.event, reached, holder)
	}
	onward, found := replacementAfter(t, rig, contracts.LegacyAgentSubject(holder), message, marked.stored.Sequence)
	if !found {
		t.Fatalf("%s's subject holds no onward replacement past W at %d", holder, marked.stored.Sequence)
	}
	if copies := arbitrationCopies(t, rig, role, onward.item, onward.seq); copies != 1 {
		t.Fatalf("role %s's kept lanes hold %d arbitration copies of the onward replacement at %d, want one", role, copies, onward.seq)
	}
}

// runLateAcceptanceAnswerLost is late_acceptance_answer_lost. A takeover pass of the record previous
// left recovers the withdrawn prompt original F on previous's subject for the role's holder next:
// recovery stores the late replacement W on next's subject and its copy check stores W's takeover
// copy. Then either the copy's answer is lost, so the pass ends unsettled, or, with stop, the pass
// stops before it acknowledges F, its record write, once recovery accepted W. The next pass recovers
// F again, meets W as its forward's duplicate and its copy as standing, and accepts on it: role's
// kept lane holds that one copy of W, next receives the message once or twice under W's event id,
// and the listener logs and counts the retry's acceptance as stood, after the stopped pass's
// acceptance as stored; the relay's and the kept walk's lines of the event name next alone.
func runLateAcceptanceAnswerLost(t *testing.T, stop bool) {
	rig := newCrashRig(t)
	const previous, next, role = "ses_lost_previous", "ses_lost_next", "late-lost"
	cfg, ctx := rig.cfg(), testwait.Context(t)
	rig.gone(previous)
	passCtx, stopPass := context.WithCancel(ctx)
	defer stopPass()
	var originalSeq atomic.Uint64
	setTakeoverFaults(t, cfg, takeoverFaultSet{
		skipClaimHandover: func(string) bool { return true },
		beforeRecordWrite: func(r, p string, at uint64, _ bool) {
			if stop && r == role && p == previous && at > originalSeq.Load() {
				stopPass()
			}
		},
	})
	rig.claim(rig.away, previous, role)
	item, original := indexOriginal(t, cfg.client, previous, role)
	indexFixture(t, cfg.client, cfg.takeoverFaults, original, nil)
	originalSeq.Store(original.Sequence)
	stand := rig.relayed(next, answerDone)
	rig.claim(rig.mux, next, role)
	rig.clock.advance(lateFrameAge + time.Minute)
	passCfg := rig.cfg()
	if !stop {
		publish := passCfg.keepPublish
		var lost atomic.Bool
		passCfg.keepPublish = func(ctx context.Context, subject string, kept contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
			ack, err := publish(ctx, subject, kept, msgID, keep)
			if err == nil && !ack.Duplicate && kept.EventID == item.EventID && lost.CompareAndSwap(false, true) {
				return bus.StoredAck{}, fmt.Errorf("%w: the answer to the copy the stream stored was lost", bus.ErrUnacknowledged)
			}
			return ack, err
		}
	}
	_, firstErr := runTakeoverPass(passCtx, passCfg, takeoverRecordOf(t, rig, role, previous))
	result, err := runTakeoverPass(ctx, passCfg, takeoverRecordOf(t, rig, role, previous))
	if err != nil {
		t.Fatalf("the takeover pass after the first: %v", err)
	}
	requireDeliveries(t, next, framesOf(rig.throughHandover(stand, next, role), item.PayloadSummary), item.EventID, 1, 2)
	accepted, found := replacementAfter(t, rig, contracts.LegacyAgentSubject(next), item.PayloadSummary, 0)
	if !found {
		t.Fatalf("%s's subject holds no replacement of event %s", next, item.EventID)
	}
	ofEvent := func(stored bus.StoredMessage) bool {
		frame, err := readRoleFrame(stored.Data)
		return err == nil && frame.envelope().EventID == item.EventID
	}
	if copies, kept := arbitrationCopies(t, rig, role, accepted.item, accepted.seq), countStoredMatching(t, cfg.client, bus.KeptRoleSubject(role), ofEvent); copies != 1 || kept != 1 {
		t.Fatalf("role %s's kept lane holds %d copies of event %s, %d of them the arbitration copy of W at %d; want that one copy alone", role, kept, item.EventID, copies, accepted.seq)
	}
	if stop {
		requireLateAcceptances(t, rig, item.EventID, next, "stored", "stood")
	} else {
		requireLateAcceptances(t, rig, item.EventID, next, "stood")
	}
	if reached := rig.reachedSessions(item.EventID); !slices.Equal(reached, []string{next}) {
		t.Fatalf("the lines of event %s name the sessions %v, want %s alone", item.EventID, reached, next)
	}
	if firstErr == nil || (!stop && !errors.Is(firstErr, errLateFrameUnsettled)) {
		t.Fatalf("the first takeover pass ended with %v, want it to end before it acknowledged the original", firstErr)
	}
	if result.record.Record.Next <= original.Sequence {
		t.Fatalf("the retry's takeover pass did not acknowledge the original at %d: next %d", original.Sequence, result.record.Record.Next)
	}
}

// runLateAcceptanceRoleMovesAfterRelay is late_acceptance_role_moves_after_relay. holder's relay
// recovers the withdrawn prompt original F on its own subject: recovery stores the late replacement W
// there and accepts it on its stored takeover copy, whose handover waits behind the row's hold of the
// role's kept lane. holder's relay sends W to holder, the role then moves to next, and the kept walk
// forwards W's copy to next: each of the two sessions receives the message once, under W's event
// id, and the relay's line and the walk's line name the two.
func runLateAcceptanceRoleMovesAfterRelay(t *testing.T) {
	rig := newCrashRig(t)
	const holder, next, role = "ses_after_relay_holder", "ses_after_relay_next", "moves-after-relay"
	cfg, ctx := rig.cfg(), testwait.Context(t)
	setTakeoverFaults(t, cfg, takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	nextStand := rig.relayed(next, answerDone)
	rig.gone(holder)
	rig.claim(rig.away, holder, role)
	item, original := indexOriginal(t, cfg.client, holder, role)
	indexFixture(t, cfg.client, cfg.takeoverFaults, original, nil)
	rig.clock.advance(lateFrameAge + time.Minute)
	release, held := cfg.roleKeepDrains.hold(ctx, role)
	if !held {
		t.Fatal("hold the role's kept-lane handover")
	}
	release = sync.OnceFunc(release)
	defer release()
	stand := rig.relayed(holder, answerDone)
	awaitAcked(t, rig.consumers, holder, original.Sequence)
	sent := framesOf(rig.throughMarker(stand, holder), item.PayloadSummary)
	requireDeliveries(t, holder+", before the role moved,", sent, item.EventID, 1, 1)
	rig.claim(rig.mux, next, role)
	release()
	requireDeliveries(t, next, framesOf(rig.throughHandover(nextStand, next, role), item.PayloadSummary), item.EventID, 1, 1)
	requireDeliveries(t, holder, append(sent, framesOf(rig.throughMarker(stand, holder), item.PayloadSummary)...), item.EventID, 1, 1)
	accepted, found := replacementAfter(t, rig, contracts.LegacyAgentSubject(holder), item.PayloadSummary, original.Sequence)
	if !found {
		t.Fatalf("%s's subject holds no replacement of event %s", holder, item.EventID)
	}
	if copies := arbitrationCopies(t, rig, role, accepted.item, accepted.seq); copies != 1 {
		t.Fatalf("role %s's kept lanes hold %d arbitration copies of W at %d, want one", role, copies, accepted.seq)
	}
	requireLateAcceptances(t, rig, item.EventID, holder, "stored")
	if reached, want := rig.reachedSessions(item.EventID), slices.Sorted(slices.Values([]string{holder, next})); !slices.Equal(reached, want) {
		t.Fatalf("the lines of event %s name the sessions %v, want %v", item.EventID, reached, want)
	}
}

// runLateAcceptanceRoleMovesBeforeRelay is late_acceptance_role_moves_before_relay. A takeover pass
// of the record previous left recovers the withdrawn prompt original F on previous's subject for the
// role's holder: recovery stores the late replacement W on holder's subject, its copy check stores
// W's takeover copy, and it accepts W, whose handover waits behind the row's hold of the role's kept
// lane. The role moves to next before holder's relay reads W; the relay then copies W to the kept lane
// instead of sending it, which meets the copy already there, and logs its copy line under W's event
// id. The kept walk forwards the one copy to next, so the message is delivered once.
func runLateAcceptanceRoleMovesBeforeRelay(t *testing.T) {
	rig := newCrashRig(t)
	const previous, holder, next, role = "ses_before_relay_previous", "ses_before_relay_holder", "ses_before_relay_next", "moves-before-relay"
	cfg, ctx := rig.cfg(), testwait.Context(t)
	setTakeoverFaults(t, cfg, takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	rig.gone(previous)
	rig.gone(holder)
	nextStand := rig.relayed(next, answerDone)
	rig.claim(rig.away, previous, role)
	item, original := indexOriginal(t, cfg.client, previous, role)
	indexFixture(t, cfg.client, cfg.takeoverFaults, original, nil)
	rig.claim(rig.away, holder, role)
	rig.clock.advance(lateFrameAge + time.Minute)
	release, held := cfg.roleKeepDrains.hold(ctx, role)
	if !held {
		t.Fatal("hold the role's kept-lane handover")
	}
	release = sync.OnceFunc(release)
	defer release()
	if _, err := runTakeoverPass(ctx, cfg, takeoverRecordOf(t, rig, role, previous)); err != nil {
		t.Fatalf("the takeover pass that recovers the original: %v", err)
	}
	accepted, found := replacementAfter(t, rig, contracts.LegacyAgentSubject(holder), item.PayloadSummary, 0)
	if !found {
		t.Fatalf("%s's subject holds no replacement of event %s", holder, item.EventID)
	}
	copiedBeforeMove := arbitrationCopies(t, rig, role, accepted.item, accepted.seq)
	rig.claim(rig.mux, next, role)
	stand := rig.relayed(holder, answerDone)
	awaitAcked(t, rig.consumers, holder, accepted.seq)
	release()
	requireDeliveries(t, next, framesOf(rig.throughHandover(nextStand, next, role), item.PayloadSummary), item.EventID, 1, 1)
	if got := framesOf(rig.throughMarker(stand, holder), item.PayloadSummary); len(got) != 0 {
		t.Fatalf("%s's relay sent W after the role moved: %v", holder, frameEvents(got))
	}
	if copied := linesIn(rig.harness.logs.String(), relayKeptCopyLine, map[string]any{"session_id": holder, "event_id": item.EventID}); len(copied) != 1 {
		t.Fatalf("%s's relay logged %d copy lines of event %s, want one", holder, len(copied), item.EventID)
	}
	if copiedBeforeMove != 1 {
		t.Fatalf("role %s's kept lanes held %d arbitration copies of W at %d when the role moved, want recovery's one", role, copiedBeforeMove, accepted.seq)
	}
	if copies := arbitrationCopies(t, rig, role, accepted.item, accepted.seq); copies != 1 {
		t.Fatalf("role %s's kept lanes hold %d arbitration copies of W at %d, want one", role, copies, accepted.seq)
	}
	requireLateAcceptances(t, rig, item.EventID, holder, "stored")
	if reached := rig.reachedSessions(item.EventID); !slices.Equal(reached, []string{next}) {
		t.Fatalf("the lines of event %s name the sessions %v, want %s alone", item.EventID, reached, next)
	}
}

// runLateAcceptanceCopyFromTakeover is late_acceptance_copy_from_takeover. The relay of origin
// recovers the withdrawn prompt original F on its subject for the role's holder: recovery stores the
// late replacement W on holder's subject and waits between the stream's acknowledgement and its
// acceptance. holder's relay sends W to holder, which leaves it unacknowledged, the role moves to
// next, and the takeover pass of the record holder left copies W to the kept lane, whose walk
// forwards it to next, before recovery's copy check. Recovery then finds that copy standing and
// accepts on it: each of the two sessions receives the message once, under W's event id.
func runLateAcceptanceCopyFromTakeover(t *testing.T) {
	rig := newCrashRig(t)
	const origin, holder, next, role = "ses_from_takeover_origin", "ses_from_takeover_holder", "ses_from_takeover_next", "copy-from-takeover"
	cfg, ctx := rig.cfg(), testwait.Context(t)
	setTakeoverFaults(t, cfg, takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	rig.gone(origin)
	nextStand := rig.relayed(next, answerDone)
	stand := rig.relayed(holder, crashAnswerReceived)
	rig.claim(rig.mux, holder, role)
	item, original := indexOriginal(t, cfg.client, origin, role)
	indexFixture(t, cfg.client, cfg.takeoverFaults, original, nil)
	rig.clock.advance(lateFrameAge + time.Minute)
	stored, resume := make(chan uint64, 1), make(chan struct{})
	letResume := sync.OnceFunc(func() { close(resume) })
	defer letResume()
	var holding sync.Once
	rig.afterStoreOf(func(forwarded contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if forwarded.EventID == item.EventID && forwarded.KeptAt == nil && !ack.Duplicate {
			holding.Do(func() {
				stored <- ack.Sequence
				<-resume
			})
		}
		return ack, nil
	})
	rig.relayed(origin, answerDone)
	w := testwait.Receive(t, "recovery's replacement W on "+holder+"'s subject, before recovery accepts it", stored)
	sent := awaitFrameOf(t, stand, holder, item.PayloadSummary)
	if sent.seq != w {
		t.Fatalf("%s's relay sent the message at %d, want W at %d", holder, sent.seq, w)
	}
	rig.claim(rig.mux, next, role)
	if _, err := runTakeoverPass(ctx, cfg, takeoverRecordOf(t, rig, role, holder)); err != nil {
		t.Fatalf("the takeover pass of %s's subject: %v", holder, err)
	}
	replacement := storedEnvelopesFrom(t, ctx, cfg.client, contracts.LegacyAgentSubject(holder), w)[0]
	if copies := arbitrationCopies(t, rig, role, replacement.item, w); copies != 1 {
		t.Fatalf("the takeover pass left %d copies of W at %d on role %s's kept lanes, want its one", copies, w, role)
	}
	runKeptRoleDrain(ctx, cfg, role)
	letResume()
	awaitAcked(t, rig.consumers, origin, original.Sequence)
	requireDeliveries(t, next, framesOf(rig.throughHandover(nextStand, next, role), item.PayloadSummary), item.EventID, 1, 1)
	requireDeliveries(t, holder, append([]relayedFrame{sent}, framesOf(rig.throughMarker(stand, holder), item.PayloadSummary)...), item.EventID, 1, 1)
	if copies := arbitrationCopies(t, rig, role, replacement.item, w); copies != 1 {
		t.Fatalf("role %s's kept lanes hold %d copies of W at %d, want the takeover's one", role, copies, w)
	}
	requireLateAcceptances(t, rig, item.EventID, holder, "stood")
	if reached, want := rig.reachedSessions(item.EventID), slices.Sorted(slices.Values([]string{holder, next})); !slices.Equal(reached, want) {
		t.Fatalf("the lines of event %s name the sessions %v, want %v", item.EventID, reached, want)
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
// acceptance of accepted, the replacement on session's agent subject: one arbitration copy of it,
// one acceptance of its event naming session with a stored copy and counted stored, and the
// relay's and the kept walk's lines of its event naming the one session in deliveredTo, the
// sessions whose consumers received the message.
func requireLateAcceptance(t *testing.T, rig *crashRig, role, session string, accepted storedEnvelope, deliveredTo []string) {
	t.Helper()
	eventID := accepted.item.EventID
	if copies := arbitrationCopies(t, rig, role, accepted.item, accepted.seq); copies != 1 {
		t.Fatalf("role %s's kept lanes hold %d arbitration copies of the accepted replacement at %d on %s's subject, want one", role, copies, accepted.seq, session)
	}
	requireLateAcceptances(t, rig, eventID, session, "stored")
	if reached := rig.reachedSessions(eventID); len(deliveredTo) != 1 || !slices.Equal(reached, deliveredTo) {
		t.Fatalf("the lines of event %s name the sessions %v and the message reached %v, want one session, the same", eventID, reached, deliveredTo)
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
