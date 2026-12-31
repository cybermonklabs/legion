package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func keyedBoundaryDispatchRequest(ctx context.Context, target, role, key, keepFor string) *http.Request {
	fields := map[string]any{
		"target_session":  target,
		"source":          "dispatch",
		"message":         "for the role's recipient",
		"idempotency_key": key,
	}
	if role != "" {
		fields["role"] = role
	}
	if keepFor != "" {
		fields["keep_for"] = keepFor
	}
	request := readingKeyTaken(postJSON(sendRoute, sendBody(fields)))
	return request.WithContext(withVerifiedPrincipal(ctx, rigDispatchPrincipal))
}

func keyedBoundaryServe(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	return answer
}

func keyedBoundaryAnswer(t *testing.T, response *httptest.ResponseRecorder) listenerwire.SendResponse {
	t.Helper()
	var answer listenerwire.SendResponse
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode send response %d %s: %v", response.Code, response.Body.String(), err)
	}
	return answer
}

func keyedBoundaryStoredOn(t *testing.T, client *bus.Client, subject string) uint64 {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stored count on %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

func narrowAwayLookupLane(t *testing.T, client *bus.Client, agentSubject string) string {
	t.Helper()
	lane := bus.ExceptionTopicPrefix + agentSubject
	bustest.NarrowStream(t, client.JS(), func(captured string) bool { return !bus.SubjectContains(captured, lane) })
	bustest.AwaitDeployedCapture(t, client, lane, false)
	return lane
}

func TestAKeyedRepeatShowsOnlyAnAuthorizedStoredHandoffRecipient(t *testing.T) {
	for _, row := range []struct {
		name         string
		namesPrivate bool
		key          string
		unread       bool
		privateAgent bool
	}{
		{"private_actual_recipient_is_hidden", false, "stored-recipient:steer x", false, false},
		{"control_token_names_actual_recipients_project", true, "stored-recipient:steer x", false, false},
		{"distinct_key_with_header_equivalent_newline", false, "stored-recipient:steer\nx", true, false},
		{"actual_recipient_shown_by_its_record_is_hidden_by_its_agent", false, "stored-recipient:steer x", false, true},
		{"control_token_names_actual_agents_project", true, "stored-recipient:steer x", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newPrivateRig(t)
			useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
			const original = "ses_keyed_authorized_original"
			const actual = "ses_keyed_private_actual"
			const key = "stored-recipient:steer x"
			entry, recordProject := legionAgentEntry(actual, "INFRA-206", "reviewer"), "PRIV"
			if row.privateAgent {
				entry.LegionProject, entry.Issue, entry.RoleToken = "priv", "PRIV-206", legionclaim.RoleToken("priv", "PRIV-206", "reviewer")
				recordProject = "INFRA"
			}
			agents := withLegionAgent(t, rig.deps, entry)
			if row.privateAgent {
				stateAnswering(t, agents, entry.LegionProject, true)
			}
			claimRole(t, rig.deps, original, entry.RoleToken)
			rig.placeElsewhere(t, original, "INFRA")
			registerScoped(t, rig.deps.known, "named:"+recordProject+":outside@example.com", []string{recordProject}, actual)
			rig.makePrivate(t, "PRIV")
			claims, err := rig.harness.client.JS().KeyValue(bus.RoleClaimBucket)
			if err != nil {
				t.Fatalf("open the original target's claim bucket: %v", err)
			}
			if err := claims.Delete(entry.RoleToken); err != nil {
				t.Fatalf("remove the original target's role claim: %v", err)
			}

			first := callerKeyPost(t, rig.deps, "send", map[string]any{
				"target_session": original, "role": entry.RoleToken,
				"source": "agent", "source_session": "ses_keyed_original_sender",
				"message": "for the role's recipient", "idempotency_key": key,
			}, callerKeyCredential{principal: rigDispatchPrincipal})
			requireStatus(t, first, http.StatusOK, "the marked agent send after its target lost the role")
			stored := keyedBoundaryAnswer(t, first)
			if stored.Recipient != actual || stored.Duplicate {
				t.Fatalf("first send = %s; want a new handoff to %s", first.Body.String(), actual)
			}
			count, data := projectHandoffs(t, rig.harness.client, entry.LegionProject, actual)
			if count != 1 || decodeHandoff(t, data).TargetSession != actual {
				t.Fatalf("the stream holds %d handoffs for %s; want the first send's one handoff", count, actual)
			}

			token := rig.namedToken(privIntruder, "INFRA")
			if row.namesPrivate {
				token = rig.personToken(privIntruder, "INFRA", "PRIV")
			}
			body := sendBody(map[string]any{
				"target_session": original, "source_session": privIntruder,
				"message": "repeat the addressed key", "idempotency_key": row.key,
			})
			request := brokerTokenRequest(t, rig.caller, http.MethodPost, sendRoute, token, body)
			readingKeyTaken(request)
			response := keyedBoundaryServe(rig.handler, request)
			if row.unread {
				requireStatus(t, response, http.StatusServiceUnavailable, "the lookup of a different raw key")
				var refusal listenerwire.APIError
				if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
					t.Fatalf("decode the stored-copy refusal: %v", err)
				}
				if refusal.Error == "" || refusal.Code != listenerwire.CodeStoredCopyUnread || response.Header().Get("Retry-After") != "1" {
					t.Errorf("stored-copy refusal = %s, Retry-After %q; want an error, code %q (no uncertainty code) and Retry-After 1", response.Body.String(), response.Header().Get("Retry-After"), listenerwire.CodeStoredCopyUnread)
				}
				for _, private := range []string{actual, key, "agent." + original + "." + key} {
					if strings.Contains(response.Body.String(), private) {
						t.Errorf("stored-copy refusal exposes %q: %s", private, response.Body.String())
					}
				}
				diagnosed := false
				for _, line := range linesIn(rig.harness.logs.String(), "listener send", map[string]any{"source_session": privIntruder}) {
					cause, _ := line["error"].(string)
					diagnosed = diagnosed || strings.Contains(cause, actual) && strings.Contains(cause, "holds dedupe key") && strings.Contains(cause, key)
					if line["outcome"] != string(outcomeStoredCopyUnreadable) || line["sender"] != nil {
						t.Errorf("stored-copy refusal changed request accounting: %v", line)
					}
				}
				if !diagnosed {
					t.Errorf("the server log lost the stored handoff's subject and raw-key mismatch:\n%s", rig.harness.logs.String())
				}
			} else {
				requireStatus(t, response, http.StatusOK, "the broker caller's repeat to the authorized original target")
				answer := keyedBoundaryAnswer(t, response)
				if !answer.Duplicate || answer.EventID != stored.EventID {
					t.Errorf("repeat = %s; want duplicate event %s", response.Body.String(), stored.EventID)
				}
				if answer.Payload != "" || answer.PayloadSummary != "" || answer.Source != "" || answer.SourceSession != "" {
					t.Errorf("repeat exposes another sender's envelope: %s", response.Body.String())
				}
				if row.namesPrivate {
					if answer.Recipient != actual {
						t.Errorf("authorized repeat recipient = %q; want %s", answer.Recipient, actual)
					}
				} else if answer.Recipient != "" || strings.Contains(response.Body.String(), actual) {
					t.Errorf("repeat to %s exposes its hidden actual recipient: %s", original, response.Body.String())
				}
			}
			if count, _ := projectHandoffs(t, rig.harness.client, entry.LegionProject, actual); count != 1 {
				t.Errorf("repeat left %d handoffs; want the original one", count)
			}
			if count := keyedBoundaryStoredOn(t, rig.harness.client, contracts.LegacyAgentSubject(original)); count != 0 {
				t.Errorf("repeat stored %d session copies; want none beside the handoff", count)
			}
		})
	}
}

