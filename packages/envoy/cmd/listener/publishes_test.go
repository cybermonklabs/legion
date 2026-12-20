package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func logicalPublishSample(t *testing.T, met *metrics.Registry, cell string, want int) {
	t.Helper()
	rr := httptest.NewRecorder()
	met.Handler().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(rr.Body.String(), fmt.Sprintf("%s %d\n", cell, want)) {
		t.Errorf("%s must equal %d; scrape:\n%s", cell, want, rr.Body.String())
	}
}

func TestEachProducerCountsItsLogicalPublishOnceWithItsRecordsAndRetries(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	registry, sessions := setupSessionsTest(t, nil, []string{"ses_logical_target"})
	met := metrics.New()
	state := withPublishRoute(t, &listenerDeps{client: client, registry: registry, sessions: sessions, publishes: bus.NewPublishes(met)})
	const holder, role = "ses_logical_holder", "logical-reviewer"
	if err := sessions.Put(holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatal(err)
	}
	startStandIn(t, testnats.URL(t), holder)
	publish := publishHandler(state, logging.New("test"))
	for _, topic := range []string{contracts.RoleTopicPrefix + role, contracts.RoleSubject(contracts.NoProject, role)} {
		rr := httptest.NewRecorder()
		publish.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, publishRoute, strings.NewReader(`{"topic":"`+topic+`","message":"review","source":"agent"}`)))
		if rr.Code != http.StatusOK {
			t.Fatalf("publish to %s: %d %s", topic, rr.Code, rr.Body.String())
		}
	}
	rr := httptest.NewRecorder()
	sendHandler(state, logging.New("test")).ServeHTTP(rr, httptest.NewRequest(http.MethodPost, sendRoute, strings.NewReader(`{"target_session":"ses_logical_target","message":"one send","source":"agent"}`)))
	if rr.Code != http.StatusOK {
		t.Fatalf("send: %d %s", rr.Code, rr.Body.String())
	}
	for _, row := range []struct {
		producer, transport       string
		logical, records, retries int
	}{
		{"listener_publish", "core", 2, 2, 0},
		{"listener_send", "jetstream", 1, 1, 0},
	} {
		logicalPublishSample(t, met, fmt.Sprintf(`envoy_logical_publishes_total{producer=%q,transport=%q}`, row.producer, row.transport), row.logical)
		logicalPublishSample(t, met, fmt.Sprintf(`envoy_logical_publish_records_total{producer=%q}`, row.producer), row.records)
		logicalPublishSample(t, met, fmt.Sprintf(`envoy_logical_publish_retries_total{producer=%q}`, row.producer), row.retries)
	}
}

// logicalCounts is one producer's logical publishes by transport, with its records and retries,
// as a registry serves them, or how far a row moved them.
type logicalCounts struct{ core, jetstream, unobserved, other, records, retries float64 }

// readLogicalCounts reads producer's logical publication series from met, and fails the test
// where met serves one of them not at all.
func readLogicalCounts(t *testing.T, met *metrics.Registry, producer string) logicalCounts {
	t.Helper()
	body := string(met.Text(bus.LogicalPublishesMetric, bus.LogicalPublishRecordsMetric, bus.LogicalPublishRetriesMetric))
	read := func(series string) float64 {
		t.Helper()
		value, ok := listenertest.SampleOf(t, body, series)
		if !ok {
			t.Fatalf("the registry serves no %s:\n%s", series, body)
		}
		return value
	}
	logical := func(transport string) float64 {
		t.Helper()
		return read(fmt.Sprintf(`%s{producer=%q,transport=%q}`, bus.LogicalPublishesMetric, producer, transport))
	}
	return logicalCounts{
		core:       logical(bus.TransportCore),
		jetstream:  logical(bus.TransportJetStream),
		unobserved: logical(bus.TransportUnobserved),
		other:      logical(metrics.Other),
		records:    read(fmt.Sprintf(`%s{producer=%q}`, bus.LogicalPublishRecordsMetric, producer)),
		retries:    read(fmt.Sprintf(`%s{producer=%q}`, bus.LogicalPublishRetriesMetric, producer)),
	}
}

// requireLogicalChange fails unless producer's series in met moved from before by want exactly.
func requireLogicalChange(t *testing.T, what string, met *metrics.Registry, producer string, before, want logicalCounts) {
	t.Helper()
	after := readLogicalCounts(t, met, producer)
	got := logicalCounts{
		core: after.core - before.core, jetstream: after.jetstream - before.jetstream, other: after.other - before.other,
		unobserved: after.unobserved - before.unobserved,
		records:    after.records - before.records, retries: after.retries - before.retries,
	}
	if got != want {
		t.Fatalf("%s: producer %s's series moved by %+v, want %+v", what, producer, got, want)
	}
}

// logicalRoute is one of the listener's two routes that count logical publishes, as a row sends
// a request through a rig's routes: the send route to a live target and the topic publish route
// to a team topic, each storing its message on subject.
type logicalRoute struct {
	name, producer, subject string
	request                 func(t *testing.T, rig *senderLimitRig, fields map[string]any) *http.Request
}

// logicalRoutes are both routes from sender: the send to target and the publish to a team topic
// of their own.
func logicalRoutes(sender, target string) []logicalRoute {
	topic := "notifications.team.logical-" + id.New()
	return []logicalRoute{
		{name: "send", producer: bus.ProducerListenerSend, subject: contracts.LegacyAgentSubject(target),
			request: func(t *testing.T, rig *senderLimitRig, fields map[string]any) *http.Request {
				return rig.sendRequestFrom(t, sender, target, fields)
			}},
		{name: "topic publish", producer: bus.ProducerListenerPublish, subject: topic,
			request: func(t *testing.T, rig *senderLimitRig, fields map[string]any) *http.Request {
				return rig.publishRequestFrom(t, sender, topic, fields)
			}},
	}
}

// newLogicalRig is a rig of the listener's routes over client, with the logical publication
// counters on a registry of the row's own and target live, so a send to it is stored for it. The
// routes' own bounds are held to the give-up (heldToTheGiveUp), so a row's verdict is the stream's
// answer and the read-back's, never a route budget that a loaded machine ran out.
func newLogicalRig(t *testing.T, client *bus.Client, url, target string) (*senderLimitRig, *metrics.Registry) {
	t.Helper()
	rig := newSenderLimitRigOn(t, client, url)
	rig.deps.clock = heldToTheGiveUp(t)
	met := metrics.New()
	rig.deps.publishes = bus.NewPublishes(met)
	rig.live(t, target, nil)
	return rig, met
}

