package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAnOldEventThatDispatchWroteReachesTheAgentOnce(t *testing.T) {
	t.Parallel()
	testAnOldEventThatDispatchWroteReachesTheAgentOnce(t, contracts.ControllerDeliveryDeliberate)
}

func TestAnOldRoutineEventThatDispatchWroteReachesTheAgentOnce(t *testing.T) {
	t.Parallel()
	testAnOldEventThatDispatchWroteReachesTheAgentOnce(t, contracts.ControllerDeliveryRoutine)
}

func testAnOldEventThatDispatchWroteReachesTheAgentOnce(t *testing.T, class string) {
	subject := contracts.LegacyAgentSubject(passHolder)
	type agent struct {
		rig        *passRig
		event      contracts.Envelope
		storedOn   string
		read       func() *sessionStandIn
		laterEpoch bool
	}
	write := func(t *testing.T, a agent) (sequence uint64) {
		t.Helper()
		written := a.event
		written.DedupeKey = contracts.RoleForwardDedupeKey(a.event, passHolder)
		if err := a.rig.publishCopy(testwait.Context(t), passHolder, a.storedOn, written, bus.KeyedMsgID(written, subject)); err != nil {
			t.Fatalf("write the event to the agent as Dispatch does: %v", err)
		}
		stored, err := a.rig.harness.client.LastStoredMessage(testwait.Context(t), a.storedOn)
		if err != nil {
			t.Fatalf("read the event that Dispatch wrote: %v", err)
		}
		if a.laterEpoch {
			a.rig.advanceDeliveryEpoch(t, passHolder)
		}
		return stored.Sequence
	}
	handOver := func(t *testing.T, a agent) {
		t.Helper()
		a.rig.send(t, passOf(t, passDispatch(), a.event)).require(t, "the event again, with no live holder", http.StatusAccepted)
		awaitKeptHandoversIdle(t, a.rig.deps.delivery, passRole)
	}
	type place struct {
		name, subject string
		laterEpoch    bool
	}
	places := []place{
		{"on the agent's subject", subject, false},
		{"on Dispatch's form for the agent", formSubject(t, formProject, passHolder), false},
	}
	if class == contracts.ControllerDeliveryRoutine {
		places = append(places, place{"on Dispatch's form for the agent, in an earlier delivery epoch", formSubject(t, formProject, passHolder), true})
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
			var early contracts.Envelope
			if a.laterEpoch {
				early, _ = a.rig.storeEvent(t, subject)
			}
			a.rig.comesBack(t)
			if a.laterEpoch {
				seen.noneBefore(t, early)
				testwait.WithinPolling(t, 10*time.Second, 50*time.Millisecond, "the copy the new reader parked for its holder to be forwarded without a sweep", func() bool {
					return slices.ContainsFunc(a.rig.forwards(t, passHolder), func(forwarded contracts.Envelope) bool {
						return forwarded.EventID == a.event.EventID
					})
				})
				awaitKeptHandoversIdle(t, a.rig.deps.delivery, passRole)
			}
			return seen
		}},
	} {
		for _, place := range places {
			t.Run(row.name+", "+place.name, func(t *testing.T) {
				t.Parallel()
				a := agent{rig: newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{deliveryGate: place.laterEpoch}), event: passEvent(passRole), storedOn: place.subject, laterEpoch: place.laterEpoch}
				a.event.IssuedAt, a.event.ControllerDelivery = time.Now().Add(-5*time.Hour).UnixMilli(), class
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
}

func TestARoutineForwardThatNATSNamesAsStoredWhereTheCopyIsGoneIsParked(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	subject := contracts.LegacyAgentSubject(passHolder)
	event := passEvent(passRole)
	event.IssuedAt, event.ControllerDelivery = time.Now().Add(-5*time.Hour).UnixMilli(), contracts.ControllerDeliveryRoutine
	written := event
	written.DedupeKey = contracts.RoleForwardDedupeKey(event, passHolder)
	form := formSubject(t, formProject, passHolder)
	if err := rig.publishCopy(testwait.Context(t), passHolder, form, written, bus.KeyedMsgID(written, subject)); err != nil {
		t.Fatalf("write the event to the agent as Dispatch does: %v", err)
	}
	stored, err := rig.harness.client.LastStoredMessage(testwait.Context(t), form)
	if err != nil {
		t.Fatalf("read the event that Dispatch wrote: %v", err)
	}
	if err := rig.harness.client.JS().DeleteMsg(bus.Stream, stored.Sequence, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the event that Dispatch wrote: %v", err)
	}
	reader, token := startSessionStandIn(t, rig.url, passHolder, answerDone), rig.namedToken(passHolder, "INFRA")
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/interests/subscribe", registrationAfter(t, rig, passHolder, stored.Sequence)),
		http.StatusOK, "the registration of an agent that reads from after the event")
	requireStatus(t, rig.claimAs(t, token, passHolder, passRole), http.StatusOK, "the agent's claim")
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	rig.goesSilent()
	rig.send(t, passOf(t, passDispatch(), event)).require(t, "the event again, with no live holder", http.StatusAccepted)
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	var refused, elsewhere, calls atomic.Int32
	var answered sync.Map
	delivery := *rig.deps.delivery
	publish := delivery.publishAutomaticEnvelope
	delivery.publishAutomatic = func(ctx context.Context, session, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
		ack, err := publish(ctx, session, subject, item, msgID, keep)
		answered.Store(calls.Add(1), fmt.Sprint(err))
		// The stream takes no atomic batches. It names the forward's message ID as stored, and the
		// copy under it is another write's (bus.StoredByAnotherWrite) or gone (no message found).
		if bus.StoredByAnotherWrite(err) || errors.Is(err, natsgo.ErrMsgNotFound) {
			refused.Add(1)
		}
		var other *bus.StoredOnAnotherSubjectError
		if errors.As(err, &other) {
			elsewhere.Add(1)
		}
		return ack, err
	}
	rig.deps.delivery = &delivery
	rig.comesBack(t)
	rig.awaitLaneDrained(t)
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	if refused.Load() == 0 || elsewhere.Load() != 0 {
		var answers []string
		answered.Range(func(_, answer any) bool {
			answers = append(answers, answer.(string))
			return true
		})
		t.Fatalf("the forward was refused as a duplicate %d times, %d of them naming a copy on another subject, in %d publishes that answered %q; want a refusal that names no copy",
			refused.Load(), elsewhere.Load(), calls.Load(), answers)
	}
	var parked []string
	for _, copy := range rig.copies(t, bus.KeptRoleOrdinarySubject(passRole)) {
		parked = append(parked, copy.EventID)
	}
	if !slices.Equal(parked, []string{event.EventID}) {
		t.Fatalf("the role's lane of parked routine copies holds the events %q, want %s once", parked, event.EventID)
	}
	for _, forwarded := range rig.forwards(t, passHolder) {
		if forwarded.EventID == event.EventID {
			t.Fatalf("the agent's subject holds a forward of %s, want it parked", event.EventID)
		}
	}
	marker, _ := rig.storeEvent(t, subject)
	if frame := reader.receive(t, 1)[0]; frame.item.EventID != marker.EventID {
		t.Fatalf("the agent was given %s before the marker %s, want nothing of the parked event", frame.item.EventID, marker.EventID)
	}
}

func TestAPublishersOwnMarkOfACallersKeyIsNotBelieved(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testAPublishersOwnMarkOfACallersKeyIsNotBelieved)
}

