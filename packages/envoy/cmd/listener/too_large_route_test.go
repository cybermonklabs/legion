package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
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

// relayHeaderReserve is the largest relay header block, not one ordinary frame's
// headers. Keep the reserve here until the bus exposes RelayFrameHeaderBytes.
func relayHeaderReserve(subject string) int { return 264 + len(subject) }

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
		if _, err := rig.deps.registry.SetRole("ses_inventory_lapsed", "test-machine", role, false); err != nil {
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
			room := maxPayload - relayHeaderReserve(subject)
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
			for _, probe := range probes {
				t.Run(probe.name, func(t *testing.T) {
					text := calibrationText + strings.Repeat("m", probe.data-overhead-len(calibrationText))
					before := inventoryStoredCount(t, rig.harness.client, row.subject)
					want := row.status
					physicalRefusal := probe.data+headerBytes > maxPayload
					relayRefusal := row.relayed && probe.data > room
					if physicalRefusal || relayRefusal {
						want = http.StatusRequestEntityTooLarge
					}
					answer := call(t, text)
					after := inventoryStoredCount(t, rig.harness.client, row.subject)
					if answer.Code != want {
						t.Errorf("status %d, want %d; data %d, physical %d, relay frame %d, max %d; body %.400s", answer.Code, want, probe.data, probe.data+headerBytes, probe.data+relayHeaderReserve(subject), maxPayload, answer.Body.String())
					}
					if want == http.StatusRequestEntityTooLarge {
						if answer.Code == want {
							inventoryRequireSizeAnswer(t, answer, physicalRefusal, probe.data, headerBytes, subject, maxPayload)
						}
						if after != before {
							t.Errorf("refused message stored %d new copies on %s, want none", after-before, row.subject)
						}
						return
					}
					if row.subject == "" {
						if after != before {
							t.Errorf("refusal stored a copy")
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
		return 0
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
	want := fmt.Sprintf("a message of %d bytes, which reaches a session in a relay frame of %d bytes with the relay's headers, against the server's max payload of %d bytes", data, data+relayHeaderReserve(subject), maxPayload)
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
		BodyBudget: webhook.DefaultBodyBudget,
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
	hooks := webhookRoutes(cfg, metrics.New().NewCounter(webhookBodyRefusedMetric, "test"), webhook.WithSlackClock(slackClock))
	for _, hook := range hooks {
		row, ok := rows[hook.path]
		if !ok {
			t.Errorf("webhook route %s has no row in the waiting-sender inventory", hook.path)
			continue
		}
		t.Run(hook.path, func(t *testing.T) {
			handler := hook.handler(ghrename.Publishing(client, ghrename.Renames{}, logging.New("inventory")), nil)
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
			room := maxPayload - relayHeaderReserve(subject)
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
					frame, physicalBytes := probe.data+relayHeaderReserve(subject), probe.data+headerBytes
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
