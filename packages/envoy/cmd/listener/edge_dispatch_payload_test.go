package main

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/visible"
)

const (
	payloadSession  = "ses_v"
	payloadPrivRole = "legion-priv-priv-1-tester"
	parentID        = "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	broadcastID     = "2d1f0c0e-5b8a-4c1e-9e4b-3f2a1b0c9d8e"
	commentID       = "6f1c2a3b-4d5e-4f60-8a1b-2c3d4e5f6a7b"
	documentID      = "6c1f3a52-0000-4000-8000-000000000001"
)

var payloadCreated = time.Date(2026, 11, 23, 20, 0, 0, 0, time.UTC)

func payloadJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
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

func protectedBy(t *testing.T, frame []byte, list string) []byte {
	t.Helper()
	const opening = `{"event":{`
	payload, before := payloadOf(t, frame), "{"
	if strings.HasPrefix(payload, opening) {
		before = opening
	}
	return withPayload(t, frame, strings.Replace(payload, before, before+`"`+contracts.ProtectedProjectsField+`":`+list+`,`, 1))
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
		subject, data := undeliveredFrame(t, "PRIV", row.event...)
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
			other := secondIssueFrame(t, kind, "PRIV-1", "OTHER-2")
			for _, row := range []struct {
				name     string
				data     []byte
				projects []string
				want     frameVerdict
			}{
				{"only the event's own", other, []string{"PRIV"}, frameDrops(withheldProjectNotHeld)},
				{"both", other, []string{"PRIV", "OTHER"}, framePasses()},
				{"same project", secondIssueFrame(t, kind, "PRIV-1", "PRIV-2"), []string{"PRIV"}, framePasses()},
				{"unreadable second", withPayload(t, other, replacedIn(t, kind, payloadOf(t, other), `"`+field+`":"OTHER-2"`, `"`+field+`":"not-an-issue"`, 1)),
					[]string{"PRIV", "OTHER"}, frameDrops(withheldDispatchProjectUnread)},
			} {
				if got := edgeFrameVerdict(nil, row.projects, storedScope(payloadSession, subject, row.data)); got != row.want {
					t.Errorf("%s: verdict %+v, want %+v", row.name, got, row.want)
				}
			}
		})
	}
}