func testAPublishersOwnMarkOfACallersKeyIsNotBelieved(t *testing.T, options ...bus.ConnectOption) {
	rig := newPassRig(t, options...)
	requireStatus(t, rig.subscribe(t, rig.namedToken(passOther, "INFRA"), passOther), http.StatusOK, "the registration of an agent without the role")
	item := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message that names itself keyed")
	message := &natsgo.Msg{Subject: contracts.LegacyAgentSubject(passOther), Data: marshalListenerEnvelope(t, item),
		Header: natsgo.Header{bus.KeptKeyedHeader: {"true"}}}
	if _, err := rig.harness.client.JS().PublishMsg(message, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("publish the message with the mark: %v", err)
	}
	var kept []bus.StoredMessage
	testwait.Eventually(t, "the relay to copy the message to the role's lane", func() bool {
		ctx, cancel := context.WithTimeout(testwait.Context(t), 3*time.Second)
		defer cancel()
		var err error
		kept, err = readStored(ctx, rig.harness.client, bus.KeptRoleSubject(passRole))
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

type messageChange struct {
	name   string
	change func(*contracts.Envelope)
}

func metadataChanges() []messageChange {
	return []messageChange{
		{"in_reply_to", func(item *contracts.Envelope) { item.InReplyTo = "another-event" }},
		{"supersedes", func(item *contracts.Envelope) { item.Supersedes = "another-event" }},
		{"urgency", func(item *contracts.Envelope) { item.Urgency = "low" }},
		{"expects_reply", func(item *contracts.Envelope) { item.ExpectsReply = contracts.ExpectsReplyRequired }},
	}
}

func messageUnderItsOwnKey() contracts.Envelope {
	item := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "the same words")
	item.InReplyTo, item.Supersedes = "earlier-event", "older-event"
	item.Urgency, item.ExpectsReply = "high", contracts.ExpectsReplyOptional
	return item
}

func requireWordsAndMetadata(t *testing.T, got, want contracts.Envelope) {
	t.Helper()
	if got.PayloadSummary != want.PayloadSummary || got.InReplyTo != want.InReplyTo || got.Supersedes != want.Supersedes ||
		got.Urgency != want.Urgency || got.ExpectsReply != want.ExpectsReply {
		t.Fatalf("the forward's words and metadata are %+v, want %+v", got, want)
	}
}

func TestAKeptMessageWithDifferentMetadataReachesTheHolder(t *testing.T) {
	t.Parallel()
	for _, row := range metadataChanges() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			taken := messageUnderItsOwnKey()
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
			requireWordsAndMetadata(t, forwards[1], other)
			if head, err := readKeptLaneHead(testwait.Context(t), cold.client, keptLane{role: passRole}); err != nil || head.left {
				t.Fatalf("the second listener left the lane %+v (%v), want it drained after both deliveries", head, err)
			}
		})
	}
}

func TestAKeptMessageUnderAKeyThatItsListenerForwardedReachesTheHolderUnlessItIsARepeat(t *testing.T) {
	t.Parallel()
	rows := append([]messageChange{
		{name: "unchanged"},
		{"payload_summary", func(item *contracts.Envelope) { item.PayloadSummary = "other words" }},
	}, metadataChanges()...)
	for _, first := range []struct {
		name                  string
		kept, lane, forwarded bool
	}{
		{"first_sent_live", false, false, false},
		{"first_kept", true, false, false},
		{"first_published_to_the_role", false, true, false},
		{"first_forwarded_by_another_listener", false, true, true},
	} {
		t.Run(first.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			send := func(item *contracts.Envelope, what string, status int) {
				t.Helper()
				item.EventID = rig.send(t, passOf(t, passSession(passSender, "INFRA"), *item)).require(t, what, status).taken.EventID
			}
			handOver := func() {
				t.Helper()
				awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
				rig.comesBack(t)
				rig.awaitLaneDrained(t)
			}
			status := http.StatusOK
			if first.kept {
				rig.goesSilent()
				status = http.StatusAccepted
			}
			var lanes []listenerDeliveryHandlerConfig
			if first.forwarded {
				lanes = append(lanes, newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, rig.url)).config)
			}
			if first.lane {
				delivery := wireRoleForwarder(rig.harness.config)
				rig.deps.delivery = &delivery
				lanes = append(lanes, delivery)
			}
			wanted := make([][]contracts.Envelope, len(rows))
			for i := range rows {
				item := messageUnderItsOwnKey()
				if first.lane {
					for _, lane := range lanes {
						coreNATSDeliveryHandler(lane)(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
						lane.roleForwards.settled(t)
						if got := len(rig.forwards(t, passHolder)); got != i+1 {
							t.Fatalf("UNKNOWN: the holder has %d messages after the listeners passed on %d, want each once", got, i+1)
						}
					}
				} else {
					send(&item, "the first message under a key", status)
				}
				wanted[i] = []contracts.Envelope{item}
			}
			if first.kept {
				handOver()
			}
			delivery := rig.deps.delivery
			for _, want := range wanted {
				key := bus.MsgIDKey(want[0])
				if !ledgerDelivered(t, *delivery, key.String(), passHolder) {
					t.Fatalf("UNKNOWN: the listener does not remember its forward under %s, so its next drain meets no warm cache", key)
				}
			}
			rig.goesSilent()
			for i, row := range rows {
				again := wanted[i][0]
				again.EventID = id.New()
				if row.change != nil {
					row.change(&again)
				}
				send(&again, "the next message under the key, for a silent holder", http.StatusAccepted)
				if row.change != nil {
					wanted[i] = append(wanted[i], again)
				}
			}
			handOver()
			forwards := rig.forwards(t, passHolder)
			for i, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					want := wanted[i]
					got := underKey(forwards, want[0].DedupeKey)
					requireInOrder(t, "the holder, under the key,", got, want...)
					requireWordsAndMetadata(t, got[len(got)-1], want[len(want)-1])
				})
			}
		})
	}
}

func TestAKeptRepeatOfAMessageAnotherPodOfTheMachineForwardedReachesTheHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	machine := "machine-" + id.New()
	podA := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, rig.url)).config
	podA.ledger = testDeliveryLedger(t, podA.client.Conn, machine, "boot-pod-a")
	podA = wireTestRoleForwarder(t, podA)
	podB := rig.harness.config
	podB.ledger = testDeliveryLedger(t, rig.harness.client.Conn, machine, "boot-pod-b")
	podB = wireTestRoleForwarder(t, podB)
	rig.deps.delivery = &podB
	first := messageUnderItsOwnKey()
	coreNATSDeliveryHandler(podA)(&natsgo.Msg{Subject: first.Topic, Data: marshalListenerEnvelope(t, first)})
	podA.roleForwards.settled(t)
	if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 || !ledgerDelivered(t, podB, bus.MsgIDKey(first).String(), passHolder) {
		t.Fatalf("UNKNOWN: pod A's forward left the holder %d copies under the key and pod B no delivered record, want one copy and the record: %+v", len(got), got)
	}
	rig.goesSilent()
	again := first
	again.EventID = id.New()
	rig.send(t, passOf(t, passSession(passSender, "INFRA"), again)).require(t, "the repeat for a silent holder", http.StatusAccepted)
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	rig.comesBack(t)
	rig.awaitLaneDrained(t)
	if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 {
		t.Fatalf("pod B's drain of the unchanged repeat left the holder %d copies under the key, want pod A's one: %+v", len(got), got)
	}
}

type stopsAtDeliveredBucket struct {
	natsgo.KeyValue
	before  bool
	stopped atomic.Bool
}

func (b *stopsAtDeliveredBucket) write(value []byte, write func() (uint64, error)) (uint64, error) {
	var record struct{ State string }
	delivered := json.Unmarshal(value, &record) == nil && record.State == "delivered"
	if b.stopped.Load() || b.before && delivered {
		b.stopped.Store(true)
		return 0, errors.New("the pod stopped at its delivered record")
	}
	revision, err := write()
	b.stopped.Store(err == nil && delivered)
	return revision, err
}

func (b *stopsAtDeliveredBucket) Create(key string, value []byte) (uint64, error) {
	return b.write(value, func() (uint64, error) { return b.KeyValue.Create(key, value) })
}

func (b *stopsAtDeliveredBucket) Put(key string, value []byte) (uint64, error) {
	return b.write(value, func() (uint64, error) { return b.KeyValue.Put(key, value) })
}

func (b *stopsAtDeliveredBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	return b.write(value, func() (uint64, error) { return b.KeyValue.Update(key, value, last) })
}

func TestAKeptRepeatOfAMessageWhosePodStoppedAtItsDeliveredRecordReachesTheHolderOnce(t *testing.T) {
	t.Parallel()
	keptRepeatAfterAPodStopped(t, false)
}

func TestAKeptRepeatOfAMessageWhosePodStoppedBeforeItsDeliveredRecordReachesTheHolderOnce(t *testing.T) {
	t.Parallel()
	keptRepeatAfterAPodStopped(t, true)
}

