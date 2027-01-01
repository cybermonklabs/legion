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

func TestHandoverHistoryRequiresConfirmationOfTheCurrentStop(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		logEvent(1, "issue.created", "user", `{"key":"LEGION-755","status":"in_progress","labels":["legion"]}`),
		logEvent(2, "issue.updated", "user", `{"key":"LEGION-755","status":"backlog","labels":["legion"]}`),
		logEvent(3, "issue.updated", "session", `{"key":"LEGION-755","status":"todo","labels":["legion"]}`),
		logEvent(4, "issue.updated", "user", `{"key":"LEGION-755","status":"todo","labels":[]}`),
		logEvent(5, "issue.updated", "user", `{"key":"LEGION-755","status":"todo","labels":["legion"]}`),
		logEvent(6, "issue.updated", "session", `{"key":"LEGION-755","status":"todo","labels":["legion"],"todo_after_stop":4}`),
		logEvent(7, "issue.updated", "user", `{"key":"LEGION-755","status":"todo","labels":["legion"],"todo_after_stop":2}`),
		logEvent(8, "issue.updated", "user", `{"key":"LEGION-755","status":"todo","labels":["legion"],"todo_after_stop":4}`),
	}
	for _, tc := range []struct{ through, want int64 }{{5, 4}, {6, 4}, {7, 4}, {8, 0}} {
		if got, err := HandoverStopSequence(events, tc.through); err != nil || got != tc.want {
			t.Errorf("hold at revision %d = %d, %v, want %d", tc.through, got, err, tc.want)
		}
	}
}

func TestHandoverHistoryDoesNotResumeARootFromAnUnlabelledTodo(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		logEvent(1, "issue.created", "user", `{"key":"LEGION-755","status":"todo","labels":["legion"]}`),
		logEvent(2, "issue.updated", "user", `{"key":"LEGION-755","status":"todo","labels":["inventory"]}`),
		logEvent(3, "issue.updated", "user", `{"key":"LEGION-755","status":"backlog","labels":["inventory"]}`),
		logEvent(4, "issue.updated", "user", `{"key":"LEGION-755","status":"todo","labels":["inventory"]}`),
		logEvent(5, "issue.updated", "user", `{"key":"LEGION-755","status":"todo","labels":["legion"]}`),
		logEvent(6, "issue.updated", "user", `{"key":"LEGION-755","status":"todo","labels":["legion"],"todo_after_stop":2}`),
	}
	for _, tc := range []struct{ through, want int64 }{{4, 2}, {5, 2}, {6, 0}} {
		if got, err := HandoverStopSequence(events, tc.through); err != nil || got != tc.want {
			t.Errorf("hold at revision %d = %d, %v, want %d", tc.through, got, err, tc.want)
		}
	}
}

func TestHandoverHistoryChecksIssuePayloadsOnlyThroughItsRead(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		issueLogEvent(1, "issue.created", "user", "legion"),
		logEvent(2, StopReachedEventType, "user", `{"key":"LEGION-755","by":"OTHER-1","by_seq":5,"cause":"backlog"}`),
		logEvent(3, "issue.updated", "user", `null`),
	}
	if got, err := HandoverStopSequence(events, 2); err != nil || got != 2 {
		t.Fatalf("hold at revision 2 = %d, %v, want the stop at 2", got, err)
	}
	if _, err := HandoverStopSequence(events, 3); err == nil {
		t.Fatal("the history accepted a null issue payload at the captured revision")
	}
}

func TestHandoverHistoryIgnoresAnInvalidTimestampAfterItsRead(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		logEvent(1, StopReachedEventType, "user", `{"key":"LEGION-755","by":"OTHER-1","by_seq":5,"cause":"backlog"}`),
		json.RawMessage(`{"seq":2,"type":"issue.updated","created_at":"invalid","payload":{}}`),
	}
	if got, err := HandoverStopSequence(events, 1); err != nil || got != 1 {
		t.Errorf("hold at revision 1 = %d, %v, want the stop at 1", got, err)
	}
	if _, err := HandoverStopSequence(events, 2); err == nil {
		t.Error("history accepted an invalid timestamp at the captured revision")
	}
}

func TestArtifactReviewIgnoresAnInvalidTimestampAfterItsRead(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		logEvent(1, "artifact.approved", "user", `{"artifact_id":"spec","version":1,"kind":"person"}`),
		logEvent(2, "comment.created", "user", `{"body":"later"}`),
		json.RawMessage(`{"seq":3,"type":"artifact.approved","created_at":"invalid","payload":{}}`),
	}
	got, later, err := LatestArtifactReviewThrough("LEGION", "LEGION-755", "spec", events, 1)
	if err != nil || !got.PersonApproval() || got.Mark.Seq != 1 || len(later) != 0 {
		t.Errorf("review at revision 1 = %+v with %d later events, %v, want the person approval at 1 alone", got, len(later), err)
	}
	if _, _, err := LatestArtifactReviewThrough("LEGION", "LEGION-755", "spec", events, 3); err == nil {
		t.Error("review history accepted an invalid timestamp at the captured revision")
	}
}

