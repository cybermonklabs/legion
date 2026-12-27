package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRestrictedPrivacyWithoutPrivateProjectsFiltersReferences(t *testing.T) {
	const payload = `{
		"title":"Visible title change",
		"references_changed":[
			{"kind":"issue","id":"ALPHA-2","ref":"dispatch://ALPHA-2"},
			{"kind":"ask","id":"00000000-0000-4000-8000-000000000731","artifact_id":"00000000-0000-4000-8000-000000000732"},
			{"kind":"issue","id":"BETA-2","ref":"dispatch://BETA-2"}
		]
	}`
	const restricted = `{
		"title":"Visible title change",
		"references_changed":[
			{"kind":"issue","id":"ALPHA-2","ref":"dispatch://ALPHA-2"},
			{"kind":"issue","id":"BETA-2","ref":"dispatch://BETA-2"}
		]
	}`
	checkPrivatePublicRelay(t, "issue.updated", payload, restricted,
		"00000000-0000-4000-8000-000000000731", "00000000-0000-4000-8000-000000000732")
}

func TestRestrictedPrivacyWithoutPrivateProjectsFiltersUnknownReply(t *testing.T) {
	const payload = `{
		"id":"00000000-0000-4000-8000-000000000741",
		"issue_key":"ALPHA-1",
		"author":{"kind":"user","id":"alice"},
		"body":"Visible reply body",
		"reply_block":{
			"node":"comment/00000000-0000-4000-8000-000000000742#b2",
			"block_id":"b2",
			"text":"hidden-source-excerpt-0742",
			"quote":"hidden-source-quote-0742",
			"occurrence":3,
			"removed":false
		}
	}`
	const restricted = `{
		"id":"00000000-0000-4000-8000-000000000741",
		"issue_key":"ALPHA-1",
		"author":{"kind":"user","id":"alice"},
		"body":"Visible reply body",
		"reply_block":{
			"node":"comment/00000000-0000-4000-8000-000000000742#b2",
			"block_id":"b2",
			"text":"",
			"removed":false
		}
	}`
	checkPrivatePublicRelay(t, "comment.created", payload, restricted,
		"hidden-source-excerpt-0742", "hidden-source-quote-0742")
}

func checkPrivatePublicRelay(t *testing.T, kind, payload, restricted string, hidden ...string) {
	t.Helper()
	for _, row := range []struct {
		name   string
		answer string
		want   string
	}{
		{"restricted", bus.PrivacyAnswerRestricted, restricted},
		{"open", bus.PrivacyAnswerOpen, payload},
	} {
		t.Run(row.name, func(t *testing.T) {
			fake := clocktest.New(time.Now())
			rig := newPrivateRigWith(t, privateRigOptions{now: fake.Now})
			storePrivacyAnswer(t, rig.harness.client, row.answer)
			answer := newPrivacyAnswer(rig.harness.client, logging.New("test"))
			answer.clock = fake
			answer.refresh(testwait.Context(t))
			if got := answer.current(); got != row.answer {
				t.Fatalf("stored privacy answer = %q, want %q", got, row.answer)
			}
			attachPrivacyAnswer(rig, answer)
			if projects, readable := rig.private.current(); !readable || len(projects) != 0 {
				t.Fatalf("private projects = %v, readable = %t; want a readable empty list", projects, readable)
			}

			subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", kind)
			receiver := startSessionStandIn(t, rig.url, privIntruder, answerDone)
			token := rig.personToken(privIntruder, "ALPHA", "BETA")
			requireStatus(t, rig.subscribe(t, token, privIntruder, subject), http.StatusOK, "the person session's registration naming every fixture project")
			testwait.Eventually(t, "the relay to read the receiving registration naming ALPHA and BETA", func() bool {
				entry, err := rig.deps.sessions.Get(privIntruder)
				return err == nil && entry.BrokerToken && slices.Equal(entry.Projects, []string{"ALPHA", "BETA"})
			})

			original := routed(t, issueEvent("ALPHA", kind, json.RawMessage(payload)), subject, "")
			published, err := rig.harness.client.JS().Publish(subject, original)
			if err != nil {
				t.Fatalf("store the Dispatch frame: %v", err)
			}
			marker, markerSeq := rig.storeEvent(t, subject)
			frame := receiveFrames(t, receiver, 1)[0]
			if frame.seq != published.Sequence || frame.item.EventID != "dispatch-41" {
				t.Fatalf("received sequence %d event %q, want the Dispatch frame at sequence %d", frame.seq, frame.item.EventID, published.Sequence)
			}
			receiver.noneBefore(t, marker)
			testwait.Until(t, "the durable consumer to settle both the Dispatch frame and its following marker", func() (*natsgo.ConsumerInfo, bool) {
				info := consumerInfo(t, rig, privIntruder)
				return info, info.AckFloor.Stream >= markerSeq && info.NumAckPending == 0
			})

			var event struct {
				Project string          `json:"project"`
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal([]byte(frame.item.Payload), &event); err != nil {
				t.Fatalf("decode the delivered Dispatch event: %v", err)
			}
			if frame.item.Source != "dispatch" || frame.item.Topic != subject || event.Project != "ALPHA" || event.Type != kind {
				t.Fatalf("delivered source %q topic %q project %q type %q, want dispatch, %q, ALPHA, %q", frame.item.Source, frame.item.Topic, event.Project, event.Type, subject, kind)
			}
			var got, want any
			if err := json.Unmarshal(event.Payload, &got); err != nil {
				t.Fatalf("decode the delivered payload: %v", err)
			}
			if err := json.Unmarshal([]byte(row.want), &want); err != nil {
				t.Fatalf("decode the expected payload: %v", err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("delivered payload = %s, want %s", event.Payload, row.want)
			}
			if row.answer == bus.PrivacyAnswerOpen {
				if !bytes.Equal(frame.msg.Data, original) {
					t.Errorf("open privacy changed the frame bytes:\ngot  %s\nwant %s", frame.msg.Data, original)
				}
			} else {
				for _, value := range hidden {
					if bytes.Contains(frame.msg.Data, []byte(value)) {
						t.Errorf("restricted privacy delivered hidden bytes %q in %s", value, frame.msg.Data)
					}
				}
			}
		})
	}
}