func stopsAtItsDeliveredRecord(t *testing.T, pod listenerDeliveryHandlerConfig, machine string, before bool) (listenerDeliveryHandlerConfig, *stopsAtDeliveredBucket) {
	t.Helper()
	state, err := openListenerState(t.Context(), pod.client.Conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	stopping := &stopsAtDeliveredBucket{KeyValue: state.Legacy(), before: before}
	bucket := bus.NewKeyValue(stopping, state.WatchHandle(), state.Streams())
	pod.ledger = dedupe.NewKV(func() bus.KeyValue { return bucket }, dedupe.KVConfig{Durable: bus.ListenerDurable(machine), Boot: "boot-pod-a", TakeoverAfter: testLedgerTakeoverAfter})
	return wireTestRoleForwarder(t, pod), stopping
}

func podBOf(t *testing.T, rig *passRig, machine string) listenerDeliveryHandlerConfig {
	t.Helper()
	pod := rig.harness.config
	pod.ledger = testDeliveryLedger(t, rig.harness.client.Conn, machine, "boot-pod-b")
	return wireTestRoleForwarder(t, pod)
}

func keptRepeatAfterAPodStopped(t *testing.T, before bool) {
	rig := newPassRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	machine := "machine-" + id.New()
	podA, stopping := stopsAtItsDeliveredRecord(t, newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, rig.url)).config, machine, before)
	podB := podBOf(t, rig, machine)
	rig.deps.delivery = &podB
	first := messageUnderItsOwnKey()
	coreNATSDeliveryHandler(podA)(&natsgo.Msg{Subject: first.Topic, Data: marshalListenerEnvelope(t, first)})
	podA.roleForwards.settled(t)
	read := ledgerDelivered
	if before {
		read = ledgerAttempted
	}
	if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 || !stopping.stopped.Load() || !read(t, podB, bus.MsgIDKey(first).String(), passHolder) {
		t.Fatalf("UNKNOWN: pod A's forward left the holder %d copies under the key (stopped: %t, before its delivered record: %t), want one copy and pod B to read pod A's record", len(got), stopping.stopped.Load(), before)
	}
	rig.goesSilent()
	again := first
	again.EventID = id.New()
	rig.send(t, passOf(t, passSession(passSender, "INFRA"), again)).require(t, "the repeat for a silent holder", http.StatusAccepted)
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	rig.comesBack(t)
	rig.awaitLaneDrained(t)
	if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 {
		t.Fatalf("DUPLICATE: pod B's drain of the unchanged repeat left the holder %d copies under the key after pod A stopped (before its delivered record: %t), want pod A's one: %+v", len(got), before, got)
	}
}

func TestAKeptRepeatOfACopyWhoseDrainingPodStoppedAtItsDeliveredRecordReachesTheHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	machine := "machine-" + id.New()
	podA, stopping := stopsAtItsDeliveredRecord(t, rig.harness.config, machine, false)
	podB := podBOf(t, rig, machine)
	rig.deps.delivery = &podA
	first := messageUnderItsOwnKey()
	if _, err := keepRoleMessage(podA, passRole, first, bus.ForwardKeep(first.Topic, bus.Keep{})); err != nil {
		t.Fatalf("keep the message as an older listener does: %v", err)
	}
	rig.claimed(t, passHolder, passRole, "INFRA")
	rig.awaitLaneDrained(t)
	awaitKeptHandoversIdle(t, &podA, passRole)
	if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 || !stopping.stopped.Load() || !ledgerDelivered(t, podB, bus.MsgIDKey(first).String(), passHolder) {
		t.Fatalf("UNKNOWN: pod A's drain left the holder %d copies under the key (stopped at its delivered record: %t), want one copy and pod B to read the record", len(got), stopping.stopped.Load())
	}
	rig.deps.delivery = &podB
	rig.goesSilent()
	again := first
	again.EventID = id.New()
	rig.send(t, passOf(t, passSession(passSender, "INFRA"), again)).require(t, "the repeat for a silent holder", http.StatusAccepted)
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	rig.comesBack(t)
	rig.awaitLaneDrained(t)
	if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 {
		t.Fatalf("DUPLICATE: pod B's drain of the unchanged repeat left the holder %d copies under the key after pod A's drain stopped at its delivered record, want pod A's one: %+v", len(got), got)
	}
}

func TestAKeptRepeatOfAPublishWhosePodStoppedAtItsDeliveredRecordReachesTheHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	machine := "machine-" + id.New()
	podA, stopping := stopsAtItsDeliveredRecord(t, rig.harness.config, machine, false)
	podB := podBOf(t, rig, machine)
	rig.deps.delivery = &podA
	rig.claimed(t, passHolder, passRole, "INFRA")
	first := messageUnderItsOwnKey()
	rig.send(t, passOf(t, passSession(passSender, "INFRA"), first)).require(t, "the first message", http.StatusOK)
	if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 || !stopping.stopped.Load() || !ledgerDelivered(t, podB, bus.MsgIDKey(first).String(), passHolder) {
		t.Fatalf("UNKNOWN: pod A's publish left the holder %d copies under the key (stopped at its delivered record: %t), want one copy and pod B to read the record", len(got), stopping.stopped.Load())
	}
	rig.deps.delivery = &podB
	rig.goesSilent()
	again := first
	again.EventID = id.New()
	if _, err := keepRoleMessage(podB, passRole, again, bus.ForwardKeep(again.Topic, bus.Keep{})); err != nil {
		t.Fatalf("keep the repeat as an older listener does: %v", err)
	}
	rig.comesBack(t)
	rig.awaitLaneDrained(t)
	if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 {
		t.Fatalf("DUPLICATE: pod B's drain of the unchanged repeat left the holder %d copies under the key after pod A's publish stopped at its delivered record, want pod A's one: %+v", len(got), got)
	}
}

func podAheadOf(t *testing.T, pod listenerDeliveryHandlerConfig, machine, boot string) listenerDeliveryHandlerConfig {
	t.Helper()
	pod.ledger = testDeliveryLedgerOn(t, pod.client.Conn, machine, boot, func() time.Time { return time.Now().Add(time.Minute) })
	return wireTestRoleForwarder(t, pod)
}

func attemptRecorded(t *testing.T, rig *passRig, machine string, item contracts.Envelope) bool {
	t.Helper()
	reader := listenerDeliveryHandlerConfig{ledger: testDeliveryLedger(t, rig.harness.client.Conn, machine, "boot-reader")}
	return ledgerAttempted(t, reader, bus.MsgIDKey(item).String(), passHolder)
}

func liveRepeat(t *testing.T, pod listenerDeliveryHandlerConfig, item contracts.Envelope) {
	t.Helper()
	item.EventID = id.New()
	coreNATSDeliveryHandler(pod)(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
	pod.roleForwards.settled(t)
}

func TestALiveRepeatOfAMessageWhosePodStoppedBeforeItsDeliveredRecordReachesTheHolderOnce(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	machine := "machine-" + id.New()
	podA, stopping := stopsAtItsDeliveredRecord(t, newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, rig.url)).config, machine, true)
	podB := podAheadOf(t, rig.harness.config, machine, "boot-pod-b")
	first := messageUnderItsOwnKey()
	coreNATSDeliveryHandler(podA)(&natsgo.Msg{Subject: first.Topic, Data: marshalListenerEnvelope(t, first)})
	podA.roleForwards.settled(t)
	if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 || !stopping.stopped.Load() || !attemptRecorded(t, rig, machine, first) {
		t.Fatalf("UNKNOWN: pod A's forward left the holder %d copies under the key (stopped before its delivered record: %t), want one copy and pod A's attempted record", len(got), stopping.stopped.Load())
	}
	liveRepeat(t, podB, first)
	if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 || got[0].EventID != first.EventID {
		t.Fatalf("DUPLICATE: pod B's live lane left the holder %d copies under the key after pod A stopped before its delivered record, want pod A's one: %+v", len(got), got)
	}
}

