package main

// One message to the agent subject of a session with no entry stores one agent wake report: the
// send route's report, at each of its exits, and the report of each listener's durable that
// decides the message take one key, made of the session and the message's dedupe key, which the
// copy the stream holds, each repeat of its send under the same idempotency key and the copy
// Dispatch queues for a send answered 404 all carry, and the stream keeps the first report under
// that key and drops every later one as a duplicate. Each row reads what the stream stores
// (readStored), never only what a core subscription hears: a core subscriber is handed every
// publish, one the stream drops as a duplicate among them.

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// agentWakeKeyOf is the key an agent wake report of sessionID takes for the message whose dedupe
// key is dedupeKey: its stream message id and its dedupe key, legion.wake.agent.<session>.<dedupe
// key>. It is written out here rather than read from the listener, so a listener that names the
// report another way fails the rows.
func agentWakeKeyOf(sessionID, dedupeKey string) string {
	return "legion.wake.agent." + sessionID + "." + dedupeKey
}

// underNewIdempotencyKey is fields, a send's body fields, with a new idempotency key, and the
// dedupe key the send's envelope carries for target under that key (contracts.AgentSendDedupeKey),
// which the copy the send stores, each repeat of it and the copy Dispatch queues for it carry too.
func underNewIdempotencyKey(target string, fields map[string]any) (map[string]any, string) {
	key := uuid.NewString()
	keyed := map[string]any{"idempotency_key": key}
	maps.Copy(keyed, fields)
	return keyed, contracts.AgentSendDedupeKey(target, key)
}

// dispatchSendRequest is Dispatch's send of text to target under the idempotency key key, as
// internal/dispatch/envoy's Client.Send makes it: source dispatch and no source session, on
// Dispatch's verified principal (wakeRowPrincipal), the one caller whose send may carry that
// source (dispatchFieldRefusal).
func dispatchSendRequest(t *testing.T, target, key, text string) *http.Request {
	t.Helper()
	request := postJSON("/v1/messages/send", messageJSON(t, map[string]any{
		"target_session": target, "source": "dispatch", "message": text, "idempotency_key": key,
	}, nil))
	return request.WithContext(withVerifiedPrincipal(request.Context(), wakeRowPrincipal))
}

// requireOneKeyedWake fails the test unless copies, the copies of the wake reports the stream holds
// for one session or role (storedWakeCopies), are one report on the shared wake subject stored
// under key as its stream message id and its dedupe key, with the event id rolenotice.KeyedEventID makes of
// key.
func requireOneKeyedWake(t *testing.T, what string, copies map[string][]wakeCopy, key string) {
	t.Helper()
	wakes := copies[bus.LegionWakeTopic]
	if len(wakes) != 1 {
		t.Errorf("%s: the stream holds %d such wake reports %v on %s, want one under %s", what, len(wakes), wakes, bus.LegionWakeTopic, key)
		return
	}
	if wake := wakes[0]; wake.msgID != key || wake.item.DedupeKey != key || wake.item.EventID != rolenotice.KeyedEventID(key) {
		t.Errorf("%s: the stream holds the wake report %v, want it under msg id and dedupe key %s with event %s",
			what, wake, key, rolenotice.KeyedEventID(key))
	}
}

// requireNoStoredWake fails the test when the stream holds a wake report of kind naming name on
// any wake subject (storedWakeCopies). A route raises a report before it answers
// (wakeReporter.report), so once reporter holds none in flight (awaitNoWakeInFlight) a report the
// route raised is stored or was never raised.
func requireNoStoredWake(t *testing.T, what string, reporter *wakeReporter, client *bus.Client, kind, name string) {
	t.Helper()
	awaitNoWakeInFlight(t, reporter)
	if copies := storedWakeCopies(t, client, kind, name); len(copies) != 0 {
		t.Errorf("%s: the stream holds the %s wake reports %v naming %s, want none", what, kind, copies, name)
	}
}

