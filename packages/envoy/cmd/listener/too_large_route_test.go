package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire"
)

// Each message row goes through the listener's real routes and the test's own JetStream
// account; those rows share that rig and run in order. The webhook rows run the real webhook
// handlers on a NATS server of their own, whose max payload a normalized delivery can cross
// (inventoryWebhookBus).
func TestEachPathOfAWaitingSenderAnswersABandMessageByItsRule(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	relay := startUnownedRelayRig(t, rig.sessionConsumerRig, rig.url, nil)
	relay.relays.clock = clocktest.New(time.Unix(0, 0))
	relay.relays.setOwned(true)
	withPublishRoute(t, rig.deps)
	const principal = "system:serviceaccount:dispatch:inventory-dispatch"
	useDispatchPrincipal(rig.deps, principal)
	maxPayload := int(rig.harness.client.Conn.MaxPayload())

	const target = "ses_inventory_live"
	const topic = "notifications.team.inventory"
	standIn := startSessionStandIn(t, rig.url, target, answerDone)
	rig.register(t, target, deliveryModes(map[string]any{"topics": []string{topic}}))
	const heldRole = "inventory-held"
	grantRoleClaim(t, rig.mux, target, heldRole, "", false)
	const lapsedRole = "inventory-lapsed"
	for _, role := range []string{lapsedRole, "inventory-lapsed-no-keep"} {
		if _, _, err := rig.deps.registry.SetRole("ses_inventory_lapsed", "test-machine", role, false); err != nil {
			t.Fatal(err)
		}
	}
	const stopped = "ses_inventory_stopped"
	rig.register(t, stopped, nil)
	rig.stop(t, stopped)
	rig.record(t, stopped)
	entry := legionAgentEntry("ses_inventory_daemon", "ACME-8469", "tester")
	withLegionAgent(t, rig.deps, entry)

	type messageRow struct {
		name, path, subject, role string
		fields                    map[string]any
		dispatch, relayed         bool
		status                    int
	}
	rows := []messageRow{
		{name: "direct-send", path: "send", subject: contracts.LegacyAgentSubject(target), fields: map[string]any{"target_session": target}, relayed: true, status: 200},
		{name: "followed-stored-topic", path: "publish", subject: topic, fields: map[string]any{"topic": topic}, relayed: true, status: 200},
		{name: "live-role-forward", path: "publish", subject: contracts.LegacyAgentSubject(target), role: heldRole, fields: map[string]any{"topic": contracts.RoleTopicPrefix + heldRole}, relayed: true, status: 200},
		{name: "unheld-legacy-keep", path: "publish", subject: bus.KeptRoleSubject("inventory-unheld"), role: "inventory-unheld", fields: map[string]any{"topic": contracts.RoleTopicPrefix + "inventory-unheld", "source_session": "ses_inventory_sender"}, status: 202},
		{name: "lapsed-legacy-keep", path: "publish", subject: bus.KeptRoleSubject(lapsedRole), role: lapsedRole, fields: map[string]any{"topic": contracts.RoleTopicPrefix + lapsedRole, "source_session": "ses_inventory_sender"}, status: 202},
		{name: "unheld-keep-false", path: "publish", role: "inventory-no-keep", fields: map[string]any{"topic": contracts.RoleTopicPrefix + "inventory-no-keep", "keep": false}, status: 404},
		{name: "lapsed-keep-false", path: "publish", role: "inventory-lapsed-no-keep", fields: map[string]any{"topic": contracts.RoleTopicPrefix + "inventory-lapsed-no-keep", "keep": false}, status: 404},
		{name: "dispatch-keep-for-send", path: "send", subject: bus.KeptRoleForSubject(3*time.Hour, "inventory-send-keep"), role: "inventory-send-keep", fields: map[string]any{"target_session": stopped, "role": "inventory-send-keep", "source": "dispatch", "keep_for": "3h"}, dispatch: true, status: 202},
		{name: "dispatch-keep-for-publish", path: "publish", subject: bus.KeptRoleForSubject(3*time.Hour, "inventory-publish-keep"), role: "inventory-publish-keep", fields: map[string]any{"topic": contracts.RoleTopicPrefix + "inventory-publish-keep", "source": "dispatch", "keep_for": "3h"}, dispatch: true, status: 202},
		{name: "stopped-role-marked-send", path: "send", subject: bus.KeptRoleSubject("inventory-marked"), role: "inventory-marked", fields: map[string]any{"target_session": stopped, "role": "inventory-marked", "source": "dispatch", "source_session": "ses_inventory_sender"}, dispatch: true, status: 202},
		{name: "connected-only-publish", path: "publish", role: "inventory-connected", fields: map[string]any{"topic": contracts.RoleTopicPrefix + "inventory-connected", "connected_only": true}, status: 409},
		{name: "connected-only-send", path: "send", role: "inventory-connected-send", fields: map[string]any{"target_session": stopped, "role": "inventory-connected-send", "source": "dispatch", "connected_only": true}, dispatch: true, status: 409},
		{name: "dispatch-post", path: "publish", subject: bus.KeptRoleSubject("inventory-post"), role: "inventory-post", fields: map[string]any{"topic": contracts.RoleTopicPrefix + "inventory-post", "source": "dispatch", "dispatch_post": map[string]any{"kind": "comment", "id": "11111111-1111-4111-8111-111111111111"}}, dispatch: true, status: 202},
		{name: "no-source-session", path: "publish", role: "inventory-no-source", fields: map[string]any{"topic": contracts.RoleTopicPrefix + "inventory-no-source"}, status: 404},
		{name: "daemon-handoff", path: "publish", subject: listenerwire.LegionHandoffSubject(entry.LegionProject, entry.SessionID), role: entry.RoleToken, fields: map[string]any{"topic": contracts.RoleTopicPrefix + entry.RoleToken, "source_session": "ses_inventory_sender"}, status: 200},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			call := func(t *testing.T, text string) *httptest.ResponseRecorder {
				fields := maps.Clone(row.fields)
				fields["message"] = text
				return inventoryMessageCall(t, rig.mux, row.path, fields, row.dispatch, principal)
			}
			const calibrationText = "calibration\n"
			calibration := calibrationText + strings.Repeat("m", 512)
			answer := call(t, calibration)
			if answer.Code != row.status {
				t.Fatalf("calibration: status %d, want %d; body %.400s", answer.Code, row.status, answer.Body.String())
			}
			overhead, headerBytes := 0, 0
			subject := row.subject
			if subject != "" {
				stored := inventoryLastStored(t, rig.harness.client, subject)
				overhead = len(stored.Data) - len(calibration)
				headerBytes = inventoryMessageBytes(&natsgo.Msg{Header: stored.Header})
				if stored.Header.Get(natsgo.MsgIdHdr) == "" {
					t.Fatal("the stored calibration has no Nats-Msg-Id")
				}
				if _, asksKeep := row.fields["keep_for"]; asksKeep {
					if stored.Header.Get(bus.KeptKeepForHeader) != "3h0m0s" || stored.Header.Get(bus.KeptKeepKeyHeader) == "" {
						t.Fatalf("the calibration lost its keep headers: %v", stored.Header)
					}
				}
			} else {
				// No publish is made by a 404/409. Measure the route's own
				// envelope with its actual builder, not a guessed JSON overhead.
				size, headers := inventoryEnvelopeBytes(t, row.path, row.fields, calibration)
				overhead, headerBytes = size-len(calibration), headers
				subject, _ = row.fields["topic"].(string)
				if subject == "" {
					subject = contracts.LegacyAgentSubject(stopped)
				}
			}
			room := maxPayload - bus.RelayFrameHeaderBytes(subject)
			physical := maxPayload - headerBytes
			if room >= physical {
				t.Fatalf("no relay band on %s: relay room %d, physical data room %d", subject, room, physical)
			}
			probes := []struct {
				name string
				data int
			}{
				{"below-relay-room", room - 1},
				{"at-relay-room", room},
				{"relay-band", room + 1},
				{"at-physical-bound", physical},
				{"past-physical-bound", physical + 1},
			}
			// A row that stores no copy counts every subject of the stream, so a copy stored
			// anywhere fails it.
			counted := row.subject
			if counted == "" {
				counted = ">"
			}
			for _, probe := range probes {
				t.Run(probe.name, func(t *testing.T) {
					text := calibrationText + strings.Repeat("m", probe.data-overhead-len(calibrationText))
					before := inventoryStoredCount(t, rig.harness.client, counted)
					want := row.status
					physicalRefusal := probe.data+headerBytes > maxPayload
					relayRefusal := row.relayed && probe.data > room
					if physicalRefusal || relayRefusal {
						want = http.StatusRequestEntityTooLarge
					}
					answer := call(t, text)
					after := inventoryStoredCount(t, rig.harness.client, counted)
					if answer.Code != want {
						t.Errorf("status %d, want %d; data %d, physical %d, relay frame %d, max %d; body %.400s", answer.Code, want, probe.data, probe.data+headerBytes, probe.data+bus.RelayFrameHeaderBytes(subject), maxPayload, answer.Body.String())
					}
					if want == http.StatusRequestEntityTooLarge {
						if answer.Code == want {
							inventoryRequireSizeAnswer(t, answer, physicalRefusal, probe.data, headerBytes, subject, maxPayload)
						}
						if after != before {
							t.Errorf("refused message stored %d new copies on %s, want none", after-before, counted)
						}
						return
					}
					if row.subject == "" {
						if after != before {
							t.Errorf("the %d answer stored %d new copies on %s, want none", answer.Code, after-before, counted)
						}
						if row.role != "" {
							assertNothingKept(t, rig.harness.client, row.role)
						}
						return
					}
					if after != before+1 {
						t.Fatalf("stored count on %s = %d, want %d", row.subject, after, before+1)
					}
					stored := inventoryLastStored(t, rig.harness.client, row.subject)
					if len(stored.Data) != probe.data || inventoryMessageBytes(&natsgo.Msg{Data: stored.Data, Header: stored.Header}) != probe.data+headerBytes {
						t.Fatalf("stored calibration drift: data %d, physical %d; want %d, %d", len(stored.Data), inventoryMessageBytes(&natsgo.Msg{Data: stored.Data, Header: stored.Header}), probe.data, probe.data+headerBytes)
					}
					var response contracts.Envelope
					if err := json.Unmarshal(answer.Body.Bytes(), &response); err != nil {
						t.Fatal(err)
					}
					if row.status == http.StatusAccepted {
						var kept keptPublishAnswer
						if err := json.Unmarshal(answer.Body.Bytes(), &kept); err != nil || !kept.Kept || kept.KeptUntil == 0 {
							t.Fatalf("keep answer = %.400s (%v), want kept and kept_until", answer.Body.String(), err)
						}
					}
					if row.relayed {
						frame := inventoryFrame(t, standIn, response.EventID)
						if inventoryMessageBytes(frame.msg) > maxPayload || !bytes.Equal(frame.msg.Data, stored.Data) || frame.item.Payload != text {
							t.Fatalf("accepted message did not reach the session whole: data %d, frame %d, max %d", len(frame.msg.Data), inventoryMessageBytes(frame.msg), maxPayload)
						}
					}
					if row.name == "daemon-handoff" {
						wire := decodeHandoff(t, stored.Data)
						if wire.TargetSession != entry.SessionID || wire.RoleToken != entry.RoleToken {
							t.Fatalf("handoff target %q role %q, want %q %q", wire.TargetSession, wire.RoleToken, entry.SessionID, entry.RoleToken)
						}
					}
				})
			}
		})
	}

	t.Run("admission-refusals-before-size", func(t *testing.T) {
		inventoryAdmissionRefusals(t, rig.mux, rig.harness.client, principal, target, maxPayload)
	})
	for _, path := range []string{"send", "publish"} {
		t.Run("body-over-4-MiB-"+path, func(t *testing.T) {
			before := inventoryStoredCount(t, rig.harness.client, ">")
			answer := inventoryMessageCall(t, rig.mux, path, map[string]any{"target_session": target, "topic": topic, "message": strings.Repeat("m", apiBodyLimit+1)}, false, principal)
			if answer.Code != http.StatusRequestEntityTooLarge || !strings.Contains(answer.Body.String(), apiBodyTooLarge) || answer.Header().Get("Retry-After") != "" {
				t.Fatalf("body refusal = %d %.400s, Retry-After %q; want 413 %q without retry", answer.Code, answer.Body.String(), answer.Header().Get("Retry-After"), apiBodyTooLarge)
			}
			if after := inventoryStoredCount(t, rig.harness.client, ">"); after != before {
				t.Fatalf("body refusal stored %d copies", after-before)
			}
		})
	}
	inventoryWebhooks(t)
}

