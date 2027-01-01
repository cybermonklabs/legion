package intake

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func dispatchEventJSON(t *testing.T, eventType string, actor, payload map[string]any) []byte {
	t.Helper()
	event, err := json.Marshal(map[string]any{
		"id": 40, "issue_key": "LEGION-7", "seq": 12, "type": eventType, "notify": true,
		"created_at": "2026-10-25T12:00:00Z", "actor": actor, "payload": payload,
	})
	if err != nil {
		t.Fatalf("encode the event: %v", err)
	}
	return event
}

func decodeEvent(t *testing.T, eventType string, actor, payload map[string]any) decodedMessage {
	t.Helper()
	event := dispatchEventJSON(t, eventType, actor, payload)
	decoded, err := decodeMessage("notifications.dispatch.issue.LEGION-7."+eventType, "LEGION", envelopeJSON(t, "dispatch-40", "dispatch", string(event)), nil)
	if err != nil {
		t.Fatalf("decode %s: %v, want no poison", eventType, err)
	}
	return decoded
}

var askEventMark = record.EventMark{Seq: 12, At: time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)}

func TestACallbackReplyDecodesAsTheReplyItIs(t *testing.T) {
	t.Parallel()
	architect := map[string]any{"kind": "session", "id": "session-architect"}
	for _, eventType := range []string{"comment.created", "comment.answered"} {
		decoded := decodeEvent(t, eventType, architect, map[string]any{"id": "comment-1", "ask_id": "ask-approval", "ask_state": "open", "ask_waiting_on": "human"})
		want := DispatchAskReply{Key: "LEGION-7", Ask: "ask-approval", WaitingOn: "human",
			Actor: dispatch.Actor{Kind: "session", ID: "session-architect"}, Mark: askEventMark, Comment: "comment-1"}
		if !reflect.DeepEqual(decoded.Fact, want) {
			t.Fatalf("%s decoded to %#v, want %#v", eventType, decoded.Fact, want)
		}
		closed := decodeEvent(t, eventType, architect, map[string]any{"id": "comment-3", "ask_id": "ask-approval", "ask_state": "answered"})
		if want.WaitingOn, want.Comment = "", "comment-3"; !reflect.DeepEqual(closed.Fact, want) || len(closed.Unread) != 0 {
			t.Fatalf("%s on a closed ask decoded to %#v, unread %q; want %#v", eventType, closed.Fact, closed.Unread, want)
		}
		if plain := decodeEvent(t, eventType, architect, map[string]any{"id": "comment-2"}); plain.Fact != nil {
			t.Fatalf("%s on no ask decoded to %#v, want no fact", eventType, plain.Fact)
		}
	}
}

func TestTheAnswerLoopsOwnReplyIsNoFact(t *testing.T) {
	t.Parallel()
	tester := map[string]any{"kind": "session", "id": "ses_tester"}
	for _, eventType := range []string{"comment.created", "comment.answered"} {
		for _, turn := range []string{"human", "agent"} {
			answer := decodeEvent(t, eventType, tester, map[string]any{"id": "comment-1", "ask_id": "ask-q", "ask_state": "open",
				"ask_waiting_on": turn, "body": "Because B.\n\n" + AnswerMarker + "dispatch:comment-9 -->"})
			if answer.Fact != nil || len(answer.Unread) != 0 {
				t.Fatalf("%s carrying the loop's marker on the %s's turn decoded to %#v, unread %q; want no fact",
					eventType, turn, answer.Fact, answer.Unread)
			}
			reply := decodeEvent(t, eventType, tester, map[string]any{"id": "comment-1", "ask_id": "ask-q", "ask_state": "open",
				"ask_waiting_on": turn, "body": "Because B."})
			want := DispatchAskReply{Key: "LEGION-7", Ask: "ask-q", WaitingOn: turn,
				Actor: dispatch.Actor{Kind: "session", ID: "ses_tester"}, Mark: askEventMark, Comment: "comment-1"}
			if !reflect.DeepEqual(reply.Fact, want) {
				t.Fatalf("%s without the marker on the %s's turn decoded to %#v, want %#v", eventType, turn, reply.Fact, want)
			}
		}
	}
}

