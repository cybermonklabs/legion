//go:build testhooks

package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARequestCoreCarriesItsHeaderAndReadsTheThreeAnswers(t *testing.T) {
	t.Parallel()
	client, responder := requestCoreClient(t)
	heard := make(chan *nats.Msg, 1)
	if _, err := responder.Subscribe(DeliverSubject("ses_answers"), func(msg *nats.Msg) {
		heard <- msg
		_ = msg.Respond(nil)
	}); err != nil {
		t.Fatalf("subscribe the answering subject: %v", err)
	}
	silent, err := responder.SubscribeSync(DeliverSubject("ses_silent"))
	if err != nil {
		t.Fatalf("subscribe the silent subject: %v", err)
	}
	if err := responder.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}

	ctx := testwait.Context(t)
	reply := SessionReplySubject(nats.NewInbox(), "ses_answers")
	if _, err := client.RequestCore(ctx, DeliverSubject("ses_answers"), reply, probeHeader); err != nil {
		t.Fatalf("request to a subscriber that answers = %v, want its reply", err)
	}
	select {
	case msg := <-heard:
		if msg.Header.Get("Envoy-Probe") != "1" || len(msg.Data) != 0 || msg.Reply != reply {
			t.Fatalf("the subscriber heard header %v, %d body bytes and reply %q, want Envoy-Probe: 1, no body and reply %q", msg.Header, len(msg.Data), msg.Reply, reply)
		}
	default:
		t.Fatal("the request was answered without reaching the subscriber")
	}

	if _, err := client.RequestCore(ctx, DeliverSubject("ses_nobody"), SessionReplySubject(nats.NewInbox(), "ses_nobody"), probeHeader); !errors.Is(err, nats.ErrNoResponders) {
		t.Fatalf("request to a subject nobody subscribes = %v, want nats.ErrNoResponders", err)
	}

	const silence = time.Hour
	fake := clocktest.New(time.Now())
	silentCtx, silentCancel := fake.WithTimeout(ctx, silence)
	defer silentCancel()
	SetReplyWaitBegins(t, client, func() {
		if _, err := silent.NextMsgWithContext(ctx); err != nil {
			t.Errorf("the silent subscriber's read of the request = %v", err)
		}
		fake.Advance(silence)
	})
	if _, err := client.RequestCore(silentCtx, DeliverSubject("ses_silent"), SessionReplySubject(nats.NewInbox(), "ses_silent"), probeHeader); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("request to a subscriber that keeps silent = %v, want context.DeadlineExceeded", err)
	}
}