func TestEdgeFrameVerdictPassesADispatchFrameOnlyOfAListedProject(t *testing.T) {
	t.Parallel()
	own := contracts.LegacyAgentSubject(payloadSession)
	projects := []string{"PRIV"}
	notHeld := frameDrops(withheldProjectNotHeld)
	unread := frameDrops(withheldDispatchProjectUnread)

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
		p := c.project
		for _, name := range []string{
			"owner route: " + p + "'s issue event",
			"claimant: " + p + "'s claimed issue's event",
			"primary document author: " + p + "'s document's comment",
			"author route: a reply in " + p + "'s thread",
			"follower: " + p + "'s ask answered",
			"previous claimant: " + p + "'s issue claimed by another",
			"mention, the outbox's copy: " + p + "'s comment",
			"role forward: " + p + "'s issue event on the token's role's lane",
			"mention, the API's send: " + p + "'s comment",
			"targeted message: " + p + "'s issue's message",
			"targeted message for a role, role-marked: " + p + "'s issue's message",
			"the session's own topic and the token's role mark: " + p + "'s issue event",
			"document mention, as the API sends it: " + p + "'s document",
		} {
			rows = append(rows, row{name, dispatchFrame(t, name), c.want})
		}
	}
	ownWith := func(payload string) []byte {
		return []byte(payloadJSON(t, contracts.Envelope{EventID: "dispatch-44", Source: "dispatch", Topic: own, DedupeKey: "dispatch-44", Payload: payload}))
	}
	privMessage := dispatchFrame(t, "targeted message: PRIV's issue's message")
	privMessagePayload := payloadOf(t, privMessage)
	privMention := dispatchFrame(t, "mention, the API's send: PRIV's comment")
	privEvent := dispatchEventJSON(t, "edge: PRIV's issue comment event")
	pubEvent := dispatchEventJSON(t, "edge: PUB's issue comment event")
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
			withPayload(t, privMessage, `{"delivery":{"attempt":1},"event":`+dispatchEventJSON(t, "edge: PUB's issue message event, as the API's frame carries it")+`,"project":"PRIV"}`), unread},
		row{"a targeted frame of the token's project with a third key beside event and delivery",
			withPayload(t, privMessage, strings.Replace(privMessagePayload, `"delivery":`, `"project":"PUB","delivery":`, 1)), unread},
		row{"an event of the token's project whose payload is no object, which the plugin reads as no event",
			ownWith(strings.Replace(privEvent, `"payload":{`, `"payload":"PUB","x":{`, 1)), unread},
		row{"a targeted message of the token's project carrying a comment's delivery line",
			dispatchFrame(t, "a targeted message of the token's project carrying a comment's delivery line"), framePasses()},
		row{"a mention of the token's project whose comment lacks its mentions",
			withPayload(t, privMention, strings.Replace(payloadOf(t, privMention), `"mentions":[],`, ``, 1)), unread},
		row{"control: a session's own message whose payload names another project", []byte(payloadJSON(t, contracts.Envelope{
			EventID: "e-1", Source: "agent", Topic: own, DedupeKey: "agent.ses_v.k", Payload: `{"project":"PUB","issue_key":"PUB-1"}`})), framePasses()},
		row{"control: the token's project's document event on the document's topic",
			dispatchFrame(t, "control: the token's project's document event on the document's topic"), framePasses()},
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
	privComment, pubComment := dispatchFrame(t, "owner route: PRIV's issue event"), dispatchFrame(t, "owner route: PUB's issue event")
	for _, tc := range []struct {
		name    string
		subject string
		data    []byte
		want    frameVerdict
	}{
		{"owner route on the session's Dispatch form of PRIV, its topic the session's agent subject in PRIV's form", privForm,
			withTopic(t, privComment, contracts.AgentSubject("PRIV", payloadSession)), framePasses()},
		{"owner route on the session's Dispatch form of PRIV, its topic the session's agent subject", privForm, privComment, framePasses()},
		{"mention, the API's send, on the session's Dispatch form of PRIV", privForm, privMention, framePasses()},
		{"owner route on the session's Dispatch form of PUB: PUB's issue event", pubForm,
			withTopic(t, pubComment, contracts.AgentSubject("PUB", payloadSession)), notHeld},
		{"PUB's issue event on the session's Dispatch form of PRIV", privForm,
			withTopic(t, pubComment, contracts.AgentSubject("PRIV", payloadSession)), notHeld},
		{"PRIV's issue event on the session's Dispatch form of PUB", pubForm, withTopic(t, privComment, contracts.AgentSubject("PUB", payloadSession)), notHeld},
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
	conversation := dispatchFrame(t, "a person's message in the session's own conversation")
	otherSessions := dispatchFrame(t, "a message on no issue aimed at another session")
	mention := dispatchFrame(t, "mention, the API's send: PRIV's comment")
	roleCopy := dispatchFrame(t, "role forward: PRIV's issue event on the token's role's lane")

	for _, tc := range []struct {
		name    string
		subject string
		data    []byte
		want    frameVerdict
	}{
		{"a person's message in the session's own conversation", own, conversation, framePasses()},
		{"a BTW in the session's own conversation", own, dispatchFrame(t, "a BTW in the session's own conversation"), framePasses()},
		{"a reply in the session's own conversation", own, dispatchFrame(t, "a reply in the session's own conversation"), framePasses()},
		{"a broadcast's copy to the session", own, dispatchFrame(t, "a broadcast's copy to the session"), framePasses()},
		{"a message whose body the event cut short", own, dispatchFrame(t, "a message whose body the event cut short"), framePasses()},
		{"the same message in the session's new-form subject", contracts.AgentSubject("PRIV", payloadSession), conversation, framePasses()},
		{"the same message on the session's Dispatch form of no project", ownForm, conversation, framePasses()},
		{"the same message on the session's Dispatch form, its topic the session's agent subject of no project", ownForm,
			withTopic(t, conversation, contracts.AgentSubject(contracts.NoProject, payloadSession)), framePasses()},
		{"the same message while the token's project protects it", own, protectedBy(t, conversation, `["PRIV"]`), framePasses()},
		{"the same message while another project protects it", own, protectedBy(t, conversation, `["PUB"]`), frameDrops(withheldProjectNotHeld)},
		{"the same message while another project protects it too", own, protectedBy(t, conversation, `["PRIV","PUB"]`), frameDrops(withheldProjectNotHeld)},
		{"the same message with a list of protecting projects that cannot be read", own, protectedBy(t, conversation, `"PRIV"`), frameDrops(withheldFrameUnread)},
		{"a mention in the token's project while that project protects it", own, protectedBy(t, mention, `["PRIV"]`), framePasses()},
		{"a mention in the token's project while another project protects it too", own, protectedBy(t, mention, `["PRIV","PUB"]`), frameDrops(withheldProjectNotHeld)},
		{"a mention in the token's project with a list of protecting projects that cannot be read", own, protectedBy(t, mention, `"PRIV"`), frameDrops(withheldFrameUnread)},
		{"a role's copy of an event of the token's project while that project protects it", own, protectedBy(t, roleCopy, `["PRIV"]`), framePasses()},
		{"a role's copy of an event of the token's project while another project protects it too", own, protectedBy(t, roleCopy, `["PRIV","PUB"]`), frameDrops(withheldProjectNotHeld)},
		{"the same message while it asks for the login of the token's project", own, protectedBy(t, conversation, `["login:PRIV"]`), framePasses()},
		{"the same message while it asks for the login of another project", own, protectedBy(t, conversation, `["login:PUB"]`), frameDrops(withheldProjectNotHeld)},
		{"the same message while it asks for the login of one of two projects", own, protectedBy(t, conversation, `["login:PRIV,PUB"]`), framePasses()},
		{"the same message for no login", own, protectedBy(t, conversation, `["login:"]`), frameDrops(withheldProjectNotHeld)},
		{"the same message while another project protects it and it asks for the login of the token's", own, protectedBy(t, conversation, `["PUB","login:PRIV"]`), frameDrops(withheldProjectNotHeld)},
		{"the same message with a login's entry in no known form", own, protectedBy(t, conversation, `["login:PRIV,"]`), frameDrops(withheldFrameUnread)},
		{"a mention in the token's project that asks for the login of that project", own, protectedBy(t, mention, `["login:PRIV"]`), framePasses()},
		{"a mention in the token's project that asks for the login of another project", own, protectedBy(t, mention, `["login:PUB"]`), frameDrops(withheldProjectNotHeld)},
		{"a role's copy of an event of the token's project that asks for the login of that project", own, protectedBy(t, roleCopy, `["login:PRIV"]`), framePasses()},
		{"a role's copy of an event of the token's project that asks for the login of another project", own, protectedBy(t, roleCopy, `["login:PUB"]`), frameDrops(withheldProjectNotHeld)},

		{"a message on no issue aimed at another session", own, otherSessions, unread},
		{"a reply in another session's thread", own, dispatchFrame(t, "a reply in another session's thread"), unread},
		{"a message on no issue with a key no direct message carries", own, dispatchFrame(t, "a message on no issue with a key no direct message carries"), unread},
		{"a message on no issue with its thread's logins", own, dispatchFrame(t, "a message on no issue with its thread's logins"), unread},
		{"a message on no issue on the token's role's lane", privLane, withTopic(t, conversation, privLane), unread},
		{"a message on no issue on another session's subject", contracts.LegacyAgentSubject("ses_w"), conversation, unread},
		{"a message on no issue on another session's Dispatch form", "notifications.dispatch.agent._.ses_w", conversation, unread},
		{"a message on no issue aimed at another session, on the session's Dispatch form", ownForm, otherSessions, unread},
		{"a message on no issue naming a document", own, dispatchFrame(t, "a message on no issue naming a document"), unread},
		{"a message on no issue whose delivery line names a mode and more", own, dispatchFrame(t, "a message on no issue whose delivery line names a mode and more"), unread},
		{"a message on no issue delivered as a comment's mention", own, dispatchFrame(t, "a message on no issue delivered as a comment's mention"), unread},
		{"a comment mention on the token's project's document whose event names no project (the re-send before #4683)", own,
			dispatchFrame(t, "a comment mention on the token's project's document whose event names no project"), unread},
		{"a comment mention on the token's project's document whose event names no project, on the session's Dispatch form", ownForm,
			dispatchFrame(t, "a comment mention on the token's project's document whose event names no project"), unread},
		{"control: the same mention with the document's project on its event (as sent since #4683)", own,
			dispatchFrame(t, "a comment mention on the token's project's document whose event names its project"), framePasses()},
		{"control: the same mention on another project's document", own,
			dispatchFrame(t, "a comment mention on another project's document"), frameDrops(withheldProjectNotHeld)},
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
		msg := bus.SessionMessage{Subject: own, Data: otherSessions}
		if verdict := (&sessionRelays{}).edgeCheckedWithholds(payloadSession, msg, checkedStoredFrame(t, msg.Subject, msg.Data)); verdict != framePasses() {
			t.Fatalf("edgeCheckedWithholds at a listener that is no edge one = {action %d, reason %q}, want a pass", verdict.action, verdict.reason)
		}
	})
}