func TestStoredCopyFailuresKeepTheirDiagnosticsServerSide(t *testing.T) {
	const subject = "notifications.legion.infra.agents.ses_private_stored_recipient"
	const storedKey = "another-senders-private-key"
	const payload = "another sender's private message"
	for _, path := range []string{"keyed_message_publish", "keyed_handoff", "unkeyed_handoff"} {
		for _, resent := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/own_unanswered_send_%t", path, resent), func(t *testing.T) {
				item := listenerTestEnvelope("notifications.agent.ses_stored_copy_addressed", "the-requested-key")
				held := item
				held.DedupeKey, held.PayloadSummary = storedKey, payload
				handoff := listenerwire.LegionHandoff{
					OriginalTopic: item.Topic, TargetSession: "ses_private_stored_recipient",
					RoleToken: "legion-infra-infra-206-reviewer", Project: "infra", Envelope: held,
				}
				data, err := json.Marshal(handoff)
				if err != nil {
					t.Fatal(err)
				}
				const seq = 7
				reader := &standInReader{stored: &bus.StoredMessage{Sequence: seq, Subject: subject, Data: data}}
				ack := bus.StoredAck{Sequence: seq, Duplicate: true, Resent: resent}
				var logs strings.Builder
				charge := &senderCharge{sender: "ses_stored_copy_sender"}
				record := &requestRecord{logger: logging.NewWithWriter("test", &logs), line: "listener send", laneKey: "target_session", item: &item, charge: charge}
				if path == "keyed_message_publish" {
					_, _, err = publishSend(t.Context(), reader, item.Topic, func(context.Context, contracts.Envelope) (bus.StoredAck, error) {
						return ack, nil
					}, record, requestSender{}, &item, true)
				} else {
					charge.published(ack, nil)
					handed := &legionHandedOff{LegionHandoff: handoff, subject: subject, ack: ack}
					handed.Envelope = item
					_, err = answerHandedOff(t.Context(), reader, requestSender{}, handed, &item, path == "keyed_handoff")
				}
				if !errors.Is(err, errStoredCopyUnread) || reader.reads != 1 {
					t.Fatalf("stored-copy read = %v, reads %d; want an unreadable copy after one read", err, reader.reads)
				}
				cause := err.Error()
				if !strings.Contains(cause, subject) || !strings.Contains(cause, storedKey) {
					t.Fatalf("fixture did not reach a diagnostic containing the stored subject and key: %v", err)
				}
				response := httptest.NewRecorder()
				record.refuseBusUnavailable(response, err)
				var refusal listenerwire.APIError
				if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
					t.Fatal(err)
				}
				wantCode := listenerwire.CodeStoredCopyUnread
				if resent {
					wantCode = listenerwire.CodeMaybeStored
				}
				if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "1" || refusal.Code != wantCode || refusal.Error == "" {
					t.Errorf("stored-copy refusal = %d %s, Retry-After %q; want 503, code %q and Retry-After 1", response.Code, response.Body.String(), response.Header().Get("Retry-After"), wantCode)
				}
				for _, private := range []string{subject, storedKey, payload, `"event_id"`} {
					if strings.Contains(response.Body.String(), private) {
						t.Errorf("stored-copy refusal exposes %q: %s", private, response.Body.String())
					}
				}
				lines := linesIn(logs.String(), "listener send", nil)
				if len(lines) != 1 || lines[0]["outcome"] != string(outcomeStoredCopyUnreadable) {
					t.Fatalf("stored-copy refusal wrote %v; want one stored_copy_unreadable record", lines)
				}
				if (lines[0]["sender"] == charge.sender) != resent {
					t.Errorf("stored-copy refusal changed sender charging: %v", lines[0])
				}
				if diagnostic, _ := lines[0]["error"].(string); diagnostic != cause {
					t.Errorf("server diagnostic = %q; want the complete cause %q", diagnostic, cause)
				}
			})
		}
	}
	t.Run("control_late_forward_preserves_its_diagnostic", func(t *testing.T) {
		const role = "late-frame-diagnostic"
		frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "late-frame-key")
		frame.IssuedAt = time.Unix(1_800_000_000, 0).UnixMilli()
		stored := bus.StoredMessage{Sequence: 11, Time: time.Unix(1_800_000_000, 0).Add(time.Hour)}
		withdrawn, err := lateFrameWithdrawn(t.Context(), listenerDeliveryHandlerConfig{edge: &edgeGrant{}}, frame, stored, role)
		if withdrawn || !errors.Is(err, errLateFrameUnsettled) || errors.Is(err, errStoredCopyUnread) {
			t.Fatalf("settle the edge listener's late frame = (%t, %v); want a late-frame settlement refusal, not a stored-copy read failure", withdrawn, err)
		}
		var logs strings.Builder
		record := &requestRecord{logger: logging.NewWithWriter("test", &logs), line: "listener publish", laneKey: "topic", item: &frame}
		response := httptest.NewRecorder()
		record.refuseBusUnavailable(response, err)
		var refusal listenerwire.APIError
		if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "1" || refusal.Code != listenerwire.CodeMaybeStored ||
			!strings.HasPrefix(refusal.Error, lateFrameUnsettledPrefix+": ") || strings.HasPrefix(refusal.Error, storedCopyUnreadablePrefix+": ") ||
			!strings.Contains(refusal.Error, "sequence 11") || !strings.Contains(refusal.Error, role) {
			t.Errorf("late-frame settlement refusal lost its branch-specific diagnostic or uncertainty: %d %s, Retry-After %q", response.Code, response.Body.String(), response.Header().Get("Retry-After"))
		}
		if lines := linesIn(logs.String(), "listener publish", nil); len(lines) != 1 || lines[0]["outcome"] != string(outcomeLateFrameUnsettled) || lines[0]["sender"] != nil {
			t.Errorf("late-frame settlement refusal wrote request records %v; want one uncharged forward_unsettled outcome", lines)
		}
	})
}

