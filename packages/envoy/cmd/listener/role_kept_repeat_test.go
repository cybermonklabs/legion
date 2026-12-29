package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnOldEventThatDispatchWroteReachesTheAgentOnce(t *testing.T) {
	t.Parallel()
	subject := contracts.LegacyAgentSubject(passHolder)
	type agent struct {
		rig   *passRig
		event contracts.Envelope
		read  func() *sessionStandIn
	}
	write := func(t *testing.T, a agent) (sequence uint64) {
		t.Helper()
		written := a.event
		written.DedupeKey = contracts.RoleForwardDedupeKey(a.event, passHolder)
		if err := a.rig.harness.client.PublishStoredAs(testwait.Context(t), subject, written, bus.KeyedMsgID(written, subject)); err != nil {
			t.Fatalf("write the event to the agent as Dispatch does: %v", err)
		}
		stored, err := a.rig.harness.client.LastStoredMessage(testwait.Context(t), subject)
		if err != nil {
			t.Fatalf("read the event that Dispatch wrote: %v", err)
		}
		return stored.Sequence
	}
	handOver := func(t *testing.T, a agent) {
		t.Helper()
		a.rig.send(t, passOf(t, passDispatch(), a.event)).require(t, "the event again, with no live holder", http.StatusAccepted)
		awaitKeptHandoversIdle(t, a.rig.deps.delivery, passRole)
	}
	for _, row := range []struct {
		name string
		run  func(t *testing.T, a agent) *sessionStandIn
	}{
		{"it read before the event was written", func(t *testing.T, a agent) *sessionStandIn {
			reader := a.read()
			a.rig.claimed(t, passHolder, passRole, "INFRA")
			write(t, a)
			a.rig.goesSilent()
			handOver(t, a)
			a.rig.comesBack(t)
			return reader
		}},
		{"it began to read after the event was written", func(t *testing.T, a agent) *sessionStandIn {
			first := write(t, a)
			reader, token := a.read(), a.rig.namedToken(passHolder, "INFRA")
			requireStatus(t, a.rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", registrationAfter(t, a.rig, passHolder, first)),
				http.StatusOK, "the registration of an agent that reads from after the event")
			requireStatus(t, a.rig.claimAs(t, token, passHolder, passRole), http.StatusOK, "the agent's claim")
			awaitKeptHandoversIdle(t, a.rig.deps.delivery, passRole)
			a.rig.goesSilent()
			handOver(t, a)
			a.rig.comesBack(t)
			return reader
		}},
		{"it read the event before it held the role", func(t *testing.T, a agent) *sessionStandIn {
			reader, token := a.read(), a.rig.namedToken(passHolder, "INFRA")
			requireStatus(t, a.rig.subscribe(t, token, passHolder), http.StatusOK, "the agent's registration")
			write(t, a)
			testwait.Eventually(t, "the agent's relay to copy the event to the role's lane", func() bool {
				return len(a.rig.keptCopies(t, passRole)) == 1
			})
			handOver(t, a)
			requireStatus(t, a.rig.claimAs(t, token, passHolder, passRole), http.StatusOK, "the agent's claim")
			return reader
		}},
		{"its reader was deleted and made anew after the event was written", func(t *testing.T, a agent) *sessionStandIn {
			a.rig.claimed(t, passHolder, passRole, "INFRA")
			write(t, a)
			a.rig.goesSilent()
			reader, named := bus.SessionConsumerName(passHolder)
			if !named {
				t.Fatalf("session %s has no reader's name", passHolder)
			}
			if err := a.rig.harness.client.JS().DeleteConsumer(bus.Stream, reader, natsgo.Context(testwait.Context(t))); err != nil {
				t.Fatalf("delete the agent's reader: %v", err)
			}
			handOver(t, a)
			seen := a.read()
			a.rig.comesBack(t)
			return seen
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := agent{rig: newPassRig(t), event: passEvent(passRole)}
			a.event.IssuedAt = time.Now().Add(-5 * time.Hour).UnixMilli()
			a.read = func() *sessionStandIn { return startSessionStandIn(t, a.rig.url, passHolder, answerDone) }
			reader := row.run(t, a)
			a.rig.awaitLaneDrained(t)
			marker, _ := a.rig.storeEvent(t, subject)
			var seen []string
			for frame := reader.receive(t, 1)[0]; frame.item.EventID != marker.EventID; frame = reader.receive(t, 1)[0] {
				seen = append(seen, frame.item.EventID)
			}
			if !slices.Equal(seen, []string{a.event.EventID}) {
				t.Fatalf("the agent was given the events %q, want %s once", seen, a.event.EventID)
			}
		})
	}
}

