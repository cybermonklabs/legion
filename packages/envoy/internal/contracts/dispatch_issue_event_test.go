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
				projected, err := ProjectableDispatchEvent(test.kind).Apply(json.RawMessage(stored), payload, sees, func() bool { return true }, func() bool { return true }, nil)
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
				func(string) bool { return true }, func() bool { return true }, reader.seesEverything, nil)
			if err != nil || string(projected) != reader.want {
				t.Errorf("the event is replaced by %q (%v), want %q", projected, err, reader.want)
			}
		})
	}
}

func TestAnEventRestsOnItsIssueOnlyWhereWhoeverReadsTheIssueMayKnowOfIt(t *testing.T) {
	t.Parallel()
	const comment = `{"issue_key":"INFRA-1","direct_session_id":null,"artifact_id":null}`
	for _, test := range []struct {
		name, kind, payload string
		rests               bool
	}{
		{name: "an issue's creation", kind: "issue.created", payload: `{"key":"INFRA-1"}`, rests: true},
		{name: "an issue's update", kind: "issue.updated", payload: `{"key":"INFRA-1"}`, rests: true},
		{name: "an issue's closing", kind: "issue.closed", payload: `{"key":"INFRA-1"}`, rests: true},
		{name: "an issue's reopening", kind: "issue.reopened", payload: `{"key":"INFRA-1"}`, rests: true},
		{name: "a comment on the issue", kind: "comment.created", payload: comment, rests: true},
		{name: "a comment's edit", kind: "comment.edited", payload: comment, rests: true},
		{name: "a comment's deletion", kind: "comment.deleted", payload: comment, rests: true},
		{name: "a comment that names no session and no document", kind: "comment.created", payload: `{"issue_key":"INFRA-1"}`, rests: true},
		{name: "a comment with an empty session and an empty document", kind: "comment.created", payload: `{"issue_key":"INFRA-1","direct_session_id":"","artifact_id":""}`, rests: true},
		{name: "a comment on another issue", kind: "comment.created", payload: `{"issue_key":"INFRA-2"}`},
		{name: "a comment that names no issue", kind: "comment.created", payload: `{"direct_session_id":null,"artifact_id":null}`},
		{name: "a comment to a session", kind: "comment.created", payload: `{"issue_key":"INFRA-1","direct_session_id":"ses-target"}`},
		{name: "a comment on a document", kind: "comment.created", payload: `{"issue_key":"INFRA-1","artifact_id":"plan"}`},
		{name: "a comment whose session is no text", kind: "comment.created", payload: `{"issue_key":"INFRA-1","direct_session_id":{"id":"ses-target"}}`},
		{name: "a comment whose document is no text", kind: "comment.created", payload: `{"issue_key":"INFRA-1","artifact_id":7}`},
		{name: "a plan", kind: "plan.recorded", payload: comment},
		{name: "another change of an issue", kind: "issue.stopped", payload: comment},
		{name: "an unknown event", kind: "comment.unknown", payload: comment},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var payload map[string]json.RawMessage
			if err := json.Unmarshal([]byte(test.payload), &payload); err != nil {
				t.Fatal(err)
			}
			if got := DispatchEventRestsOnIssue(test.kind, "INFRA-1", payload); got != test.rests {
				t.Errorf("%s with %s rests on INFRA-1 = %t, want %t", test.kind, test.payload, got, test.rests)
			}
		})
	}
}

func TestAPayloadWithoutItsReplyParentKeepsEverythingElse(t *testing.T) {
	t.Parallel()
	const (
		messageBlock = `{"node":"message/parent#b1","block_id":"b1","text":"The parent's block","removed":true,"deleted_by":{"kind":"user","id":"parent-author"},"quote":"block","occurrence":0}`
		commentBlock = `{"node":"comment/parent#b1","ref":"dispatch://INFRA-1/comment/parent#b1","block_id":"b1","text":"The comment's block","removed":false}`
		author       = `{"kind":"session","id":"ses-author"}`
	)
	for _, test := range []struct{ name, stored, want string }{
		{
			name: "an event",
			stored: `{"seq":41,"type":"message.created","payload":{"id":"reply","in_reply_to":"parent","author":` + author + `,"reply_body":"The parent's words","reply_block":null,` +
				`"body":"Answers <parent> & more","zone":1.50},"at":"2026-10-26T04:00:00Z"}`,
			want: `{"seq":41,"type":"message.created","payload":{"id":"reply","in_reply_to":null,"author":` + author + `,"reply_block":null,` +
				`"body":"Answers <parent> & more","zone":1.50},"at":"2026-10-26T04:00:00Z"}`,
		},
		{
			name: "an event to one session",
			stored: `{"delivery":{"session_id":"ses-target","reason":"message"},"event":{"type":"message.created","payload":{"reply_body":"The parent's words","body":"An answer",` +
				`"in_reply_to":"parent","id":"reply"},"seq":41}}`,
			want: `{"delivery":{"session_id":"ses-target","reason":"message"},"event":{"type":"message.created","payload":{"body":"An answer",` +
				`"in_reply_to":null,"id":"reply"},"seq":41}}`,
		},
		{
			name:   "a block of the message that it answers, with who deleted that",
			stored: `{"payload":{"reply_block":` + messageBlock + `,"in_reply_to":"parent","body":"An answer"},"type":"message.created"}`,
			want:   `{"payload":{"reply_block":null,"in_reply_to":null,"body":"An answer"},"type":"message.created"}`,
		},
		{
			name:   "a block that cannot be read",
			stored: `{"payload":{"reply_block":"The parent's words","in_reply_to":"parent","body":"An answer"},"type":"message.created"}`,
			want:   `{"payload":{"reply_block":null,"in_reply_to":null,"body":"An answer"},"type":"message.created"}`,
		},
		{
			name:   "a block of a comment (control)",
			stored: `{"payload":{"reply_block":` + commentBlock + `,"in_reply_to":"parent","body":"An answer"},"type":"message.created"}`,
			want:   `{"payload":{"reply_block":` + commentBlock + `,"in_reply_to":null,"body":"An answer"},"type":"message.created"}`,
		},
		{
			name:   "an event that answers nothing (control)",
			stored: `{ "payload": {"in_reply_to": null, "reply_block": ` + messageBlock + `, "body": "No answer"}, "type": "message.created" }`,
			want:   `{ "payload": {"in_reply_to": null, "reply_block": ` + messageBlock + `, "body": "No answer"}, "type": "message.created" }`,
		},
		{
			name:   "an event of an issue (control)",
			stored: `{ "payload": {"key": "INFRA-1", "title": "Work"}, "type": "issue.updated" }`,
			want:   `{ "payload": {"key": "INFRA-1", "title": "Work"}, "type": "issue.updated" }`,
		},
		{name: "no payload (control)"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if got, err := WithoutReplyParent(test.stored); err != nil || got != test.want {
				t.Errorf("the payload without its parent is\n%s\n%v\nwant\n%s", got, err, test.want)
			}
		})
	}
	for _, unread := range []string{`{"payload":`, `{"type":"message.created"}`, `{"delivery":{},"event":"none"}`} {
		if got, err := WithoutReplyParent(unread); err == nil {
			t.Errorf("the payload %s that cannot be read came back as %q, want an error", unread, got)
		}
	}
}
