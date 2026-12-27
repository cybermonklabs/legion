package intake

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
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

func TestWalkIssueEventsGivesEachIssueEventAndPassesOverTheRest(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		issueLogEvent(1, "issue.created", "user"),
		logEvent(2, "comment.created", "user", `{"id":"c-1","body":"Looks right."}`),
		issueLogEvent(3, "issue.updated", "session", "legion"),
		logEvent(4, "issue.claimed", "session", `{"session":"session-4"}`),
		logEvent(5, "issue.closed", "user", `{"key":"LEGION-755","status":"done","labels":["legion"]}`),
	}
	var got []issueEvent
	for event, err := range walkIssueEvents(events) {
		if err != nil {
			t.Fatalf("walkIssueEvents: %v", err)
		}
		got = append(got, event)
	}
	want := []issueEvent{
		{Seq: 1, Type: "issue.created", ActorKind: "user", Status: "triage", Labels: []string{}},
		{Seq: 3, Type: "issue.updated", ActorKind: "session", Status: "triage", Labels: []string{"legion"}},
		{Seq: 5, Type: "issue.closed", ActorKind: "user", Status: "done", Labels: []string{"legion"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("walkIssueEvents gave %#v, want %#v", got, want)
	}

	stopped := []json.RawMessage{issueLogEvent(1, "issue.created", "user"), json.RawMessage(`{not json`)}
	for event, err := range walkIssueEvents(stopped) {
		if err != nil {
			t.Fatalf("a walk stopped at its first event decoded the next: %v", err)
		}
		if event.Seq == 1 {
			break
		}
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

func TestWalkIssueEventsRefusesAnEventItCannotDecode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		bad  json.RawMessage
		want string
	}{
		{name: "an event that is not JSON", bad: json.RawMessage(`{not json`), want: "decode Dispatch event 2 of 3"},
		{name: "an issue event whose payload is a string", bad: logEvent(2, "issue.updated", "user", `"a string"`), want: "decode Dispatch issue payload of event 2 of 3"},
		{name: "an issue event with no payload", bad: payloadlessLogEvent(2, "issue.updated"), want: "decode Dispatch issue payload of event 2 of 3"},
		{name: "an issue event whose payload is null", bad: logEvent(2, "issue.updated", "user", `null`), want: "decode Dispatch issue payload of event 2 of 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := []json.RawMessage{issueLogEvent(1, "issue.created", "user"), tc.bad, issueLogEvent(3, "issue.updated", "user", "legion")}
			var given []int64
			var walkErr error
			for event, err := range walkIssueEvents(events) {
				if err != nil {
					walkErr = err
					continue
				}
				given = append(given, event.Seq)
			}
			if walkErr == nil || !strings.Contains(walkErr.Error(), tc.want) {
				t.Fatalf("walkIssueEvents error = %v, want one containing %q", walkErr, tc.want)
			}
			if !reflect.DeepEqual(given, []int64{1}) {
				t.Fatalf("walkIssueEvents gave the events at %v, want only the one before the error, at 1", given)
			}
		})
	}
}
