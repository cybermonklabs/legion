package main

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

const (
	payloadSession  = "ses_v"
	payloadPrivRole = "legion-priv-priv-1-tester"
	systemActorJSON = `{"kind":"system","id":"dispatch"}`
	messageID       = "5a660655-04ad-4ce0-8a9b-93dd03c412b7"
	parentID        = "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	broadcastID     = "2d1f0c0e-5b8a-4c1e-9e4b-3f2a1b0c9d8e"
	commentID       = "6f1c2a3b-4d5e-4f60-8a1b-2c3d4e5f6a7b"
	documentID      = "6c1f3a52-0000-4000-8000-000000000001"
)

var (
	payloadPerson  = model.Actor{Kind: "user", ID: "alice"}
	payloadCreated = time.Date(2026, 11, 23, 20, 0, 0, 0, time.UTC)
)

func payloadJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func issueEvent(project, typ string, payload any) model.Event {
	key := project + "-1"
	return model.Event{ID: 41, IssueKey: &key, Project: project, Seq: 7, Type: typ, Actor: payloadPerson,
		Notify: true, CreatedAt: payloadCreated, Payload: payload}
}

func documentEvent(project, typ string, payload any) model.Event {
	artifact := documentID
	return model.Event{ID: 42, ArtifactID: &artifact, Project: project, Seq: 3, Type: typ, Actor: payloadPerson,
		Notify: true, CreatedAt: payloadCreated, Payload: payload}
}

func apiEvent(issue, typ string, payload any) model.Event {
	if issue == "" {
		return model.Event{Type: typ, Actor: payloadPerson, Payload: payload}
	}
	return model.Event{IssueKey: &issue, Type: typ, Actor: payloadPerson, Payload: payload}
}

func message(issue, body, target string) model.MessageEventPayload {
	stored := model.Message{ID: messageID, Author: payloadPerson, Body: body, Target: &target,
		CreatedAt: payloadCreated, Deliveries: []model.MessageDelivery{}}
	if issue != "" {
		stored.IssueKey = &issue
	}
	return model.MessageEventPayload{Message: stored}
}

func comment(issue, body string) model.CommentEventPayload {
	stored := model.Comment{ID: commentID, Author: payloadPerson, Body: body, CreatedAt: payloadCreated,
		Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{}}
	if issue != "" {
		stored.IssueKey = &issue
	} else {
		artifact := documentID
		stored.ArtifactID = &artifact
	}
	return model.CommentEventPayload{Comment: stored, ArtifactName: "spec"}
}

func routed(t *testing.T, event model.Event, destination, dedupeKey string) []byte {
	t.Helper()
	item := contracts.Envelope{
		EventID: "dispatch-41", Source: "dispatch", SourceEventID: "41", Topic: destination,
		DedupeKey: "dispatch-41", IssuedAt: payloadCreated.UnixMilli(), PayloadSummary: event.Type,
		Payload: payloadJSON(t, struct {
			model.Event
			Quiet bool `json:"quiet"`
		}{Event: event}),
		TraceID: "dispatch-41",
	}
	if dedupeKey != "" {
		item.DedupeKey = dedupeKey
	}
	return []byte(payloadJSON(t, item))
}

func sent(t *testing.T, event model.Event, delivery map[string]any, key, role string) []byte {
	t.Helper()
	return edgeDispatchPayloadTo(t, payloadSession, event, delivery, key, role)
}

func edgeDispatchPayloadTo(t *testing.T, session string, event model.Event, delivery map[string]any, key, role string) []byte {
	t.Helper()
	frame := payloadJSON(t, struct {
		Event    model.Event `json:"event"`
		Delivery any         `json:"delivery"`
	}{event, delivery})
	item := contracts.AgentSendEnvelope(session, key, contracts.Message{Source: "dispatch", Text: "approved, go ahead", Payload: &frame})
	item.Role = role
	return []byte(payloadJSON(t, item))
}

func withPayload(t *testing.T, frame []byte, payload string) []byte {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(frame, &item); err != nil {
		t.Fatal(err)
	}
	item.Payload = payload
	return []byte(payloadJSON(t, item))
}

func withTopic(t *testing.T, frame []byte, topic string) []byte {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(frame, &item); err != nil {
		t.Fatal(err)
	}
	item.Topic = topic
	return []byte(payloadJSON(t, item))
}

func TestTheEdgeRequiresEachProjectOfAnUndeliveredEvent(t *testing.T) {
	t.Parallel()
	subject := contracts.DispatchIssueSubject("PRIV", "PRIV-1", model.RoleUndeliveredEventType)
	for name, row := range map[string]struct {
		event, projects []string
		want            frameVerdict
	}{
		"only the notice's own":        {[]string{"OTHER", "PRIV"}, []string{"PRIV"}, frameDrops(withheldProjectNotHeld)},
		"both":                         {[]string{"OTHER", "PRIV"}, []string{"PRIV", "OTHER"}, framePasses()},
		"an event of the notice's own": {[]string{"PRIV"}, []string{"PRIV"}, framePasses()},
		"a condition of no project":    {[]string{"", "PRIV"}, []string{"PRIV"}, frameDrops(withheldProjectNotHeld)},
		"no projects told":             {nil, []string{"PRIV"}, framePasses()},
	} {
		data := routed(t, issueEvent("PRIV", model.RoleUndeliveredEventType, model.RoleUndeliveredEventPayload{EventID: 7, EventProjects: row.event}), subject, "")
		if got := edgeFrameVerdict(nil, row.projects, storedScope(payloadSession, subject, data)); got != row.want {
			t.Errorf("%s: verdict %+v, want %+v", name, got, row.want)
		}
	}
}

