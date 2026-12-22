package stream

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A run's frames carry what the supervisor needs to place a task the agent took over Envoy: the
// card's message_end names the Envoy message it shows by details.event_id (CardTaken), an
// assistant message names why it stopped (Answered.StopReason), and agent_end says whether its
// run is the last of the turn (TurnEnd.Terminal; no member is terminal). They come in wire order,
// so a card read at a run's last step, written ahead of the run that reads it, comes after the
// end that is not terminal and before that next run's own end.
func TestACardsEndNamesItsEventAndARunsEndSaysWhetherItIsTheTurns(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	notTerminal, terminal := false, true
	p.send(shimwire.AgentStart{})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude","stopReason":"toolUse"}}`)})
	p.send(shimwire.AgentEnd{IsTerminal: &notTerminal})
	p.send(shimwire.AgentStart{})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"custom","customType":"envoy-message","content":"task","display":true,"startedTurn":true,"details":{"event_id":"0123456789abcdef0123456789abcdef","envoyCard":"card-1","handOver":"run-active"}}}`)})
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"assistant","provider":"anthropic","model":"claude","stopReason":"error"}}`)})
	p.send(shimwire.AgentEnd{})
	p.send(shimwire.AgentEnd{IsTerminal: &terminal})
	p.conn.Close()
	want := []Event{
		TurnStart{Claim: testClaim},
		Answered{Claim: testClaim, Provider: "anthropic", Model: "claude", StopReason: "toolUse", Generation: testGeneration},
		TurnEnd{Claim: testClaim, Terminal: false},
		TurnStart{Claim: testClaim},
		CardTaken{Claim: testClaim, EventID: "0123456789abcdef0123456789abcdef"},
		Answered{Claim: testClaim, Provider: "anthropic", Model: "claude", StopReason: "error", Generation: testGeneration},
		TurnEnd{Claim: testClaim, Terminal: true},
		TurnEnd{Claim: testClaim, Terminal: true},
		Closed{Claim: testClaim},
	}
	var got []Event
	for range want {
		got = append(got, h.next())
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %#v, want %#v", got, want)
	}
	if rest := h.stop(); len(rest) != 0 {
		t.Fatalf("further events = %#v, want none", rest)
	}
}

// A run Oh My Pi ends awaiting only background work (isTerminal false, awaitingAsyncWork true)
// ends its turn: the agent has finished the turn's input, and the background job's result, if it
// ever comes, starts a turn of the agent's own. Only a run whose end leaves a continuation queued
// (isTerminal false with no async wait) is followed by the next run of the same turn
// (omp://rpc.md, agent_end).
func TestARunThatEndsAwaitingOnlyBackgroundWorkEndsItsTurn(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	p.writeRaw(`{"type":"agent_end","isTerminal":false,"awaitingAsyncWork":true}` + "\n")
	p.writeRaw(`{"type":"agent_end","isTerminal":false,"awaitingAsyncWork":false}` + "\n")
	p.writeRaw(`{"type":"agent_end","isTerminal":false}` + "\n")
	p.conn.Close()
	want := []Event{
		TurnEnd{Claim: testClaim, Terminal: true},
		TurnEnd{Claim: testClaim, Terminal: false},
		TurnEnd{Claim: testClaim, Terminal: false},
		Closed{Claim: testClaim},
	}
	var got []Event
	for range want {
		got = append(got, h.next())
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %#v, want %#v: a run awaiting only background work is the last of its turn", got, want)
	}
	if rest := h.stop(); len(rest) != 0 {
		t.Fatalf("further events = %#v, want none", rest)
	}
}

// Only a card that names its Envoy message is a take: a custom message of another type, a
// notice pi-envoy writes under the card's type with no event id (its startup or fold wake), and a
// card whose event id is no string push nothing, and the stream goes on reading. An agent_end
// whose isTerminal is no boolean is a malformed frame, dropped with a line, and no run's end.
func TestOnlyACardNamingItsEventIsATakeAndAMalformedEndIsNoEnd(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := h.connect(testToken)
	for _, message := range []string{
		`{"role":"custom","customType":"legion-reminder","details":{"event_id":"0123456789abcdef0123456789abcdef"}}`,
		`{"role":"custom","customType":"envoy-message","display":false,"details":{"localNotice":true}}`,
		`{"role":"custom","customType":"envoy-message","details":{"event_id":7}}`,
		`{"role":"user","content":"a card's text","details":{"event_id":"0123456789abcdef0123456789abcdef"}}`,
	} {
		p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":` + message + `}`)})
	}
	p.writeRaw(`{"type":"agent_end","isTerminal":"no"}` + "\n")
	p.send(shimwire.Raw{Type: "message_end", JSON: json.RawMessage(`{"type":"message_end","message":{"role":"custom","customType":"envoy-message","details":{"event_id":"fedcba9876543210fedcba9876543210"}}}`)})
	p.conn.Close()
	if got := h.next(); got != (CardTaken{Claim: testClaim, EventID: "fedcba9876543210fedcba9876543210"}) {
		t.Fatalf("event = %#v, want the one card that names its event: nothing else read is a take or a run's end", got)
	}
	if got := h.next(); got != (Closed{Claim: testClaim}) {
		t.Fatalf("event after the card = %#v, want the close", got)
	}
	h.stop()
	malformed := 0
	for _, line := range h.logs.Lines() {
		if strings.HasPrefix(line, "worker-stream: ignoring a malformed frame") {
			malformed++
		}
	}
	if malformed != 1 {
		t.Fatalf("lines naming a malformed frame = %d (%q), want the one agent_end whose isTerminal is no boolean", malformed, h.logs.Lines())
	}
}