func inventoryMessageCall(t *testing.T, handler http.Handler, path string, fields map[string]any, dispatch bool, principal string) *httptest.ResponseRecorder {
	t.Helper()
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	request := postJSON("/v1/messages/"+path, string(encoded))
	if dispatch {
		request = request.WithContext(withVerifiedPrincipal(request.Context(), principal))
	}
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	return answer
}

func inventoryMessageBytes(msg *natsgo.Msg) int {
	return msg.Size() - len(msg.Subject) - len(msg.Reply)
}

func inventoryLastStored(t *testing.T, client *bus.Client, subject string) *natsgo.RawStreamMsg {
	t.Helper()
	stored, err := client.JS().GetLastMsg(bus.Stream, subject, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the stored copy on %s: %v", subject, err)
	}
	return stored
}

func inventoryStoredCount(t *testing.T, client *bus.Client, subject string) uint64 {
	t.Helper()
	if subject == "" {
		t.Fatal("UNKNOWN: no subject to count the stored messages of; \">\" counts every subject")
	}
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject}, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatal(err)
	}
	var count uint64
	for _, n := range info.State.Subjects {
		count += n
	}
	return count
}

func inventoryEnvelopeBytes(t *testing.T, path string, fields map[string]any, text string) (int, int) {
	t.Helper()
	fields = maps.Clone(fields)
	fields["message"] = text
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	var item contracts.Envelope
	if path == "send" {
		var request listenerwire.SendRequest
		if err := json.Unmarshal(encoded, &request); err != nil {
			t.Fatal(err)
		}
		item = contracts.AgentSendEnvelope(request.TargetSession, "", listenerMessage(request.MessageBody, contracts.ExpectsReplyUnset))
		item.Role = request.Role
	} else {
		var request listenerwire.PublishRequest
		if err := json.Unmarshal(encoded, &request); err != nil {
			t.Fatal(err)
		}
		item = contracts.MessageEnvelope(listenerMessage(request.MessageBody, contracts.ExpectsReplyUnset), request.Topic, bus.PublishDedupePrefix+id.New())
	}
	headerBytes := 0
	if path == "send" && contracts.DedupeKeyNamesTheUpstreamEvent(item) {
		header := natsgo.Header{natsgo.MsgIdHdr: []string{bus.ForwardMsgID(item.DedupeKey, item.Topic)}}
		headerBytes = inventoryMessageBytes(&natsgo.Msg{Header: header})
	}
	return len(marshalListenerEnvelope(t, item)), headerBytes
}