// heardWakeIDs waits on wakes, a core subscription of bus.LegionWakeTopic, for n publishes of a wake
// report of kind naming name, passing over every other, and returns the stream message id each was
// published under, in the order they arrived. It reads the reports the producers made; how many
// the stream keeps is storedWakeCopies's to say.
func heardWakeIDs(t *testing.T, wakes *natsgo.Subscription, kind, name string, n int) []string {
	t.Helper()
	ctx := testwait.Context(t)
	var ids []string
	for len(ids) < n {
		msg, err := wakes.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("heard %d %s wake reports naming %s, want %d: %v", len(ids), kind, name, n, err)
		}
		if wakeNamed(wakeReportIn(t, msg), kind, name) {
			ids = append(ids, msg.Header.Get(natsgo.MsgIdHdr))
		}
	}
	return ids
}

// newWakeKeyRig is a senderLimitRig on the package's shared server whose listener client, routes
// and delivery configuration hold their bounds to the give-up (holdWakeKeyRig).
func newWakeKeyRig(t *testing.T) *senderLimitRig {
	t.Helper()
	return holdWakeKeyRig(t, newSenderLimitRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t))))
}

// holdWakeKeyRig holds rig's routes and its delivery configuration to the give-up
// (heldToTheGiveUp), as TestSenderLimitCost's rig is held, so no answer a row reads and no wake
// report the durable stores (storeAgentWake) ends at a bound on the machine's clock. The rig's
// reporter is held so already (newRigWakeReporter).
func holdWakeKeyRig(t *testing.T, rig *senderLimitRig) *senderLimitRig {
	t.Helper()
	budgetsUntilTheDeadline(t, rig.deps)
	rig.deps.clock = heldToTheGiveUp(t)
	rig.deps.delivery.clock = heldToTheGiveUp(t)
	return rig
}

// storedCopyOn is the message the stream holds last on sessionID's agent subject, and its envelope.
func storedCopyOn(t *testing.T, client *bus.Client, sessionID string) (bus.StoredMessage, contracts.Envelope) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(sessionID)
	stored, err := client.LastStoredMessage(testwait.Context(t), subject)
	if err != nil {
		t.Fatalf("read the copy the stream holds on %s: %v", subject, err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the copy on %s: %v", subject, err)
	}
	return stored, item
}

// sendTwiceUnderOneKey sends target a message from first and then one from repeat under the same
// new idempotency key, through rig's routes, and returns both answers, the first stored and the
// second a duplicate of it, and the dedupe key both envelopes carry (underNewIdempotencyKey). Each
// send raises its wake report before it answers, so both reports have gone out once the reporter
// holds none in flight.
func sendTwiceUnderOneKey(t *testing.T, rig *senderLimitRig, first, repeat, target string) (limitedAnswer, limitedAnswer, string) {
	t.Helper()
	fields, dedupeKey := underNewIdempotencyKey(target, nil)
	stored := rig.sendFrom(t, first, target, fields)
	stored.requireStatus(t, "the first send", http.StatusOK)
	again := rig.sendFrom(t, repeat, target, fields)
	again.requireStatus(t, "the repeated send", http.StatusOK)
	if !again.Duplicate {
		t.Fatalf("the repeated send under one idempotency key answered %s, want duplicate", again.raw)
	}
	awaitNoWakeInFlight(t, rig.deps.wakes)
	return stored, again, dedupeKey
}