func TestAPersonsReplyHoldingTheLoopsMarkerIsTheirReply(t *testing.T) {
	t.Parallel()
	person := map[string]any{"kind": "user", "id": "alice"}
	tester := map[string]any{"kind": "session", "id": "ses_tester"}
	body := "Go ahead. You wrote:\n> Because B.\n> " + AnswerMarker + "dispatch:comment-9 -->"
	decoders := map[string]func(*testing.T, string, map[string]any, map[string]any) decodedMessage{
		"the live stream": decodeEvent, "the event log": decodeLoggedEvent,
	}
	for from, decode := range decoders {
		for _, eventType := range []string{"comment.created", "comment.answered"} {
			payload := map[string]any{"id": "comment-5", "ask_id": "ask-q", "ask_state": "open", "ask_waiting_on": "agent", "body": body}
			reply := decode(t, eventType, person, payload)
			want := DispatchAskReply{Key: "LEGION-7", Ask: "ask-q", WaitingOn: "agent",
				Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: askEventMark, Comment: "comment-5"}
			if !reflect.DeepEqual(reply.Fact, want) || len(reply.Unread) != 0 {
				t.Errorf("from %s, a person's %s holding the loop's marker decoded to %#v, unread %q; want %#v",
					from, eventType, reply.Fact, reply.Unread, want)
			}
			if own := decode(t, eventType, tester, payload); own.Fact != nil || len(own.Unread) != 0 {
				t.Errorf("from %s, a session's %s holding the loop's marker decoded to %#v, unread %q; want no fact",
					from, eventType, own.Fact, own.Unread)
			}
		}
	}
}

func decodeLoggedEvent(t *testing.T, eventType string, actor, payload map[string]any) decodedMessage {
	t.Helper()
	fact, unread, err := DecodeDispatchEvent("LEGION", "LEGION-7", dispatchEventJSON(t, eventType, actor, payload))
	if err != nil {
		t.Fatalf("decode %s from the event log: %v, want no refusal", eventType, err)
	}
	return decodedMessage{Fact: fact, Unread: unread}
}

func TestADeletedReplyDecodesAsItsReplyAndACorrectionAsNoFact(t *testing.T) {
	t.Parallel()
	person := map[string]any{"kind": "user", "id": "alice"}
	deletedAt, deletedBy := "2026-10-25T12:05:00Z", map[string]any{"kind": "user", "id": "alice"}
	decoders := map[string]func(*testing.T, string, map[string]any, map[string]any) decodedMessage{
		"the live stream": decodeEvent, "the event log": decodeLoggedEvent,
	}
	for from, decode := range decoders {
		masked := decode(t, "comment.created", person, map[string]any{
			"id": "comment-1", "ask_id": "ask-approval", "ask_state": "open", "ask_waiting_on": "agent",
			"thread_root_id": "comment-root", "deleted_at": deletedAt, "deleted_by": deletedBy,
		})
		want := DispatchAskReply{Key: "LEGION-7", Ask: "ask-approval", WaitingOn: "agent",
			Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: askEventMark, Comment: "comment-1"}
		if !reflect.DeepEqual(masked.Fact, want) || len(masked.Unread) != 0 {
			t.Fatalf("a deleted reply's comment.created from %s decoded to %#v, unread %q; want %#v",
				from, masked.Fact, masked.Unread, want)
		}
		for _, correction := range []struct {
			eventType string
			payload   map[string]any
		}{
			{"comment.edited", map[string]any{"id": "comment-1", "ask_id": "ask-approval", "body": "Approve it after the rollback note.",
				"edited_at": deletedAt, "thread_root_id": "comment-root"}},
			{"comment.deleted", map[string]any{"id": "comment-1", "ask_id": "ask-approval", "body": "",
				"deleted_at": deletedAt, "deleted_by": deletedBy, "thread_root_id": "comment-root"}},
			{"message.edited", map[string]any{"id": "message-1", "body": "The staging run is green again.", "edited_at": deletedAt}},
			{"message.deleted", map[string]any{"id": "message-1", "body": "", "deleted_at": deletedAt, "deleted_by": deletedBy}},
			{"message.created", map[string]any{"id": "message-1", "deleted_at": deletedAt, "deleted_by": deletedBy}},
		} {
			if decoded := decode(t, correction.eventType, person, correction.payload); decoded.Fact != nil || len(decoded.Unread) != 0 {
				t.Fatalf("%s from %s decoded to %#v, unread %q; want no fact", correction.eventType, from, decoded.Fact, decoded.Unread)
			}
		}
	}
}

