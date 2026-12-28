package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSessionWakeFallbackWinsWhileOriginalBatchIsInFlight(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	url := testnats.URL(t)
	active, err := ConnectOwningStream([]string{url}, WithReplicas(1))
	if err != nil {
		t.Fatal(err)
	}
	defer active.Close()
	js, err := jetstream.New(active.Connection())
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, Stream)
	if err != nil {
		t.Fatal(err)
	}
	info := stream.CachedInfo()
	cfg := info.Config
	cfg.AllowAtomicPublish = true
	if _, err := js.UpdateStream(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	staged, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	hold := sync.OnceFunc(func() {
		close(staged)
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	original, err := Connect([]string{url}, withBeforeStoredSend(func(bool) { hold() }))
	if err != nil {
		t.Fatal(err)
	}
	defer original.Close()
	defer resume()
	fence := info.Created.UTC().Format(time.RFC3339Nano)
	delivery := listenerwire.SessionWakeDelivery{Sender: "legion-daemon:INFRA", Session: "ses_wake_batch_receiver", Key: "legion-outbox:82:1798471208157347", Text: "Apply the original decision."}
	open := listenerwire.SessionWakeResponse{DeliveryDigest: delivery.Digest(), Guard: listenerwire.SessionWakeGuard{Stream: fence}, State: listenerwire.WakeOpen}
	if err := active.WriteSessionWake(ctx, delivery, open, nil); err != nil {
		t.Fatal(err)
	}
	open, err = active.ReadSessionWake(ctx, delivery, delivery.Digest(), fence)
	if err != nil || open.Guard.Sequence == 0 {
		t.Fatalf("prepare: %+v, %v", open, err)
	}
	item := contracts.AgentSendEnvelope(delivery.Session, delivery.Key, contracts.Message{Text: delivery.Text, Source: "agent", SourceSession: delivery.Sender})
	originalProposal := open
	originalProposal.State, originalProposal.EventID = listenerwire.WakeOriginal, item.EventID
	finished := make(chan error, 1)
	go func() { finished <- original.WriteSessionWake(ctx, delivery, originalProposal, &item) }()
	select {
	case <-staged:
	case err := <-finished:
		t.Fatalf("the original never reached its commit: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	fallback := open
	fallback.State = listenerwire.WakeFallback
	if err := active.WriteSessionWake(ctx, delivery, fallback, nil); err != nil {
		t.Fatal(err)
	}
	resume()
	select {
	case err := <-finished:
		var refused *nats.APIError
		if !errors.As(err, &refused) || refused.ErrorCode != 10071 {
			t.Fatalf("the staged original should fail its broker compare, got %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if held, err := active.ReadSessionWake(ctx, delivery, delivery.Digest(), fence); err != nil || held != fallback {
		t.Fatalf("the stored result after the delayed original was %+v, %v", held, err)
	}
	if msg, err := active.LastStoredMessage(ctx, "notifications.agent.ses_wake_batch_receiver"); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the broker committed the original inbox message after rejecting its batch: %+v, %v", msg, err)
	}
}