// TestAnAgentWakeIsKeyedOnTheMessagesDedupeKey: a send to a session with only a known-session
// record stores the message and raises the route's agent wake; the listener's durable then decides
// the stored message as one whose session has no record and raises its own. Both reports cross
// the bus under the stream message id made of the session and the stored message's dedupe key,
// with the event id rolenotice.KeyedEventID makes of it, and the stream holds one wake. A report under a key
// of its own, as each took one before, is a second wake in the stream.
func TestAnAgentWakeIsKeyedOnTheMessagesDedupeKey(t *testing.T) {
	t.Parallel()
	rig := newWakeKeyRig(t)
	const sender, target = "ses_wake_key_sender", "ses_wake_key_target"
	rig.recorded(t, target, nil)
	fields, dedupeKey := underNewIdempotencyKey(target, nil)
	sent := rig.sendFrom(t, sender, target, fields)
	sent.requireStatus(t, "the send to the stopped session", http.StatusOK)
	stored, item := storedCopyOn(t, rig.harness.client, target)
	if item.EventID != sent.EventID || item.DedupeKey != dedupeKey {
		t.Fatalf("the stream holds event %s under dedupe key %q on %s's subject, want the sent event %s under %q",
			item.EventID, item.DedupeKey, target, sent.EventID, dedupeKey)
	}
	key := agentWakeKeyOf(target, dedupeKey)
	awaitNoWakeInFlight(t, rig.deps.wakes)

	// The durable's handler is handed the stored message as the stream holds it, with no
	// metadata, so it decides it at once (noRecordAgentDelivery) and stores its report before it
	// returns (reportNoRecordWake).
	durable := durableTestHandler(t, *rig.deps.delivery)
	durable(&natsgo.Msg{Subject: stored.Subject, Data: stored.Data})
	if reports := deliveryRecords(t, rig.harness.logs.String(), "listener agent wake reported"); len(reports) != 1 ||
		reports[0].SessionID != target || reports[0].EventID != item.EventID {
		t.Fatalf("the durable's wake lines are %+v, want one naming %s and event %s", reports, target, item.EventID)
	}

	if ids := heardWakeIDs(t, rig.wakes, wakeKindAgent, target, 2); ids[0] != key || ids[1] != key {
		t.Errorf("the route's and the durable's wake reports crossed the bus under msg ids %q, want both under %s", ids, key)
	}
	requireOneKeyedWake(t, "the route's and the durable's wake of one message", storedWakeCopies(t, rig.harness.client, wakeKindAgent, target), key)
}