func inventoryFrame(t *testing.T, standIn *sessionStandIn, eventID string) relayedFrame {
	t.Helper()
	for {
		frame := testwait.Receive(t, "relay frame of "+eventID, standIn.frames)
		// Calibration and a prior row which main incorrectly accepted can be
		// ahead of this frame. Every frame is still answered by the stand-in.
		if frame.item.EventID == eventID {
			return frame
		}
	}
}

func inventoryRequireSizeAnswer(t *testing.T, answer *httptest.ResponseRecorder, physical bool, data, headerBytes int, subject string, maxPayload int) {
	t.Helper()
	if retry := answer.Header().Get("Retry-After"); retry != "" {
		t.Errorf("size refusal carries Retry-After %q, want none", retry)
	}
	want := fmt.Sprintf("a message of %d bytes, which reaches a session in a relay frame of %d bytes with the relay's headers, against the server's max payload of %d bytes", data, data+bus.RelayFrameHeaderBytes(subject), maxPayload)
	if physical {
		want = fmt.Sprintf("a message of %d bytes, its headers included, against the server's max payload of %d bytes", data+headerBytes, maxPayload)
	}
	if !strings.Contains(answer.Body.String(), want) {
		t.Errorf("size refusal = %.500s; want %q", answer.Body.String(), want)
	}
}

func inventoryAdmissionRefusals(t *testing.T, mux http.Handler, client *bus.Client, principal, target string, maxPayload int) {
	t.Helper()
	post := map[string]any{"kind": "comment", "id": "11111111-1111-4111-8111-111111111111"}
	for _, row := range []struct {
		name, path, field string
		fields            map[string]any
		dispatch          bool
		status            int
	}{
		{"role-principal", "send", "role", map[string]any{"target_session": target, "role": "inventory-refused"}, false, 403},
		{"dispatch-source-principal", "send", "source", map[string]any{"target_session": target, "source": "dispatch"}, false, 403},
		{"github-source", "send", "source", map[string]any{"target_session": target, "source": "github"}, false, 400},
		{"missing-target", "send", "target_session", map[string]any{}, false, 400},
		{"invalid-expects-reply", "send", "expects_reply", map[string]any{"target_session": target, "expects_reply": "invalid"}, false, 400},
		{"keep-for-principal-send", "send", "keep_for", map[string]any{"target_session": target, "role": "inventory-refused", "keep_for": "3h"}, false, 403},
		{"keep-for-route-send", "send", "keep_for", map[string]any{"target_session": target, "keep_for": "3h"}, true, 400},
		{"keep-for-duration-send", "send", "keep_for", map[string]any{"target_session": target, "role": "inventory-refused", "keep_for": "90s"}, true, 400},
		{"keep-for-principal-publish", "publish", "keep_for", map[string]any{"topic": "notifications.role.inventory-refused", "keep_for": "3h"}, false, 403},
		{"keep-for-route-publish", "publish", "keep_for", map[string]any{"topic": "notifications.team.inventory-refused", "keep_for": "3h"}, true, 400},
		{"keep-for-duration-publish", "publish", "keep_for", map[string]any{"topic": "notifications.role.inventory-refused", "keep_for": "90s"}, true, 400},
		{"dispatch-post-principal", "publish", "dispatch_post", map[string]any{"topic": "notifications.role.inventory-refused", "source": "dispatch", "dispatch_post": post}, false, 403},
		{"dispatch-post-topic", "publish", "dispatch_post", map[string]any{"topic": "notifications.team.inventory-refused", "source": "dispatch", "dispatch_post": post}, true, 400},
		{"dispatch-post-source", "publish", "dispatch_post", map[string]any{"topic": "notifications.role.inventory-refused", "dispatch_post": post}, true, 400},
		{"dispatch-post-source-session", "publish", "dispatch_post", map[string]any{"topic": "notifications.role.inventory-refused", "source": "dispatch", "source_session": "ses_inventory_sender", "dispatch_post": post}, true, 400},
		{"dispatch-post-id", "publish", "dispatch_post", map[string]any{"topic": "notifications.role.inventory-refused", "source": "dispatch", "dispatch_post": map[string]any{"kind": "comment", "id": "not-a-uuid"}}, true, 400},
		{"publish-github-source", "publish", "source", map[string]any{"topic": "notifications.team.inventory-refused", "source": "github"}, false, 400},
		{"connected-only-topic", "publish", "connected_only", map[string]any{"topic": "notifications.team.inventory-refused", "connected_only": true}, false, 400},
		{"agent-topic", "publish", "", map[string]any{"topic": contracts.LegacyAgentSubject(target)}, false, 400},
		{"conflicting-keys", "publish", "dedupe_key", map[string]any{"topic": "notifications.team.inventory-refused", "dedupe_key": "one", "idempotency_key": "two"}, false, 400},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := inventoryStoredCount(t, client, ">")
			fields := maps.Clone(row.fields)
			fields["message"] = strings.Repeat("m", maxPayload+1)
			answer := inventoryMessageCall(t, mux, row.path, fields, row.dispatch, principal)
			if answer.Code != row.status || strings.Contains(answer.Body.String(), "max payload") || strings.Contains(answer.Body.String(), "relay frame") {
				t.Fatalf("admission refusal = %d %.500s; want %d before any size disclosure", answer.Code, answer.Body.String(), row.status)
			}
			if row.field != "" && !strings.Contains(answer.Body.String(), `"`+row.field+`"`) {
				t.Errorf("refusal does not name field %s: %.500s", row.field, answer.Body.String())
			}
			if after := inventoryStoredCount(t, client, ">"); after != before {
				t.Errorf("admission refusal stored %d messages", after-before)
			}
		})
	}
	for _, path := range []string{"send", "publish"} {
		t.Run("source-session-binding-"+path, func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				request = request.WithContext(withBrokerCaller(request.Context(), ciphertoken.Caller{Session: "ses_inventory_bound"}))
				mux.ServeHTTP(w, request)
			})
			before := inventoryStoredCount(t, client, ">")
			answer := inventoryMessageCall(t, handler, path, map[string]any{
				"target_session": target, "topic": "notifications.team.inventory-refused",
				"source_session": "ses_inventory_someone_else", "message": strings.Repeat("m", maxPayload+1),
			}, false, principal)
			requireFieldRefusal(t, answer, http.StatusForbidden, "source_session")
			if strings.Contains(answer.Body.String(), "max payload") || inventoryStoredCount(t, client, ">") != before {
				t.Fatalf("source-session refusal disclosed size or stored a message: %.500s", answer.Body.String())
			}
		})
	}
}