// awaitHeldAcknowledgement waits until relay holds the stream's answer to a publish on its
// subject: the server took the publish and answered it, and the answer has not reached the
// listener. It fails at once should pending answer first.
func awaitHeldAcknowledgement(t *testing.T, relay *testnats.ReplyHoldRelay, pending pendingAnswer, what string) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		pending.requireUnanswered(t, what)
		held := relay.Held()
		return held, held
	})
}

// loseHeldAcknowledgement drops the answer relay holds and reconnects client's connection in
// place, so the publish that waited for it ends as nats.go ends a request whose connection it
// cleared (nats.ErrConnectionClosed), and the bus sends it again on the new connection
// (bus.StoredAck.Resent).
func loseHeldAcknowledgement(t *testing.T, relay *testnats.ReplyHoldRelay, client *bus.Client) {
	t.Helper()
	relay.Drop()
	if err := client.Connection().ForceReconnect(); err != nil {
		t.Fatalf("reconnect the listener's connection in place while its publish waits for the answer the relay dropped: %v", err)
	}
}

// requireUnresolvedPublish counts every unresolved-ownership WARN of producer that logs recorded
// from its record from on (the step's start), whatever its subject, and requires want of them, each
// naming subject, msgID and cause: a WARN on another copy of the publication is one more, not one
// left out, and a WARN of an earlier step that shares logs is none of this step's.
func requireUnresolvedPublish(t *testing.T, logs *logtest.Recorder, from int, producer, subject, msgID, cause string, want int) {
	t.Helper()
	var got int
	for _, record := range logs.Records()[from:] {
		if record.Message != "envoy logical publish ownership unresolved" {
			continue
		}
		fields := make(map[string]string)
		record.Attrs(func(attr slog.Attr) bool { fields[attr.Key] = attr.Value.String(); return true })
		if fields["producer"] != producer {
			continue
		}
		got++
		if record.Level != slog.LevelWarn || fields["subject"] != subject || fields["message_id"] != msgID || fields["cause"] != cause {
			t.Errorf("unresolved WARN fields = %v at %s, want producer=%s subject=%s message_id=%s cause=%s", fields, record.Level, producer, subject, msgID, cause)
		}
	}
	if got != want {
		t.Fatalf("unresolved WARN count for %s = %d, want %d, on %s", producer, got, want, subject)
	}
}

// A publish the stream acknowledges as a new copy counts one logical publish and one record, at
// that acknowledgement alone: the route reads no copy back for it (publishHeld reads back only a
// duplicate's), so the record cannot wait on a read.
func TestAListenerPublishAcknowledgedAsNewCountsItsRecordWithNoReadBack(t *testing.T) {
	t.Parallel()
	const sender, target = "ses_logical_new_sender", "ses_logical_new_target"
	rig, met := newLogicalRig(t, setupPublishTestClient(t), testnats.URL(t), target)
	for _, route := range logicalRoutes(sender, target) {
		t.Run(route.name, func(t *testing.T) {
			before := readLogicalCounts(t, met, route.producer)
			answer := held(t, serveLimited(t, rig.mux, rig.harness.logs.String, route.request(t, rig, map[string]any{"idempotency_key": uuid.NewString()})))
			answer.requireStatus(t, "the "+route.name, http.StatusOK)
			if answer.Duplicate {
				t.Fatalf("the %s answered a duplicate: %s", route.name, answer.raw)
			}
			requireLogicalChange(t, "the "+route.name+" the stream stored as a new copy", met, route.producer, before, logicalCounts{jetstream: 1, records: 1})
		})
	}
}

// A request either route refuses before it calls its producer's publish with an envelope counts
// no logical publish: a request of another method, a body that is no JSON, and a refusal of the
// route's own (a send to a session no store knows, a publish to an agent topic). The counter is
// handed to each request before these refusals, so only where the route finishes it decides.
func TestAListenerRequestRefusedBeforeItsPublishCountsNoLogicalPublish(t *testing.T) {
	t.Parallel()
	const sender, target = "ses_logical_refused_sender", "ses_logical_refused_target"
	rig, met := newLogicalRig(t, setupPublishTestClient(t), testnats.URL(t), target)
	for _, row := range []struct {
		name, producer string
		status         int
		request        *http.Request
	}{
		{"a send of another method", bus.ProducerListenerSend, http.StatusMethodNotAllowed, httptest.NewRequest(http.MethodGet, sendRoute, nil)},
		{"a send whose body is no JSON", bus.ProducerListenerSend, http.StatusBadRequest, postJSON(sendRoute, "{")},
		{"a send to a session no store knows", bus.ProducerListenerSend, http.StatusNotFound, rig.sendRequestFrom(t, sender, "ses_logical_refused_unknown", nil)},
		{"a publish of another method", bus.ProducerListenerPublish, http.StatusMethodNotAllowed, httptest.NewRequest(http.MethodGet, publishRoute, nil)},
		{"a publish whose body is no JSON", bus.ProducerListenerPublish, http.StatusBadRequest, postJSON(publishRoute, "{")},
		{"a publish to an agent topic", bus.ProducerListenerPublish, http.StatusBadRequest, rig.publishRequestFrom(t, sender, contracts.LegacyAgentSubject(target), nil)},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := readLogicalCounts(t, met, row.producer)
			serveLimited(t, rig.mux, rig.harness.logs.String, row.request).requireStatus(t, row.name, row.status)
			requireLogicalChange(t, row.name+", refused before its publish", met, row.producer, before, logicalCounts{})
		})
	}
}

