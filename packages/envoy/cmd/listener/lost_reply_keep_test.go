package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A keep whose acknowledgement the connection's drop lost, the copy itself stored, answers that
// copy as kept (storeKeptRoleCopy): the bus sends the keep's publish again under the same id once
// the connection is back and marks the answer Resent (PublishStoredAck), and the stream's duplicate
// answer names the copy the first send stored, which the keep reads back as its own
// (heldKeptRoleCopy). So the stream holds one copy, and the keep reports it kept, as the publish
// route's 202 and the role lane's count then say. The hold drops the connection and lets it
// reconnect (testnats.ReplyHold.Drop), so a publish sent again would be. The keep runs under the
// test's own deadline, not the 2 s roleKeepPublishWindow keepRoleMessage gives it, so the order of
// events decides the row, not how soon the box reconnects.
//
// The control is this row at 36d203dcf5, whose keep answered the loss as a keep that failed while
// the stream held the copy, so the publish route answered 404 and the sender's fallback ran for a
// message the role's next holder is handed.
// If this test fails because it is brittle, delete it.
func TestAKeepWhoseAckTheDropLostAnswersTheStoredCopyAsKept(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	const role = "lost-keep-role"
	subject := bus.KeptRoleSubject(role)
	cfg := listenerDeliveryHandlerConfig{client: client, logger: logging.NewWithWriter("test", &cmdtest.LockedBuffer{}), now: time.Now}
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "lost-keep-00")

	held := hold.Hold(subject)
	type answer struct {
		kept keptRoleCopy
		err  error
	}
	answered := make(chan answer, 1)
	// The keep's own context leaves testwait.Margin and five seconds of the test binary's deadline
	// (testwait.Remaining), so it ends five seconds before the row's waits give up, at that deadline
	// less Margin, and a keep that waits for it fails the row with its own answer. It is made here,
	// on the test's goroutine, since Remaining fails the test when the deadline leaves no such span.
	own, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t, testwait.Margin+5*time.Second))
	defer cancel()
	go func() {
		kept, err := storeKeptRoleCopy(own, cfg, role, item, client.PublishStoredAckKeptFor, bus.Keep{})
		answered <- answer{kept, err}
	}()
	testwait.Receive(t, "the hold to withhold the acknowledgement of the keep's publish", held.Withheld())
	dropped := time.Now()
	hold.Drop()
	got := testwait.Receive(t, "an answer of the keep whose acknowledgement the drop lost", answered)
	if got.err != nil {
		t.Fatalf("the keep answered %v %s after the drop (ErrRequestLostWithConnection: %t), want the stored copy answered as kept",
			got.err, time.Since(dropped), errors.Is(got.err, bus.ErrRequestLostWithConnection))
	}
	ctx := testwait.Context(t)
	first, err := client.NextStoredMessage(ctx, subject, 1)
	if err != nil {
		t.Fatalf("read the kept lane's first copy: %v", err)
	}
	if got.kept.sequence != first.Sequence || got.kept.item.EventID != item.EventID {
		t.Fatalf("the keep answered the copy at %d of event %s, want the stored copy at %d of event %s",
			got.kept.sequence, got.kept.item.EventID, first.Sequence, item.EventID)
	}
	if next, err := client.NextStoredMessage(ctx, subject, first.Sequence+1); !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("the kept lane holds a copy past %d (at %d, %v), want one copy", first.Sequence, next.Sequence, err)
	}
	t.Logf("the keep answered its own stored copy at sequence %d as kept %s after the drop", first.Sequence, time.Since(dropped))
}
