package main

import (
	"context"
	"errors"
	"math"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go/jetstream"
)

func TestARegistrationAdoptingALateCreatedConsumerReportsTheFailedCreateAndDeliversAtTheAnsweredStart(t *testing.T) {
	const sessionID = "ses_late_create"
	name, _ := bus.SessionConsumerName(sessionID)
	url := testnats.URL(t)
	createSubject := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name
	original := testnats.StartUnansweredRelayOn(t, url, createSubject)
	retries := testnats.StartUnansweredRelayOn(t, original.URL(), createSubject)
	confirmation := testnats.StartUnansweredRelayOn(t, retries.URL(), "$JS.API.CONSUMER.INFO."+bus.Stream+"."+name)
	rig := outcomeRigOver(startUnownedRelayRig(t,
		newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, confirmation.URL(), nil, nil), url, nil))
	fake := rig.fake
	delivery := rig.deps.consumers
	rig.deps.clock, delivery.clock = fake, fake
	landed := make(chan string, 1)
	delivery.afterLand = func(id string) { landed <- id }
	standIn := startSessionStandIn(t, url, sessionID, nil)
	item, fixed := storeAs(t, rig.relayRig, sessionID, "late-create-")
	streamID := rig.streamID(t)
	start := fake.Now()

	release := make(chan struct{})
	var once sync.Once
	letOriginalExecute := func() { once.Do(func() { close(release) }) }
	t.Cleanup(letOriginalExecute)
	original.HoldNext(release)
	retries.PassThenDrop(1, math.MaxInt)
	confirmation.PassThenDrop(1, math.MaxInt)
	answers := make(chan *httptest.ResponseRecorder, 1)
	registerInBackground(rig.sessionConsumerRig, sessionID, answers)
	testwait.Until(t, "the original submitted create request to be retained", func() (int, bool) {
		sent := original.Sent()
		return sent, sent == 1
	})
	fake.AwaitArmedAt(t, "the registration create grace", start.Add(consumerCreateGrace))
	fake.Set(start.Add(consumerCreateGrace))
	answer := decodeSubscribed(t, "the detached registration", testwait.Receive(t, "the detached registration answer", answers))
	requireLateCreateAnswer(t, answer, sessionID, streamID, fixed)
	delivery.createsMu.Lock()
	creating := delivery.creates[sessionID]
	detached := creating != nil && creating.detached && creating.start.StartSeq == fixed
	delivery.createsMu.Unlock()
	if !detached {
		t.Fatal("the registration answered without its fixed-start create still detached and in flight")
	}
	if !creating.ends.Equal(start.Add(delivery.createBound())) {
		t.Fatalf("create ends at %s, want the unchanged bound ending at %s", creating.ends, start.Add(delivery.createBound()))
	}
	if entry := rig.entry(t, sessionID); entry.ConsumerStart != fixed {
		t.Fatalf("stored registration starts at %d, want answered start %d", entry.ConsumerStart, fixed)
	}
	if retries.Sent() != 1 || confirmation.Sent() != 1 {
		t.Fatalf("before the send bound, create requests=%d consumer reads=%d; want one original create and one initial planning read", retries.Sent(), confirmation.Sent())
	}

	rig.relays.setOwned(true)
	rig.awaitRelay(t, sessionID, "have a run while the create is in flight", func(view relayView) bool { return view.owner != "" })
	ended := rig.ownerOf(t, sessionID)
	awaitEnded(t, ended)
	sendEnd := creating.ends.Add(-consumerCreateInfoShare)
	fake.AwaitArmedAt(t, "the detached create send deadline", sendEnd)
	fake.AwaitArmedAt(t, "the detached create total deadline", creating.ends)
	fake.Set(sendEnd)
	testwait.Until(t, "the confirmation read after the initial planning read to be withheld", func() (int, bool) {
		sent := confirmation.Sent()
		return sent, sent == 2
	})
	rig.requireNoConsumer(t, sessionID)
	consumerMade := make(chan struct{})
	letRelayRead := sync.OnceFunc(func() { close(consumerMade) })
	t.Cleanup(letRelayRead)
	confirmation.HoldNext(consumerMade)
	fake.Set(creating.ends)
	testwait.Receive(t, "the detached create to record its send and confirmation failure", creating.done)
	if got := testwait.Receive(t, "the failed detached landing to return", landed); got != sessionID {
		t.Fatalf("landing returned for %s, want %s", got, sessionID)
	}
	if !errors.Is(creating.err, context.DeadlineExceeded) || !creating.unconfirmed {
		t.Fatalf("create ended with error=%v unconfirmed=%t, want an unconfirmed deadline error", creating.err, creating.unconfirmed)
	}
	if delivery.inFlight(sessionID) != nil {
		t.Fatal("the failed detached create is still in flight after its landing returned")
	}
	cause := context.DeadlineExceeded.Error()
	if kept := delivery.keptStart(sessionID); kept.start != fixed || kept.cause != cause {
		t.Fatalf("failed create kept %+v, want answered start %d and cause %q", kept, fixed, cause)
	}
	if original.Sent() != 1 || retries.Sent() != 1 {
		t.Fatalf("after the failed landing, retained creates=%d submitted creates=%d; want 1, 1", original.Sent(), retries.Sent())
	}
	rig.requireNoConsumer(t, sessionID)
	letOriginalExecute()
	made := testwait.Until(t, "the server to expose the originally submitted consumer", func() (*jetstream.ConsumerInfo, bool) {
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if errors.Is(err, bus.ErrSessionConsumerNotFound) {
			return nil, false
		}
		if err != nil {
			t.Fatalf("independently read the server consumer: %v", err)
		}
		return info, true
	})
	if made.Stream != bus.Stream || made.Name != name || made.Config.Durable != name || made.Created.IsZero() ||
		made.Config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || made.Config.OptStartSeq != fixed {
		t.Fatalf("the original create made %+v with configuration %+v, want %s on %s at answered start %d", made, made.Config, name, bus.Stream, fixed)
	}
	letRelayRead()
	requireUnchanged := func() {
		t.Helper()
		after, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the consumer after registration: %v", err)
		}
		if after.Stream != made.Stream || after.Name != made.Name || !after.Created.Equal(made.Created) || !reflect.DeepEqual(after.Config, made.Config) {
			t.Fatalf("registration replaced or reconfigured the consumer: before=%s/%s config=%+v after=%s/%s config=%+v", made.Name, made.Created, made.Config, after.Name, after.Created, after.Config)
		}
		if original.Sent() != 1 || retries.Sent() != 1 {
			t.Fatalf("retained creates=%d submitted creates=%d, want only the original request at both gates", original.Sent(), retries.Sent())
		}
	}

	again := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	requireLateCreateAnswer(t, again, sessionID, streamID, fixed)
	requireAnsweredCreateFailureWarning(t, "the registration adopting the late-created consumer", again.Warnings, sessionID, cause, fixed)
	requireUnchanged()

	frames := standIn.receive(t, 1)
	requireFrames(t, frames, item)
	frame := frames[0]
	if frame.seq != fixed {
		t.Fatalf("the session received stream sequence %d, want answered start %d", frame.seq, fixed)
	}
	standIn.reply(frame, bus.RelayReplyReceived)
	awaitCounts(t, rig.met, outcomeCounts{handoverReceiptsMetric: 1, openReceiptsMetric: 1, outcomeSeries(outcomeDone): 0})
	standIn.reply(frame, bus.RelayReplyDone)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeDone): 1, openReceiptsMetric: 0, awaitingReceiptMetric: 0})
	awaitAcked(t, rig.consumers, sessionID, fixed)
	requireUnchanged()

	clean := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	requireLateCreateAnswer(t, clean, sessionID, streamID, fixed)
	if len(clean.Warnings) != 0 {
		t.Fatalf("the subsequent clean registration warned %q, want no repeated create failure", clean.Warnings)
	}
	requireUnchanged()
}

