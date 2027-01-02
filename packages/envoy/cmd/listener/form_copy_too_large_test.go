package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAHandOverEndsAMessageItCannotCopyAndMovesTheNext holds a hand-over pass that meets a role message
// and a direct message too large to copy, each with one that fits behind it: both end in a WARN line, a
// count and a dead letter that says that a session may have received the message, and the two behind them
// are copied with the subject they were stored on as their origin.
func TestAHandOverEndsAMessageItCannotCopyAndMovesTheNext(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		form bool
	}{{"on the predecessor's Dispatch form", true}, {"on its three-token agent subject", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, previous, successor, sender = "form-large", "ses_form_large_old", "ses_form_large_new", "ses_form_large_sender"
			url := testnats.URL(t)
			provisionOriginSizeNoticeStream(t, url)
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url, originSizeAdmissionOptions()...))
			ctx := testwait.Context(t)
			cfg := harness.config
			enableOriginSizeNoticeAdmission(t, &cfg, harness.client)
			cfg.outcomes = newDeliveryOutcomes(harness.metrics)
			cfg.known = openKnownSessionsOn(t, harness.client.Conn, time.Now)
			registerScoped(t, cfg.known, "person:ada@example.com", nil, previous, successor)
			if _, _, err := harness.registry.SetRole(successor, cfg.machineID, role, false); err != nil {
				t.Fatalf("claim the role for the successor: %v", err)
			}
			subject := contracts.LegacyAgentSubject(previous)
			tooLarge := bus.MessageTooLargeError{Size: 2, MaxPayload: 1}
			var refusal error = &tooLarge
			if row.form {
				subject = formSubject(t, "INFRA", previous)
				refusal = &bus.OriginTooLargeError{MessageTooLargeError: tooLarge, Origin: subject}
			}
			large := map[string]bool{}
			store := func(topic string, tooLarge bool) string {
				item := listenerTestEnvelope(topic, "form-large-"+id.New())
				item.SourceSession = sender
				large[item.EventID] = tooLarge
				if _, err := harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
					t.Fatalf("store a message on %s: %v", subject, err)
				}
				return item.EventID
			}
			roleTopic, agent := contracts.RoleTopicPrefix+role, contracts.LegacyAgentSubject(previous)
			tooLargeOn := map[string]string{store(roleTopic, true): originCopyTakeover, store(agent, true): originCopyHandover}
			roleFits, directFits := store(roleTopic, false), store(agent, false)
			publish := cfg.keepPublish
			cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
				if large[item.EventID] {
					return bus.StoredAck{}, refusal
				}
				return publish(ctx, subject, item, msgID, keep)
			}
			record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
			if err := harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, previous, successor), record); err != nil {
				t.Fatalf("write the handover record: %v", err)
			}
			records, err := harness.client.TakeoverRecords(ctx, role)
			if err != nil || len(records) != 1 {
				t.Fatalf("read the handover record: %v, %v", records, err)
			}
			_, passErr := runTakeoverPass(ctx, cfg, records[0])

			copies := map[string]string{roleFits: bus.KeptRoleSubject(role), directFits: contracts.LegacyAgentSubject(successor)}
			for eventID, on := range copies {
				stored := storedEnvelopes(t, harness.client, on)
				if len(stored) != 1 || stored[0].item.EventID != eventID {
					t.Fatalf("%s holds %+v, want %s alone", on, stored, eventID)
				}
				copied, err := harness.client.NextStoredMessage(ctx, on, stored[0].seq)
				if err != nil || copied.Keep.Origin != subject {
					t.Errorf("the copy on %s names origin %q (%v), want %s", on, copied.Keep.Origin, err, subject)
				}
			}
			for _, path := range []string{originCopyTakeover, originCopyHandover} {
				if got, _ := bodySeriesValue(string(harness.metrics.Text("envoy_origin_copies_too_large_total")), `envoy_origin_copies_too_large_total{path="`+path+`"}`); got != 1 {
					t.Errorf("%s counts %v copies too large, want 1", path, got)
				}
				if lines := linesIn(harness.logs.String(), originCopyTooLargeLine, map[string]any{"level": "WARN", "path": path, "origin_subject": subject}); len(lines) != 1 {
					t.Errorf("%s logged %v, want one WARN line naming %s", path, lines, subject)
				}
			}
			told, sentOn := map[string]int{}, map[string]string{originCopyTakeover: "role " + role, originCopyHandover: "session " + previous}
			for _, letter := range sentTo(t, harness.client, sender) {
				path := tooLargeOn[letter.SourceEventID]
				told[path]++
				want := letterText{hides: []string{previous, successor}, role: true, received: true}
				if path == originCopyHandover {
					want = letterText{hides: []string{successor}, received: true}
					if !strings.Contains(letter.Payload, "Session "+previous+", or a session that replaced it, may have received the message.") {
						t.Errorf("the dead letter of the direct message does not say that %s, which the sender addressed, or its successor may have it:\n%s", previous, letter.Payload)
					}
				}
				requireOriginLetter(t, letter, sentOn[path], want)
			}
			if told[originCopyTakeover] != 1 || told[originCopyHandover] != 1 || len(told) != 2 {
				t.Errorf("the sender has the dead letters %v, want one for each of the two messages too large to copy", told)
			}
			requireCounts(t, harness.metrics, outcomeCounts{outcomeSeries(outcomeDeadLetter): 2})
			if passErr != nil {
				t.Errorf("the pass answered %v, want no error", passErr)
			}
		})
	}
}

