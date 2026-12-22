package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// keepFrameRoutes serves both message routes as Dispatch, through the real listener's auth.
func keepFrameRoutes(t *testing.T, d *listenerDeps) func(string, map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	useDispatchPrincipal(d, rigDispatchPrincipal)
	issuer := newClusterIssuer(t)
	mux := messageRoutesMux(t, d, issuer, nil)
	token := issuer.token(t, rigDispatchPrincipal)
	return func(path string, fields map[string]any) *httptest.ResponseRecorder {
		return postMessage(mux, path, token, mustJSON(t, fields))
	}
}

// requireKeepFrame reads the exact stored message and checks its headers, not the envelope.
func requireKeepFrame(t *testing.T, client *bus.Client, subject string, seq uint64, key string) {
	t.Helper()
	raw, err := client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read %s at %d: %v", subject, seq, err)
	}
	if keepFor, keepKey := raw.Header.Get("Envoy-Keep-For"), raw.Header.Get("Envoy-Keep-Key"); raw.Subject != subject || keepFor != "3h0m0s" || keepKey != key {
		t.Errorf("stored at %d on %s: keep headers = (%q, %q), want (%q, %q) on %s", seq, raw.Subject, keepFor, keepKey, "3h0m0s", key, subject)
	}
}

// requireTakeoverKeepFrame finds the copy of one exact frame and checks the lane, id and headers.
func requireTakeoverKeepFrame(t *testing.T, rig *crashRig, role, key string, frame storedEnvelope, mark bool) storedEnvelope {
	t.Helper()
	subject := "notifications.envoy.kept.for.180.role." + role
	for _, copy := range rig.stored(subject) {
		if copy.item.EventID != frame.item.EventID || copy.item.DedupeKey == frame.item.DedupeKey {
			continue
		}
		raw, err := rig.harness.client.JS().GetMsg(bus.Stream, copy.seq)
		if err != nil {
			t.Fatal(err)
		}
		original, seq, ok := takenFrameOf(raw.Header.Get("Nats-Msg-Id"), role)
		if !ok || seq != frame.seq {
			continue
		}
		if got := isWithdrawnFrame(copy.item.DedupeKey, raw.Header.Get("Nats-Msg-Id"), role); got != mark {
			t.Fatalf("copy of %s at %d (key %s): withdrawal = %v, want %v", frame.item.EventID, seq, original, got, mark)
		}
		requireKeepFrame(t, rig.harness.client, subject, copy.seq, key)
		return copy
	}
	t.Fatalf("no copy of %s at %d on %s; default lane holds %v", frame.item.EventID, frame.seq, subject, rig.kept(role))
	return storedEnvelope{}
}

// requireKeepFrameExpiry ends the last copy and checks that the notice names the send, not a frame.
func requireKeepFrameExpiry(t *testing.T, rig *crashRig, role, originalKey string, copy storedEnvelope) {
	t.Helper()
	rig.clock.advance(copy.at.Add(3*time.Hour + time.Minute).Sub(rig.clock.Now()))
	rig.sweep(rig.cfg(), role)
	rig.idle(rig.cfg(), role)
	notice, err := rig.harness.client.LastStoredMessage(t.Context(), bus.KeptExpiredSubject(role))
	if err != nil {
		t.Fatalf("read expiry for %s: %v", copy.item.EventID, err)
	}
	var expiry bus.KeptCopyExpiry
	if err := json.Unmarshal(notice.Data, &expiry); err != nil || expiry.EventID != copy.item.EventID || expiry.DedupeKey != originalKey || expiry.Sequence != copy.seq {
		t.Fatalf("expiry = %+v (%v), want event %s under original key %s at %d", expiry, err, copy.item.EventID, originalKey, copy.seq)
	}
}