func TestARepeatOfACopyWhoseDrainingPodStoppedBeforeItsDeliveredRecordReachesTheHolderOnce(t *testing.T) {
	t.Parallel()
	for name, live := range map[string]bool{"live": true, "kept": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			machine := "machine-" + id.New()
			podA, stopping := stopsAtItsDeliveredRecord(t, rig.harness.config, machine, true)
			podB := podAheadOf(t, rig.harness.config, machine, "boot-pod-b")
			rig.deps.delivery = &podA
			first := messageUnderItsOwnKey()
			if _, err := keepRoleMessage(podA, passRole, first, bus.ForwardKeep(first.Topic, bus.Keep{})); err != nil {
				t.Fatalf("keep the message as an older listener does: %v", err)
			}
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.awaitLaneDrained(t)
			awaitKeptHandoversIdle(t, &podA, passRole)
			if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 || !stopping.stopped.Load() || !attemptRecorded(t, rig, machine, first) {
				t.Fatalf("UNKNOWN: pod A's drain left the holder %d copies under the key (stopped before its delivered record: %t), want one copy and pod A's attempted record", len(got), stopping.stopped.Load())
			}
			rig.deps.delivery = &podB
			if live {
				liveRepeat(t, podB, first)
			} else {
				rig.goesSilent()
				again := first
				again.EventID = id.New()
				rig.send(t, passOf(t, passSession(passSender, "INFRA"), again)).require(t, "the repeat for a silent holder", http.StatusAccepted)
				awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
				rig.comesBack(t)
				rig.awaitLaneDrained(t)
			}
			if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 || got[0].EventID != first.EventID {
				t.Fatalf("DUPLICATE: pod B left the holder %d copies under the key after pod A's drain stopped before its delivered record, want pod A's one: %+v", len(got), got)
			}
		})
	}
}

func TestARepeatAfterATakeOverWhoseForwardFailedReachesTheHolderOnce(t *testing.T) {
	t.Parallel()
	for name, stored := range map[string]bool{"pod A stored its forward": true, "pod A stored nothing": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			machine := "machine-" + id.New()
			first := messageUnderItsOwnKey()
			if stored {
				podA, stopping := stopsAtItsDeliveredRecord(t, newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, rig.url)).config, machine, true)
				coreNATSDeliveryHandler(podA)(&natsgo.Msg{Subject: first.Topic, Data: marshalListenerEnvelope(t, first)})
				podA.roleForwards.settled(t)
				if !stopping.stopped.Load() {
					t.Fatal("UNKNOWN: pod A did not stop before its delivered record")
				}
			} else {
				podA := testDeliveryLedger(t, rig.harness.client.Conn, machine, "boot-pod-a")
				if attempt, err := podA.Attempt(bus.MsgIDKey(first).String(), passHolder, roleForward{item: first, sessionID: passHolder}.intent()...); err != nil || attempt.Verdict != dedupe.Proceed {
					t.Fatalf("UNKNOWN: pod A's attempt = %s (%v), want it to proceed", attempt.Verdict, err)
				}
			}
			podB := rig.harness.config
			forward := podB.forwardRole
			var failed atomic.Bool
			podB.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
				if failed.CompareAndSwap(false, true) {
					return nil, errors.New("pod B's forward failed")
				}
				return forward(ctx, subject, item, msgID, timeout, keep)
			}
			podB = podAheadOf(t, podB, machine, "boot-pod-b")
			liveRepeat(t, podB, first)
			if !failed.Load() {
				t.Fatal("UNKNOWN: pod B did not take pod A's attempt over and forward")
			}
			podC := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, rig.url)).config
			podC.ledger = testDeliveryLedger(t, podC.client.Conn, machine, "boot-pod-c")
			podC = wireTestRoleForwarder(t, podC)
			liveRepeat(t, podC, first)
			if got := underKey(rig.forwards(t, passHolder), first.DedupeKey); len(got) != 1 {
				t.Fatalf("pod C's live lane left the holder %d copies under the key after pod B's take-over forward failed (pod A stored its forward: %t), want one: %+v", len(got), stored, got)
			}
		})
	}
}

type skippingClock struct {
	clock.Clock
	ahead atomic.Int64
}

func (c *skippingClock) Now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

func (c *skippingClock) advance(d time.Duration) { c.ahead.Add(int64(max(d, 0))) }

func (c *skippingClock) Sleep(ctx context.Context, d time.Duration) error {
	c.advance(d)
	return ctx.Err()
}

func TestAKeptCopyThatAnotherPodOfTheMachineIsAttemptingIsTakenOverWithinOneDrain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name               string
		daemons, attempted bool
	}{
		{"a key that names the message, no other pod", true, false},
		{"a key that names the message, another pod's attempt", true, true},
		{"the caller's key, another pod's attempt", false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			machine := "machine-" + id.New()
			clk := &skippingClock{Clock: clock.Real()}
			podB := rig.harness.config
			podB.clock = clk
			podB.ledger = testDeliveryLedgerOn(t, rig.harness.client.Conn, machine, "boot-pod-b", clk.Now)
			podB = wireTestRoleForwarder(t, podB)
			rig.deps.delivery = &podB
			rig.goesSilent()
			item, token := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "the kept message"), rig.token
			if row.daemons {
				rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
				item.DedupeKey, item.SourceSession, token = "legion-outbox:"+id.New(), passDaemonSession, "daemon"
			}
			rig.route(t, token, item, nil).require(t, "the message for a silent holder", http.StatusAccepted)
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			kept, ok := readKeptRoleMessage(t, rig.harness.client, passRole)
			if sent := len(rig.forwards(t, passHolder)); !ok || sent != 0 {
				t.Fatalf("UNKNOWN: the lane keeps %+v (%v) and the holder has %d copies, want the copy kept and none sent", kept, ok, sent)
			}
			key := bus.MsgIDKey(kept).String()
			if row.attempted {
				podA := testDeliveryLedger(t, rig.harness.client.Conn, machine, "boot-pod-a")
				if attempt, err := podA.Attempt(key, passHolder); err != nil || attempt.Verdict != dedupe.Proceed {
					t.Fatalf("UNKNOWN: pod A's attempt = %v, %v; want it to proceed", attempt.Verdict, err)
				}
			}
			rig.isLiveAgain()
			if err := drainKeptRole(testwait.Context(t), podB, passRole, time.Now); err != nil {
				t.Fatalf("drain the lane: %v", err)
			}
			head, err := readKeptLaneHead(testwait.Context(t), rig.harness.client, keptLane{role: passRole})
			copies, waited := len(rig.forwards(t, passHolder)), time.Duration(clk.ahead.Load())
			if err != nil || copies != 1 || head.left {
				t.Fatalf("after one drain that waited %s: holder copies=%d, lane left=%v (%v); want the kept copy sent once and the lane drained", waited, copies, head.left, err)
			}
			if !ledgerDelivered(t, podB, key, passHolder) {
				t.Fatalf("pod B holds no delivered record of %s after the drain that waited %s, want its take-over recorded", key, waited)
			}
			if waited > testLedgerTakeoverAfter || row.attempted && waited < testLedgerTakeoverAfter-5*time.Second || !row.attempted && waited != 0 {
				t.Fatalf("the drain waited %s, want about the time pod A's attempt had left before its take-over (at most %s), not the %s claim window, and nothing without that attempt", waited, testLedgerTakeoverAfter, bus.KeptRoleClaimWindow)
			}
		})
	}
}

func TestALiveRepeatOfAChangedMessageForwardedLateInTheDeliveredWindowReachesTheHolderOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		after time.Duration
	}{
		{"inside the first window", dedupe.DeliveredAge - 5*time.Second},
		{"40 s past the first window", dedupe.DeliveredAge + 40*time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			skew := &skippingClock{Clock: clock.Real()}
			podB := rig.harness.config
			podB.ledger = testDeliveryLedgerOn(t, rig.harness.client.Conn, "machine-"+id.New(), "boot-pod-b", skew.Now)
			podB = wireTestRoleForwarder(t, podB)
			rig.deps.delivery = &podB
			keepAndDrain := func(item *contracts.Envelope) {
				t.Helper()
				rig.goesSilent()
				rig.sendsItsOwn(t, item, http.StatusAccepted)
				awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
				rig.isLiveAgain()
				if err := drainKeptRole(testwait.Context(t), podB, passRole, time.Now); err != nil {
					t.Fatalf("drain the lane: %v", err)
				}
			}
			live := func(item contracts.Envelope) {
				t.Helper()
				coreNATSDeliveryHandler(podB)(&natsgo.Msg{Subject: item.Topic, Data: marshalListenerEnvelope(t, item)})
				podB.roleForwards.settled(t)
			}
			first := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "the first words")
			keepAndDrain(&first)
			late := dedupe.DeliveredAge - 20*time.Second
			skew.advance(late)
			changed := first
			changed.PayloadSummary = "the changed words"
			keepAndDrain(&changed)
			if got := len(rig.forwards(t, passHolder)); got != 2 {
				t.Fatalf("UNKNOWN: the holder has %d messages after the drains of the message and its change, want both", got)
			}
			skew.advance(row.after - late)
			fresh := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a fresh message")
			live(fresh)
			if got := len(rig.forwards(t, passHolder)); got != 3 {
				t.Fatalf("UNKNOWN: the holder has %d messages after the live lane passed on a fresh one, want 3: the lane forwards nothing", got)
			}
			again := changed
			again.EventID = id.New()
			live(again)
			copies := 0
			for _, item := range rig.forwards(t, passHolder) {
				if item.PayloadSummary == changed.PayloadSummary {
					copies++
				}
			}
			if copies != 1 {
				t.Fatalf("DUPLICATE: the holder has %d copies of the changed message, want 1", copies)
			}
		})
	}
}

