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
	got := sessionCallIDs([]agentloop.Block{call, call, different, answer, answer}, 123456789, 123456789, nil, nil)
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
// call alone streams drafts. An attempt that follows a failed one gives no call an id the failed
// attempt's drafts streamed under, so a client never takes a new call for the old one's draft.
// Controls: an allocation that forgets the ids it gave hands two calls one id; one that forgets
// them when an attempt ends hands the next attempt's call the failed call's id.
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
	drafted, issued := drafts.take()
	got := sessionCallIDs(blocks, 3, 2, drafted, issued)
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
	fallback := &liveCallIDs{turn: 1, step: 1}
	failed := fallback.id("a.b")
	fallback.take()
	streamed := fallback.id("a_b")
	drafted, issued = fallback.take()
	committed := sessionCallIDs([]agentloop.Block{call("a_b", `{"x":1}`), call("a.b", `{"x":2}`)}, 1, 1, drafted, issued)
	if streamed == failed {
		t.Fatalf("the next attempt's draft streams under %q, the failed attempt's draft's id", streamed)
	}
	if len(committed) != 2 || committed[0].ToolCallID != streamed || committed[1].ToolCallID == failed || committed[1].ToolCallID == streamed {
		t.Fatalf("the next attempt committed its calls as %+v, want its draft's %q and an id other than it and the failed draft's %q", committed, streamed, failed)
	}
}
