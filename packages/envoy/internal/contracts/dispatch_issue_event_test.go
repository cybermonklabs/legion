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
				`"forced":{"reason":"kept","past":["PUB-2"],"by":"alice"},"ancestors":[]}`,
		},
		{
			name: "issue with hidden blockers", kind: "issue.eligibility_changed",
			hidden:    `{"key":"PUB-1","unmet_blockers":["PRIV-2","PUB-2"],"eligible":false}`,
			untouched: `{"key":"PUB-1","unmet_blockers":["PUB-2"],"eligible":false}`,
		},
		{
			name: "issue that a hidden one stopped", kind: "issue.stopped",
			hidden:    `{"by":"PRIV-2","cause":"cancelled","by_seq":41}`,
			untouched: `{"cause":"cancelled"}`,
		},
		{
			name: "issue folded into a hidden one", kind: "issue.closed",
			hidden:    `{"key":"PUB-1","close":{"kind":"folded","folded_into":"PRIV-2","reason":"PRIV-2 has it"},"status":"done"}`,
			untouched: `{"key":"PUB-1","close":{"kind":"folded"},"status":"done"}`,
		},
		{
			name: "pull request that moved to a hidden issue", kind: "issue.pull_request_attribution_changed",
			hidden:    `{"number":7,"from":"PUB-1","to":"PRIV-2","source":"external_link","reason":"the external link https://example.com/7 on PRIV-2"}`,
			untouched: `{"number":7,"from":"PUB-1","to":null,"source":"external_link"}`,
		},
		{
			name: "pull request that moved from a hidden issue, with a reason that names none", kind: "issue.pull_request_attribution_changed",
			hidden:    `{"number":7,"from":"PRIV-2","to":"PUB-1","source":"branch","reason":"the head branch of the hidden work"}`,
			untouched: `{"number":7,"from":null,"to":"PUB-1","source":"branch"}`,
		},
		{
			name: "pull request whose reason alone names a hidden issue", kind: "issue.pull_request_attribution_changed",
			hidden:    `{"number":7,"from":"PUB-1","to":null,"source":"none","reason":"the head branch legion/priv-2, but it is not an issue of example/widgets"}`,
			untouched: `{"number":7,"from":"PUB-1","to":null,"source":"none"}`,
		},
		{
			name: "pull request whose quoted trailer names a hidden issue behind a tab", kind: "issue.pull_request_attribution_changed",
			hidden:    `{"number":7,"from":"PUB-1","to":"PUB-2","source":"body_trailer","reason":"the body's trailer \"Dispatch: PUB-2\\tPRIV-7\""}`,
			untouched: `{"number":7,"from":"PUB-1","to":"PUB-2","source":"body_trailer"}`,
		},
		{
			name: "pull request whose quoted trailer names a hidden issue behind a space that does not break", kind: "issue.pull_request_attribution_changed",
			hidden:    `{"number":7,"from":"PUB-1","to":"PUB-2","source":"commit_trailer","reason":"the trailer \"Dispatch: PUB-2\\u00a0PRIV-7\" of commit 1 of 2"}`,
			untouched: `{"number":7,"from":"PUB-1","to":"PUB-2","source":"commit_trailer"}`,
		},
		{
			name: "pull request whose quoted trailer names a visible issue behind a tab, below a hidden parent", kind: "issue.pull_request_attribution_changed",
			hidden:    `{"number":7,"from":"PUB-1","to":"PUB-2","parent":"PRIV-1","source":"body_trailer","reason":"the body's trailer \"Dispatch: PUB-2\\tPUB-3\""}`,
			untouched: `{"number":7,"from":"PUB-1","to":"PUB-2","parent":null,"source":"body_trailer","reason":"the body's trailer \"Dispatch: PUB-2\\tPUB-3\""}`,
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
				projected, err := ProjectableDispatchEvent(test.kind).Apply(json.RawMessage(stored), payload, sees, func() bool { return true }, nil)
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

// TestACutKindIsNamedOnlyToAReaderOfEveryProject: an event that touched more items of a kind than it lists names the
// kind alone. An edge listener cannot tell what is private, so its frames never name one.
func TestACutKindIsNamedOnlyToAReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	const cut = `{"id":"1","body":"Many names","references_changed_truncated":true,"references_changed_truncated_kinds":["issue"]}`
	for name, reader := range map[string]struct {
		seesEverything func() bool
		want           string
	}{
		"a reader of every project":         {func() bool { return true }, ""},
		"a reader who misses a project":     {func() bool { return false }, `{"id":"1","body":"Many names"}`},
		"a session behind an edge listener": {nil, `{"id":"1","body":"Many names"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var payload map[string]json.RawMessage
			if err := json.Unmarshal([]byte(cut), &payload); err != nil {
				t.Fatal(err)
			}
			projected, err := ProjectableDispatchEvent("comment.created").Apply(json.RawMessage(cut), payload,
				func(string) bool { return true }, reader.seesEverything, nil)
			if err != nil || string(projected) != reader.want {
				t.Errorf("the event is replaced by %q (%v), want %q", projected, err, reader.want)
			}
		})
	}
}
