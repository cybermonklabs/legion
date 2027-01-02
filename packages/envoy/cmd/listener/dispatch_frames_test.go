package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	dispatchFramesFile       = "testdata/dispatch-frames.json"
	dispatchOutboxFramesFile = "testdata/dispatch-outbox-frames.json"
)

const textLeftOut = ", its text left out"

const (
	dispatchRequestTarget = "ses_fixture_target"
	dispatchRequestRole   = "fixture-role"
)

type recordedRequest struct {
	Method string `json:"method"`
	Target string `json:"target"`
	Reads  string `json:"reads"`
	Body   string `json:"body"`
}

// earlierDispatchRequests are the role requests of a Dispatch that does not use the role service.
var earlierDispatchRequests = map[string]recordedRequest{
	"the lookup of a role": {Method: "GET", Target: "/v1/roles/" + dispatchRequestRole + "?include=unresponsive"},
	"a send for a role": {
		Method: "POST", Target: "/v1/messages/send", Reads: "key-taken",
		Body: `{"source":"dispatch","message":"a send for a role",` +
			`"payload":"{\"delivery\":{\"attempt\":1,\"mode\":\"steer\"},\"event\":{\"type\":\"comment.created\"}}",` +
			`"idempotency_key":"fixture-role-send:steer","target_session":"` + dispatchRequestTarget + `","role":"` + dispatchRequestRole + `"}`,
	},
}

type dispatchFrames struct {
	Frames        map[string]string `json:"frames"`
	Events        map[string]string `json:"events"`
	QueuedMessage struct {
		TargetSession  string                 `json:"target_session"`
		IdempotencyKey string                 `json:"idempotency_key"`
		Source         string                 `json:"source"`
		Text           string                 `json:"text"`
		Payload        *string                `json:"payload"`
		Urgency        string                 `json:"urgency"`
		ExpectsReply   contracts.ExpectsReply `json:"expects_reply"`
	} `json:"queued_message"`
	Requests     map[string]recordedRequest `json:"requests"`
	Actors       map[string]string          `json:"actors"`
	PayloadTypes map[string]string          `json:"payload_types"`
	Payloads     map[string]string          `json:"payloads"`
}

var readDispatchFrames = sync.OnceValues(func() (dispatchFrames, error) {
	var frames dispatchFrames
	var outbox map[string]string
	for file, into := range map[string]any{dispatchFramesFile: &frames, dispatchOutboxFramesFile: &outbox} {
		data, err := os.ReadFile(file)
		if err == nil {
			err = json.Unmarshal(data, into)
		}
		if err != nil {
			return frames, fmt.Errorf("read %s: %w", file, err)
		}
	}
	for name, frame := range outbox {
		if _, twice := frames.Frames[name]; twice {
			return frames, fmt.Errorf("%s and %s both hold the frame %q", dispatchFramesFile, dispatchOutboxFramesFile, name)
		}
		frames.Frames[name] = frame
	}
	maps.Copy(frames.Requests, earlierDispatchRequests)
	return frames, nil
})

func loadDispatchFrames(t *testing.T) dispatchFrames {
	t.Helper()
	frames, err := readDispatchFrames()
	if err != nil {
		t.Fatal(err)
	}
	return frames
}

func dispatchFrame(t *testing.T, name string) []byte {
	t.Helper()
	frame, ok := loadDispatchFrames(t).Frames[name]
	if !ok {
		t.Fatalf("neither %s nor %s holds a frame %q", dispatchFramesFile, dispatchOutboxFramesFile, name)
	}
	return []byte(frame)
}

func dispatchEventJSON(t *testing.T, name string) string {
	t.Helper()
	event, ok := loadDispatchFrames(t).Events[name]
	if !ok {
		t.Fatalf("%s holds no event %q", dispatchFramesFile, name)
	}
	return event
}

func readdressed(t *testing.T, name, session string) contracts.Envelope {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(dispatchFrame(t, name), &item); err != nil {
		t.Fatal(err)
	}
	if item.Topic != contracts.LegacyAgentSubject(payloadSession) || strings.Contains(item.Payload, payloadSession) {
		t.Fatalf("frame %q is on %s with payload %.200s: only a frame on %s's agent subject whose payload names no session can be readdressed",
			name, item.Topic, item.Payload, payloadSession)
	}
	item.Topic = contracts.LegacyAgentSubject(session)
	return item
}

func payloadOf(t *testing.T, frame []byte) string {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(frame, &item); err != nil {
		t.Fatal(err)
	}
	return item.Payload
}

type dispatchActor struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	written string
}

func (actor dispatchActor) MarshalJSON() ([]byte, error) { return []byte(actor.written), nil }

func (actor dispatchActor) decoded(t *testing.T) map[string]any {
	t.Helper()
	return decodedJSON(t, actor.written).(map[string]any)
}

func actorNamed(t *testing.T, name string) dispatchActor {
	t.Helper()
	written, ok := loadDispatchFrames(t).Actors[name]
	if !ok {
		t.Fatalf("%s holds no actor %q", dispatchFramesFile, name)
	}
	actor := dispatchActor{written: written}
	if err := json.Unmarshal([]byte(written), &actor); err != nil {
		t.Fatal(err)
	}
	return actor
}

func withActor(t *testing.T, frame []byte, actor dispatchActor) []byte {
	t.Helper()
	payload := payloadOf(t, frame)
	before, after, found := strings.Cut(payload, `"actor":`+personJSON)
	if !found {
		t.Fatalf("the frame's event is not alice's: %s", payload)
	}
	return withPayload(t, frame, before+`"actor":`+actor.written+after)
}