func TestTheEdgeRequiresBothProjectsOfAChildEvent(t *testing.T) {
	t.Parallel()
	for kind, field := range map[string]string{
		"child.status": "child_key", "child.added": "child_key", "child.removed": "child_key",
		"result.recorded": "issue", "result.retracted": "issue",
	} {
		t.Run(kind, func(t *testing.T) {
			subject := contracts.DispatchIssueSubject("PRIV", "PRIV-1", kind)
			for _, row := range []struct {
				name, second string
				projects     []string
				want         frameVerdict
			}{
				{"only the event's own", "OTHER-2", []string{"PRIV"}, frameDrops(withheldProjectNotHeld)},
				{"both", "OTHER-2", []string{"PRIV", "OTHER"}, framePasses()},
				{"same project", "PRIV-2", []string{"PRIV"}, framePasses()},
				{"unreadable second", "not-an-issue", []string{"PRIV", "OTHER"}, frameDrops(withheldDispatchProjectUnread)},
			} {
				payload := map[string]string{field: row.second}
				if kind == "child.status" {
					payload["from"], payload["to"] = "todo", "in_progress"
				}
				data := routed(t, issueEvent("PRIV", kind, payload), subject, "")
				if got := edgeFrameVerdict(nil, row.projects, storedScope(payloadSession, subject, data)); got != row.want {
					t.Errorf("%s: verdict %+v, want %+v", row.name, got, row.want)
				}
			}
		})
	}
}