func underKey(forwards []contracts.Envelope, key string) []contracts.Envelope {
	var under []contracts.Envelope
	for _, item := range forwards {
		if item.DedupeKey == roleForwardDedupePrefix+key {
			under = append(under, item)
		}
	}
	return under
}

func (r *passRig) sendsItsOwn(t *testing.T, item *contracts.Envelope, status int) {
	t.Helper()
	item.EventID = r.send(t, passOf(t, passSession(item.SourceSession, "INFRA"), *item)).require(t, item.PayloadSummary, status).taken.EventID
}

func (r *passRig) registersTaking(t *testing.T, modes ...string) {
	t.Helper()
	body := messageJSON(t, map[string]any{"session_id": passHolder, "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}, "capabilities": append([]string{}, modes...)}, nil)
	requireStatus(t, r.call(t, http.MethodPost, r.namedToken(passHolder, "INFRA"), "/v1/interests/subscribe", body), http.StatusOK, "the holder's registration")
}

func (r *passRig) requireDeadLetters(t *testing.T, item contracts.Envelope, want int) {
	t.Helper()
	letters := 0
	subjects := []string{contracts.LegacyAgentSubject(item.SourceSession)}
	if lane, err := native.NoticeSubject(contracts.NoProject, item.SourceSession); err == nil {
		subjects = append(subjects, lane)
	}
	for _, subject := range subjects {
		for _, letter := range r.copies(t, subject) {
			if letter.Source == "envoy" && letter.SourceEventID == item.EventID {
				letters++
			}
		}
	}
	if letters != want {
		t.Fatalf("the sender has %d dead letters of %q, want %d", letters, item.PayloadSummary, want)
	}
}

func TestAKeptMessageThatTheHolderTookUnderItsKeyIsNotHandedOverAgain(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.deps.legionKeyPolicy = legionKeyObserve
	rig.claimed(t, passHolder, passRole, "INFRA")
	rows := []struct {
		name, sent, want string
		sessions         bool
	}{
		{"the last one again", "ABB", "AB", false},
		{"the first one again", "ABA", "AB", false},
		{"the last one again after the first one", "ABAB", "AB", false},
		{"one that another came after", "ABCB", "ABC", false},
		{"two sessions' same words under the daemon's key", "ABAB", "AB", true},
	}
	keys, first := make([]string, len(rows)), make([]map[rune]contracts.Envelope, len(rows))
	message := func(row int, letter rune) contracts.Envelope {
		item := passEnvelope(passRole, "agent", passSender, keys[row], "message "+string(letter))
		if rows[row].sessions {
			item.PayloadSummary = "the same words"
			if letter == 'B' {
				item.SourceSession = passOther
			}
		}
		return item
	}
	for i, row := range rows {
		keys[i], first[i] = "own-key-"+id.New(), map[rune]contracts.Envelope{}
		if row.sessions {
			keys[i] = "legion-notice:" + id.New()
		}
	}
	const live, forgetsLiveSends, rounds = 0, 1, 4
	for round := range rounds {
		status := http.StatusOK
		if round != live {
			rig.goesSilent()
			status = http.StatusAccepted
		}
		for i, row := range rows {
			if round >= len(row.sent) {
				continue
			}
			letter := rune(row.sent[round])
			item := message(i, letter)
			rig.sendsItsOwn(t, &item, status)
			if _, again := first[i][letter]; !again {
				first[i][letter] = item
			}
		}
		if round == live {
			continue
		}
		awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
		rig.comesBack(t)
		rig.awaitLaneDrained(t)
		if round == forgetsLiveSends {
			rig.deps.confirmed = newConfirmedRecord(t)
			for i := range rows {
				item := message(i, 'B')
				rig.sendsItsOwn(t, &item, http.StatusOK)
			}
		}
	}
	forwards := rig.forwards(t, passHolder)
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			var want []contracts.Envelope
			for _, letter := range row.want {
				want = append(want, first[i][letter])
			}
			requireInOrder(t, "the holder, under the key,", underKey(forwards, keys[i]), want...)
		})
	}
}

func TestAKeptMessageThatTheHolderTookIsNotRefusedForItsDeliveryMode(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.registersTaking(t, "steer")
	requireStatus(t, rig.claimAs(t, rig.namedToken(passHolder, "INFRA"), passHolder, passRole), http.StatusOK, "the holder's claim")
	rows := []struct {
		name, took, again string
		letters           int
	}{
		{"the one message that it took", "A", "A", 0},
		{"the last of two that it took", "AB", "B", 0},
		{"the first of two that it took", "AB", "A", 0},
		{"a message that it never took", "A", "B", 1},
	}
	keys, took := make([]string, len(rows)), make([][]contracts.Envelope, len(rows))
	steer := func(row int, letter string) contracts.Envelope {
		item := passEnvelope(passRole, "agent", passSender, keys[row], "message "+letter)
		item.Payload = `{"delivery":{"mode":"steer"}}`
		return item
	}
	for i := range rows {
		keys[i] = "own-key-" + id.New()
		item := steer(i, "A")
		rig.sendsItsOwn(t, &item, http.StatusOK)
		took[i] = append(took[i], item)
	}
	rig.goesSilent()
	for i, row := range rows {
		if row.took == "AB" {
			item := steer(i, "B")
			rig.sendsItsOwn(t, &item, http.StatusAccepted)
			took[i] = append(took[i], item)
		}
	}
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	rig.registersTaking(t, "steer")
	rig.awaitLaneDrained(t)
	rig.goesSilent()
	again := make([]contracts.Envelope, len(rows))
	for i, row := range rows {
		again[i] = steer(i, row.again)
		rig.sendsItsOwn(t, &again[i], http.StatusAccepted)
	}
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	rig.registersTaking(t)
	rig.awaitLaneDrained(t)
	forwards := rig.forwards(t, passHolder)
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			rig.requireDeadLetters(t, again[i], row.letters)
			requireInOrder(t, "the holder, under the key,", underKey(forwards, keys[i]), took[i]...)
		})
	}
}