type directPostChange func(event, payload, delivery map[string]any)

func directPost(t *testing.T, name string, changes ...directPostChange) []byte {
	t.Helper()
	frame := dispatchFrame(t, "a direct post: "+name)
	var written struct {
		Event    map[string]any `json:"event"`
		Delivery map[string]any `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(payloadOf(t, frame)), &written); err != nil {
		t.Fatalf("decode %s's %q: %v", dispatchFramesFile, name, err)
	}
	changed := false
	for _, edit := range changes {
		if edit != nil {
			edit(written.Event, written.Event["payload"].(map[string]any), written.Delivery)
			changed = true
		}
	}
	if !changed {
		return frame
	}
	return withPayload(t, frame, payloadJSON(t, written))
}

func payloadSet(name string, value any) directPostChange {
	return func(_, payload, _ map[string]any) { payload[name] = value }
}

func deliverySet(name string, value any) directPostChange {
	return func(_, _, delivery map[string]any) { delivery[name] = value }
}

func directPostReplyWith(_, payload, _ map[string]any) {
	payload["reply_with"] = map[string]any{"command": "dispatch message --in-reply-to " + commentID + ` --body "…"`}
}

func directPostReply(_, payload, _ map[string]any) {
	payload["reply_to"], payload["answers"], payload["thread_root_id"] = parentID, parentID, parentID
}

const (
	firstDirectPost   = "the post that starts the session's conversation"
	longDirectPost    = "a long post to the session"
	othersDirectPost  = "a long post to another session"
	carriedDirectPost = "the attempt of a carried direct message"
)

func directPostFrames() []string {
	return []string{
		firstDirectPost, "a reply in the conversation", "a broadcast's copy to the session", "an Ask Rewrite side question",
		"a Define side question, which records no attempt", carriedDirectPost,
	}
}

func TestTheEdgePassesADirectPostToItsOwnSession(t *testing.T) {
	t.Parallel()
	own := contracts.LegacyAgentSubject(payloadSession)
	projects := []string{"PRIV"}
	unread := frameDrops(withheldDispatchProjectUnread)
	notHeld := frameDrops(withheldProjectNotHeld)
	const issueComment = "mention, the API's send: PRIV's comment"
	other := "ses_w"
	issue := "PRIV-1"
	topic := "notifications.dispatch.document.PRIV.spec.comment.created"
	post := func(name string, changes ...directPostChange) []byte { return directPost(t, name, changes...) }
	var mention, attempt map[string]any
	post(firstDirectPost, func(_, payload, _ map[string]any) {
		mention = payload["mentions"].([]any)[0].(map[string]any)
		attempt = payload["deliveries"].([]any)[0].(map[string]any)
	})
	with := func(object, members map[string]any) map[string]any {
		changed := maps.Clone(object)
		for name, value := range members {
			if _, ok := object[name]; !ok {
				t.Fatalf("%s's %q writes no %q in %v", dispatchFramesFile, firstDirectPost, name, object)
			}
			changed[name] = value
		}
		return changed
	}
	others := map[string]any{"target": "session:" + other, "session_id": nil}
	eventSet := func(name string, value any) directPostChange {
		return func(event, _, _ map[string]any) { event[name] = value }
	}
	eventDrop := func(name string) directPostChange {
		return func(event, _, _ map[string]any) { delete(event, name) }
	}
	payloadDrop := func(name string) directPostChange {
		return func(_, payload, _ map[string]any) { delete(payload, name) }
	}
	deliveryDrop := func(name string) directPostChange {
		return func(_, _, delivery map[string]any) { delete(delivery, name) }
	}
	withheld := []struct {
		name     string
		subject  string
		envelope string
		change   directPostChange
		want     frameVerdict
	}{
		{"on another session's subject", contracts.LegacyAgentSubject(other), "", nil, unread},
		{"on another session's Dispatch form", "notifications.dispatch.agent._." + other, "", nil, unread},
		{"on a topic of the edge project, its envelope naming the session's old-form subject", topic, "", nil, unread},
		{"on a topic of the edge project, its envelope naming the session's new-form subject", topic,
			contracts.AgentSubject("PRIV", payloadSession), nil, unread},
		{"on a topic of the edge project, its envelope naming that topic", topic, topic, nil, unread},
		{"to another session", own, "", payloadSet("direct_session_id", other), unread},
		{"whose one mention is of another session", own, "", payloadSet("mentions", []any{with(mention, others)}), unread},
		{"with a second mention", own, "", payloadSet("mentions", []any{mention, with(mention, others)}), unread},
		{"with an attempt to another session", own, "", func(_, payload, _ map[string]any) {
			payload["deliveries"] = append(payload["deliveries"].([]any), with(attempt, others))
		}, unread},
		{"whose delivery line is aimed at another session", own, "", deliverySet("target", "session:"+other), unread},
		{"whose delivery line is of another comment", own, "", deliverySet("comment_id", parentID), unread},
		{"whose delivery line has a key more", own, "", deliverySet("role", "tester"), unread},
		{"whose delivery line leaves attempt out", own, "", deliveryDrop("attempt"), unread},
		{"whose delivery line leaves mode out", own, "", deliveryDrop("mode"), unread},
		{"whose delivery line leaves comment_id out", own, "", deliveryDrop("comment_id"), unread},
		{"whose delivery line leaves target out", own, "", deliveryDrop("target"), unread},
		{"with a payload key no such frame carries", own, "", payloadSet("thread_logins", []string{"alice"}), unread},
		{"whose payload names an issue of the edge project", own, "", payloadSet("issue_key", issue), unread},
		{"whose payload names an issue of a project the token does not list", own, "", payloadSet("issue_key", "PUB-1"), unread},
		{"whose payload names a document by its id", own, "", payloadSet("artifact_id", documentID), unread},
		{"in an ask's thread", own, "", payloadSet("ask_id", parentID), unread},
		{"whose payload names a document by its name", own, "", payloadSet("artifact_name", "spec"), unread},
		{"whose broadcast is a number", own, "", payloadSet("broadcast_id", 5), unread},
		{"whose broadcast is an object", own, "", payloadSet("broadcast_id", map[string]any{"id": broadcastID}), unread},
		{"whose broadcast is a list", own, "", payloadSet("broadcast_id", []string{broadcastID}), unread},
		{"whose payload leaves issue_key out", own, "", payloadDrop("issue_key"), unread},
		{"whose payload leaves artifact_id out", own, "", payloadDrop("artifact_id"), unread},
		{"whose payload leaves ask_id out", own, "", payloadDrop("ask_id"), unread},
		{"whose payload leaves artifact_name out", own, "", payloadDrop("artifact_name"), unread},
		{"whose payload leaves broadcast_id out", own, "", payloadDrop("broadcast_id"), unread},
		{"whose event names a document", own, "", eventSet("artifact_id", documentID), unread},
		{"whose event names an issue by the empty string", own, "", eventSet("issue_key", ""), unread},
		{"whose event is of another type", own, "", eventSet("type", "comment.answered"), unread},
		{"whose event names a project the token does not list", own, "", eventSet("project", "PUB"), notHeld},
		{"while the token's project and another one protect it", own, "", eventSet(contracts.ProtectedProjectsField, []string{"PRIV", "PUB"}), notHeld},
		{"while it asks for the login of another project", own, "", eventSet(contracts.ProtectedProjectsField, []string{"login:PUB"}), notHeld},
		{"whose event names an issue of a project the token does not list", own, "", eventSet("issue_key", "PUB-1"), notHeld},
		{"whose event has a key no such frame carries", own, "", eventSet("thread_logins", "alice"), unread},
		{"whose event has a key no such frame carries, valued null", own, "", eventSet("comment", nil), unread},
		{"whose event leaves issue_key out", own, "", eventDrop("issue_key"), unread},
		{"whose event leaves artifact_id out", own, "", eventDrop("artifact_id"), unread},
	}

	type verdictCase struct {
		name    string
		subject string
		data    []byte
		want    frameVerdict
	}
	var cases []verdictCase
	for _, frame := range directPostFrames() {
		cases = append(cases,
			verdictCase{frame, own, post(frame), framePasses()},
			verdictCase{frame + ", on the session's new-form subject", contracts.AgentSubject("PRIV", payloadSession), post(frame), framePasses()},
			verdictCase{frame + ", on the session's Dispatch form of no project", "notifications.dispatch.agent._." + payloadSession, post(frame), framePasses()},
			verdictCase{frame + ", with the command that answers it", own, post(frame, directPostReplyWith), framePasses()},
			verdictCase{frame + textLeftOut, own, post(frame + textLeftOut), framePasses()})
		for _, row := range withheld {
			data := post(frame, row.change)
			if row.envelope != "" {
				data = withTopic(t, data, row.envelope)
			}
			cases = append(cases, verdictCase{frame + ", " + row.name, row.subject, data, row.want})
		}
	}
	cases = append(cases,
		verdictCase{"the attempt of a carried broadcast copy", own, post(carriedDirectPost, payloadSet("broadcast_id", broadcastID)), framePasses()},
		verdictCase{"the attempt of a carried reply", own, post(carriedDirectPost, directPostReply), framePasses()},
		verdictCase{"the attempt of a carried direct message to another session", own, post(carriedDirectPost, func(_, payload, delivery map[string]any) {
			payload["direct_session_id"] = other
			delivery["target"] = "session:" + other
		}), unread},
		verdictCase{"the attempt of a carried post to a role, on the role's subject", contracts.RoleSubject("PRIV", "tester"),
			withTopic(t, post(carriedDirectPost, func(_, payload, delivery map[string]any) {
				payload["direct_session_id"] = nil
				payload["mentions"] = []any{with(mention, map[string]any{"target": "role:PRIV:tester", "session_id": nil})}
				payload["deliveries"] = []any{with(attempt, map[string]any{"target": "role:PRIV:tester", "session_id": nil, "state": "pending"})}
				delivery["attempt"], delivery["target"] = 1, "role:PRIV:tester"
			}), contracts.RoleSubject("PRIV", "tester")), unread},
		verdictCase{"control: a direct message of the release before direct posts", own, dispatchFrame(t, "a person's message in the session's own conversation"), framePasses()},
		verdictCase{"control: a comment of a listed project's issue", own, withPayload(t, dispatchFrame(t, issueComment),
			replacedIn(t, issueComment, payloadOf(t, dispatchFrame(t, issueComment)), `"body":"PRIV's comment"`, `"body":"@ses_v please look"`, 1)), framePasses()},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verdict := edgeFrameVerdict(nil, projects, storedScope(payloadSession, tc.subject, tc.data))
			if verdict != tc.want {
				t.Fatalf("edgeFrameVerdict(subject=%q, %s) = {action %d, reason %q}, want {action %d, reason %q}",
					tc.subject, tc.data, verdict.action, verdict.reason, tc.want.action, tc.want.reason)
			}
		})
	}
	for _, rule := range []struct {
		name    string
		verdict func(copyScope) frameVerdict
	}{
		{"the edge's rule", func(scope copyScope) frameVerdict { return edgeFrameVerdict(nil, projects, scope) }},
		{"the rule for private projects", func(scope copyScope) frameVerdict {
			return privateFrameVerdict(mailAccess{known: true, receives: []string{"INFRA"}},
				visible.PrivateList{State: visible.ListWhole, Projects: projects}, scope)
		}},
	} {
		for _, row := range []struct {
			name, origin string
			frame        string
			want         frameVerdict
			recipient    string
		}{
			{"a post to the session", own, longDirectPost, framePasses(), payloadSession},
			{"a post to another session", own, othersDirectPost, unread, ""},
			{"a post handed over from the session it names", contracts.LegacyAgentSubject(other), othersDirectPost, framePasses(), ""},
			{"a post handed over from a third session", contracts.LegacyAgentSubject("ses_third"), othersDirectPost, unread, ""},
		} {
			t.Run(rule.name+": "+row.name, func(t *testing.T) {
				for name, data := range map[string][]byte{
					"whole": post(row.frame), "with its text left out": post(row.frame + textLeftOut),
				} {
					verdict := rule.verdict(copyScopeOf(payloadSession, own, row.origin, data))
					if verdict.action != row.want.action || verdict.reason != row.want.reason {
						t.Fatalf("%s: verdict = {action %d, reason %q}, want {action %d, reason %q}",
							name, verdict.action, verdict.reason, row.want.action, row.want.reason)
					}
					if verdict.action != framePass {
						continue
					}
					shown := decodedPayload(t, verdict.data(data))
					stored := decodedPayload(t, data)
					if row.recipient == "" {
						stored["deliveries"].([]any)[0].(map[string]any)["session_id"] = nil
					}
					if !reflect.DeepEqual(shown, stored) {
						t.Errorf("%s: the session gets %v, want %v", name, shown, stored)
					}
				}
			})
		}
	}
}

func decodedPayload(t *testing.T, data []byte) map[string]any {
	t.Helper()
	text := frameprojects.Read(data)
	var payload map[string]any
	if err := json.Unmarshal(text.Event["payload"], &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

type eventIdentity struct {
	ID        int64     `json:"id"`
	Seq       int64     `json:"seq"`
	Type      string    `json:"type"`
	Project   string    `json:"project"`
	IssueKey  *string   `json:"issue_key"`
	CreatedAt time.Time `json:"created_at"`
}

func identityOf(t *testing.T, payload string) eventIdentity {
	t.Helper()
	var event eventIdentity
	if err := json.Unmarshal([]byte(payload), &event); err != nil {
		t.Fatal(err)
	}
	return event
}

func (event eventIdentity) equal(other eventIdentity) bool {
	return event.ID == other.ID && event.Seq == other.Seq && event.Type == other.Type && event.Project == other.Project &&
		reflect.DeepEqual(event.IssueKey, other.IssueKey) && event.CreatedAt.Equal(other.CreatedAt)
}

func documentVersion(t *testing.T, kind, event string) map[string]any {
	t.Helper()
	var read struct {
		Payload struct {
			Version  map[string]any `json:"version"`
			Artifact struct {
				Versions []map[string]any `json:"versions"`
			} `json:"artifact"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(event), &read); err != nil {
		t.Fatal(err)
	}
	member, versions := "artifact.versions", read.Payload.Artifact.Versions
	if kind == "artifact.version" {
		member, versions = "version", []map[string]any{read.Payload.Version}
	}
	if len(versions) != 1 || versions[0] == nil {
		t.Fatalf("the %s holds %v in %s, want one version: %s", kind, versions, member, event)
	}
	return versions[0]
}