func TestEdgeFrameVerdictPassesADispatchFrameOnlyOfAListedProject(t *testing.T) {
	t.Parallel()
	own := contracts.LegacyAgentSubject(payloadSession)
	privLane := contracts.RoleTopicPrefix + payloadPrivRole
	projects := []string{"PRIV"}
	notHeld := frameDrops(withheldProjectNotHeld)
	unread := frameDrops(withheldDispatchProjectUnread)
	target := "session:" + payloadSession
	mention := map[string]any{"attempt": 1, "mode": "steer", "comment_id": commentID, "target": target}
	targeted := map[string]any{"attempt": 1, "mode": "steer"}
	mentionKey := contracts.AgentSendDedupeKey(payloadSession, model.CommentMentionIdempotencyKey(commentID, target, "steer"))

	type row struct {
		name string
		data []byte
		want frameVerdict
	}
	var rows []row
	for _, c := range []struct {
		project string
		want    frameVerdict
	}{{"PUB", notHeld}, {"PRIV", framePasses()}} {
		p, issue := c.project, c.project+"-1"
		rows = append(rows,
			row{"owner route: " + p + "'s issue event", routed(t, issueEvent(p, "comment.created", comment(issue, p+"'s comment")), own, ""), c.want},
			row{"claimant: " + p + "'s claimed issue's event", routed(t, issueEvent(p, "issue.updated", map[string]any{"status": "in_progress"}), own, ""), c.want},
			row{"primary document author: " + p + "'s document's comment", routed(t, documentEvent(p, "comment.created", comment("", "a note")), own, ""), c.want},
			row{"author route: a reply in " + p + "'s thread", routed(t, issueEvent(p, "comment.created", func() model.CommentEventPayload {
				reply := comment(issue, "a reply")
				root := commentID
				reply.ReplyTo = &root
				return reply
			}()), own, ""), c.want},
			row{"follower: " + p + "'s ask answered", routed(t, issueEvent(p, "ask.answered", map[string]any{"id": "ask-1", "answer": "yes"}), own, ""), c.want},
			row{"previous claimant: " + p + "'s issue claimed by another", routed(t, issueEvent(p, "issue.claimed",
				map[string]any{"previous_claim": map[string]any{"kind": "session", "id": payloadSession}}), own, ""), c.want},
			row{"mention, the outbox's copy: " + p + "'s comment", routed(t, issueEvent(p, "comment.created", comment(issue, p+"'s comment")), own, mentionKey), c.want},
			row{"role forward: " + p + "'s issue event on the token's role's lane", routed(t, issueEvent(p, "comment.created", comment(issue, p+"'s comment")), privLane,
				contracts.RoleForwardDedupeKey(contracts.Envelope{DedupeKey: "dispatch-41"}, payloadSession)), c.want},
			row{"mention, the API's send: " + p + "'s comment", sent(t, apiEvent(issue, "comment.created", comment(issue, p+"'s comment")), mention, mentionKey, ""), c.want},
			row{"targeted message: " + p + "'s issue's message", sent(t, apiEvent(issue, "message.created", message(issue, p+"'s message", target)), targeted, "m-1:steer", ""), c.want},
			row{"targeted message for a role, role-marked: " + p + "'s issue's message",
				sent(t, apiEvent(issue, "message.created", message(issue, p+"'s message", target)), targeted, "m-1:steer", payloadPrivRole), c.want},
			row{"the session's own topic and the token's role mark: " + p + "'s issue event", func() []byte {
				var item contracts.Envelope
				if err := json.Unmarshal(routed(t, issueEvent(p, "comment.created", comment(issue, p+"'s comment")), own, ""), &item); err != nil {
					t.Fatal(err)
				}
				item.Role = payloadPrivRole
				return []byte(payloadJSON(t, item))
			}(), c.want},
			row{"document mention, as the API sends it: " + p + "'s document", sent(t, func() model.Event {
				event := apiEvent("", "comment.created", comment("", "@ses_v please look"))
				artifact := documentID
				event.ArtifactID, event.Project = &artifact, p
				return event
			}(), mention, mentionKey, ""), c.want},
		)
	}
	ownWith := func(payload string) []byte {
		return []byte(payloadJSON(t, contracts.Envelope{EventID: "dispatch-44", Source: "dispatch", Topic: own, DedupeKey: "dispatch-44", Payload: payload}))
	}
	privMessage := sent(t, apiEvent("PRIV-1", "message.created", message("PRIV-1", "PRIV's message", target)), targeted, "m-1:steer", "")
	privMessagePayload := func() string {
		var item contracts.Envelope
		if err := json.Unmarshal(privMessage, &item); err != nil {
			t.Fatal(err)
		}
		return item.Payload
	}()
	privEvent := payloadJSON(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "PRIV's comment")))
	pubEvent := payloadJSON(t, issueEvent("PUB", "comment.created", comment("PUB-1", "PUB's comment")))
	rows = append(rows,
		row{"a Dispatch payload that names no project and no issue", ownWith(`{"type":"comment.created","actor":{"kind":"user","id":"alice"},"issue_key":null,"payload":{"body":"hi"}}`), unread},
		row{"a Dispatch frame with no payload", ownWith(""), unread},
		row{"a Dispatch payload encoding/json does not read: text after it", ownWith(privEvent + ` x`), unread},
		row{"a Dispatch payload that is no JSON", ownWith(`PUB's comment`), unread},
		row{"a Dispatch payload whose project and issue key disagree", ownWith(strings.Replace(privEvent, `"project":"PRIV"`, `"project":"PUB"`, 1)), unread},
		row{"a Dispatch payload whose issue key is no issue key", ownWith(strings.Replace(privEvent, `"issue_key":"PRIV-1"`, `"issue_key":"pub"`, 1)), unread},
		row{"a targeted Dispatch payload with no event", ownWith(`{"delivery":{"attempt":1,"mode":"steer"}}`), unread},
		row{"a Dispatch payload with a Project key beside project", ownWith(strings.Replace(privEvent, `"project":"PRIV"`, `"project":"PRIV","Project":"PUB"`, 1)), frameDrops(withheldAmbiguousKey)},
		row{"a Dispatch payload with an Issue_Key key beside issue_key", ownWith(strings.Replace(privEvent, `"issue_key":"PRIV-1"`, `"issue_key":"PRIV-1","Issue_Key":"PUB-1"`, 1)), frameDrops(withheldAmbiguousKey)},
		row{"a targeted Dispatch payload with an Event key beside event", withPayload(t, privMessage, strings.Replace(privMessagePayload, `{"event":`, `{"Event":{},"event":`, 1)), frameDrops(withheldAmbiguousKey)},
		row{"a targeted Dispatch payload with a Delivery key beside delivery", withPayload(t, privMessage, strings.Replace(privMessagePayload, `"delivery":`, `"Delivery":{"attempt":1,"mode":"steer"},"delivery":`, 1)), frameDrops(withheldAmbiguousKey)},
		row{"a Dispatch payload with a __proto__ key", ownWith(strings.Replace(privEvent, `"project":"PRIV"`, `"project":"PRIV","__proto__":{"project":"PUB"}`, 1)), frameDrops(withheldPrototypeKey)},
		row{"a frame with a Source key beside source", []byte(`{"source":"agent","Source":"dispatch","topic":"` + own + `"}`), frameDrops(withheldAmbiguousKey)},
		row{"the token's project beside another project's nested event, which the plugin reads as no event",
			ownWith(`{"event":` + pubEvent + `,"project":"PRIV","issue_key":"PRIV-1"}`), unread},
		row{"a targeted frame with a misspelt delivery line and the token's project beside it",
			withPayload(t, privMessage, `{"delivery":{"attempt":1},"event":`+payloadJSON(t, apiEvent("PUB-1", "message.created", message("PUB-1", "PUB's message", target)))+`,"project":"PRIV"}`), unread},
		row{"a targeted frame of the token's project with a third key beside event and delivery",
			withPayload(t, privMessage, strings.Replace(privMessagePayload, `"delivery":`, `"project":"PUB","delivery":`, 1)), unread},
		row{"an event of the token's project whose payload is no object, which the plugin reads as no event",
			ownWith(strings.Replace(privEvent, `"payload":{`, `"payload":"PUB","x":{`, 1)), unread},
		row{"a targeted message of the token's project carrying a comment's delivery line",
			sent(t, apiEvent("PRIV-1", "message.created", message("PRIV-1", "PRIV's message", target)), mention, "m-1:steer", ""), unread},
		row{"a mention of the token's project whose comment lacks its mentions",
			withPayload(t, sent(t, apiEvent("PRIV-1", "comment.created", comment("PRIV-1", "PRIV's comment")), mention, mentionKey, ""),
				strings.Replace(payloadJSON(t, struct {
					Event    model.Event `json:"event"`
					Delivery any         `json:"delivery"`
				}{apiEvent("PRIV-1", "comment.created", comment("PRIV-1", "PRIV's comment")), mention}), `"mentions":[],`, ``, 1)), unread},
		row{"control: a session's own message whose payload names another project", []byte(payloadJSON(t, contracts.Envelope{
			EventID: "e-1", Source: "agent", Topic: own, DedupeKey: "agent.ses_v.k", Payload: `{"project":"PUB","issue_key":"PUB-1"}`})), framePasses()},
		row{"control: the token's project's document event on the document's topic",
			routed(t, documentEvent("PRIV", "artifact.updated", map[string]any{"version": 2}), "notifications.dispatch.document.PRIV.spec.artifact.updated", ""), framePasses()},
		row{"control: the token's project's issue message", privMessage, framePasses()},
	)
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			verdict := edgeFrameVerdict(nil, projects, storedScope(payloadSession, own, tc.data))
			if verdict != tc.want {
				t.Fatalf("edgeFrameVerdict(subject=%q, %s) = {action %d, reason %q}, want {action %d, reason %q}",
					own, tc.data, verdict.action, verdict.reason, tc.want.action, tc.want.reason)
			}
		})
	}

	privForm, pubForm := "notifications.dispatch.agent.PRIV."+payloadSession, "notifications.dispatch.agent.PUB."+payloadSession
	privComment := issueEvent("PRIV", "comment.created", comment("PRIV-1", "PRIV's comment"))
	for _, tc := range []struct {
		name    string
		subject string
		data    []byte
		want    frameVerdict
	}{
		{"owner route on the session's Dispatch form of PRIV, its topic the session's agent subject in PRIV's form", privForm,
			routed(t, privComment, contracts.AgentSubject("PRIV", payloadSession), ""), framePasses()},
		{"owner route on the session's Dispatch form of PRIV, its topic the session's agent subject", privForm, routed(t, privComment, own, ""), framePasses()},
		{"mention, the API's send, on the session's Dispatch form of PRIV", privForm,
			sent(t, apiEvent("PRIV-1", "comment.created", comment("PRIV-1", "PRIV's comment")), mention, mentionKey, ""), framePasses()},
		{"owner route on the session's Dispatch form of PUB: PUB's issue event", pubForm,
			routed(t, issueEvent("PUB", "comment.created", comment("PUB-1", "PUB's comment")), contracts.AgentSubject("PUB", payloadSession), ""), notHeld},
		{"PUB's issue event on the session's Dispatch form of PRIV", privForm,
			routed(t, issueEvent("PUB", "comment.created", comment("PUB-1", "PUB's comment")), contracts.AgentSubject("PRIV", payloadSession), ""), notHeld},
		{"PRIV's issue event on the session's Dispatch form of PUB", pubForm, routed(t, privComment, contracts.AgentSubject("PUB", payloadSession), ""), notHeld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verdict := edgeFrameVerdict(nil, projects, storedScope(payloadSession, tc.subject, tc.data))
			if verdict != tc.want {
				t.Fatalf("edgeFrameVerdict(subject=%q, %s) = {action %d, reason %q}, want {action %d, reason %q}",
					tc.subject, tc.data, verdict.action, verdict.reason, tc.want.action, tc.want.reason)
			}
		})
	}
}

