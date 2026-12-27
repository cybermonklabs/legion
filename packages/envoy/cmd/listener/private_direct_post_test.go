package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/session"
)

type directPostChange func(event *model.Event, payload, delivery map[string]any)

func directPostFrame(t *testing.T, sessionID string, changes ...directPostChange) []byte {
	t.Helper()
	target := "session:" + sessionID
	payload := map[string]any{
		"id": commentID, "issue_key": nil, "artifact_id": nil, "artifact_name": "", "direct_session_id": sessionID,
		"broadcast_id": nil, "author": payloadPerson, "body": "Look at the build.", "body_truncated": false,
		"reply_to": nil, "answers": nil, "ask_id": nil, "thread_root_id": commentID, "created_at": payloadCreated,
		"edited_at": nil, "deleted_at": nil, "deleted_by": nil,
		"mentions":    []model.Mention{{Target: target, Delivery: "steer", SessionID: &sessionID}},
		"deliveries":  []model.CommentDelivery{{CommentID: commentID, Target: target, Attempt: 1, Delivery: "steer", SessionID: &sessionID, State: "sent"}},
		"reply_block": nil,
	}
	delivery := map[string]any{"attempt": 1, "mode": "steer", "comment_id": commentID, "target": target}
	event := model.Event{ID: 41, Seq: 7, Type: "comment.created", Actor: payloadPerson, Notify: true, CreatedAt: payloadCreated, Payload: payload}
	for _, change := range changes {
		change(&event, payload, delivery)
	}
	return edgeDispatchPayloadTo(t, sessionID, event, delivery, model.CommentMentionIdempotencyKey(commentID, target, "steer"), "")
}

func directPostSideQuestion(sessionID, id string, attempts []model.CommentDelivery) directPostChange {
	return func(event *model.Event, payload, delivery map[string]any) {
		event.Actor, event.Notify = payloadReviewer, false
		payload["id"], payload["thread_root_id"], delivery["comment_id"] = id, id, id
		payload["author"], payload["deliveries"] = payloadReviewer, attempts
		payload["mentions"] = []model.Mention{{Target: "session:" + sessionID, Delivery: "btw", SessionID: &sessionID}}
		delivery["mode"] = "btw"
	}
}

func TestAPrivateListenerPassesADirectPostToItsOwnSessionAlone(t *testing.T) {
	t.Parallel()
	const reader, other = "ses_infra", "ses_other"
	private := newPrivateProjects(nil, nil)
	private.view.Store(&privateProjectsView{projects: []string{"PRIV"}, readAt: private.now(), known: true})
	rig := newPrivateRig(t)
	if err := rig.deps.sessions.Put(reader, session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true}); err != nil {
		t.Fatal(err)
	}
	relays := &sessionRelays{sessions: rig.deps.sessions, private: private}
	own, target := contracts.LegacyAgentSubject(reader), "session:"+reader
	holder := reader
	set := func(name string, value any) directPostChange {
		return func(_ *model.Event, payload, _ map[string]any) { payload[name] = value }
	}
	pass, unread := framePasses(), frameDrops(withheldDispatchProjectUnread)

	frames := []struct {
		name   string
		change directPostChange
	}{
		{"a direct post", set("body", "Look at the build.")},
		{"a reply in its conversation", func(_ *model.Event, payload, _ map[string]any) {
			payload["reply_to"], payload["answers"], payload["thread_root_id"] = parentID, parentID, parentID
		}},
		{"a broadcast's copy", set("broadcast_id", broadcastID)},
		{"an Ask Rewrite side question", directPostSideQuestion(reader, commentID, []model.CommentDelivery{
			{CommentID: commentID, Target: target, Attempt: 1, Delivery: "btw", SessionID: &holder, State: "sent"}})},
		{"a Define side question", func(event *model.Event, payload, delivery map[string]any) {
			directPostSideQuestion(reader, definitionID, []model.CommentDelivery{})(event, payload, delivery)
			event.ID, event.Seq, event.CreatedAt = 0, 0, time.Time{}
		}},
		{"the attempt of a carried direct message", func(event *model.Event, payload, delivery map[string]any) {
			event.ID, event.Seq, event.Notify = 0, 0, false
			payload["deliveries"] = []model.CommentDelivery{
				{CommentID: commentID, Target: target, Attempt: 1, Delivery: "steer", SessionID: &holder, State: "failed"},
				{CommentID: commentID, Target: target, Attempt: 2, Delivery: "steer", SessionID: &holder, State: "pending"}}
			delivery["attempt"] = 2
		}},
	}
	refused := []struct {
		name, subject string
		change        directPostChange
	}{
		{"marked for another session", own, set("direct_session_id", other)},
		{"with a delivery part for another session", own, func(_ *model.Event, _, delivery map[string]any) { delivery["target"] = "session:" + other }},
		{"with a payload key no such frame has", own, set("thread_logins", []string{"alice"})},
		{"with an event key in its delivery part", own, func(_ *model.Event, _, delivery map[string]any) { delivery["event_key"] = "dispatch-41" }},
		{"on another session's subject", contracts.LegacyAgentSubject(other), set("body", "Look at the build.")},
		{"on a topic", "notifications.dispatch.document.INFRA.spec.comment.created", set("body", "Look at the build.")},
	}
	for _, frame := range frames {
		for _, subject := range []string{own, contracts.AgentSubject("INFRA", reader)} {
			if got := relays.privateWithholds(reader, bus.SessionMessage{Subject: subject, Data: directPostFrame(t, reader, frame.change)}); got != pass {
				t.Errorf("%s on %s: action %d (%q), want it passed", frame.name, subject, got.action, got.reason)
			}
		}
		for _, row := range refused {
			if got := relays.privateWithholds(reader, bus.SessionMessage{Subject: row.subject, Data: directPostFrame(t, reader, frame.change, row.change)}); got != unread {
				t.Errorf("%s, %s: action %d (%q), want it withheld as %q", frame.name, row.name, got.action, got.reason, unread.reason)
			}
		}
	}
}
