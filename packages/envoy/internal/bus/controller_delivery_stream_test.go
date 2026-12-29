package bus

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestControllerDeliveryStreamKeepsAtomicPublishingAcrossAnOwnerUpdate(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	ctx := testwait.Context(t)
	owner, err := ConnectOwningStream([]string{url}, answered(t, WithEnvironment(func(key string) (string, bool) {
		if key == ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	}))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	js, err := jetstream.New(owner.Connection())
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, Stream)
	if err != nil {
		t.Fatal(err)
	}
	before, err := stream.Info(ctx)
	if err != nil || !before.Config.AllowAtomicPublish {
		t.Fatalf("owner did not enable atomic publishing on the notification stream: %+v, %v", before, err)
	}
	before.Config.AllowBatchPublish = true
	if _, err := js.UpdateStream(ctx, before.Config); err != nil {
		t.Fatalf("enable batch publishing independently of the controller delivery gate: %v", err)
	}
	legacy, err := owner.JS().StreamInfo(Stream)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Config.MaxMsgs = 999
	if _, err := owner.JS().UpdateStream(&legacy.Config); err != nil {
		t.Fatalf("write another setting through the legacy owner: %v", err)
	}
	info, err := stream.Info(ctx)
	if err != nil || !info.Config.AllowAtomicPublish || !info.Config.AllowBatchPublish || info.Config.MaxMsgs != 999 {
		t.Fatalf("legacy owner update did not retain atomic and batch publishing: %+v, %v", info, err)
	}
	served, err := readServedStream(owner.JS(), Stream, nats.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	served.info.Config.MaxMsgs = 998
	if _, err := updateServedStream(owner.JS(), &served.info.Config, served.settings, nats.Context(ctx)); err != nil {
		t.Fatalf("update the stream with its served settings: %v", err)
	}
	info, err = stream.Info(ctx)
	if err != nil || !info.Config.AllowAtomicPublish || !info.Config.AllowBatchPublish || info.Config.MaxMsgs != 998 {
		t.Fatalf("served owner update did not retain atomic and batch publishing: %+v, %v", info, err)
	}
	permit, err := owner.PrepareDeliveryPermit(ctx, "owner-update")
	if err != nil {
		t.Fatal(err)
	}
	ack, err := owner.CommitDeliveryPermit(ctx, permit, nats.Msg{Subject: contracts.LegacyAgentSubject("ses_owner_update"), Data: []byte("owned write")})
	if err != nil || ack.Sequence <= permit.Sequence {
		t.Fatalf("send through the updated stream: %+v, %v", ack, err)
	}
}

func TestGuardedDeliveryRetryNeedsTheSameStoredEffectAndEpoch(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	ctx := testwait.Context(t)
	client, err := ConnectOwningStream([]string{url}, answered(t, WithEnvironment(func(key string) (string, bool) {
		if key == ControllerDeliveryGateEnvVar {
			return "on", true
		}
		return "", false
	}))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	var epoch atomic.Uint64
	epoch.Store(1)
	_, err = client.ServeControllerDelivery(ctx, func(_ context.Context, operation string, _ []byte) ControllerDeliveryAnswer {
		switch operation {
		case ControllerDeliveryStateOperation:
			encoded, _ := json.Marshal(listenerwire.ControllerDeliveryState{Epoch: epoch.Load()})
			return ControllerDeliveryAnswer{Value: encoded}
		case ControllerDeliveryReserveOperation, ControllerDeliveryFinishOperation:
			return ControllerDeliveryAnswer{Value: json.RawMessage(`{}`)}
		default:
			return ControllerDeliveryAnswer{Error: "unexpected operation"}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	const recipient = "ses_guarded_retry"
	subject := contracts.LegacyAgentSubject(recipient)
	first := contracts.Envelope{Topic: subject, Source: "dispatch", SourceEventID: "47", DedupeKey: "d-47", EventID: "first", Payload: "original", IssuedAt: 1}
	write := func(item contracts.Envelope) (StoredAck, error) {
		return client.PublishAutomaticEnvelope(ctx, recipient, subject, item, "guarded-retry", Keep{})
	}
	ack, err := write(first)
	if err != nil || ack.Duplicate || ack.Sequence == 0 {
		t.Fatalf("initial guarded write: %+v, %v", ack, err)
	}
	retry := first
	retry.EventID, retry.IssuedAt = "retry", 2
	same, err := write(retry)
	if err != nil || !same.Duplicate || same.Sequence != ack.Sequence {
		t.Fatalf("retry did not prove the original sequence %d: %+v, %v", ack.Sequence, same, err)
	}
	retry.Payload = "different"
	if different, err := write(retry); different.Sequence != 0 || !errors.Is(err, ErrUnacknowledged) {
		t.Fatalf("different payload was accepted as the original: %+v, %v", different, err)
	}
	epoch.Store(2)
	if stale, err := write(first); stale.Sequence != 0 || err == nil {
		t.Fatalf("a broker duplicate without a receipt at the new epoch was accepted: %+v, %v", stale, err)
	}
	last, err := client.LastStoredMessage(ctx, subject)
	if err != nil || last.Sequence != ack.Sequence {
		t.Fatalf("guarded retry changed the last stored copy: %+v, %v", last, err)
	}
}