// TestTheKeptWalkEndsACopyItCannotForwardAndTellsItsSender holds the kept walk over a copy whose forward
// does not fit: the walk ends that copy at once as it ends an expired one, telling whoever its sender's
// kind has to be told, and forwards the next copy. The end counts its dead letter and no expiry.
func TestTheKeptWalkEndsACopyItCannotForwardAndTellsItsSender(t *testing.T) {
	t.Parallel()
	const role, previous, holder, sender = "form-walk", "ses_form_walk_old", "ses_form_walk_new", "ses_form_walk_sender"
	for _, row := range []struct {
		name                                string
		from                                func(item *contracts.Envelope)
		late, letterFails, noForm, metadata bool
		letters, notices, unspoken          int
	}{
		{name: "from a session", from: func(item *contracts.Envelope) { item.SourceSession = sender }, letters: 1},
		{name: "from Dispatch", from: func(item *contracts.Envelope) {
			item.Source, item.ControllerDelivery = "dispatch", contracts.ControllerDeliveryDeliberate
			*item = item.ForBroker()
		}, notices: 1},
		{name: "from no session", from: func(*contracts.Envelope) {}, unspoken: 1},
		{name: "whose dead letter failed once", from: func(item *contracts.Envelope) { item.SourceSession = sender }, letterFails: true, letters: 1},
		{name: "whose metadata report failed once after a late copy", from: func(item *contracts.Envelope) { item.SourceSession = sender }, late: true, metadata: true, letterFails: true, letters: 1},
		{name: "behind a late frame that cannot be copied", from: func(item *contracts.Envelope) { item.SourceSession = sender }, late: true, letters: 1},
		{name: "first published on the role's subject", from: func(item *contracts.Envelope) { item.SourceSession = sender }, noForm: true, letters: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness := newListenerDeliveryHarness(t)
			ctx := testwait.Context(t)
			cfg := harness.config
			cfg.outcomes = newDeliveryOutcomes(harness.metrics)
			cfg.roleKeptExpiredUnaccounted = harness.metrics.NewCounter(hourExpiredUnaccounted, "test")
			release, held := cfg.roleKeepDrains.hold(ctx, role)
			if !held {
				t.Fatal("take the role's drain guard")
			}
			t.Cleanup(release)
			claimRoleFor(t, harness.registry, harness.sessions, holder, role, nil)
			origin := formSubject(t, "INFRA", previous)
			size := bus.MessageTooLargeError{Size: 2, MaxPayload: 1}
			var tooLarge error = &bus.OriginTooLargeError{MessageTooLargeError: size, Origin: origin}
			if row.noForm {
				origin, tooLarge = contracts.RoleTopicPrefix+role, &size
			}
			if row.metadata {
				tooLarge = &bus.KeptMetadataTooLargeError{MessageTooLargeError: size}
			}
			keep := func() string {
				item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "form-walk-"+id.New())
				row.from(&item)
				if _, err := cfg.keepPublish(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role), bus.ForwardKeep(origin, bus.Keep{})); err != nil {
					t.Fatalf("keep a copy on the role's lane: %v", err)
				}
				return item.EventID
			}
			refused, next := keep(), keep()
			forward, publish := cfg.forwardRole, cfg.keepPublish
			cfg.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
				if item.EventID != refused {
					return forward(ctx, subject, item, msgID, timeout, keep)
				}
				if !row.late {
					return nil, tooLarge
				}
				frame := item
				frame.KeptAt, frame.IssuedAt = nil, time.Now().Add(-2*lateFrameAge).UnixMilli()
				routed := keep
				routed.Since = time.Time{}
				if _, err := publish(ctx, subject, frame, msgID, routed); err != nil {
					return nil, err
				}
				return forward(ctx, subject, item, msgID, timeout, keep)
			}
			cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
				if item.EventID == refused {
					return bus.StoredAck{}, tooLarge
				}
				return publish(ctx, subject, item, msgID, keep)
			}
			notices := 0
			notify := cfg.publishExpiryNotice
			cfg.publishExpiryNotice = func(ctx context.Context, notice bus.KeptCopyExpiry) error {
				if notice.EventID != refused {
					t.Errorf("Dispatch is told of %s, want %s", notice.EventID, refused)
				}
				notices++
				return notify(ctx, notice)
			}
			letterFailed := false
			send := cfg.publishDeadLetter
			cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
				if row.letterFails && !letterFailed {
					letterFailed = true
					return context.DeadlineExceeded
				}
				return send(ctx, subject, item, msgID)
			}
			walk := func(after time.Duration) (roleKeepDrainResult, error) {
				lane := keptLane{role: role}
				head, err := readKeptLaneHead(ctx, harness.client, lane)
				if err != nil {
					t.Fatalf("read the role's kept lane: %v", err)
				}
				return walkKeptRole(ctx, cfg, lane, holder, liveRoleActEntry, head, func() time.Time { return time.Now().Add(after) }, reportsInline)
			}
			result, err := walk(0)
			if row.letterFails {
				if err == nil {
					t.Fatalf("the walk = %+v, want the failure of its dead letter", result)
				}
				result, err = walk(2 * bus.KeptRoleClaimWindow)
			}

			if err != nil || result.end != roleKeepLaneDrained {
				t.Errorf("the walk = %+v, %v; want the lane drained", result, err)
			}
			var forwarded []string
			for _, stored := range storedEnvelopes(t, harness.client, contracts.LegacyAgentSubject(holder)) {
				if stored.item.EventID != refused {
					forwarded = append(forwarded, stored.item.EventID)
				}
			}
			if !slices.Equal(forwarded, []string{next}) {
				t.Errorf("the walk forwarded %v behind the copy it cannot forward, want %s alone", forwarded, next)
			}
			letters := storedEnvelopes(t, harness.client, contracts.LegacyAgentSubject(sender))
			if len(letters) != row.letters {
				t.Fatalf("the sender has %d dead letters, want %d", len(letters), row.letters)
			}
			for _, letter := range letters {
				if letter.item.SourceEventID != refused || !strings.Contains(letter.item.PayloadSummary, ": it is too large for the message bus") ||
					strings.Contains(letter.item.PayloadSummary, "may have reached a holder") != row.late ||
					strings.Contains(letter.item.Payload, "may have reached a holder") != row.late {
					t.Errorf("the dead letter says %q and %q, want the size as the reason of %s, and an earlier forward named: %t",
						letter.item.PayloadSummary, letter.item.Payload, refused, row.late)
				}
				if strings.Contains(letter.item.Payload, "required kept-copy identity metadata") != row.metadata {
					t.Errorf("the retried report lost its size-refusal cause: %s", letter.item.Payload)
				}
			}
			if notices != row.notices {
				t.Errorf("Dispatch got %d expiry notices, want %d", notices, row.notices)
			}
			if got, _ := bodySeriesValue(string(harness.metrics.Text(hourExpiredUnaccounted)), hourExpiredUnaccounted); int(got) != row.unspoken {
				t.Errorf("%v copies ended telling no one, want %d", got, row.unspoken)
			}
			requireOriginCopiesEnded(t, harness, "ERROR", originCopyDrain, refused, 1)
			requireCounts(t, harness.metrics, outcomeCounts{outcomeSeries(outcomeDeadLetter): float64(row.letters), outcomeSeries(outcomeExpired): 0, expirySeries(expiryKeptHour): 0})
		})
	}
}