// inventoryWebhookMaxPayload is the max payload of the webhook rows' own NATS server. The
// normalizer copies each delivered value into an envelope's payload cut at 2048 runes (contracts'
// maxEnvelopeTextRunes), so no valid delivery grows an envelope to the default 1 MiB. At 4 KiB a
// push or a Slack message whose padding is spread over inventoryWebhookPads fields crosses the
// relay frame bound and the physical bound with each field far under that cut.
const inventoryWebhookMaxPayload = 4 << 10

// inventoryWebhookPads is the number of delivered fields a webhook row spreads its padding over.
const inventoryWebhookPads = 3

// inventoryWebhookBus is the webhook rows' own NATS server, with inventoryWebhookMaxPayload, and
// an owning client on it, made as recordSizeBus makes its own. The client closes before the
// server, since a cleanup registered later runs first.
func inventoryWebhookBus(t *testing.T) *bus.Client {
	t.Helper()
	_, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", inventoryWebhookMaxPayload), []string{"-js"}, true)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect to the webhook rows' small-payload server: %v", err)
	}
	t.Cleanup(client.Close)
	if got := client.Conn.MaxPayload(); got != inventoryWebhookMaxPayload {
		t.Fatalf("UNKNOWN: the webhook rows' server advertises a max payload of %d bytes, not the %d it was configured with", got, inventoryWebhookMaxPayload)
	}
	return client
}

// inventoryWebhookPadding spreads total bytes of padding over inventoryWebhookPads fields, each
// within one byte of the others and none empty, since the normalizer drops an empty field with
// its key.
func inventoryWebhookPadding(t *testing.T, total int) [inventoryWebhookPads]string {
	t.Helper()
	if total < inventoryWebhookPads {
		t.Fatalf("UNKNOWN: %d bytes of padding cannot fill %d fields", total, inventoryWebhookPads)
	}
	var pads [inventoryWebhookPads]string
	for i := range pads {
		n := total / inventoryWebhookPads
		if i < total%inventoryWebhookPads {
			n++
		}
		pads[i] = strings.Repeat("m", n)
	}
	return pads
}

// inventoryWebhook is a webhook route's row: a delivery whose padding fills fields the normalizer
// copies into the payload and that neither the subject nor the summary names, so the envelope
// grows by exactly the padding, and the route's own normalizer, which measures that envelope.
type inventoryWebhook struct {
	filter    string
	body      func(key string, pads [inventoryWebhookPads]string) string
	request   func(key, body string) *http.Request
	normalize func(key string, payload map[string]any) []contracts.Envelope
}

// envelopeBytes is the size of the one envelope the row's normalizer makes of body, as the bus
// publishes it. The handler names the event and its trace by ids as wide as id.New's.
func (row inventoryWebhook) envelopeBytes(t *testing.T, key, body string) int {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(body), &payload); err != nil {
		t.Fatal(err)
	}
	items := row.normalize(key, payload)
	if len(items) != 1 {
		t.Fatalf("UNKNOWN: the delivery normalizes to %d envelopes, want 1", len(items))
	}
	return len(marshalListenerEnvelope(t, items[0]))
}

