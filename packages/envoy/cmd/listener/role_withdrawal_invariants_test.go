package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func runWithdrawalRecoveryInvariants(t *testing.T) {
	t.Helper()
	t.Run("progress after recovered original", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const a, b, role = "ses_progress_old", "ses_progress_new", "recovery-progress"
		rig.gone(a)
		rig.gone(b)
		setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
		rig.claim(rig.away, a, role)
		first, original := indexOriginal(t, rig.cfg().client, a, role)
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		later, unread := indexOriginal(t, rig.cfg().client, a, role)
		rig.claim(rig.away, b, role)
		records, err := rig.cfg().client.TakeoverRecords(testwait.Context(t), role)
		if err != nil || len(records) != 1 {
			t.Fatalf("takeover records: %+v %v", records, err)
		}
		result, err := runTakeoverPass(testwait.Context(t), rig.cfg(), records[0])
		if err != nil || result.record.Record.Next <= unread.Sequence {
			t.Fatalf("recovery prevented progress to unread G: next=%d G=%d err=%v", result.record.Record.Next, unread.Sequence, err)
		}
		runKeptRoleDrain(testwait.Context(t), rig.cfg(), role)
		stand := rig.relayed(b, answerDone)
		got := rig.throughMarker(stand, b)
		crashRequireOneEach(t, "the real recipient after recovery and unread G", relayedEventIDs(got), []string{first.EventID, later.EventID})
		old := rig.relayed(a, answerDone)
		rig.throughMarker(old, a)
		awaitAcked(t, rig.consumers, a, unread.Sequence)
	})
	t.Run("complete withdrawn replacement chain", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const holder, role = "ses_complete_chain", "complete-chain"
		rig.gone(holder)
		rig.claim(rig.away, holder, role)
		first := indexMarkedSend(t, rig, holder, role, "chain-key")
		if first.Code != http.StatusOK {
			t.Fatal(first.Body.String())
		}
		original, err := rig.cfg().client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(holder))
		if err != nil {
			t.Fatal(err)
		}
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		if response := indexMarkedSend(t, rig, holder, role, "chain-key"); response.Code != http.StatusOK {
			t.Fatalf("first recovery: %d %s", response.Code, response.Body.String())
		}
		second, err := rig.cfg().client.LastStoredMessage(testwait.Context(t), original.Subject)
		if err != nil {
			t.Fatal(err)
		}
		wantSecond := withdrawnForwardMsgID(original.MsgID, original.Sequence)
		if second.MsgID != wantSecond {
			t.Fatalf("first replacement id=%s want=%s", second.MsgID, wantSecond)
		}
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, second, nil)
		if response := indexMarkedSend(t, rig, holder, role, "chain-key"); response.Code != http.StatusOK {
			t.Fatalf("second recovery: %d %s", response.Code, response.Body.String())
		}
		last, err := rig.cfg().client.LastStoredMessage(testwait.Context(t), original.Subject)
		if err != nil {
			t.Fatal(err)
		}
		if want := withdrawnForwardMsgID(second.MsgID, second.Sequence); last.MsgID != want {
			t.Fatalf("replacement chain collapsed: got=%s want=%s", last.MsgID, want)
		}
		if countStoredMatching(t, rig.harness.client, original.Subject, func(m bus.StoredMessage) bool {
			return m.MsgID == withdrawnForwardMsgID(original.MsgID, second.Sequence)
		}) != 0 {
			t.Fatal("a collapsed replacement chain exists")
		}
		stand := rig.relayed(holder, answerDone)
		if got := framesOf(rig.throughHandover(stand, holder, role), "the named role event"); len(got) != 1 {
			t.Fatalf("withdrawn replacement hops delivered %d times, want once", len(got))
		}
	})
	t.Run("unnamed envelopes retain their own identity", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const holder, role = "ses_unnamed_recovery", "unnamed-recovery"
		rig.gone(holder)
		rig.claim(rig.away, holder, role)
		useDispatchPrincipal(rig.deps, testDispatchPrincipal)
		subject := contracts.LegacyAgentSubject(holder)
		send := func(fields map[string]any) (listenerwire.SendResponse, bus.StoredMessage, contracts.Envelope) {
			t.Helper()
			body := messageJSON(t, map[string]any{"target_session": holder, "role": role, "source": "agent"}, fields)
			request := postJSON("/v1/messages/send", body)
			request = readingKeyTaken(request.WithContext(withVerifiedPrincipal(request.Context(), testDispatchPrincipal)))
			response := httptest.NewRecorder()
			rig.mux.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("unnamed direct send %v: %d %s", fields, response.Code, response.Body.String())
			}
			var answer listenerwire.SendResponse
			if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			original, err := rig.cfg().client.LastStoredMessage(testwait.Context(t), subject)
			if err != nil {
				t.Fatal(err)
			}
			var item contracts.Envelope
			if err := json.Unmarshal(original.Data, &item); err != nil {
				t.Fatal(err)
			}
			return answer, original, item
		}
		// A send that names no key is given a key minted for it alone (contracts.AgentSendEnvelope),
		// so two sends of one text are two messages, each its own event.
		var events []string
		var keyless []bus.StoredMessage
		for range 2 {
			answer, original, item := send(map[string]any{"message": "unnamed keyless envelope"})
			if answer.Duplicate || item.EventID != answer.EventID {
				t.Fatalf("keyless direct original at %d is event %s, want the send's own event %s, not a duplicate (duplicate=%t)", original.Sequence, item.EventID, answer.EventID, answer.Duplicate)
			}
			for _, other := range keyless {
				if other.MsgID == original.MsgID {
					t.Fatalf("keyless direct original of event %s is stored under message id %q, which the other keyless original has; want each under its own", item.EventID, original.MsgID)
				}
			}
			keyless = append(keyless, original)
			events = append(events, item.EventID)
			indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		}
		// A repeat under a key of the caller's own form is the message the first send stored
		// (bus.Client.PublishAckByKeyWithinKeptFor), so it meets that message's withdrawal fact.
		const key = "an-arbitrary-sender-key"
		first, original, item := send(map[string]any{"message": "unnamed shared key", "idempotency_key": key})
		if first.Duplicate || item.EventID != first.EventID {
			t.Fatalf("keyed direct original at %d is event %s, want the first send's own event %s, not a duplicate (duplicate=%t)", original.Sequence, item.EventID, first.EventID, first.Duplicate)
		}
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		if repeat, _, _ := send(map[string]any{"message": "the repeat's own body", "idempotency_key": key}); !repeat.Duplicate || repeat.EventID != item.EventID {
			t.Fatalf("the repeat under %q answered event %s (duplicate=%t), want the stored original's event %s as a duplicate", key, repeat.EventID, repeat.Duplicate, item.EventID)
		}
		after, err := readStoredFrom(testwait.Context(t), rig.cfg().client, subject, original.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		replacement := withdrawnForwardMsgID(original.MsgID, original.Sequence)
		ids := make([]string, len(after))
		for i, stored := range after {
			ids[i] = stored.MsgID
		}
		if len(after) != 2 || after[0].MsgID != original.MsgID || after[1].MsgID != replacement {
			t.Fatalf("from the keyed original on, %s holds message ids %q, want the original %q and the one replacement its fact's recovery stored, %q", subject, ids, original.MsgID, replacement)
		}
		var recovered contracts.Envelope
		if err := json.Unmarshal(after[1].Data, &recovered); err != nil {
			t.Fatal(err)
		}
		if recovered.EventID != item.EventID || recovered.PayloadSummary != item.PayloadSummary {
			t.Fatalf("the keyed original's replacement is event %s %q, want the original's event %s %q", recovered.EventID, recovered.PayloadSummary, item.EventID, item.PayloadSummary)
		}
		stand := rig.relayed(holder, answerDone)
		crashRequireOneEach(t, "the holder of two keyless envelopes and one keyed message sent twice", relayedEventIDs(rig.throughHandover(stand, holder, role)), append(events, item.EventID))
	})
	t.Run("role lane envelopes sharing a dedupe key stay two", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const holder, role, message = "ses_shared_lane_key", "shared-lane-key", "a role-lane envelope under a shared key"
		rig.gone(holder)
		rig.claim(rig.away, holder, role)
		subject := contracts.LegacyAgentSubject(holder)
		onLane := func(key, text string) contracts.Envelope {
			t.Helper()
			item := newEnvelope("agent", contracts.RoleTopicPrefix+role, text)
			item.DedupeKey = key
			data, err := json.Marshal(item)
			if err != nil {
				t.Fatal(err)
			}
			if err := rig.lane.Publish(item.Topic, data); err != nil {
				t.Fatalf("publish %s on the role lane: %v", item.EventID, err)
			}
			if err := rig.lane.Flush(); err != nil {
				t.Fatalf("flush the role publish: %v", err)
			}
			return item
		}
		const shared = "a-free-form-lane-key"
		first := onLane(shared, message)
		if contracts.DedupeKeyNamesTheUpstreamEvent(first) {
			t.Fatalf("UNKNOWN: the key %q names its upstream event, so the lane names its forward by the key", shared)
		}
		stored := rig.awaitStored(subject, first.EventID, "the first envelope's forward")
		original, err := readStoredAt(testwait.Context(t), rig.cfg().client, subject, stored.seq)
		if err != nil {
			t.Fatal(err)
		}
		// The relay then delivers the first through recovery, whose stored receipts are the
		// second's to share if the two were named by their key.
		indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		// One listener drops a second envelope of a key it forwarded to the same holder while its
		// caches remember it (beforeForward). Another listener's lane, whose caches never saw the key,
		// takes the lane's messages once the rig's lane has left the shared queue group at its stop.
		roleLane{client: rig.roleLane, forwards: rig.cfg().roleForwards}.drain(rig.cfg().logger, stopLaneDrain)
		other := rig.anotherListener()
		lane, _, err := bus.ConnectRoleLane([]string{rig.url}, other.machineID, coreNATSDeliveryHandler(other), heldClient(t)...)
		if err != nil {
			t.Fatalf("open the other listener's role lane: %v", err)
		}
		t.Cleanup(lane.Close)
		second := onLane(shared, message)
		// The lane forwards a holder's messages in arrival order, so the barrier's store follows
		// the stream's answer to the second envelope's forward.
		barrier := onLane("a-barrier-lane-key", "the barrier behind the second envelope")
		rig.awaitStored(subject, barrier.EventID, "the barrier's forward")
		stand := rig.relayed(holder, answerDone)
		crashRequireOneEach(t, "two role-lane envelopes sharing a free-form dedupe key", relayedEventIDs(framesOf(rig.throughHandover(stand, holder, role), message)), []string{first.EventID, second.EventID})
		for _, item := range []contracts.Envelope{first, second} {
			own := bus.ForwardMsgID(item.EventID, subject)
			if n := countStoredMatching(t, rig.harness.client, subject, func(m bus.StoredMessage) bool { return m.MsgID == own }); n != 1 {
				t.Fatalf("%s holds %d messages under the envelope %s's own event-id name %q, want one", subject, n, item.EventID, own)
			}
		}
	})
	t.Run("recovery hold bound", func(t *testing.T) {
		t.Parallel()
		for _, after := range []time.Duration{0, time.Nanosecond} {
			name := "at-bound"
			if after != 0 {
				name = "past-bound"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newCrashRig(t)
				const holder, role = "ses_recovery_bound", "recovery-bound"
				rig.gone(holder)
				rig.claim(rig.away, holder, role)
				if first := indexMarkedSend(t, rig, holder, role, "bound-key"); first.Code != http.StatusOK {
					t.Fatal(first.Body.String())
				}
				original, err := rig.cfg().client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(holder))
				if err != nil {
					t.Fatal(err)
				}
				var item contracts.Envelope
				if err := json.Unmarshal(original.Data, &item); err != nil {
					t.Fatal(err)
				}
				indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
				rig.clock.set(time.UnixMilli(item.IssuedAt).Add(roleHoldBound + after))
				answer := indexMarkedSend(t, rig, holder, role, "bound-key")
				if after == 0 {
					rig.idle(rig.cfg(), role)
					frames := rig.stored(original.Subject)
					if answer.Code != http.StatusOK || len(frames) < 2 || len(frames) > 3 || (len(frames) == 3 && frames[2].item.KeptAt == nil) {
						t.Fatalf("final recovery at the bound answered %d %s and left %d frames on %s, want 200 with its replacement and at most the kept walk's forward of that replacement's copy", answer.Code, answer.Body.String(), len(frames), original.Subject)
					}
					replacement := frames[1]
					if copies := arbitrationCopies(t, rig, role, replacement.item, replacement.seq); copies != 1 {
						t.Fatalf("role %s's kept lanes hold %d arbitration copies of the late replacement accepted at the bound at %d, want one", role, copies, replacement.seq)
					}
					if accepted := rig.linesOf(lateAcceptedLine, replacement.item.EventID); len(accepted) != 1 {
						t.Fatalf("recovery logged %d acceptances of the late replacement at the bound, want one", len(accepted))
					}
				} else {
					requireIndexUnavailable(t, answer)
					if len(rig.stored(original.Subject)) != 1 {
						t.Fatal("a replacement forward started after its hold bound")
					}
				}
			})
		}
	})
	t.Run("B-WINDOW", func(t *testing.T) {
		t.Parallel()
		runRecoveryWindowBound(t, 2*time.Millisecond)
	})
	t.Run("B-EQUAL", func(t *testing.T) {
		t.Parallel()
		runRecoveryWindowBound(t, time.Millisecond)
	})
	t.Run("B-RETRY", func(t *testing.T) {
		t.Parallel()
		runRecoveryRetryBound(t)
	})
}