func TestARestoredAskEventIsNobodysAct(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		eventType string
		actor     map[string]any
		payload   map[string]any
		act       Fact
		restored  Fact
	}{
		{name: "an answer", eventType: "ask.answered", actor: map[string]any{"kind": "user", "id": "alice"},
			payload:  map[string]any{"id": "ask-question", "kind": "question", "state": "answered"},
			act:      DispatchAskClosed{Key: "LEGION-7", Ask: "ask-question", Kind: "question", State: "answered", Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: askEventMark},
			restored: DispatchAskRestored{Key: "LEGION-7", Ask: "ask-question", Kind: "question", Mark: askEventMark}},
		{name: "a question opened", eventType: "ask.opened", actor: map[string]any{"kind": "session", "id": "session-architect"},
			payload:  map[string]any{"id": "ask-question", "kind": "question", "author": map[string]any{"kind": "session", "id": "session-architect"}},
			act:      DispatchAskOpened{Key: "LEGION-7", Ask: "ask-question", Kind: "question", AuthorSession: "session-architect", Mark: askEventMark},
			restored: DispatchAskRestored{Key: "LEGION-7", Ask: "ask-question", Kind: "question", Open: true, Mark: askEventMark}},
	} {
		for _, restored := range []bool{false, true} {
			name, want := tc.name, tc.act
			payload := map[string]any{}
			for key, value := range tc.payload {
				payload[key] = value
			}
			if restored {
				name, want = name+", restored by settlement", tc.restored
				payload["restored"] = true
			}
			t.Run(name, func(t *testing.T) {
				if decoded := decodeEvent(t, tc.eventType, tc.actor, payload); !reflect.DeepEqual(decoded.Fact, want) {
					t.Fatalf("%s decoded to %#v, want %#v", name, decoded.Fact, want)
				}
			})
		}
	}
}

func TestADispatchAskHandedBackIsAHumanTurnReplyFromItsActor(t *testing.T) {
	t.Parallel()
	decoded := decodeEvent(t, "ask.handed_back", map[string]any{"kind": "session", "id": "session-architect"},
		map[string]any{"id": "ask-approval", "kind": "approval", "state": "open"})
	want := DispatchAskReply{Key: "LEGION-7", Ask: "ask-approval", Kind: "approval", WaitingOn: "human",
		Actor: dispatch.Actor{Kind: "session", ID: "session-architect"}, Mark: askEventMark}
	if !reflect.DeepEqual(decoded.Fact, want) {
		t.Fatalf("decoded ask.handed_back = %#v, want %#v", decoded.Fact, want)
	}
}

func TestAnApprovalRequestsEventsCarryItsDocument(t *testing.T) {
	t.Parallel()
	person := map[string]any{"kind": "user", "id": "alice"}
	approval := map[string]any{"artifact_id": "artifact-7", "version": 3, "requested_version": 3}
	for _, tc := range []struct {
		eventType string
		want      Fact
	}{
		{eventType: "ask.opened", want: DispatchAskOpened{Key: "LEGION-7", Ask: "ask-approval", Kind: "approval", Artifact: "artifact-7", Mark: askEventMark}},
		{eventType: "ask.answered", want: DispatchAskClosed{Key: "LEGION-7", Ask: "ask-approval", Kind: "approval", Artifact: "artifact-7", State: "answered",
			Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: askEventMark}},
		{eventType: "ask.handed_back", want: DispatchAskReply{Key: "LEGION-7", Ask: "ask-approval", Kind: "approval", Artifact: "artifact-7", WaitingOn: "human",
			Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: askEventMark}},
	} {
		decoded := decodeEvent(t, tc.eventType, person, map[string]any{"id": "ask-approval", "kind": "approval", "approval": approval})
		if !reflect.DeepEqual(decoded.Fact, tc.want) {
			t.Fatalf("%s decoded to %#v, want %#v", tc.eventType, decoded.Fact, tc.want)
		}
	}
	question := decodeEvent(t, "ask.opened", person, map[string]any{"id": "ask-q", "kind": "question", "approval": approval})
	if opened, ok := question.Fact.(DispatchAskOpened); !ok || opened.Artifact != "" {
		t.Fatalf("a question's opening decoded to %#v, want no document", question.Fact)
	}
}