func requireOriginCopiesEnded(t *testing.T, harness listenerDeliveryHarness, level, path, eventID string, want int) {
	t.Helper()
	if got, _ := bodySeriesValue(string(harness.metrics.Text("envoy_origin_copies_too_large_total")), `envoy_origin_copies_too_large_total{path="`+path+`"}`); int(got) != want {
		t.Errorf("%s counts %v copies too large, want %d", path, got, want)
	}
	if lines := linesIn(harness.logs.String(), originCopyTooLargeLine, map[string]any{"level": level, "path": path, "event_id": eventID}); len(lines) != want {
		t.Errorf("%s logged %v, want %d %s lines naming %s", path, lines, want, level, eventID)
	}
}

// TestTheRelayEndsAFormsRoleMessageItCannotCopy holds the relay of a session that no longer holds a
// role over a role message on that session's form whose copy to the kept lane does not fit: the relay
// acknowledges it, logs and counts its end, and sends the session its next message. Its dead letter
// says that a session may have received the message, at this first delivery too: the delivery count
// starts at 1 again when the session registers again, so it cannot show that the session received nothing.
// The dead letter's line names the message's sequence and that delivery.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheRelayEndsAFormsRoleMessageItCannotCopy(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "relay-ends-a-form", time.Hour)
	const role, reader, holder, sender = "form-relay", "ses_form_relay_old", "ses_form_relay_new", "ses_form_relay_sender"
	url := testnats.URL(t)
	provisionOriginSizeNoticeStream(t, url)
	harness := newListenerDeliveryHarnessOn(t, relayRigClient(t, url, originSizeAdmissionOptions()...))
	enableOriginSizeNoticeAdmission(t, &harness.config, harness.client)
	rig := relayRigOver(t, newSessionConsumerRigOnHarness(t, harness, url, url, nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	met := countOutcomes(rig)
	rig.relays.cfg.outcomes = rig.deps.consumers.outcomes
	rig.relays.setOwned(endlessTerm())
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{relayCopy: func(string, uint64) error {
		return &bus.OriginTooLargeError{MessageTooLargeError: bus.MessageTooLargeError{Size: 2, MaxPayload: 1}, Origin: formSubject(t, "INFRA", reader)}
	}})
	standIn := startSessionStandIn(t, rig.url, reader, func(relayedFrame) []string { return []string{bus.RelayReplyDone} })
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
	rig.subscribe(t, consumerRegistration(reader, "epoch-1"))
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "form-relay-"+id.New())
	item.SourceSession = sender
	ack, err := rig.harness.client.JS().Publish(formSubject(t, "INFRA", reader), marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a role message on the session's form: %v", err)
	}
	marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(reader))
	if got := standIn.receive(t, 1)[0]; got.item.EventID != marker.EventID {
		t.Errorf("the session's first message is %s, want the one behind the message the relay ends, %s", got.item.EventID, marker.EventID)
	}
	awaitAcked(t, rig.consumers, reader, ack.Sequence)
	if kept := storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)); len(kept) != 0 {
		t.Errorf("the role's kept lane holds %+v, want nothing", kept)
	}
	requireOriginCopiesEnded(t, rig.harness, "WARN", originCopyRelay, item.EventID, 1)
	requireCounts(t, met, outcomeCounts{outcomeSeries(outcomeDeadLetter): 1})
	letters := sentTo(t, rig.harness.client, sender)
	if len(letters) != 1 || letters[0].SourceEventID != item.EventID {
		t.Fatalf("the sender has the dead letters %+v, want one of %s", letters, item.EventID)
	}
	requireOriginLetter(t, letters[0], "role "+role, letterText{hides: []string{reader, holder}, role: true, received: true})
	var ended []string
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.delivery" && entry["outcome"] == "dead_letter" {
			ended = append(ended, fmt.Sprintf("%v of %v %v at delivery %v", entry["stream_seq"], entry["recipient_kind"], entry["recipient"], entry["delivery_count"]))
		}
	}
	if want := []string{fmt.Sprintf("%d of role %s at delivery 1", ack.Sequence, role)}; !slices.Equal(ended, want) {
		t.Errorf("the dead letter's lines are %q, want %q", ended, want)
	}
}

