package main

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const payloadSession = "ses_v"

// dispatchFramesFile holds frames and events as Dispatch's own types write them, the keys two of
// those types can write, and the requests Dispatch's envoy client makes of the listener: a test of
// Dispatch's (TestTheListenersDispatchFramesAreWhatDispatchWrites in internal/dispatch/envoy)
// writes it, and fails once Dispatch writes otherwise, so the tests here judge the frames and
// answer the requests Dispatch makes now. testdata/README.md says how to write it again.
const dispatchFramesFile = "testdata/dispatch-frames.json"

// dispatchRequestTarget and dispatchRequestRole are the session and the role each request of
// dispatchFramesFile names, which a test puts its own in place of (listenerRig.dispatchRequest).
const (
	dispatchRequestTarget = "ses_fixture_target"
	dispatchRequestRole   = "fixture-role"
)

// dispatchFrames is the whole of dispatchFramesFile.
type dispatchFrames struct {
	EventKeys        []string          `json:"event_keys"`
	MessageEventKeys []string          `json:"message_event_keys"`
	Frames           map[string]string `json:"frames"`
	Events           map[string]string `json:"events"`
	QueuedMessage    struct {
		TargetSession  string                 `json:"target_session"`
		IdempotencyKey string                 `json:"idempotency_key"`
		Source         string                 `json:"source"`
		Text           string                 `json:"text"`
		Payload        *string                `json:"payload"`
		Urgency        string                 `json:"urgency"`
		ExpectsReply   contracts.ExpectsReply `json:"expects_reply"`
	} `json:"queued_message"`
	Requests map[string]struct {
		Method string `json:"method"`
		Target string `json:"target"`
		Body   string `json:"body"`
	} `json:"requests"`
}

var readDispatchFrames = sync.OnceValues(func() (dispatchFrames, error) {
	var frames dispatchFrames
	data, err := os.ReadFile(dispatchFramesFile)
	if err != nil {
		return frames, err
	}
	return frames, json.Unmarshal(data, &frames)
})

// loadDispatchFrames is dispatchFramesFile, read once for the package's tests.
func loadDispatchFrames(t *testing.T) dispatchFrames {
	t.Helper()
	frames, err := readDispatchFrames()
	if err != nil {
		t.Fatalf("read %s: %v", dispatchFramesFile, err)
	}
	return frames
}

// dispatchFrame is the frame dispatchFramesFile holds under name, as the bytes Dispatch sent.
func dispatchFrame(t *testing.T, name string) []byte {
	t.Helper()
	frame, ok := loadDispatchFrames(t).Frames[name]
	if !ok {
		t.Fatalf("%s holds no frame %q", dispatchFramesFile, name)
	}
	return []byte(frame)
}

// dispatchEventJSON is the event dispatchFramesFile holds under name, as Dispatch marshals it.
func dispatchEventJSON(t *testing.T, name string) string {
	t.Helper()
	event, ok := loadDispatchFrames(t).Events[name]
	if !ok {
		t.Fatalf("%s holds no event %q", dispatchFramesFile, name)
	}
	return event
}

// payloadJSON is v as Dispatch marshals it.
func payloadJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// readdressed is the frame dispatchFramesFile holds under name, on topic in place of
// payloadSession's agent subject. The outbox's copies of one event differ in their topic alone
// (TestTwoSessionsCopiesOfAnEventDifferOnlyInTheirTopic in internal/dispatch/outbox), so the
// readdressed frame is the one Dispatch writes to topic. A frame that names payloadSession
// anywhere but its topic, its dedupe key or its payload among them, is refused: a new topic
// would leave that name behind.
func readdressed(t *testing.T, name, topic string) []byte {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(dispatchFrame(t, name), &item); err != nil {
		t.Fatal(err)
	}
	own := item.Topic
	item.Topic = ""
	if rest := payloadJSON(t, item); own != contracts.LegacyAgentSubject(payloadSession) || strings.Contains(rest, payloadSession) {
		t.Fatalf("frame %q is on %s and holds %.300s: only a frame on %s's agent subject that names no session elsewhere can be readdressed",
			name, own, rest, payloadSession)
	}
	item.Topic = topic
	return []byte(payloadJSON(t, item))
}

