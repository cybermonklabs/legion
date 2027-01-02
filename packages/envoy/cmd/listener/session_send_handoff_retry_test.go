package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSessionSendRetryKeepsItsFirstDeliveryAcrossHandoff(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, first, last         string
		firstProject, lastProject string
	}{
		{name: "send_then_handoff", first: "send", last: "handoff"},
		{name: "queue_then_handoff", first: "queue", last: "handoff"},
		{name: "handoff_then_send", first: "handoff", last: "send"},
		{name: "handoff_then_queue", first: "handoff", last: "queue"},
		{name: "project_send_then_handoff", first: "send", last: "handoff", firstProject: "INFRA", lastProject: "INFRA"},
		{name: "project_handoff_then_send", first: "handoff", last: "send", firstProject: "INFRA", lastProject: "INFRA"},
		{name: "project_send_then_legacy_handoff", first: "send", last: "handoff", firstProject: "INFRA"},
		{name: "legacy_handoff_then_project_send", first: "handoff", last: "send", lastProject: "INFRA"},
	} {
		t.Run(test.name, func(t *testing.T) {
			rig := newHandoffRig(t, 0)
			useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
			rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
			rig.beat(t, true, time.Now())
			const key, message = "saved-question:steer", "What did we learn in the original conversation?"
			inbox := contracts.LegacyAgentSubject(handoffAgent)
			projectInbox := "notifications.dispatch.agent.INFRA." + handoffAgent
			stopped := listenerwire.LegionHandoffSubject("infra", handoffAgent)
			ctx := testwait.Context(t)
			setLive := func(live bool) {
				t.Helper()
				if live {
					if err := rig.sessions.Put(handoffAgent, session.SessionEntry{MachineID: "fixture", SelfSubscribed: true}); err != nil {
						t.Fatalf("register the live recipient: %v", err)
					}
				} else if err := rig.sessions.Delete(ctx, handoffAgent); err != nil {
					t.Fatalf("remove the live recipient: %v", err)
				}
			}
			send := func(project string) listenerwire.SendResponse {
				t.Helper()
				body := fmt.Sprintf(`{"target_session":%q,"source":"dispatch","message":%q,"idempotency_key":%q,"project":%q}`, handoffAgent, message, key, project)
				req := httptest.NewRequestWithContext(withVerifiedPrincipal(ctx, rigDispatchPrincipal), http.MethodPost,
					"/v1/messages/send", strings.NewReader(body))
				req.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
				response := httptest.NewRecorder()
				rig.mux.ServeHTTP(response, req)
				var delivered listenerwire.SendResponse
				if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &delivered) != nil || delivered.Recipient != handoffAgent {
					t.Errorf("Send answered %d %s; want 200 for recipient %s", response.Code, response.Body, handoffAgent)
				}
				return delivered
			}
			queue := func() bool {
				t.Helper()
				item := contracts.AgentSendEnvelope(handoffAgent, key, contracts.Message{Source: "dispatch", Text: message})
				duplicate, err := rig.client.PublishReportingDuplicateWithin(ctx, item)
				if err != nil {
					t.Fatalf("Dispatch queue publish: %v", err)
				}
				return duplicate
			}
			counts := func() [3]uint64 {
				t.Helper()
				info, err := rig.client.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: ">"})
				if err != nil {
					t.Fatalf("read the original inbox and handoff populations: %v", err)
				}
				return [3]uint64{info.State.Subjects[inbox], info.State.Subjects[projectInbox], info.State.Subjects[stopped]}
			}

			winner := inbox
			if test.first == "handoff" {
				winner = stopped
			} else if test.first == "send" {
				setLive(true)
				if test.firstProject != "" {
					winner = projectInbox
				}
			}
			if test.first == "queue" {
				queue()
			} else {
				send(test.firstProject)
			}
			first, err := rig.client.JS().GetLastMsg(bus.Stream, winner)
			if err != nil {
				t.Fatalf("the original request did not reach %s: %v", winner, err)
			}
			data := first.Data
			if winner == stopped {
				handoff := decodeHandoff(t, data)
				topic := inbox
				if test.firstProject != "" {
					topic = "notifications.agent.INFRA." + handoffAgent
				}
				if handoff.TargetSession != handoffAgent || handoff.OriginalTopic != topic || handoff.Project != "infra" {
					t.Fatalf("the saved handoff names the wrong recipient or origin: %+v", handoff)
				}
				data = handoff.Envelope
			}
			var stored contracts.Envelope
			if err := json.Unmarshal(data, &stored); err != nil || stored.EventID == "" || stored.PayloadSummary != message {
				t.Fatalf("first stored delivery = %s (%v), want the saved question", data, err)
			}
			firstCounts := counts()
			if firstCounts[0]+firstCounts[1]+firstCounts[2] != 1 {
				t.Fatalf("first request stored %v on the legacy inbox, project inbox, and hand-off; want exactly one delivery", firstCounts)
			}

			// The sender loses the first verdict and tries the same request after the route changes.
			if test.first == "send" {
				setLive(false)
			} else if test.last == "send" {
				setLive(true)
			}
			if test.last == "queue" {
				if !queue() {
					t.Error("the queue retry did not return a duplicate verdict")
				}
			} else if retry := send(test.lastProject); !retry.Duplicate || retry.EventID != stored.EventID {
				t.Errorf("the retry answered event %q duplicate=%t, want the first stored event %q", retry.EventID, retry.Duplicate, stored.EventID)
			}
			if got := counts(); got != firstCounts {
				t.Errorf("retry stored %v on the legacy inbox, project inbox, and hand-off; want original counts %v", got, firstCounts)
			}
		})
	}
}