// The end of a copy that is too large counts a dead letter each time the bus confirms one: none
// where the publish got no confirmation, and one more where the message comes back after a letter was
// stored, although the bus keeps that letter once.
func TestAnEndedCopyCountsEachDeadLetterTheBusConfirms(t *testing.T) {
	t.Parallel()
	const role, sender = "form-counted", "ses_form_counted_sender"
	harness := newListenerDeliveryHarness(t)
	ctx, cfg := testwait.Context(t), harness.config
	cfg.outcomes = newDeliveryOutcomes(harness.metrics)
	publish, unconfirmed := cfg.publishDeadLetter, true
	cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) error {
		if unconfirmed {
			return context.DeadlineExceeded
		}
		return publish(ctx, subject, item, msgID)
	}
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "form-counted-"+id.New())
	item.SourceSession = sender
	origin := formSubject(t, "INFRA", "ses_form_counted")
	ended := endedOriginCopy{path: originCopyRelay, role: role, origin: origin, sequence: 7, item: item,
		refusal: &bus.OriginTooLargeError{MessageTooLargeError: bus.MessageTooLargeError{Size: 2, MaxPayload: 1}, Origin: origin}}
	if err := ended.end(ctx, cfg); err == nil {
		t.Fatal("the end whose dead letter got no confirmation answered no error, want the message to come back")
	}
	requireCounts(t, harness.metrics, outcomeCounts{outcomeSeries(outcomeDeadLetter): 0})
	unconfirmed = false
	for confirmed := range 2 {
		if err := ended.end(ctx, cfg); err != nil {
			t.Fatalf("end the copy: %v", err)
		}
		requireCounts(t, harness.metrics, outcomeCounts{outcomeSeries(outcomeDeadLetter): float64(confirmed + 1)})
	}
	if letters := sentTo(t, harness.client, sender); len(letters) != 1 {
		t.Fatalf("the sender has the dead letters %+v, want the one that both ends named", letters)
	}
}
