package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runWithdrawalRecoveryInvariants(t *testing.T) {
	t.Helper()
	t.Run("progress after recovered original", func(t *testing.T) {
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
		runKeptRoleDrain(rig.cfg(), role)
		stand := rig.relayed(b, answerDone)
		got := rig.throughMarker(stand, b)
		crashRequireOneEach(t, "the real recipient after recovery and unread G", relayedEventIDs(got), []string{first.EventID, later.EventID})
		old := rig.relayed(a, answerDone)
		rig.throughMarker(old, a)
		awaitAcked(t, rig.consumers, a, unread.Sequence)
	})
	t.Run("complete withdrawn replacement chain", func(t *testing.T) {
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
		if countStoredMatching(t, rig, original.Subject, func(m bus.StoredMessage) bool {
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
		rig := newCrashRig(t)
		const holder, role = "ses_unnamed_recovery", "unnamed-recovery"
		rig.gone(holder)
		rig.claim(rig.away, holder, role)
		useDispatchPrincipal(rig.deps, testDispatchPrincipal)
		var events []string
		for range 2 {
			body := messageJSON(t, map[string]any{"target_session": holder, "role": role, "source": "agent", "message": "unnamed shared key", "idempotency_key": "an-arbitrary-sender-key"}, nil)
			request := postJSON("/v1/messages/send", body)
			request = request.WithContext(withVerifiedPrincipal(request.Context(), testDispatchPrincipal))
			response := httptest.NewRecorder()
			rig.mux.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("unnamed original: %d %s", response.Code, response.Body.String())
			}
			original, err := rig.cfg().client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(holder))
			if err != nil {
				t.Fatal(err)
			}
			var item contracts.Envelope
			if err := json.Unmarshal(original.Data, &item); err != nil {
				t.Fatal(err)
			}
			if original.MsgID != "" {
				t.Fatal("unnamed direct original unexpectedly has a message id")
			}
			events = append(events, item.EventID)
			indexFixture(t, rig.cfg().client, rig.cfg().takeoverFaults, original, nil)
		}
		stand := rig.relayed(holder, answerDone)
		got := framesOf(rig.throughHandover(stand, holder, role), "unnamed shared key")
		crashRequireOneEach(t, "two independent unnamed envelopes", relayedEventIDs(got), events)
	})
	t.Run("recovery hold bound", func(t *testing.T) {
		for _, after := range []time.Duration{0, time.Nanosecond} {
			name := "at-bound"
			if after != 0 {
				name = "past-bound"
			}
			t.Run(name, func(t *testing.T) {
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
				rig.clock.mu.Lock()
				rig.clock.at = time.UnixMilli(item.IssuedAt).Add(withdrawalRecoveryBound + after)
				rig.clock.mu.Unlock()
				answer := indexMarkedSend(t, rig, holder, role, "bound-key")
				if after == 0 {
					if answer.Code != http.StatusOK || len(rig.stored(original.Subject)) != 2 {
						t.Fatalf("final recovery at the bound was refused: %d %s", answer.Code, answer.Body.String())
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
}

// relayedEventIDs is the event id of each relayed frame, in relay order, without its sequence.
func relayedEventIDs(frames []relayedFrame) []string {
	events := make([]string, len(frames))
	for i, frame := range frames {
		events[i] = frame.item.EventID
	}
	return events
}
