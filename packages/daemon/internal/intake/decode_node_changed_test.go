package intake

import "testing"

// A node.changed - a write of an issue's requirements and checks - is no fact the daemon keeps,
// whoever wrote it: from the live stream and from the event log alike it decodes to no fact, no
// refusal and nothing unread, so the daemon acknowledges it and moves on, as it does a person's
// root comment on the issue.
func TestANodeChangedDecodesAsNoFact(t *testing.T) {
	t.Parallel()
	node := map[string]any{
		"address": "dispatch://requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10", "kind": "requirement",
		"text": "Writes keep their order.", "text_cut": false, "under": "dispatch://LEGION-7/message/m-1",
		"state_before": "proposed", "state_after": "settled", "act": "accepted",
		"author": map[string]any{"kind": "session", "id": "session-architect"},
	}
	decoders := map[string]func(*testing.T, string, map[string]any, map[string]any) decodedMessage{
		"the live stream": decodeEvent, "the event log": decodeLoggedEvent,
	}
	for from, decode := range decoders {
		for _, actor := range []map[string]any{{"kind": "user", "id": "alice"}, {"kind": "session", "id": "session-architect"}} {
			decoded := decode(t, "node.changed", actor, map[string]any{"nodes": []any{node}})
			if decoded.Fact != nil || len(decoded.Unread) != 0 {
				t.Fatalf("a node.changed by %v from %s decoded to %#v, unread %q; want no fact", actor, from, decoded.Fact, decoded.Unread)
			}
		}
	}
}
