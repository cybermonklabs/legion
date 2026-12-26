package contracts_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestNoticeNamingNamesADispatchPostOnlyByAWholeReference(t *testing.T) {
	event := func(kind, issue, id, project, slug string) contracts.Envelope {
		payload, err := json.Marshal(map[string]any{"type": kind, "issue_key": issue, "payload": map[string]string{"id": id, "project_key": project, "artifact_slug": slug}})
		if err != nil {
			t.Fatal(err)
		}
		return contracts.Envelope{Source: "dispatch", PayloadSummary: "a quoted body", Payload: string(payload)}
	}
	post := func(kind, id, issue, project, slug string) contracts.NoticeNaming {
		return contracts.NoticeNaming{Form: contracts.NoticeNamingDispatchPost, PostKind: kind, PostID: id, IssueKey: issue, ProjectKey: project, ArtifactSlug: slug}
	}
	only := contracts.NoticeNaming{Form: contracts.NoticeNamingDispatchEvent}
	fits := strings.Repeat("a", 75)
	for _, tc := range []struct {
		name string
		item contracts.Envelope
		want contracts.NoticeNaming
	}{
		{"a comment on an issue, before its document", event("comment.created", "DSP-1", "c-1", "DSP", "design"), post("comment", "c-1", "DSP-1", "", "")},
		{"a suggestion on a project document", event("suggestion.created", "", "c-1", "DSP", "design"), post("comment", "c-1", "", "DSP", "design")},
		{"a message on an issue", event("message.answered", "DSP-1", "m-1", "", ""), post("message", "m-1", "DSP-1", "", "")},
		{"a message on a document", event("message.created", "", "m-1", "DSP", "design"), only},
		{"another event", event("ask.opened", "DSP-1", "a-1", "", ""), only},
		{"a longer type word", event("suggestion_extra.created", "DSP-1", "c-1", "", ""), only},
		{"no post id", event("comment.created", "DSP-1", "", "", ""), only},
		{"no payload", contracts.Envelope{Source: "dispatch", PayloadSummary: "a quoted body"}, only},
		{"a reference of 160 runes", event("comment.created", "DSP-123456", fits, "", ""), post("comment", fits, "DSP-123456", "", "")},
		{"a reference of 161 runes", event("comment.created", "DSP-1234567", fits, "", ""), only},
		{"a session's first line", contracts.Envelope{Source: "agent", PayloadSummary: "\n \tfirst\r\nsecond"}, contracts.NoticeNaming{Form: contracts.NoticeNamingSummary, Summary: "first\r"}},
		{"an empty summary", contracts.Envelope{Source: "agent", PayloadSummary: " "}, contracts.NoticeNaming{Form: contracts.NoticeNamingSummary}},
	} {
		got := contracts.NoticeNamingOf(tc.item)
		if got != tc.want {
			t.Errorf("%s: named %+v, want %+v", tc.name, got, tc.want)
		}
		if err := got.Validate(tc.item.Source); err != nil {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	for _, bad := range []struct {
		source string
		naming contracts.NoticeNaming
	}{
		{"dispatch", contracts.NoticeNaming{Form: contracts.NoticeNamingSummary, Summary: "a quoted body"}},
		{"agent", only},
		{"agent", contracts.NoticeNaming{Form: contracts.NoticeNamingSummary, Summary: "two\nlines"}},
		{"dispatch", post("comment", "c-1", "DSP-1", "DSP", "design")},
		{"dispatch", post("message", "m-1", "", "DSP", "design")},
		{"agent", contracts.NoticeNaming{}},
	} {
		if bad.naming.Validate(bad.source) == nil {
			t.Errorf("%+v from %q was accepted", bad.naming, bad.source)
		}
	}
}