func inventoryWebhooks(t *testing.T) {
	t.Helper()
	client := inventoryWebhookBus(t)
	maxPayload := inventoryWebhookMaxPayload
	slackClock := clocktest.New(time.Unix(1_700_000_000, 0))
	cfg := &webhook.WebhookConfig{
		BodyBudget: bodybudget.DefaultBodyBudget,
		GitHub:     &webhook.GitHubWebhook{Secret: webhookSecret, MentionTrigger: "@legion"},
		Slack:      &webhook.SlackWebhook{Secret: webhookSecret},
	}
	// The table is deliberately independent of webhookRoutes: adding a route
	// there without giving it deliveries here must fail with the route's path.
	rows := map[string]inventoryWebhook{
		"/webhook/github": {
			filter: "notifications.github.>",
			// A push's before, sender login and compare URL are copied into its payload. Its
			// subject names the repository and the ref, and its summary the ref, the head
			// commit's message, the after commit and the pusher.
			body: func(_ string, pads [inventoryWebhookPads]string) string {
				return `{"ref":"refs/heads/main","after":"abcdef1234567890","before":"` + pads[0] + `","repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"},"head_commit":{"message":"inventory"},"pusher":{"name":"tester"},"sender":{"login":"` + pads[1] + `"},"compare":"https://example.com/` + pads[2] + `"}`
			},
			request: func(key, body string) *http.Request { return githubDelivery("push", key, body) },
			normalize: func(key string, payload map[string]any) []contracts.Envelope {
				return contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "push", Delivery: key, Body: payload, EventID: id.New(), TraceID: id.New()}, cfg.GitHub.MentionTrigger)
			},
		},
		"/webhook/slack": {
			filter: "notifications.slack.>",
			// A message's channel_type, username and event_ts are copied into its payload. Its
			// subject names the team, the channel and the kind, and its summary the channel, the
			// user and the text.
			body: func(key string, pads [inventoryWebhookPads]string) string {
				return `{"type":"event_callback","event_id":"` + key + `","team_id":"T01234567","event":{"type":"message","channel":"C01234567","user":"U01234567","text":"inventory","channel_type":"` + pads[0] + `","username":"` + pads[1] + `","event_ts":"` + pads[2] + `","ts":"1700000000.000100"}}`
			},
			request: func(_, body string) *http.Request { return slackDelivery(slackClock.Now(), body) },
			normalize: func(_ string, payload map[string]any) []contracts.Envelope {
				return contracts.SlackEnvelopes(contracts.SlackEnvelopeInput{Body: payload, EventID: id.New(), TraceID: id.New()})
			},
		},
	}
	hooks := webhookRoutes(cfg, metrics.New().NewCounter(webhookBodyRefusedMetric, "test"), nil, webhook.WithSlackClock(slackClock))
	for _, hook := range hooks {
		row, ok := rows[hook.path]
		if !ok {
			t.Errorf("webhook route %s has no row in the waiting-sender inventory", hook.path)
			continue
		}
		t.Run(hook.path, func(t *testing.T) {
			handler := hook.handler(ghrename.Publishing(client, ghrename.Renames{}, logging.New("inventory")), nil, nil, nil)
			call := func(key, body string) *httptest.ResponseRecorder {
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, row.request(key, body))
				return answer
			}
			// Fixed-width delivery ids keep every probe's Nats-Msg-Id header length equal
			// to the calibration's, so only the padding changes the encoded size.
			const calibrationPadding = 64 * inventoryWebhookPads
			key := "inventory-" + id.New()
			calibration := row.body(key, inventoryWebhookPadding(t, calibrationPadding))
			answer := call(key, calibration)
			if answer.Code != http.StatusOK {
				t.Fatalf("webhook calibration = %d %.500s", answer.Code, answer.Body.String())
			}
			calibrated := inventoryLastStored(t, client, row.filter)
			subject := calibrated.Subject
			if normalized := row.envelopeBytes(t, key, calibration); normalized != len(calibrated.Data) {
				t.Fatalf("UNKNOWN: the route's normalizer makes a %d-byte envelope of the calibration, and the handler stored %d bytes", normalized, len(calibrated.Data))
			}
			if calibrated.Header.Get(natsgo.MsgIdHdr) == "" {
				t.Fatal("the stored calibration has no Nats-Msg-Id")
			}
			headerBytes := inventoryMessageBytes(&natsgo.Msg{Header: calibrated.Header})
			room := maxPayload - bus.RelayFrameHeaderBytes(subject)
			physical := maxPayload - headerBytes
			if room >= physical {
				t.Fatalf("no relay band on %s: relay room %d, physical data room %d", subject, room, physical)
			}
			for _, probe := range []struct {
				name                    string
				data, status            int
				fitsFrame, fitsPhysical bool
			}{
				{"at-relay-room", room, 200, true, true},
				{"relay-band", room + 1, 422, false, true},
				{"past-physical-bound", physical + 1, 422, false, false},
			} {
				t.Run(probe.name, func(t *testing.T) {
					key := "inventory-" + id.New()
					body := row.body(key, inventoryWebhookPadding(t, calibrationPadding+probe.data-len(calibrated.Data)))
					if normalized := row.envelopeBytes(t, key, body); normalized != probe.data {
						t.Fatalf("the normalized probe is %d bytes, want %d: the normalizer cut a padding field", normalized, probe.data)
					}
					frame, physicalBytes := probe.data+bus.RelayFrameHeaderBytes(subject), probe.data+headerBytes
					if (frame <= maxPayload) != probe.fitsFrame || (physicalBytes <= maxPayload) != probe.fitsPhysical {
						t.Fatalf("probe of %d bytes: relay frame %d, physical %d, max %d; want the frame to fit %t and the message %t", probe.data, frame, physicalBytes, maxPayload, probe.fitsFrame, probe.fitsPhysical)
					}
					before := inventoryStoredCount(t, client, subject)
					answer := call(key, body)
					if answer.Code != probe.status {
						t.Errorf("webhook %s: status %d, want %d; data %d, physical %d, frame %d, max %d; body %.500s", hook.path, answer.Code, probe.status, probe.data, physicalBytes, frame, maxPayload, answer.Body.String())
					}
					after := inventoryStoredCount(t, client, subject)
					if probe.status == http.StatusOK {
						stored := inventoryLastStored(t, client, subject)
						storedBytes := inventoryMessageBytes(&natsgo.Msg{Data: stored.Data, Header: stored.Header})
						if after != before+1 || len(stored.Data) != probe.data || storedBytes != physicalBytes {
							t.Fatalf("webhook stored calibration drift: count %d -> %d, data %d bytes, physical %d; want one %d-byte copy, physical %d", before, after, len(stored.Data), storedBytes, probe.data, physicalBytes)
						}
					} else {
						if after != before {
							t.Errorf("refused webhook stored %d copies, last data %d bytes; want none", after-before, len(inventoryLastStored(t, client, subject).Data))
						}
						if answer.Code == probe.status && !strings.Contains(answer.Body.String(), "max payload") {
							t.Errorf("422 does not give the size refusal: %.500s", answer.Body.String())
						}
					}
				})
			}
		})
	}
}

// subjectWatch observes all watched subjects through one subscription, so the control message
// orders every earlier publish on conn, including reads, probes and wake reports. A connection
// probe is recorded as its subject with " (probe)" after it: it carries no message, so a check
// that no message reached a session's subject reads past it.
type subjectWatch struct {
	control  string
	patterns []string
	sub      *natsgo.Subscription
	mu       sync.Mutex
	seen     []string
}

func watchSubjects(t *testing.T, url string, subjects ...string) *subjectWatch {
	t.Helper()
	w := &subjectWatch{control: "test.too-large.control." + id.New(), patterns: subjects}
	watcher := testnats.Connect(t, url)
	t.Cleanup(watcher.Close)
	sub, err := watcher.Subscribe(">", func(msg *natsgo.Msg) {
		if msg.Subject != w.control && !slices.ContainsFunc(w.patterns, func(pattern string) bool { return subjectMatches(pattern, msg.Subject) }) {
			return
		}
		subject := msg.Subject
		if msg.Header.Get(bus.ConnectionProbeHeader) != "" {
			subject += " (probe)"
		}
		w.mu.Lock()
		w.seen = append(w.seen, subject)
		w.mu.Unlock()
	})
	if err != nil {
		t.Fatalf("watch the test's account: %v", err)
	}
	if err := sub.SetPendingLimits(-1, -1); err != nil {
		t.Fatalf("lift the watch's pending limits: %v", err)
	}
	w.sub = sub
	if err := watcher.Flush(); err != nil {
		t.Fatalf("flush the subject watch: %v", err)
	}
	return w
}

func (w *subjectWatch) through(t *testing.T, conn *natsgo.Conn) []string {
	t.Helper()
	if err := conn.Publish(w.control, nil); err != nil {
		t.Fatalf("publish the watch's control message: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the watch's control message: %v", err)
	}
	var before []string
	testwait.Eventually(t, "the watch to see its control message, without which it watches nothing", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		index := slices.Index(w.seen, w.control)
		if index < 0 {
			return false
		}
		before = slices.Clone(w.seen[:index])
		w.seen = slices.Clone(w.seen[index+1:])
		return true
	})
	if dropped, err := w.sub.Dropped(); err != nil || dropped != 0 {
		t.Fatalf("UNKNOWN: the watch's subscription dropped %d messages (%v), so it cannot say what reached its subjects", dropped, err)
	}
	return before
}

// storedSize counts the larger of the physical publish's headers and the relay's reserve.
func storedSize(t *testing.T, item contracts.Envelope) int {
	t.Helper()
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the envelope: %v", err)
	}
	msgID := bus.MessageBytes(&natsgo.Msg{Header: natsgo.Header{natsgo.MsgIdHdr: []string{bus.ForwardMsgID(item.DedupeKey, item.Topic)}}})
	return len(encoded) + max(msgID, bus.RelayFrameHeaderBytes(item.Topic))
}

// bandText solves an exact encoded size with ASCII text whose summary is already at its bound.
func bandText(t *testing.T, size func(text string) int, want int) string {
	t.Helper()
	const base = 1000
	text := strings.Repeat("m", base+want-size(strings.Repeat("m", base)))
	if got := size(text); got != want {
		t.Fatalf("UNKNOWN: the solved text's message takes %d bytes, want %d", got, want)
	}
	return text
}