func requireLateCreateAnswer(t *testing.T, answer subscribeAnswer, sessionID, streamID string, fixed uint64) {
	t.Helper()
	if answer.Delivery == nil || answer.Delivery.Mode != "consumer" || answer.Delivery.Subject != bus.DeliverSubject(sessionID) ||
		answer.Delivery.StreamID != streamID || answer.Delivery.ConsumerStart != fixed || answer.Delivery.Gap == nil || *answer.Delivery.Gap {
		t.Fatalf("registration answered %s, want consumer mode on %s in stream %s at answered start %d with no gap", answer.raw, bus.DeliverSubject(sessionID), streamID, fixed)
	}
}

func requireAnsweredCreateFailureWarning(t *testing.T, what string, warnings []string, sessionID, cause string, start uint64) {
	t.Helper()
	if !slices.ContainsFunc(warnings, func(warning string) bool {
		sequences := strings.FieldsFunc(warning, func(r rune) bool { return r < '0' || r > '9' })
		return strings.Contains(warning, sessionID) && strings.Contains(warning, cause) &&
			strings.Contains(warning, "create") && strings.Contains(warning, "failed") &&
			strings.Contains(warning, "after") && strings.Contains(warning, "registration") &&
			strings.Contains(warning, "answered") && strings.Contains(warning, "start") &&
			strings.Contains(warning, "sequence") && slices.Contains(sequences, jsonUint(start))
	}) {
		t.Fatalf("%s warned %q, want the prior consumer create failure after the registration answer, naming session %s, cause %q and answered start %d", what, warnings, sessionID, cause, start)
	}
}
