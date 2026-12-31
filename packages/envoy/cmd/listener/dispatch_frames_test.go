package main

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

const dispatchFramesFile = "testdata/dispatch-frames.json"

const (
	dispatchRequestTarget = "ses_fixture_target"
	dispatchRequestRole   = "fixture-role"
)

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
		Reads  string `json:"reads"`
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

func loadDispatchFrames(t *testing.T) dispatchFrames {
	t.Helper()
	frames, err := readDispatchFrames()
	if err != nil {
		t.Fatalf("read %s: %v", dispatchFramesFile, err)
	}
	return frames
}

func dispatchFrame(t *testing.T, name string) []byte {
	t.Helper()
	frame, ok := loadDispatchFrames(t).Frames[name]
	if !ok {
		t.Fatalf("%s holds no frame %q", dispatchFramesFile, name)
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

func childEventFrame(t *testing.T, kind, parent, child string) []byte {
	t.Helper()
	return dispatchFrame(t, kind+" on "+parent+", naming the child "+child)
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
	item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	return []byte(payloadJSON(t, item))
}