// A request that reached its producer's publish counts its one logical publish whatever the
// stream answers: here the stream is full and refuses each message (bustest.FillStream), so the
// route answers 503 having stored nothing, and the refusal counts one retry and no record.
func TestAListenerPublishTheStreamRefusesCountsOneLogicalPublishAndOneRetry(t *testing.T) {
	t.Parallel()
	const sender, target = "ses_logical_full_sender", "ses_logical_full_target"
	// The listener client's own timers and its bound on an acknowledgement are held to the give-up
	// (heldToTheGiveUp), as are the routes (newLogicalRig): the 503 is the full stream's refusal,
	// not a bound's end.
	client := setupPublishTestClient(t, bus.WithStreamMaxBytes(16<<10), startGuardAtGiveUp(t),
		bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	rig, met := newLogicalRig(t, client, testnats.URL(t), target)
	bustest.FillStream(t, client)
	for _, route := range logicalRoutes(sender, target) {
		t.Run(route.name, func(t *testing.T) {
			before := readLogicalCounts(t, met, route.producer)
			refused := serveLimited(t, rig.mux, rig.harness.logs.String, route.request(t, rig, map[string]any{"idempotency_key": uuid.NewString()}))
			refused.requireStatus(t, "the "+route.name+" to a full stream", http.StatusServiceUnavailable)
			refused.requireOutcome(t, "the "+route.name+" to a full stream", outcomeStreamFull)
			if stored := rig.storedOn(t, route.subject); stored != 0 {
				t.Fatalf("the full stream holds %d messages on %s after the %s, want none", stored, route.subject, route.name)
			}
			requireLogicalChange(t, "the "+route.name+" the full stream refused", met, route.producer, before, logicalCounts{jetstream: 1, retries: 1})
		})
	}
}

// A request's first send stores its copy and the stream's acknowledgement is lost: the relay holds
// the server's answer (testnats.ReplyHoldRelay), the test drops it and reconnects the listener's
// connection, and the bus sends again, which the stream acknowledges as a duplicate of the stored
// copy. The route reads that copy back (publishHeld), as it does for every duplicate, and finds
// this request's own event_id: one record, with the resend's one retry. The answer is the
// request's own copy, with no duplicate.
func TestAListenerResendWhoseReadBackFindsItsOwnCopyCountsOneRecord(t *testing.T) {
	t.Parallel()
	const sender, target = "ses_logical_own_sender", "ses_logical_own_target"
	for _, route := range logicalRoutes(sender, target) {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			relay := testnats.StartReplyHoldRelay(t, url, route.subject)
			client := setupPublishTestClientOn(t, relay.URL())
			rig, met := newLogicalRig(t, client, url, target)
			before := readLogicalCounts(t, met, route.producer)
			pending := rig.start(route.request(t, rig, map[string]any{"idempotency_key": uuid.NewString()}))
			awaitHeldAcknowledgement(t, relay, pending, "the stream's answer to the "+route.name+"'s first send held at the relay")
			loseHeldAcknowledgement(t, relay, client)
			awaitHeldAcknowledgement(t, relay, pending, "the stream's answer to the "+route.name+"'s resend held at the relay")
			if err := relay.Release(); err != nil {
				t.Fatalf("release the answer to the resend: %v", err)
			}
			answer := held(t, pending.answer(t))
			answer.requireStatus(t, "the "+route.name+" whose first acknowledgement was lost", http.StatusOK)
			if stored := rig.storedOn(t, route.subject); stored != 1 {
				t.Fatalf("the stream holds %d messages on %s, want the one copy the first send stored", stored, route.subject)
			}
			if kept := heldCopy(t, client, route.subject); answer.Duplicate || answer.envelope.EventID != kept.EventID {
				t.Fatalf("the %s answered event %s, duplicate %t; want its own copy %s, with no duplicate", route.name, answer.envelope.EventID, answer.Duplicate, kept.EventID)
			}
			requireLogicalChange(t, "the "+route.name+" whose read-back found its own copy", met, route.producer, before, logicalCounts{jetstream: 1, records: 1, retries: 1})
		})
	}
}

// An earlier request stored the copy under an idempotency key. A repeat under the same key sends
// once, and the stream's answer, a duplicate of that copy, is lost as above; the bus sends again,
// and the stream answers the duplicate. Unknown and then duplicate proves no record of the repeat's
// own: the route's read-back finds the earlier request's event_id, so the repeat counts its
// logical publish and the resend's retry, and no record.
func TestAListenerResendWhoseReadBackFindsAnEarlierRequestsCopyCountsNoRecord(t *testing.T) {
	t.Parallel()
	const sender, target = "ses_logical_earlier_sender", "ses_logical_earlier_target"
	for _, route := range logicalRoutes(sender, target) {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			relay := testnats.StartReplyHoldRelay(t, url, route.subject)
			client := setupPublishTestClientOn(t, relay.URL())
			rig, met := newLogicalRig(t, client, url, target)
			key := map[string]any{"idempotency_key": uuid.NewString()}
			pending := rig.start(route.request(t, rig, key))
			awaitHeldAcknowledgement(t, relay, pending, "the stream's answer to the earlier "+route.name+" held at the relay")
			if err := relay.Release(); err != nil {
				t.Fatalf("release the answer to the earlier %s: %v", route.name, err)
			}
			earlier := held(t, pending.answer(t))
			earlier.requireStatus(t, "the earlier "+route.name, http.StatusOK)

			before := readLogicalCounts(t, met, route.producer)
			pending = rig.start(route.request(t, rig, key))
			awaitHeldAcknowledgement(t, relay, pending, "the stream's duplicate answer to the repeated "+route.name+"'s first send held at the relay")
			loseHeldAcknowledgement(t, relay, client)
			awaitHeldAcknowledgement(t, relay, pending, "the stream's answer to the repeated "+route.name+"'s resend held at the relay")
			if err := relay.Release(); err != nil {
				t.Fatalf("release the answer to the resend: %v", err)
			}
			repeat := held(t, pending.answer(t))
			repeat.requireStatus(t, "the repeated "+route.name+" whose duplicate answer was lost", http.StatusOK)
			if stored := rig.storedOn(t, route.subject); stored != 1 {
				t.Fatalf("the stream holds %d messages on %s, want the earlier %s's one copy", stored, route.subject, route.name)
			}
			if !repeat.Duplicate || repeat.envelope.EventID != earlier.envelope.EventID {
				t.Fatalf("the repeated %s answered event %s, duplicate %t; want the earlier copy %s, with duplicate", route.name, repeat.envelope.EventID, repeat.Duplicate, earlier.envelope.EventID)
			}
			requireLogicalChange(t, "the repeated "+route.name+" whose read-back found the earlier copy", met, route.producer, before, logicalCounts{jetstream: 1, retries: 1})
		})
	}
}

// A request's first send stores its copy and its acknowledgement is lost, as in
// TestAListenerResendWhoseReadBackFindsItsOwnCopyCountsOneRecord, but the server refuses the
// listener's read of a stored message (its user may not publish $JS.API.STREAM.MSG.GET for the
// stream), so the read-back the duplicate asks for fails. The copy may be this request's own, so
// the route answers 503 with Retry-After: 1, and the send stays unresolved: one logical publish,
// the resend's retry, and no record.
func TestAListenerResendWhoseReadBackFailsCountsNoRecord(t *testing.T) {
	// Not parallel: captures the default logger.
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	const sender, target = "ses_logical_unread_sender", "ses_logical_unread_target"
	for _, route := range logicalRoutes(sender, target) {
		t.Run(route.name, func(t *testing.T) {
			from := len(logs.Records())
			_, uri := testnats.StartConfig(t, listenerGrant("$JS.API.STREAM.MSG.GET."+bus.Stream), []string{"-js"}, false)
			uri = asListenerUser(t, uri)
			relay := testnats.StartReplyHoldRelay(t, uri, route.subject)
			client := setupPublishTestClientOn(t, relay.URL())
			rig, met := newLogicalRig(t, client, uri, target)
			before := readLogicalCounts(t, met, route.producer)
			key := uuid.NewString()
			pending := rig.start(route.request(t, rig, map[string]any{"idempotency_key": key}))
			awaitHeldAcknowledgement(t, relay, pending, "the stream's answer to the "+route.name+"'s first send held at the relay")
			loseHeldAcknowledgement(t, relay, client)
			awaitHeldAcknowledgement(t, relay, pending, "the stream's answer to the "+route.name+"'s resend held at the relay")
			if err := relay.Release(); err != nil {
				t.Fatalf("release the answer to the resend: %v", err)
			}
			unread := pending.answer(t)
			unread.requireStatus(t, "the "+route.name+" whose copy could not be read back", http.StatusServiceUnavailable)
			if unread.retryAfter != "1" {
				t.Fatalf("the %s whose copy could not be read back answered Retry-After %q, want 1", route.name, unread.retryAfter)
			}
			if stored := rig.storedOn(t, route.subject); stored != 1 {
				t.Fatalf("the stream holds %d messages on %s, want the one copy the first send stored", stored, route.subject)
			}
			requireLogicalChange(t, "the "+route.name+" whose read-back failed", met, route.producer, before, logicalCounts{jetstream: 1, retries: 1})
			dedupeKey := bus.PublishDedupePrefix + key
			if route.producer == bus.ProducerListenerSend {
				dedupeKey = contracts.AgentSendDedupeKey(target, key)
			}
			requireUnresolvedPublish(t, &logs, from, route.producer, route.subject, bus.ForwardMsgID(dedupeKey, route.subject), "readback_failed", 1)
		})
	}
}