func TestALateForwardStoredCopyMismatchKeepsItsDiagnosticServerSide(t *testing.T) {
	for _, visibility := range []string{"shown_holder", "hidden_holder"} {
		for _, row := range []struct {
			name      string
			different bool
			late      bool
		}{
			{name: "same_raw_key_late_ack_control", late: true},
			{name: "different_raw_key_timely_ack_control", different: true},
			{name: "different_raw_key_late_ack", different: true, late: true},
		} {
			t.Run(visibility+"/"+row.name, func(t *testing.T) {
				rig, _ := newLateForwardRig(t)
				const role = "stored-copy-late-forward"
				const holder = "ses_stored_copy_late_holder"
				const storedKey = "late-forward:another-senders private-key"
				const payload = "the earlier sender's private role message"
				subject := contracts.LegacyAgentSubject(holder)
				item := newEnvelope("agent", contracts.RoleTopicPrefix+role, "the current sender's role message")
				item.SourceSession = "ses_stored_copy_late_current_sender"
				item.DedupeKey = storedKey
				if row.different {
					item.DedupeKey = "late-forward:another-senders\nprivate-key"
				}
				response := httptest.NewRecorder()
				record := &requestRecord{
					logger: rig.cfg().logger, line: "listener publish", route: publishRoute,
					requestID: row.name, laneKey: "topic", lane: item.Topic, item: &item,
					charge: &senderCharge{sender: item.SourceSession},
				}
				shown := roles.Resolution{State: roles.Live, Holder: holder}
				if visibility == "hidden_holder" {
					shown = roles.Resolution{State: roles.Unclaimed}
				}
				send := &roleSend{
					w: response, record: record, d: rig.deps, ctx: t.Context(), item: item,
					role: role, holder: holder, shown: shown, arrived: time.Now(), attempts: 1,
				}
				forwarded := send.forwardedTo(holder)
				earlier := newEnvelope("agent", item.Topic, payload)
				earlier.SourceSession = "ses_stored_copy_late_earlier_sender"
				earlier.DedupeKey = roleForwardDedupePrefix + storedKey
				if earlier.EventID == forwarded.EventID || earlier.SourceSession == forwarded.SourceSession {
					t.Fatal("the stored and requested frames must belong to different events and senders")
				}
				resolvedAt := rig.clock.Now()
				first, err := rig.harness.client.PublishStoredAck(rig.ctx, subject, earlier, bus.KeyedMsgID(earlier, subject))
				if err != nil || first.Duplicate || first.Sequence == 0 {
					t.Fatalf("store the earlier sender's frame = (%+v, %v); want a new stored sequence", first, err)
				}
				msgID := bus.KeyedMsgID(forwarded, subject)
				duplicate, err := rig.harness.client.PublishStoredAck(rig.ctx, subject, forwarded, msgID)
				if err != nil || !duplicate.Duplicate || duplicate.Sequence != first.Sequence {
					t.Fatalf("publish the current sender's frame = (%+v, %v); want the stream's duplicate at sequence %d", duplicate, err, first.Sequence)
				}
				before, err := rig.harness.client.NextStoredMessage(rig.ctx, subject, first.Sequence)
				if err != nil {
					t.Fatalf("read the earlier sender's stored frame: %v", err)
				}
				var held contracts.Envelope
				if err := json.Unmarshal(before.Data, &held); err != nil {
					t.Fatalf("decode the earlier sender's stored frame: %v", err)
				}
				if before.Sequence != first.Sequence || before.Subject != subject || held.DedupeKey != earlier.DedupeKey ||
					held.EventID != earlier.EventID || held.SourceSession != earlier.SourceSession || held.Payload != payload || held.PayloadSummary != payload {
					t.Fatalf("the duplicate did not preserve the earlier sender's raw frame: stored %+v, envelope %+v", before, held)
				}
				if different := held.DedupeKey != forwarded.DedupeKey; different != row.different {
					t.Fatalf("stored and requested raw keys differ = %t; want %t", different, row.different)
				}
				if row.late {
					rig.clock.advance(56 * time.Minute)
				}
				if late := roles.ForwardStoredTooLate(resolvedAt, rig.cfg().now(), listenerSendRequestBudget); late != row.late {
					t.Fatalf("acknowledgement past the forward fence = %t; want %t", late, row.late)
				}
				ack := bus.StoredAck{Sequence: duplicate.Sequence, Duplicate: duplicate.Duplicate, Resent: true}
				record.charge.stored()
				t.Logf("boundary inputs: NATS returned %+v; answeredLateForward receives %+v with supplied Resent and rig-clock lateness %t; no reconnect or HTTP ingress is driven", duplicate, ack, row.late)
				answered, past := send.answeredLateForward(t.Context(), resolvedAt, forwarded, msgID, bus.Keep{}, ack)
				wantAnswered := row.different && row.late
				if answered != wantAnswered || past != nil {
					t.Fatalf("late-forward boundary = (answered %t, past %+v); want answered %t and no withdrawal", answered, past, wantAnswered)
				}
				lines := linesIn(rig.harness.logs.String(), "listener publish", map[string]any{"request_id": row.name})
				deliveries := linesIn(rig.harness.logs.String(), "listener publish role send", map[string]any{"event_id": item.EventID})
				if !wantAnswered {
					if record.logged || response.Body.Len() != 0 || len(lines) != 0 || len(deliveries) != 0 {
						t.Errorf("control wrote a boundary refusal or outcome: body %q, records %v, deliveries %v", response.Body.String(), lines, deliveries)
					}
				} else {
					var refusal listenerwire.APIError
					if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
						t.Fatalf("decode the late-forward refusal %q: %v", response.Body.String(), err)
					}
					if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "1" ||
						refusal.Code != listenerwire.CodeMaybeStored || !strings.HasPrefix(refusal.Error, storedCopyUnreadablePrefix+": ") {
						t.Errorf("late-forward stored-copy refusal = %d %s, Retry-After %q; want generic stored-copy text, 503, maybe_stored and Retry-After 1", response.Code, response.Body.String(), response.Header().Get("Retry-After"))
					}
					for _, private := range []string{earlier.DedupeKey, subject, payload, earlier.EventID, earlier.SourceSession} {
						if strings.Contains(response.Body.String(), private) {
							t.Errorf("late-forward stored-copy refusal exposes %q: %s", private, response.Body.String())
						}
					}
					if len(lines) != 1 || lines[0]["status"] != float64(http.StatusServiceUnavailable) ||
						lines[0]["outcome"] != string(outcomeStoredCopyUnreadable) || lines[0]["sender"] != item.SourceSession {
						t.Errorf("late-forward stored-copy refusal changed request accounting: %v; want one charged stored_copy_unreadable 503", lines)
					}
					diagnosed := false
					for raw := range strings.SplitSeq(rig.harness.logs.String(), "\n") {
						var line map[string]any
						if json.Unmarshal([]byte(raw), &line) != nil {
							continue
						}
						cause, _ := line["error"].(string)
						diagnosed = diagnosed || strings.Contains(cause, subject) && strings.Contains(cause, earlier.DedupeKey) && strings.Contains(cause, "holds dedupe key")
					}
					if !diagnosed {
						t.Errorf("the server lost the stored subject and raw-key mismatch diagnostic:\n%s", rig.harness.logs.String())
					}
					if len(deliveries) != 1 || deliveries[0]["reason"] != string(sendDeliveryFailed) || deliveries[0]["attempts"] != float64(1) {
						t.Errorf("late-forward refusal changed delivery accounting: %v; want one failed delivery after one attempt", deliveries)
					}
				}
				after, err := rig.harness.client.NextStoredMessage(rig.ctx, subject, first.Sequence)
				if err != nil || after.Sequence != before.Sequence || after.Subject != before.Subject || !after.Time.Equal(before.Time) || !bytes.Equal(after.Data, before.Data) {
					t.Errorf("late-forward boundary changed the stored frame: before %+v, after %+v, error %v", before, after, err)
				}
				if after := rig.stored(subject); len(after) != 1 {
					t.Errorf("late-forward boundary left %d frames on %s; want the earlier sender's one unchanged frame", len(after), subject)
				}
			})
		}
	}
}