func TestAKeptMessageIsKnownByItsSenderAndWordsWhicheverRoleItNames(t *testing.T) {
	t.Parallel()
	const (
		otherRole             = "legion-infra-infra-10-reviewer"
		ownKey, daemonKey     = "own-key-", "legion-notice:"
		sender, other         = "sender", "other"
		daemon, othersDaemon  = "daemon", "others-daemon"
		unproven, noRole      = "unproven", "no-role"
		words, differentWords = "the words", "different words"
		othersDaemonSession   = ciphertoken.LegionDaemonSessionPrefix + "OTHER"
	)
	type sent struct{ token, session, role, words string }
	rows := []struct {
		name, key    string
		first, again sent
		once         bool
	}{
		{"the same message to another role", ownKey, sent{sender, passSender, passRole, words}, sent{sender, passSender, otherRole, words}, true},
		{"different words to another role", ownKey, sent{sender, passSender, passRole, words}, sent{sender, passSender, otherRole, differentWords}, false},
		{"the same words of another session", ownKey, sent{sender, passSender, passRole, words}, sent{other, passOther, passRole, words}, false},
		{"a session's words after nobody's", ownKey, sent{sender, "", passRole, words}, sent{sender, passSender, passRole, words}, false},
		{"the daemon's, unnamed and then named", daemonKey, sent{daemon, "", passRole, words}, sent{daemon, passDaemonSession, passRole, words}, true},
		{"the daemon's, named and then unnamed", daemonKey, sent{daemon, passDaemonSession, passRole, words}, sent{daemon, "", passRole, words}, false},
		{"the daemon's name that no token proves", daemonKey, sent{daemon, "", passRole, words}, sent{unproven, passDaemonSession, passRole, words}, false},
		{"different words of the daemon", daemonKey, sent{daemon, "", passRole, words}, sent{daemon, passDaemonSession, passRole, differentWords}, false},
		{"the words of another project's daemon", daemonKey, sent{othersDaemon, othersDaemonSession, passRole, words}, sent{daemon, passDaemonSession, passRole, words}, false},
		{"the daemon's after a session's under its key", daemonKey, sent{sender, passSender, passRole, words}, sent{daemon, "", passRole, words}, false},
		{"the same words that name no role", ownKey, sent{noRole, passSender, passRole, words}, sent{sender, passSender, passRole, words}, false},
	}
	for name, cold := range map[string]bool{"the listener that sent the first": false, "another listener": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.deps.legionKeyPolicy, rig.deps.keepRoleWithoutSourceSession = legionKeyObserve, true
			rig.broker.Says(daemon, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
			rig.broker.Says(othersDaemon, daemonAnswer("OTHER", "ada@example.com", rig.caller.JKT()))
			tokens := map[string]string{sender: rig.token, other: rig.namedToken(passOther, "INFRA"), daemon: daemon, othersDaemon: othersDaemon}
			rig.claimed(t, passHolder, passRole, "INFRA")
			requireStatus(t, rig.claimAs(t, rig.namedToken(passHolder, "INFRA"), passHolder, otherRole), http.StatusOK, "the holder's claim of its other role")
			send := func(key string, message sent, what string, status int) contracts.Envelope {
				t.Helper()
				item := passEnvelope(message.role, "agent", message.session, key, message.words)
				switch message.token {
				case noRole:
					item.Topic, item.DedupeKey = "notifications.team.others", roleForwardDedupePrefix+key
					subject := contracts.LegacyAgentSubject(passHolder)
					if err := rig.harness.client.PublishStoredAs(testwait.Context(t), subject, item, bus.KeyedMsgID(item, subject)); err != nil {
						t.Fatalf("%s: %v", what, err)
					}
				case unproven:
					recorder := httptest.NewRecorder()
					rig.mux.ServeHTTP(recorder, postJSON(publishRoute, routedBody(t, item, nil)))
					item.EventID = readRouted(t, recorder).require(t, what, status).taken.EventID
				default:
					item.EventID = rig.route(t, tokens[message.token], item, nil).require(t, what, status).taken.EventID
				}
				return item
			}
			keys, first, again := make([]string, len(rows)), make([]contracts.Envelope, len(rows)), make([]contracts.Envelope, len(rows))
			for i, row := range rows {
				keys[i] = row.key + id.New()
				first[i] = send(keys[i], row.first, row.name+", first", http.StatusOK)
			}
			rig.goesSilent()
			for i, row := range rows {
				again[i] = send(keys[i], row.again, row.name+", for a silent holder", http.StatusAccepted)
			}
			delivery := *rig.deps.delivery
			for _, role := range []string{passRole, otherRole} {
				awaitKeptHandoversIdle(t, &delivery, role)
			}
			if cold {
				second := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, rig.url))
				claimRoleFor(t, second.registry, second.sessions, passHolder, passRole, nil)
				claimRoleFor(t, second.registry, second.sessions, passHolder, otherRole, nil)
				delivery = second.config
			} else {
				rig.comesBack(t)
			}
			for _, role := range []string{passRole, otherRole} {
				if err := drainKeptRole(testwait.Context(t), delivery, role, time.Now); err != nil {
					t.Fatalf("drain %s: %v", role, err)
				}
			}
			forwards := rig.forwards(t, passHolder)
			for i, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					want := []contracts.Envelope{first[i], again[i]}
					if row.once {
						want = want[:1]
					}
					requireInOrder(t, "the holder, under the key,", underKey(forwards, keys[i]), want...)
				})
			}
		})
	}
}

var holdersCopyPlaces = map[string]bool{"the last one that the holder has": false, "one before a later message": true}

func (r *passRig) sendsALaterOne(t *testing.T) contracts.Envelope {
	t.Helper()
	later := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a later message")
	r.sendsItsOwn(t, &later, http.StatusOK)
	return later
}

func TestAKeptMessageWaitsWhileNobodyCanReadWhetherTheHolderTookIt(t *testing.T) {
	t.Parallel()
	for name, later := range holdersCopyPlaces {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{url: reads.URL()})
			first, second := tookTwoUnderOneKey(t, rig)
			want := []contracts.Envelope{first, second}
			if later {
				want = append(want, rig.sendsALaterOne(t))
			}
			rig.goesSilent()
			again := second
			rig.sendsItsOwn(t, &again, http.StatusAccepted)
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			agent := contracts.LegacyAgentSubject(passHolder)
			reads.Damage(agent, rig.stored(t, agent)[1].Sequence)
			rig.comesBack(t)
			if err := drainKeptRole(testwait.Context(t), *rig.deps.delivery, passRole, time.Now); !errors.Is(err, bus.ErrUnreadableSubject) {
				t.Fatalf("the drain ended with %v, want the read of the holder's copy that failed", err)
			}
			if head, err := readKeptLaneHead(testwait.Context(t), rig.harness.client, keptLane{role: passRole}); err != nil || !head.left {
				t.Fatalf("the drain left the lane %+v (%v), want the message still kept", head, err)
			}
			reads.Heal()
			if err := drainKeptRole(testwait.Context(t), *rig.deps.delivery, passRole, time.Now); err != nil {
				t.Fatalf("drain once the holder's copy can be read: %v", err)
			}
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), want...)
		})
	}
}

func TestAKeptMessageLetsItsRoleGoWhileNobodyCanReadTheCopyThatADuplicateNames(t *testing.T) {
	t.Parallel()
	for name, later := range holdersCopyPlaces {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			rig := newPassRigWith(t, rolePassMaxInFlight, privateRigOptions{url: reads.URL()})
			rig.claimed(t, passHolder, passRole, "INFRA")
			first := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message that comes twice")
			rig.sendsItsOwn(t, &first, http.StatusOK)
			want := []contracts.Envelope{first}
			if later {
				want = append(want, rig.sendsALaterOne(t))
			}
			rig.goesSilent()
			again := first
			rig.sendsItsOwn(t, &again, http.StatusAccepted)
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			rig.forgetsItsForwards(t)
			agent := contracts.LegacyAgentSubject(passHolder)
			reads.Damage(agent, rig.stored(t, agent)[0].Sequence)
			rig.comesBack(t)
			if err := drainKeptRole(testwait.Context(t), *rig.deps.delivery, passRole, time.Now); !errors.Is(err, bus.ErrUnreadableSubject) {
				t.Fatalf("the drain ended with %v, want the read of the copy that the duplicate names", err)
			}
			if head, err := readKeptLaneHead(testwait.Context(t), rig.harness.client, keptLane{role: passRole}); err != nil || !head.left {
				t.Fatalf("the drain left the lane %+v (%v), want the message still kept", head, err)
			}
			requireRefusedRead(t, reads)
			reads.Heal()
			if err := drainKeptRole(testwait.Context(t), *rig.deps.delivery, passRole, time.Now); err != nil {
				t.Fatalf("drain once the copy can be read: %v", err)
			}
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), want...)
		})
	}
}

func TestAKeptMessageIsHandedOverWhereTheHoldersCopyIsGone(t *testing.T) {
	t.Parallel()
	for name, later := range holdersCopyPlaces {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			first, second := tookTwoUnderOneKey(t, rig)
			want := []contracts.Envelope{first}
			if later {
				want = append(want, rig.sendsALaterOne(t))
			}
			rig.goesSilent()
			again := second
			rig.sendsItsOwn(t, &again, http.StatusAccepted)
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			gone := rig.stored(t, contracts.LegacyAgentSubject(passHolder))[1].Sequence
			if err := rig.harness.client.JS().DeleteMsg(bus.Stream, gone, natsgo.Context(testwait.Context(t))); err != nil {
				t.Fatalf("delete the holder's copy of the second message: %v", err)
			}
			rig.comesBack(t)
			rig.awaitLaneDrained(t)
			requireInOrder(t, "the holder, whose copy is gone,", rig.forwards(t, passHolder), append(want, again)...)
		})
	}
}

func tookTwoUnderOneKey(t *testing.T, rig *passRig) (first, second contracts.Envelope) {
	t.Helper()
	rig.claimed(t, passHolder, passRole, "INFRA")
	first = passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "the first message")
	second = first
	second.PayloadSummary = "the second message under the key"
	rig.sendsItsOwn(t, &first, http.StatusOK)
	rig.goesSilent()
	rig.sendsItsOwn(t, &second, http.StatusAccepted)
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	rig.comesBack(t)
	rig.awaitLaneDrained(t)
	requireInOrder(t, "the holder, before the message comes again,", rig.forwards(t, passHolder), first, second)
	return first, second
}

