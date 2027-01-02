package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

const deliveryFrameOther = "ses_that_another_reader_owns"

type deliveryFrame struct {
	kind, published, hidden string
	summary                 string
	byHolder                bool
}

func deliveryFrames() []deliveryFrame {
	const (
		holder   = `"HOLDER"`
		envelope = `"envelope-for-the-holder"`
		refusal  = `"session HOLDER (The holder) does not advertise btw"`
		failed   = `"the delivery failed"`
	)
	messageReceipt := func(session, title, outcome string) string {
		return `{"message_id":"m1","attempt":1,"delivery":"btw","session_id":` + session + `,"target":"role:reviewer","title":` + title + `,` + outcome + `}`
	}
	commentReceipt := func(session, outcome string) string {
		return `{"comment_id":"c1","ask_id":null,"target":"role:reviewer","attempt":1,"delivery":"btw","session_id":` + session + `,"reply_id":null,` + outcome + `}`
	}
	attempt := func(post, session, envelope, state, failures string) string {
		return `{` + post + `,"target":"role:reviewer","attempt":1,"session_id":` + session + `,"envelope_id":` + envelope + `,"state":"` + state + `",` + failures + `}`
	}
	comment := func(mentioned, deliveries string) string {
		return `{"id":"c1","body":"Readable","mentions":[{"target":"role:reviewer","delivery":"btw","session_id":` + mentioned + `},` +
			`{"target":"session:named-in-the-text","delivery":"btw","session_id":"named-in-the-text"}],"deliveries":[` + deliveries + `]}`
	}
	const (
		ofComment, ofMessage = `"comment_id":"c1"`, `"message_id":"m1"`
		person               = `{"kind":"user","id":"alice"}`
	)
	cases := []deliveryFrame{
		{kind: "message.delivery", published: messageReceipt(holder, `"The holder"`, `"state":"sent"`), hidden: messageReceipt(`""`, `""`, `"state":"sent"`)},
		{kind: "message.delivery", published: messageReceipt(holder, `"The holder"`, `"state":"failed","error":`+refusal),
			hidden: messageReceipt(`""`, `""`, `"state":"failed","error":`+failed)},
		{kind: "comment.delivery", published: commentReceipt(holder, `"state":"sent"`), hidden: commentReceipt(`null`, `"state":"sent"`)},
		{kind: "comment.delivery", published: commentReceipt(holder, `"state":"failed","error":`+refusal), hidden: commentReceipt(`null`, `"state":"failed","error":`+failed)},
		{kind: "comment.accepted", byHolder: true,
			published: `{"comment_id":"c1","attempt":1,"session_id":"HOLDER","accepted_as":"user_turn","target":"role:reviewer"}`,
			hidden:    `{"comment_id":"c1","attempt":1,"session_id":"","accepted_as":"user_turn","target":"role:reviewer"}`},
		{kind: "comment.withdrawn",
			published: `{"comment_id":"c1","attempt":1,"session_id":"HOLDER","target":"role:reviewer","turn_id":"turn-1"}`,
			hidden:    `{"comment_id":"c1","attempt":1,"session_id":"","target":"role:reviewer","turn_id":"turn-1"}`},
		{kind: "comment.written", byHolder: true,
			published: `{"comment_id":"c1","attempt":1,"session_id":"HOLDER","target":"role:reviewer","write_receipt":"written","write_receipt_at":"2026-11-10T09:40:00Z"}`,
			hidden:    `{"comment_id":"c1","attempt":1,"session_id":"","target":"role:reviewer","write_receipt":"written","write_receipt_at":"2026-11-10T09:40:00Z"}`},
		{kind: "message.accepted", byHolder: true,
			published: `{"message_id":"m1","attempt":1,"session_id":"HOLDER","accepted_as":"user_turn","target":"role:reviewer"}`,
			hidden:    `{"message_id":"m1","attempt":1,"session_id":"","accepted_as":"user_turn","target":"role:reviewer"}`},
		{kind: "message.withdrawn",
			published: `{"message_id":"m1","attempt":1,"session_id":"HOLDER","target":"role:reviewer","turn_id":"turn-1"}`,
			hidden:    `{"message_id":"m1","attempt":1,"session_id":"","target":"role:reviewer","turn_id":"turn-1"}`},
		{kind: "comment.created", summary: "Readable",
			published: `{"id":"c1","body":"Readable","suppressed_route":"role:reviewer","suppressed_route_session_id":"HOLDER"}`,
			hidden:    `{"id":"c1","body":"Readable","suppressed_route":"role:reviewer"}`},
		{kind: "comment.edited", summary: "Readable",
			published: `{"id":"c1","body":"Readable","suppressed_route":"session:HOLDER","suppressed_route_session_id":"HOLDER"}`,
			hidden:    `{"id":"c1","body":"Readable"}`},
		{kind: "subscription.remove_requested",
			published: `{"session_id":"HOLDER","by":` + person + `,"topics":[],"pending":true}`, hidden: `{"by":` + person + `,"topics":[],"pending":true}`},
		{kind: "subscription.removed", summary: "HOLDER",
			published: `{"session_id":"HOLDER","by":` + person + `,"topics":[],"request_event_id":1}`, hidden: `{"by":` + person + `,"topics":[],"request_event_id":1}`},
	}
	for _, kind := range []string{
		"comment.created", "comment.answered", "comment.edited", "comment.deleted", "comment.resolved", "comment.reopened", "comment.anchor_refreshed",
		"suggestion.accepted", "suggestion.rejected",
	} {
		cases = append(cases, deliveryFrame{kind: kind, summary: "Readable",
			published: comment(holder, attempt(ofComment, holder, envelope, "sent", `"error":null,"resolve_error":null`)+`,`+
				attempt(ofComment, holder, `null`, "failed", `"error":`+refusal+`,"resolve_error":`+refusal)),
			hidden: comment(`null`, attempt(ofComment, `null`, `null`, "sent", `"error":null,"resolve_error":null`)+`,`+
				attempt(ofComment, `null`, `null`, "failed", `"error":`+failed+`,"resolve_error":`+failed))})
	}
	for _, kind := range []string{"message.created", "message.answered", "message.edited", "message.deleted"} {
		cases = append(cases, deliveryFrame{kind: kind, summary: "Readable",
			published: `{"id":"m1","body":"Readable","deliveries":[` + attempt(ofMessage, holder, envelope, "sent", `"error":null`) + `,` + attempt(ofMessage, holder, `null`, "failed", `"error":`+refusal) + `]}`,
			hidden:    `{"id":"m1","body":"Readable","deliveries":[` + attempt(ofMessage, `""`, `null`, "sent", `"error":null`) + `,` + attempt(ofMessage, `""`, `null`, "failed", `"error":`+failed) + `]}`})
	}
	return cases
}