func TestAPublishersOwnMarkOfACallersKeyIsNotBelieved(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	requireStatus(t, rig.subscribe(t, rig.namedToken(passOther, "INFRA"), passOther), http.StatusOK, "the registration of an agent without the role")
	item := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message that names itself keyed")
	message := &natsgo.Msg{Subject: contracts.LegacyAgentSubject(passOther), Data: marshalListenerEnvelope(t, item),
		Header: natsgo.Header{bus.KeptKeyedHeader: {"true"}}}
	if _, err := rig.harness.client.JS().PublishMsg(message, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("publish the message with the mark: %v", err)
	}
	var kept []bus.StoredMessage
	testwait.Eventually(t, "the relay to copy the message to the role's lane", func() bool {
		var err error
		kept, err = readStored(testwait.Context(t), rig.harness.client, bus.KeptRoleSubject(passRole))
		return err == nil && len(kept) == 1
	})
	if kept[0].Keep.Keyed {
		t.Fatal("the role's lane marks the copy as kept under its caller's key, and only its publisher said so")
	}
}

func TestACopyThatAnOlderListenerKeptReachesTheHolder(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	item := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "kept with no mark")
	if _, err := keepRoleMessage(*rig.deps.delivery, passRole, item, bus.ForwardKeep(item.Topic, bus.Keep{})); err != nil {
		t.Fatalf("keep the message as an older listener does: %v", err)
	}
	rig.claimed(t, passHolder, passRole, "INFRA")
	rig.awaitLaneDrained(t)
	if got := rig.one(t, contracts.LegacyAgentSubject(passHolder)); got.EventID != item.EventID {
		t.Fatalf("the holder was sent %+v, want the kept message", got)
	}
	rig.send(t, passOf(t, passSession(passSender, "INFRA"), item)).require(t, "the message again", http.StatusOK)
}

func TestAKeptMessageUnderAnIDThatAnotherMessageTookReachesTheHolder(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	key := "own-key-" + id.New()
	taken := passEnvelope(passRole, "agent", passSender, key, "the first message")
	rig.send(t, passOf(t, passSession(passSender, "INFRA"), taken)).require(t, "the first message", http.StatusOK)
	rig.goesSilent()
	other := passEnvelope(passRole, "agent", passSender, key, "another message under the same id")
	kept := rig.send(t, passOf(t, passSession(passSender, "INFRA"), other)).require(t, "another message, for a silent holder", http.StatusAccepted)
	if kept.taken.PayloadSummary != other.PayloadSummary {
		t.Fatalf("the listener says it keeps %+v, want the message that was sent", kept.taken)
	}
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	rig.forgetsItsForwards(t)
	rig.comesBack(t)
	rig.awaitLaneDrained(t)
	var texts []string
	for _, item := range rig.forwards(t, passHolder) {
		texts = append(texts, item.PayloadSummary)
	}
	if !slices.Equal(texts, []string{taken.PayloadSummary, other.PayloadSummary}) {
		t.Fatalf("the holder was sent %q, want both messages", texts)
	}
}

func TestAKeptMessageWithDifferentMetadataReachesTheHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*contracts.Envelope)
	}{
		{"in_reply_to", func(item *contracts.Envelope) { item.InReplyTo = "another-event" }},
		{"supersedes", func(item *contracts.Envelope) { item.Supersedes = "another-event" }},
		{"urgency", func(item *contracts.Envelope) { item.Urgency = "low" }},
		{"expects_reply", func(item *contracts.Envelope) { item.ExpectsReply = contracts.ExpectsReplyRequired }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			taken := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "the same words")
			taken.InReplyTo, taken.Supersedes = "earlier-event", "older-event"
			taken.Urgency, taken.ExpectsReply = "high", contracts.ExpectsReplyOptional
			first := rig.send(t, passOf(t, passSession(passSender, "INFRA"), taken)).require(t, "the first message", http.StatusOK)
			rig.goesSilent()
			other := taken
			other.EventID = id.New()
			row.change(&other)
			kept := rig.send(t, passOf(t, passSession(passSender, "INFRA"), other)).require(t, "the metadata-only change", http.StatusAccepted)
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			cold := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, rig.url))
			claimRoleFor(t, cold.registry, cold.sessions, passHolder, passRole, nil)
			if err := drainKeptRole(testwait.Context(t), cold.config, passRole, time.Now); err != nil {
				t.Fatalf("drain from a second listener: %v", err)
			}
			forwards := rig.forwards(t, passHolder)
			if len(forwards) != 2 || forwards[0].EventID != first.taken.EventID || forwards[1].EventID != kept.taken.EventID {
				t.Fatalf("the holder's copies are %+v, want both the original %s and the changed %s", forwards, first.taken.EventID, kept.taken.EventID)
			}
			got := forwards[1]
			if got.InReplyTo != other.InReplyTo || got.Supersedes != other.Supersedes || got.Urgency != other.Urgency || got.ExpectsReply != other.ExpectsReply {
				t.Fatalf("the second forward's metadata is %+v, want %+v", got, other)
			}
			if head, err := readKeptLaneHead(testwait.Context(t), cold.client, keptLane{role: passRole}); err != nil || head.left {
				t.Fatalf("the second listener left the lane %+v (%v), want it drained after both deliveries", head, err)
			}
		})
	}
}

