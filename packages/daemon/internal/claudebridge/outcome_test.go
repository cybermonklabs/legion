package claudebridge

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
)

const rolledBackBusyWords = "Agent is already processing a turn; the Claude Code bridge takes a prompt only between turns"

func TestTheBridgesBusyRefusalCarriesTheBusyCodeAndTheEarlierWords(t *testing.T) {
	t.Parallel()
	decode := func(t *testing.T, frame map[string]any) shimwire.Response {
		t.Helper()
		line, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("encode %v: %v", frame, err)
		}
		decoded, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("decode %s: %v", line, err)
		}
		response, ok := decoded.(shimwire.Response)
		if !ok {
			t.Fatalf("decoded %s as a %T, want a response", line, decoded)
		}
		return response
	}

	r := newRig(t, "-p", "--resume", sessionID)
	r.prompt("p1", backgroundDuringPrompt)
	r.expect("agent_start", nil)
	r.prompt("p2", "say again")
	busy := decode(t, r.expect("response", map[string]any{"id": "p2", "command": "prompt", "success": false}))
	if busy.Code != shimwire.CodeSessionBusy {
		t.Fatalf("the bridge's busy refusal %+v carries code %q, want %q", busy, busy.Code, shimwire.CodeSessionBusy)
	}
	if busy.Error != rolledBackBusyWords {
		t.Fatalf("the bridge's busy refusal %+v carries the words %q, want the earlier release's %q, which a daemon rolled back to it reads",
			busy, busy.Error, rolledBackBusyWords)
	}
	if got := stream.PromptRefusalOutcome(busy.Code); got != runtime.OutcomeAgentBusy {
		t.Fatalf("the bridge's busy refusal %+v mints %q, want %q", busy, got, runtime.OutcomeAgentBusy)
	}
	r.open()
	r.expect("agent_end", nil)
	r.expect("prompt_result", map[string]any{"id": "p1"})

	r.send(shimwire.Raw{Type: "steer", JSON: []byte(`{"type":"steer","id":"s1","message":"x"}`)})
	unsupported := decode(t, r.expect("response", map[string]any{"id": "s1", "command": "steer", "success": false}))
	if got := stream.PromptRefusalOutcome(unsupported.Code); got == runtime.OutcomeAgentBusy {
		t.Fatalf("the bridge's refusal %+v mints %q, want no busy answer", unsupported, got)
	}
}
