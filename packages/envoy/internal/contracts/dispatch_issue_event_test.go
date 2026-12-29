package contracts

import (
	"encoding/json"
	"testing"
)

func TestARedactedDispatchPayloadKeepsTheMemberOrderOfAnUntouchedOne(t *testing.T) {
	t.Parallel()
	const source = "PUB"
	sees := func(project string) bool { return project == source }
	for _, test := range []struct {
		name, kind, hidden, untouched string
	}{
		{
			name: "issue", kind: "issue.updated",
			hidden: `{"key": "PUB-1", "parent": "PRIV-1", "needs": ["PUB-2", "PRIV-2"], "changed": ["title"], "blocked_by": ["PUB-2", "PRIV-2"],
				"forced": {"reason": "kept", "past": ["PRIV-2", "PUB-2"], "by": "alice"}, "references_changed": [{"kind": "issue", "id": "PRIV-2"}], "ancestors": ["PRIV-1"]}`,
			untouched: `{"key":"PUB-1","parent":null,"needs":["PUB-2"],"changed":["title"],"blocked_by":["PUB-2"],` +
				`"forced":{"reason":"kept","past":["PUB-2"],"by":"alice"},"ancestors":[]}`,
		},
		{
			name: "comment", kind: "comment.created",
			hidden:    `{"id":"1","reply_block_projects":["PRIV"],"reply_block":{"text":"Private words","node":"comment/2#b2","quote":"words","block_id":"b2"},"body":"A reply"}`,
			untouched: `{"id":"1","reply_block":{"text":"","node":"comment/2#b2","block_id":"b2"},"body":"A reply"}`,
		},
		{
			name: "issue with a name written twice", kind: "issue.updated",
			hidden:    `{"key":"PUB-1","forced":{"past":["PUB-2"],"reason":"first","reason":"second","past":["PRIV-2"]},"key":"PUB-1"}`,
			untouched: `{"key":"PUB-1","forced":{"past":[],"reason":"second"}}`,
		},
		{
			name: "comment with a name written twice", kind: "comment.created",
			hidden:    `{"reply_block_projects":["PRIV"],"reply_block":{"text":"One","text":"Two","node":"comment/2#b2","node":"comment/2#b2"},"id":"1","id":"1"}`,
			untouched: `{"reply_block":{"text":"","node":"comment/2#b2"},"id":"1"}`,
		},
		{
			name: "result", kind: "result.recorded",
			hidden:    `{"result":"passed","issue":"PRIV-1","check":"unit"}`,
			untouched: `{"result":"passed","check":"unit"}`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			apply := func(stored string) json.RawMessage {
				t.Helper()
				var payload map[string]json.RawMessage
				if err := json.Unmarshal([]byte(stored), &payload); err != nil {
					t.Fatal(err)
				}
				projected, err := ProjectableDispatchEvent(test.kind).Apply(json.RawMessage(stored), payload, source, sees, func() bool { return true })
				if err != nil {
					t.Fatal(err)
				}
				return projected
			}
			if got := apply(test.hidden); string(got) != test.untouched {
				t.Errorf("the redacted payload is\n%s\nwant the shape of the untouched one\n%s", got, test.untouched)
			}
			if got := apply(test.untouched); got != nil {
				t.Errorf("the payload with nothing hidden became %s, want no replacement", got)
			}
		})
	}
}