func TestAKeptMessageReachesTheHolderWhoseCopyWasWithdrawn(t *testing.T) {
	t.Parallel()
	const otherRole = "legion-infra-infra-10-reviewer"
	for _, row := range []struct {
		name, role  string
		sameEventID bool
	}{
		{"for the role that the copy was withdrawn from", passRole, true},
		{"for another role that the holder has", otherRole, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			token, agent := rig.namedToken(passHolder, "INFRA"), contracts.LegacyAgentSubject(passHolder)
			claim := func(role string) {
				t.Helper()
				requireStatus(t, rig.claimAs(t, token, passHolder, role), http.StatusOK, "the holder's claim of "+role)
			}
			everything := rig.holderReads(t)
			rig.registersTaking(t, "steer")
			claim(passRole)
			first := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message whose copy is withdrawn")
			first.Payload = `{"delivery":{"mode":"steer"}}`
			rig.sendsItsOwn(t, &first, http.StatusOK)
			everything()
			copied := rig.stored(t, agent)[0]
			storedLate := func(_ string, seq uint64, at time.Time) time.Time {
				if seq == copied.Sequence {
					return at.Add(lateFrameAge)
				}
				return at
			}
			delivery := *rig.deps.delivery
			delivery.takeoverFaults = &takeoverFaultHooks{}
			delivery.takeoverFaults.storedAt.Store(&storedLate)
			rig.deps.delivery = &delivery
			rig.released(t, passHolder, passRole)
			if withdrawn, err := withdrawLateForward(testwait.Context(t), delivery, passRole, passHolder, rig.one(t, agent), copied.Sequence, copied.Keep); err != nil || !withdrawn {
				t.Fatalf("UNKNOWN: the holder's copy is withdrawn: %t (%v), so the kept message meets none", withdrawn, err)
			}

			keep := func() contracts.Envelope {
				t.Helper()
				item := first
				item.Topic = contracts.RoleTopicPrefix + row.role
				rig.sendsItsOwn(t, &item, http.StatusAccepted)
				awaitKeptHandoversIdle(t, &delivery, row.role)
				return item
			}
			drain := func() {
				t.Helper()
				if err := drainKeptRole(testwait.Context(t), delivery, row.role, time.Now); err != nil {
					t.Fatalf("drain %s: %v", row.role, err)
				}
			}
			kept := keep()
			claim(row.role)
			drain()
			want := []contracts.Envelope{first, kept}
			if row.sameEventID {
				want[1] = first
			}
			requireInOrder(t, "the holder, whose first copy is withdrawn,", rig.forwards(t, passHolder), want...)
			rig.requireDeadLetters(t, kept, 0)

			rig.goesSilent()
			again := keep()
			rig.registersTaking(t)
			drain()
			requireInOrder(t, "the holder, once it has a copy that stands,", rig.forwards(t, passHolder), want...)
			rig.requireDeadLetters(t, again, 0)
		})
	}
}

func TestAMessageWhoseLateFrameHasADamagedCopyArrivesAsWithoutOne(t *testing.T) {
	t.Parallel()
	for name, damaged := range map[string]bool{"no copy of the late frame": false, "a damaged copy of the late frame": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t, bus.WithEnvironment(keyedProofEnvironment(t)))
			client := rig.harness.client
			rig.claimed(t, passHolder, passRole, "INFRA")
			message := func(words string) contracts.Envelope {
				return passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), words)
			}
			first, later := message("a message whose frame is stored late"), message("a message behind it")
			frame := roleForward{item: first, sessionID: passHolder}.forwarded()
			frame.DedupeKey = callersForwardKey(first)
			keep := bus.ForwardKeep(frame.Topic, bus.Keep{})
			frame, late := plantLateFrame(t, client, passHolder, frame, bus.KeyedMsgID(frame, contracts.LegacyAgentSubject(passHolder)), keep)
			if damaged {
				taken := buildTakenRoleCopy(passRole, frame, late, keep)
				rig.plants(t, taken.subject, marshalListenerEnvelope(t, taken.item), plantedID(t, client, taken.keep.WriterCopy.LogicalID()))
			}
			keepUnderCallersKey(t, client, passRole, first, bus.Keep{})
			keepUnderCallersKey(t, client, passRole, later, bus.Keep{})
			rig.requireDrained(t, *rig.deps.delivery)
			requireInOrder(t, "the holder, beside the frame stored late,", rig.forwards(t, passHolder), first, later, first)
		})
	}
}

type copyThatReachesNobody struct {
	name    string
	options []bus.ConnectOption
	subject string
	source  string
	mark    bool
}

func copiesThatReachNobody(t *testing.T) []copyThatReachesNobody {
	t.Helper()
	unkeyed := bus.WithEnvironment(func(string) (string, bool) { return "", false })
	lane := bus.KeptRoleSubject(passRole)
	return []copyThatReachesNobody{
		{"a copy without coordinates", []bus.ConnectOption{bus.WithEnvironment(keyedProofEnvironment(t))}, lane, "agent", false},
		{"a copy whose source the check refuses", []bus.ConnectOption{unkeyed, bus.WithSourceCheck(true)}, lane, "dispatch", false},
		{"a copy on another subject", []bus.ConnectOption{unkeyed}, contracts.LegacyAgentSubject("ses_elsewhere"), "agent", false},
		{"a copy on another role's lane", []bus.ConnectOption{unkeyed}, bus.KeptRoleSubject(passRole + "-other"), "agent", false},
	}
}

func (c copyThatReachesNobody) planted(t *testing.T, rig *passRig, item contracts.Envelope, identity bus.KeptCopyIdentity) uint64 {
	t.Helper()
	item.Source = c.source
	if c.source == "dispatch" {
		item.ControllerDelivery = contracts.ControllerDeliveryDeliberate
	}
	return rig.plants(t, c.subject, marshalListenerEnvelope(t, item), plantedID(t, rig.harness.client, identity.LogicalID()))
}