// TestARepeatedSendToAStoppedSessionStoresOneWake: a repeat under one idempotency key of a send to
// a session with only a known-session record raises its wake again, under the key of the dedupe
// key the repeat's envelope shares with the copy the stream holds, so the stream keeps the first
// report alone, and the key needs no read of that copy. That holds for a repeat by the same
// sender, whose answer is the stored copy, for one by a sender that may not read that copy
// (requestSender.mayRead), whose answer is its own envelope under an event id of its own, and for
// a repeat whose read of the stored copy fails: the server refuses the listener's read of a stored
// message of the notification stream (the publish of $JS.API.STREAM.MSG.GET.<stream> is denied),
// as TestARepeatWhoseStoredCopyCannotBeReadAnswers503's server does, so the route answers that
// repeat 503 (errStoredCopyUnread), and the stream still holds one wake of the message.
func TestARepeatedSendToAStoppedSessionStoresOneWake(t *testing.T) {
	t.Parallel()
	rig := newWakeKeyRig(t)
	// The rows run one after the other: each reads the rig's one subscription of the wake topic.
	for _, tc := range []struct {
		name          string
		first, repeat string
	}{
		{"a repeat by the same sender", "ses_repeat_wake_sender", "ses_repeat_wake_sender"},
		{"a repeat by a sender that may not read the stored copy", "ses_repeat_wake_first", "ses_repeat_wake_other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := "ses_repeat_wake_target_" + id.New()
			rig.recorded(t, target, nil)
			first, repeat, dedupeKey := sendTwiceUnderOneKey(t, rig, tc.first, tc.repeat, target)
			_, item := storedCopyOn(t, rig.harness.client, target)
			if item.EventID != first.EventID {
				t.Fatalf("the stream holds event %s on %s's subject, want the first send's %s", item.EventID, target, first.EventID)
			}
			if tc.first != tc.repeat && repeat.EventID == first.EventID {
				t.Fatalf("the other sender's repeat was answered the stored copy's event %s, want its own envelope", first.EventID)
			}
			key := agentWakeKeyOf(target, dedupeKey)
			if ids := heardWakeIDs(t, rig.wakes, wakeKindAgent, target, 2); ids[0] != key || ids[1] != key {
				t.Errorf("the send's and the repeat's wake reports crossed the bus under msg ids %q, want both under %s (the repeat answered event %s)",
					ids, key, repeat.EventID)
			}
			requireOneKeyedWake(t, "the wakes of a send and its repeat", storedWakeCopies(t, rig.harness.client, wakeKindAgent, target), key)
		})
	}

	// This row's server is its own, as its grant is: the listener's user may do everything but
	// read a stored message of the notification stream. The first send reads nothing back. The
	// repeat's duplicate verdict names the first send's copy, whose read the server refuses, so the
	// route answers the repeat 503 having read no copy, and raises its wake all the same. The
	// stream is read once the server grants the read again.
	t.Run("a repeat whose read of the stored copy fails", func(t *testing.T) {
		const sender, target = "ses_repeat_wake_unread_sender", "ses_repeat_wake_unread_target"
		server, uri := testnats.StartConfig(t, listenerGrant("$JS.API.STREAM.MSG.GET."+bus.Stream), []string{"-js"}, false)
		uri = asListenerUser(t, uri)
		client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
			bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
		if err != nil {
			t.Fatalf("connect the listener's user: %v", err)
		}
		t.Cleanup(client.Close)
		unread := holdWakeKeyRig(t, newSenderLimitRigOn(t, client, uri))
		unread.recorded(t, target, nil)
		fields, dedupeKey := underNewIdempotencyKey(target, nil)
		unread.sendFrom(t, sender, target, fields).requireStatus(t, "the first send", http.StatusOK)
		repeat := unread.sendFrom(t, sender, target, fields)
		repeat.requireStatus(t, "the repeat whose stored copy cannot be read", http.StatusServiceUnavailable)
		repeat.requireOutcome(t, "the repeat whose stored copy cannot be read", outcomeStoredCopyUnreadable)
		awaitNoWakeInFlight(t, unread.deps.wakes)
		key := agentWakeKeyOf(target, dedupeKey)
		if ids := heardWakeIDs(t, unread.wakes, wakeKindAgent, target, 2); ids[0] != key || ids[1] != key {
			t.Errorf("the send's and the unread repeat's wake reports crossed the bus under msg ids %q, want both under %s", ids, key)
		}
		if err := server.Reload(t, listenerGrant()); err != nil {
			t.Fatalf("grant the read: %v", err)
		}
		requireOneKeyedWake(t, "the wakes of a send and its unread repeat", storedWakeCopies(t, client, wakeKindAgent, target), key)
	})
}

