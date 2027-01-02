package bus

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type automaticBatchRig struct {
	url          string
	client       *Client
	reservations chan ControllerDeliveryBatchReserveRequest
	settlements  chan ControllerDeliveryBatchFinishRequest
}

func startAutomaticBatchRig(t *testing.T) *automaticBatchRig {
	t.Helper()
	ctx := testwait.Context(t)
	_, url := testnats.Start(t)
	client := serverClient(t, url)
	js, err := jetstream.New(client.Connection())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{
		Name: Stream, Subjects: StreamCarriedSubjects(), Storage: jetstream.MemoryStorage,
	}); err != nil {
		t.Fatal(err)
	}
	rig := &automaticBatchRig{
		url: url, client: client,
		reservations: make(chan ControllerDeliveryBatchReserveRequest, 4),
		settlements:  make(chan ControllerDeliveryBatchFinishRequest, 4),
	}
	_, err = client.ServeControllerDelivery(ctx, func(_ context.Context, operation string, data []byte) ControllerDeliveryAnswer {
		switch operation {
		case ControllerDeliveryBatchReserveOperation:
			var request ControllerDeliveryBatchReserveRequest
			if err := json.Unmarshal(data, &request); err != nil {
				return ControllerDeliveryAnswer{Error: err.Error()}
			}
			select {
			case rig.reservations <- request:
			default:
			}
			admissions := make([]ControllerDeliveryBatchAdmission, len(request.Reservations))
			for i := range admissions {
				admissions[i].Epoch = 7
			}
			encoded, err := json.Marshal(admissions)
			if err != nil {
				return ControllerDeliveryAnswer{Error: err.Error()}
			}
			return ControllerDeliveryAnswer{Value: encoded}
		case ControllerDeliveryBatchFinishOperation:
			var request ControllerDeliveryBatchFinishRequest
			if err := json.Unmarshal(data, &request); err != nil {
				return ControllerDeliveryAnswer{Error: err.Error()}
			}
			select {
			case rig.settlements <- request:
			default:
			}
			return ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
		case ControllerDeliveryFinishOperation:
			return ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
		default:
			return ControllerDeliveryAnswer{Error: "unexpected operation"}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Connection().FlushTimeout(PublishBound); err != nil {
		t.Fatal(err)
	}
	return rig
}

func automaticCopy(session, event string) AutomaticDeliveryBatchItem {
	return AutomaticDeliveryBatchItem{
		SessionID: session,
		MessageID: session + "-" + event,
		Envelope: contracts.Envelope{
			EventID: event, Source: "dispatch", SourceEventID: event, DedupeKey: event,
			Topic: contracts.LegacyAgentSubject(session), ControllerDelivery: ControllerDeliveryRoutine,
		},
	}
}

func TestAnAutomaticBatchStoresACopyOnItsSubjectNotOnItsTopic(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := startAutomaticBatchRig(t)
	sender := serverClient(t, rig.url)
	subject, topic, err := contracts.DispatchSessionCopyNames("TT", "ses_reader")
	if err != nil {
		t.Fatal(err)
	}
	item := automaticCopy("ses_reader", "dispatch-form")
	item.Subject, item.Envelope.Topic = subject, topic
	sends := sender.PublishAutomaticBatchUntil(ctx, []AutomaticDeliveryBatchItem{item}, nil)
	if err := testwait.Receive(t, "the copy on Dispatch's form", sends.Answers[0]); err != nil {
		t.Fatalf("a copy on Dispatch's form answered %v, want it stored", err)
	}
	stored, err := rig.client.LastStoredMessage(ctx, subject)
	if err != nil || stored.MsgID != item.MessageID {
		t.Fatalf("the copy on %s = %+v, %v, want the batch's copy under %s", subject, stored, err, item.MessageID)
	}
	if _, err := rig.client.LastStoredMessage(ctx, topic); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the envelope's topic %s holds a copy, or its absence is unknown: %v", topic, err)
	}
}

func TestAnAutomaticBatchsWaitForItsReservationEndsAtItsWindowsDeadline(t *testing.T) {
	t.Parallel()
	start := time.Now()
	rig := startAutomaticBatchRig(t)
	hold := testnats.StartReplyHold(t, rig.url)
	withheld := hold.Hold(ControllerDeliveryServicePrefix + ControllerDeliveryBatchReserveOperation)
	windows := clocktest.New(start)
	sender := serverClient(t, hold.URL(), WithWindowClock(windows), WithPublishAcknowledgementClock(clocktest.New(start)))
	var deadline atomic.Pointer[time.Time]
	renew := func(at time.Time) { deadline.Store(&at) }
	first := start.Add(time.Minute)
	renew(first)
	w := sender.WindowUntil(func() time.Time { return *deadline.Load() })
	sends := w.PublishAutomaticBatch(testwait.Context(t), []AutomaticDeliveryBatchItem{automaticCopy("ses_reader", "deadline")})
	testwait.Receive(t, "the reservation's answer withheld", withheld.Withheld())
	windows.AwaitArmedAt(t, "the reservation wait's deadline", first)
	renewed := first.Add(time.Second)
	renew(renewed)
	windows.Set(first)
	outcome := endsOnlyAt(t, windows, renewed, "the reservation wait for the renewed deadline", sends.Outcome)
	if outcome.Sent != 0 || outcome.Stored != 0 || !errors.Is(outcome.Err, ErrWindowDeadline) {
		t.Fatalf("the batch whose reservation the deadline ended = %+v, want Sent 0, Stored 0 and %v", outcome, ErrWindowDeadline)
	}
	answer := answeredAtOnce(t, "the copy whose reservation the deadline ended", sends.Answers[0])
	if !errors.Is(answer, ErrWindowDeadline) || !errors.Is(answer, ErrUnsent) || !errors.Is(answer, ErrAutomaticDeliveryNotStarted) {
		t.Fatalf("the copy whose reservation the deadline ended answered %v, want ErrUnsent, %v and %v", answer, ErrAutomaticDeliveryNotStarted, ErrWindowDeadline)
	}
}

func TestAWindowsStopDecidesEachAutomaticBatchAnswerNotGivenBeforeIt(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	rig := startAutomaticBatchRig(t)
	proxy := testnats.StartProxy(t, rig.url)
	sender := serverClient(t, proxy.URL())
	info, err := rig.client.JS().StreamInfo(Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	// Two pending records, two markers and two seals come before the effects; the answer for the
	// second effect is withheld, so no committed record follows.
	const pendingPermits, markersAndSeals, effects = 2, 4, 2
	commitAck := proxy.WithholdPublishAck(Stream, info.State.LastSeq+pendingPermits+markersAndSeals+effects)
	defer commitAck.Drop()
	w := sender.WindowUntil(nil)
	sends := w.PublishAutomaticBatch(ctx, []AutomaticDeliveryBatchItem{
		automaticCopy("ses_reader", "stop-first"), automaticCopy("ses_reader", "stop-last"),
	})
	testwait.Receive(t, "JetStream to store the second effect and the proxy to withhold its answer", commitAck.Held())
	reserved := testwait.Receive(t, "the reservation of the batch's effects", rig.reservations)
	if len(reserved.Reservations) != 2 {
		t.Fatalf("reserved %d effects, want two", len(reserved.Reservations))
	}
	unread := proxy.Withhold(storedMessageAPI, ControllerDeliveryPermits)
	defer unread.Drop()
	testwait.Returns(t, "the window's stop", w.Stop)
	for i, answer := range sends.Answers {
		if err := answeredAtOnce(t, "a copy of the batch whose window stopped", answer); !errors.Is(err, ErrWindowStopped) || errors.Is(err, ErrUnsent) {
			t.Errorf("copy %d of the batch whose window stopped answered %v, want %v without ErrUnsent", i, err, ErrWindowStopped)
		}
	}
	if outcome := testwait.Receive(t, "the outcome of the batch whose window stopped", sends.Outcome); outcome.Sent != 2 || outcome.Stored != 0 || !errors.Is(outcome.Err, ErrWindowStopped) {
		t.Fatalf("the batch whose window stopped = %+v, want Sent 2, Stored 0 and %v", outcome, ErrWindowStopped)
	}
	testwait.Receive(t, "the recovery's read of the permit, held past the stop", unread.Held())
	unread.Release()
	finished := testwait.Receive(t, "the recovery's settlement after the stop", rig.settlements)
	want := []ControllerDeliveryFinishRequest{
		{Permit: reserved.Reservations[0].Permit, Result: DeliveryPermitCommitted},
		{Permit: reserved.Reservations[1].Permit, Result: DeliveryPermitCommitted},
	}
	if !slices.Equal(finished.Results, want) {
		t.Fatalf("the settlement after the stop = %+v, want %+v", finished.Results, want)
	}
}