func TestAnEditThatMovesAnApprovalRequestDecodesAsItsMove(t *testing.T) {
	t.Parallel()
	person := map[string]any{"kind": "user", "id": "alice"}
	moved := decodeEvent(t, "ask.edited", person, map[string]any{"id": "ask-approval", "kind": "approval", "quiet": true,
		"approval": map[string]any{"artifact_id": "artifact-7", "version": 4, "requested_version": 3}})
	if want := (DispatchApprovalMoved{Key: "LEGION-7", Ask: "ask-approval", Artifact: "artifact-7", Mark: askEventMark}); !reflect.DeepEqual(moved.Fact, want) {
		t.Fatalf("a moving edit decoded to %#v, want %#v", moved.Fact, want)
	}
	for name, payload := range map[string]map[string]any{
		"a request at its handed version": {"id": "ask-approval", "kind": "approval", "approval": map[string]any{"artifact_id": "artifact-7", "version": 4, "requested_version": 4}},
		"a question":                      {"id": "ask-q", "kind": "question"},
	} {
		if decoded := decodeEvent(t, "ask.edited", person, payload); decoded.Fact != nil {
			t.Fatalf("an edit of %s decoded to %#v, want no fact", name, decoded.Fact)
		}
	}
	for name, approval := range map[string]map[string]any{
		"no requested_version": {"artifact_id": "artifact-7", "version": 4},
		"no version":           {"artifact_id": "artifact-7", "requested_version": 3},
	} {
		decoded := decodeEvent(t, "ask.edited", person, map[string]any{"id": "ask-approval", "kind": "approval", "approval": approval})
		if decoded.Fact != nil || len(decoded.Unread) != 1 {
			t.Fatalf("an edit with %s decoded to %#v, unread %q; want no fact and the gap reported", name, decoded.Fact, decoded.Unread)
		}
	}
}

func TestAnAskOpenedByASessionWithNoIDIsStillAnOpening(t *testing.T) {
	t.Parallel()
	decoded := decodeEvent(t, "ask.opened", map[string]any{"kind": "user", "id": "alice"}, map[string]any{"id": "ask-q", "kind": "question",
		"author": map[string]any{"kind": "session"}})
	if want := (DispatchAskOpened{Key: "LEGION-7", Ask: "ask-q", Kind: "question", Mark: askEventMark}); !reflect.DeepEqual(decoded.Fact, want) || len(decoded.Unread) != 1 {
		t.Fatalf("an opening by a session with no id decoded to %#v, unread %q; want %#v and the author reported", decoded.Fact, decoded.Unread, want)
	}
}

func TestATakenBackAnswersOpeningIsTheAsksOpeningByItsAuthor(t *testing.T) {
	t.Parallel()
	decoded := decodeEvent(t, "ask.opened", map[string]any{"kind": "user", "id": "alice"}, map[string]any{"id": "ask-q", "kind": "question",
		"author":           map[string]any{"kind": "session", "id": "session-architect"},
		"withdrawn_answer": map[string]any{"user": "alice", "at": "2027-01-01T16:00:00Z", "selected": []string{"East"}, "text": "East first."}})
	answerAt := time.Date(2027, 1, 1, 16, 0, 0, 0, time.UTC)
	want := DispatchAskOpened{Key: "LEGION-7", Ask: "ask-q", Kind: "question", AuthorSession: "session-architect",
		Mark: askEventMark, WithdrawnAnswerAt: &answerAt}
	if !reflect.DeepEqual(decoded.Fact, want) || len(decoded.Unread) != 0 {
		t.Fatalf("a taken-back answer's opening decoded to %#v, unread %q; want %#v", decoded.Fact, decoded.Unread, want)
	}
}