// TestASendAnsweredNotFoundAndDispatchsQueuedCopyStoreOneWake: Dispatch's send through POST
// /v1/messages/send to a session no store knows is answered 404 and raises the route's agent wake.
// Dispatch then queues the copy that send would have stored, built as queuedEnvelope
// (internal/dispatch/api/message_queue_publish.go) builds it: contracts.AgentSendEnvelope of the
// same session and idempotency key, under an event id of its own, published on the session's agent
// subject as Dispatch's publisher publishes it (bus.Client.PublishReportingDuplicateWithin, which
// answers this acknowledgement's verdict). The listener's durable decides that copy as one whose
// session has no record and raises its own wake. The send and the copy are one message under one
// dedupe key, so the stream holds one wake of it on the shared wake subject and, where the
// session's Legion agent registry entry names a project, one on that project's wake subject, each
// under legion.wake.agent.<session>.<dedupe key>. A wake keyed on the event id of the envelope it
// was raised for is two wakes on the shared subject: the 404's request envelope and the queued
// copy each carry an event id of their own.
func TestASendAnsweredNotFoundAndDispatchsQueuedCopyStoreOneWake(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	const text = "a message for an agent no listener knows"
	// The rows run one after the other on one rig; each reads the wakes of a session of its own.
	for _, tc := range []struct {
		name string
		// project is the project the session's registry entry names, and "" for a session the
		// registry holds no entry for, whose wake goes on the shared subject alone.
		project string
	}{
		{"a session whose registry entry names a project", wakeRowProject},
		{"a session the registry holds no entry for", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := "ses_queued_after_404_" + id.New()
			if tc.project != "" {
				rig.agentOf(t, target, tc.project)
			}
			idempotencyKey := uuid.NewString()
			key := agentWakeKeyOf(target, contracts.AgentSendDedupeKey(target, idempotencyKey))
			requireOneWake := func(t *testing.T, when string) {
				t.Helper()
				copies := storedWakeCopies(t, rig.harness.client, wakeKindAgent, target)
				if tc.project != "" {
					requireOneWakeOnEachSubject(t, when, copies, wakeRaised{kind: wakeKindAgent, name: target, key: key}, wakeRowProjectSubject)
					return
				}
				requireOneKeyedWake(t, when, copies, key)
				for subject, held := range copies {
					if subject != bus.LegionWakeTopic {
						t.Errorf("%s: the stream holds %v on %s, want the wake on %s alone", when, held, subject, bus.LegionWakeTopic)
					}
				}
			}

			missing := serveLimited(t, rig.mux, rig.harness.logs.String, dispatchSendRequest(t, target, idempotencyKey, text))
			missing.requireStatus(t, "Dispatch's send to a session no store knows", http.StatusNotFound)
			missing.requireOutcome(t, "Dispatch's send to a session no store knows", outcomeNoLiveSession)
			awaitNoWakeInFlight(t, rig.deps.wakes)
			requireOneWake(t, "the 404's wake")

			queued := contracts.AgentSendEnvelope(target, idempotencyKey, contracts.Message{Source: "dispatch", Text: text})
			ack, err := rig.harness.client.PublishAckWithin(testwait.Context(t), queued)
			if err != nil || ack.Duplicate {
				t.Fatalf("queue Dispatch's copy %s on %s: %+v, %v; want it stored as a new message", queued.EventID, queued.Topic, ack, err)
			}
			// The durable's handler is handed the copy as the stream holds it, with no metadata, so
			// it decides it at once (noRecordAgentDelivery) and stores its report before it returns
			// (reportNoRecordWake), whose line names the copy's own event id.
			handFollowedMessage(t, rig.harness.client, durableTestHandler(t, rig.cfg()), ack.Sequence)
			if reports := deliveryRecords(t, rig.harness.logs.String(), "listener agent wake reported"); !slices.ContainsFunc(reports, func(r deliveryRecord) bool {
				return r.SessionID == target && r.EventID == queued.EventID
			}) {
				t.Fatalf("the durable logged no wake of %s for Dispatch's queued copy %s; its wake lines: %+v", target, queued.EventID, reports)
			}
			requireOneWake(t, "the 404's wake and the durable's wake of Dispatch's queued copy")
		})
	}
}

