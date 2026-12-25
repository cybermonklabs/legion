package stream

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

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
