package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func readersFormSize(t *testing.T, stored []byte) int {
	t.Helper()
	body, err := json.Marshal(string(stored))
	if err != nil {
		t.Fatalf("encode the stored envelope as a JSON string: %v", err)
	}
	return len(body)
}

func finishedBodyRefusal(size int) string {
	return fmt.Sprintf("%s: a message whose finished body in JSON is %d bytes, past the %d bytes a message may hold", bus.ErrTooLarge, size, copyrules.MaxFinishedBody)
}

func TestTheRoutesHoldAStampedFinishedBodyToTheMostOnlyWhileThatLimitIsOn(t *testing.T) {
	t.Parallel()
	const target, sender, topic = "ses_finished_body_target", "ses_finished_body_sender", "notifications.team.finished-body"
	message := func(text string) contracts.Message {
		return listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: text}, contracts.ExpectsReplyUnset)
	}
	type route struct {
		name, path, subject, record string
		fields, early               map[string]any
		handler                     func(*listenerDeps) func(*logging.Logger) http.HandlerFunc
		build                       func(text string) contracts.Envelope
	}
	routes := []route{
		{"send", "/v1/messages/send", contracts.LegacyAgentSubject(target), "listener send", map[string]any{"target_session": target}, map[string]any{"target_session": "ses_finished_body_unknown"},
			func(state *listenerDeps) func(*logging.Logger) http.HandlerFunc {
				return func(logger *logging.Logger) http.HandlerFunc { return sendHandler(state, logger) }
			},
			func(text string) contracts.Envelope { return contracts.AgentSendEnvelope(target, "", message(text)) }},
		{"publish", "/v1/messages/publish", topic, "listener publish", map[string]any{"topic": topic}, map[string]any{"topic": "notifications.teamx.deploy"},
			func(state *listenerDeps) func(*logging.Logger) http.HandlerFunc {
				return func(logger *logging.Logger) http.HandlerFunc { return publishHandler(state, logger) }
			},
			func(text string) contracts.Envelope {
				return contracts.MessageEnvelope(message(text), topic, bus.PublishDedupePrefix+id.New())
			}},
	}
	for _, limit := range []bool{false, true} {
		for _, route := range routes {
			t.Run(fmt.Sprintf("%s, ENVOY_LISTENER_FINISHED_BODY_LIMIT on: %t", route.name, limit), func(t *testing.T) {
				t.Parallel()
				client := setupPublishTestClient(t)
				state := withPublishRoute(t, budgetRouteDeps(t, client, clocktest.New(time.Unix(0, 0)), target, sender))
				state.finishedBodyLimit = limit
				stamp := senderStamp(context.Background(), state.clk(), state.registry, state.sessions, sender)
				if stamp == nil {
					t.Fatalf("UNKNOWN: %s has no sender stamp, so the routes would store the body they measure before it", sender)
				}
				stamped := func(text string) contracts.Envelope {
					item := route.build(text)
					item.Sender = stamp
					return item
				}
				callWith := func(over map[string]any, text string) (*httptest.ResponseRecorder, map[string]any) {
					t.Helper()
					fields := maps.Clone(route.fields)
					maps.Copy(fields, over)
					maps.Copy(fields, map[string]any{"source": "agent", "source_session": sender, "message": text})
					return serveRecorded(t, route.handler(state), postJSON(route.path, sendBody(fields)).WithContext(testwait.Context(t)))
				}
				call := func(text string) (*httptest.ResponseRecorder, map[string]any) {
					t.Helper()
					return callWith(nil, text)
				}
				refused := func(name string, answer *httptest.ResponseRecorder, record map[string]any, says string) {
					t.Helper()
					if answer.Code != http.StatusRequestEntityTooLarge || !strings.Contains(answer.Body.String(), says) {
						t.Fatalf("%s: status %d, body %.300s; want 413 saying %q", name, answer.Code, answer.Body.String(), says)
					}
					if retry := answer.Header().Get("Retry-After"); retry != "" {
						t.Errorf("%s carries Retry-After %q: the same message is refused however often it is sent", name, retry)
					}
					assertRecordFields(t, record, map[string]any{"msg": route.record, "outcome": "too_large", "status": float64(http.StatusRequestEntityTooLarge)})
				}

				quotes := strings.Repeat(`"`, 300_000)
				if stored, read := len(marshalListenerEnvelope(t, stamped(quotes))), readersFormSize(t, marshalListenerEnvelope(t, stamped(quotes))); stored > copyrules.MaxFinishedBody || read <= copyrules.MaxFinishedBody {
					t.Fatalf("UNKNOWN: the quoted message is stored in %d bytes and read in %d, want the first within %d and the second past it", stored, read, copyrules.MaxFinishedBody)
				}
				before := inventoryStoredCount(t, client, route.subject)
				answer, record := call(quotes)
				after := inventoryStoredCount(t, client, route.subject)
				if !limit {
					if answer.Code != http.StatusOK || after != before+1 {
						t.Fatalf("with the limit off, a %s the server takes whole: status %d, body %.300s, %d copies stored; want 200 and one copy", route.name, answer.Code, answer.Body.String(), after-before)
					}
					return
				}
				refused("a "+route.name+" whose stored form fits and whose reader's form does not", answer, record, fmt.Sprintf("past the %d bytes a message may hold", copyrules.MaxFinishedBody))
				if after != before {
					t.Fatalf("the refused quoted %s stored %d copies, want none", route.name, after-before)
				}
				answer, record = callWith(route.early, quotes)
				refused("a "+route.name+" that the route answers otherwise before it stamps, "+fmt.Sprint(route.early), answer, record, fmt.Sprintf("past the %d bytes a message may hold", copyrules.MaxFinishedBody))

				text := bandText(t, func(text string) int { return readersFormSize(t, marshalListenerEnvelope(t, stamped(text))) }, copyrules.MaxFinishedBody)
				if bare := readersFormSize(t, marshalListenerEnvelope(t, route.build(text))); bare >= copyrules.MaxFinishedBody {
					t.Fatalf("UNKNOWN: the message takes %d bytes without its stamp, want fewer than %d, so the stamp alone brings it to the bound", bare, copyrules.MaxFinishedBody)
				}
				accepted, record := call(text)
				if accepted.Code != http.StatusOK {
					t.Fatalf("a %s whose stamped finished body is exactly %d bytes: status %d, body %.300s; want 200", route.name, copyrules.MaxFinishedBody, accepted.Code, accepted.Body.String())
				}
				assertRecordFields(t, record, map[string]any{"msg": route.record, "outcome": "accepted", "status": float64(http.StatusOK)})
				stored := inventoryLastStored(t, client, route.subject)
				var kept contracts.Envelope
				if err := json.Unmarshal(stored.Data, &kept); err != nil || readersFormSize(t, stored.Data) != copyrules.MaxFinishedBody || kept.Payload != text || kept.Sender == nil || kept.Sender.SessionID != sender {
					t.Fatalf("the stream holds %d bytes on %s, %d in a reader's form, carrying a payload of %d bytes and the stamp %+v (%v); want the stamped message whole, %d bytes in a reader's form", len(stored.Data), route.subject, readersFormSize(t, stored.Data), len(kept.Payload), kept.Sender, err, copyrules.MaxFinishedBody)
				}

				before = inventoryStoredCount(t, client, route.subject)
				over, record := call(bandText(t, func(text string) int { return readersFormSize(t, marshalListenerEnvelope(t, stamped(text))) }, copyrules.MaxFinishedBody+1))
				refused("a "+route.name+" whose stamped finished body is one byte past the bound, under it unstamped", over, record, finishedBodyRefusal(copyrules.MaxFinishedBody+1))
				if after := inventoryStoredCount(t, client, route.subject); after != before {
					t.Errorf("the refused %s stored %d copies on %s, want none", route.name, after-before, route.subject)
				}
			})
		}
	}
}