// Internal late-role writes made under a request's context - a withdrawal mark
// (withdrawLateForward) and a takeover copy (lateFrameWithdrawn -> keepTakenRoleFrame) - store
// their own kept-lane records natively, and meet Duplicate or stream-full refusals natively,
// without adding records, retries or transport selection to the request's logical publish. An
// actual request-envelope forward under the same operation still counts as core, records 1.
func TestInternalLateRoleWritesDoNotCountAsRequestRecordsOrRetries(t *testing.T) {
	t.Parallel()
	t.Run("withdrawal mark and takeover copy store and duplicate without counting", func(t *testing.T) {
		t.Parallel()
		harness := newListenerDeliveryHarness(t)
		cfg := harness.config
		const role, oldHolder, liveHolder = "leak-check-store", "ses_leak_old", "ses_leak_live"
		met := metrics.New()
		operation := bus.NewPublishes(met).BeginReadBack(bus.ProducerListenerPublish)
		ctx := bus.WithPublishObserver(testwait.Context(t), operation.Observer())
		before := readLogicalCounts(t, met, bus.ProducerListenerPublish)

		lateIssued := time.Now().Add(-2 * time.Hour).UnixMilli()
		first := listenerTestEnvelope(contracts.RoleTopicPrefix+role, roleForwardDedupePrefix+bus.PublishDedupePrefix+uuid.NewString())
		first.IssuedAt = lateIssued
		withdrawn, err := withdrawLateForward(ctx, cfg, role, oldHolder, first, 41, bus.Keep{})
		if err != nil || !withdrawn {
			t.Fatalf("first withdrawal mark = %t, %v; want withdrawn", withdrawn, err)
		}
		// Repeat hits native Duplicate on the withdrawal mark.
		withdrawn, err = withdrawLateForward(ctx, cfg, role, oldHolder, first, 41, bus.Keep{})
		if err != nil || !withdrawn {
			t.Fatalf("duplicate withdrawal mark = %t, %v; want withdrawn", withdrawn, err)
		}
		// lateFrameWithdrawn meets that mark via keepTakenRoleFrame (native Duplicate).
		withdrawn, err = lateFrameWithdrawn(ctx, cfg, first, bus.StoredMessage{Sequence: 41, Time: time.Now()}, role)
		if err != nil || !withdrawn {
			t.Fatalf("lateFrameWithdrawn against mark = %t, %v; want withdrawn", withdrawn, err)
		}
		// A second late frame with no mark stores a new takeover copy natively.
		second := listenerTestEnvelope(contracts.RoleTopicPrefix+role, roleForwardDedupePrefix+bus.PublishDedupePrefix+uuid.NewString())
		second.IssuedAt = lateIssued
		withdrawn, err = lateFrameWithdrawn(ctx, cfg, second, bus.StoredMessage{Sequence: 42, Time: time.Now()}, role)
		if err != nil || withdrawn {
			t.Fatalf("lateFrameWithdrawn storing takeover copy = %t, %v; want standing copy", withdrawn, err)
		}
		awaitKeptHandoversIdle(t, &cfg, role)
		kept, err := readStored(testwait.Context(t), harness.client, bus.KeptRoleSubject(role))
		if err != nil || len(kept) != 2 {
			t.Fatalf("kept lane holds %d messages (%v), want 2 (withdrawal mark and takeover copy)", len(kept), err)
		}
		requireLogicalChange(t, "internal withdrawal mark and takeover copy", met, bus.ProducerListenerPublish, before, logicalCounts{})

		// Positive proof: a real request-envelope forward under the same operation still counts.
		subject := contracts.LegacyAgentSubject(liveHolder)
		ack, err := cfg.forwardAndWait(bus.CallerStoredPublish, subject, first, bus.ForwardMsgID(first.DedupeKey, subject), 5*time.Second, bus.Keep{}, operation.Observer())
		if err != nil || ack.Duplicate || ack.Sequence == 0 {
			t.Fatalf("request-envelope role forward = %+v, %v; want stored non-Duplicate", ack, err)
		}
		operation.Finish()
		requireLogicalChange(t, "real request-envelope forward after internal writes", met, bus.ProducerListenerPublish, before, logicalCounts{core: 1, records: 1})
	})

	t.Run("full stream refusals of withdrawal mark and takeover copy add no request retries", func(t *testing.T) {
		t.Parallel()
		client := setupPublishTestClient(t, bus.WithStreamMaxBytes(16<<10), startGuardAtGiveUp(t),
			bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
		harness := newListenerDeliveryHarnessOn(t, client)
		cfg := harness.config
		cfg.clock = heldToTheGiveUp(t)
		bustest.FillStream(t, client)
		const role, oldHolder = "leak-check-full", "ses_leak_full_old"
		met := metrics.New()
		operation := bus.NewPublishes(met).BeginReadBack(bus.ProducerListenerPublish)
		ctx := bus.WithPublishObserver(testwait.Context(t), operation.Observer())
		before := readLogicalCounts(t, met, bus.ProducerListenerPublish)

		forwarded := listenerTestEnvelope(contracts.RoleTopicPrefix+role, roleForwardDedupePrefix+bus.PublishDedupePrefix+uuid.NewString())
		forwarded.IssuedAt = time.Now().Add(-2 * time.Hour).UnixMilli()
		if _, err := withdrawLateForward(ctx, cfg, role, oldHolder, forwarded, 51, bus.Keep{}); !errors.Is(err, bus.ErrStreamFull) {
			t.Fatalf("withdrawal mark against full stream = %v, want ErrStreamFull", err)
		}
		if _, err := lateFrameWithdrawn(ctx, cfg, forwarded, bus.StoredMessage{Sequence: 51, Time: time.Now()}, role); !errors.Is(err, errLateFrameUnsettled) {
			t.Fatalf("takeover copy against full stream = %v, want errLateFrameUnsettled", err)
		}
		requireLogicalChange(t, "refused internal withdrawal mark and takeover copy", met, bus.ProducerListenerPublish, before, logicalCounts{})
	})
}

// Role-forward lost-acknowledgement recovery through the real publish route: a ReplyHoldRelay
// holds the stream's acknowledgement on the holder's agent subject while the forward's fake clock
// expires the first attempt natively, so sendToRole's own retry pass resends under the same
// Nats-Msg-Id and receives a native Duplicate. Read-back counts one record only when the stored
// EventID matches this request's original EventID; an earlier request's copy, including one whose
// EventID a past-withdrawn forward retained on the wire, counts zero records.
func TestAListenerRoleForwardResendRecoversRecordOnlyOnOwnEventID(t *testing.T) {
	// Not parallel: captures the default logger for inherited-ID and failed-read cases.
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	newRoleRelayRig := func(t *testing.T, holder, role string, refuseRead bool) (*senderLimitRig, *metrics.Registry, *testnats.ReplyHoldRelay, *clocktest.Fake, *listenerDeliveryHandlerConfig) {
		t.Helper()
		url := testnats.URL(t)
		if refuseRead {
			_, url = testnats.StartConfig(t, listenerGrant("$JS.API.STREAM.MSG.GET."+bus.Stream), []string{"-js"}, false)
			url = asListenerUser(t, url)
		}
		subject := contracts.LegacyAgentSubject(holder)
		relay := testnats.StartReplyHoldRelay(t, url, subject)
		client := setupPublishTestClientOn(t, relay.URL())
		rig, met := newLogicalRig(t, client, url, "ses_role_unused_target")
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
		forwardClock := clocktest.New(time.Now())
		delivery := *rig.deps.delivery
		delivery.forwardRole = startRoleForward(client, forwardClock)
		rig.deps.delivery = &delivery
		return rig, met, relay, forwardClock, &delivery
	}

	t.Run("own copy match", func(t *testing.T) {
		const sender, holder, role = "ses_role_own_sender", "ses_role_own_holder", "role-logical-own"
		rig, met, relay, forwardClock, _ := newRoleRelayRig(t, holder, role, false)
		subject := contracts.LegacyAgentSubject(holder)
		before := readLogicalCounts(t, met, bus.ProducerListenerPublish)
		pending := rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": uuid.NewString()}))
		awaitHeldAcknowledgement(t, relay, pending, "first role forward ack held at the relay")
		relay.Drop()
		forwardClock.Advance(24 * time.Hour)
		awaitHeldAcknowledgement(t, relay, pending, "second role forward Duplicate ack held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release the role resend's ack: %v", err)
		}
		answer := held(t, pending.answer(t))
		answer.requireStatus(t, "the role publish whose first forward ack was lost", http.StatusOK)
		if stored := rig.storedOn(t, subject); stored != 1 {
			t.Fatalf("the stream holds %d forwards on %s, want 1", stored, subject)
		}
		if kept := heldCopy(t, rig.harness.client, subject); answer.Duplicate || answer.envelope.EventID != kept.EventID {
			t.Fatalf("the role publish answered event %s, duplicate %t; want its own copy %s with no duplicate", answer.envelope.EventID, answer.Duplicate, kept.EventID)
		}
		requireLogicalChange(t, "role forward resend whose read-back matched its own copy", met, bus.ProducerListenerPublish, before, logicalCounts{core: 1, records: 1, retries: 1})
	})

	t.Run("earlier request mismatch", func(t *testing.T) {
		const sender, holder, role = "ses_role_earlier_sender", "ses_role_earlier_holder", "role-logical-earlier"
		rig, met, relay, forwardClock, _ := newRoleRelayRig(t, holder, role, false)
		subject := contracts.LegacyAgentSubject(holder)
		key := map[string]any{"idempotency_key": uuid.NewString()}
		pending := rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, key))
		awaitHeldAcknowledgement(t, relay, pending, "earlier role forward ack held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release the earlier role forward's ack: %v", err)
		}
		earlier := held(t, pending.answer(t))
		earlier.requireStatus(t, "the earlier role publish", http.StatusOK)

		// Fresh confirmed cache models another listener or restart so the repeat forwards natively.
		rig.deps.confirmed = newConfirmedRecord(t)
		before := readLogicalCounts(t, met, bus.ProducerListenerPublish)
		pending = rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, key))
		awaitHeldAcknowledgement(t, relay, pending, "repeat role forward's first Duplicate ack held at the relay")
		relay.Drop()
		forwardClock.Advance(24 * time.Hour)
		awaitHeldAcknowledgement(t, relay, pending, "repeat role forward's resend Duplicate ack held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release the repeat role resend's ack: %v", err)
		}
		repeat := held(t, pending.answer(t))
		repeat.requireStatus(t, "the repeated role publish whose Duplicate ack was lost", http.StatusOK)
		if stored := rig.storedOn(t, subject); stored != 1 {
			t.Fatalf("the stream holds %d forwards on %s, want 1", stored, subject)
		}
		if !repeat.Duplicate || repeat.envelope.EventID != earlier.envelope.EventID {
			t.Fatalf("the repeated role publish answered event %s, duplicate %t; want earlier copy %s with duplicate", repeat.envelope.EventID, repeat.Duplicate, earlier.envelope.EventID)
		}
		requireLogicalChange(t, "repeated role forward whose read-back found earlier request's copy", met, bus.ProducerListenerPublish, before, logicalCounts{core: 1, records: 0, retries: 1})
	})

	t.Run("past-withdrawn preserved EventID mismatch", func(t *testing.T) {
		from := len(logs.Records())
		const sender, holder, otherHolder, role = "ses_role_pw_sender", "ses_role_pw_holder", "ses_role_pw_other", "role-logical-pw"
		rig, met, relay, forwardClock, delivery := newRoleRelayRig(t, holder, role, false)
		subject := contracts.LegacyAgentSubject(holder)
		key := map[string]any{"idempotency_key": uuid.NewString()}

		// Request 1 stores frame at seq1 with earlier.EventID.
		pending := rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, key))
		awaitHeldAcknowledgement(t, relay, pending, "first role forward ack held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release first forward ack: %v", err)
		}
		earlier := held(t, pending.answer(t))
		earlier.requireStatus(t, "the first role publish", http.StatusOK)
		storedMsgs, err := readStored(testwait.Context(t), rig.harness.client, subject)
		if err != nil || len(storedMsgs) != 1 {
			t.Fatalf("stored forwards = %d (%v), want 1", len(storedMsgs), err)
		}
		seq1 := storedMsgs[0].Sequence
		var frame1 contracts.Envelope
		if err := json.Unmarshal(storedMsgs[0].Data, &frame1); err != nil {
			t.Fatal(err)
		}

		// Move claim away, write native withdrawal mark for seq1, move claim back to holder.
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, otherHolder, role, nil)
		withdrawn, err := withdrawLateForward(testwait.Context(t), *delivery, role, holder, frame1, seq1, bus.Keep{})
		if err != nil || !withdrawn {
			t.Fatalf("withdraw frame1 = %t, %v; want withdrawn", withdrawn, err)
		}
		claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)

		// Mark seq1 (and only seq1) as stored past the late-frame fence.
		hooks := new(takeoverFaultHooks)
		shiftFirst := func(subj string, seq uint64, at time.Time) time.Time {
			if subj == subject && seq == seq1 {
				return time.Now().Add(2 * time.Hour)
			}
			return at
		}
		hooks.storedAt.Store(&shiftFirst)
		delivery.takeoverFaults = hooks

		// Request 2 meets withdrawn seq1, forwards past it under withdrawnForwardMsgID retaining earlier.EventID at seq2.
		rig.deps.confirmed = newConfirmedRecord(t)
		pending = rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, key))
		awaitHeldAcknowledgement(t, relay, pending, "request 2 Duplicate ack on seq1 held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release request 2 seq1 Duplicate ack: %v", err)
		}
		awaitHeldAcknowledgement(t, relay, pending, "request 2 past-withdrawn forward ack held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release request 2 past-withdrawn ack: %v", err)
		}
		second := held(t, pending.answer(t))
		second.requireStatus(t, "request 2 forwarding past withdrawn frame", http.StatusOK)
		if second.envelope.EventID != earlier.envelope.EventID {
			t.Fatalf("request 2 answered event %s, want retained %s", second.envelope.EventID, earlier.envelope.EventID)
		}
		if stored := rig.storedOn(t, subject); stored != 2 {
			t.Fatalf("stream holds %d forwards on %s, want 2 (withdrawn + past-withdrawn)", stored, subject)
		}

		// Request 3 meets withdrawn seq1, builds pastWithdrawn forward retaining earlier.EventID,
		// loses its Duplicate ack on seq2, resends and reads back seq2 (whose EventID equals the
		// retained forwarded EventID, NOT request 3's original EventID). Must count 0 records and
		// 2 retries (no leak from lateFrameWithdrawn's internal takeover copy).
		rig.deps.confirmed = newConfirmedRecord(t)
		before := readLogicalCounts(t, met, bus.ProducerListenerPublish)
		pending = rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, key))
		awaitHeldAcknowledgement(t, relay, pending, "request 3 Duplicate ack on seq1 held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release request 3 seq1 Duplicate ack: %v", err)
		}
		awaitHeldAcknowledgement(t, relay, pending, "request 3 first Duplicate ack on seq2 held at the relay")
		// The old frame's answered Duplicate precedes this inherited-ID forward's measured
		// outcome. Keep both the whole handling's delta and this forward's delta explicit.
		beforeInherited := readLogicalCounts(t, met, bus.ProducerListenerPublish)
		relay.Drop()
		forwardClock.Advance(24 * time.Hour)
		awaitHeldAcknowledgement(t, relay, pending, "request 3 resend Duplicate ack on seq2 held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release request 3 seq2 resend Duplicate ack: %v", err)
		}
		third := held(t, pending.answer(t))
		third.requireStatus(t, "request 3 meeting past-withdrawn copy", http.StatusOK)
		if !third.Duplicate || third.envelope.EventID != earlier.envelope.EventID {
			t.Fatalf("request 3 answered event %s, duplicate %t; want earlier %s with duplicate", third.envelope.EventID, third.Duplicate, earlier.envelope.EventID)
		}
		requireLogicalChange(t, "request 3 meeting retained EventID past-withdrawn copy", met, bus.ProducerListenerPublish, before, logicalCounts{core: 1, records: 0, retries: 2})
		requireLogicalChange(t, "inherited-ID forward after its lost Duplicate acknowledgement", met, bus.ProducerListenerPublish, beforeInherited, logicalCounts{core: 1, records: 0, retries: 1})
		msgID := withdrawnForwardMsgID(storedMsgs[0].MsgID, seq1)
		requireUnresolvedPublish(t, &logs, from, bus.ProducerListenerPublish, subject, msgID, "no_readback", 1)
	})

	t.Run("failed ownership read", func(t *testing.T) {
		from := len(logs.Records())
		const sender, holder, role = "ses_role_unread_sender", "ses_role_unread_holder", "role-logical-unread"
		rig, met, relay, forwardClock, _ := newRoleRelayRig(t, holder, role, true)
		subject := contracts.LegacyAgentSubject(holder)
		key := uuid.NewString()
		before := readLogicalCounts(t, met, bus.ProducerListenerPublish)
		pending := rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": key}))
		awaitHeldAcknowledgement(t, relay, pending, "first forward acknowledgement before the denied read")
		relay.Drop()
		forwardClock.Advance(24 * time.Hour)
		awaitHeldAcknowledgement(t, relay, pending, "native Duplicate before the denied role ownership read")
		if err := relay.Release(); err != nil {
			t.Fatal(err)
		}
		pending.answer(t).requireStatus(t, "role forward with failed ownership read", http.StatusServiceUnavailable)
		requireLogicalChange(t, "role forward with failed ownership read", met, bus.ProducerListenerPublish, before, logicalCounts{core: 1, retries: 1})
		msgID := bus.ForwardMsgID(roleForwardDedupePrefix+bus.PublishDedupePrefix+key, subject)
		requireUnresolvedPublish(t, &logs, from, bus.ProducerListenerPublish, subject, msgID, "readback_failed", 1)
	})
}