func TestAKeptMessageThatDoesNotFitUnderItsCallersKeyReachesTheHolder(t *testing.T) {
	t.Parallel()
	const role, holder = "long-key-role", "ses_long_key_holder"
	rig := newSizedRig(t)
	item := listenerCopy(role, sizedSender, "a message under a long key")
	item.DedupeKey = "own-key-" + strings.Repeat("k", 1000)
	kept := &natsgo.Msg{Header: natsgo.Header{natsgo.MsgIdHdr: {keptRoleMsgID(role, item)}, bus.KeptKeyedHeader: {"true"}}}
	item.Payload = "m"
	item.Payload = sizedPayload(sizedCap + 1 - len(marshalListenerEnvelope(t, item)) - bus.MessageBytes(kept))
	if _, err := keepRoleMessage(rig.cfg, role, item, bus.Keep{Keyed: true}); err != nil {
		t.Fatalf("keep a message that just fits: %v", err)
	}
	if stored := rawCopy(t, rig.harness.client, bus.KeptRoleSubject(role), item.EventID); stored.Header.Get(bus.KeptKeyedHeader) != "true" {
		t.Fatalf("the kept copy has the headers %v, want the mark of its caller's key", stored.Header)
	}
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
	sleeps := clocktest.New(time.Now())
	cfg := rig.cfg
	cfg.clock = clocktest.TimeoutsAtGiveUp(t, sleeps)
	ended := startDrain(testwait.Context(t), cfg, role, time.Now)
	if _, end := endedOrAsleep(t, sleeps, ended); end.paused || end.err != nil {
		t.Fatalf("the drain ended (%v), or waits to forward the copy again (%t): %s", end.err, end.paused, rig.harness.logs.String())
	}
	subject := contracts.LegacyAgentSubject(holder)
	if forwarded := rawCopy(t, rig.harness.client, subject, item.EventID); forwarded.Header.Get(natsgo.MsgIdHdr) != bus.ForwardMsgID(item.EventID, subject) {
		t.Fatalf("the forward has the id %.80s, want the one of its event", forwarded.Header.Get(natsgo.MsgIdHdr))
	}
}