func (frame deliveryFrame) frameFor(t *testing.T, holder string) (string, dispatchActor, []byte) {
	t.Helper()
	named := strings.NewReplacer("HOLDER", holder)
	actor := actorNamed(t, payloadSession+" of ALPHA")
	if frame.byHolder {
		actor = actorNamed(t, holder+" of no project")
	}
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", frame.kind)
	data := withActor(t, dispatchEventFrame(t, "ALPHA", frame.kind, json.RawMessage(named.Replace(frame.published)), subject, ""), actor)
	var envelope contracts.Envelope
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	envelope.SourceSession = actor.ID
	envelope.PayloadSummary = contracts.DispatchPayloadSummary("ALPHA-1", frame.kind, named.Replace(frame.summary))
	return subject, actor, []byte(payloadJSON(t, envelope))
}

func TestAFrameNamesARecipientOnlyToThatSession(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{MachineID: "test-machine", Projects: []string{"ALPHA"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	inside := func(private ...string) func(string, []byte) frameVerdict {
		relays := &sessionRelays{sessions: rig.deps.sessions, private: listedCopy(private...)}
		return func(subject string, data []byte) frameVerdict {
			return relays.privateWithholds(payloadSession, bus.SessionMessage{Subject: subject, Data: data})
		}
	}
	for _, reader := range []struct {
		name    string
		hides   bool
		verdict func(string, []byte) frameVerdict
	}{
		{"nothing private", false, inside()},
		{"a private project", true, inside("PRIV")},
		{"an edge", true, func(subject string, data []byte) frameVerdict {
			return edgeFrameVerdict(nil, []string{"ALPHA"}, storedScope(payloadSession, subject, data))
		}},
	} {
		for _, frame := range deliveryFrames() {
			for _, holder := range []string{payloadSession, deliveryFrameOther} {
				t.Run(reader.name+"/"+frame.kind+"/"+holder, func(t *testing.T) {
					subject, actor, data := frame.frameFor(t, holder)
					verdict := reader.verdict(subject, data)
					if verdict.action != framePass {
						t.Fatalf("a readable event was withheld: %+v", verdict)
					}
					output := verdict.data(data)
					if !reader.hides || holder == payloadSession {
						if !bytes.Equal(output, data) {
							t.Fatalf("the frame changed:\n%s\nwant\n%s", output, data)
						}
						return
					}
					for _, secret := range []string{holder, "The holder", "envelope-for-the-holder"} {
						if bytes.Contains(output, []byte(secret)) {
							t.Errorf("the frame names %q: %s", secret, output)
						}
					}
					var envelope contracts.Envelope
					if err := json.Unmarshal(output, &envelope); err != nil {
						t.Fatal(err)
					}
					var event struct {
						Actor   any `json:"actor"`
						Payload any `json:"payload"`
					}
					if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil {
						t.Fatal(err)
					}
					var want any
					if err := json.Unmarshal([]byte(frame.hidden), &want); err != nil {
						t.Fatal(err)
					}
					by, source := actor.decoded(t), actor.ID
					if frame.byHolder {
						by, source = map[string]any{"kind": "system", "id": contracts.DispatchHiddenWorkflowActorID}, ""
					}
					if !reflect.DeepEqual(event.Payload, want) || !reflect.DeepEqual(event.Actor, any(by)) || envelope.SourceSession != source {
						t.Errorf("the frame holds %s from %q, want payload %s by %+v from %q", envelope.Payload, envelope.SourceSession, frame.hidden, by, source)
					}
				})
			}
		}
	}
}

func TestAnUnreadPrivateListGivesBackOnlyAFrameThatNamesAnotherSession(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{MachineID: "test-machine", Projects: []string{"ALPHA"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	relays := &sessionRelays{sessions: rig.deps.sessions, private: newPrivateProjects(nil, nil)}
	for _, frame := range deliveryFrames() {
		for holder, want := range map[string]frameAction{payloadSession: framePass, deliveryFrameOther: frameGiveBack} {
			subject, _, data := frame.frameFor(t, holder)
			if got := relays.privateWithholds(payloadSession, bus.SessionMessage{Subject: subject, Data: data}); got.action != want {
				t.Errorf("%s naming %s: action %d (%q), want %d", frame.kind, holder, got.action, got.reason, want)
			}
		}
	}
}
