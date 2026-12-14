package claudebridge

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Both a blocked local sync and a blocked store publish a session hold through the real reporter.
func TestUnconfirmedOutputReportsItsSessionHold(t *testing.T) {
	for _, local := range []bool{true, false} {
		t.Run(fmt.Sprintf("local_sync_%t", local), func(t *testing.T) {
			server, requests := heldDispatch(t, nil)
			clock, files := &stopClock{}, &journalFiles{}
			sink := &heldOutputStore{entered: make(chan struct{}), release: make(chan struct{})}
			if local {
				files.holdSyncs(t)
			}
			r := startRigWith(t, readAhead, clock, func(cfg *Config) {
				cfg.journalFile = files.open
				if !local {
					cfg.JournalSink = sink
				}
				cfg.Held = NewHeldReporter(HeldReporterConfig{DispatchURL: server.URL, SessionID: sessionID, HTTP: server.Client(), Clock: heldClock{bounds: make(chan chan time.Time, 32)}})
			}, "-p", "--resume", sessionID)
			release := sync.OnceFunc(func() { close(sink.release); freeHeldSyncs(files) })
			t.Cleanup(release)
			if local {
				journalStarts(t, files)
			}
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,tool:first,gate:end,result:self:1"))
			if local {
				heldSync(t, files, "the handover's sync").free()
			}
			r.expect("agent_start", nil)
			if local {
				heldSync(t, files, "the held output sync")
			} else {
				testwait.Receive(t, "the held output store append", sink.entered)
			}
			clock.raise(15 * time.Second)
			receive := func(count int, reason HeldReason) {
				t.Helper()
				for {
					wire := testwait.Receive(t, fmt.Sprintf("session count %d reason %s", count, reason), requests)
					var body heldSessionBody
					if err := json.Unmarshal([]byte(wire.body), &body); err != nil {
						t.Fatal(err)
					}
					if body.Count == count && body.Reason == reason {
						return
					}
				}
			}
			receive(1, HeldReason("output_unsaved"))
			r.quiet()
			release()
			if tool := r.tool(); tool != "first" {
				t.Fatalf("released tool %q", tool)
			}
			receive(0, HeldNone)
		})
	}
}

// Output and delivery holds form an identity union. Draining output restores the independent
// delivery reason and never issues an attempt clear.
func TestOutputSessionHoldsDeduplicateAndRestoreDeliveryHolds(t *testing.T) {
	for _, same := range []bool{true, false} {
		t.Run(fmt.Sprintf("same_message_%t", same), func(t *testing.T) {
			var seed []JournalRecord
			for i, uuid := range []string{dispatchUUID, otherUUID} {
				message := []string{"shared-message", "independent-message"}[i]
				line, err := userLine("old frame", nil, uuid)
				if err != nil {
					t.Fatal(err)
				}
				seed = append(seed, JournalRecord{Kind: JournalHandover, ID: message, UUID: uuid, Message: message, Line: line, ReceiptRequired: true})
			}
			held, clock := &fakeHeld{}, &stopClock{}
			sink := &heldOutputStore{entered: make(chan struct{}), release: make(chan struct{})}
			r := startRigWith(t, readAhead, clock, func(cfg *Config) {
				cfg.Held, cfg.JournalSink = held, sink
				seedJournal(t, *cfg, seed)
			}, "-p", "--resume", sessionID)
			release := sync.OnceFunc(func() { close(sink.release) })
			t.Cleanup(release)
			r.reported(held, heldCall{method: "Session", count: 2, reason: HeldBehindUndecided})
			message, count := "new-message", 3
			if same {
				message, count = "shared-message", 2
			}
			inbox := r.dialInbox()
			inbox.writeLine(map[string]any{"id": "output", "uuid": settledUUID, "message": message, "content": "script queued,started,init,tool:first,gate:end,result:self:1", "take_receipts": true})
			r.expect("agent_start", nil)
			testwait.Receive(t, "the held output append", sink.entered)
			clock.raise(15 * time.Second)
			r.reported(held, heldCall{method: "Session", count: count, reason: HeldReason("output_unsaved")})
			release()
			if tool := r.tool(); tool != "first" {
				t.Fatalf("released tool %q", tool)
			}
			r.waitFor("the delivery-only count to be restored", func() bool {
				calls := held.taken()
				return len(calls) > 0 && calls[len(calls)-1] == (heldCall{method: "Session", count: 2, reason: HeldBehindUndecided})
			})
			for _, call := range held.taken() {
				if call.method != "Session" && call.reason == HeldReason("output_unsaved") {
					t.Fatalf("output reason escaped onto an attempt: %+v", call)
				}
				if (call.method == "Message" || call.method == "Attempt") && call.reason == HeldNone {
					t.Fatalf("draining output cleared a delivery hold: %+v", call)
				}
			}
		})
	}
}

