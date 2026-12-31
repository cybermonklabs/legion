package intake

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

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

func TestHandoverHistoryKeepsAnInheritedStopUntilThePersonsTodo(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		issueLogEvent(1, "issue.created", "user", "legion"),
		logEvent(2, StopReachedEventType, "user", `{"key":"LEGION-755","by":"OTHER-1","by_seq":5,"cause":"backlog"}`),
		logEvent(3, "issue.updated", "session", `{"key":"LEGION-755","status":"todo","labels":["legion"]}`),
		logEvent(4, "issue.updated", "user", `{"key":"LEGION-755","status":"in_progress","labels":["legion"]}`),
		logEvent(5, "issue.updated", "user", `{"key":"LEGION-755","status":"todo","labels":["legion"]}`),
	}
	for _, tc := range []struct{ through, want int64 }{{1, 0}, {2, 2}, {3, 2}, {5, 0}} {
		if got, err := HandoverStopSequence(events, tc.through); err != nil || got != tc.want {
			t.Errorf("hold at revision %d = %d, %v, want %d", tc.through, got, err, tc.want)
		}
	}
}
