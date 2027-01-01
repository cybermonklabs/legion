//go:build testhooks

package bus_test

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func countOriginReads(t *testing.T, client *bus.Client, session string) *atomic.Int32 {
	t.Helper()
	watching := testnats.Connect(t, client.Conn.ConnectedUrl())
	t.Cleanup(watching.Close)
	reads := &atomic.Int32{}
	if _, err := watching.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		if bytes.Contains(msg.Data, []byte(bus.DirectSendReceiptPrefix+"origin."+session+".")) {
			reads.Add(1)
		}
	}); err != nil {
		t.Fatalf("watch the reads of the stream: %v", err)
	}
	if err := watching.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watch of the reads: %v", err)
	}
	return reads
}

func TestDispatchDirectSendHandlingRequiresAuthenticatedOrigin(t *testing.T) {
	t.Parallel()
	client := keptClient(t, append(answeredToTheGiveUp(t), bus.WithStreamSubjectsRefresh(time.Hour), bus.WithKeepInterval(time.Hour))...)
	ctx := testwait.Context(t)
	const session = "ses_origin_receipt"
	const message = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a"
	const epoch = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const key = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	item := contracts.AgentSendEnvelope(session, message+":steer", contracts.Message{Source: "dispatch", Text: "A person's Send."})
	item.Topic = "notifications.dispatch.agent.PRIV." + session
	ack, err := client.PublishEnrolledDirectSend(ctx, item.Topic, item, bus.KeyedMsgID(item, item.Topic), listenerwire.DirectSend{MessageID: message, Attempt: 1}, epoch)
	if err != nil || ack.Duplicate || ack.Sequence == 0 {
		t.Fatalf("store the publication with enrollment headers: %+v, %v", ack, err)
	}
	raw, err := client.JS().GetMsg(bus.Stream, ack.Sequence, natsgo.Context(ctx))
	if err != nil {
		t.Fatal(err)
	}
	streamID, err := client.StreamID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	attempt, publication := bus.DirectSendOnFrame(session, streamID, bus.SessionMessage{
		Subject: raw.Subject, Header: raw.Header, StreamSeq: raw.Sequence,
	})
	if attempt != (bus.DirectSendAttempt{Session: session, Message: message, Attempt: 1}) ||
		publication != (bus.DirectSendPublication{StreamID: streamID, Sequence: ack.Sequence, EventID: item.EventID, Epoch: epoch}) {
		t.Fatalf("the stored Send lost its enrollment: attempt %+v, publication %+v", attempt, publication)
	}
	at := time.Now().UTC()
	if err := client.RecordDirectSendHandling(ctx, attempt, publication, key, token, at); err != nil {
		t.Fatal(err)
	}
	originReads := countOriginReads(t, client, session)
	lookup, end := context.WithCancel(ctx)
	defer end()
	bus.SetReplyWaitBegins(t, client, func() {
		if originReads.Load() >= 2 {
			end()
		}
	})
	got, event, err := client.DirectSendReceivedAt(lookup, session, message, 1, key, token)
	if !got.IsZero() || event != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("enrollment headers and handling without an authenticated origin returned %v %q %v after %d reads of the origin, want nothing until the test ends the lookup", got, event, err, originReads.Load())
	}
	if err := client.RecordDirectSendOrigin(ctx, attempt, publication); err != nil {
		t.Fatal(err)
	}
	got, event, err = client.DirectSendReceivedAt(ctx, session, message, 1, key, token)
	if err != nil || !got.Equal(at) || event != item.EventID {
		t.Fatalf("read the independently authenticated proof: %v %q %v, want %v %q", got, event, err, at, item.EventID)
	}
}
