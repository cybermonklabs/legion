package claudebridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// Output held while deliveries are held reports output_and_messages with the deliveries' count
// alone, whether the output is of a held delivery or of another hand-over. Draining output
// restores the independent delivery reason and count and never issues an attempt clear.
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
			r.reported(held, heldCall{method: "Session", count: 2, reason: HeldUndecidedInput})
			message := "new-message"
			if same {
				message = "shared-message"
			}
			inbox := r.dialInbox()
			inbox.writeLine(map[string]any{"id": "output", "uuid": settledUUID, "message": message, "content": "script queued,started,init,tool:first,gate:end,result:self:1", "take_receipts": true})
			r.expect("agent_start", nil)
			testwait.Receive(t, "the held output append", sink.entered)
			clock.raise(15 * time.Second)
			r.reported(held, heldCall{method: "Session", count: 2, reason: HeldOutputAndMessages})
			release()
			if tool := r.tool(); tool != "first" {
				t.Fatalf("released tool %q", tool)
			}
			r.waitFor("the delivery-only count to be restored", func() bool {
				calls := held.taken()
				return len(calls) > 0 && calls[len(calls)-1] == (heldCall{method: "Session", count: 2, reason: HeldUndecidedInput})
			})
			for _, call := range held.taken() {
				if call.method != "Session" && call.reason.sessionOnly() {
					t.Fatalf("output reason escaped onto an attempt: %+v", call)
				}
				if (call.method == "Message" || call.method == "Attempt") && call.reason == HeldNone {
					t.Fatalf("draining output cleared a delivery hold: %+v", call)
				}
			}
		})
	}
}

// responseStore is the journal's store under a test that, while it says so, refuses each batch
// that holds a capture's response record (refuse), or leaves the first such batch unanswered
// until release (hold).
type responseStore struct {
	journalStore
	refuse, hold     atomic.Bool
	once             sync.Once
	entered, release chan struct{}
}

