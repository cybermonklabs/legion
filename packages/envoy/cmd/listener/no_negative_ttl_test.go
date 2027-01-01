package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bodybudget"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cistore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ghrename"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/mergestate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/webhook"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func notificationsTTLSource(t *testing.T, client *bus.Client) {
	t.Helper()
	testnats.CreateKeyValueOn(t, client.Conn, &nats.KeyValueConfig{Bucket: native.ContextRecordsBucket})
	info, err := client.JS().StreamInfo(bus.Stream, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	config := info.Config
	config.Sources = []*nats.StreamSource{{
		Name: "KV_" + native.ContextRecordsBucket,
		SubjectTransforms: []nats.SubjectTransformConfig{
			{Source: "$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".*.*", Destination: native.ContextPrefix + "{{wildcard(1)}}.{{wildcard(2)}}"},
			{Source: native.ContextSyncKeySubject, Destination: native.ContextSyncSubject},
		},
	}}
	if _, err := client.JS().UpdateStream(&config, nats.Context(testwait.Context(t))); err != nil {
		t.Fatalf("source context records into the notification stream: %v", err)
	}
	if config.AllowMsgTTL {
		t.Fatal("the notification stream permits message TTLs; the writer proof requires the declared disabled capability")
	}
}

func notificationsTTLHeaders(t *testing.T, client *bus.Client) {
	t.Helper()
	info, err := client.JS().StreamInfo(bus.Stream, nats.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the written notification stream: %v", err)
	}
	if info.Config.AllowMsgTTL || len(info.Config.Sources) != 1 || info.Config.Sources[0].Name != "KV_"+native.ContextRecordsBucket {
		t.Fatalf("the writer fixture changed its TTL capability or context source: %+v", info.Config)
	}
	messages := streamMessages(t, client.JS(), bus.Stream)
	if len(messages) == 0 {
		t.Fatal("the notification stream holds no writer copies")
	}
	for _, message := range messages {
		for name, values := range message.Header {
			if !strings.EqualFold(name, nats.MsgTTLHdr) {
				continue
			}
			for _, value := range values {
				ttl := strings.TrimSpace(value)
				if strings.EqualFold(ttl, "never") || strings.HasPrefix(ttl, "-") {
					t.Errorf("stored message %d on %s carries forbidden %s: %q", message.Sequence, message.Subject, name, value)
				}
			}
		}
	}
	t.Logf("inspected headers of all %d messages stored in %s", len(messages), bus.Stream)
}

func notificationsTTLStored(t *testing.T, client *bus.Client, what, subject string, matches func(*nats.RawStreamMsg) bool) *nats.RawStreamMsg {
	t.Helper()
	var found *nats.RawStreamMsg
	testwait.Until(t, what+" to have its acknowledged copy on "+subject, func() (int, bool) {
		messages, err := readStored(testwait.Context(t), client, subject)
		if err != nil {
			t.Fatalf("read %s's stored copy: %v", what, err)
		}
		for _, message := range messages {
			raw, err := client.JS().GetMsg(bus.Stream, message.Sequence, nats.Context(testwait.Context(t)))
			if err != nil {
				t.Fatalf("read %s's stored headers at %d: %v", what, message.Sequence, err)
			}
			if matches(raw) {
				found = raw
				return len(messages), true
			}
		}
		return len(messages), false
	})
	if found.Sequence == 0 || !bus.SubjectContains(subject, found.Subject) {
		t.Fatalf("%s stored %+v, want a nonzero sequence matching %s", what, found, subject)
	}
	t.Logf("%s acknowledged and stored at %d on %s", what, found.Sequence, found.Subject)
	return found
}

func notificationsTTLEvent(t *testing.T, client *bus.Client, what, subject, eventID string) *nats.RawStreamMsg {
	t.Helper()
	if eventID == "" {
		t.Fatalf("%s acknowledged no event ID", what)
	}
	return notificationsTTLStored(t, client, what, subject, func(raw *nats.RawStreamMsg) bool {
		var item contracts.Envelope
		return json.Unmarshal(raw.Data, &item) == nil && item.EventID == eventID
	})
}

func notificationsTTLAnswer(t *testing.T, what string, recorder *httptest.ResponseRecorder, status int) contracts.Envelope {
	t.Helper()
	var answer contracts.Envelope
	if recorder.Code != status || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil || answer.EventID == "" {
		t.Fatalf("%s answered %d %s, want %d acknowledging its event", what, recorder.Code, recorder.Body.String(), status)
	}
	return answer
}

func TestNoWriteIntoNotificationsCarriesANegativeTTL(t *testing.T) {
	t.Parallel()
	t.Run("message routes and role writers", func(t *testing.T) {
		rig := newCrashRig(t)
		client, cfg := rig.harness.client, rig.cfg()
		addStreamSubject(t, client.JS(), "notifications.envoy.notice.>")
		notificationsTTLSource(t, client)
		defer notificationsTTLHeaders(t, client)
		post := func(path string, fields map[string]any, dispatch bool, status int) contracts.Envelope {
			t.Helper()
			request := postJSON("/v1/messages/"+path, messageJSON(t, fields, nil))
			if dispatch {
				useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
				request = request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
			}
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, request)
			return notificationsTTLAnswer(t, path, recorder, status)
		}
		const target = "ses_ttl_direct"
		if err := rig.harness.sessions.Put(target, session.SessionEntry{MachineID: "other-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register the direct target: %v", err)
		}
		for _, keyed := range []bool{false, true} {
			fields := map[string]any{"target_session": target, "source": "agent", "source_session": "ses_ttl_sender", "message": "direct stored copy"}
			if keyed {
				fields["idempotency_key"] = "ttl-direct-key"
			}
			answer := post("send", fields, false, http.StatusOK)
			copy := notificationsTTLEvent(t, client, fmt.Sprintf("send keyed=%t", keyed), contracts.LegacyAgentSubject(target), answer.EventID)
			var stored contracts.Envelope
			if json.Unmarshal(copy.Data, &stored) != nil || stored.PayloadSummary != "direct stored copy" || stored.DedupeKey != answer.DedupeKey {
				t.Fatalf("the direct send stored %s, want the acknowledged payload and key %s", copy.Data, answer.DedupeKey)
			}
		}
		for _, keyed := range []bool{false, true} {
			topic := fmt.Sprintf("notifications.team.ttl-%t", keyed)
			fields := map[string]any{"topic": topic, "source": "agent", "message": "team stored copy"}
			if keyed {
				fields["idempotency_key"] = "ttl-team-key"
			}
			answer := post("publish", fields, false, http.StatusOK)
			notificationsTTLEvent(t, client, fmt.Sprintf("publish keyed=%t", keyed), topic, answer.EventID)
		}

		const old, holder, role = "ses_ttl_old", "ses_ttl_holder", "ttl-takeover"
		rig.gone(old)
		rig.claim(rig.away, old, role)
		original := rig.publish(role, "unread role frame")
		if original.status != http.StatusOK || original.Holder != old {
			t.Fatalf("live role publish answered %d %s, want 200 stored for %s", original.status, original.raw, old)
		}
		notificationsTTLEvent(t, client, "live role publish forward", contracts.LegacyAgentSubject(old), original.EventID)
		keyedRole := post("publish", map[string]any{
			"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": "ses_ttl_sender",
			"message": "keyed live role frame", "idempotency_key": "ttl-live-role",
		}, false, http.StatusOK)
		notificationsTTLEvent(t, client, "keyed live role publish", contracts.LegacyAgentSubject(old), keyedRole.EventID)
		markedRole := post("send", map[string]any{
			"target_session": old, "role": role, "source": "dispatch",
			"message": "live role-marked send", "idempotency_key": "ttl-live-marked",
		}, true, http.StatusOK)
		notificationsTTLEvent(t, client, "live role-marked send", contracts.LegacyAgentSubject(old), markedRole.EventID)
		standIn := rig.relayed(holder, answerDone)
		rig.claim(rig.mux, holder, role)
		crashAwaitEvents(t, standIn, []string{original.EventID, keyedRole.EventID, markedRole.EventID}, nil, "the takeover's new holder")
		rig.idle(cfg, role)
		records, err := client.TakeoverRecords(rig.ctx, role)
		if err != nil || len(records) != 1 {
			t.Fatalf("the acknowledged takeover holds %d records (%v), want one", len(records), err)
		}
		record := records[0]
		notificationsTTLStored(t, client, "takeover claim and progress", record.Subject, func(raw *nats.RawStreamMsg) bool { return raw.Sequence == record.Sequence })
		notificationsTTLEvent(t, client, "takeover kept copy", bus.KeptRoleSubject(role), original.EventID)
		notificationsTTLEvent(t, client, "kept-lane forward", contracts.LegacyAgentSubject(holder), original.EventID)
		notificationsTTLStored(t, client, "kept cursor claim and completion", bus.KeptRoleCursorSubject(role), func(raw *nats.RawStreamMsg) bool {
			var cursor bus.KeptRoleCursor
			return json.Unmarshal(raw.Data, &cursor) == nil && cursor.Kept != 0 && cursor.Claiming == 0
		})
		laneItem := rig.onLane(role, "core role-lane forward")
		notificationsTTLEvent(t, client, "core role-lane forward", contracts.LegacyAgentSubject(holder), laneItem.EventID)
		crashAwaitEvents(t, standIn, []string{laneItem.EventID}, nil, "the core role-lane forward")
		cfg.roleForwards.settled(t)

		const handoverRole, previous, successor = "ttl-handover", "ses_ttl_previous", "ses_ttl_successor"
		if err := publishHandover(rig.ctx, cfg, handoverRole, previous, successor); err != nil {
			t.Fatalf("the listener handover record was not acknowledged: %v", err)
		}
		notificationsTTLStored(t, client, "listener handover record", bus.HandoverSubject(handoverRole, previous, successor), func(raw *nats.RawStreamMsg) bool {
			var value bus.TakeoverRecord
			return json.Unmarshal(raw.Data, &value) == nil && value.ClaimedAt > 0
		})
		direct := listenerTestEnvelope(contracts.LegacyAgentSubject(previous), "ttl-handover-direct")
		frame := checkedStoredFrame(t, direct.Topic, marshalListenerEnvelope(t, direct))
		if err := handOverDirectFrame(rig.ctx, cfg, previous, successor, frame, bus.StoredMessage{Sequence: 41, Keep: bus.Keep{Origin: contracts.LegacyAgentSubject(previous)}}); err != nil {
			t.Fatalf("the direct handover copy was not acknowledged: %v", err)
		}
		notificationsTTLEvent(t, client, "direct handover copy", contracts.LegacyAgentSubject(successor), direct.EventID)
		at := cfg.now()
		if err := handoverPending(rig.ctx, cfg, bus.TakeoverRecord{Role: handoverRole, Previous: previous, ClaimedAt: at.UnixMilli()}, successor, at, at.Add(handoverRecordLife)); err != nil {
			t.Fatalf("the pending-handover notice was not acknowledged: %v", err)
		}
		noticeLane := func(session string) string {
			return laneSubject(t, func() (string, error) { return native.NoticeSubject(contracts.NoProject, session) })
		}
		notificationsTTLStored(t, client, "pending handover notice", noticeLane(successor), func(raw *nats.RawStreamMsg) bool {
			var item contracts.Envelope
			return json.Unmarshal(raw.Data, &item) == nil && item.Source == "envoy"
		})
		withdrawn := listenerTestEnvelope(contracts.RoleTopicPrefix+"ttl-withdrawn", "publish.ttl-withdrawn")
		if wrote, err := withdrawLateForward(rig.ctx, cfg, "ttl-withdrawn", previous, withdrawn, 43, bus.Keep{}); err != nil || !wrote {
			t.Fatalf("the late-forward withdrawal was not acknowledged: %t, %v", wrote, err)
		}
		notificationsTTLStored(t, client, "late-forward withdrawal", bus.KeptRoleSubject("ttl-withdrawn"), func(raw *nats.RawStreamMsg) bool {
			var item contracts.Envelope
			return json.Unmarshal(raw.Data, &item) == nil && item.EventID == withdrawn.EventID && strings.HasPrefix(item.DedupeKey, bus.WithdrawnCopyPrefix)
		})
		tooLarge := listenerTestEnvelope(contracts.RoleTopicPrefix+"ttl-origin", "publish.ttl-origin")
		tooLarge.Source, tooLarge.SourceSession = "agent", "ses_ttl_origin_sender"
		ended := endedOriginCopy{path: originCopyLane, role: "ttl-origin", origin: tooLarge.Topic, sequence: 44, item: tooLarge, refusal: &bus.OriginTooLargeError{Origin: tooLarge.Topic}}
		if err := ended.end(rig.ctx, cfg); err != nil {
			t.Fatalf("the dead letter of a copy too large with its origin was not acknowledged: %v", err)
		}
		notificationsTTLStored(t, client, "too-large origin dead letter", noticeLane(tooLarge.SourceSession), func(raw *nats.RawStreamMsg) bool {
			var letter contracts.Envelope
			return json.Unmarshal(raw.Data, &letter) == nil && letter.Source == "envoy" && letter.SourceEventID == tooLarge.EventID
		})

		var expiring []string
		deadLetterEvents := map[string]string{}
		for _, row := range []struct {
			role, path, keepFor string
			dispatch            bool
		}{
			{"ttl-dead-letter", "publish", "", false},
			{"ttl-keep-publish", "publish", "1m", true},
			{"ttl-keep-send", "send", "1m", true},
			{"ttl-default-send", "send", "", true},
		} {
			fields := roleMessage(row.role, "ses_ttl_dead_sender", "kept until its window ends")
			if row.path == "send" {
				delete(fields, "topic")
				fields["role"], fields["target_session"] = row.role, previous
			}
			if row.keepFor != "" {
				fields["source"], fields["keep_for"], fields["idempotency_key"] = "dispatch", row.keepFor, row.role
			}
			answer := post(row.path, fields, row.dispatch, http.StatusAccepted)
			subject := bus.KeptRoleSubject(row.role)
			if row.keepFor != "" {
				subject = bus.KeptRoleForSubject(time.Minute, row.role)
			}
			copy := notificationsTTLEvent(t, client, row.path+" kept copy "+row.role, subject, answer.EventID)
			if row.keepFor != "" && (copy.Header.Get(bus.KeptKeepForHeader) != "1m0s" || copy.Header.Get(bus.KeptKeepKeyHeader) != answer.DedupeKey) {
				t.Fatalf("the positive keep-time copy lost its keep semantics: %v", copy.Header)
			}
			if row.keepFor == "" {
				deadLetterEvents[row.role] = answer.EventID
			}
			rig.idle(cfg, row.role)
			expiring = append(expiring, row.role)
		}
		const outboxRole, daemonRole = "ttl-outbox-expiry", "ttl-daemon-dead-letter"
		outbox := outboxCopy(outboxRole, "", "an outbox copy whose window ends")
		outboxKept, err := keepRoleMessage(cfg, outboxRole, outbox, bus.Keep{})
		if err != nil || outboxKept.sequence == 0 {
			t.Fatalf("the outbox kept copy was not acknowledged: %+v, %v", outboxKept, err)
		}
		notificationsTTLEvent(t, client, "outbox kept copy", bus.KeptRoleSubject(outboxRole), outbox.EventID)
		daemon := listenerCopy(daemonRole, receiptDaemon, "a daemon's kept copy whose window ends")
		daemonKept, err := keepRoleMessage(cfg, daemonRole, daemon, bus.Keep{Receipts: true})
		if err != nil || daemonKept.sequence == 0 {
			t.Fatalf("the daemon kept copy was not acknowledged: %+v, %v", daemonKept, err)
		}
		notificationsTTLEvent(t, client, "daemon kept copy", bus.KeptRoleSubject(daemonRole), daemon.EventID)
		expiring = append(expiring, outboxRole, daemonRole)
		rig.clock.advance(4 * time.Hour)
		rig.sweep(cfg, "ttl-dead-letter")
		for _, role := range expiring {
			rig.idle(cfg, role)
		}
		for _, role := range []string{"ttl-keep-publish", "ttl-keep-send"} {
			notificationsTTLStored(t, client, "Dispatch kept-copy expiry "+role, bus.KeptExpiredSubject(role), func(raw *nats.RawStreamMsg) bool {
				var notice bus.KeptCopyExpiry
				return json.Unmarshal(raw.Data, &notice) == nil && notice.Role == role && notice.Sequence != 0 && notice.KeepFor == "1m0s"
			})
		}
		for role, eventID := range deadLetterEvents {
			notificationsTTLStored(t, client, "agent kept-copy dead letter "+role, noticeLane("ses_ttl_dead_sender"), func(raw *nats.RawStreamMsg) bool {
				var item contracts.Envelope
				return json.Unmarshal(raw.Data, &item) == nil && item.Source == "envoy" && item.SourceEventID == eventID
			})
		}
		notificationsTTLStored(t, client, "outbox expiry notice", bus.KeptExpiredSubject(outboxRole), func(raw *nats.RawStreamMsg) bool {
			var notice bus.KeptCopyExpiry
			return json.Unmarshal(raw.Data, &notice) == nil && notice.EventID == outbox.EventID && notice.Sequence == outboxKept.sequence
		})
		notificationsTTLStored(t, client, "daemon kept-copy dead letter", receiptReports, func(raw *nats.RawStreamMsg) bool {
			var letter contracts.Envelope
			return json.Unmarshal(raw.Data, &letter) == nil && letter.SourceEventID == daemon.EventID && letter.SourceDedupeKey != ""
		})

		for _, topic := range []string{contracts.LegacyAgentSubject("ses_ttl_exception"), "notifications.team.ttl-exception"} {
			item := listenerTestEnvelope(topic, "ttl-exception-"+topic)
			report, ok := newExceptionReport(cfg, reportKindDelivery, item, "delivery_failed", target, 0, nil)
			if !ok || cfg.reports.send(t.Context(), report) {
				t.Fatalf("the delivery exception for %s was not acknowledged", topic)
			}
			notificationsTTLStored(t, client, "delivery exception", bus.ExceptionTopicPrefix+topic, func(raw *nats.RawStreamMsg) bool {
				var exception contracts.Envelope
				return json.Unmarshal(raw.Data, &exception) == nil && exception.SourceEventID == item.EventID
			})
		}
		stopSession(t, rig.mux, holder, "")
		awaitConsumerDeletes(t, rig.deps.consumers, "the session resume record is inspected")
		notificationsTTLStored(t, client, "clean-stop resume floor", bus.SessionResumeSubject(holder), func(raw *nats.RawStreamMsg) bool {
			var resume bus.SessionResumeRecord
			return json.Unmarshal(raw.Data, &resume) == nil && resume.StreamID != ""
		})
	})

	t.Run("enrolled direct send and relay records", func(t *testing.T) {
		rig := newRelayRig(t)
		client := rig.harness.client
		notificationsTTLSource(t, client)
		defer notificationsTTLHeaders(t, client)
		rig.deps.confirmed = newConfirmedRecord(t)
		useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
		const holder = "ses_ttl_enrolled"
		const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
		const message = "4a9e7c2e-677f-4244-ac4d-077c607e7ecf"
		const handling = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
		standIn := startSessionStandIn(t, rig.url, holder, nil)
		rig.register(t, holder, deliveryModes(map[string]any{"delivery": map[string]any{"consumer": true, "epoch": epoch}}))
		request := sendRequest(t, holder, map[string]any{
			"source": "dispatch", "idempotency_key": "ttl-enrolled", "message": "an enrolled direct send",
			"direct_send": listenerwire.DirectSend{MessageID: message, Attempt: 1},
		})
		request = request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, request)
		answer := notificationsTTLAnswer(t, "enrolled direct send", recorder, http.StatusOK)
		copy := notificationsTTLEvent(t, client, "enrolled direct send", contracts.LegacyAgentSubject(holder), answer.EventID)
		if copy.Header.Get(bus.FirstHandlingHeader) != epoch {
			t.Fatalf("the enrolled Send carries headers %v, want its receiving epoch", copy.Header)
		}
		origin := notificationsTTLStored(t, client, "direct-send origin", bus.DirectSendReceiptPrefix+"origin."+holder+"."+message+".1", func(raw *nats.RawStreamMsg) bool {
			var publication bus.DirectSendPublication
			return json.Unmarshal(raw.Data, &publication) == nil && publication.Sequence == copy.Sequence && publication.EventID == answer.EventID && publication.Epoch == epoch
		})
		if origin.Sequence <= copy.Sequence {
			t.Fatal("the origin was not stored after the acknowledged direct Send")
		}
		frame := standIn.receive(t, 1)[0]
		if frame.item.EventID != answer.EventID || frame.proofSubject() == "" {
			t.Fatalf("the relay handed %+v, want the enrolled Send and its proof subject", frame)
		}
		standIn.claim(frame, handling)
		notificationsTTLStored(t, client, "direct-send first handling", bus.DirectSendReceiptPrefix+"handled."+holder+"."+message+".1.>", func(raw *nats.RawStreamMsg) bool {
			var handled struct {
				Publication bus.DirectSendPublication `json:"publication"`
				Key         string                    `json:"key"`
			}
			return json.Unmarshal(raw.Data, &handled) == nil && handled.Publication.Sequence == copy.Sequence && handled.Key == handling
		})
		standIn.reply(frame, bus.RelayReplyDone)
		awaitAcked(t, rig.consumers, holder, copy.Sequence)

		const role = "ttl-role-receipt"
		item, header, receiptID := owedFrame(role, receiptDaemon, holder, "ttl-role-receipt", true)
		sequence := storeOwed(t, rig, holder, item, header)
		receiptFrame := standIn.receive(t, 1)[0]
		if receiptFrame.item.EventID != item.EventID {
			t.Fatalf("the receipt's source frame is %s, want %s", receiptFrame.item.EventID, item.EventID)
		}
		standIn.reply(receiptFrame, bus.RelayReplyDone)
		awaitAcked(t, rig.consumers, holder, sequence)
		notificationsTTLStored(t, client, "role receipt", receiptReports, func(raw *nats.RawStreamMsg) bool {
			var receipt contracts.Envelope
			return json.Unmarshal(raw.Data, &receipt) == nil && receipt.DedupeKey == receiptID && receipt.SourceEventID == item.EventID
		})
	})

	t.Run("Legion handoff", func(t *testing.T) {
		rig := newHandoffRig(t, 0)
		withPublishRoute(t, rig.deps)
		holdDeliveryBounds(rig.deps.delivery)
		rig.deps.delivery.handoff = rig.handoff
		notificationsTTLSource(t, rig.client)
		defer notificationsTTLHeaders(t, rig.client)
		rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
		rig.register(t, handoffArchitect, "INFRA-204", "architect", "2026-10-26T03:00:00Z")
		rig.beat(t, true, time.Now())
		for _, row := range []struct{ path, target, topic string }{
			{"send", handoffAgent, ""},
			{"publish", handoffArchitect, contracts.RoleTopicPrefix + handoffRoleToken},
		} {
			fields := map[string]any{"source": "agent", "source_session": "ses_ttl_handoff_sender", "message": "hand this to the daemon", "idempotency_key": "ttl-handoff-" + row.path}
			if row.path == "send" {
				fields["target_session"] = row.target
			} else {
				fields["topic"] = row.topic
			}
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, postJSON("/v1/messages/"+row.path, messageJSON(t, fields, nil)))
			answer := notificationsTTLAnswer(t, "Legion "+row.path+" handoff", recorder, http.StatusOK)
			notificationsTTLStored(t, rig.client, "Legion "+row.path+" handoff", listenerwire.LegionHandoffSubject("infra", row.target), func(raw *nats.RawStreamMsg) bool {
				var handoff wireHandoff
				var item contracts.Envelope
				return json.Unmarshal(raw.Data, &handoff) == nil && json.Unmarshal(handoff.Envelope, &item) == nil && handoff.TargetSession == row.target && item.EventID == answer.EventID
			})
		}
	})

	t.Run("wake publications", func(t *testing.T) {
		rig := newWakeCopiesRig(t)
		client := rig.harness.client
		notificationsTTLSource(t, client)
		defer notificationsTTLHeaders(t, client)
		for _, producer := range wakeProducers() {
			raised := producer.raise(t, rig, wakeRowProject)
			copies := storedWakeCopies(t, client, raised.kind, raised.name)
			requireOneWakeOnEachSubject(t, producer.site, copies, raised, wakeRowProjectSubject)
			t.Logf("%s acknowledged and stored shared and project wake copies", producer.site)
		}
		readyCtx, stopReady := context.WithCancel(testwait.Context(t))
		defer stopReady()
		startListenerReadyReports(readyCtx, newTestWakeReporter(t, client), rig.deps.delivery.logger, time.Hour)
		notificationsTTLStored(t, client, "listener-ready wake", bus.LegionWakeTopic, func(raw *nats.RawStreamMsg) bool {
			var item contracts.Envelope
			var report wakeReport
			return json.Unmarshal(raw.Data, &item) == nil && json.Unmarshal([]byte(item.Payload), &report) == nil && report.Kind == wakeKindReady
		})
		testwait.Eventually(t, "the ready wake publisher to read its broker acknowledgements", func() bool {
			for _, line := range strings.Split(rig.harness.logs.String(), "\n") {
				var entry map[string]any
				if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "legion wake report published" && entry["kind"] == wakeKindReady {
					return true
				}
			}
			return false
		})
		stopReady()
	})

	t.Run("webhooks and derived CI and merge publications", func(t *testing.T) {
		client := setupPublishTestClient(t)
		notificationsTTLSource(t, client)
		defer notificationsTTLHeaders(t, client)
		ctx := testwait.Context(t)
		logger := logging.New("ttl-webhook")
		ciStore := listenertest.OpenCIStore(t, client.Conn, cistore.WithReplicas(1))
		if err := ciStore.WaitForCacheReady(ctx); err != nil {
			t.Fatalf("warm the CI cache: %v", err)
		}
		if err := bustest.ProvisionCIEvidence(client.JS(), 1); err != nil {
			t.Fatalf("provision the CI copy streams: %v", err)
		}
		renamed, err := ghrename.Parse("acme/old-widgets=acme/widgets")
		if err != nil {
			t.Fatal(err)
		}
		publisher := ghrename.Publishing(client, renamed, logger)
		registry := listenertest.OpenRoleRegistry(t, client.Conn)
		const ciTopic = "notifications.github.acme.widgets.ci.workflow_job.completed"
		if _, err := registry.Upsert(store.Interest{SessionID: "ses_ttl_ci", MachineID: "other-machine"}, []string{"notifications.github.acme.widgets.ci.>"}); err != nil {
			t.Fatalf("register the CI follower: %v", err)
		}
		hooks := webhookRoutes(&webhook.WebhookConfig{
			GitHub:     &webhook.GitHubWebhook{Secret: webhookSecret, MentionTrigger: "@legion", MergeWindowAppID: "901"},
			Slack:      &webhook.SlackWebhook{Secret: webhookSecret},
			BodyBudget: bodybudget.DefaultBodyBudget,
		}, nil, nil, nil)
		gate := newStartingGate("webhooks", logger)
		openWebhooks(gate, hooks, publisher, nil, ciStore, nil, func(ctx context.Context, topic string) (bool, error) {
			return registry.CaughtUpInterest(ctx, topic, renamed.FormerTopic(topic))
		}, nil, webhook.WithCICopies(true, func() int64 { return testCopyEpoch(t, client.JS()) }, func(context.Context) (int64, error) { return testCopyEpoch(t, client.JS()), nil }))
		postHook := func(what string, request *http.Request) {
			t.Helper()
			recorder := httptest.NewRecorder()
			gate.ServeHTTP(recorder, request.WithContext(ctx))
			wantDeliveryServed(t, what, recorder)
		}
		const comment = `{"action":"created","repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"},"issue":{"number":7,"title":"t","html_url":"https://github.com/acme/widgets/issues/7"},"comment":{"id":101,"body":"no mention here","html_url":"https://github.com/acme/widgets/issues/7#issuecomment-101","user":{"login":"someone","type":"User"}},"sender":{"login":"someone","type":"User"}}`
		postHook("GitHub issue-comment route", githubDelivery("issue_comment", "ttl-comment", comment))
		for _, topic := range []string{"notifications.github.acme.widgets.issue.7.comment", "notifications.github.acme.old-widgets.issue.7.comment"} {
			notificationsTTLStored(t, client, "GitHub ordinary and former-name copy", topic, func(raw *nats.RawStreamMsg) bool {
				var item contracts.Envelope
				return json.Unmarshal(raw.Data, &item) == nil && item.SourceEventID == "ttl-comment"
			})
		}
		const ciBody = `{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":51,"head_sha":"abcdef1234567890abcdef1234567890abcdef12","run_attempt":1}}`
		postHook("GitHub CI-copy route", githubDelivery("workflow_job", "ttl-ci-copy", ciBody))
		for _, topic := range []string{ciTopic, "notifications.github.acme.old-widgets.ci.workflow_job.completed", "notifications.github.acme.widgets.ci.receipt"} {
			notificationsTTLStored(t, client, "GitHub CI reference or receipt", topic, func(raw *nats.RawStreamMsg) bool {
				var item contracts.Envelope
				return json.Unmarshal(raw.Data, &item) == nil && item.SourceEventID == "ttl-ci-copy"
			})
		}
		const ruleset = `{"action":"edited","repository":{"name":"widgets","owner":{"login":"acme"},"full_name":"acme/widgets"},"repository_ruleset":{"id":12,"target":"branch","updated_at":"2026-10-26T03:00:00Z"}}`
		rulesetReq := githubDelivery("repository_ruleset", "ttl-ruleset", ruleset)
		rulesetReq.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		rulesetReq.Header.Set("X-GitHub-Hook-Installation-Target-ID", "901")
		postHook("GitHub readiness route", rulesetReq)
		for _, topic := range []string{"notifications.github.acme.widgets.readiness", "notifications.github.acme.old-widgets.readiness"} {
			notificationsTTLStored(t, client, "GitHub readiness copy", topic, func(raw *nats.RawStreamMsg) bool {
				var item contracts.Envelope
				return json.Unmarshal(raw.Data, &item) == nil && item.SourceEventID == "ttl-ruleset"
			})
		}
		postHook("Slack message route", slackDelivery(time.Now(), slackEvent("Ev_ttl", "hello world")))
		notificationsTTLStored(t, client, "Slack message publication", "notifications.slack.T01234567.C01234567.message", func(raw *nats.RawStreamMsg) bool {
			var item contracts.Envelope
			return json.Unmarshal(raw.Data, &item) == nil && item.SourceEventID == "Ev_ttl"
		})

		const sha = "5a75e5a75e5a75e5a75e5a75e5a75e5a75e5a75e"
		if _, err := ciStore.Record(ctx, contracts.CIObservation{Owner: "acme", Repo: "widgets", Number: "42", SHA: sha,
			CheckName: "build", CheckRunID: 4101, Status: "completed", Conclusion: "success", ObservedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
			t.Fatalf("record the settled check input: %v", err)
		}
		loopCtx, cancel := context.WithCancel(ctx)
		loop := cistore.StartSummaryLoop(loopCtx, ciStore, publisher, 0, time.Millisecond, metrics.New().NewGauge("ttl_ci_held", "test"), logger)
		t.Cleanup(func() {
			cancel()
			testwait.Receive(t, "the CI summary publisher to stop", loop)
		})
		notificationsTTLStored(t, client, "CI checks settlement", "notifications.github.acme.widgets.pr.42.checks", func(raw *nats.RawStreamMsg) bool {
			var item contracts.Envelope
			return json.Unmarshal(raw.Data, &item) == nil && item.Source == "github"
		})
		cancel()

		if err := mergestate.Open(ctx, client, 1); err != nil {
			t.Fatalf("open the merge-state records: %v", err)
		}
		pull := mergestate.PullRequest{Owner: "acme", Repo: "widgets", Number: "71"}
		if _, err := registry.Upsert(store.Interest{SessionID: "ses_ttl_merge", MachineID: "other-machine"}, []string{mergestate.Topic(pull)}); err != nil {
			t.Fatalf("register the merge-state subscriber: %v", err)
		}
		subscribers := &mergeStateSubscribers{}
		subscribers.set(registry)
		bucket := &mergestate.Bound{Client: client}
		body := mustJSON(t, mergestate.Record{PullRequest: pull, Pending: &mergestate.Event{Head: sha, Base: "main", ConfirmedAt: time.Now().UnixMilli()}})
		if _, err := bucket.Create(mergestate.Key(pull), body); err != nil {
			t.Fatalf("store the pending merge-state input: %v", err)
		}
		merge := &mergestate.Listener{Bucket: bucket, Subscribers: subscribers, Publisher: publisher}
		if err := merge.PublishPending(ctx); err != nil {
			t.Fatalf("the merge-state copy was not acknowledged: %v", err)
		}
		notificationsTTLStored(t, client, "merge-state session copy", contracts.LegacyAgentSubject("ses_ttl_merge"), func(raw *nats.RawStreamMsg) bool {
			var item contracts.Envelope
			return json.Unmarshal(raw.Data, &item) == nil && strings.Contains(item.Payload, sha)
		})
	})
}