// The route refuses oversized messages before reads, probes, wake reports and sender charges,
// under both a spent and a live deadline. The header and sender-stamp bands distinguish the early
// check from the publish's own check; small controls prove that the watch sees actual work.
func TestAMessageNATSCannotTakeWholeIs413BeforeTheRouteDoesAnyBusWork(t *testing.T) {
	t.Parallel()
	rig := newQuietKnownSessionRig(t)
	// The rig holds its routes' bounds (newSessionConsumerRigOnHarness). The control send to the
	// live session below waits out its connection probe's second (connectionProbeTimeout), because
	// the watch's subscription on ">" holds the session's relay subject and never answers the
	// probe. So the routes are put back on the real clock, as the send-state rows do, and the
	// registrations' budgets run to the test's deadline.
	rig.deps.clock = clock.Real()
	budgetsUntilTheDeadline(t, rig.deps)
	wakesCtx, stopWakes := context.WithCancel(context.Background())
	t.Cleanup(stopWakes)
	rig.deps.wakes = newWakeReporter(wakesCtx, rig.harness.client)
	rig.deps.senderLimit = newSenderLimit(1, 1, func() time.Time { return senderLimitStart })
	const (
		live, stopped, unknown, limited = "ses_413_live", "ses_413_stopped", "ses_413_unknown", "ses_413_limited"
		topic                           = "notifications.team.too-large"
	)
	rig.register(t, live, nil)
	rig.register(t, stopped, nil)
	rig.stop(t, stopped)
	rig.awaitNoConsumer(t, stopped)
	deletesDone, cancelDeletes := context.WithTimeout(context.Background(), listenerWaitBound(t))
	rig.deps.consumers.awaitDeletes(deletesDone)
	cancelDeletes()
	conn := rig.harness.client.Conn
	maxPayload := int(conn.MaxPayload())
	sessionReads := []string{
		"$JS.API.DIRECT.GET.KV_" + bus.SessionBucket, "$JS.API.DIRECT.GET.KV_" + bus.SessionBucket + ".>",
		"$JS.API.STREAM.MSG.GET.KV_" + bus.SessionBucket,
	}
	watch := watchSubjects(t, rig.url, append([]string{
		topic, bus.LegionWakeTopic,
		contracts.LegacyAgentSubject(live), bus.DeliverSubject(live),
		contracts.LegacyAgentSubject(stopped), bus.DeliverSubject(stopped),
		contracts.LegacyAgentSubject(unknown), bus.DeliverSubject(unknown),
	}, sessionReads...)...)
	watch.through(t, conn)

	request := func(ctx context.Context, path string, fields map[string]string) *httptest.ResponseRecorder {
		body := map[string]string{"source": "agent"}
		maps.Copy(body, fields)
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request: %v", err)
		}
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(encoded)))
		return recorder
	}
	refused := func(name string, recorder *httptest.ResponseRecorder) {
		t.Helper()
		if recorder.Code != http.StatusRequestEntityTooLarge || !strings.Contains(recorder.Body.String(), "max payload of 1048576 bytes") {
			t.Errorf("%s: status = %d, want 413 naming the server's max payload; body = %.300s", name, recorder.Code, recorder.Body.String())
		}
		if retry := recorder.Header().Get("Retry-After"); retry != "" {
			t.Errorf("%s carries Retry-After %q: the same message is refused however often it is sent", name, retry)
		}
		if inFlight := len(rig.deps.wakes.slots); inFlight != 0 {
			t.Errorf("%s left %d wake reports in flight, want none", name, inFlight)
		}
		if sent := watch.through(t, conn); len(sent) != 0 {
			t.Errorf("%s sent %v while the route ran, want nothing", name, sent)
		}
	}

	spent, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	deadlines := []struct {
		name string
		ctx  context.Context
	}{{"its deadline spent", spent}, {"its deadline live", context.Background()}}
	oversized := strings.Repeat("m", 2<<20)
	// A long minted key makes the message-ID header larger than the relay reserve, so omitting
	// that header from the early check cannot pass this row by refusing on relay room instead.
	headerKey := contracts.AgentSendDedupeKey(strings.Repeat("s", 256), id.New())
	headerEnvelope := func(text string) contracts.Envelope {
		return contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: limited, Message: text}, contracts.ExpectsReplyUnset), topic, headerKey)
	}
	msgIDReserve := bus.MessageBytes(&natsgo.Msg{Header: natsgo.Header{natsgo.MsgIdHdr: []string{bus.ForwardMsgID(headerKey, topic)}}})
	if frameReserve := bus.RelayFrameHeaderBytes(topic); msgIDReserve <= frameReserve {
		t.Fatalf("UNKNOWN: the header band's Nats-Msg-Id header takes %d bytes, not more than the relay's %d, so the frame's room and not the header would refuse it", msgIDReserve, frameReserve)
	}
	band := bandText(t, func(text string) int { return storedSize(t, headerEnvelope(text)) }, maxPayload+1)
	if encoded, err := json.Marshal(headerEnvelope(band)); err != nil || len(encoded)+msgIDReserve != maxPayload+1 {
		t.Fatalf("UNKNOWN: the header band's envelope takes %d bytes by itself (%v), want %d, which its %d-byte header takes one byte past the max payload of %d", len(encoded), err, maxPayload+1-msgIDReserve, msgIDReserve, maxPayload)
	}
	for _, deadline := range deadlines {
		for _, row := range []struct {
			name string
			path string
			body map[string]string
		}{
			{"a topic publish", "/v1/messages/publish", map[string]string{"topic": topic, "message": oversized}},
			{"a send to a live session", "/v1/messages/send", map[string]string{"target_session": live, "message": oversized}},
			{"a send to a stopped session", "/v1/messages/send", map[string]string{"target_session": stopped, "message": oversized}},
			{"a send to a session neither store knows", "/v1/messages/send", map[string]string{"target_session": unknown, "message": oversized}},
		} {
			refused(row.name+", "+deadline.name, request(deadline.ctx, row.path, row.body))
		}
	}

	if first := request(context.Background(), "/v1/messages/publish", map[string]string{"topic": topic, "message": "the one message", "source_session": limited}); first.Code != http.StatusOK {
		t.Fatalf("the limited sender's first publish: status = %d, want 200; body = %.300s", first.Code, first.Body.String())
	}
	watch.through(t, conn)
	refused("a publish from a sender at its limit", request(context.Background(), "/v1/messages/publish", map[string]string{"topic": topic, "message": oversized, "source_session": limited}))
	for _, deadline := range deadlines {
		refused("a publish within the bound but for its header, from a sender at its limit, "+deadline.name, request(deadline.ctx, "/v1/messages/publish", map[string]string{
			"topic": topic, "message": band, "source_session": limited, "dedupe_key": headerKey,
		}))
	}
	if after := request(context.Background(), "/v1/messages/publish", map[string]string{"topic": topic, "message": "within the bound", "source_session": limited}); after.Code != http.StatusTooManyRequests {
		t.Errorf("control: the limited sender's small publish after the refusal: status = %d, want 429, so its count was empty; body = %.300s", after.Code, after.Body.String())
	}
	watch.through(t, conn)

	stamp := senderStamp(context.Background(), rig.deps.clk(), rig.deps.registry, rig.deps.sessions, live)
	if stamp == nil {
		t.Fatalf("UNKNOWN: %s has no sender stamp, so the stamp band is empty", live)
	}
	stampBand := func(name string, build func(text string) contracts.Envelope) string {
		t.Helper()
		stamped := func(text string) contracts.Envelope {
			item := build(text)
			item.Sender = stamp
			return item
		}
		text := bandText(t, func(text string) int { return storedSize(t, stamped(text)) }, maxPayload+1)
		if bare := storedSize(t, build(text)); bare > maxPayload {
			t.Fatalf("UNKNOWN: %s takes %d bytes without the stamp, its reserve counted, want it within the max payload of %d", name, bare, maxPayload)
		}
		return text
	}
	publishKey := id.New()
	publishBand := stampBand("the publish's band message", func(text string) contracts.Envelope {
		return contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: live, Message: text}, contracts.ExpectsReplyUnset), topic, bus.PublishDedupePrefix+publishKey)
	})
	for _, deadline := range deadlines {
		recorder := request(deadline.ctx, "/v1/messages/publish", map[string]string{
			"topic": topic, "message": publishBand, "source_session": live, "idempotency_key": publishKey,
		})
		refused("a publish over the bound only with the sender stamp, "+deadline.name, recorder)
	}

	sendKey := id.New()
	sendBand := stampBand("the send's band message", func(text string) contracts.Envelope {
		return contracts.AgentSendEnvelope(stopped, sendKey, listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: live, Message: text}, contracts.ExpectsReplyUnset))
	})
	const sendBandName = "a send to a stopped session over the bound only with the sender stamp, its deadline live"
	recorder := request(context.Background(), "/v1/messages/send", map[string]string{
		"target_session": stopped, "message": sendBand, "source_session": live, "idempotency_key": sendKey,
	})
	if recorder.Code != http.StatusRequestEntityTooLarge || !strings.Contains(recorder.Body.String(), "max payload of 1048576 bytes") {
		t.Errorf("%s: status = %d, want 413 naming the server's max payload; body = %.300s", sendBandName, recorder.Code, recorder.Body.String())
	}
	if retry := recorder.Header().Get("Retry-After"); retry != "" {
		t.Errorf("%s carries Retry-After %q", sendBandName, retry)
	}
	testwait.Eventually(t, "the band send's wake report to be published", func() bool { return len(rig.deps.wakes.slots) == 0 })
	sent := watch.through(t, conn)
	readSession := slices.ContainsFunc(sent, func(subject string) bool { return strings.Contains(subject, "KV_"+bus.SessionBucket) })
	if !readSession || !slices.Contains(sent, bus.LegionWakeTopic) {
		t.Errorf("%s sent %v while the route ran, want the session read and the wake report: without them the 413 is the route's own check, and the message is not in the band", sendBandName, sent)
	}
	for _, subject := range []string{contracts.LegacyAgentSubject(stopped), bus.DeliverSubject(stopped)} {
		if slices.Contains(sent, subject) {
			t.Errorf("%s sent %v while the route ran, including %s: the message was published", sendBandName, sent, subject)
		}
	}

	for _, control := range []struct {
		name string
		path string
		body map[string]string
	}{
		{"a topic publish", "/v1/messages/publish", map[string]string{"topic": topic}},
		{"a send to a live session", "/v1/messages/send", map[string]string{"target_session": live}},
		{"a send to a stopped session", "/v1/messages/send", map[string]string{"target_session": stopped}},
	} {
		control.body["message"] = "a message within the max payload"
		if recorder := request(context.Background(), control.path, control.body); recorder.Code != http.StatusOK {
			t.Errorf("control: %s of a message within the max payload: status = %d, want 200; body = %.300s", control.name, recorder.Code, recorder.Body.String())
		}
		if sent := watch.through(t, conn); len(sent) == 0 {
			t.Errorf("control: %s was published and the watch saw nothing reach its subjects, so it sees nothing", control.name)
		}
	}
}