// TestATakeoverCopyKeepsTheKeepTimeOfTheMessageItCopies checks each kind of forward and each
// reader that makes a takeover copy, including a second takeover and either winner of a late race.
func TestATakeoverCopyKeepsTheKeepTimeOfTheMessageItCopies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path  string
		kept, again bool
	}{
		{name: "kept before the first claim", path: "publish", kept: true},
		{name: "live publish", path: "publish"},
		{name: "live marked send", path: "send"},
		{name: "two consecutive takeovers", path: "publish", again: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newCrashRig(t)
			post := keepFrameRoutes(t, rig.deps)
			const a, b, c, role, key = "ses_keep_frame_a", "ses_keep_frame_b", "ses_keep_frame_c", "keep-frame", "original"
			rig.gone(a)
			rig.gone(b)
			if !tc.kept {
				rig.claim(rig.away, a, role)
			}
			fields := map[string]any{"source": "dispatch", "message": "unread", "keep_for": "3h", "idempotency_key": key}
			wantKey, status := "publish."+key, http.StatusOK
			if tc.path == "send" {
				fields["target_session"], fields["role"] = a, role
				wantKey = contracts.AgentSendDedupeKey(a, key)
			} else {
				fields["topic"] = contracts.RoleTopicPrefix + role
			}
			if tc.kept {
				status = http.StatusAccepted
			}
			answer := post(tc.path, fields)
			var sent contracts.Envelope
			if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil || answer.Code != status || sent.EventID == "" {
				t.Fatalf("send = %d %s (%v), want %d with an event", answer.Code, answer.Body.String(), err, status)
			}
			if tc.kept {
				rig.claim(rig.away, a, role)
			}
			rig.idle(rig.cfg(), role)
			agent := contracts.LegacyAgentSubject(a)
			previous, ok := copiesStoredEvent(rig.stored(agent), sent.EventID)
			if !ok {
				t.Fatalf("no frame of %s on %s", sent.EventID, agent)
			}
			requireKeepFrame(t, rig.harness.client, agent, previous.seq, wantKey)
			if !tc.again {
				setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role }})
			}
			if err := rig.claimThrough(rig.away, b, role, lateForwardProcess); err.Code != http.StatusOK {
				t.Fatalf("takeover claim: %d %s", err.Code, err.Body.String())
			}
			rig.idle(rig.cfg(), role)
			if tc.again {
				requireTakeoverKeepFrame(t, rig, role, wantKey, previous, false)
				agent = contracts.LegacyAgentSubject(b)
				previous, ok = copiesStoredEvent(rig.stored(agent), sent.EventID)
				if !ok {
					t.Fatalf("no first takeover forward of %s on %s", sent.EventID, agent)
				}
				requireKeepFrame(t, rig.harness.client, agent, previous.seq, wantKey)
				rig.gone(c)
				// Store the claim without draining, then remove it before the takeover pass.
				setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(r string) bool { return r == role }})
				if claimed := rig.claimThrough(rig.away, c, role, lateForwardProcess); claimed.Code != http.StatusOK {
					t.Fatalf("second takeover claim: %d %s", claimed.Code, claimed.Body.String())
				}
				rig.release(c, role, lateForwardProcess)
			} else {
				rig.release(b, role, lateForwardProcess)
			}
			rig.sweep(rig.cfg(), role)
			rig.idle(rig.cfg(), role)
			copy := requireTakeoverKeepFrame(t, rig, role, wantKey, previous, false)
			requireKeepFrameExpiry(t, rig, role, wantKey, copy)
		})
	}
	t.Run("frames ninety minutes before the claim", func(t *testing.T) {
		rig := newCrashRig(t)
		post := keepFrameRoutes(t, rig.deps)
		const a, b, role = "ses_keep_old_a", "ses_keep_old_b", "keep-old"
		rig.gone(a)
		rig.gone(b)
		rig.claim(rig.away, a, role)
		fields := map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "dispatch", "message": "old frame", "keep_for": "3h", "idempotency_key": "long"}
		long := requireAnswered(t, "long keep", post("publish", fields), a)
		// A default keep names a source session: the publish route takes source dispatch only with
		// a Dispatch post or a keep time (publisherSourceRefusal).
		delete(fields, "keep_for")
		fields["source"], fields["source_session"], fields["idempotency_key"] = "agent", crashSender, "default"
		short := requireAnswered(t, "default keep", post("publish", fields), a)
		// Do not let a consumer floor pick the start: the pass must find the old frame by time.
		consumer, _ := bus.SessionConsumerName(a)
		if err := rig.harness.client.JS().DeleteConsumer(bus.Stream, consumer); err != nil {
			t.Fatal(err)
		}
		rig.clock.advance(90 * time.Minute)
		rig.claim(rig.away, b, role)
		rig.sweep(rig.cfg(), role)
		rig.idle(rig.cfg(), role)
		frame := rig.awaitStored(contracts.LegacyAgentSubject(a), long.EventID, "the old long frame")
		requireTakeoverKeepFrame(t, rig, role, "publish.long", frame, false)
		if n := copiesOf(rig.stored(bus.KeptRoleSubject(role)), short.EventID); n != 0 {
			t.Fatalf("the 90-minute-old default frame has %d takeover copies, want none", n)
		}
	})
	t.Run("session relay copies after a release", func(t *testing.T) {
		rig := newCrashRig(t)
		post := keepFrameRoutes(t, rig.deps)
		const a, role = "ses_keep_relay", "keep-relay"
		rig.gone(a)
		if claim := rig.claimThrough(rig.away, a, role, lateForwardProcess); claim.Code != http.StatusOK {
			t.Fatalf("claim: %d %s", claim.Code, claim.Body.String())
		}
		sent := requireAnswered(t, "live publish", post("publish", map[string]any{
			"topic": contracts.RoleTopicPrefix + role, "source": "dispatch", "message": "relay copies this", "keep_for": "3h", "idempotency_key": "relay",
		}), a)
		frame := rig.awaitStored(contracts.LegacyAgentSubject(a), sent.EventID, "the live forward")
		rig.release(a, role, lateForwardProcess)
		// No takeover record was written: only the returning relay can copy the released role's frame.
		startSessionStandIn(t, rig.url, a, answerDone)
		rig.register(rig.mux, a, "epoch-2")
		awaitAcked(t, rig.consumers, a, frame.seq)
		requireTakeoverKeepFrame(t, rig, role, "publish.relay", frame, false)
	})
	t.Run("late settlement copies before the cursor passes", func(t *testing.T) {
		checkKeepFrameLateRetry(t, false, false)
	})
	t.Run("withdrawal mark still wins after the cursor passes", func(t *testing.T) {
		checkKeepFrameLateRetry(t, true, false)
	})
	t.Run("kept lane forward past a withdrawal", func(t *testing.T) {
		checkKeepFrameLateRetry(t, true, true)
	})
}