func (s *responseStore) Append(ctx context.Context, data []byte) error {
	if bytes.Contains(data, []byte(`"kind":"response"`)) {
		if s.refuse.Load() {
			return errors.New("the store is unreachable")
		}
		if s.hold.Load() {
			s.once.Do(func() { close(s.entered) })
			select {
			case <-s.release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return s.journalStore.Append(ctx, data)
}

// A model answer the capture holds back, since its record is not durable, is held output of the
// running turn's hand-over, shown and cleared as a held output record is (trackOutput): at once
// where the append failed, after outputHeldDelay where the store has not answered it, and cleared
// once the capture writes the answer to Claude Code.
func TestACaptureHeldAnswerIsHeldOutputOfTheHandover(t *testing.T) {
	for _, refused := range []bool{true, false} {
		t.Run(fmt.Sprintf("refused_%t", refused), func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			t.Cleanup(upstream.Close)
			held, clock := &fakeHeld{}, &stopClock{}
			sink := &responseStore{entered: make(chan struct{}), release: make(chan struct{})}
			r := startRigWith(t, append([]string{"ANTHROPIC_BASE_URL=" + upstream.URL}, readAhead...), clock, func(cfg *Config) {
				cfg.Held, cfg.JournalSink = held, sink
			}, "-p", "--resume", sessionID)
			release := sync.OnceFunc(func() { close(sink.release) })
			t.Cleanup(release)
			inbox := r.dialInbox()
			inbox.writeLine(marked("send", dispatchUUID, "script queued,started,init,gate:model,model,echo,assistant,completed,result:self:1"))
			r.waitFor("the hand-over to reach Claude Code", func() bool { return r.writes(dispatchUUID) == 1 })
			if refused {
				sink.refuse.Store(true)
			} else {
				sink.hold.Store(true)
			}
			r.release("model")
			shown := heldCall{method: "Session", count: 1, reason: HeldOutputUnsaved}
			if refused {
				// The clock has not moved, so no outputHeldDelay has passed.
				r.reported(held, shown)
			} else {
				testwait.Receive(t, "the store's append of the answer's record", sink.entered)
				if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { return slices.Contains(held.taken(), shown) }) {
					t.Fatal("an append the store has not answered yet showed the hold before outputHeldDelay")
				}
				clock.raise(outputHeldDelay)
				r.reported(held, shown)
			}
			if strings.Contains(r.recorded(), "model 200") {
				t.Fatalf("Claude Code got the answer while its record was not durable:\n%s", r.recorded())
			}
			if refused {
				sink.refuse.Store(false)
				clock.raise(captureRetryFirst)
			} else {
				release()
			}
			r.waitFor("the hold to clear once the capture releases the answer", func() bool {
				calls := held.taken()
				at := slices.Index(calls, shown)
				return at >= 0 && slices.Contains(calls[at+1:], heldCall{method: "Session", reason: HeldNone})
			})
			if got := inbox.answer(); got != (InboxAnswer{ID: "send", OK: true}) {
				t.Fatalf("answer = %+v, want taken", got)
			}
			if !strings.Contains(r.recorded(), `model 200 {"ok":true}`) {
				t.Fatalf("Claude Code did not get the answer once its record was durable:\n%s", r.recorded())
			}
			var outputHeld []heldCall
			for _, call := range held.taken() {
				if call.reason == HeldOutputUnsaved {
					outputHeld = append(outputHeld, call)
				}
			}
			if !slices.Equal(outputHeld, []heldCall{shown}) {
				t.Fatalf("the output_unsaved reports are %+v, want the session count of the one hand-over, once", outputHeld)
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
	if count, reason := b.sessionHolds(); count != 1 || reason != HeldOutputAndMessages {
		t.Fatalf("one agent in both sets: count=%d reason=%s", count, reason)
	}
	other := JournalAttempt{ID: "other", UUID: otherUUID}
	b.unsealed = append(b.unsealed, unsealedFrame{attempt: other})
	b.outputBlocks[other] = 1
	if count, reason := b.sessionHolds(); count != 1 || reason != HeldOutputAndMessages {
		t.Fatalf("independent agent output beside a held agent: count=%d reason=%s", count, reason)
	}
	b.outputBlocks, b.outputHoldVisible = nil, false
	if count, reason := b.sessionHolds(); count != 1 || reason != HeldRecordUnsaved {
		t.Fatalf("agent delivery hold after output drained: count=%d reason=%s", count, reason)
	}
	for _, row := range []struct {
		name     string
		unsealed []unsealedFrame
		blocks   map[JournalAttempt]int
		count    int
	}{
		{name: "an output record and a capture hold on one hand-over", unsealed: []unsealedFrame{{attempt: a}}, blocks: map[JournalAttempt]int{a: 1}, count: 1},
		{name: "a capture hold alone", unsealed: []unsealedFrame{{attempt: a}}, count: 1},
		{name: "a capture hold over two hand-overs, one with an output record", unsealed: []unsealedFrame{{attempt: a}, {attempt: other}},
			blocks: map[JournalAttempt]int{a: 1}, count: 2},
	} {
		captured := &bridge{unsealed: row.unsealed, outputBlocks: row.blocks, captureHeld: true, outputHoldVisible: true}
		if count, reason := captured.sessionHolds(); count != row.count || reason != HeldOutputUnsaved {
			t.Fatalf("%s: count=%d reason=%s, want %d %s", row.name, count, reason, row.count, HeldOutputUnsaved)
		}
	}
}

func TestOutputAndMessagesReportOnlyTheHeldMessageCount(t *testing.T) {
	for _, first := range []string{"output", "messages"} {
		t.Run(first+"_drains_first", func(t *testing.T) {
			held := &fakeHeld{}
			message := JournalAttempt{ID: "message", UUID: dispatchUUID}
			output := JournalAttempt{ID: "output", UUID: otherUUID}
			b := &bridge{
				cfg: Config{Held: held},
				heldSends: map[JournalAttempt]heldLine{
					message: {message: "dispatch-send", reason: HeldUndecidedInput},
				},
				unsealed:          []unsealedFrame{{attempt: output}},
				outputBlocks:      map[JournalAttempt]int{output: 1},
				outputHoldVisible: true,
			}
			b.reportSession()
			want := heldCall{method: "Session", count: 1, reason: HeldOutputAndMessages}
			if calls := held.taken(); len(calls) != 1 || calls[0] != want {
				t.Fatalf("combined hold = %+v, want %+v (output handoffs are not held messages)", calls, want)
			}
			if first == "output" {
				b.outputBlocks = nil
				b.refreshOutputHold()
				want = heldCall{method: "Session", count: 1, reason: HeldUndecidedInput}
			} else {
				b.retireHeld(delivery{id: message.ID, uuid: message.UUID})
				want = heldCall{method: "Session", count: 1, reason: HeldOutputUnsaved}
			}
			calls := held.taken()
			if len(calls) != 2 || calls[1] != want {
				t.Fatalf("remaining hold = %+v, want %+v", calls, want)
			}
		})
	}
}

func TestSessionReasonDistinguishesTheUndecidedInputFromItsFollowers(t *testing.T) {
	b := &bridge{heldSends: map[JournalAttempt]heldLine{
		{ID: "first"}: {message: "first", reason: HeldUndecidedInput},
	}}
	if count, reason := b.sessionHolds(); count != 1 || reason != HeldUndecidedInput {
		t.Fatalf("undecided input = %d %q, want 1 undecided_input", count, reason)
	}
	b.heldSends[JournalAttempt{ID: "later"}] = heldLine{message: "later", reason: HeldBehindUndecided}
	for range 50 {
		if count, reason := b.sessionHolds(); count != 2 || reason != HeldBehindUndecided {
			t.Fatalf("input and follower = %d %q, want 2 behind_undecided", count, reason)
		}
	}
}