// A role send whose forward went out unacknowledged may have stored the message for that holder,
// so the send is answered 503 maybe_stored however a later pass ends: here the next pass resolves a
// holder whose longer agent subject leaves the relay frame less room than the message takes, which
// for a send with no earlier forward is the 413 (bus.Client.RelayFrameTooLarge), and the send
// answers maybe_stored, not 413, and makes no forward to that holder. The controls: the same
// message reaches the first holder (200), and a send of it to the second holder with no earlier
// forward is the 413.
func TestARoleSendWhoseEarlierForwardMayBeStoredIsMaybeStoredAheadOfALaterSizeRefusal(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	withPublishRoute(t, rig.deps)
	maxPayload := int(rig.harness.client.Conn.MaxPayload())
	const role = "rf"
	const first = "ses_rf_first"
	const longer = "ses_rf_second_holder_whose_agent_subject_is_longer"
	for _, sessionID := range []string{first, longer} {
		startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.register(t, sessionID, nil)
	}
	grantRoleClaim(t, rig.mux, first, role, "", false)
	// Armed, every forward goes out unacknowledged (bus.ErrUnacknowledged), and the first moves
	// the role to the longer holder, which the send's next pass resolves.
	forward := rig.deps.delivery.forwardRole
	var mu sync.Mutex
	armed, moved := false, false
	var forwarded []string
	rig.deps.delivery.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		mu.Lock()
		defer mu.Unlock()
		if !armed {
			return forward(ctx, subject, item, msgID, timeout, keep)
		}
		forwarded = append(forwarded, subject)
		if !moved {
			moved = true
			if _, _, err := rig.deps.registry.SetRole(longer, "test-machine", role, false); err != nil {
				t.Errorf("give role %s to %s: %v", role, longer, err)
			}
		}
		return nil, fmt.Errorf("%w: nats: connection closed", bus.ErrUnacknowledged)
	}
	call := func(t *testing.T, text string) *httptest.ResponseRecorder {
		t.Helper()
		return inventoryMessageCall(t, rig.mux, "publish", map[string]any{"topic": contracts.RoleTopicPrefix + role, "message": text}, false, "")
	}
	calibration := strings.Repeat("m", 512)
	if answer := call(t, calibration); answer.Code != http.StatusOK {
		t.Fatalf("calibration: status %d, want 200; body %.400s", answer.Code, answer.Body.String())
	}
	stored := inventoryLastStored(t, rig.harness.client, contracts.LegacyAgentSubject(first))
	overhead := len(stored.Data) - len(calibration)
	headerBytes := inventoryMessageBytes(&natsgo.Msg{Header: stored.Header})
	room := func(sessionID string) int {
		return maxPayload - bus.RelayFrameHeaderBytes(contracts.LegacyAgentSubject(sessionID))
	}
	data := room(longer) + 1
	if data > room(first) || data+headerBytes > maxPayload {
		t.Fatalf("UNKNOWN: a forward of %d bytes must fit %s's relay room %d and the max payload %d under its %d header bytes, and not %s's relay room %d",
			data, first, room(first), maxPayload, headerBytes, longer, room(longer))
	}
	text := strings.Repeat("m", data-overhead)
	if answer := call(t, text); answer.Code != http.StatusOK {
		t.Fatalf("control: a forward of %d bytes to %s answered %d, want 200: it fits that holder's frame; body %.400s", data, first, answer.Code, answer.Body.String())
	}
	mu.Lock()
	armed = true
	mu.Unlock()
	answer := call(t, text)
	mu.Lock()
	armed = false
	sent := slices.Clone(forwarded)
	mu.Unlock()
	var body listenerwire.APIError
	_ = json.Unmarshal(answer.Body.Bytes(), &body)
	if answer.Code != http.StatusServiceUnavailable || body.Code != listenerwire.CodeMaybeStored {
		t.Fatalf("a send whose first forward went out unacknowledged answered %d with code %q (%.400s), want 503 %s: that forward may still reach %s",
			answer.Code, body.Code, answer.Body.String(), listenerwire.CodeMaybeStored, first)
	}
	if !strings.Contains(answer.Body.String(), longer) {
		t.Fatalf("the answer %.400s names no %s: the send did not reach the holder whose frame has no room, so it proves nothing", answer.Body.String(), longer)
	}
	if want := []string{contracts.LegacyAgentSubject(first)}; !slices.Equal(sent, want) {
		t.Fatalf("the send forwarded to %v, want once to %s and never to %s, whose frame does not fit", sent, want[0], longer)
	}
	if answer := call(t, text); answer.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("control: the same message to %s with no earlier forward answered %d, want 413; body %.400s", longer, answer.Code, answer.Body.String())
	}
}