// withPayload is frame, an envelope, with its payload replaced by payload.
func withPayload(t *testing.T, frame []byte, payload string) []byte {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(frame, &item); err != nil {
		t.Fatal(err)
	}
	item.Payload = payload
	return []byte(payloadJSON(t, item))
}

// payloadOf is frame's payload.
func payloadOf(t *testing.T, frame []byte) string {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(frame, &item); err != nil {
		t.Fatal(err)
	}
	return item.Payload
}

// childEventFrame is the outbox's copy of the kind event Dispatch appends on the issue parent for
// its child, on the parent's subject, as dispatchFramesFile holds it.
func childEventFrame(t *testing.T, kind, parent, child string) []byte {
	t.Helper()
	return dispatchFrame(t, kind+" on "+parent+", naming the child "+child)
}

func TestTheEdgeRequiresBothProjectsOfAChildEvent(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"child.status", "child.added", "child.removed"} {
		t.Run(kind, func(t *testing.T) {
			subject := contracts.DispatchIssueSubject("PRIV", "PRIV-1", kind)
			other := childEventFrame(t, kind, "PRIV-1", "OTHER-2")
			for _, row := range []struct {
				name     string
				data     []byte
				projects []string
				want     frameVerdict
			}{
				{"only parent", other, []string{"PRIV"}, frameDrops(withheldProjectNotHeld)},
				{"both", other, []string{"PRIV", "OTHER"}, framePasses()},
				{"same project", childEventFrame(t, kind, "PRIV-1", "PRIV-2"), []string{"PRIV"}, framePasses()},
				{"unreadable child", withPayload(t, other, strings.Replace(payloadOf(t, other), `"child_key":"OTHER-2"`, `"child_key":"not-an-issue"`, 1)),
					[]string{"PRIV", "OTHER"}, frameDrops(withheldDispatchProjectUnread)},
			} {
				if got := edgeFrameVerdict(nil, payloadSession, row.projects, subject, row.data); got != row.want {
					t.Errorf("%s: verdict %+v, want %+v", row.name, got, row.want)
				}
			}
		})
	}
}

// TestEdgeFrameVerdictPassesADispatchFrameOnlyOfAListedProject holds the edge's frame rule to the
// project of the Dispatch event a frame carries (dispatchFrameWithheld, dispatchEventProjects).
// Dispatch sends an issue's event to a session by the session's name - the owner route, the
// claimant, a primary document's author, an author route, a follower, the previous claimant, a
// mention (the API's send, and the outbox's copy to a session whose mention failed), a targeted
// message and a role forward - on the session's own agent subject or on the role's lane, under a
// topic that names the session or the lane and no project. Each kind is the frame Dispatch builds
// from its own model types (the outbox's envelope with its topic set to the destination, or the
// API's send through contracts.AgentSendEnvelope, with the event it carries), as
// dispatchFramesFile holds it, once with another project's event, which is withheld, and once with
// the token's project's, which passes. The mention and targeted-message frames carry an issue's
// event with an empty project, as Dispatch sends them, so their project is the one the issue key
// names. A payload the plugin does not read as an event, one with no project, one whose project
// and issue key disagree, and a key of the payload that readers disagree on are withheld; a frame
// of another source passes by its topic whatever its payload says.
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
			// A mention in a comment on a project document, as the API sends it, first and again:
			// the event names the document's project on every send (#4683: the first send's event
			// is the one appended under the document's owner, and a re-send reads that event back
			// with its project, loadCommentCreatedEvent), so the document's project decides it.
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
		// What the edge reads must be what the plugin shows: a payload the plugin shows no event
		// of (readDispatchPayload) is withheld, so no field the edge reads beside or around the
		// event decides a frame the plugin shows otherwise.
		row{"the token's project beside another project's nested event, which the plugin reads as no event",
			ownWith(`{"event":` + pubEvent + `,"project":"PRIV","issue_key":"PRIV-1"}`), unread},
		row{"a targeted frame with a misspelt delivery line and the token's project beside it",
			withPayload(t, privMessage, `{"delivery":{"attempt":1},"event":`+dispatchEventJSON(t, "edge: PUB's issue message event, as the API's frame carries it")+`,"project":"PRIV"}`), unread},
		row{"a targeted frame of the token's project with a third key beside event and delivery",
			withPayload(t, privMessage, strings.Replace(privMessagePayload, `"delivery":`, `"project":"PUB","delivery":`, 1)), unread},
		row{"an event of the token's project whose payload is no object, which the plugin reads as no event",
			ownWith(strings.Replace(privEvent, `"payload":{`, `"payload":"PUB","x":{`, 1)), unread},
		row{"a targeted message of the token's project carrying a comment's delivery line",
			dispatchFrame(t, "a targeted message of the token's project carrying a comment's delivery line"), unread},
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
			verdict := edgeFrameVerdict(nil, payloadSession, projects, own, tc.data)
			if verdict != tc.want {
				t.Fatalf("edgeFrameVerdict(subject=%q, %s) = {action %d, reason %q}, want {action %d, reason %q}",
					own, tc.data, verdict.action, verdict.reason, tc.want.action, tc.want.reason)
			}
		})
	}
}