// TestEachExitOfTheSendRouteWakesAsToday is the inventory of the send route's exits from the
// point where it raises an agent wake: each row reads the wake the stream stores, its key and
// what the message cost its sender (senderCharge.woke), which are what each exit gave before but
// for the key. Every exit wakes under the request envelope's dedupe key, which the send's
// idempotency key names (contracts.AgentSendDedupeKey), whether the stream holds a copy of the
// message or not. A target no store knows (404), a record that cannot take the payload's delivery
// mode (403), a connected-only send to a record (409) and a publish the server refused (403
// publish_denied) store no copy, and each costs one. A send the stream stores costs one; a repeat
// under the same idempotency key, by its sender or by another, wakes under that same key, so the
// stream holds one wake, and costs nothing. A role-marked send with keep_for, the branch before
// them, raises no agent wake: a target read as live takes the ordinary send, which raises none, and
// a target not live takes the role's path, which raises the role's wake once it keeps the message
// and none when the send asked connected_only.
//
// Each row runs after the one before it on one rig, but for the rows with a rig of their own: the
// sender limit (senderLimitRig.limit) and the subscription of the wake topic are the rig's.
func TestEachExitOfTheSendRouteWakesAsToday(t *testing.T) {
	t.Parallel()
	rig := newWakeKeyRig(t)
	steer := map[string]any{"payload": `{"delivery":{"mode":"steer"}}`}
	agentWakes := func(t *testing.T, target string) map[string][]wakeCopy {
		t.Helper()
		awaitNoWakeInFlight(t, rig.deps.wakes)
		return storedWakeCopies(t, rig.harness.client, wakeKindAgent, target)
	}

	t.Run("the 404 for a target no store knows wakes under the request's dedupe key and costs one", func(t *testing.T) {
		rig.limit(4, 1)
		const sender, target = "ses_exit_unknown", "ses_exit_unknown_target"
		fields, dedupeKey := underNewIdempotencyKey(target, nil)
		missing := rig.sendFrom(t, sender, target, fields)
		missing.requireStatus(t, "the send to a session nobody knows", http.StatusNotFound)
		missing.requireOutcome(t, "the send to a session nobody knows", outcomeNoLiveSession)
		missing.requireNamed(t, "the send to a session nobody knows", sender)
		requireOneKeyedWake(t, "the 404's wake", agentWakes(t, target), agentWakeKeyOf(target, dedupeKey))
		rig.requireCount(t, sender, false)
	})

	t.Run("the 403 capability refusal wakes under the request's dedupe key and costs one", func(t *testing.T) {
		rig.limit(4, 1)
		const sender, target = "ses_exit_capability", "ses_exit_capability_target"
		rig.recorded(t, target, []string{"aside"})
		fields, dedupeKey := underNewIdempotencyKey(target, steer)
		refused := rig.sendFrom(t, sender, target, fields)
		refused.requireStatus(t, "the steer to a record that takes aside alone", http.StatusForbidden)
		refused.requireOutcome(t, "the steer to a record that takes aside alone", outcomeCapabilityRefused)
		refused.requireNamed(t, "the steer to a record that takes aside alone", sender)
		requireOneKeyedWake(t, "the 403's wake", agentWakes(t, target), agentWakeKeyOf(target, dedupeKey))
		if held := rig.storedOn(t, contracts.LegacyAgentSubject(target)); held != 0 {
			t.Errorf("the refused send stored %d messages on %s's subject, want none", held, target)
		}
		rig.requireCount(t, sender, false)
	})

	t.Run("the connected-only 409 wakes under the request's dedupe key and costs one", func(t *testing.T) {
		rig.limit(4, 1)
		const sender, target = "ses_exit_connected_only", "ses_exit_connected_only_target"
		rig.recorded(t, target, nil)
		fields, dedupeKey := underNewIdempotencyKey(target, map[string]any{"connected_only": true})
		stopped := rig.sendFrom(t, sender, target, fields)
		stopped.requireStatus(t, "the connected_only send to a record", http.StatusConflict)
		stopped.requireOutcome(t, "the connected_only send to a record", outcomeSessionStopped)
		stopped.requireNamed(t, "the connected_only send to a record", sender)
		requireOneKeyedWake(t, "the 409's wake", agentWakes(t, target), agentWakeKeyOf(target, dedupeKey))
		if held := rig.storedOn(t, contracts.LegacyAgentSubject(target)); held != 0 {
			t.Errorf("the refused send stored %d messages on %s's subject, want none", held, target)
		}
		rig.requireCount(t, sender, false)
	})

	// The server refuses the listener's publish of the message under its grant, which leaves the
	// target's agent subject out: the route answers 403 publish_denied, the stream holds no copy,
	// and the wake, which the rig's reporter publishes on the wake topic the grant keeps, is stored.
	t.Run("a refusal of the publish wakes under the request's dedupe key and costs one", func(t *testing.T) {
		const sender, target = "ses_exit_denied", "ses_exit_denied_target"
		_, uri := testnats.StartConfig(t, listenerGrant(contracts.LegacyAgentSubject(target)), []string{"-js"}, false)
		uri = asListenerUser(t, uri)
		client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
			bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
		if err != nil {
			t.Fatalf("connect the listener's user: %v", err)
		}
		t.Cleanup(client.Close)
		denied := holdWakeKeyRig(t, newSenderLimitRigOn(t, client, uri))
		denied.limit(4, 1)
		denied.recorded(t, target, nil)
		fields, dedupeKey := underNewIdempotencyKey(target, nil)
		refused := denied.sendFrom(t, sender, target, fields)
		refused.requireStatus(t, "the send whose publish the grant refuses", http.StatusForbidden)
		refused.requireOutcome(t, "the send whose publish the grant refuses", outcomePublishDenied)
		refused.requireNamed(t, "the send whose publish the grant refuses", sender)
		awaitNoWakeInFlight(t, denied.deps.wakes)
		requireOneKeyedWake(t, "the refused publish's wake", storedWakeCopies(t, client, wakeKindAgent, target), agentWakeKeyOf(target, dedupeKey))
		if held := denied.storedOn(t, contracts.LegacyAgentSubject(target)); held != 0 {
			t.Errorf("the refused send stored %d messages on %s's subject, want none", held, target)
		}
		denied.requireCount(t, sender, false)
	})

	t.Run("a send the stream stores wakes under its dedupe key and costs one", func(t *testing.T) {
		rig.limit(4, 1)
		const sender, target = "ses_exit_stored", "ses_exit_stored_target"
		rig.recorded(t, target, nil)
		fields, dedupeKey := underNewIdempotencyKey(target, nil)
		sent := rig.sendFrom(t, sender, target, fields)
		sent.requireStatus(t, "the send to a record", http.StatusOK)
		sent.requireNamed(t, "the send to a record", sender)
		_, item := storedCopyOn(t, rig.harness.client, target)
		if item.EventID != sent.EventID || item.DedupeKey != dedupeKey {
			t.Fatalf("the stream holds event %s under dedupe key %q on %s's subject, want the sent event %s under %q",
				item.EventID, item.DedupeKey, target, sent.EventID, dedupeKey)
		}
		requireOneKeyedWake(t, "the stored send's wake", agentWakes(t, target), agentWakeKeyOf(target, dedupeKey))
		rig.requireCount(t, sender, false)
	})

	t.Run("a repeat by the same sender wakes under the stored copy's dedupe key and costs nothing", func(t *testing.T) {
		rig.limit(4, 2)
		const sender, target = "ses_exit_repeat", "ses_exit_repeat_target"
		rig.recorded(t, target, nil)
		first, repeat, dedupeKey := sendTwiceUnderOneKey(t, rig, sender, sender, target)
		first.requireNamed(t, "the first send", sender)
		repeat.requireUnnamed(t, "the repeated send")
		requireOneKeyedWake(t, "the wakes of a send and its repeat", agentWakes(t, target), agentWakeKeyOf(target, dedupeKey))
		rig.requireCount(t, sender, true)
	})

	t.Run("a repeat by a sender that may not read the stored copy wakes under the stored copy's dedupe key and costs nothing", func(t *testing.T) {
		rig.limit(4, 1)
		const first, other, target = "ses_exit_repeat_first", "ses_exit_repeat_other", "ses_exit_repeat_other_target"
		rig.recorded(t, target, nil)
		stored, repeat, dedupeKey := sendTwiceUnderOneKey(t, rig, first, other, target)
		stored.requireNamed(t, "the first sender's send", first)
		repeat.requireUnnamed(t, "the other sender's repeat")
		if repeat.EventID == stored.EventID {
			t.Fatalf("the other sender's repeat was answered the stored copy's event %s, want its own envelope", stored.EventID)
		}
		requireOneKeyedWake(t, "the wakes of a send and another sender's repeat", agentWakes(t, target), agentWakeKeyOf(target, dedupeKey))
		rig.requireCount(t, other, true)
	})

	// Dispatch sends these, as only Dispatch may mark a send with its role or a keep time
	// (dispatchFieldRefusal), and the sender limit counts no Dispatch send, so they cost nothing
	// whatever they raise. The targets register through the routes of a machine whose listener is
	// gone and claim their roles there, as TestAMarkedSendToAHolderThatIsNotLiveIsKept's do; the
	// live row runs before the session clock moves past the live window, and the others after it.
	t.Run("a role-marked send with keep_for raises no agent wake", func(t *testing.T) {
		marked := newCrashRig(t)
		marked.deps.wakes = newRigWakeReporter(t, marked.url)
		post := keepFrameRoutes(t, marked.deps)
		client := marked.harness.client
		const live, liveRole = "ses_exit_marked_live", "exit-marked-live"
		const away, awayRole = "ses_exit_marked_away", "exit-marked-away"
		for target, role := range map[string]string{live: liveRole, away: awayRole} {
			marked.gone(target)
			marked.claim(marked.away, target, role)
		}
		marking := func(target, role, key string) map[string]any {
			return map[string]any{"role": role, "target_session": target, "source": "dispatch",
				"message": "for the role's holder", "keep_for": "3h", "idempotency_key": key}
		}

		ordinary := post("send", marking(live, liveRole, "exit-marked-live"))
		var sent listenerwire.SendResponse
		if err := json.Unmarshal(ordinary.Body.Bytes(), &sent); err != nil || ordinary.Code != http.StatusOK || sent.Recipient != live {
			t.Fatalf("the marked send to the live %s = %d %s (%v), want 200 from the ordinary send with %s as recipient", live, ordinary.Code, ordinary.Body.String(), err, live)
		}
		if _, present := copiesStoredEvent(marked.stored(contracts.LegacyAgentSubject(live)), sent.EventID); !present {
			t.Fatalf("the ordinary send %s was not stored on %s's subject", sent.EventID, live)
		}
		requireNoStoredWake(t, "the marked send to a live target", marked.deps.wakes, client, wakeKindAgent, live)
		requireNoStoredWake(t, "the marked send to a live target", marked.deps.wakes, client, wakeKindRole, liveRole)

		marked.harness.sessionClock.Advance(session.LiveWindow + time.Minute)
		connectedOnly := marking(away, awayRole, "exit-marked-connected-only")
		connectedOnly["connected_only"] = true
		if refused := post("send", connectedOnly); refused.Code != http.StatusConflict {
			t.Fatalf("the connected-only marked send to the unresponsive %s = %d %s, want 409", away, refused.Code, refused.Body.String())
		}
		requireNoStoredWake(t, "the connected-only marked send", marked.deps.wakes, client, wakeKindAgent, away)
		requireNoStoredWake(t, "the connected-only marked send", marked.deps.wakes, client, wakeKindRole, awayRole)

		keeping := post("send", marking(away, awayRole, "exit-marked-kept"))
		var kept listenerwire.KeptSendResponse
		if err := json.Unmarshal(keeping.Body.Bytes(), &kept); err != nil || keeping.Code != http.StatusAccepted || !kept.Kept {
			t.Fatalf("the marked send to the unresponsive %s = %d %s (%v), want 202 kept", away, keeping.Code, keeping.Body.String(), err)
		}
		requireNoStoredWake(t, "the kept marked send", marked.deps.wakes, client, wakeKindAgent, away)
		// The route's role wake is one report for each publish: a key of its own, which is its
		// stream message id, and not the sweep's key of the role's interval (sweptRoleWakeID).
		roleWakes := storedWakeCopies(t, client, wakeKindRole, awayRole)[bus.LegionWakeTopic]
		if len(roleWakes) != 1 {
			t.Fatalf("the stream holds the role wake reports %v naming %s, want the kept send's one", roleWakes, awayRole)
		}
		if wake := roleWakes[0]; !strings.HasPrefix(wake.msgID, "legion.wake.") || strings.HasPrefix(wake.msgID, "legion.wake.role.") ||
			wake.item.DedupeKey != wake.msgID || wake.item.EventID != rolenotice.KeyedEventID(wake.msgID) {
			t.Errorf("the kept send's role wake is %v, want a key legion.wake.<id> of its own as its msg id and dedupe key, with the event id made of it", wake)
		}
	})
}