// runRecoveryWindowBound holds a valid-fact recovery after its forward's window is armed, with
// the original one millisecond inside its hold bound. Only the application clock moves: the
// forward's own window is held throughout. Equality stores one replacement for the holder;
// past the bound the HTTP entry stays unsettled, with no forward, cursor or acknowledgement.
func runRecoveryWindowBound(t *testing.T, move time.Duration) {
	t.Helper()
	rig := newCrashRig(t)
	const holder, role, key = "ses_recovery_native_bound", "recovery-native-bound", "native-bound-key"
	rig.gone(holder)
	rig.claim(rig.away, holder, role)
	if first := indexMarkedSend(t, rig, holder, role, key); first.Code != http.StatusOK {
		t.Fatal(first.Body.String())
	}
	ctx := testwait.Context(t)
	cfg := rig.cfg()
	original, err := cfg.client.LastStoredMessage(ctx, contracts.LegacyAgentSubject(holder))
	if err != nil {
		t.Fatal(err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(original.Data, &item); err != nil {
		t.Fatal(err)
	}
	indexFixture(t, cfg.client, cfg.takeoverFaults, original, nil)
	rig.idle(cfg, role)
	cursorBefore, err := cfg.client.ReadKeptRoleCursor(ctx, role)
	if err != nil {
		t.Fatal(err)
	}
	floorBefore, err := rig.consumers.Info(ctx, holder)
	if err != nil {
		t.Fatal(err)
	}
	rig.clock.set(time.UnixMilli(item.IssuedAt).Add(roleHoldBound - time.Millisecond))
	window := clocktest.New(time.Now())
	defer window.Advance(roleForwardBound())
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	defer release()
	cfg.forwardRole = startRoleForward(cfg.client, pausedForwardWindow{Fake: window, release: gate})
	rig.deps.delivery = &cfg
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- indexMarkedSend(t, rig, holder, role, key) }()
	// The window blocks the publish once armed (pausedForwardWindow.WithTimeout), so an answer while
	// it is not armed means the publish ended without starting recovery's forward.
	at := window.Now().Add(roleForwardBound())
	beforeAnswerWhen(t, "the recovery's window before its native start armed for "+at.Format(time.RFC3339Nano), func() bool {
		return slices.ContainsFunc(window.Armed(), at.Equal)
	}, answered)
	rig.clock.advance(move)
	release()
	answer := testwait.Receive(t, "the recovery's HTTP entry after its window construction", answered)
	frames := rig.stored(original.Subject)
	if move > time.Millisecond {
		if len(frames) != 1 || frames[0].seq != original.Sequence {
			t.Fatalf("a recovery native start past the hold bound left %d frames on %s, want the original alone at %d", len(frames), original.Subject, original.Sequence)
		}
		requireIndexUnavailable(t, answer)
		cursorAfter, err := cfg.client.ReadKeptRoleCursor(ctx, role)
		if err != nil {
			t.Fatal(err)
		}
		if cursorAfter.Cursor.Kept != cursorBefore.Cursor.Kept {
			t.Fatalf("an unsettled recovery moved the kept cursor from %d to %d", cursorBefore.Cursor.Kept, cursorAfter.Cursor.Kept)
		}
		floorAfter, err := rig.consumers.Info(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		if floorAfter.AckFloor.Stream != floorBefore.AckFloor.Stream {
			t.Fatalf("an unsettled recovery moved the acknowledgement floor from %d to %d", floorBefore.AckFloor.Stream, floorAfter.AckFloor.Stream)
		}
		return
	}
	if answer.Code != http.StatusOK || len(frames) != 2 || frames[1].item.EventID != item.EventID {
		t.Fatalf("the recovery at exactly the hold bound did not store one replacement: %d %s; frames=%d", answer.Code, answer.Body.String(), len(frames))
	}
	stand := rig.relayed(holder, answerDone)
	if got := framesOf(rig.throughHandover(stand, holder, role), item.PayloadSummary); len(got) != 1 || got[0].item.EventID != item.EventID {
		t.Fatalf("the holder received %v at exactly the recovery bound, want event %s once", frameEvents(got), item.EventID)
	}
}

// runRecoveryRetryBound gives recovery a real in-process answer from the clustered stream.
// The existing in-process rig keeps the claim and fact reads on its separate server. A relay
// moves only the application clock after the first native start's bound check and before its
// publish reaches the frozen leader, so the answer is 10158 and the retry must check again.
func runRecoveryRetryBound(t *testing.T) {
	t.Helper()
	rig := newInProcessRig(t)
	const holder, role = "ses_recovery_retry_bound", "recovery-retry-bound"
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
	item, original := indexOriginal(t, rig.harness.client, holder, role)
	indexFixture(t, rig.harness.client, rig.harness.config.takeoverFaults, original, nil)
	app := &stateClock{}
	app.set(time.UnixMilli(item.IssuedAt).Add(roleHoldBound - time.Millisecond))
	cfg := rig.harness.config
	cfg.now = app.Now
	holdDeliveryBounds(&cfg)
	relay := startListenerRelay(t, rig.cluster.Servers[rig.leader].URL())
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, heldClient(t, bus.WithReplicas(3))...)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	window := clocktest.New(time.Now())
	defer window.Advance(roleForwardBound())
	cfg.forwardRole = startRoleForward(client, window)
	ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
	defer cancel()
	subject := original.Subject
	msgID := withdrawnForwardMsgID(original.MsgID, original.Sequence)
	heard := rig.hear(t, subject)
	rig.requireLeader(t)
	thaw := rig.cluster.FreezeRoutes(t)
	defer thaw()
	// The earlier native request stages the recovery's id on the leader without a sequence.
	// Recovery's first request under it is therefore answered in-process, not stored.
	earlier, err := rig.d.client.StartRequestStoredWithin(ctx, subject, item, msgID, bus.Keep{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		thaw()
		if _, err := earlier.Wait(); err != nil {
			t.Errorf("the earlier staged request after thaw: %v", err)
		}
	}()
	awaitHanded(t, heard, 1)
	relay.pause(subject+" ", 1, func() { app.advance(2 * time.Millisecond) })
	answered := make(chan error, 1)
	go func() {
		_, _, err := settleRoleStoredCopy(ctx, cfg, roleStoredFrame{frame: item, stored: original}, role, holder)
		answered <- err
	}()
	first := awaitHanded(t, heard, 1)[0]
	if first.Header.Get("Nats-Msg-Id") != msgID {
		t.Fatalf("the first recovery native request used %q, want %q", first.Header.Get("Nats-Msg-Id"), msgID)
	}
	// The next native request, if any, races only the recovery's answer, not a quiet wait.
	// A control that removes recovery's bound is ended by that request on the held window.
	type outcome struct {
		err    error
		native bool
	}
	result := make(chan outcome, 2)
	readCtx, stopRead := context.WithCancel(ctx)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		msg, err := heard.NextMsgWithContext(readCtx)
		result <- outcome{err: err, native: msg != nil}
	}()
	go func() { result <- outcome{err: <-answered} }()
	got := testwait.Receive(t, "the recovery to refuse a second native request past its bound", result)
	window.Advance(roleForwardBound())
	stopRead()
	testwait.Receive(t, "the native request observer to end", readDone)
	if got.native {
		testwait.Receive(t, "the recovery whose control made a second native request to end", result)
		t.Fatal("recovery made a second native request after its hold bound")
	}
	if !errors.Is(got.err, errLateFrameUnsettled) || !strings.Contains(got.err.Error(), errPastHoldBound.Error()) || !strings.Contains(got.err.Error(), errEarlierAttemptInProcess.Error()) {
		t.Fatalf("the recovery's in-process retry ended with %v, want an unsettled frame past its hold bound", got.err)
	}
}

// relayedEventIDs is the event id of each relayed frame, in relay order, without its sequence.
func relayedEventIDs(frames []relayedFrame) []string {
	events := make([]string, len(frames))
	for i, frame := range frames {
		events[i] = frame.item.EventID
	}
	return events
}