func TestCapturedHistoryUsesTheCanonicalEventSequence(t *testing.T) {
	t.Parallel()
	approval := logEvent(7, "artifact.approved", "user", `{"artifact_id":"spec","version":1,"kind":"person"}`)
	approval = json.RawMessage(strings.Replace(string(approval), `"seq":7`, `"seq":7,"SEQ":70`, 1))
	stop := logEvent(8, StopReachedEventType, "user", `{"key":"LEGION-755","by":"OTHER-1","by_seq":5,"cause":"backlog"}`)
	stop = json.RawMessage(strings.Replace(string(stop), `"seq":8`, `"seq":8,"SEQ":80`, 1))
	future := json.RawMessage(`{"seq":10,"SEQ":9,"type":"issue.updated","created_at":"invalid","payload":{}}`)
	events := []json.RawMessage{approval, stop, future}
	if got, err := HandoverStopSequence(events, 9); err != nil || got != 8 {
		t.Errorf("stop at issue revision 9 = %d, %v, want the original stop at 8", got, err)
	}
	got, later, err := LatestArtifactReviewThrough("LEGION", "LEGION-755", "spec", events, 9)
	if err != nil || !got.PersonApproval() || got.Mark.Seq != 7 || len(later) != 1 {
		t.Errorf("review at revision 9 = %+v with %d later events, %v, want the approval at 7 and stop at 8", got, len(later), err)
	}
	if stopped, err := StopNoticeBetween(events, 7, 9); err != nil || !stopped {
		t.Errorf("stop after 7 through 9 = %t, %v, want the notice at 8", stopped, err)
	}
	if _, err := NewestStatusChange(events, 10); err == nil {
		t.Error("the status history accepted the invalid timestamp once its event was in range")
	}
	if changed, err := NewestStatusChange(events, 9); err != nil || changed != nil {
		t.Errorf("status change through 9 = %+v, %v, want none", changed, err)
	}
}

func TestHandoverHistoryRejectsTheInvalidProjectOfAnInRangeComment(t *testing.T) {
	t.Parallel()
	approval := logEvent(1, "artifact.approved", "user", `{"artifact_id":"spec","version":1,"kind":"person"}`)
	comment := logEvent(2, "comment.created", "user", `{"body":"later"}`)
	comment = json.RawMessage(`{"project":17,` + string(comment[1:]))
	events := []json.RawMessage{approval, comment}
	if _, err := HandoverStopSequence(events, 2); err == nil {
		t.Error("the stop scan accepted a comment with an invalid project")
	}
	if _, _, err := LatestArtifactReviewThrough("LEGION", "LEGION-755", "spec", events, 2); err == nil {
		t.Error("the approval scan accepted a comment with an invalid project")
	}
	if got, _, err := LatestArtifactReviewThrough("LEGION", "LEGION-755", "spec", events, 1); err != nil || !got.PersonApproval() {
		t.Errorf("the approval scan through 1 returned approval=%t, error=%v", got.PersonApproval(), err)
	}
}

func TestArtifactReviewRefusesAContradictoryProject(t *testing.T) {
	t.Parallel()
	approved := logEvent(1, "artifact.approved", "user", `{"artifact_id":"spec","version":1,"kind":"person"}`)
	withProject := func(project string) json.RawMessage {
		return json.RawMessage(`{"project":"` + project + `",` + string(approved[1:]))
	}
	matching := []json.RawMessage{withProject("LEGION")}
	if got, _, err := LatestArtifactReviewThrough("LEGION", "LEGION-755", "spec", matching, 1); err != nil || !got.PersonApproval() {
		t.Errorf("matching project gave %+v, %v, want the person approval", got, err)
	}
	conflicting := []json.RawMessage{withProject("OTHER")}
	if got, _, err := LatestArtifactReviewThrough("LEGION", "LEGION-755", "spec", conflicting, 1); err == nil || got.PersonApproval() {
		t.Errorf("contradictory project gave %+v, %v, want a refused read", got, err)
	}
}

func TestArtifactReviewUsesTheCanonicalProjectMember(t *testing.T) {
	t.Parallel()
	approved := logEvent(1, "artifact.approved", "user", `{"artifact_id":"spec","version":1,"kind":"person"}`)
	for _, tc := range []struct {
		name, members string
		want          bool
	}{
		{name: "true omission", want: true},
		{name: "canonical match with differently cased member", members: `"project":"LEGION","PROJECT":"OTHER",`, want: true},
		{name: "canonical match with malformed differently cased member", members: `"project":"LEGION","PROJECT":17,`, want: true},
		{name: "canonical omission with malformed differently cased member", members: `"PROJECT":17,`, want: true},
		{name: "contradiction followed by differently cased member", members: `"project":"OTHER","PROJECT":"LEGION",`},
		{name: "duplicate canonical member", members: `"project":"LEGION","project":"LEGION",`},
		{name: "null canonical member", members: `"project":null,`},
		{name: "empty canonical member", members: `"project":"",`},
		{name: "wrong type in canonical member", members: `"project":17,`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := json.RawMessage(`{` + tc.members + string(approved[1:]))
			got, _, err := LatestArtifactReviewThrough("LEGION", "LEGION-755", "spec", []json.RawMessage{raw}, 1)
			if (err == nil) != tc.want || got.PersonApproval() != tc.want {
				t.Errorf("review gave approval=%t, error=%v, want approval=%t", got.PersonApproval(), err, tc.want)
			}
		})
	}
}

func TestHandoverHistoryAllowsTheFirstParkedToParkedMove(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		issueLogEvent(1, "issue.created", "user", "legion"),
		logEvent(2, "issue.updated", "user", `{"key":"LEGION-755","status":"backlog","labels":["legion"]}`),
		logEvent(3, "issue.updated", "user", `{"key":"LEGION-755","status":"in_progress","labels":["legion"]}`),
		logEvent(4, "issue.updated", "user", `{"key":"LEGION-755","status":"icebox","labels":["legion"]}`),
	}
	for _, tc := range []struct{ through, want int64 }{{2, 0}, {4, 4}} {
		if got, err := HandoverStopSequence(events, tc.through); err != nil || got != tc.want {
			t.Errorf("hold at revision %d = %d, %v, want %d", tc.through, got, err, tc.want)
		}
	}
}
