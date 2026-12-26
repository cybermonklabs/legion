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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func runWithdrawalRecoveryCases(t *testing.T) {
	t.Helper()
	for _, name := range []string{"named_dispatch_recovery_before_kept_drain", "named_dispatch_kept_drain_before_recovery"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCrashRig(t)
			const a, b, role, key = "ses_named_original", "ses_named_current", "named-recovery", "named-event"
			rig.gone(a)
			rig.gone(b)
			setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
			rig.claim(rig.away, a, role)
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
			if os.Getenv("WITHDRAWAL_MARK_SOURCE") == "production" {
				subject, _ := withdrawalIndexSubject(role, original.Sequence)
				stored, found, err := rig.harness.client.ExactStoredMessage(testwait.Context(t), subject)
				if err != nil || !found {
					t.Fatalf("production prompt withdrawal did not store its fact: found=%t %v", found, err)
				}
				if _, err := decodeWithdrawalFact(stored, e1, role, original.Sequence, original.Time); err != nil {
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
			awaitRecoveredAck(t, rig, a, original.Sequence)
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
		t.Parallel()
		for _, order := range []string{"relay_before_kept_walk", "kept_walk_before_relay", "forward_past_before_relay"} {
			t.Run(order, func(t *testing.T) {
				t.Parallel()
				runEventRootRecovery(t, order)
			})
		}
	})
	t.Run("timed_original_recovery", func(t *testing.T) {
		t.Parallel()
		runTimedOriginalRecovery(t)
	})
	for _, name := range []string{"recovery crosses the resolution fence", "recovery past the fence keeps a holder that still holds the role", "an edge listener's recovery past the fence stays unsettled"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runRecoveryResolutionFence(t, name)
		})
	}
	for _, name := range []string{"late duplicate winner the holder read", "late duplicate winner the holder has not read"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runLateDuplicateWinner(t, name == "late duplicate winner the holder read")
		})
	}
	t.Run("marked_late_recovery_winner", func(t *testing.T) {
		t.Parallel()
		runMarkedLateRecoveryWinner(t)
	})
	t.Run("late_acceptance_answer_lost", func(t *testing.T) {
		t.Parallel()
		for _, variant := range []string{"copy_answer_lost", "stop_before_acknowledgement"} {
			t.Run(variant, func(t *testing.T) {
				t.Parallel()
				runLateAcceptanceAnswerLost(t, variant == "stop_before_acknowledgement")
			})
		}
	})
	t.Run("late_acceptance_role_moves_after_relay", func(t *testing.T) {
		t.Parallel()
		runLateAcceptanceRoleMovesAfterRelay(t)
	})
	t.Run("late_acceptance_role_moves_before_relay", func(t *testing.T) {
		t.Parallel()
		runLateAcceptanceRoleMovesBeforeRelay(t)
	})
	t.Run("late_acceptance_copy_from_takeover", func(t *testing.T) {
		t.Parallel()
		runLateAcceptanceCopyFromTakeover(t)
	})
	t.Run("consumed_while_away", func(t *testing.T) {
		t.Parallel()
		t.Run("duplicate_winner", func(t *testing.T) {
			t.Parallel()
			runConsumedWhileAwayDuplicateWinner(t)
		})
	})
	t.Run("relay_sent_before_mark", func(t *testing.T) {
		t.Parallel()
		runRelaySentBeforeMark(t, false)
	})
	t.Run("two_mark_chain", func(t *testing.T) {
		t.Parallel()
		runRelaySentBeforeMark(t, true)
	})
	t.Run("chain_deadline_after_switch", func(t *testing.T) {
		t.Parallel()
		runChainDeadlineAfterSwitch(t)
	})
	t.Run("chain_replay", func(t *testing.T) {
		t.Parallel()
		runChainReplay(t)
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
	// origin's relay recovers the original before it acknowledges it (sessionRelays.takeOverFrame),
	// so while the snapshot is held its ack floor cannot reach the original. A floor that does
	// means the relay settled the original without recovering it, and the consumer never delivers
	// an acknowledged message again.
	what := "recovery's live holder snapshot before its resolution returns"
	testwait.Until(t, what, func() (string, bool) {
		select {
		case <-held:
			return "", true
		default:
		}
		info, err := rig.consumers.Info(ctx, origin)
		if err != nil {
			return err.Error(), false
		}
		if info.AckFloor.Stream >= original.Sequence {
			t.Fatalf("%s's relay acknowledged the original at %d (floor %d) before %s", origin, original.Sequence, info.AckFloor.Stream, what)
		}
		return fmt.Sprintf("%s's ack floor is %d", origin, info.AckFloor.Stream), false
	})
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
		if marks := withdrawalMarks(t, rig, role, item.EventID); marks != 0 {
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
	if marks := withdrawalMarks(t, rig, role, item.EventID); marks != wantMarks {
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
	stray := &strayForward{subject: contracts.LegacyAgentSubject(holder), event: item.EventID, w: winner.Sequence}
	rig.afterStoreOnOf(func(subject string, forwarded contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
		if ack.Duplicate && ack.Sequence == winner.Sequence {
			once.Do(func() {
				close(held)
				<-gate
			})
		}
		stray.note(subject, forwarded, ack)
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
	acked := originalReader{consumers: rig.consumers, session: holder, seq: original.Sequence, failure: "the original was acknowledged before recovery accepted W"}
	awaitDuplicateMeeting(t, "recovery to meet W as a duplicate", held, stray, holder, acked)
	info, err := rig.consumers.Info(ctx, holder)
	if err != nil {
		t.Fatal(err)
	}
	if info.AckFloor.Stream >= original.Sequence {
		t.Fatal(acked.failure)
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
}

// strayForward is the first forward of a row's event to holder's subject, the subject on which the
// row awaits W, that the stream stored, or met as a duplicate, at a sequence other than W's.
// Recovery names every forward of its run by an id fixed from its message and holder, or an
// extension of its own stored replacement's id (recoverRoleStoredFrame), and the stream answers a
// known id as a duplicate of the one message stored under it for its whole retention, so after such
// a forward none of recovery's can meet W. A forward to any other subject, such as the original's
// own, never counts, and nor does a kept copy's forward.
type strayForward struct {
	subject, event string
	w              uint64
	first          atomic.Pointer[bus.StoredAck]
}

// note records ack when it answers such a forward; it is called from the row's afterStore hook,
// which is armed after the row stores W.
func (s *strayForward) note(subject string, forwarded contracts.Envelope, ack bus.StoredAck) {
	if subject == s.subject && forwarded.EventID == s.event && forwarded.KeptAt == nil && ack.Sequence != s.w {
		s.first.CompareAndSwap(nil, &ack)
	}
}

// originalReader is the relay whose consumer holds the original recovery starts from: the relay
// acknowledges it only after recovery returns (sessionRelays.takeOverFrame), and recovery's meeting
// with W blocks in the row's afterStore hook, so on a clean run its ack floor cannot reach seq
// before the meeting. failure is the row's own text for an original acknowledged that early.
type originalReader struct {
	consumers *bus.SessionConsumers
	session   string
	seq       uint64
	failure   string
}

// awaitDuplicateMeeting waits for met, which the row's afterStore hook closes when recovery's
// forward to holder meets W as its duplicate. It fails t when stray holds a forward that rules the
// meeting out, or when reader acknowledged the original, which a consumer never delivers again.
// met is read first, and again before stray fails t, so a meeting always wins.
func awaitDuplicateMeeting(t *testing.T, what string, met <-chan struct{}, stray *strayForward, holder string, reader originalReader) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		select {
		case <-met:
			return "", true
		default:
		}
		ack := stray.first.Load()
		if ack == nil {
			info, err := reader.consumers.Info(testwait.Context(t), reader.session)
			if err != nil {
				return err.Error(), false
			}
			if info.AckFloor.Stream >= reader.seq {
				t.Fatal(reader.failure)
			}
			return "recovery's forward has not met W", false
		}
		select {
		case <-met:
			return "", true
		default:
		}
		if ack.Duplicate {
			t.Fatalf("recovery's forward of event %s to %s met the message at %d as its duplicate instead of W at %d", stray.event, holder, ack.Sequence, stray.w)
		}
		t.Fatalf("recovery's forward of event %s to %s stored a new message at %d instead of meeting W at %d as its duplicate", stray.event, holder, ack.Sequence, stray.w)
		return "", false
	})
}

// The lines and counters of recovery's copy check before a late acceptance, as an operator reads
// them: the listener's line texts, and the two counters under the series names the delivery harness
// registers them by (newListenerDeliveryHarnessAt).
const (
	lateAcceptedLine  = "listener recovery accepted a late replacement"
	markPassedLine    = "listener recovery went past a marked replacement"
	lateRelaySentLine = "listener session relay sent a late role message to its own holder"
	relayKeptCopyLine = "listener session relay copied a role message to the role's kept lane: another session holds the role, or none does"
	gaveBackPrefix    = "listener session relay gave a role message back to the server: "
	relayGaveBackLine = gaveBackPrefix + "its withdrawn original has no validated replacement"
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

type lateMarkWindowKey struct{}

type lateMarkRouteClock struct {
	clock.Clock
}

func newLateMarkRouteClock() lateMarkRouteClock {
	held := clocktest.WithNow(clocktest.New(time.Unix(0, 0)), time.Now)
	return lateMarkRouteClock{Clock: held}
}

func (c lateMarkRouteClock) WithTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	window, _ := parent.Value(lateMarkWindowKey{}).(*pausedForwardWindow)
	if window != nil && timeout == publishDeliveryWindow {
		return window.WithTimeout(parent, timeout)
	}
	return c.Clock.WithTimeout(parent, timeout)
}

func markLateForward(t *testing.T, rig *crashRig, pause *withdrawalPause, holder, other, role, body, message string, stand *sessionStandIn, forward func(contracts.Envelope) bool) lateMark {
	t.Helper()
	ctx, subject := testwait.Context(t), contracts.LegacyAgentSubject(holder)
	marksBefore := withdrawalMarks(t, rig, role, "")
	var requestBody listenerwire.PublishRequest
	if err := json.Unmarshal([]byte(body), &requestBody); err != nil {
		t.Fatalf("decode the publish request: %v", err)
	}
	requestKey := bus.PublishDedupePrefix + requestBody.IdempotencyKey
	previous, hasPrevious := lateForwardOn(rig, subject, message)
	var first atomic.Pointer[contracts.Envelope]
	var attempts atomic.Int32
	held, release := rig.holdForwardOf(func(item contracts.Envelope) bool {
		forwardedRole, isRole := roleOfLaneTopic(item.Topic)
		if !isRole || forwardedRole != role || item.PayloadSummary != message || item.KeptAt != nil || strings.TrimPrefix(item.DedupeKey, roleForwardDedupePrefix) != requestKey {
			return false
		}
		first.CompareAndSwap(nil, &item)
		if item.EventID != first.Load().EventID && (!hasPrevious || item.EventID != previous.item.EventID) {
			return false
		}
		attempts.Add(1)
		return forward(item)
	})
	installed := rig.hold.Load()
	defer rig.hold.CompareAndSwap(installed, nil)
	defer release()
	pause.armed.Store(true)
	defer pause.armed.Store(false)
	windowClock := clocktest.New(time.Unix(0, 0))
	windowRelease := make(chan struct{})
	releaseWindow := sync.OnceFunc(func() { close(windowRelease) })
	defer releaseWindow()
	requestCtx := context.WithValue(ctx, lateMarkWindowKey{}, &pausedForwardWindow{Fake: windowClock, release: windowRelease})
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequestWithContext(requestCtx, http.MethodPost, "/v1/messages/publish", strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		rig.mux.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	beforeAnswer(t, "the publish's forward to "+holder+" waiting inside the listener", held, answered)
	rig.clock.advance(56 * time.Minute)
	release()
	beforeAnswer(t, "the publish route's withdrawal of its late forward to "+holder+", before its claim read", pause.held, answered)
	attemptsBeforeContinuation := attempts.Load()
	var sent []relayedFrame
	if stand != nil {
		var seq uint64
		if w, found := lateForwardOn(rig, subject, message); found {
			seq = w.seq
		}
		sent = append(sent, awaitLateForwardSent(t, rig, stand, holder, message, seq))
	}
	rig.claim(rig.away, other, role)
	pause.resume <- struct{}{}
	beforeAnswerWhen(t, "the withdrawn publish's new continuation budget to arm while its return is held", func() bool {
		return len(windowClock.Armed()) != 0
	}, answered)
	windowClock.Advance(publishDeliveryWindow)
	releaseWindow()
	answer := testwait.Receive(t, "the publish's answer after its continuation budget ended", answered)
	if got := attempts.Load(); got != attemptsBeforeContinuation {
		t.Fatalf("the withdrawn publish started %d more related native forwards after withdrawal", got-attemptsBeforeContinuation)
	}
	published := first.Load()
	if published == nil {
		t.Fatal("the publish reached withdrawal without a recorded native forward")
	}
	var failure listenerwire.RoleSendFailure
	if err := json.Unmarshal(answer.Body.Bytes(), &failure); err != nil {
		t.Fatalf("decode the publish's terminal failure: %v: %s", err, answer.Body.String())
	}
	if answer.Code != http.StatusGatewayTimeout || failure.Reason != "delivery_failed" || failure.Holder != holder || failure.EventID != published.EventID || failure.DedupeKey != requestKey || failure.Attempts != int(attemptsBeforeContinuation) {
		t.Fatalf("the publish answered %d %s, want 504 delivery_failed for event %s, key %q, holder %s and %d attempts", answer.Code, answer.Body.String(), published.EventID, requestKey, holder, attemptsBeforeContinuation)
	}
	w, found := lateForwardOn(rig, subject, message)
	if !found {
		t.Fatalf("%s's subject holds no forward of the publish", holder)
	}
	marked, err := readStoredAt(ctx, rig.cfg().client, subject, w.seq)
	if err != nil {
		t.Fatal(err)
	}
	if marks := withdrawalMarks(t, rig, role, ""); marks != marksBefore+1 {
		t.Fatalf("the kept lane holds %d withdrawal marks after the publish's late withdrawal, want %d", marks, marksBefore+1)
	}
	if len(sent) == 1 && sent[0].seq != marked.Sequence {
		t.Fatalf("%s's relay sent the message at %d, want the late forward W at %d", holder, sent[0].seq, marked.Sequence)
	}
	return lateMark{event: w.item.EventID, stored: marked, sent: sent}
}

// lateForwardOn is the newest frame of message on subject that carries no KeptAt: the publish
// route's late forward W, not the kept walk's forward of a copy.
func lateForwardOn(rig *crashRig, subject, message string) (storedEnvelope, bool) {
	frames := rig.stored(subject)
	for i := len(frames) - 1; i >= 0; i-- {
		if frames[i].item.PayloadSummary == message && frames[i].item.KeptAt == nil {
			return frames[i], true
		}
	}
	return storedEnvelope{}, false
}

// awaitLateForwardSent waits for holder's relay to send stand W, the publish route's late forward
// stored at seq on holder's subject. The route stays parked at its withdrawal (withdrawalPause)
// while this waits, so no answer of the publish can end it; it fails t instead on a fact that rules
// the frame out: holder's relay logged that it gave W back or copied it to the role's kept lane, or
// holder's consumer acknowledged W while the stand-in never took W's frame. The floor is read
// before the stand-in's record (sessionStandIn.heard): the stand-in records a frame before it
// answers it, and the relay acknowledges W only after that answer, so a floor past W with W
// unrecorded means the relay settled W without sending it. A seq of 0, W not found, leaves the
// frame alone to end the wait.
func awaitLateForwardSent(t *testing.T, rig *crashRig, stand *sessionStandIn, holder, message string, seq uint64) relayedFrame {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, holder+" to receive a frame of "+message, func() (relayedFrame, bool) {
	drain:
		for {
			select {
			case frame := <-stand.frames:
				if frame.item.PayloadSummary == message {
					return frame, true
				}
			default:
				break drain
			}
		}
		if seq == 0 {
			return relayedFrame{}, false
		}
		logs := rig.harness.logs.String()
		if lines := relayGaveBack(logs, holder, seq); len(lines) > 0 {
			t.Fatalf("%s's relay gave W at %d back to the server instead of sending it: %v", holder, seq, lines)
		}
		if lines := linesIn(logs, relayKeptCopyLine, map[string]any{"session_id": holder, "stream_seq": float64(seq)}); len(lines) > 0 {
			t.Fatalf("%s's relay copied W at %d to the role's kept lane instead of sending it: %v", holder, seq, lines)
		}
		info, err := rig.consumers.Info(ctx, holder)
		if err == nil && info.AckFloor.Stream >= seq && !stand.heardFrame(seq) {
			t.Fatalf("%s's consumer acknowledged W at %d (floor %d) and its stand-in never took W's frame: the relay settled W without sending it", holder, seq, info.AckFloor.Stream)
		}
		return relayedFrame{}, false
	})
}

// beforeAnswer waits for step, a point the publish reaches before it answers, and fails t naming
// the publish's answer when that comes first, since step can then no longer come.
func beforeAnswer(t *testing.T, what string, step <-chan struct{}, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	beforeAnswerWhen(t, what, func() bool {
		select {
		case <-step:
			return true
		default:
			return false
		}
	}, answered)
}

// beforeAnswerWhen is beforeAnswer for a step that reached reports, rather than a channel closes.
func beforeAnswerWhen(t *testing.T, what string, reached func() bool, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		if reached() {
			return "", true
		}
		select {
		case answer := <-answered:
			t.Fatalf("the publish answered %d %s before %s", answer.Code, answer.Body.String(), what)
		default:
		}
		return "the publish has not answered", false
	})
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

// runPublishMarkedWinner is the schedule of a marked late recovery winner where the mark a recovery
// meets is the publish route's late withdrawal of its own forward: holder holds role, the publish
// route's forward W of a second envelope E2 of a named event stores late on holder's subject past
// the route's fence, the claim moves to next and the route marks W, and the claim returns to holder.
// The relay of origin, whose subject holds the event's prompt original F (E1) with a fixture fact,
// recovers F: its first forward to holder carries W's message id and meets W as a plain duplicate.
// The copy check finds W's mark, recovery goes past it, forwarding W's own envelope again to holder,
// and accepts that late onward replacement on its stored copy.
//
// consumedWhileAway is consumed_while_away/duplicate_winner: holder's relay reads W while next holds
// the role, copies it onto its mark and acknowledges it undelivered before the role returns, so only
// the onward replacement and its copy reach holder, once or twice. Without it,
// marked_late_recovery_winner: holder's relay, which has no relay guard at this head, also sends the
// marked W, so holder receives the message one to three times. Either way every delivery carries
// E2's event id, F is acknowledged only after the onward replacement is stored, which has one
// arbitration copy, and recovery logs and counts its one pass of W's mark and one stored acceptance.
func runPublishMarkedWinner(t *testing.T, consumedWhileAway bool) {
	rig := newCrashRig(t, crashRouteClock(newLateMarkRouteClock()))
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
	var stand *sessionStandIn
	if consumedWhileAway {
		stand = comeBack(t, rig, holder, role, message, marked.stored.Sequence, false)
		rig.claim(rig.mux, holder, role)
	} else {
		rig.claim(rig.away, holder, role)
	}

	met, proceed := make(chan struct{}), make(chan struct{})
	letProceed := sync.OnceFunc(func() { close(proceed) })
	defer letProceed()
	var meeting sync.Once
	stray := &strayForward{subject: contracts.LegacyAgentSubject(holder), event: first.EventID, w: marked.stored.Sequence}
	var onward struct {
		sync.Mutex
		seq, floor uint64
		err        error
	}
	rig.afterStoreOnOf(func(subject string, forwarded contracts.Envelope, ack bus.StoredAck) (bus.StoredAck, error) {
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
		stray.note(subject, forwarded, ack)
		return ack, nil
	})

	old := rig.relayed(origin, answerDone)
	acked := originalReader{consumers: rig.consumers, session: origin, seq: original.Sequence, failure: fmt.Sprintf("the original at %d was acknowledged before its recovery settled W", original.Sequence)}
	awaitDuplicateMeeting(t, "the recovery's first forward to "+holder+" meeting W as its duplicate", met, stray, holder, acked)
	info, err := rig.consumers.Info(ctx, origin)
	if err != nil {
		t.Fatal(err)
	}
	if info.AckFloor.Stream >= original.Sequence {
		t.Fatal(acked.failure)
	}
	letProceed()
	awaitAcked(t, rig.consumers, origin, original.Sequence)
	if got := framesOf(rig.throughMarker(old, origin), message); len(got) != 0 {
		t.Fatalf("the withdrawn original reached %s: %v", origin, frameEvents(got))
	}
	if stand == nil {
		stand = rig.relayed(holder, answerDone)
	}
	got := framesOf(rig.throughHandover(stand, holder, role), message)
	most := 3
	if consumedWhileAway {
		most = 2
	}
	requireDeliveries(t, holder, got, marked.event, 1, most)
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

func runMarkedLateRecoveryWinner(t *testing.T)         { runPublishMarkedWinner(t, false) }
func runConsumedWhileAwayDuplicateWinner(t *testing.T) { runPublishMarkedWinner(t, true) }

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
	rig := newCrashRig(t, crashRouteClock(newLateMarkRouteClock()))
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
	rig := newCrashRig(t, crashRouteClock(newLateMarkRouteClock()))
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
	// Any give-back of the original ends the wait, whatever its reason; the assertions below judge
	// which it was, so a relay that gives it back for another reason fails the row there.
	testwait.Until(t, "the recovery of the original at "+fmt.Sprint(original.Sequence)+" to end, acknowledged or given back", func() (string, bool) {
		info, err := rig.consumers.Info(ctx, origin)
		if err != nil {
			return err.Error(), false
		}
		gaveBack := relayGaveBack(rig.harness.logs.String(), origin, original.Sequence)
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

// relayGaveBack is every line in which sessionID's relay gave the message at seq back to the server,
// whatever its reason, in log order.
func relayGaveBack(logs, sessionID string, seq uint64) []map[string]any {
	var found []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		if name, _ := record["msg"].(string); strings.HasPrefix(name, gaveBackPrefix) && record["session_id"] == sessionID && record["stream_seq"] == float64(seq) {
			found = append(found, record)
		}
	}
	return found
}

// awaitRecoveredAck is awaitAcked for an original whose reader recovers it before acknowledging it:
// it fails t once sessionID's relay gave the message at seq back because recovery refused it as a
// repeat. Recovery's own seen check is false (recoverRoleStoredFrame), so a clean run never logs
// that refusal; once logged, the original stays unacknowledged while the listener's delivery record
// of the event lasts.
func awaitRecoveredAck(t *testing.T, rig *crashRig, sessionID string, seq uint64) {
	t.Helper()
	repeat := fmt.Sprintf("the replacement holder refuses recovery (judgment %d)", forwardRepeat)
	testwait.Until(t, fmt.Sprintf("the consumer of %s to hold 0 pending ack with everything through %d acked", sessionID, seq), func() (string, bool) {
		for _, line := range relayGaveBack(rig.harness.logs.String(), sessionID, seq) {
			if why, _ := line["error"].(string); strings.Contains(why, repeat) {
				t.Fatalf("%s's relay gave the original at %d back: %s", sessionID, seq, why)
			}
		}
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if errors.Is(err, bus.ErrSessionConsumerNotFound) {
			return "no consumer yet", false
		}
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		return fmt.Sprintf("%d pending ack, ack floor %d", info.NumAckPending, info.AckFloor.Stream), info.NumAckPending == 0 && info.AckFloor.Stream >= seq
	})
}

// runChainReplay is chain_replay where the mark is the publish route's late withdrawal of its own
// forward. The relay of origin recovers the event's prompt original F (E1): its first forward meets
// the marked W as its duplicate,
// recovery goes past W and stores the onward replacement W2, and that run ends before it publishes
// W2's takeover copy (lateCopyPublish), giving F back. The relay's next delivery of F runs recovery
// again from F: it goes past W once more, meets W2 as its duplicate and accepts it on its stored copy.
// The two go-past lines carry W's stream sequence, the counter counts both, and the chain's measured
// length is one.
func runChainReplay(t *testing.T) {
	rig := newCrashRig(t, crashRouteClock(newLateMarkRouteClock()))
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
	requireDeliveries(t, holder, framesOf(rig.throughHandover(stand, holder, role), message), marked.event, 1, 3)
	if length := rig.chainLength(marked.event, holder); length != 1 {
		t.Fatalf("the chain of event %s measures %d, want 1: the replay went past the same W at %d", marked.event, length, marked.stored.Sequence)
	}
	requireMarkPasses(t, rig, marked.event, holder, marked.stored.Sequence, marked.stored.Sequence)
	requireLateAcceptances(t, rig, marked.event, holder, "stored")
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
// acceptance as stored.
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
func runLateAcceptanceCopyFromTakeover(t *testing.T, options ...crashRigOption) {
	rig := newCrashRig(t, options...)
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

// TestLateAcceptanceCopyFromTakeoverWhenTheRelayReadsTheReplacementFirst runs
// late_acceptance_copy_from_takeover with the rig's record of recovery's replacement W held until a
// reader has asked the rig for W's store time (crashStoreOrder): holder's relay reads W before the
// stream's acknowledgement of W has been recorded, which the stream allows, since it hands a stored
// message to its consumers without waiting for the acknowledgement it sends the publisher. The
// relay must still read W's store time on the row's clock and judge W late (crashRig.storedAt).
func TestLateAcceptanceCopyFromTakeoverWhenTheRelayReadsTheReplacementFirst(t *testing.T) {
	t.Parallel()
	order := newStoreOrder()
	runLateAcceptanceCopyFromTakeover(t, crashStoreOrder(order))
	if seq, asked := order.heldUntilAsked(); !asked {
		t.Fatalf("the rig recorded the forward at %d before a reader asked for its store time, so the row did not run in the order it is about", seq)
	}
}