// TestEdgeFrameVerdictPassesAPersonsMessageInTheSessionsOwnConversation holds the edge's frame
// rule to a message that names no project (dispatchDirectMessage): a person's message to the
// session in its own conversation (POST /api/v1/agents/{session_id}/messages, the dashboard's
// conversation send, a broadcast's copy), which belongs to no issue, passes on the session's own
// agent subject, as Dispatch's API delivers it (finishPendingMessageDelivery). The outbox sends no
// copy of such a message, or of a reply in such a conversation (its batch reads an event with no
// owner alone and finds it no destination). A message aimed at another session or in another
// session's thread, one carrying a key no direct message carries, one on a role's lane, and a
// comment's mention on a project document whose event names no project - the frame the API's
// re-send built before #4683, when loadCommentCreatedEvent read the events row's own project,
// which a document's event leaves empty - are withheld, as frames the edge cannot place in a
// project; the same mention with the document's project on its event, as the API sends it since
// #4683, is judged by that project. A listener that is no edge one holds such a frame only by the
// private rule (privateFrameProjects). Each frame is the one Dispatch builds, as dispatchFramesFile
// holds it.
func TestEdgeFrameVerdictPassesAPersonsMessageInTheSessionsOwnConversation(t *testing.T) {
	t.Parallel()
	own := contracts.LegacyAgentSubject(payloadSession)
	privLane := contracts.RoleTopicPrefix + "legion-priv-priv-1-tester"
	projects := []string{"PRIV"}
	unread := frameDrops(withheldDispatchProjectUnread)
	conversation := dispatchFrame(t, "a person's message in the session's own conversation")
	otherSessions := dispatchFrame(t, "a message on no issue aimed at another session")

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

		{"a message on no issue aimed at another session", own, otherSessions, unread},
		{"a reply in another session's thread", own, dispatchFrame(t, "a reply in another session's thread"), unread},
		{"a message on no issue with a key no direct message carries", own, dispatchFrame(t, "a message on no issue with a key no direct message carries"), unread},
		{"a message on no issue with its thread's logins", own, dispatchFrame(t, "a message on no issue with its thread's logins"), unread},
		{"a message on no issue on the token's role's lane", privLane, conversation, unread},
		{"a message on no issue on another session's subject", contracts.LegacyAgentSubject("ses_w"), conversation, unread},
		{"a message on no issue naming a document", own, dispatchFrame(t, "a message on no issue naming a document"), unread},
		{"a message on no issue whose delivery line names a mode and more", own, dispatchFrame(t, "a message on no issue whose delivery line names a mode and more"), unread},
		{"a message on no issue delivered as a comment's mention", own, dispatchFrame(t, "a message on no issue delivered as a comment's mention"), unread},
		{"a comment mention on the token's project's document whose event names no project (the re-send before #4683)", own,
			dispatchFrame(t, "a comment mention on the token's project's document whose event names no project"), unread},
		{"control: the same mention with the document's project on its event (as sent since #4683)", own,
			dispatchFrame(t, "a comment mention on the token's project's document whose event names its project"), framePasses()},
		{"control: the same mention on another project's document", own,
			dispatchFrame(t, "a comment mention on another project's document"), frameDrops(withheldProjectNotHeld)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			verdict := edgeFrameVerdict(nil, payloadSession, projects, tc.subject, tc.data)
			if verdict != tc.want {
				t.Fatalf("edgeFrameVerdict(subject=%q, %s) = {action %d, reason %q}, want {action %d, reason %q}",
					tc.subject, tc.data, verdict.action, verdict.reason, tc.want.action, tc.want.reason)
			}
		})
	}

	// A listener that is no edge one runs no frame rule (sessionRelays.edgeWithholds).
	t.Run("control: a message on no issue aimed at another session, at a listener that is no edge one", func(t *testing.T) {
		msg := bus.SessionMessage{Subject: own, Data: otherSessions}
		if verdict := (&sessionRelays{}).edgeWithholds(payloadSession, msg); verdict != framePasses() {
			t.Fatalf("edgeWithholds at a listener that is no edge one = {action %d, reason %q}, want a pass", verdict.action, verdict.reason)
		}
	})
}