func TestARoleSendPastTheBoundOnlyWithItsStampIsRefusedOnlyWhileThatLimitIsOn(t *testing.T) {
	t.Parallel()
	const sender, role = "ses_finished_body_role_sender", "finished-body-role"
	topic := contracts.RoleTopicPrefix + role
	for _, limit := range []bool{false, true} {
		t.Run(fmt.Sprintf("ENVOY_LISTENER_FINISHED_BODY_LIMIT on: %t", limit), func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			state := holdRouteBounds(withPublishRoute(t, budgetRouteDeps(t, client, clocktest.New(time.Unix(0, 0)), sender)))
			holdDeliveryBounds(state.delivery)
			state.finishedBodyLimit = limit
			stamp := senderStamp(context.Background(), state.clk(), state.registry, state.sessions, sender)
			if stamp == nil {
				t.Fatalf("UNKNOWN: %s has no sender stamp, so the role send would store the body it measures before it", sender)
			}
			build := func(text string, stamp *contracts.EnvelopeSender) contracts.Envelope {
				item := contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: text}, contracts.ExpectsReplyUnset), topic, bus.PublishDedupePrefix+id.New())
				item.Sender = stamp
				return item
			}
			text := bandText(t, func(text string) int { return readersFormSize(t, marshalListenerEnvelope(t, build(text, stamp))) }, copyrules.MaxFinishedBody+1)
			if bare := readersFormSize(t, marshalListenerEnvelope(t, build(text, nil))); bare > copyrules.MaxFinishedBody {
				t.Fatalf("UNKNOWN: the role send takes %d bytes without its stamp, want it within %d, so only the check after the stamp refuses it", bare, copyrules.MaxFinishedBody)
			}
			before := inventoryStoredCount(t, client, ">")
			answer := httptest.NewRecorder()
			publishHandler(state, logging.New("test")).ServeHTTP(answer, postJSON("/v1/messages/publish", sendBody(map[string]any{
				"topic": topic, "source": "agent", "source_session": sender, "keep": false, "message": text,
			})).WithContext(testwait.Context(t)))
			if after := inventoryStoredCount(t, client, ">"); after != before {
				t.Errorf("the role send stored %d messages, want none", after-before)
			}
			assertNothingKept(t, client, role)
			if !limit {
				if answer.Code != http.StatusNotFound {
					t.Fatalf("with the limit off, a role send within the server's max payload to a role nobody holds, with keep false: status %d, body %.300s; want 404", answer.Code, answer.Body.String())
				}
				return
			}
			if answer.Code != http.StatusRequestEntityTooLarge || !strings.Contains(answer.Body.String(), finishedBodyRefusal(copyrules.MaxFinishedBody+1)) || answer.Header().Get("Retry-After") != "" {
				t.Fatalf("a role send past the bound only with its stamp: status %d, Retry-After %q, body %.300s; want 413 saying %q", answer.Code, answer.Header().Get("Retry-After"), answer.Body.String(), finishedBodyRefusal(copyrules.MaxFinishedBody+1))
			}
		})
	}
}