func TestAnUnknownAskKindDecodesWithNoKindAndIsReported(t *testing.T) {
	t.Parallel()
	person := map[string]any{"kind": "user", "id": "alice"}
	for _, tc := range []struct {
		eventType string
		payload   map[string]any
		want      Fact
	}{
		{eventType: "ask.opened", payload: map[string]any{"id": "ask-old", "kind": "action"},
			want: DispatchAskOpened{Key: "LEGION-7", Ask: "ask-old", Mark: askEventMark}},
		{eventType: "ask.answered", payload: map[string]any{"id": "ask-old", "kind": "action"},
			want: DispatchAskClosed{Key: "LEGION-7", Ask: "ask-old", State: "answered", Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: askEventMark}},
		{eventType: "ask.handed_back", payload: map[string]any{"id": "ask-old", "kind": "action"},
			want: DispatchAskReply{Key: "LEGION-7", Ask: "ask-old", WaitingOn: "human", Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: askEventMark}},
	} {
		t.Run(tc.eventType, func(t *testing.T) {
			decoded := decodeEvent(t, tc.eventType, person, tc.payload)
			if !reflect.DeepEqual(decoded.Fact, tc.want) {
				t.Fatalf("%s with kind action decoded to %#v, want %#v", tc.eventType, decoded.Fact, tc.want)
			}
			if len(decoded.Unread) != 1 || !strings.Contains(decoded.Unread[0], `"action"`) {
				t.Fatalf("%s with kind action reported %q, want the kind named as unread", tc.eventType, decoded.Unread)
			}
		})
	}
}

const declineDispatchWords = "The person chose not to answer this question. " +
	"Decide the next step without an answer. " +
	"Do not ask this question again unless the facts change. " +
	"Write in your work what you assumed."

func TestADeclinedResolutionDecodesAsADecline(t *testing.T) {
	t.Parallel()
	person := map[string]any{"kind": "user", "id": "alice"}
	closed := func(decline *record.AskDecline) Fact {
		return DispatchAskClosed{Key: "LEGION-7", Ask: "ask-q", Kind: "question", State: "resolved", Decline: decline,
			Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: askEventMark}
	}
	for _, tc := range []struct {
		name       string
		resolution map[string]any
		want       Fact
	}{
		{name: "a decline with the person's note",
			resolution: map[string]any{"kind": "declined", "reason": "The vendor owns that date; I do not.", "dispatch_words": declineDispatchWords},
			want:       closed(&record.AskDecline{Note: "The vendor owns that date; I do not.", Words: declineDispatchWords})},
		{name: "a decline the person wrote no note with",
			resolution: map[string]any{"kind": "declined", "reason": "", "dispatch_words": declineDispatchWords},
			want:       closed(&record.AskDecline{Words: declineDispatchWords})},
		{name: "a resolution kind this daemon does not know",
			resolution: map[string]any{"kind": "withdrawn", "reason": "the asker took it back"},
			want:       closed(nil)},
		{name: "a close with no resolution at all", resolution: nil, want: closed(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]any{"id": "ask-q", "kind": "question", "state": "resolved"}
			if tc.resolution != nil {
				payload["resolution"] = tc.resolution
			}
			decoded := decodeEvent(t, "ask.resolved", person, payload)
			if !reflect.DeepEqual(decoded.Fact, tc.want) {
				t.Fatalf("%s decoded to %#v, want %#v", tc.name, decoded.Fact, tc.want)
			}
			if len(decoded.Unread) != 0 {
				t.Fatalf("%s reported %q, want nothing unread: a resolution the daemon does not act on is no defect", tc.name, decoded.Unread)
			}
		})
	}
}