func TestAKeyedLookupFailureDoesNotClaimTheMessageMayBeStored(t *testing.T) {
	for _, row := range []struct {
		name            string
		holdLookup      bool
		holdMessage     bool
		denyLookup      bool
		wantStatus      int
		wantCode        string
		wantUnconfirmed bool
	}{
		{"unanswered_lookup_is_not_sent", true, false, false, http.StatusServiceUnavailable, listenerwire.CodeNotSent, false},
		{"denied_lookup_is_not_sent", false, false, true, http.StatusForbidden, "", false},
		{"control_unanswered_message_publish_may_be_stored", false, true, false, http.StatusServiceUnavailable, listenerwire.CodeMaybeStored, true},
		{"control_absent_id_allows_the_message_publish", false, false, false, http.StatusOK, "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			const target = "ses_keyed_lookup_outcome"
			subject := contracts.LegacyAgentSubject(target)
			var uri string
			var relay *listenerRelay
			fake := clocktest.New(time.Unix(0, 0))
			var client *bus.Client
			var err error
			if row.denyLookup {
				client = deniedGrantClient(t, bus.ExceptionTopicPrefix+subject)
			} else {
				uri = testnats.URL(t)
				relay = startListenerRelay(t, uri)
				client, err = bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1), answeredRequests(t), bus.WithPublishAcknowledgementClock(fake))
				if err != nil {
					t.Fatalf("connect through the relay: %v", err)
				}
				t.Cleanup(client.Close)
			}
			bustest.Fixture(client.Conn)
			state := budgetRouteDeps(t, client, fake)
			if err := state.sessions.Put(target, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
				t.Fatalf("register %s: %v", target, err)
			}
			if row.holdLookup {
				relay.arm(" "+bus.ExceptionTopicPrefix+subject+" ", 1)
			} else if row.holdMessage {
				relay.arm(" "+subject+" ", 1)
			}
			deadline := fake.Now().Add(sendRequestBudget)
			status, body, retryAfter, sendErr := sendThroughDispatch(t, state, sendHandler(state, logging.New("test")), target, func() {
				if row.holdLookup || row.holdMessage {
					fake.AwaitArmedAt(t, "the keyed send's request budget", deadline)
					testwait.Receive(t, "the relay to hold the selected exact publish subject", relay.swallowed)
					fake.Set(deadline)
				}
			})
			if status != row.wantStatus {
				t.Fatalf("send = %d %s (%v); want %d", status, body, sendErr, row.wantStatus)
			}
			if row.wantStatus == http.StatusOK {
				if sendErr != nil {
					t.Errorf("a lookup's absent-id answer prevented a new send: %v", sendErr)
				}
			} else {
				var refusal listenerwire.APIError
				if err := json.Unmarshal([]byte(body), &refusal); err != nil || refusal.Code != row.wantCode {
					t.Errorf("refusal = %s (%v); want code %q", body, err, row.wantCode)
				}
				if row.denyLookup {
					if retryAfter != "" || !strings.HasPrefix(refusal.Error, listenerwire.PublishDeniedPrefix+": ") || errors.Is(sendErr, dispatchenvoy.ErrUnavailable) {
						t.Errorf("denied lookup = %s (%v), Retry-After %q; want the unchanged grant refusal with no retry header", body, sendErr, retryAfter)
					}
				} else if strings.HasPrefix(refusal.Error, contracts.MessageNotSentPrefix+": ") != (row.wantCode == listenerwire.CodeNotSent) || retryAfter != "1" {
					t.Errorf("refusal = %s with Retry-After %q; want Retry-After 1, and an error opening with %q only where its code is %q", body, retryAfter, contracts.MessageNotSentPrefix+": ", listenerwire.CodeNotSent)
				}
				if !row.denyLookup && (!errors.Is(sendErr, dispatchenvoy.ErrUnavailable) || errors.Is(sendErr, dispatchenvoy.ErrStoreUnconfirmed) != row.wantUnconfirmed || errors.Is(sendErr, dispatchenvoy.ErrReceiptTimeout)) {
					t.Errorf("Dispatch read the failure as %v; want unavailable, store-unconfirmed %t, and no receipt timeout", sendErr, row.wantUnconfirmed)
				}
			}
			direct := client
			if !row.denyLookup {
				direct = setupPublishTestClientOn(t, uri)
			}
			wantStored := uint64(0)
			if row.wantStatus == http.StatusOK {
				wantStored = 1
			}
			if count := keyedBoundaryStoredOn(t, direct, subject); count != wantStored {
				t.Errorf("stream holds %d message copies; want %d", count, wantStored)
			}
			if count := keyedBoundaryStoredOn(t, direct, bus.ExceptionTopicPrefix+subject); count != 0 {
				t.Errorf("lookup stored %d exception-lane messages; want none", count)
			}
		})
	}
}

