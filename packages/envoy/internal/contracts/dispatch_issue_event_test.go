package contracts

import (
	"encoding/json"
	"testing"
)

func TestARedactedDispatchPayloadKeepsTheMemberOrderOfAnUntouchedOne(t *testing.T) {
	t.Parallel()
	sees := func(project string) bool { return project == "PUB" }
	for _, test := range []struct {
		name, kind, hidden, untouched string
	}{
		{
			name: "issue", kind: "issue.updated",
			hidden: `{"key": "PUB-1", "parent": "PRIV-1", "needs": ["PUB-2", "PRIV-2"], "changed": ["title"], "blocked_by": ["PUB-2", "PRIV-2"],
				"forced": {"reason": "kept", "past": ["PRIV-2", "PUB-2"], "by": "alice"}, "references_changed": [{"kind": "issue", "id": "PRIV-2"}], "ancestors": ["PRIV-1"]}`,
			untouched: `{"key":"PUB-1","parent":null,"needs":["PUB-2"],"changed":["title"],"blocked_by":["PUB-2"],` +
				`"forced":{"reason":"kept","past":["PUB-2"],"by":"alice"},"references_changed":[],"ancestors":[]}`,
		},
		{
			name: "comment", kind: "comment.created",
			hidden:    `{"id":"1","reply_block_projects":["PRIV"],"reply_block":{"text":"Private words","node":"comment/2#b2","quote":"words","block_id":"b2"},"body":"A reply"}`,
			untouched: `{"id":"1","reply_block":{"text":"","node":"comment/2#b2","block_id":"b2"},"body":"A reply"}`,
		},
		{
			name: "result", kind: "result.recorded",
			hidden:    `{"result":"passed","issue":"PRIV-1","check":"unit"}`,
			untouched: `{"result":"passed","check":"unit"}`,
		},
		{
			name: "approval", kind: "ask.opened",
			hidden:    `{"id":"1","kind":"approval","author":{"id":"worker","kind":"session","project":"PRIV"},"approval":{"slug":"plan","approved":{"version":2,"by":{"id":"worker","kind":"session","project":"PRIV"},"at":"noon"},"name":"Plan"},"question":"Ship it?"}`,
			untouched: `{"id":"1","kind":"approval","author":{"kind":"system","id":"dispatch"},"approval":{"slug":"plan","approved":{"version":2,"by":{"kind":"system","id":"dispatch"},"at":"noon"},"name":"Plan"},"question":"Ship it?"}`,
		},
		{
			name: "artifact", kind: "artifact.renamed",
			hidden:    `{"previous_name":"Old","artifact":{"slug":"plan","created_by":{"id":"worker","kind":"session","project":"PRIV"},"id":"2","versions":[{"number":3,"authors":[{"id":"worker","kind":"session","project":"PRIV"}],"id":"v"}]}}`,
			untouched: `{"previous_name":"Old","artifact":{"slug":"plan","created_by":{"kind":"system","id":"dispatch"},"id":"2","versions":[{"number":3,"authors":[],"id":"v"}]}}`,
		},
		{
			name: "plan", kind: "plan.recorded",
			hidden:    `{"tasks":[{"title":"Build","child_issue":"PRIV-1","id":"a"},{"title":"Test","id":"b"}],"issue":"PUB-1"}`,
			untouched: `{"tasks":[{"title":"Build","id":"a"},{"title":"Test","id":"b"}],"issue":"PUB-1"}`,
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
				projected, err := ProjectableDispatchEvent(test.kind).Apply(json.RawMessage(stored), payload, "PUB", sees, func() bool { return true }, nil)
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

func TestAnAttributionEventShowsNoWordsAboutAnIssueOutsideItsReadersProjects(t *testing.T) {
	t.Parallel()
	sees := func(project string) bool { return project == "PUB" }
	event := func(from, to, reason string) string {
		return `{"repo":"acme/widgets","number":7,"from":` + from + `,"to":` + to + `,"source":"title_body","reason":"` + reason + `"}`
	}
	const general = hiddenAttributionReason
	for _, test := range []struct{ name, stored, shown string }{
		{"a move to a hidden issue", event(`"PUB-1"`, `"PRIV-1"`, "PRIV-1 mentioned in the title"), event(`"PUB-1"`, `null`, general)},
		{"a branch in lower case", event(`null`, `"PRIV-1"`, "the head branch priv-1-fix"), event(`null`, `null`, general)},
		{"a move from a hidden issue", event(`"PRIV-1"`, `"PUB-1"`, "PUB-1 mentioned in the title"), event(`null`, `"PUB-1"`, "PUB-1 mentioned in the title")},
		{
			"a hidden issue of another repository", event(`"PUB-1"`, `null`, "PRIV-1 mentioned in the title, but PRIV-1 is not an issue of acme/widgets"),
			event(`"PUB-1"`, `null`, general),
		},
		{"a trailer with two issues", event(`null`, `"PUB-1"`, `the body's trailer \"Dispatch: PUB-1, PRIV-1\"`), event(`null`, `"PUB-1"`, general)},
		{"no hidden issue", event(`"PUB-2"`, `"PUB-1"`, "the head branch PUB-1-fix"), ""},
	} {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal([]byte(test.stored), &payload); err != nil {
			t.Fatal(err)
		}
		shown, err := ProjectableDispatchEvent("issue.pull_request_attribution_changed").Apply(json.RawMessage(test.stored), payload, "PUB", sees, func() bool { return true }, nil)
		if err != nil || string(shown) != test.shown {
			t.Errorf("%s: the event becomes %s (%v), want %s", test.name, shown, err, test.shown)
		}
	}
}