// Legion hand-off lost-acknowledgement recovery through the real send route: a ReplyHoldRelay
// holds the stream's acknowledgement on the hand-off subject, the test drops it and reconnects the
// listener's connection so PublishRetained's native resend receives Duplicate+Resent, and
// answerHandedOff reads back the stored hand-off. Match against this request's original EventID
// counts one record; mismatch against an earlier request's EventID counts zero records.
func TestAListenerLegionHandoffResendRecoversRecordOnlyOnOwnEventID(t *testing.T) {
	// Not parallel: captures the default logger.
	var logs logtest.Recorder
	logtest.SetDefault(t, &logs)
	newHandoffRelayRig := func(t *testing.T, refuseRead bool) (*handoffRig, *metrics.Registry, *testnats.ReplyHoldRelay) {
		t.Helper()
		url := testnats.URL(t)
		if refuseRead {
			_, url = testnats.StartConfig(t, listenerGrant("$JS.API.STREAM.MSG.GET."+bus.Stream), []string{"-js"}, false)
			url = asListenerUser(t, url)
		}
		subject := listenerwire.LegionHandoffSubject("infra", handoffAgent)
		relay := testnats.StartReplyHoldRelay(t, url, subject)
		rig := newHandoffRigOn(t, relay.URL(), 0, heldClient(t)...)
		rig.deps.clock = heldToTheGiveUp(t)
		met := metrics.New()
		rig.deps.publishes = bus.NewPublishes(met)
		rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
		rig.beat(t, true, time.Now())
		return rig, met, relay
	}
	sendHandoffReq := func(sender, key string) *http.Request {
		return postJSON(sendRoute, fmt.Sprintf(`{"target_session":%q,"source":"agent","source_session":%q,"message":"handoff logical check","idempotency_key":%q}`, handoffAgent, sender, key))
	}

	t.Run("own copy match", func(t *testing.T) {
		rig, met, relay := newHandoffRelayRig(t, false)
		before := readLogicalCounts(t, met, bus.ProducerListenerSend)
		pending := startLimited(rig.mux, rig.logs.String, sendHandoffReq("ses_ho_own_sender", uuid.NewString()))
		awaitHeldAcknowledgement(t, relay, pending, "first hand-off ack held at the relay")
		loseHeldAcknowledgement(t, relay, rig.client)
		awaitHeldAcknowledgement(t, relay, pending, "hand-off resend Duplicate ack held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release hand-off resend ack: %v", err)
		}
		answer := held(t, pending.answer(t))
		answer.requireStatus(t, "the hand-off whose first ack was lost", http.StatusOK)
		count, data := handoffs(t, rig.client, handoffAgent)
		if count != 1 {
			t.Fatalf("stream holds %d hand-offs, want 1", count)
		}
		var stored listenerwire.LegionHandoff
		if err := json.Unmarshal(data, &stored); err != nil {
			t.Fatal(err)
		}
		if answer.Duplicate || answer.envelope.EventID != stored.Envelope.EventID {
			t.Fatalf("hand-off answered event %s, duplicate %t; want own stored %s with no duplicate", answer.envelope.EventID, answer.Duplicate, stored.Envelope.EventID)
		}
		requireLogicalChange(t, "hand-off resend whose read-back matched its own copy", met, bus.ProducerListenerSend, before, logicalCounts{jetstream: 1, records: 1, retries: 1})
	})

	t.Run("earlier request mismatch", func(t *testing.T) {
		rig, met, relay := newHandoffRelayRig(t, false)
		key := uuid.NewString()
		pending := startLimited(rig.mux, rig.logs.String, sendHandoffReq("ses_ho_earlier_sender", key))
		awaitHeldAcknowledgement(t, relay, pending, "earlier hand-off ack held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release earlier hand-off ack: %v", err)
		}
		earlier := held(t, pending.answer(t))
		earlier.requireStatus(t, "the earlier hand-off", http.StatusOK)

		before := readLogicalCounts(t, met, bus.ProducerListenerSend)
		pending = startLimited(rig.mux, rig.logs.String, sendHandoffReq("ses_ho_earlier_sender", key))
		awaitHeldAcknowledgement(t, relay, pending, "repeat hand-off's first Duplicate ack held at the relay")
		loseHeldAcknowledgement(t, relay, rig.client)
		awaitHeldAcknowledgement(t, relay, pending, "repeat hand-off's resend Duplicate ack held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release repeat hand-off resend ack: %v", err)
		}
		repeat := held(t, pending.answer(t))
		repeat.requireStatus(t, "the repeated hand-off whose Duplicate ack was lost", http.StatusOK)
		if count, _ := handoffs(t, rig.client, handoffAgent); count != 1 {
			t.Fatalf("stream holds %d hand-offs, want 1", count)
		}
		if !repeat.Duplicate || repeat.envelope.EventID != earlier.envelope.EventID {
			t.Fatalf("repeated hand-off answered event %s, duplicate %t; want earlier %s with duplicate", repeat.envelope.EventID, repeat.Duplicate, earlier.envelope.EventID)
		}
		requireLogicalChange(t, "repeated hand-off whose read-back found earlier request's copy", met, bus.ProducerListenerSend, before, logicalCounts{jetstream: 1, records: 0, retries: 1})
	})

	t.Run("failed ownership read", func(t *testing.T) {
		from := len(logs.Records())
		rig, met, relay := newHandoffRelayRig(t, true)
		key := uuid.NewString()
		before := readLogicalCounts(t, met, bus.ProducerListenerSend)
		pending := startLimited(rig.mux, rig.logs.String, sendHandoffReq("ses_ho_unread_sender", key))
		awaitHeldAcknowledgement(t, relay, pending, "first hand-off acknowledgement before the denied read")
		loseHeldAcknowledgement(t, relay, rig.client)
		awaitHeldAcknowledgement(t, relay, pending, "native Duplicate before the denied hand-off ownership read")
		if err := relay.Release(); err != nil {
			t.Fatal(err)
		}
		pending.answer(t).requireStatus(t, "hand-off with failed ownership read", http.StatusServiceUnavailable)
		requireLogicalChange(t, "hand-off with failed ownership read", met, bus.ProducerListenerSend, before, logicalCounts{jetstream: 1, retries: 1})
		subject := listenerwire.LegionHandoffSubject("infra", handoffAgent)
		msgID := "legion.handoff." + contracts.AgentSendDedupeKey(handoffAgent, key) + ":" + subject
		requireUnresolvedPublish(t, &logs, from, bus.ProducerListenerSend, subject, msgID, "readback_failed", 1)
	})
}