func TestShortOutputCommitsDoNotPublishSessionHolds(t *testing.T) {
	held := &fakeHeld{}
	b := &bridge{cfg: Config{Held: held, Clock: heldClock{bounds: make(chan chan time.Time, 16)}}}
	withTestJournal(t, b)
	b.handedOver(delivery{id: "agent", uuid: dispatchUUID})
	for i := range 8 {
		b.readClaude(nativeTestLine(fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"tool-%d","name":"tool"}]}}`, i)))
		settleJournal(t, b)
		if l := b.nextOutput(); l == nil {
			t.Fatal("successful output commit stayed held")
		}
	}
	b.showOutputHold()
	if calls := held.taken(); len(calls) != 0 {
		t.Fatalf("short successful commits generated hold traffic: %+v", calls)
	}
}

func TestSessionOnlyOutputReasonNeverReachesAnAttemptRoute(t *testing.T) {
	server, requests := heldDispatch(t, nil)
	r := newTestHeldReporter(t, server, io.Discard, nil)
	reason := HeldReason("output_unsaved")
	r.Attempt(HeldAttempt{MessageID: "send", Attempt: 1}, reason)
	r.Message("legacy-message", reason)
	r.Session(1, reason)
	untilHeldIdle(t, r)
	var session int
	for len(requests) > 0 {
		wire := <-requests
		if wire.path != "/api/v2/agents/bridge-session/held-reports" {
			t.Fatalf("session-only output reason reached %s %s", wire.method, wire.path)
		}
		var body heldSessionBody
		if err := json.Unmarshal([]byte(wire.body), &body); err != nil {
			t.Fatal(err)
		}
		if body.Count != 1 || body.Reason != reason {
			t.Fatalf("output hold body %+v", body)
		}
		session++
	}
	if session != 1 {
		t.Fatalf("session output reports %d, want 1", session)
	}
}

func TestOutputUnionIncludesAgentFrameIdentities(t *testing.T) {
	a := JournalAttempt{ID: "agent", UUID: dispatchUUID}
	b := &bridge{
		heldSends:         map[JournalAttempt]heldLine{a: {reason: HeldRecordUnsaved}},
		unsealed:          []unsealedFrame{{attempt: a}},
		outputBlocks:      map[JournalAttempt]int{a: 1},
		outputHoldVisible: true,
	}
	if count, reason := b.sessionHolds(); count != 1 || reason != HeldOutputUnsaved {
		t.Fatalf("one agent in both sets: count=%d reason=%s", count, reason)
	}
	other := JournalAttempt{ID: "other", UUID: otherUUID}
	b.unsealed = append(b.unsealed, unsealedFrame{attempt: other})
	b.outputBlocks[other] = 1
	if count, reason := b.sessionHolds(); count != 2 || reason != HeldOutputUnsaved {
		t.Fatalf("independent agent output: count=%d reason=%s", count, reason)
	}
	b.outputBlocks, b.outputHoldVisible = nil, false
	if count, reason := b.sessionHolds(); count != 1 || reason != HeldRecordUnsaved {
		t.Fatalf("agent delivery hold after output drained: count=%d reason=%s", count, reason)
	}
}