func keyedBoundaryDeps(t *testing.T, client *bus.Client) *listenerDeps {
	t.Helper()
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the listener's interest and claim stores: %v", err)
	}
	waitForRegistry(t, registry)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the listener's session store: %v", err)
	}
	waitForSessions(t, sessions)
	deps := holdRouteBounds(withRoleClaimDrain(t, &listenerDeps{client: client, registry: registry, sessions: sessions}))
	holdDeliveryBounds(deps.delivery)
	useDispatchPrincipal(deps, rigDispatchPrincipal)
	return deps
}

func TestConcurrentKeyedMarkedSendsKeepTheFirstStoredDestination(t *testing.T) {
	for _, row := range []struct {
		name        string
		removeClaim bool
		keepFor     string
	}{
		{"claim_removed_without_keep", true, ""},
		{"claim_removed_with_keep", true, "3h"},
		{"control_claim_still_held_without_keep", false, ""},
		{"control_claim_still_held_with_keep", false, "3h"},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri := testnats.URL(t)
			direct := setupPublishTestClientOn(t, uri)
			first := keyedBoundaryDeps(t, direct)
			proxy := testnats.StartProxy(t, uri)
			secondClient := setupPublishTestClientOn(t, proxy.URL())
			second := keyedBoundaryDeps(t, secondClient)
			const target = "ses_keyed_concurrent_holder"
			const stopped = "ses_keyed_concurrent_daemon_target"
			const key = "concurrent-role:steer"
			entry := legionAgentEntry(stopped, "INFRA-206", "reviewer")
			withLegionAgent(t, second, entry, handoffRegistryOptions(t)...)
			holdRouteBounds(first)
			claimRole(t, first, target, entry.RoleToken)
			second.wakes = newRigWakeReporter(t, uri)
			wakes := subscribeWakes(t, direct.Conn)
			claimBucket, err := direct.JS().KeyValue(bus.RoleClaimBucket)
			if err != nil {
				t.Fatalf("open the claim bucket: %v", err)
			}

			held := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket, `"last_by_subj":"$KV.`+bus.RoleClaimBucket+`.`+entry.RoleToken+`"`)
			t.Cleanup(held.Release)
			secondRoute := sendHandler(second, logging.New("test"))
			pending := startWebhookDelivery(secondRoute, keyedBoundaryDispatchRequest(testwait.Context(t), target, entry.RoleToken, key, row.keepFor))
			testwait.Receive(t, "the second send to finish its absent-ID lookup and wait before reading the claim", held.Held())

			response := keyedBoundaryServe(sendHandler(first, logging.New("test")), keyedBoundaryDispatchRequest(testwait.Context(t), target, entry.RoleToken, key, row.keepFor))
			requireStatus(t, response, http.StatusOK, "the first send while its target holds the claim")
			stored := keyedBoundaryAnswer(t, response)
			if stored.Duplicate || stored.Recipient != target {
				t.Fatalf("first send = %s; want a new stored copy for %s", response.Body.String(), target)
			}
			if count := keyedBoundaryStoredOn(t, direct, contracts.LegacyAgentSubject(target)); count != 1 {
				t.Fatalf("first send stored %d session copies; want 1 before changing the claim", count)
			}
			if row.removeClaim {
				if err := claimBucket.Delete(entry.RoleToken); err != nil {
					t.Fatalf("remove the claim after the first send stored: %v", err)
				}
			}
			held.Release()
			repeated := testwait.Receive(t, "the second send to resolve the stored destination", pending)
			answer := keyedBoundaryAnswer(t, repeated)
			if repeated.Code != http.StatusOK || !answer.Duplicate || answer.Recipient != target || answer.EventID != stored.EventID {
				t.Errorf("second send = %d %s; want 200 duplicate event %s for %s", repeated.Code, repeated.Body.String(), stored.EventID, target)
			}
			if count := keyedBoundaryStoredOn(t, direct, contracts.LegacyAgentSubject(target)); count != 1 {
				t.Errorf("second send left %d session copies; want the original one", count)
			}
			if count, _ := handoffs(t, direct, stopped); count != 0 {
				t.Errorf("second send stored %d handoffs beside its session copy; want none", count)
			}
			if _, kept := readKeptRoleMessage(t, direct, entry.RoleToken); kept {
				t.Errorf("second send kept another copy for the role beside the first session copy")
			}
			requireNoWake(t, second.wakes, wakes, wakeKindRole, entry.RoleToken)
		})
	}

	t.Run("control_new_unclaimed_key_is_actually_handed_off", func(t *testing.T) {
		rig := newKnownSessionRig(t)
		useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
		const target = "ses_keyed_unclaimed_original"
		const stopped = "ses_keyed_unclaimed_actual"
		entry := legionAgentEntry(stopped, "INFRA-206", "reviewer")
		withLegionAgent(t, rig.deps, entry, handoffRegistryOptions(t)...)
		response := keyedBoundaryServe(rig.mux, keyedBoundaryDispatchRequest(testwait.Context(t), target, entry.RoleToken, "new-unclaimed:steer", ""))
		requireStatus(t, response, http.StatusOK, "a new keyed send to an unclaimed Legion role")
		answer := keyedBoundaryAnswer(t, response)
		if answer.Duplicate || answer.Recipient != stopped {
			t.Errorf("new send = %s; want a new handoff to %s", response.Body.String(), stopped)
		}
		if count, data := handoffs(t, rig.harness.client, stopped); count != 1 {
			t.Errorf("new send stored %d handoffs; want 1", count)
		} else if wire := decodeHandoff(t, data); wire.TargetSession != stopped || wire.OriginalTopic != contracts.LegacyAgentSubject(target) {
			t.Errorf("handoff = %+v; want the original topic addressed to %s", wire, stopped)
		}
		assertNothingKept(t, rig.harness.client, entry.RoleToken)
	})
}