// checkKeepFrameLateRetry makes either the late settlement's copy or the withdrawal mark win.
// Where the mark wins, the send goes on past its withdrawn frame and, with no holder, keeps the
// message, so the claim's drain forwards the kept copy past the withdrawal under the message's
// keep; a retry kept beside it (drainRetry) is answered with that first copy. Where the copy wins,
// the publish is repeated after the lane walk passes it. Both retries ask for a different keep
// time.
func checkKeepFrameLateRetry(t *testing.T, mark, drainRetry bool) {
	t.Helper()
	rig := newCrashRig(t)
	post := keepFrameRoutes(t, rig.deps)
	const a, role, text = "ses_keep_late", "keep-late", "late keep frame"
	rig.gone(a)
	if claim := rig.claimThrough(rig.away, a, role, lateForwardProcess); claim.Code != http.StatusOK {
		t.Fatalf("claim: %d %s", claim.Code, claim.Body.String())
	}
	if !mark {
		setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{withdrawPublish: func(string) error { return errors.New("held back the mark") }})
	}
	held, release := rig.holdForward(text)
	fields := map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "dispatch", "source_session": crashSender,
		"message": text, "keep_for": "3h", "idempotency_key": "late"}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- post("publish", fields) }()
	testwait.Receive(t, "the late forward held before storage", held)
	rig.release(a, role, lateForwardProcess)
	rig.clock.advance(56 * time.Minute)
	release()
	first := testwait.Receive(t, "the answer to the late forward", answered)
	if mark {
		// The send withdrew its late frame and went on past it; no session holds the role, so it
		// kept the message for the role's next holder (answeredLateForward).
		var kept listenerwire.PublishResponse
		if err := json.Unmarshal(first.Body.Bytes(), &kept); err != nil || first.Code != http.StatusAccepted || !kept.Kept {
			t.Fatalf("late forward = %d %s, want 202 kept", first.Code, first.Body.String())
		}
	} else if first.Code != http.StatusServiceUnavailable {
		t.Fatalf("late forward = %d %s, want 503", first.Code, first.Body.String())
	}
	agent := contracts.LegacyAgentSubject(a)
	frames := rig.stored(agent)
	if len(frames) != 1 {
		t.Fatalf("%s holds %d frames after the late forward, want one", agent, len(frames))
	}
	frame := frames[0]
	fields["keep_for"] = "2h"
	if mark {
		requireTakeoverKeepFrame(t, rig, role, "publish.late", frame, true)
	}
	if drainRetry {
		if answer := post("publish", fields); answer.Code != http.StatusAccepted {
			t.Fatalf("retry with no holder = %d %s, want 202", answer.Code, answer.Body.String())
		}
	}
	rig.claim(rig.away, a, role)
	rig.idle(rig.cfg(), role)
	if !mark {
		requireAnswered(t, "retry that settles the late frame", post("publish", fields), a)
		rig.idle(rig.cfg(), role)
	}
	copy := requireTakeoverKeepFrame(t, rig, role, "publish.late", frame, mark)
	storedCursor, err := rig.harness.client.LastStoredMessage(t.Context(), "notifications.envoy.kept.for.180.cursor."+role)
	if err != nil {
		t.Fatalf("read the 3-hour cursor: %v", err)
	}
	var cursor bus.KeptRoleCursor
	if err := json.Unmarshal(storedCursor.Data, &cursor); err != nil || cursor.Kept < copy.seq {
		t.Fatalf("cursor = %+v (%v), want it past %d", cursor, err, copy.seq)
	}
	if mark {
		stored := rig.stored(agent)
		if len(stored) != 2 || stored[1].item.EventID != frame.item.EventID {
			t.Fatalf("after the kept lane forwarded past the withdrawal, %s holds %v, want two copies of %s", agent, stored, frame.item.EventID)
		}
		requireKeepFrame(t, rig.harness.client, agent, stored[1].seq, "publish.late")
		if drainRetry {
			return
		}
	}
	before := len(rig.stored(agent))
	// A new route record forces a read of the stream instead of the listener's confirmation cache.
	rig.deps.confirmed = newConfirmedRecord(t)
	retry := requireAnswered(t, "retry after the lane walk passed", post("publish", fields), a)
	if retry.EventID != frame.item.EventID {
		t.Fatalf("retry answered %s, want event %s", retry.EventID, frame.item.EventID)
	}
	if stored := rig.stored(agent); len(stored) != before {
		t.Fatalf("retry after the frame was copied or forwarded past stored %d additional frames, want none", len(stored)-before)
	}
}