// TestADirectMessagesKeysAreTheOnesDispatchWrites holds directMessageEventKeys and
// directMessageKeys, the keys dispatchDirectMessage lets a direct message carry, to the keys the
// types Dispatch writes the frame from (model.Event, model.MessageEventPayload) can write, as
// dispatchFramesFile holds them: every such key is on a list, or named here with why a delivery
// frame never carries it. A field added to either type changes the file (Dispatch's test of it
// fails until it is written again), and then fails this test until it is listed or named, so the
// rule cannot start withholding every direct message, or passing a key it never judged, unseen.
func TestADirectMessagesKeysAreTheOnesDispatchWrites(t *testing.T) {
	t.Parallel()
	excluded := map[string]string{
		"trees":                              "model.Event: filled only for a caller that sent Dispatch-Trees: 1 and on /ws/live frames",
		"references_changed":                 "model.ReferenceChangesPayload: a delivery frame carries model.ReferenceChanges{} (finishPendingMessageDelivery)",
		"references_changed_truncated":       "model.ReferenceChangesPayload: as references_changed",
		"references_changed_truncated_kinds": "model.ReferenceChangesPayload: as references_changed",
		"thread_logins":                      "model.MessageEventPayload: carried by message.created and message.answered events, absent on a delivery frame",
	}
	frames := loadDispatchFrames(t)
	for _, c := range []struct {
		name    string
		of      string
		keys    []string
		allowed []string
	}{
		{"the event", "model.Event", frames.EventKeys, directMessageEventKeys},
		{"the message", "model.MessageEventPayload", frames.MessageEventKeys, directMessageKeys},
	} {
		if len(c.keys) < 8 {
			t.Fatalf("%s: %s holds %d JSON keys of %s, too few to be the type's", c.name, dispatchFramesFile, len(c.keys), c.of)
		}
		for _, key := range c.keys {
			if _, named := excluded[key]; !named && !slices.Contains(c.allowed, key) {
				t.Errorf("%s: %s writes the key %q, which dispatchDirectMessage's list leaves out and this test names no reason for", c.name, c.of, key)
			}
		}
		for _, key := range c.allowed {
			if !slices.Contains(c.keys, key) {
				t.Errorf("%s: dispatchDirectMessage's list holds %q, which %s does not write", c.name, key, c.of)
			}
		}
	}
}
