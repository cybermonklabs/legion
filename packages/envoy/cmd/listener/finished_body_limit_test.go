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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func readersFormSize(t *testing.T, stored []byte) int {
	t.Helper()
	body, err := json.Marshal(string(stored))
	if err != nil {
		t.Fatal(err)
	}
	return len(body)
}

func fullStampContext(d *listenerDeps) context.Context {
	if d.privateProjects == nil {
		d.privateProjects = listedCopy()
		d.privateProjects.stale = time.Hour
	}
	return authorizeMailRequest(httptest.NewRequest(http.MethodPost, publishRoute, nil), d).Context()
}

func requireFinishedBodyRefusal(t *testing.T, answer *httptest.ResponseRecorder, record map[string]any) {
	t.Helper()
	if answer.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("finished-body refusal: status %d, body %.300s; want 413", answer.Code, answer.Body.String())
	}
	if retry := answer.Header().Get("Retry-After"); retry != "" {
		t.Fatalf("finished-body refusal has Retry-After %q", retry)
	}
	assertRecordFields(t, record, map[string]any{"outcome": "too_large", "status": float64(http.StatusRequestEntityTooLarge)})
}

func TestTheRoutesHoldAStampedFinishedBodyToTheMostOnlyWhileThatLimitIsOn(t *testing.T) {
	t.Parallel()
	const target, sender, topic = "ses_finished_body_target", "ses_finished_body_sender", "notifications.team.finished-body"
	message := func(text string) contracts.Message {
		return listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: text}, contracts.ExpectsReplyUnset)
	}
	for _, route := range []struct {
		name, path, subject string
		fields, early       map[string]any
		handler             func(*listenerDeps, *logging.Logger) http.HandlerFunc
		build               func(string) contracts.Envelope
	}{
		{"send", sendRoute, contracts.LegacyAgentSubject(target), map[string]any{"target_session": target}, map[string]any{"target_session": "ses_finished_body_unknown"}, sendHandler,
			func(text string) contracts.Envelope { return contracts.AgentSendEnvelope(target, "", message(text)) }},
		{"publish", publishRoute, topic, map[string]any{"topic": topic}, map[string]any{"topic": "notifications.teamx.deploy"}, publishHandler,
			func(text string) contracts.Envelope {
				return contracts.MessageEnvelope(message(text), topic, bus.PublishDedupePrefix+id.New())
			}},
	} {
		for _, limit := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s_limit_%t", route.name, limit), func(t *testing.T) {
				t.Parallel()
				client := setupPublishTestClient(t)
				state := withPublishRoute(t, budgetRouteDeps(t, client, clocktest.New(time.Unix(0, 0)), target, sender))
				state.finishedBodyLimit = limit
				met := metrics.New()
				state.finishedBodyRefused = newFinishedBodyRefusedCounter(met)
				count := func() int64 {
					return counterValue(t, string(met.Text(finishedBodyRefusedMetric)), finishedBodyRefusedMetric)
				}
				stamp := senderStamp(fullStampContext(state), state.clk(), state.registry, state.sessions, sender)
				if stamp == nil || stamp.Cwd == "" {
					t.Fatalf("the sender's stamp is %+v, want one with its directory", stamp)
				}
				stamped := func(text string) contracts.Envelope { item := route.build(text); item.Sender = stamp; return item }
				call := func(over map[string]any, text string) (*httptest.ResponseRecorder, map[string]any) {
					t.Helper()
					fields := maps.Clone(route.fields)
					maps.Copy(fields, over)
					maps.Copy(fields, map[string]any{"source": "agent", "source_session": sender, "message": text})
					return serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc { return route.handler(state, logger) }, postJSON(route.path, sendBody(fields)).WithContext(testwait.Context(t)))
				}
				quotes := strings.Repeat(`"`, 300_000)
				if stored, read := len(marshalListenerEnvelope(t, stamped(quotes))), readersFormSize(t, marshalListenerEnvelope(t, stamped(quotes))); stored > copyrules.MaxFinishedBody || read <= copyrules.MaxFinishedBody {
					t.Fatalf("quoted fixture stored %d, read %d", stored, read)
				}
				before := inventoryStoredCount(t, client, route.subject)
				answer, record := call(nil, quotes)
				after := inventoryStoredCount(t, client, route.subject)
				if !limit {
					if answer.Code != http.StatusOK || after != before+1 || count() != 0 {
						t.Fatalf("limit off: status %d, stored %d, refusals %d; want 200, one, zero", answer.Code, after-before, count())
					}
					return
				}
				requireFinishedBodyRefusal(t, answer, record)
				if after != before || count() != 1 {
					t.Fatalf("quoted refusal stored %d, counted %d; want zero and one", after-before, count())
				}
				answer, record = call(route.early, quotes)
				requireFinishedBodyRefusal(t, answer, record)
				if count() != 2 {
					t.Fatalf("first-check refusal count %d, want two", count())
				}
				text := bandText(t, func(text string) int { return readersFormSize(t, marshalListenerEnvelope(t, stamped(text))) }, copyrules.MaxFinishedBody)
				if bare := readersFormSize(t, marshalListenerEnvelope(t, route.build(text+"m"))); bare >= copyrules.MaxFinishedBody {
					t.Fatalf("unstamped fixture already takes %d bytes", bare)
				}
				answer, record = call(nil, text)
				if answer.Code != http.StatusOK {
					t.Fatalf("exactly full stamped body: status %d; %.300s", answer.Code, answer.Body.String())
				}
				assertRecordFields(t, record, map[string]any{"outcome": "accepted"})
				stored := inventoryLastStored(t, client, route.subject)
				var got contracts.Envelope
				if err := json.Unmarshal(stored.Data, &got); err != nil {
					t.Fatal(err)
				}
				if readersFormSize(t, stored.Data) != copyrules.MaxFinishedBody || got.Payload != text || got.Sender == nil || got.Sender.SessionID != sender {
					t.Fatal("stream did not store the exact-bound stamped message whole")
				}
				before = inventoryStoredCount(t, client, route.subject)
				answer, record = call(nil, text+"m")
				requireFinishedBodyRefusal(t, answer, record)
				if after := inventoryStoredCount(t, client, route.subject); after != before || count() != 3 {
					t.Fatalf("stamp-only refusal stored %d, counted %d; want zero and three", after-before, count())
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
		t.Run(fmt.Sprintf("limit_%t", limit), func(t *testing.T) {
			t.Parallel()
			client := setupPublishTestClient(t)
			state := holdRouteBounds(withPublishRoute(t, budgetRouteDeps(t, client, clocktest.New(time.Unix(0, 0)), sender)))
			holdDeliveryBounds(state.delivery)
			state.finishedBodyLimit = limit
			stamp := senderStamp(fullStampContext(state), state.clk(), state.registry, state.sessions, sender)
			if stamp == nil || stamp.Cwd == "" {
				t.Fatalf("the sender's stamp is %+v, want one with its directory", stamp)
			}
			build := func(text string, stamp *contracts.EnvelopeSender) contracts.Envelope {
				item := contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: sender, Message: text}, contracts.ExpectsReplyUnset), topic, bus.PublishDedupePrefix+id.New())
				item.Sender = stamp
				return item
			}
			text := bandText(t, func(text string) int { return readersFormSize(t, marshalListenerEnvelope(t, build(text, stamp))) }, copyrules.MaxFinishedBody+1)
			if bare := readersFormSize(t, marshalListenerEnvelope(t, build(text, nil))); bare > copyrules.MaxFinishedBody {
				t.Fatalf("unstamped fixture takes %d bytes", bare)
			}
			before := inventoryStoredCount(t, client, ">")
			answer, record := serveRecorded(t, func(logger *logging.Logger) http.HandlerFunc { return publishHandler(state, logger) }, postJSON(publishRoute, sendBody(map[string]any{
				"topic": topic, "source": "agent", "source_session": sender, "keep": false, "message": text,
			})).WithContext(testwait.Context(t)))
			if after := inventoryStoredCount(t, client, ">"); after != before {
				t.Fatalf("role refusal stored %d messages", after-before)
			}
			assertNothingKept(t, client, role)
			if !limit {
				if answer.Code != http.StatusNotFound {
					t.Fatalf("limit off, nobody holds role: status %d, want 404", answer.Code)
				}
				return
			}
			requireFinishedBodyRefusal(t, answer, record)
		})
	}
}
