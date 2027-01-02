package contracts

import (
	"encoding/json"
	"fmt"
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
			name: "issue that a visible one stopped, with a cause that names a hidden one", kind: "issue.stopped",
			hidden:    `{"by":"PUB-2","by_seq":1,"cause":{"issue":"PRIV-1"},"reason":"PRIV-1 closed"}`,
			untouched: `{"by":"PUB-2","by_seq":1}`,
		},
		{
			name: "issue that a visible one stopped, with a cause that is a list", kind: "issue.stopped",
			hidden:    `{"by":"PUB-2","cause":[{"issue":"PRIV-1"}],"reason":"PRIV-1 closed"}`,
			untouched: `{"by":"PUB-2"}`,
		},
		{
			name: "agent failure of a task of a hidden issue", kind: "issue.role_failed",
			hidden:    `{"key":"PUB-1","kind":"process_lost","role":"planner","task":"@plan","task_issue":"PRIV-1","cause":"died","launch":1}`,
			untouched: `{"key":"PUB-1","kind":"process_lost","role":"planner","cause":"died","launch":1}`,
		},
		{
			name: "agent failure of a task whose key names a hidden issue", kind: "issue.role_failed",
			hidden:    `{"key":"PUB-1","kind":"process_lost","role":"implementer","task":"PRIV-1/workflow-md#produce@1","cause":"died","launch":1}`,
			untouched: `{"key":"PUB-1","kind":"process_lost","role":"implementer","cause":"died","launch":1}`,
		},
		{
			name: "agent failure of a task of a visible issue whose key names a hidden one", kind: "issue.role_failed",
			hidden:    `{"key":"PUB-1","kind":"process_lost","role":"implementer","task":"PUB-2/workflow-md#PRIV-1@1","task_issue":"PUB-2","launch":1}`,
			untouched: `{"key":"PUB-1","kind":"process_lost","role":"implementer","launch":1}`,
		},
		{
			name: "issue folded into a hidden one", kind: "issue.closed",
			hidden:    `{"key":"PUB-1","close":{"kind":"folded","folded_into":"PRIV-2","reason":"PRIV-2 has it"},"status":"done"}`,
			untouched: `{"key":"PUB-1","close":{"kind":"folded"},"status":"done"}`,
		},
		{
			name: "pull request that a hidden issue lost", kind: "issue.pull_request_attribution_changed",
			hidden:    `{"number":42,"from":"PRIV-1","to":"PUB-1","source":"title","reason":"PUB-1 mentioned in the title"}`,
			untouched: `{"number":42,"from":null,"to":"PUB-1","source":"title","reason":"PUB-1 mentioned in the title"}`,
		},
		{
			name: "pull request whose text names a third issue", kind: "issue.pull_request_attribution_changed",
			hidden:    `{"number":42,"from":null,"to":"PUB-1","source":"title","reason":"PRIV-1 mentioned in the title"}`,
			untouched: `{"number":42,"from":null,"to":"PUB-1","source":"title"}`,
		},
		{
			name: "pull request whose branch names a hidden issue", kind: "issue.pull_request_attribution_changed",
			hidden:    `{"number":42,"from":null,"to":"PUB-1","source":"branch","reason":"the head branch legion/priv-1-work"}`,
			untouched: `{"number":42,"from":null,"to":"PUB-1","source":"branch"}`,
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

// TestAQuoteWithNoListOfItsProjectsIsKeptInADirectPostAlone: the frame of a direct post carries no list of the quote's projects, and
// its reader may have the quote all the same. The quote of another comment without the list is cut for a reader who misses a project.
func TestAQuoteWithNoListOfItsProjectsIsKeptInADirectPostAlone(t *testing.T) {
	t.Parallel()
	const quoting = `{"id":"1","direct_session_id":%s,"reply_block":{"node":"comment/2#b2","block_id":"b2","text":%q,"removed":false}}`
	for name, row := range map[string]struct{ session, want string }{
		"a direct post":                         {`"ses_a"`, ""},
		"a comment of an issue":                 {`null`, fmt.Sprintf(quoting, `null`, "")},
		"a comment whose session is empty text": {`""`, fmt.Sprintf(quoting, `""`, "")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stored := fmt.Sprintf(quoting, row.session, "The quoted words")
			var payload map[string]json.RawMessage
			if err := json.Unmarshal([]byte(stored), &payload); err != nil {
				t.Fatal(err)
			}
			projected, err := ProjectableDispatchEvent("comment.created").Apply(json.RawMessage(stored), payload,
				func(string) bool { return true }, func() bool { return false }, func() bool { return false }, nil)
			if err != nil || string(projected) != row.want {
				t.Errorf("the event is replaced by %q (%v), want %q", projected, err, row.want)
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
