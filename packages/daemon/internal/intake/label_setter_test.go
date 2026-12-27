package intake

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func logEvent(seq int, typ, kind string, payload string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":"LEGION-755","seq":%d,"type":%q,"actor":{"kind":%q,"id":"%s-1"},"notify":true,"created_at":"2026-10-14T17:00:%02dZ","payload":%s}`,
		seq, seq, typ, kind, kind, seq, payload))
}

func payloadlessLogEvent(seq int, typ string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":"LEGION-755","seq":%d,"type":%q,"actor":{"kind":"user","id":"user-1"},"notify":true,"created_at":"2026-10-14T17:00:%02dZ"}`,
		seq, seq, typ, seq))
}

func issueLogEvent(seq int, typ, kind string, labels ...string) json.RawMessage {
	quoted := make([]string, len(labels))
	for i, label := range labels {
		quoted[i] = fmt.Sprintf("%q", label)
	}
	return logEvent(seq, typ, kind, fmt.Sprintf(`{"key":"LEGION-755","status":"triage","title":"Queue a person's handover","labels":[%s]}`, strings.Join(quoted, ",")))
}

func TestLabelSetterIsTheActorOfTheEventThatAddedTheLabel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		events []json.RawMessage
		want   string
	}{
		{
			name:   "created with the label by a person",
			events: []json.RawMessage{issueLogEvent(1, "issue.created", "user", "legion")},
			want:   "user",
		},
		{
			name: "created unlabelled, then labelled by a session",
			events: []json.RawMessage{
				issueLogEvent(1, "issue.created", "user"),
				issueLogEvent(2, "issue.updated", "session", "legion"),
			},
			want: "session",
		},
		{
			name: "labelled by a person, removed, labelled again by a session",
			events: []json.RawMessage{
				issueLogEvent(1, "issue.created", "user", "legion"),
				issueLogEvent(2, "issue.updated", "user"),
				issueLogEvent(3, "issue.updated", "session", "legion"),
			},
			want: "session",
		},
		{
			name: "labelled by a person, removed, by a session, removed, by a person again",
			events: []json.RawMessage{
				issueLogEvent(1, "issue.created", "user", "legion"),
				issueLogEvent(2, "issue.updated", "user"),
				issueLogEvent(3, "issue.updated", "session", "legion"),
				issueLogEvent(4, "issue.updated", "session"),
				issueLogEvent(5, "issue.updated", "user", "legion"),
			},
			want: "user",
		},
		{
			name: "the label spelled Legion counts",
			events: []json.RawMessage{
				issueLogEvent(1, "issue.created", "user"),
				issueLogEvent(2, "issue.updated", "session", "bug", "Legion"),
			},
			want: "session",
		},
		{
			name: "a person's comment between a session's label and the person's unrelated label counts for nothing",
			events: []json.RawMessage{
				issueLogEvent(1, "issue.created", "session"),
				issueLogEvent(2, "issue.updated", "session", "legion"),
				logEvent(3, "comment.created", "user", `{"id":"c-1","body":"Looks right."}`),
				issueLogEvent(4, "issue.updated", "user", "legion", "docs"),
			},
			want: "session",
		},
		{
			name: "a session's edit that keeps a person's label leaves the person the setter",
			events: []json.RawMessage{
				issueLogEvent(1, "issue.created", "user", "legion"),
				issueLogEvent(2, "issue.updated", "session", "legion"),
			},
			want: "user",
		},
		{
			name: "an issue.closed carrying the label moves nothing",
			events: []json.RawMessage{
				issueLogEvent(1, "issue.created", "session"),
				logEvent(2, "issue.closed", "user", `{"key":"LEGION-755","status":"done","labels":["legion"]}`),
			},
			want: "",
		},
		{
			name: "no event added the label",
			events: []json.RawMessage{
				issueLogEvent(1, "issue.created", "user"),
				issueLogEvent(2, "issue.updated", "user", "bug"),
			},
			want: "",
		},
		{
			name:   "a payload with no labels field is unlabelled",
			events: []json.RawMessage{logEvent(1, "issue.created", "user", `{"key":"LEGION-755","status":"triage"}`)},
			want:   "",
		},
		{name: "an empty log", events: nil, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _, err := LabelSetter(tc.events)
			if err != nil {
				t.Fatalf("LabelSetter: %v", err)
			}
			if got != tc.want {
				t.Fatalf("LabelSetter = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLabelSetterSaysWhetherTheDaemonWroteTodoSinceTheLabelWasSet(t *testing.T) {
	t.Parallel()
	person := dispatch.Actor{Kind: "user", ID: "user-1"}
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession("LEGION-755")}
	event := func(seq int, actor dispatch.Actor, status string, labels ...string) json.RawMessage {
		payload, err := json.Marshal(map[string]any{"key": "LEGION-755", "status": status, "labels": labels})
		if err != nil {
			t.Fatal(err)
		}
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"issue_key":"LEGION-755","seq":%d,"type":"issue.updated","actor":{"kind":%q,"id":%q},"payload":%s}`,
			seq, seq, actor.Kind, actor.ID, payload))
	}
	for _, tc := range []struct {
		name   string
		events []json.RawMessage
		want   bool
	}{
		{
			name:   "labelled in triage and never moved",
			events: []json.RawMessage{event(2, person, "triage", "legion")},
		},
		{
			name:   "the daemon's todo after the label",
			events: []json.RawMessage{event(2, person, "triage", "legion"), event(3, daemon, "todo", "legion")},
			want:   true,
		},
		{
			name:   "the daemon's todo, then the person's triage and their edit that keeps the label",
			events: []json.RawMessage{event(2, person, "triage", "legion"), event(3, daemon, "todo", "legion"), event(4, person, "triage", "legion"), event(5, person, "triage", "legion", "docs")},
			want:   true,
		},
		{
			name:   "the daemon's todo, then the label taken off and set again",
			events: []json.RawMessage{event(2, person, "triage", "legion"), event(3, daemon, "todo", "legion"), event(4, person, "triage", "legion"), event(5, person, "triage"), event(6, person, "triage", "legion")},
		},
		{
			name:   "labelled in backlog, then moved to triage by the person",
			events: []json.RawMessage{event(2, person, "backlog", "legion"), event(3, person, "triage", "legion")},
		},
		{
			name:   "the person's own todo after the label",
			events: []json.RawMessage{event(2, person, "triage", "legion"), event(3, person, "todo", "legion"), event(4, person, "triage", "legion")},
		},
		{
			name:   "another project's daemon's todo after the label",
			events: []json.RawMessage{event(2, person, "triage", "legion"), event(3, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession("OTHER-1")}, "todo", "legion")},
		},
		{
			name:   "another session's todo after the label",
			events: []json.RawMessage{event(2, person, "triage", "legion"), event(3, dispatch.Actor{Kind: "session", ID: "ses-1"}, "todo", "legion"), event(4, person, "triage", "legion")},
		},
		{
			name:   "the daemon's move to another status after the label",
			events: []json.RawMessage{event(2, person, "triage", "legion"), event(3, daemon, "backlog", "legion")},
		},
		{
			name:   "the daemon's todo, then the person's backlog and their triage",
			events: []json.RawMessage{event(2, person, "triage", "legion"), event(3, daemon, "todo", "legion"), event(4, person, "backlog", "legion"), event(5, person, "triage", "legion")},
		},
		{
			name: "the daemon's todo, then the person's done and the issue reopened in triage",
			events: []json.RawMessage{event(2, person, "triage", "legion"), event(3, daemon, "todo", "legion"),
				logEvent(4, "issue.closed", "user", `{"key":"LEGION-755","status":"done","labels":["legion"]}`), event(5, person, "triage", "legion")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setter, got, err := LabelSetter(tc.events)
			if err != nil {
				t.Fatalf("LabelSetter: %v", err)
			}
			if setter != "user" || got != tc.want {
				t.Fatalf("LabelSetter = %q, %v; want the person who set the label and %v", setter, got, tc.want)
			}
		})
	}
}

func TestLabelSetterPassesOverDeletedPostsAndCorrections(t *testing.T) {
	t.Parallel()
	const deleted = `"deleted_at":"2026-10-14T17:30:00Z","deleted_by":{"kind":"user","id":"user-1"}`
	posts := func(seq int) []json.RawMessage {
		return []json.RawMessage{
			logEvent(seq, "comment.created", "user", `{"id":"c-1","issue_key":"LEGION-755",`+deleted+`}`),
			logEvent(seq+1, "message.created", "user", `{"id":"m-1","issue_key":"LEGION-755",`+deleted+`}`),
			logEvent(seq+2, "comment.edited", "user", `{"id":"c-2","issue_key":"LEGION-755","body":"Looks right now.","edited_at":"2026-10-14T17:30:00Z"}`),
			logEvent(seq+3, "comment.deleted", "user", `{"id":"c-1","issue_key":"LEGION-755","body":"",`+deleted+`}`),
			logEvent(seq+4, "message.edited", "user", `{"id":"m-2","issue_key":"LEGION-755","body":"Still green.","edited_at":"2026-10-14T17:30:00Z"}`),
			logEvent(seq+5, "message.deleted", "user", `{"id":"m-1","issue_key":"LEGION-755","body":"",`+deleted+`}`),
		}
	}
	created := issueLogEvent(1, "issue.created", "user")
	labelled := issueLogEvent(8, "issue.updated", "session", "legion")
	kept := issueLogEvent(15, "issue.updated", "user", "legion", "docs")
	bare, _, err := LabelSetter([]json.RawMessage{created, labelled, kept})
	if err != nil || bare != "session" {
		t.Fatalf("LabelSetter of the issue's own events = %q, %v; want the session that labelled it", bare, err)
	}
	withPosts := slices.Concat([]json.RawMessage{created}, posts(2), []json.RawMessage{labelled}, posts(9), []json.RawMessage{kept})
	got, _, err := LabelSetter(withPosts)
	if err != nil {
		t.Fatalf("LabelSetter of the log with the deleted posts and corrections: %v", err)
	}
	if got != bare {
		t.Fatalf("LabelSetter of the log with the deleted posts and corrections = %q, want %q, as without them", got, bare)
	}
}

func TestWalkIssueEventsPassesOverADeletedPostsEventsWithNoError(t *testing.T) {
	t.Parallel()
	const deleted = `"deleted_at":"2026-10-14T17:30:00Z","deleted_by":{"kind":"user","id":"user-1"}`
	events := []json.RawMessage{
		issueLogEvent(1, "issue.created", "user"),
		logEvent(2, "message.created", "user", `{"id":"m-1","issue_key":"LEGION-755",`+deleted+`}`),
		logEvent(3, "comment.created", "user", `{"id":"c-1","issue_key":"LEGION-755",`+deleted+`}`),
		logEvent(4, "message.deleted", "user", `{"id":"m-1","issue_key":"LEGION-755","body":"",`+deleted+`}`),
		logEvent(5, "message.edited", "user", `{"id":"m-2","issue_key":"LEGION-755","body":"Still green.","edited_at":"2026-10-14T17:30:00Z"}`),
		issueLogEvent(6, "issue.updated", "session", "legion"),
	}
	var given []int64
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			t.Fatalf("walkIssueEvents over a log holding a deleted post's events: %v", err)
		}
		given = append(given, event.Seq)
	}
	if !slices.Equal(given, []int64{1, 6}) {
		t.Fatalf("walkIssueEvents gave the events at %v, want the issue's own, at 1 and 6", given)
	}
}

func TestLabelSetterRefusesAnEventItCannotDecode(t *testing.T) {
	t.Parallel()
	const want = "decode Dispatch issue payload of event 2 of 2"
	_, _, err := LabelSetter([]json.RawMessage{issueLogEvent(1, "issue.created", "user", "legion"), payloadlessLogEvent(2, "issue.updated")})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("LabelSetter error = %v, want one containing %q", err, want)
	}
}
