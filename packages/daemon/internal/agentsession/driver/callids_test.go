package driver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/agentloop"
)

func TestSessionCallIDsDeduplicateProviderRepeats(t *testing.T) {
	long := strings.Repeat("#a", 80)
	call := agentloop.Block{Kind: agentloop.ToolCallBlock, ToolCallID: long, Name: "bash", Input: json.RawMessage(`{"x":1}`)}
	different := call
	different.Input = json.RawMessage(`{"x":2}`)
	answer := agentloop.Block{Kind: agentloop.ToolResultBlock, ToolCallID: long, Text: "refused"}
	got := sessionCallIDs([]agentloop.Block{call, call, different, answer, answer}, 123456789, 123456789)
	if len(got) != 3 {
		t.Fatalf("got %d blocks; want two distinct calls and one answer", len(got))
	}
	if got[0].ToolCallID == got[1].ToolCallID || got[2].ToolCallID != got[0].ToolCallID {
		t.Fatalf("incorrect call and result association: %#v", got)
	}
	for _, b := range got {
		if len(b.ToolCallID) > 64 || callIDChars.MatchString(b.ToolCallID) {
			t.Errorf("invalid call ID %q", b.ToolCallID)
		}
	}
}