func TestAKeyedRetryKeepsAHandoffStoredUnderTheOldID(t *testing.T) {
	for _, route := range []struct {
		name   string
		marked bool
	}{
		{"session_route", false},
		{"marked_role_route", true},
	} {
		t.Run(route.name, func(t *testing.T) {
			for _, row := range []struct {
				name          string
				key           string
				undeployed    bool
				wantCount     uint64
				wantDuplicate bool
			}{
				{"retry_preserves_the_retained_old_id_handoff", "before-upgrade:steer", false, 1, true},
				{"control_an_unrelated_key_stores_a_new_handoff", "after-upgrade:steer", false, 2, false},
				{"undeployed_lookup_lane_retry_preserves_the_retained_old_id_handoff", "before-upgrade:steer", true, 1, true},
				{"undeployed_lookup_lane_control_an_unrelated_key_stores_a_new_handoff", "after-upgrade:steer", true, 2, false},
			} {
				t.Run(row.name, func(t *testing.T) {
					rig := newKnownSessionRig(t, bus.WithStreamSubjectsRefresh(100*time.Millisecond))
					useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
					const target = "ses_keyed_upgrade_target"
					entry := legionAgentEntry(target, "INFRA-206", "reviewer")
					withLegionAgent(t, rig.deps, entry, handoffRegistryOptions(t)...)
					original := contracts.Envelope{
						EventID:        "0193f2c1-7a7d-7c4e-9c1a-5b1d2e3f4a5b",
						Source:         "dispatch",
						SourceEventID:  "0193f2c1-7a7d-7c4e-9c1a-5b1d2e3f4a5c",
						Topic:          "notifications.agent.ses_keyed_upgrade_target",
						DedupeKey:      "agent.ses_keyed_upgrade_target.before-upgrade:steer",
						IssuedAt:       time.Now().UnixMilli(),
						PayloadSummary: "for the role's recipient",
						TraceID:        "0193f2c1-7a7d-7c4e-9c1a-5b1d2e3f4a5d",
					}
					if err := original.Validate(); err != nil {
						t.Fatalf("the retained envelope is invalid: %v", err)
					}
					role := ""
					if route.marked {
						role = entry.RoleToken
						original.Role = role
					}
					frame := struct {
						OriginalTopic string             `json:"original_topic"`
						TargetSession string             `json:"target_session"`
						RoleToken     string             `json:"role_token"`
						Project       string             `json:"project"`
						Envelope      contracts.Envelope `json:"envelope"`
					}{
						OriginalTopic: original.Topic,
						TargetSession: target,
						RoleToken:     entry.RoleToken,
						Project:       "infra",
						Envelope:      original,
					}
					data, err := json.Marshal(frame)
					if err != nil {
						t.Fatalf("encode the retained handoff: %v", err)
					}
					decodeHandoff(t, data)
					subject := "notifications.legion.infra.agents.ses_keyed_upgrade_target"
					if row.undeployed {
						narrowAwayLookupLane(t, rig.harness.client, original.Topic)
						if !rig.harness.client.DeployedStreamCaptures(subject) || !rig.harness.client.DeployedStreamCaptures(original.Topic) {
							t.Fatalf("the narrowed stream does not capture %s and %s, so neither the hand-off nor a copy could be stored", subject, original.Topic)
						}
					}
					msgID := "legion.handoff." + original.DedupeKey + ":" + subject
					seed, err := rig.harness.client.PublishRetained(testwait.Context(t), subject, data, msgID)
					if err != nil || seed.Duplicate {
						t.Fatalf("store the retained handoff: %+v, %v; want a new copy", seed, err)
					}
					if count, storedData := handoffs(t, rig.harness.client, target); count != 1 {
						t.Fatalf("seed stored %d handoffs; want 1", count)
					} else if wire := decodeHandoff(t, storedData); wire.TargetSession != target {
						t.Fatalf("retained handoff targets %s; want %s", wire.TargetSession, target)
					}

					response := keyedBoundaryServe(rig.mux, keyedBoundaryDispatchRequest(testwait.Context(t), target, role, row.key, ""))
					requireStatus(t, response, http.StatusOK, "the send with a retained handoff on the stream")
					answer := keyedBoundaryAnswer(t, response)
					if answer.Recipient != target || answer.Duplicate != row.wantDuplicate {
						t.Errorf("answer = %s; want recipient %s, duplicate %t", response.Body.String(), target, row.wantDuplicate)
					}
					if row.wantDuplicate && answer.EventID != original.EventID {
						t.Errorf("retry answered event %s; want retained event %s", answer.EventID, original.EventID)
					}
					if !row.wantDuplicate && answer.EventID == original.EventID {
						t.Errorf("an unrelated key was answered with the retained event %s", original.EventID)
					}
					if count, _ := handoffs(t, rig.harness.client, target); count != row.wantCount {
						t.Errorf("send left %d handoffs; want %d", count, row.wantCount)
					}
					if count := keyedBoundaryStoredOn(t, rig.harness.client, original.Topic); count != 0 {
						t.Errorf("send stored %d session copies beside the handoff; want none", count)
					}
					assertNothingKept(t, rig.harness.client, entry.RoleToken)
				})
			}
		})
	}
}