// Request-owned keeps for a role's next holder count as the request's JetStream publish once
// keepsNothing passes, with Duplicate recovery decided by heldKeptRoleCopy's EventID comparison
// against this request's original EventID. A keep refused by keepsNothing before any publish
// counts no logical publish, and an internal role-lane keep carries no request observer.
func TestAListenerRequestOwnedKeepCountsAsJetStreamPublish(t *testing.T) {
	t.Parallel()
	t.Run("keep-only request counts jetstream and one record", func(t *testing.T) {
		t.Parallel()
		const sender, role = "ses_keep_only_sender", "keep-logical-only"
		rig, met := newLogicalRig(t, setupPublishTestClient(t), testnats.URL(t), "ses_keep_only_unused")
		before := readLogicalCounts(t, met, bus.ProducerListenerPublish)
		kept := held(t, serveLimited(t, rig.mux, rig.harness.logs.String,
			rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": uuid.NewString()})))
		kept.requireStatus(t, "keep-only role publish", http.StatusAccepted)
		if !kept.Kept || kept.Duplicate {
			t.Fatalf("keep-only role publish answered %s, want kept with no duplicate", kept.raw)
		}
		awaitKeptHandoversIdle(t, rig.deps.delivery, role)
		if stored := rig.storedOn(t, bus.KeptRoleSubject(role)); stored != 1 {
			t.Fatalf("kept lane holds %d copies, want 1", stored)
		}
		requireLogicalChange(t, "keep-only role publish", met, bus.ProducerListenerPublish, before, logicalCounts{jetstream: 1, records: 1})

		// Internal role-lane keep carries no request observer and adds nothing.
		internalItem := listenerTestEnvelope(contracts.RoleTopicPrefix+"keep-logical-internal", "internal-lane-"+uuid.NewString())
		if !keepRoleLaneMessage(*rig.deps.delivery, "keep-logical-internal", internalItem, roleKeptUnclaimed, "") {
			t.Fatal("internal keepRoleLaneMessage returned false")
		}
		awaitKeptHandoversIdle(t, rig.deps.delivery, "keep-logical-internal")
		requireLogicalChange(t, "after internal keepRoleLaneMessage", met, bus.ProducerListenerPublish, before, logicalCounts{jetstream: 1, records: 1})
	})

	t.Run("keep-only resend Duplicate matching own EventID counts one record", func(t *testing.T) {
		t.Parallel()
		const sender, role = "ses_keep_own_sender", "keep-logical-own"
		url := testnats.URL(t)
		subject := bus.KeptRoleSubject(role)
		relay := testnats.StartReplyHoldRelay(t, url, subject)
		client := setupPublishTestClientOn(t, relay.URL())
		rig, met := newLogicalRig(t, client, url, "ses_keep_own_unused")
		delivery := *rig.deps.delivery
		delivery.clock = heldBoundsToTheGiveUp(t)
		rig.deps.delivery = &delivery

		before := readLogicalCounts(t, met, bus.ProducerListenerPublish)
		pending := rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": uuid.NewString()}))
		awaitHeldAcknowledgement(t, relay, pending, "first keep ack held at the relay")
		loseHeldAcknowledgement(t, relay, client)
		awaitHeldAcknowledgement(t, relay, pending, "keep resend Duplicate ack held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release keep resend ack: %v", err)
		}
		answer := held(t, pending.answer(t))
		answer.requireStatus(t, "keep-only publish whose first ack was lost", http.StatusAccepted)
		awaitKeptHandoversIdle(t, rig.deps.delivery, role)
		if !answer.Kept || answer.Duplicate {
			t.Fatalf("keep-only resend answered %s, want kept with no duplicate", answer.raw)
		}
		if stored := rig.storedOn(t, subject); stored != 1 {
			t.Fatalf("kept lane holds %d copies, want 1", stored)
		}
		requireLogicalChange(t, "keep-only resend whose heldKeptRoleCopy matched own EventID", met, bus.ProducerListenerPublish, before, logicalCounts{jetstream: 1, records: 1, retries: 1})
	})

	t.Run("repeated keep-only request with earlier EventID mismatch counts zero records", func(t *testing.T) {
		t.Parallel()
		const sender, role = "ses_keep_earlier_sender", "keep-logical-earlier"
		url := testnats.URL(t)
		subject := bus.KeptRoleSubject(role)
		relay := testnats.StartReplyHoldRelay(t, url, subject)
		client := setupPublishTestClientOn(t, relay.URL())
		rig, met := newLogicalRig(t, client, url, "ses_keep_earlier_unused")
		delivery := *rig.deps.delivery
		delivery.clock = heldBoundsToTheGiveUp(t)
		rig.deps.delivery = &delivery

		key := map[string]any{"idempotency_key": uuid.NewString()}
		pending := rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, key))
		awaitHeldAcknowledgement(t, relay, pending, "earlier keep ack held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release earlier keep ack: %v", err)
		}
		earlier := held(t, pending.answer(t))
		earlier.requireStatus(t, "earlier keep-only publish", http.StatusAccepted)
		awaitKeptHandoversIdle(t, rig.deps.delivery, role)

		before := readLogicalCounts(t, met, bus.ProducerListenerPublish)
		pending = rig.start(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, key))
		awaitHeldAcknowledgement(t, relay, pending, "repeated keep's first Duplicate ack held at the relay")
		loseHeldAcknowledgement(t, relay, client)
		awaitHeldAcknowledgement(t, relay, pending, "repeated keep's resend Duplicate ack held at the relay")
		if err := relay.Release(); err != nil {
			t.Fatalf("release repeated keep resend ack: %v", err)
		}
		repeat := held(t, pending.answer(t))
		repeat.requireStatus(t, "repeated keep-only publish whose Duplicate ack was lost", http.StatusAccepted)
		awaitKeptHandoversIdle(t, rig.deps.delivery, role)
		if !repeat.Kept || !repeat.Duplicate || repeat.envelope.EventID != earlier.envelope.EventID {
			t.Fatalf("repeated keep answered event %s, kept %t, duplicate %t; want earlier %s with kept and duplicate", repeat.envelope.EventID, repeat.Kept, repeat.Duplicate, earlier.envelope.EventID)
		}
		if stored := rig.storedOn(t, subject); stored != 1 {
			t.Fatalf("kept lane holds %d copies, want 1", stored)
		}
		requireLogicalChange(t, "repeated keep-only publish whose heldKeptRoleCopy found earlier EventID", met, bus.ProducerListenerPublish, before, logicalCounts{jetstream: 1, records: 0, retries: 1})
	})

	t.Run("edge listener refusal from keepsNothing counts zero logical publishes", func(t *testing.T) {
		t.Parallel()
		const sender, role = "ses_keep_edge_sender", "keep-logical-edge"
		rig, met := newLogicalRig(t, setupPublishTestClient(t), testnats.URL(t), "ses_keep_edge_unused")
		delivery := *rig.deps.delivery
		delivery.edge = testEdgeGrant(t, rig.harness.metrics)
		rig.deps.delivery = &delivery

		before := readLogicalCounts(t, met, bus.ProducerListenerPublish)
		refused := serveLimited(t, rig.mux, rig.harness.logs.String,
			rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, map[string]any{"idempotency_key": uuid.NewString()}))
		refused.requireStatus(t, "edge listener role publish refused by keepsNothing", http.StatusNotFound)
		if stored := rig.storedOn(t, bus.KeptRoleSubject(role)); stored != 0 {
			t.Fatalf("kept lane holds %d copies on edge refusal, want 0", stored)
		}
		requireLogicalChange(t, "edge listener keepsNothing refusal", met, bus.ProducerListenerPublish, before, logicalCounts{})
	})
}
