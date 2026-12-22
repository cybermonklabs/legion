package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// A request through a client's APIRequester, the requester the webhook listener's start hands
// internal/topology's CreateOnly to read and make the CI events stream, reaches the server, which
// answers it, and the hold withholds that answer while it forwards the PONG of the request's own
// flush, so the request is waiting for its reply; the hold then cuts the connection and refuses
// every reconnect. The request answers ErrRequestLostWithConnection within 100 ms of nats.go's
// report of the drop, while the connection is still down, rather than waiting out its own deadline.
//
//nolint:paralleltest // the row bounds the bus's answer to 100 ms after nats.go reports the drop.
func TestAnAPIRequesterRequestWhoseReplyTheDropLostEndsAtTheDrop(t *testing.T) {
	subject := jsAPI("STREAM.INFO", topology.CIEventsStream)
	client, hold := heldClient(t)
	t.Cleanup(hold.Restore)
	requester := client.APIRequester()
	report := watchDropReport(t, client.Connection())
	ctx, cancel := context.WithTimeout(context.Background(), jetStreamPlaceWait)
	defer cancel()
	held := hold.Hold(subject)
	answered := make(chan jetStreamPlaceAnswer, 1)
	go func() {
		_, err := requester.RequestWithContext(ctx, subject, nil)
		answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
	}()
	testwait.Until(t, "the hold to withhold the requester's reply and forward its flush's PONG", func() (struct{}, bool) {
		select {
		case got := <-answered:
			t.Fatalf("the requester answered %v before it waited for its withheld reply", got.err)
		default:
		}
		select {
		case <-held.Withheld():
		default:
			return struct{}{}, false
		}
		select {
		case <-held.Flushed():
			return struct{}{}, true
		default:
			return struct{}{}, false
		}
	})
	cut := time.Now()
	hold.Cut()
	got := testwait.Receive(t, "the requester's answer after the cut", answered)
	connected := natsReadsConnected(client)
	afterReport := report.since(t, got.at)
	t.Logf("answer %s after the cut and %s after nats.go reported the drop: %v", got.at.Sub(cut), afterReport, got.err)
	if !errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the requester answered %v, want ErrRequestLostWithConnection", got.err)
	}
	if afterReport > 100*time.Millisecond {
		t.Errorf("the loss answered %s after nats.go reported the drop, want within 100 ms", afterReport)
	}
	if connected {
		t.Error("the loss answered only after the connection was back, want it still down")
	}
}