func TestEdgeFrameVerdictPassesAPersonsMessageInTheSessionsOwnConversation(t *testing.T) {
	t.Parallel()
	own := contracts.LegacyAgentSubject(payloadSession)
	ownForm := "notifications.dispatch.agent._." + payloadSession
	privLane := contracts.RoleTopicPrefix + payloadPrivRole
	projects := []string{"PRIV"}
	unread := frameDrops(withheldDispatchProjectUnread)
	target := "session:" + payloadSession
	targeted := map[string]any{"attempt": 1, "mode": "steer"}
	mention := map[string]any{"attempt": 1, "mode": "steer", "comment_id": commentID, "target": target}
	mentionKey := contracts.AgentSendDedupeKey(payloadSession, model.CommentMentionIdempotencyKey(commentID, target, "steer"))
	conversation := func(change func(*model.MessageEventPayload)) []byte {
		payload := message("", "Look at the build.", target)
		if change != nil {
			change(&payload)
		}
		return sent(t, apiEvent("", "message.created", payload), targeted, "m-1:steer", "")
	}
	reply := func(payload *model.MessageEventPayload) {
		parent := parentID
		payload.InReplyTo, payload.ReplyBody, payload.ThreadTarget = &parent, "Can you look?", target
	}
	documentMention := func(project string) []byte {
		event := apiEvent("", "comment.created", comment("", "@ses_v please look"))
		artifact := documentID
		event.ArtifactID, event.Project = &artifact, project
		return sent(t, event, mention, mentionKey, "")
	}

	for _, tc := range []struct {
		name    string
		subject string
		data    []byte
		want    frameVerdict
	}{
		{"a person's message in the session's own conversation", own, conversation(nil), framePasses()},
		{"a BTW in the session's own conversation", own, sent(t, apiEvent("", "message.created", message("", "fyi", target)),
			map[string]any{"attempt": 2, "mode": "btw"}, "m-1:btw", ""), framePasses()},
		{"a reply in the session's own conversation", own, conversation(reply), framePasses()},
		{"a broadcast's copy to the session", own, conversation(func(payload *model.MessageEventPayload) {
			id := broadcastID
			payload.BroadcastID = &id
		}), framePasses()},
		{"a message whose body the event cut short", own, conversation(func(payload *model.MessageEventPayload) {
			payload.BodyTruncated = true
		}), framePasses()},
		{"the same message in the session's new-form subject", contracts.AgentSubject("PRIV", payloadSession), conversation(nil), framePasses()},
		{"the same message on the session's Dispatch form of no project", ownForm, conversation(nil), framePasses()},
		{"the same message on the session's Dispatch form, its topic the session's agent subject of no project", ownForm,
			withTopic(t, conversation(nil), contracts.AgentSubject(contracts.NoProject, payloadSession)), framePasses()},

		{"a message on no issue aimed at another session", own, sent(t, apiEvent("", "message.created", message("", "hi", "session:ses_w")),
			targeted, "m-1:steer", ""), unread},
		{"a reply in another session's thread", own, conversation(func(payload *model.MessageEventPayload) {
			reply(payload)
			payload.ThreadTarget = "session:ses_w"
		}), unread},
		{"a message on no issue with a key no direct message carries", own, conversation(func(payload *model.MessageEventPayload) {
			payload.ReferenceChangesPayload = model.NewReferenceChangesPayload(model.ReferenceChanges{Targets: []model.ChangedReference{{}}})
		}), unread},
		{"a message on no issue with its thread's logins", own, conversation(func(payload *model.MessageEventPayload) {
			payload.ThreadLogins = []string{"alice"}
		}), unread},
		{"a message on no issue on the token's role's lane", privLane, conversation(nil), unread},
		{"a message on no issue on another session's subject", contracts.LegacyAgentSubject("ses_w"), conversation(nil), unread},
		{"a message on no issue on another session's Dispatch form", "notifications.dispatch.agent._.ses_w", conversation(nil), unread},
		{"a message on no issue aimed at another session, on the session's Dispatch form", ownForm, sent(t, apiEvent("", "message.created", message("", "hi", "session:ses_w")),
			targeted, "m-1:steer", ""), unread},
		{"a message on no issue naming a document", own, func() []byte {
			event := apiEvent("", "message.created", message("", "hi", target))
			artifact := documentID
			event.ArtifactID = &artifact
			return sent(t, event, targeted, "m-1:steer", "")
		}(), unread},
		{"a message on no issue whose delivery line names a mode and more", own, sent(t, apiEvent("", "message.created", message("", "hi", target)),
			map[string]any{"attempt": 1, "mode": "steer", "target": target}, "m-1:steer", ""), unread},
		{"a message on no issue delivered as a comment's mention", own, sent(t, apiEvent("", "message.created", message("", "hi", target)),
			mention, "m-1:steer", ""), unread},
		{"a comment mention on the token's project's document whose event names no project (the re-send before #4683)", own, documentMention(""), unread},
		{"a comment mention on the token's project's document whose event names no project, on the session's Dispatch form", ownForm, documentMention(""), unread},
		{"control: the same mention with the document's project on its event (as sent since #4683)", own, documentMention("PRIV"), framePasses()},
		{"control: the same mention on another project's document", own, documentMention("PUB"), frameDrops(withheldProjectNotHeld)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verdict := edgeFrameVerdict(nil, projects, storedScope(payloadSession, tc.subject, tc.data))
			if verdict != tc.want {
				t.Fatalf("edgeFrameVerdict(subject=%q, %s) = {action %d, reason %q}, want {action %d, reason %q}",
					tc.subject, tc.data, verdict.action, verdict.reason, tc.want.action, tc.want.reason)
			}
		})
	}

	t.Run("control: a message on no issue aimed at another session, at a listener that is no edge one", func(t *testing.T) {
		msg := bus.SessionMessage{Subject: own, Data: sent(t, apiEvent("", "message.created", message("", "hi", "session:ses_w")), targeted, "m-1:steer", "")}
		if verdict := (&sessionRelays{}).edgeWithholds(payloadSession, msg); verdict != framePasses() {
			t.Fatalf("edgeWithholds at a listener that is no edge one = {action %d, reason %q}, want a pass", verdict.action, verdict.reason)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestADirectMessagesKeysAreTheOnesDispatchWrites(t *testing.T) {
	t.Parallel()
	excluded := map[string]string{
		"trees":                                 "model.Event: filled only for a caller that sent Dispatch-Trees: 1 and on /ws/live frames",
		"references_changed":                    "model.ReferenceChangesPayload: a delivery frame carries model.ReferenceChanges{} (finishPendingMessageDelivery)",
		"references_changed_truncated":          "model.ReferenceChangesPayload: as references_changed",
		"references_changed_truncated_kinds":    "model.ReferenceChangesPayload: as references_changed",
		"references_changed_truncated_projects": "model.ReferenceChangesPayload: as references_changed",
		"thread_logins":                         "model.MessageEventPayload: carried by message.created and message.answered events, absent on a delivery frame",
	}
	for _, c := range []struct {
		name    string
		of      reflect.Type
		allowed []string
	}{
		{"the event", reflect.TypeFor[model.Event](), directMessageEventKeys},
		{"the message", reflect.TypeFor[model.MessageEventPayload](), directMessageKeys},
	} {
		keys := jsonKeysOf(c.of)
		if len(keys) < 8 {
			t.Fatalf("%s: read %d JSON keys of %s, too few to be the type's", c.name, len(keys), c.of)
		}
		for _, key := range keys {
			if _, named := excluded[key]; !named && !slices.Contains(c.allowed, key) {
				t.Errorf("%s: %s writes the key %q, which directMessageSession's list leaves out and this test names no reason for", c.name, c.of, key)
			}
		}
		for _, key := range c.allowed {
			if !slices.Contains(keys, key) {
				t.Errorf("%s: directMessageSession's list holds %q, which %s does not write", c.name, key, c.of)
			}
		}
	}
}

func jsonKeysOf(of reflect.Type) []string {
	var keys []string
	for index := range of.NumField() {
		field := of.Field(index)
		tag := field.Tag.Get("json")
		name, _, _ := strings.Cut(tag, ",")
		switch {
		case name == "-":
		case field.Anonymous && name == "" && field.Type.Kind() == reflect.Struct:
			keys = append(keys, jsonKeysOf(field.Type)...)
		case !field.IsExported():
		case name == "":
			keys = append(keys, field.Name)
		default:
			keys = append(keys, name)
		}
	}
	return keys
}

func TestEdgeProjectsHiddenAttributionWithoutDroppingReadableEvents(t *testing.T) {
	t.Parallel()
	const privateSession = "session-private-writer"
	private := model.Actor{
		Kind: "session", ID: privateSession, Project: new("PRIV"), Owner: new("private-owner"), Proven: true,
		Act: &model.ActorAct{Session: "legion-daemon:PRIV", SessionProven: true},
	}
	local := model.Actor{Kind: "session", ID: "session-source-writer", Project: new("PUB"), Proven: true}
	version := model.Version{Number: 7, Named: true, Authors: []model.Actor{private, local, payloadPerson}, CreatedAt: payloadCreated}
	artifact := model.Artifact{
		ID: documentID, Name: "Readable document", Slug: "readable-document", Project: "PUB",
		CreatedBy: private, CreatedAt: payloadCreated, Versions: []model.Version{version},
	}
	for _, kind := range []string{
		"artifact.created", "artifact.version", "artifact.renamed", "artifact.removed", "artifact.approved", "artifact.changes_requested", "document.retired",
		"workflow.task.changed", "workflow.report.accepted", "handoff.recorded", "step.recorded", "plan.recorded",
		"ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.handed_back", "ask.asked_of", "ask.anchor_refreshed",
	} {
		t.Run(kind, func(t *testing.T) {
			payload := map[string]any{"artifact": artifact, "previous_name": "Old title", "detail": "Readable detail"}
			if strings.HasPrefix(kind, "ask.") {
				payload = map[string]any{"id": "readable-approval", "kind": "approval", "author": private, "question": "Readable request"}
			} else if kind == "artifact.version" {
				payload = map[string]any{"artifact_id": documentID, "version": version, "diff": "Readable change"}
			} else if kind == "artifact.approved" || kind == "artifact.changes_requested" {
				payload = map[string]any{"artifact_id": documentID, "version": 7, "actor": private, "reason": "Readable review"}
			} else if kind == "document.retired" {
				payload = map[string]any{"artifact_id": documentID, "reason": "Readable retirement",
					"superseded_approval": map[string]any{"review_id": "review", "approved_version": 7, "approved_by": private}}
			} else if strings.HasPrefix(kind, "workflow.") || kind == "handoff.recorded" || kind == "step.recorded" || kind == "plan.recorded" {
				payload = map[string]any{"detail": "Readable detail"}
			}
			event := issueEvent("PUB", kind, payload)
			event.Actor = private
			subject := contracts.LegacyAgentSubject(payloadSession)
			data := routed(t, event, subject, "")
			var envelope contracts.Envelope
			if err := json.Unmarshal(data, &envelope); err != nil {
				t.Fatal(err)
			}
			envelope.SourceSession = privateSession
			data = []byte(payloadJSON(t, envelope))
			before := string(data)
			for _, reader := range []struct {
				projects []string
				hidden   bool
			}{{[]string{"PUB"}, true}, {[]string{"PUB", "PRIV"}, false}} {
				verdict := edgeFrameVerdict(nil, reader.projects, storedScope(payloadSession, subject, data))
				if verdict.action != framePass {
					t.Fatalf("readable %s was withheld: %+v", kind, verdict)
				}
				var got contracts.Envelope
				if err := json.Unmarshal(verdict.data(data), &got); err != nil {
					t.Fatal(err)
				}
				var published struct {
					model.Event
					Payload struct {
						Artifact   model.Artifact            `json:"artifact"`
						Version    json.RawMessage           `json:"version"`
						Detail     string                    `json:"detail"`
						Diff       string                    `json:"diff"`
						Actor      model.Actor               `json:"actor"`
						Reason     string                    `json:"reason"`
						Superseded *model.SupersededApproval `json:"superseded_approval"`
						Author     model.Actor               `json:"author"`
						Question   string                    `json:"question"`
					} `json:"payload"`
				}
				if err := json.Unmarshal([]byte(got.Payload), &published); err != nil {
					t.Fatal(err)
				}
				if published.ID != event.ID || published.Seq != event.Seq || published.Type != kind || published.Project != "PUB" ||
					published.IssueKey == nil || *published.IssueKey != "PUB-1" || !published.CreatedAt.Equal(event.CreatedAt) {
					t.Fatalf("event identity changed: %s", got.Payload)
				}
				wantActor := private
				if reader.hidden {
					wantActor = model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
					if got.SourceSession != "" {
						t.Errorf("envelope retained private source session: %+v", got)
					}
				} else if got.SourceSession != privateSession {
					t.Errorf("authorized envelope lost source session: %+v", got)
				}
				if !reflect.DeepEqual(published.Actor, wantActor) {
					t.Errorf("actor=%+v want=%+v", published.Actor, wantActor)
				}
				if strings.HasPrefix(kind, "ask.") {
					if !reflect.DeepEqual(published.Payload.Author, wantActor) || published.Payload.Question != "Readable request" {
						t.Fatalf("approval ask attribution or text changed: %s", got.Payload)
					}
				} else if kind == "artifact.approved" || kind == "artifact.changes_requested" {
					if !reflect.DeepEqual(published.Payload.Actor, wantActor) || published.Payload.Reason != "Readable review" ||
						string(published.Payload.Version) != "7" {
						t.Fatalf("review actor or content projection=%s", got.Payload)
					}
				} else if kind == "document.retired" {
					if published.Payload.Superseded == nil || published.Payload.Superseded.ReviewID != "review" ||
						!reflect.DeepEqual(published.Payload.Superseded.ApprovedBy, wantActor) || published.Payload.Reason != "Readable retirement" {
						t.Fatalf("retirement reviewer or content projection=%s", got.Payload)
					}
				} else if strings.HasPrefix(kind, "artifact.") {
					versions := published.Payload.Artifact.Versions
					if kind == "artifact.version" {
						var projected model.Version
						if err := json.Unmarshal(published.Payload.Version, &projected); err != nil {
							t.Fatal(err)
						}
						versions = []model.Version{projected}
						if published.Payload.Diff != "Readable change" {
							t.Fatal("version lost its diff")
						}
					} else if !reflect.DeepEqual(published.Payload.Artifact.CreatedBy, wantActor) {
						t.Errorf("snapshot creator=%+v want=%+v", published.Payload.Artifact.CreatedBy, wantActor)
					}
					wantAuthors := version.Authors
					if reader.hidden {
						wantAuthors = []model.Actor{local, payloadPerson}
					}
					if len(versions) != 1 || versions[0].Number != 7 || !reflect.DeepEqual(versions[0].Authors, wantAuthors) {
						t.Fatalf("readable version or attribution changed: %s", got.Payload)
					}
				} else if published.Payload.Detail != "Readable detail" {
					t.Fatalf("workflow lost its content: %s", got.Payload)
				}
				if got.EventID != envelope.EventID || got.DedupeKey != envelope.DedupeKey || got.Topic != envelope.Topic ||
					got.SourceEventID != envelope.SourceEventID || got.IssuedAt != envelope.IssuedAt {
					t.Fatalf("envelope delivery identity changed: %+v", got)
				}
			}
			if string(data) != before || !reflect.DeepEqual(event.Actor, private) || !reflect.DeepEqual(version.Authors[0], private) {
				t.Fatal("projection mutated the stored frame or attribution")
			}
		})
	}
}

func TestEdgeProjectsApprovalFollowerIdentitiesAndSummaries(t *testing.T) {
	t.Parallel()
	private := model.Actor{Kind: "session", ID: "private-renewer", Project: new("PRIV"), Owner: new("private-owner")}
	daemon := model.Actor{Kind: "session", ID: "legion-daemon:PRIV"}
	delegated := model.Actor{Kind: "session", ID: "delegated-renewer", Project: new("PUB"), Act: &model.ActorAct{Session: daemon.ID}}
	unplaced := model.Actor{Kind: "session", ID: "unplaced-renewer"}
	user := model.Actor{Kind: "user", ID: "person", Project: new("PRIV"), Act: &model.ActorAct{Session: daemon.ID}}
	own := contracts.LegacyAgentSubject(payloadSession)
	for _, kind := range []string{"ask.follower_added", "ask.follower_removed"} {
		t.Run(kind, func(t *testing.T) {
			targeted := sent(t, issueEvent("PUB", kind, model.AskFollowerEventPayload{
				AskID: "readable-ask", SessionID: private.ID, By: private,
			}), map[string]any{"attempt": 1, "mode": "steer"}, "follower:steer", "")
			verdict := edgeFrameVerdict(nil, []string{"PUB", "PRIV"}, storedScope(payloadSession, own, targeted))
			if verdict.action != frameDrop || verdict.reason != withheldDispatchProjectUnread {
				t.Fatalf("targeted follower frame was admitted: %+v", verdict)
			}
			for _, shape := range []string{"retained", "question", "approval", "fresh"} {
				t.Run(shape, func(t *testing.T) {
					for _, row := range []struct {
						name         string
						actor, by    model.Actor
						target       string
						hideActor    bool
						hideBy       bool
						actorSummary bool
					}{
						{"recorded self", private, private, private.ID, true, true, false},
						{"different follower", private, private, "other-follower", true, true, false},
						{"daemon self", daemon, daemon, daemon.ID, true, true, false},
						{"delegated self", delegated, delegated, delegated.ID, true, true, false},
						{"unplaced session", unplaced, unplaced, unplaced.ID, false, false, false},
						{"user acting session", user, user, "other-follower", false, false, false},
						{"user adding daemon", user, user, daemon.ID, false, false, false},
						{"user adding source daemon", user, user, "legion-daemon:PUB", false, false, false},
						{"unplaced actor adding daemon", unplaced, unplaced, daemon.ID, false, false, false},
						{"hidden event actor only", private, user, "other-follower", true, false, false},
						{"hidden by only", user, private, private.ID, false, true, false},
						{"hidden actor summary", private, private, "other-follower", true, true, true},
					} {
						t.Run(row.name, func(t *testing.T) {
							payload := map[string]any{
								"ask_id": "readable-ask", "session_id": row.target, "by": row.by, "detail": "Readable detail",
								"author": private, "edited_by": private, "ask_sessions": []string{"unclassified-recipient"},
							}
							if shape == "question" || shape == "approval" {
								payload["kind"] = shape
							}
							event := issueEvent("PUB", kind, payload)
							if shape == "fresh" {
								event.Payload = model.AskFollowerEventPayload{AskID: "readable-ask", SessionID: row.target, By: row.by}
							}
							event.Actor = row.actor
							for _, subject := range []string{contracts.DispatchIssueSubject("PUB", "PUB-1", kind), own} {
								data := routed(t, event, subject, "")
								var envelope contracts.Envelope
								if err := json.Unmarshal(data, &envelope); err != nil {
									t.Fatal(err)
								}
								if row.actor.Kind == "session" {
									envelope.SourceSession = row.actor.ID
								}
								detail := row.target
								if row.actorSummary {
									detail = row.actor.ID
								}
								envelope.PayloadSummary = "PUB-1 " + strings.ReplaceAll(kind, ".", " ") + ": " + detail
								data = []byte(payloadJSON(t, envelope))
								before := string(data)
								for _, shared := range []bool{false, true} {
									for _, authorized := range []bool{false, true} {
										projects := []string{"PUB"}
										if authorized {
											projects = append(projects, "PRIV")
										}
										var verdict frameVerdict
										if shared {
											named, text, err := privateFrameProjects(storedScope(payloadSession, subject, data))
											if err != nil || !slices.Contains(named, "PUB") || text.Event == nil {
												t.Fatalf("shared follower frame unread: named=%v %v", named, err)
											}
											verdict = cutFrame(text, frameprojects.Reader{Session: payloadSession, Sees: func(project string) bool {
												return project != "PRIV" || authorized
											}})
										} else {
											verdict = edgeFrameVerdict(nil, projects, storedScope(payloadSession, subject, data))
										}
										if verdict.action != framePass {
											t.Fatalf("readable follower event withheld: %+v", verdict)
										}
										output := verdict.data(data)
										var got contracts.Envelope
										if err := json.Unmarshal(output, &got); err != nil {
											t.Fatal(err)
										}
										published := frameprojects.Read(output)
										if published.EventErr != nil {
											t.Fatal(published.EventErr)
										}
										var gotEvent struct {
											model.Event
											Payload map[string]json.RawMessage `json:"payload"`
										}
										rawEvent, err := json.Marshal(published.Event)
										if err != nil {
											t.Fatal(err)
										}
										if err := json.Unmarshal(rawEvent, &gotEvent); err != nil {
											t.Fatal(err)
										}
										wantActor, wantBy := row.actor, row.by
										if !authorized && row.hideActor {
											wantActor = model.Actor{Kind: "system", ID: "dispatch"}
										}
										if !authorized && row.hideBy {
											wantBy = model.Actor{Kind: "system", ID: "dispatch"}
										}
										for _, want := range []*model.Actor{&wantActor, &wantBy} {
											if !authorized && want.Act != nil && want.Act.Session == daemon.ID {
												want.Act = &model.ActorAct{Session: "dispatch"}
											}
										}
										wantPayload := map[string]json.RawMessage{}
										if err := json.Unmarshal([]byte(payloadJSON(t, event.Payload)), &wantPayload); err != nil {
											t.Fatal(err)
										}
										wantPayload["by"] = json.RawMessage(payloadJSON(t, wantBy))
										delete(wantPayload, "session_id")
										if _, listed := wantPayload["ask_sessions"]; listed {
											wantPayload["ask_sessions"] = json.RawMessage(`[]`)
											if !authorized {
												wantPayload["author"] = json.RawMessage(systemActorJSON)
												wantPayload["edited_by"] = json.RawMessage(systemActorJSON)
											}
										}
										if !reflect.DeepEqual(gotEvent.Actor, wantActor) || payloadJSON(t, gotEvent.Payload) != payloadJSON(t, wantPayload) {
											t.Fatalf("follower attribution or readable content changed: %s", got.Payload)
										}
										wantSource, wantSummary := envelope.SourceSession, "PUB-1 "+strings.ReplaceAll(kind, ".", " ")
										if !authorized && row.hideActor {
											wantSource = ""
										}
										if got.SourceSession != wantSource || got.PayloadSummary != wantSummary {
											t.Fatalf("follower source or summary=%+v want source=%q summary=%q", got, wantSource, wantSummary)
										}
										if gotEvent.ID != event.ID || gotEvent.Seq != event.Seq || gotEvent.Type != event.Type ||
											gotEvent.Project != event.Project || !reflect.DeepEqual(gotEvent.IssueKey, event.IssueKey) ||
											!gotEvent.CreatedAt.Equal(event.CreatedAt) || got.EventID != envelope.EventID ||
											got.SourceEventID != envelope.SourceEventID || got.DedupeKey != envelope.DedupeKey ||
											got.Topic != envelope.Topic || got.IssuedAt != envelope.IssuedAt || got.TraceID != envelope.TraceID ||
											got.Role != envelope.Role || got.InReplyTo != envelope.InReplyTo || got.ExpectsReply != envelope.ExpectsReply {
											t.Fatalf("follower event or delivery identity changed: %+v", got)
										}
										if published.Delivery != nil {
											t.Fatalf("routed follower acquired a targeted delivery: %s", published.Delivery)
										}
										if string(data) != before || !reflect.DeepEqual(event.Actor, row.actor) {
											t.Fatal("follower projection mutated its stored envelope or actor")
										}
									}
								}
							}
						})
					}
				})
			}
		})
	}
}

func TestEdgeProjectsApprovalFollowersCopiedIntoReplies(t *testing.T) {
	t.Parallel()
	const follower = "private-copied-follower"
	payload := map[string]any{
		"id": "reply", "ask_id": "approval", "body": "Readable reply",
		"ask_sessions": []string{follower, "visible-follower", payloadSession},
		"approval_followers": map[string]model.Actor{
			follower: {Kind: "session", ID: follower, Project: new("PRIV")},
		},
	}
	event := issueEvent("PUB", "comment.created", payload)
	subject := contracts.LegacyAgentSubject(payloadSession)
	data := routed(t, event, subject, "")
	for _, authorized := range []bool{false, true} {
		projects := []string{"PUB"}
		if authorized {
			projects = append(projects, "PRIV")
		}
		verdict := edgeFrameVerdict(nil, projects, storedScope(payloadSession, subject, data))
		if verdict.action != framePass {
			t.Fatalf("readable approval reply withheld: %+v", verdict)
		}
		var got contracts.Envelope
		if err := json.Unmarshal(verdict.data(data), &got); err != nil {
			t.Fatal(err)
		}
		var published struct {
			Payload map[string]any `json:"payload"`
		}
		if err := json.Unmarshal([]byte(got.Payload), &published); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{"id": "reply", "ask_id": "approval", "body": "Readable reply", "ask_sessions": []any{payloadSession}}
		if !reflect.DeepEqual(published.Payload, want) {
			t.Fatalf("copied approval follower projection = %v, want %v", published.Payload, want)
		}
	}
}