func dispatchPayload(t *testing.T, name string) string {
	t.Helper()
	payload, ok := loadDispatchFrames(t).Payloads[name]
	if !ok {
		t.Fatalf("%s holds no payload %q", dispatchFramesFile, name)
	}
	return payload
}

func undeliveredFrame(t *testing.T, notice string, projects ...string) (string, []byte) {
	t.Helper()
	return contracts.DispatchIssueSubject(notice, notice+"-1", "role.undelivered"),
		dispatchFrame(t, fmt.Sprintf("role.undelivered on %s-1, of an event of %q", notice, projects))
}

func secondIssueFrame(t *testing.T, kind, issue, second string) []byte {
	t.Helper()
	noun := "issue"
	if contracts.IsDispatchChildEvent(kind) {
		noun = "child"
	}
	return dispatchFrame(t, kind+" on "+issue+", naming the "+noun+" "+second)
}

func replacedIn(t *testing.T, name, payload, old, new string, count int) string {
	t.Helper()
	if got := strings.Count(payload, old); got != count {
		t.Fatalf("the payload of %s's frame %q holds %s %d times, want %d", dispatchFramesFile, name, old, got, count)
	}
	return strings.ReplaceAll(payload, old, new)
}

func dispatchComment(t *testing.T, project, body, topic, dedupeKey string) []byte {
	t.Helper()
	const name = "owner route: PRIV's issue event"
	var item contracts.Envelope
	if err := json.Unmarshal(dispatchFrame(t, name), &item); err != nil {
		t.Fatal(err)
	}
	item.Payload = replacedIn(t, name, item.Payload, `"issue_key":"PRIV-1"`, `"issue_key":`+payloadJSON(t, project+"-1"), 2)
	item.Payload = replacedIn(t, name, item.Payload, `"project":"PRIV"`, `"project":`+payloadJSON(t, project), 1)
	item.Payload = replacedIn(t, name, item.Payload, `"body":"PRIV's comment"`, `"body":`+payloadJSON(t, body), 1)
	item.Topic = topic
	if dedupeKey != "" {
		item.DedupeKey = dedupeKey
	}
	return []byte(payloadJSON(t, item))
}

func dispatchEventFrame(t *testing.T, project, kind string, payload any, topic, dedupeKey string) []byte {
	t.Helper()
	const name = "owner route: PRIV's issue event"
	var item contracts.Envelope
	if err := json.Unmarshal(dispatchFrame(t, name), &item); err != nil {
		t.Fatal(err)
	}
	head, rest, found := strings.Cut(item.Payload, `,"payload":{`)
	const tail = `,"quiet":false}`
	if !found || !strings.HasSuffix(rest, tail) {
		t.Fatalf("the payload of %s's frame %q does not end with its event's payload and its quiet member: %s", dispatchFramesFile, name, item.Payload)
	}
	head = replacedIn(t, name, head, `"issue_key":"PRIV-1"`, `"issue_key":`+payloadJSON(t, project+"-1"), 1)
	head = replacedIn(t, name, head, `"project":"PRIV"`, `"project":`+payloadJSON(t, project), 1)
	head = replacedIn(t, name, head, `"type":"comment.created"`, `"type":`+payloadJSON(t, kind), 1)
	item.Payload = head + `,"payload":` + payloadJSON(t, payload) + tail
	item.PayloadSummary, item.Topic = kind, topic
	if dedupeKey != "" {
		item.DedupeKey = dedupeKey
	}
	return []byte(payloadJSON(t, item))
}

func sentComment(t *testing.T, session, issue, body, target, key string) []byte {
	t.Helper()
	const name = "mention, the API's send: PRIV's comment"
	payload := payloadOf(t, dispatchFrame(t, name))
	payload = replacedIn(t, name, payload, `"issue_key":"PRIV-1"`, `"issue_key":`+payloadJSON(t, issue), 2)
	payload = replacedIn(t, name, payload, `"body":"PRIV's comment"`, `"body":`+payloadJSON(t, body), 1)
	payload = replacedIn(t, name, payload, `"target":"session:`+payloadSession+`"`, `"target":`+payloadJSON(t, target), 1)
	item := contracts.AgentSendEnvelope(session, key, contracts.Message{Source: "dispatch", Text: "approved, go ahead", Payload: &payload})
	return []byte(payloadJSON(t, item))
}

func personsSend(t *testing.T, session, target, issue, body, thread, key string) []byte {
	t.Helper()
	const name = "a person's message in the session's own conversation"
	var conversation contracts.Envelope
	if err := json.Unmarshal(dispatchFrame(t, name), &conversation); err != nil {
		t.Fatal(err)
	}
	payload := replacedIn(t, name, conversation.Payload, `"body":"Look at the build."`, `"body":`+payloadJSON(t, body), 1)
	payload = replacedIn(t, name, payload, `"target":"session:`+payloadSession+`"`, `"target":`+payloadJSON(t, "session:"+target), 1)
	if issue != "" {
		payload = replacedIn(t, name, payload, `"issue_key":null`, `"issue_key":`+payloadJSON(t, issue), 2)
	}
	if thread != "" {
		payload = replacedIn(t, name, payload, `"reply_block":null}`, `"reply_block":null,"thread_target":`+payloadJSON(t, "session:"+thread)+`}`, 1)
	}
	item := contracts.AgentSendEnvelope(session, key, contracts.Message{Source: "dispatch", Text: "approved, go ahead", Payload: &payload})
	return []byte(payloadJSON(t, item))
}
