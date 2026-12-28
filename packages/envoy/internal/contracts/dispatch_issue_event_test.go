package contracts

import (
	"encoding/json"
	"slices"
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

// TestACutKindIsNamedToAFullMemberForItsPublicItems: a full member, for whom sees("") holds, is told of the kinds whose
// items in the projects that they see pass the cap. The counts reach nobody whose event is projected.
func TestACutKindIsNamedToAFullMemberForItsPublicItems(t *testing.T) {
	t.Parallel()
	const cut = `{"id":"1","references_changed_truncated":true,"references_changed_truncated_kinds":["issue","ask"],` +
		`"references_changed_truncated_projects":{"issue":{"PUB":60,"LATER":41},"ask":{"PUB":101}}}`
	const nothing, both = `{"id":"1"}`, `{"id":"1","references_changed_truncated":true,"references_changed_truncated_kinds":["issue","ask"]}`
	const asks = `{"id":"1","references_changed_truncated":true,"references_changed_truncated_kinds":["ask"]}`
	for name, reader := range map[string]struct {
		sees []string
		want string
	}{
		"a full member who sees both projects": {[]string{"", "PUB", "LATER"}, both},
		"a full member who lost one":           {[]string{"", "PUB"}, asks},
		"a full member who sees neither":       {[]string{""}, nothing},
		"a limited member who sees both":       {[]string{"PUB", "LATER"}, nothing},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var payload map[string]json.RawMessage
			if err := json.Unmarshal([]byte(cut), &payload); err != nil {
				t.Fatal(err)
			}
			projected, err := ProjectableDispatchEvent("comment.created").Apply(json.RawMessage(cut), payload, "PUB",
				func(project string) bool { return slices.Contains(reader.sees, project) }, nil, nil)
			if err != nil || string(projected) != reader.want {
				t.Errorf("the event is replaced by %q (%v), want %q", projected, err, reader.want)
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
			projected, err := ProjectableDispatchEvent("comment.created").Apply(json.RawMessage(cut), payload, "PUB",
				func(string) bool { return true }, reader.seesEverything, nil)
			if err != nil || string(projected) != reader.want {
				t.Errorf("the event is replaced by %q (%v), want %q", projected, err, reader.want)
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