func TestAKeyedRetryAfterANarrowingTookTheLookupLaneStoresASecondHandoff(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name   string
		marked bool
	}{
		{"session_route", false},
		{"marked_role_route", true},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := newKnownSessionRig(t, bus.WithStreamSubjectsRefresh(100*time.Millisecond))
			useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
			const target = "ses_keyed_narrowed_target"
			entry := legionAgentEntry(target, "INFRA-206", "reviewer")
			withLegionAgent(t, rig.deps, entry, handoffRegistryOptions(t)...)
			role := ""
			if route.marked {
				role = entry.RoleToken
			}
			const key = "deployed-then-narrowed:steer"
			first := keyedBoundaryServe(rig.mux, keyedBoundaryDispatchRequest(testwait.Context(t), target, role, key, ""))
			requireStatus(t, first, http.StatusOK, "the first keyed send while the lookup lane is deployed")
			if count, _ := handoffs(t, rig.harness.client, target); count != 1 {
				t.Fatalf("the first send stored %d hand-offs; want 1", count)
			}
			narrowAwayLookupLane(t, rig.harness.client, contracts.LegacyAgentSubject(target))
			if handoff := listenerwire.LegionHandoffSubject("infra", target); !rig.harness.client.DeployedStreamCaptures(handoff) {
				t.Fatalf("the narrowed stream does not capture %s, so the retry's hand-off would be refused", handoff)
			}
			retry := keyedBoundaryServe(rig.mux, keyedBoundaryDispatchRequest(testwait.Context(t), target, role, key, ""))
			requireStatus(t, retry, http.StatusOK, "the retry after a narrowing took the lookup lane")
			if answer := keyedBoundaryAnswer(t, retry); answer.Duplicate {
				t.Errorf("the retry answered %s as a duplicate; today it stores a second hand-off under the earlier build's id", retry.Body.String())
			}
			if count, _ := handoffs(t, rig.harness.client, target); count != 2 {
				t.Errorf("the retry left %d hand-offs; today it stores a second one under the earlier build's id, want 2", count)
			}
		})
	}
}