// TestAMarkedSendToAHolderThatIsNotLiveIsKept checks a claimed but unresponsive holder, including
// the ordinary send without a keep time and connected-only refusals on both message routes.
func TestAMarkedSendToAHolderThatIsNotLiveIsKept(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	post := keepFrameRoutes(t, rig.deps)
	const a, role = "ses_keep_unresponsive", "keep-unresponsive"
	rig.gone(a)
	rig.claim(rig.away, a, role)
	rig.harness.sessionClock.Advance(session.LiveWindow + time.Minute)
	fields := map[string]any{"role": role, "target_session": a, "source": "dispatch", "message": "for a live holder", "keep_for": "3h", "idempotency_key": "stop"}
	agent := contracts.LegacyAgentSubject(a)
	subject := "notifications.envoy.kept.for.180.role." + role
	for _, path := range []string{"send", "publish"} {
		refusal := map[string]any{"topic": contracts.RoleTopicPrefix + role, "role": role, "target_session": a,
			"source": "dispatch", "message": "only if live", "keep_for": "3h", "connected_only": true}
		if answer := post(path, refusal); answer.Code != http.StatusConflict {
			t.Errorf("connected-only %s = %d %s, want 409", path, answer.Code, answer.Body.String())
		}
	}
	if len(rig.stored(subject)) != 0 || len(rig.kept(role)) != 0 || len(rig.stored(agent)) != 0 {
		t.Fatal("a connected-only refusal stored a copy")
	}
	answer := post("send", fields)
	var kept listenerwire.KeptSendResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil || answer.Code != http.StatusAccepted || !kept.Kept || kept.Holder != a {
		t.Errorf("send to unresponsive holder = %d %s (%v), want 202 kept for %s", answer.Code, answer.Body.String(), err, a)
	} else {
		copies := rig.stored(subject)
		if len(copies) != 1 || kept.KeptUntil != copies[0].at.Add(3*time.Hour).UnixMilli() || kept.EventID != copies[0].item.EventID || len(rig.stored(agent)) != 0 {
			t.Fatalf("202 did not name the sole copy with its three-hour deadline: %+v, stored %v", kept, copies)
		}
	}
	delete(fields, "keep_for")
	fields["idempotency_key"] = "ordinary"
	answer = post("send", fields)
	var ordinary listenerwire.SendResponse
	if err := json.Unmarshal(answer.Body.Bytes(), &ordinary); err != nil || answer.Code != http.StatusOK || ordinary.RecipientState != session.Unresponsive {
		t.Fatalf("send without keep_for = %d %s (%v), want 200 naming an unresponsive recipient", answer.Code, answer.Body.String(), err)
	}
	if _, present := copiesStoredEvent(rig.stored(agent), ordinary.EventID); !present {
		t.Fatalf("ordinary send %s was not stored for %s", ordinary.EventID, a)
	}
}