func (r *passRig) requireOneCopyAfter(t *testing.T, planted, frame uint64) bus.StoredMessage {
	t.Helper()
	lane := slices.DeleteFunc(r.stored(t, bus.KeptRoleSubject(passRole)), func(stored bus.StoredMessage) bool { return stored.Sequence <= planted })
	if len(lane) != 1 {
		t.Fatalf("the lane holds %d copies stored after the planted one, want one: %+v", len(lane), lane)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(lane[0].Data, &item); err != nil {
		t.Fatal(err)
	}
	_, at, _ := bus.KeptFrameOriginal(lane[0], item, passRole)
	if _, after, known := bus.ValidatedKeptAttempt(lane[0], item, passRole); !known || after != planted || at != frame {
		t.Fatalf("the copy at %d is of the frame at %d and follows %d (%t), want the one of the frame at %d that follows %d", lane[0].Sequence, at, after, known, frame, planted)
	}
	return lane[0]
}

func TestATakeoverWriterStoresPastACopyThatReachesNobody(t *testing.T) {
	t.Parallel()
	copies := copiesThatReachNobody(t)
	refusedMark := copies[1]
	refusedMark.name, refusedMark.mark = "a withdrawal mark whose source the check refuses", true
	copies = append(copies, refusedMark)
	for _, row := range []struct {
		name  string
		held  []copyThatReachesNobody
		marks bool
		write func(t *testing.T, delivery listenerDeliveryHandlerConfig, frame contracts.Envelope, late uint64, keep bus.Keep)
	}{
		{"the takeover copy", copies, false, func(t *testing.T, delivery listenerDeliveryHandlerConfig, frame contracts.Envelope, late uint64, keep bus.Keep) {
			if _, err := keepTakenRoleFrame(testwait.Context(t), delivery, originCopyTakeover, passRole, frame, late, keep); err != nil {
				t.Fatalf("copy the frame to the lane: %v", err)
			}
		}},
		{"the relay's copy", copies[:1], false, func(t *testing.T, delivery listenerDeliveryHandlerConfig, frame contracts.Envelope, late uint64, keep bus.Keep) {
			if _, err := relayCopyFrame(testwait.Context(t), delivery, passRole, frame, late, keep); err != nil {
				t.Fatalf("copy the relayed frame to the lane: %v", err)
			}
		}},
		{"the mark of a late forward", copies, true, func(t *testing.T, delivery listenerDeliveryHandlerConfig, frame contracts.Envelope, late uint64, keep bus.Keep) {
			if withdrawn, err := withdrawLateForward(testwait.Context(t), delivery, passRole, passHolder, frame, late, keep); err != nil || !withdrawn {
				t.Fatalf("withdraw the late forward: %t, %v; want it withdrawn", withdrawn, err)
			}
		}},
	} {
		for _, held := range row.held {
			t.Run(row.name+"/"+held.name, func(t *testing.T) {
				t.Parallel()
				rig := newPassRig(t, held.options...)
				client, delivery := rig.harness.client, *rig.deps.delivery
				item := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message whose frame is stored late")
				frame := roleForward{item: item, sessionID: passHolder}.forwarded()
				frame.DedupeKey = callersForwardKey(item)
				keep := bus.ForwardKeep(frame.Topic, bus.Keep{})
				frame, late := plantLateFrame(t, client, passHolder, frame, bus.KeyedMsgID(frame, contracts.LegacyAgentSubject(passHolder)), keep)
				taken := buildTakenRoleCopy(passRole, frame, late, keep)
				first := taken.item
				if held.mark {
					first = withdrawnFrame(frame, strings.TrimPrefix(frame.DedupeKey, contracts.RoleForwardDedupePrefix), late)
				}
				planted := held.planted(t, rig, first, *taken.keep.WriterCopy)
				for range 2 {
					row.write(t, delivery, frame, late, keep)
					kept := rig.requireOneCopyAfter(t, planted, late)
					if marked, reaches, err := keptMarkAt(testwait.Context(t), delivery, passRole, kept.Sequence); err != nil || marked != row.marks || !reaches {
						t.Fatalf("the copy past the planted one reads as withdrawn %t (%v), want %t", marked, err, row.marks)
					}
				}
				rig.claimed(t, passHolder, passRole, "INFRA")
				rig.requireDrained(t, *rig.deps.delivery)
				want := []contracts.Envelope{item}
				if !row.marks {
					want = append(want, item)
				}
				requireInOrder(t, "the holder, beside the late frame itself,", rig.forwards(t, passHolder), want...)
			})
		}
	}
}

func TestATakeoverCopyAnsweredAsADuplicateWithNoSequenceIsNotTakenAsStored(t *testing.T) {
	t.Parallel()
	const role = "takeover-no-sequence"
	cfg := newListenerDeliveryHarness(t).config
	publishes := 0
	cfg.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
		publishes++
		return bus.StoredAck{Duplicate: true}, nil
	}
	frame := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "takeover-no-sequence")
	if ack, err := keepTakenRoleFrame(testwait.Context(t), cfg, originCopyTakeover, role, frame, 1, bus.Keep{}); !errors.Is(err, bus.ErrDuplicateWithoutSequence) || publishes != 1 {
		t.Fatalf("after %d publishes the takeover copy answered %+v, %v; want bus.ErrDuplicateWithoutSequence after one", publishes, ack, err)
	}
}

func TestAKeepsUntilComesFromNoOtherSubjectsMessage(t *testing.T) {
	t.Parallel()
	const role = "keep-until-elsewhere"
	harness := newListenerDeliveryHarness(t)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "keep-until-elsewhere")
	elsewhere, err := harness.client.PublishStoredAckKeptFor(testwait.Context(t), contracts.LegacyAgentSubject("ses_keep_until_elsewhere"), item, "keep-until-elsewhere", bus.Keep{For: 3 * time.Hour})
	if err != nil {
		t.Fatalf("store a message on a session's subject: %v", err)
	}
	publish := func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
		return bus.StoredAck{Sequence: elsewhere.Sequence}, nil
	}
	first := time.Now().Add(listenerRoleKeepWindow).UnixMilli()
	kept, err := storeKeptRoleCopy(testwait.Context(t), harness.config, role, item, keptRoleIdentity(role, item), publish, bus.Keep{})
	if last := time.Now().Add(listenerRoleKeepWindow).UnixMilli(); err != nil || kept.until < first || kept.until > last {
		t.Fatalf("the keep's until is %d, %v; want its own publish time plus the keep window, from %d to %d", kept.until, err, first, last)
	}
}

func TestARepeatOfAMessageWhoseCopyReachesNobodyIsKeptAnew(t *testing.T) {
	t.Parallel()
	for _, held := range copiesThatReachNobody(t) {
		t.Run(held.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t, held.options...)
			item := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message whose kept copy reaches nobody")
			planted := held.planted(t, rig, item, keptRoleIdentity(passRole, item))
			rig.sendsItsOwn(t, &item, http.StatusAccepted)
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			rig.requireOneCopyAfter(t, planted, 0)
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.awaitLaneDrained(t)
			requireInOrder(t, "the holder", rig.forwards(t, passHolder), item)
		})
	}
}

func TestAKeptMessageThatDoesNotFitUnderItsCallersKeyReachesTheHolder(t *testing.T) {
	t.Parallel()
	const role, holder = "long-key-role", "ses_long_key_holder"
	rig := newSizedRig(t)
	item := listenerCopy(role, sizedSender, "a message under a long key")
	item.DedupeKey = "own-key-" + strings.Repeat("k", 1000)
	kept := &natsgo.Msg{Header: natsgo.Header{natsgo.MsgIdHdr: {keptRoleIdentity(role, item).LogicalID()}, bus.KeptKeyedHeader: {"true"}}}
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
	withAndWithoutAMessageIDKey(t, testAKeptMessageAtTheSizeLimitIsNotLostWhenRetried)
}

func testAKeptMessageAtTheSizeLimitIsNotLostWhenRetried(t *testing.T, options ...bus.ConnectOption) {
	role := "sized-repeat-" + strings.Repeat("r", 180)
	client, url := recordSizeBus(t, 0, append(options, answeredRequests(t), answeredPublishes(t))...)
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
	keyed := client.UsesKeyedMessageIDs()
	if keyed {
		refused, size := publish(deps, item, "a message whose copy for a takeover would not fit", http.StatusRequestEntityTooLarge), 0
		if _, err := fmt.Sscanf(refused.body, `{"error":"too large to publish whole: a message of %d bytes`, &size); err != nil || size <= limit {
			t.Fatalf("the refusal %s names %d bytes (%v), want more than the server's %d", refused.body, size, err, limit)
		}
		room -= size - limit
		item.Payload = sizedPayload(room + 1)
		publish(deps, item, "one byte more than the listener accepts", http.StatusRequestEntityTooLarge)
		item.Payload = sizedPayload(room)
	}
	kept := publish(deps, item, "the full message for the silent holder", http.StatusAccepted)
	raw = rawCopy(t, client, lane, kept.taken.EventID)
	payloadOf(raw, item.Payload)
	if size := storedBytes(raw.Header, raw.Data); !keyed && size != limit {
		t.Fatalf("the kept frame occupies %d bytes, want the server's %d-byte limit", size, limit)
	}
	if marked := raw.Header.Get(bus.KeptKeyedHeader) != ""; marked != keyed {
		t.Fatalf("the kept frame carries its keyed mark: %t, want it only where the listener left room for more", marked)
	}
	if got, want := raw.Header.Get(natsgo.MsgIdHdr), plantedID(t, client, keptRoleIdentity(role, kept.taken.Envelope).LogicalID()); got != want {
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

	cold := open(setupPublishTestClientOn(t, url, options...))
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

	restarted := open(setupPublishTestClientOn(t, url, options...))
	retried := publish(restarted.harness.publishDeps(t), item, "the same-holder retry after restart", http.StatusOK)
	named := false
	for _, held := range storedEnvelopes(t, restarted.harness.client, subject) {
		if strings.TrimPrefix(held.item.DedupeKey, roleForwardDedupePrefix) != item.DedupeKey {
			continue
		}
		named = named || held.item.EventID == retried.taken.EventID
		if held.item.Payload != item.Payload || held.item.PayloadSummary != item.PayloadSummary {
			t.Errorf("a forward has %d payload bytes and summary %q, want the full %d bytes and %q",
				len(held.item.Payload), held.item.PayloadSummary, len(item.Payload), item.PayloadSummary)
		}
	}
	if !named {
		t.Errorf("the retry was answered with event %q, which names no forward of the kept message that the holder has", retried.taken.EventID)
	}
}