// A role send's uncertainty is kept for the rest of the send: holder A's forward ends while an
// earlier forward under its message id is still in process (errEarlierAttemptInProcess), which the
// stream may yet store; holder B's forward is definitely unsent (no responders), which settles
// nothing of A's; and holder C, whose longer agent subject leaves the relay frame less room than
// the message takes, is refused that frame. The send answers 503 maybe_stored, not 413, and makes
// no forward to C. The controls: the same message reaches A alone (200), and a send of it to C with
// no earlier forward is the 413.
func TestARoleSendKeepsAnInProcessForwardsUncertaintyPastALaterUnsentOne(t *testing.T) {
	t.Parallel()
	rig := newKnownSessionRig(t)
	withPublishRoute(t, rig.deps)
	maxPayload := int(rig.harness.client.Conn.MaxPayload())
	const role = "rf3"
	const a, b = "ses_rf3_a", "ses_rf3_b"
	const c = "ses_rf3_c_holder_with_the_longest_subject"
	for _, sessionID := range []string{a, b, c} {
		startSessionStandIn(t, rig.url, sessionID, answerDone)
		rig.register(t, sessionID, nil)
	}
	grantRoleClaim(t, rig.mux, a, role, "", false)
	// Armed, the forward to A ends in process and moves the role to B; the forward to B is
	// unsent and moves the role to C; any other forward is unsent too, and recorded.
	forward := rig.deps.delivery.forwardRole
	var mu sync.Mutex
	armed := false
	var forwarded []string
	rig.deps.delivery.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		mu.Lock()
		defer mu.Unlock()
		if !armed {
			return forward(ctx, subject, item, msgID, timeout, keep)
		}
		forwarded = append(forwarded, subject)
		move := func(to string) {
			if _, _, err := rig.deps.registry.SetRole(to, "test-machine", role, false); err != nil {
				t.Errorf("give role %s to %s: %v", role, to, err)
			}
		}
		switch subject {
		case contracts.LegacyAgentSubject(a):
			move(b)
			return nil, fmt.Errorf("forward to %s: %w", subject, errEarlierAttemptInProcess)
		case contracts.LegacyAgentSubject(b):
			move(c)
		}
		return nil, fmt.Errorf("forward to %s: %w", subject, natsgo.ErrNoResponders)
	}
	call := func(t *testing.T, text string) *httptest.ResponseRecorder {
		t.Helper()
		return inventoryMessageCall(t, rig.mux, "publish", map[string]any{"topic": contracts.RoleTopicPrefix + role, "message": text}, false, "")
	}
	calibration := strings.Repeat("m", 512)
	if answer := call(t, calibration); answer.Code != http.StatusOK {
		t.Fatalf("calibration: status %d, want 200; body %.400s", answer.Code, answer.Body.String())
	}
	stored := inventoryLastStored(t, rig.harness.client, contracts.LegacyAgentSubject(a))
	overhead := len(stored.Data) - len(calibration)
	headerBytes := inventoryMessageBytes(&natsgo.Msg{Header: stored.Header})
	room := func(sessionID string) int {
		return maxPayload - bus.RelayFrameHeaderBytes(contracts.LegacyAgentSubject(sessionID))
	}
	data := room(c) + 1
	if data > room(a) || data > room(b) || data+headerBytes > maxPayload {
		t.Fatalf("UNKNOWN: a forward of %d bytes must fit the relay rooms of %s (%d) and %s (%d) and the max payload %d under its %d header bytes, and not %s's relay room %d",
			data, a, room(a), b, room(b), maxPayload, headerBytes, c, room(c))
	}
	text := strings.Repeat("m", data-overhead)
	if answer := call(t, text); answer.Code != http.StatusOK {
		t.Fatalf("control: a forward of %d bytes to %s answered %d, want 200: it fits that holder's frame; body %.400s", data, a, answer.Code, answer.Body.String())
	}
	mu.Lock()
	armed = true
	mu.Unlock()
	answer := call(t, text)
	mu.Lock()
	armed = false
	sent := slices.Clone(forwarded)
	mu.Unlock()
	var body listenerwire.APIError
	_ = json.Unmarshal(answer.Body.Bytes(), &body)
	if answer.Code != http.StatusServiceUnavailable || body.Code != listenerwire.CodeMaybeStored {
		t.Fatalf("a send whose forward to %s ended in process and whose forward to %s was unsent answered %d with code %q (%.400s), want 503 %s: the forward in process before %s's may still be stored",
			a, b, answer.Code, body.Code, answer.Body.String(), listenerwire.CodeMaybeStored, a)
	}
	// A send that never resolved C would have forwarded to B again: the two forwards alone say
	// the third pass resolved C and was refused its frame.
	if want := []string{contracts.LegacyAgentSubject(a), contracts.LegacyAgentSubject(b)}; !slices.Equal(sent, want) {
		t.Fatalf("the send forwarded to %v, want once to %s, once to %s and never to %s, whose frame does not fit", sent, want[0], want[1], c)
	}
	if answer := call(t, text); answer.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("control: the same message to %s with no earlier forward answered %d, want 413; body %.400s", c, answer.Code, answer.Body.String())
	}
}
