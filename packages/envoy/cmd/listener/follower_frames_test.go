package main

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
)

const (
	personJSON      = `{"kind":"user","id":"alice"}`
	systemActorJSON = `{"kind":"system","id":"dispatch"}`
)

var hiddenWriter = model.Actor{Kind: "session", ID: "private-writer", Project: new("PRIV"), Owner: new("private-owner")}

type frameJudge func(subject string, data []byte) frameVerdict

func publicSessionRig(t *testing.T) *privateRig {
	t.Helper()
	rig := newPrivateRig(t)
	if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{
		MachineID: "test-machine", Projects: []string{"PUB"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	return rig
}

func relayFrames(rig *privateRig, private *privateProjects) frameJudge {
	relays := &sessionRelays{sessions: rig.deps.sessions, private: private}
	return func(subject string, data []byte) frameVerdict {
		return relays.privateWithholds(payloadSession, bus.SessionMessage{Subject: subject, Data: data})
	}
}

func edgeFrames(projects ...string) frameJudge {
	return func(subject string, data []byte) frameVerdict {
		return edgeFrameVerdict(nil, projects, storedScope(payloadSession, subject, data))
	}
}

func readFrame(t *testing.T, data []byte) (envelope, event map[string]any, payload any) {
	t.Helper()
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	text, _ := envelope["payload"].(string)
	if err := json.Unmarshal([]byte(text), &event); err != nil {
		t.Fatal(err)
	}
	payload = event["payload"]
	delete(envelope, "payload")
	delete(event, "payload")
	return envelope, event, payload
}

func decodedJSON(t *testing.T, text string) any {
	t.Helper()
	var value any
	if err := json.Unmarshal([]byte(text), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func TestADirectMessageHidesItsWriterOfAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := publicSessionRig(t)
	own := contracts.LegacyAgentSubject(payloadSession)
	written := message("", "Readable message", "session:"+payloadSession)
	written.Author = hiddenWriter
	event := apiEvent("", "message.created", written)
	event.Actor = hiddenWriter
	data := sent(t, event, map[string]any{"attempt": 1, "mode": "steer"}, "m-1:steer", "")
	for _, reader := range []struct {
		name  string
		hides bool
		judge frameJudge
	}{
		{"nothing private", false, relayFrames(rig, listedCopy())},
		{"a private project", true, relayFrames(rig, listedCopy("PRIV"))},
		{"an edge listener", true, edgeFrames("PUB")},
		{"an edge listener of both projects", false, edgeFrames("PUB", "PRIV")},
	} {
		t.Run(reader.name, func(t *testing.T) {
			verdict := reader.judge(own, data)
			if verdict.action != framePass {
				t.Fatalf("the session's own message was withheld: %+v", verdict)
			}
			output := verdict.data(data)
			if !reader.hides {
				if !bytes.Equal(output, data) {
					t.Fatalf("a message whose writer is visible changed: %s", output)
				}
				return
			}
			var got, want contracts.Envelope
			if err := json.Unmarshal(output, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &want); err != nil {
				t.Fatal(err)
			}
			if !contracts.DispatchPayloadIsEvent([]byte(got.Payload)) {
				t.Fatalf("a host no longer reads the message: %s", got.Payload)
			}
			shown := strings.ReplaceAll(want.Payload, payloadJSON(t, hiddenWriter), systemActorJSON)
			if shown == want.Payload || !reflect.DeepEqual(decodedJSON(t, got.Payload), decodedJSON(t, shown)) {
				t.Fatalf("got %s, want the message with its writer hidden: %s", got.Payload, shown)
			}
			got.Payload, want.Payload = "", ""
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the message's envelope changed: %+v, want %+v", got, want)
			}
		})
	}
}