func TestAKeptMessageAtTheSizeLimitIsNotLostWhenRetried(t *testing.T) {
	t.Parallel()
	role := "sized-repeat-" + strings.Repeat("r", 180)
	client, url := recordSizeBus(t, 0, answeredRequests(t), answeredPublishes(t))
	limit := int(client.Conn.MaxPayload())
	sessionClock := clocktest.New(time.Now())
	open := func(client *bus.Client) *sizedRig {
		harness := newListenerDeliveryHarnessAt(t, client, sessionClock.Now, nil)
		harness.config.known = openKnownSessionsOn(t, client.Conn, sessionClock.Now)
		return &sizedRig{harness: harness, cfg: harness.config, writer: client}
	}
	publish := func(deps *listenerDeps, item contracts.Envelope, what string, status int) passedAs {
		t.Helper()
		recorder, _ := publishThrough(deps, routedBody(t, item, nil))
		return readRouted(t, recorder).require(t, what, status)
	}
	payloadOf := func(raw *natsgo.RawStreamMsg, want string) {
		t.Helper()
		var item contracts.Envelope
		if err := json.Unmarshal(raw.Data, &item); err != nil || item.Payload != want {
			t.Fatalf("the stored payload has %d bytes (%v), want the full %d-byte payload", len(item.Payload), err, len(want))
		}
	}
	key := func() string { return "own-key-" + strings.Repeat("k", limit/64) + id.New() }
	rig := open(client)
	deps := rig.harness.publishDeps(t)
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, sizedHolder, role, nil)
	sessionClock.Advance(session.LiveWindow + time.Second)

	calibration := passEnvelope(role, "agent", sizedSender, key(), "a whole kept message")
	calibration.Payload = "m"
	first := publish(deps, calibration, "the calibration for a silent holder", http.StatusAccepted)
	lane := bus.KeptRoleSubject(role)
	raw := rawCopy(t, client, lane, first.taken.EventID)
	if raw.Header.Get(bus.KeptKeyedHeader) != "true" || raw.Header.Get(originWire) != calibration.Topic {
		t.Fatalf("the calibration has headers %v, want its keyed mark and origin", raw.Header)
	}
	header := maps.Clone(raw.Header)
	header.Del(bus.KeptKeyedHeader)
	header.Del(originWire)
	room := limit - storedBytes(header, raw.Data) + len(calibration.Payload)
	if room <= 0 {
		t.Fatalf("the server's %d-byte limit leaves no payload room", limit)
	}
	item := calibration
	item.DedupeKey, item.Payload = key(), sizedPayload(room)
	kept := publish(deps, item, "the full message for the silent holder", http.StatusAccepted)
	raw = rawCopy(t, client, lane, kept.taken.EventID)
	payloadOf(raw, item.Payload)
	if size := storedBytes(raw.Header, raw.Data); size != limit {
		t.Fatalf("the kept frame occupies %d bytes, want the server's %d-byte limit", size, limit)
	}
	if raw.Header.Get(bus.KeptKeyedHeader) != "" {
		t.Fatalf("the kept frame carries its keyed mark, want the size-limited frame without it")
	}
	if got, want := raw.Header.Get(natsgo.MsgIdHdr), keptRoleMsgID(role, kept.taken.Envelope); got != want {
		t.Fatalf("the kept frame has id %q, want the existing storage id %q", got, want)
	}
	subject := contracts.LegacyAgentSubject(sizedHolder)
	forward := kept.taken.Envelope
	forward.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
	forward.HolderEpoch = envelopeHolderEpoch(epochLeaderClaim(t, rig.harness.registry, role).HolderEpoch())
	if err := client.RelayFrameTooLarge(subject, forward, bus.KeyedMsgID(forward, subject), bus.ForwardKeep(item.Topic, bus.Keep{})); err != nil {
		t.Fatalf("the message does not fit as a live keyed forward: %v", err)
	}
	following := passEnvelope(role, "agent", sizedSender, key(), "the message behind the full frame")
	following.Payload = "the following payload"
	next := publish(deps, following, "the following message for the silent holder", http.StatusAccepted)
	nextRaw := rawCopy(t, client, lane, next.taken.EventID)
	awaitKeptHandoversIdle(t, deps.delivery, role)
	client.Close()

	cold := open(setupPublishTestClientOn(t, url))
	claimRoleFor(t, cold.harness.registry, cold.harness.sessions, sizedHolder, role, nil)
	if err := drainKeptRole(testwait.Context(t), cold.cfg, role, time.Now); err != nil {
		t.Fatalf("the cold listener's drain: %v", err)
	}
	payloadOf(rawCopy(t, cold.harness.client, subject, kept.taken.EventID), item.Payload)
	payloadOf(rawCopy(t, cold.harness.client, subject, next.taken.EventID), following.Payload)
	cursor, err := cold.harness.client.ReadKeptRoleCursor(testwait.Context(t), role)
	if err != nil || cursor.Cursor.Kept < nextRaw.Sequence {
		t.Fatalf("the drained cursor is %+v (%v), want it past the following message at %d", cursor.Cursor, err, nextRaw.Sequence)
	}
	cold.harness.client.Close()

	restarted := open(setupPublishTestClientOn(t, url))
	publish(restarted.harness.publishDeps(t), item, "the same-holder retry after restart", http.StatusOK)
	copies := 0
	for _, held := range storedEnvelopes(t, restarted.harness.client, subject) {
		if strings.TrimPrefix(held.item.DedupeKey, roleForwardDedupePrefix) != item.DedupeKey {
			continue
		}
		copies++
		if held.item.Payload != item.Payload || held.item.PayloadSummary != item.PayloadSummary {
			t.Errorf("a forward has %d payload bytes and summary %q, want the full %d bytes and %q",
				len(held.item.Payload), held.item.PayloadSummary, len(item.Payload), item.PayloadSummary)
		}
	}
	if copies == 0 {
		t.Error("the same-holder retry left no full forward of the kept message")
	}
}