func TestAKeyedRetryThatAnEarlierBuildServesAfterThisBuildHandedTheKeyOffStoresASecondHandoff(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name   string
		marked bool
	}{
		{"session_route", false},
		{"marked_role_route", true},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := newKnownSessionRig(t)
			useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
			const target = "ses_keyed_rollback_target"
			entry := legionAgentEntry(target, "INFRA-206", "reviewer")
			withLegionAgent(t, rig.deps, entry, handoffRegistryOptions(t)...)
			role := ""
			if route.marked {
				role = entry.RoleToken
			}
			first := keyedBoundaryServe(rig.mux, keyedBoundaryDispatchRequest(testwait.Context(t), target, role, "this-build-then-earlier:steer", ""))
			requireStatus(t, first, http.StatusOK, "the first keyed send, at this build")
			count, data := handoffs(t, rig.harness.client, target)
			if count != 1 {
				t.Fatalf("the first send stored %d hand-offs; want 1", count)
			}
			var stored listenerwire.LegionHandoff
			if err := json.Unmarshal(data, &stored); err != nil {
				t.Fatalf("decode the stored hand-off: %v", err)
			}
			subject := listenerwire.LegionHandoffSubject("infra", target)
			earlier, err := rig.harness.client.PublishRetained(testwait.Context(t), subject, data, "legion.handoff."+stored.Envelope.DedupeKey+":"+subject)
			if err != nil {
				t.Fatalf("publish the retry's hand-off as an earlier build does, under its subject-specific id with no lookup: %v", err)
			}
			if earlier.Duplicate {
				t.Errorf("the earlier build's retry was answered as a duplicate; during a rollout or a rollback it stores a second hand-off on %s", subject)
			}
			if count, _ := handoffs(t, rig.harness.client, target); count != 2 {
				t.Errorf("the earlier build's retry left %d hand-offs on %s; during a rollout or a rollback it stores a second one, want 2", count, subject)
			}
		})
	}
}

// A listener send line holds no text of a message: a keyed send's retry reads its stored copy through
// readKeyedCopy, and a copy that does not decode is logged by refuseBusUnavailable with its decode fault
// alone (contracts.DecodeFault), as storedCopy logs it, so no value of the copy reaches the line. Cases:
// the copy on the send's own topic, and a hand-off copy.
func TestAKeyedRetryWhoseStoredCopyDoesNotDecodeLogsNoTextOfIt(t *testing.T) {
	const handoffSubject = "notifications.legion.infra.agents.ses_log_text_recipient"
	for _, handoff := range []bool{false, true} {
		t.Run(fmt.Sprintf("handoff_%t", handoff), func(t *testing.T) {
			item := listenerTestEnvelope("notifications.agent.ses_log_text_keyed", "log-text-keyed-key")
			subject, data := item.Topic, logTextUnreadable(item.Topic, `"issued_at":`+logTextNumber)
			if handoff {
				subject = handoffSubject
				data = fmt.Appendf(nil, `{"original_topic":%q,"target_session":"ses_log_text_recipient","envelope":%s}`, item.Topic, data)
			}
			const seq = 9
			reader := &standInReader{stored: &bus.StoredMessage{Sequence: seq, Subject: subject, Data: data}}
			var logs strings.Builder
			record := &requestRecord{logger: logging.NewWithWriter("test", &logs), line: "listener send", laneKey: "target_session", item: &item, charge: &senderCharge{sender: "ses_log_text_sender"}}
			_, _, err := publishSend(t.Context(), reader, item.Topic, func(context.Context, contracts.Envelope) (bus.StoredAck, error) {
				return bus.StoredAck{Sequence: seq, Duplicate: true}, nil
			}, record, requestSender{}, &item, true)
			if !errors.Is(err, errStoredCopyUnread) || reader.reads != 1 {
				t.Fatalf("UNKNOWN: the keyed retry's stored-copy read = %v after %d reads, want an unreadable copy after one read", err, reader.reads)
			}
			record.refuseBusUnavailable(httptest.NewRecorder(), err)
			if !strings.Contains(logs.String(), "listener send") {
				t.Fatalf("UNKNOWN: the refusal wrote no listener send line: %s", logs.String())
			}
			if strings.Contains(logs.String(), logTextNumber) {
				t.Errorf("the listener send line of a keyed retry whose stored copy does not decode holds %s, a number of that message: %s", logTextNumber, logs.String())
			}
		})
	}
}

func sendThroughDispatch(t *testing.T, d *listenerDeps, mux http.Handler, target string, drive func()) (status int, body, retryAfter string, err error) {
	t.Helper()
	routes, tokenFile := dispatchsListener(t, d, mux)
	type answer struct {
		status     int
		body       string
		retryAfter string
	}
	answered := make(chan answer, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder := httptest.NewRecorder()
		routes.ServeHTTP(recorder, r)
		answered <- answer{recorder.Code, recorder.Body.String(), recorder.Header().Get("Retry-After")}
		for key, values := range recorder.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
	}))
	t.Cleanup(func() {
		testwait.Returns(t, "the HTTP listener to close after the send request ends", listener.Close)
	})
	clientDone := make(chan error, 1)
	go func() {
		_, err := dispatchenvoy.New(listener.URL, dispatchenvoy.WithClock(clocktest.Held()), dispatchenvoy.WithAccountTokenFile(tokenFile)).Send(t.Context(), dispatchenvoy.SendInput{
			TargetSession: target, Message: "may be stored", Payload: json.RawMessage(`{}`), IdempotencyKey: "maybe-stored-" + target,
		})
		clientDone <- err
	}()
	drive()
	err = testwait.Receive(t, "Dispatch's send to "+target+" to return the listener's answer", clientDone)
	got := testwait.Receive(t, "the HTTP listener to record the send's answer", answered)
	return got.status, got.body, got.retryAfter, err
}