func TestAQuietResolutionDecodesAsNoFact(t *testing.T) {
	t.Parallel()
	person := map[string]any{"kind": "user", "id": "alice"}
	payload := func(quiet bool) map[string]any {
		resolved := map[string]any{"id": "ask-q", "kind": "question", "state": "resolved", "thread_logins": []any{},
			"resolution": map[string]any{"kind": "document_deleted", "reason": "Withdrawn by the delete of design.md."}}
		if quiet {
			resolved["quiet"] = true
		}
		return resolved
	}
	if decoded := decodeEvent(t, "ask.resolved", person, payload(true)); decoded.Fact != nil || len(decoded.Unread) != 0 {
		t.Fatalf("a quiet ask.resolved decoded to %#v, unread %q; want no fact and nothing unread", decoded.Fact, decoded.Unread)
	}
	want := DispatchAskClosed{Key: "LEGION-7", Ask: "ask-q", Kind: "question", State: "resolved",
		Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Mark: askEventMark}
	if decoded := decodeEvent(t, "ask.resolved", person, payload(false)); !reflect.DeepEqual(decoded.Fact, want) {
		t.Fatalf("an ask.resolved not marked quiet decoded to %#v, want %#v", decoded.Fact, want)
	}
}

func TestADispatchIssueEventCarriesItsClaimHolder(t *testing.T) {
	t.Parallel()
	original := string(capturedIssueUpdatedEnvelope(t))
	anchor := `\"resolved_repo\":\"sjawhar/legion\"`
	if !strings.Contains(original, anchor) || strings.Contains(original, `\"claim\"`) {
		t.Fatal("captured issue.updated fixture has no resolved_repo to place a claim beside, or already has a claim")
	}
	for _, tc := range []struct {
		name   string
		claim  string
		holder string
		known  bool
		unread bool
	}{
		{name: "a person's claim", claim: `,\"claim\":{\"actor\":{\"kind\":\"user\",\"id\":\"alice\"},\"at\":\"2026-09-23T00:46:36Z\"}`, holder: "user:alice", known: true},
		{name: "no claim", claim: `,\"claim\":null`, known: true},
		{name: "an event from before claims"},
		{name: "a claim naming no actor", claim: `,\"claim\":{\"actor\":{\"kind\":\"user\",\"id\":\"\"}}`, unread: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", []byte(strings.Replace(original, anchor, anchor+tc.claim, 1)), nil)
			if err != nil {
				t.Fatalf("decode: %v, want no poison", err)
			}
			issue := decoded.Fact.(DispatchIssue)
			if issue.ClaimedBy != tc.holder || issue.ClaimKnown != tc.known || (len(decoded.Unread) != 0) != tc.unread {
				t.Fatalf("claim = %q known %t unread %q, want %q known %t unread %t", issue.ClaimedBy, issue.ClaimKnown, decoded.Unread, tc.holder, tc.known, tc.unread)
			}
		})
	}
}

func TestAnUnreadableClaimOrTurnIsNoFact(t *testing.T) {
	t.Parallel()
	person := map[string]any{"kind": "user", "id": "alice"}
	for _, tc := range []struct {
		name      string
		eventType string
		payload   map[string]any
	}{
		{name: "a claim with no claim", eventType: "issue.claimed", payload: map[string]any{"key": "LEGION-7", "claim": nil}},
		{name: "a claim naming no actor", eventType: "issue.claimed", payload: map[string]any{"key": "LEGION-7", "claim": map[string]any{"actor": map[string]any{"kind": "user"}}}},
		{name: "a release with no claim field", eventType: "issue.released", payload: map[string]any{"key": "LEGION-7"}},
		{name: "a reply on no turn", eventType: "comment.created", payload: map[string]any{"ask_id": "ask-q", "ask_waiting_on": "someone"}},
		{name: "a reply on an open ask with no turn", eventType: "comment.created", payload: map[string]any{"ask_id": "ask-q", "ask_state": "open"}},
		{name: "a reply on a closed ask with a turn", eventType: "comment.created", payload: map[string]any{"ask_id": "ask-q", "ask_state": "answered", "ask_waiting_on": "human"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded := decodeEvent(t, tc.eventType, person, tc.payload)
			if decoded.Fact != nil || len(decoded.Unread) == 0 && tc.eventType != "issue.released" {
				t.Fatalf("decoded %#v, unread %q; want no fact and the field reported", decoded.Fact, decoded.Unread)
			}
		})
	}
}