func TestEdgeProjectsHiddenAttributionWithoutDroppingReadableEvents(t *testing.T) {
	t.Parallel()
	const privateSession = "session-private-writer"
	private := actorNamed(t, "session-private-writer of PRIV, through PRIV's daemon").decoded(t)
	local := actorNamed(t, "session-source-writer of PUB").decoded(t)
	person := decodedJSON(t, personJSON)
	for _, kind := range []string{
		"artifact.created", "artifact.version", "artifact.renamed", "artifact.removed", "artifact.approved", "artifact.changes_requested", "document.retired",
		"workflow.task.changed", "workflow.report.accepted", "handoff.recorded", "step.recorded", "plan.recorded",
		"ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.handed_back", "ask.asked_of", "ask.anchor_refreshed",
	} {
		t.Run(kind, func(t *testing.T) {
			subject := contracts.LegacyAgentSubject(payloadSession)
			var envelope contracts.Envelope
			if err := json.Unmarshal(dispatchFrame(t, kind+" on PUB-1, attributed to a session of PRIV"), &envelope); err != nil {
				t.Fatal(err)
			}
			envelope.SourceSession = privateSession
			data := []byte(payloadJSON(t, envelope))
			before := string(data)
			event := identityOf(t, envelope.Payload)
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
					Actor   any `json:"actor"`
					Payload struct {
						Artifact struct {
							CreatedBy any `json:"created_by"`
						} `json:"artifact"`
						Version    json.RawMessage `json:"version"`
						Detail     string          `json:"detail"`
						Diff       string          `json:"diff"`
						Actor      any             `json:"actor"`
						Reason     string          `json:"reason"`
						Superseded *struct {
							ReviewID   string `json:"review_id"`
							ApprovedBy any    `json:"approved_by"`
						} `json:"superseded_approval"`
						Author   any    `json:"author"`
						Question string `json:"question"`
					} `json:"payload"`
				}
				if err := json.Unmarshal([]byte(got.Payload), &published); err != nil {
					t.Fatal(err)
				}
				if shown := identityOf(t, got.Payload); !shown.equal(event) || shown.Type != kind || shown.Project != "PUB" ||
					shown.IssueKey == nil || *shown.IssueKey != "PUB-1" {
					t.Fatalf("event identity changed: %s", got.Payload)
				}
				wantActor := any(private)
				if reader.hidden {
					wantActor = map[string]any{"kind": "system", "id": contracts.DispatchHiddenWorkflowActorID}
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
					if kind == "artifact.version" {
						if published.Payload.Diff != "Readable change" {
							t.Fatal("version lost its diff")
						}
					} else if !reflect.DeepEqual(published.Payload.Artifact.CreatedBy, wantActor) {
						t.Errorf("snapshot creator=%+v want=%+v", published.Payload.Artifact.CreatedBy, wantActor)
					}
					want := documentVersion(t, kind, envelope.Payload)
					want["authors"] = []any{private, local, person}
					if reader.hidden {
						want["authors"] = []any{local, person}
					}
					if version := documentVersion(t, kind, got.Payload); version["number"] != float64(7) || !reflect.DeepEqual(version, want) {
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
			if string(data) != before {
				t.Fatal("projection mutated the stored frame or attribution")
			}
		})
	}
}

func TestEdgeProjectsApprovalFollowerIdentitiesAndSummaries(t *testing.T) {
	t.Parallel()
	const fresh = "an ask's follower ses_v, by alice"
	private := actorNamed(t, "private-renewer of PRIV")
	daemon := actorNamed(t, "legion-daemon:PRIV of no project")
	delegated := actorNamed(t, "delegated-renewer of PUB, through PRIV's daemon")
	unplaced := actorNamed(t, "unplaced-renewer of no project")
	user := actorNamed(t, "a person of PRIV, through PRIV's daemon")
	own := contracts.LegacyAgentSubject(payloadSession)
	for _, kind := range []string{"ask.follower_added", "ask.follower_removed"} {
		t.Run(kind, func(t *testing.T) {
			targeted := dispatchFrame(t, kind+" on PUB-1, sent to one session")
			var written struct {
				Event json.RawMessage `json:"event"`
			}
			if err := json.Unmarshal([]byte(payloadOf(t, targeted)), &written); err != nil {
				t.Fatal(err)
			}
			routed := withPayload(t, targeted, string(written.Event))
			for _, projects := range [][]string{{"PUB"}, {"PUB", "PRIV"}} {
				shown := func(data []byte) (contracts.Envelope, map[string]json.RawMessage) {
					verdict := edgeFrameVerdict(nil, projects, storedScope(payloadSession, own, data))
					if verdict.action != framePass {
						t.Fatalf("a readable follower frame was withheld from a reader of %v: %+v", projects, verdict)
					}
					var envelope contracts.Envelope
					if err := json.Unmarshal(verdict.data(data), &envelope); err != nil {
						t.Fatal(err)
					}
					envelope.Payload = ""
					return envelope, frameprojects.Read(verdict.data(data)).Event
				}
				envelope, event := shown(targeted)
				wantEnvelope, wantEvent := shown(routed)
				if !reflect.DeepEqual(envelope, wantEnvelope) || payloadJSON(t, event) != payloadJSON(t, wantEvent) {
					t.Errorf("a reader of %v gets %+v %s from the targeted follower frame, want what the routed one shows: %+v %s",
						projects, envelope, payloadJSON(t, event), wantEnvelope, payloadJSON(t, wantEvent))
				}
			}
			for _, shape := range []string{"retained", "question", "approval", "fresh"} {
				t.Run(shape, func(t *testing.T) {
					for _, row := range []struct {
						name         string
						actor, by    dispatchActor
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
							fields := map[string]any{
								"ask_id": "readable-ask", "session_id": row.target, "by": row.by, "detail": "Readable detail",
								"author": private, "edited_by": private, "ask_sessions": []string{"unclassified-recipient"},
							}
							if shape == "question" || shape == "approval" {
								fields["kind"] = shape
							}
							payload := payloadJSON(t, fields)
							if shape == "fresh" {
								payload = replacedIn(t, fresh, dispatchPayload(t, fresh), `"session_id":"`+payloadSession+`"`, `"session_id":`+payloadJSON(t, row.target), 1)
								payload = replacedIn(t, fresh, payload, `"by":`+personJSON, `"by":`+payloadJSON(t, row.by), 1)
							}
							for _, subject := range []string{contracts.DispatchIssueSubject("PUB", "PUB-1", kind), own} {
								data := withActor(t, dispatchEventFrame(t, "PUB", kind, json.RawMessage(payload), subject, ""), row.actor)
								var envelope contracts.Envelope
								if err := json.Unmarshal(data, &envelope); err != nil {
									t.Fatal(err)
								}
								event := identityOf(t, envelope.Payload)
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
											copied, reader := storedScope(payloadSession, subject, data).copied, visible.Reader{Session: payloadSession}
											named, err := copied.ProjectFacts(reader)
											text := copied.TextFor(reader)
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
										var gotPayload map[string]json.RawMessage
										if err := json.Unmarshal(published.Event["payload"], &gotPayload); err != nil {
											t.Fatal(err)
										}
										shown := func(actor dispatchActor, hidden bool) string {
											switch {
											case authorized:
												return payloadJSON(t, actor)
											case hidden:
												return systemActorJSON
											}
											return strings.Replace(payloadJSON(t, actor), `"act":{"session":"`+daemon.ID+`"}`, `"act":{"session":"dispatch"}`, 1)
										}
										wantPayload := map[string]json.RawMessage{}
										if err := json.Unmarshal([]byte(payload), &wantPayload); err != nil {
											t.Fatal(err)
										}
										wantPayload["by"] = json.RawMessage(shown(row.by, row.hideBy))
										delete(wantPayload, "session_id")
										if _, listed := wantPayload["ask_sessions"]; listed {
											wantPayload["ask_sessions"] = json.RawMessage(`[]`)
											if !authorized {
												wantPayload["author"] = json.RawMessage(systemActorJSON)
												wantPayload["edited_by"] = json.RawMessage(systemActorJSON)
											}
										}
										if !reflect.DeepEqual(decodedJSON(t, string(published.Event["actor"])), decodedJSON(t, shown(row.actor, row.hideActor))) ||
											payloadJSON(t, gotPayload) != payloadJSON(t, wantPayload) {
											t.Fatalf("follower attribution or readable content changed: %s", got.Payload)
										}
										wantSource, wantSummary := envelope.SourceSession, "PUB-1 "+strings.ReplaceAll(kind, ".", " ")
										if !authorized && row.hideActor {
											wantSource = ""
										}
										if got.SourceSession != wantSource || got.PayloadSummary != wantSummary {
											t.Fatalf("follower source or summary=%+v want source=%q summary=%q", got, wantSource, wantSummary)
										}
										if !identityOf(t, payloadJSON(t, published.Event)).equal(event) || got.EventID != envelope.EventID ||
											got.SourceEventID != envelope.SourceEventID || got.DedupeKey != envelope.DedupeKey ||
											got.Topic != envelope.Topic || got.IssuedAt != envelope.IssuedAt || got.TraceID != envelope.TraceID ||
											got.Role != envelope.Role || got.InReplyTo != envelope.InReplyTo || got.ExpectsReply != envelope.ExpectsReply {
											t.Fatalf("follower event or delivery identity changed: %+v", got)
										}
										if published.Delivery != nil {
											t.Fatalf("routed follower acquired a targeted delivery: %s", published.Delivery)
										}
										if string(data) != before {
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
		"ask_sessions":       []string{follower, "visible-follower", payloadSession},
		"approval_followers": map[string]dispatchActor{follower: actorNamed(t, follower+" of PRIV")},
	}
	subject := contracts.LegacyAgentSubject(payloadSession)
	data := dispatchEventFrame(t, "PUB", "comment.created", payload, subject, "")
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

func TestListenerScopesSourceSessionWithTheWorkflowActor(t *testing.T) {
	t.Parallel()
	const foreignSession = "legion-daemon:PRIV"
	subject := contracts.LegacyAgentSubject(payloadSession)
	for _, kind := range []string{"workflow.task.changed", "plan.recorded"} {
		t.Run(kind, func(t *testing.T) {
			var original contracts.Envelope
			if err := json.Unmarshal(dispatchFrame(t, kind+" on PUB-1, by PRIV's daemon"), &original); err != nil {
				t.Fatal(err)
			}
			original.SourceSession = foreignSession
			data := []byte(payloadJSON(t, original))
			for _, reader := range []struct {
				name     string
				projects []string
				approved bool
			}{{"source reader", []string{"PUB"}, false}, {"taking team reader", []string{"PUB", "PRIV"}, true}} {
				t.Run(reader.name, func(t *testing.T) {
					verdict := edgeFrameVerdict(nil, reader.projects, storedScope(payloadSession, subject, data))
					if verdict.action != framePass {
						t.Fatalf("public workflow event was withheld: %+v", verdict)
					}
					delivered := data
					if verdict.projected != nil {
						delivered = *verdict.projected
					}
					var envelope contracts.Envelope
					if err := json.Unmarshal(delivered, &envelope); err != nil {
						t.Fatal(err)
					}
					var read struct {
						Actor struct {
							Kind string `json:"kind"`
							ID   string `json:"id"`
						} `json:"actor"`
						Payload map[string]string `json:"payload"`
					}
					if err := json.Unmarshal([]byte(envelope.Payload), &read); err != nil {
						t.Fatal(err)
					}
					if read.Payload["issue"] != "PUB-1" || read.Payload["work"] != "completed" {
						t.Errorf("public result changed: %v", read.Payload)
					}
					if reader.approved {
						if read.Actor.ID != foreignSession || envelope.SourceSession != foreignSession {
							t.Errorf("authorized actor or source session missing: %+v / %q", read.Actor, envelope.SourceSession)
						}
					} else {
						if read.Actor.Kind != "system" || read.Actor.ID == foreignSession {
							t.Errorf("public reader saw the nested private actor: %+v", read.Actor)
						}
						if envelope.SourceSession != "" {
							t.Errorf("public reader saw private source_session %q", envelope.SourceSession)
						}
					}
				})
			}
		})
	}
}

func TestASmallCopyHidesAPrivateProjectsWriterAsTheWholeCopyDoes(t *testing.T) {
	t.Parallel()
	const privateWriter = "ses_private_writer"
	subject := contracts.LegacyAgentSubject(payloadSession)
	for _, writer := range []string{"named by its project", "named by the session it acts through"} {
		t.Run(writer, func(t *testing.T) {
			frame := "workflow.task.changed on PUB-1, by a session of PRIV " + writer
			for name, data := range map[string][]byte{"the whole copy": dispatchFrame(t, frame), "the small copy": dispatchFrame(t, frame+textLeftOut)} {
				if stored := payloadOf(t, data); !strings.Contains(stored, privateWriter) || !strings.Contains(stored, "PRIV") {
					t.Fatalf("UNKNOWN: %s names no writer of PRIV: %s", name, stored)
				}
				verdict := edgeFrameVerdict(nil, []string{"PUB"}, storedScope(payloadSession, subject, data))
				if verdict.action != framePass || verdict.projected == nil {
					t.Fatalf("%s is judged {action %d, reason %q, cut %t}, want it passed with its writer cut", name, verdict.action, verdict.reason, verdict.projected != nil)
				}
				var shown contracts.Envelope
				if err := json.Unmarshal(*verdict.projected, &shown); err != nil {
					t.Fatalf("decode %s: %v", name, err)
				}
				if strings.Contains(shown.Payload, privateWriter) || strings.Contains(shown.Payload, "PRIV") {
					t.Errorf("%s shows a reader without the project its writer: %s", name, shown.Payload)
				}
			}
		})
	}
}

func TestListenerProjectsPrivateDocumentEventAttribution(t *testing.T) {
	t.Parallel()
	writer := map[string]any{"kind": "session", "id": "session-private-document-writer", "project": "PRIV", "proven": true}
	sourceAuthor := map[string]any{"kind": "session", "id": "session-source-document-writer", "project": "PUB", "proven": true}
	for _, fixture := range []struct {
		kind                    string
		number                  float64
		summary                 any
		authors, limitedAuthors []any
	}{
		{"artifact.created", 1, nil, []any{writer}, []any{}},
		{"artifact.renamed", 1, nil, []any{writer}, []any{}},
		{"artifact.removed", 1, nil, []any{writer}, []any{}},
		{"artifact.version", 2, "Revised the plan.", []any{writer, sourceAuthor}, []any{sourceAuthor}},
	} {
		t.Run(fixture.kind, func(t *testing.T) {
			subject := contracts.DispatchIssueSubject("PUB", "PUB-1", fixture.kind)
			data := dispatchFrame(t, fixture.kind+" on PUB-1, by a session of PRIV")
			for _, reader := range []struct {
				name     string
				projects []string
				actor    map[string]any
				authors  []any
			}{
				{"has private project", []string{"PUB", "PRIV"}, writer, fixture.authors},
				{"has source project only", []string{"PUB"}, map[string]any{"kind": "system", "id": contracts.DispatchHiddenWorkflowActorID}, fixture.limitedAuthors},
			} {
				t.Run(reader.name, func(t *testing.T) {
					verdict := edgeFrameVerdict(nil, reader.projects, storedScope(payloadSession, subject, data))
					if verdict.action != framePass {
						t.Fatalf("public document event was withheld: %+v", verdict)
					}
					var envelope contracts.Envelope
					if err := json.Unmarshal(verdict.data(data), &envelope); err != nil {
						t.Fatal(err)
					}
					var read struct {
						ID      int64          `json:"id"`
						Type    string         `json:"type"`
						Actor   map[string]any `json:"actor"`
						Payload struct {
							ArtifactID string `json:"artifact_id"`
							Artifact   struct {
								ID        string         `json:"id"`
								CreatedBy map[string]any `json:"created_by"`
							} `json:"artifact"`
						} `json:"payload"`
					}
					if err := json.Unmarshal([]byte(envelope.Payload), &read); err != nil {
						t.Fatal(err)
					}
					id := read.Payload.ArtifactID
					if fixture.kind != "artifact.version" {
						id = read.Payload.Artifact.ID
						if !reflect.DeepEqual(read.Payload.Artifact.CreatedBy, reader.actor) {
							t.Errorf("artifact creator = %+v, want %+v", read.Payload.Artifact.CreatedBy, reader.actor)
						}
					}
					if read.ID != 41 || read.Type != fixture.kind || id != documentID {
						t.Fatalf("the public document event changed: %s", envelope.Payload)
					}
					if !reflect.DeepEqual(read.Actor, reader.actor) {
						t.Errorf("event actor = %+v, want %+v", read.Actor, reader.actor)
					}
					want := documentVersion(t, fixture.kind, payloadOf(t, data))
					want["authors"] = reader.authors
					version := documentVersion(t, fixture.kind, envelope.Payload)
					if version["number"] != fixture.number || version["summary"] != fixture.summary || !reflect.DeepEqual(version, want) {
						t.Errorf("version = %v, want number %v and summary %v in %v", version, fixture.number, fixture.summary, want)
					}
				})
			}
		})
	}
}
