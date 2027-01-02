package driver

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
)

func TestSessionCallIDsDeduplicateProviderRepeats(t *testing.T) {
	long := strings.Repeat("#a", 80)
	call := agentloop.Block{Kind: agentloop.ToolCallBlock, ToolCallID: long, Name: "bash", Input: json.RawMessage(`{"x":1}`)}
	different := call
	different.Input = json.RawMessage(`{"x":2}`)
	answer := agentloop.Block{Kind: agentloop.ToolResultBlock, ToolCallID: long, Text: "refused"}
	got := sessionCallIDs([]agentloop.Block{call, call, different, answer, answer}, 123456789, 123456789, nil)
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

// The id a call's drafts stream under is the id its reply commits it under, and no two calls of a
// step share one: also for provider ids that collide once made safe or cut to length, for a call
// that streamed no draft between calls that did, and for a provider id that repeats, whose first
// call alone streams drafts. Control: an allocation that forgets the ids it gave hands two calls
// one id.
func TestDraftsStreamUnderTheCommittedCallIDs(t *testing.T) {
	long := strings.Repeat("a", 70)
	call := func(id, args string) agentloop.Block {
		return agentloop.Block{Kind: agentloop.ToolCallBlock, ToolCallID: id, Name: "bash", Input: json.RawMessage(args)}
	}
	blocks := []agentloop.Block{
		call("toolu.01", `{"x":1}`), call("quiet.01", `{"x":2}`), call("toolu_01", `{"x":3}`),
		call(long+"1", `{"x":4}`), call(long+"2", `{"x":5}`), call("toolu_01", `{"x":6}`),
	}
	drafts := &liveCallIDs{turn: 3, step: 2}
	live := map[int]string{}
	for _, i := range []int{0, 2, 3, 4} {
		live[i] = drafts.id(blocks[i].ToolCallID)
	}
	if again := drafts.id("toolu.01"); again != live[0] {
		t.Fatalf("a call's second draft streams under %q, its first under %q", again, live[0])
	}
	got := sessionCallIDs(blocks, 3, 2, drafts.take())
	ids := map[string]bool{}
	for i, b := range got {
		if ids[b.ToolCallID] || len(b.ToolCallID) > 64 || callIDChars.MatchString(b.ToolCallID) {
			t.Errorf("call %d committed as %q, which is repeated or not a wire id: %+v", i, b.ToolCallID, got)
		}
		ids[b.ToolCallID] = true
		if want, drafted := live[i]; drafted && b.ToolCallID != want {
			t.Errorf("call %d streamed its drafts as %q and committed as %q", i, want, b.ToolCallID)
		}
	}
	if len(got) != len(blocks) {
		t.Fatalf("committed %d calls, want %d", len(got), len(blocks))
	}
	if next := drafts.id("toolu.01"); next != "t3s2_toolu_01" {
		t.Fatalf("the next attempt's first draft streams under %q, want a fresh allocation t3s2_toolu_01", next)
	}
}
