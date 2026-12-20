package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
// The case in_process_across_reconnect keeps a message whose first send the stream refuses as
// still in process under an earlier publish (bus.ErrDuplicateInProcess, nats-server's 10158), whose
// second send the hold's cut leaves unsent (bus.RequestUnsent), and whose third send, made once the
// connection is back (bus.Reconnected), the stream refuses as full. The earlier publish may still
// be stored, so the keep's failure says so (errEarlierAttemptInProcess), as it would with no
// reconnect between; no send of the keep itself went unanswered, so it names none
// (bus.ErrUnacknowledged). The two refusals are the test's stand-ins for the stream's answers; the
// cut, the unsent send and the reconnect are the client's own.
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

	t.Run("in_process_across_reconnect", func(t *testing.T) {
		hold := testnats.StartReplyHold(t, testnats.URL(t))
		client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
		if err != nil {
			t.Fatalf("connect the listener through the hold: %v", err)
		}
		t.Cleanup(client.Close)
		const role = "in-process-keep-role"
		clk := clocktest.New(time.Now())
		cfg := listenerDeliveryHandlerConfig{client: client, logger: logging.NewWithWriter("test", &cmdtest.LockedBuffer{}), now: time.Now, clock: clk}
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "in-process-keep-00")
		inProcess := fmt.Errorf("%w: %w", bus.ErrDuplicateInProcess,
			&nats.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"})
		full := fmt.Errorf("%w: maximum bytes exceeded", bus.ErrStreamFull)
		var ids []string
		lost := make(chan error, 1)
		publish := func(ctx context.Context, subject string, item contracts.Envelope, msgID string, keep bus.Keep) (bus.StoredAck, error) {
			ids = append(ids, msgID)
			switch len(ids) {
			case 1:
				return bus.StoredAck{}, inProcess
			case 2:
				// Marked as made under the role's guard, the publish answers the cut at once, unsent,
				// rather than wait for the connection and store the copy once it is back.
				ack, err := client.PublishStoredAckKeptFor(bus.WithLockHeld(ctx), subject, item, msgID, keep)
				lost <- err
				return ack, err
			}
			return bus.StoredAck{}, full
		}
		paused := clk.Now().Add(inProcessPause)
		ctx := testwait.Context(t)
		answered := make(chan error, 1)
		go func() {
			_, err := storeKeptRoleCopy(ctx, cfg, role, item, publish, bus.Keep{})
			answered <- err
		}()
		testwait.Until(t, "the keep to arm its pause after the stream refused its first send as in process", func() ([]time.Time, bool) {
			armed := clk.Armed()
			return armed, slices.Contains(armed, paused)
		})
		cutMainConnection(t, hold, client)
		clk.Advance(inProcessPause)
		if loss := testwait.Receive(t, "the keep's second send, made with the connection cut", lost); !errors.Is(loss, bus.ErrRequestLostWithConnection) || !bus.RequestUnsent(loss) {
			t.Fatalf("the keep's second send answered %v, want the connection's loss, unsent", loss)
		}
		hold.Restore()
		err = testwait.Receive(t, "the keep's answer once the connection was back", answered)
		if !errors.Is(err, bus.ErrStreamFull) || len(ids) != 3 || ids[1] != ids[0] || ids[2] != ids[0] {
			t.Fatalf("the keep answered %v after sends under %q, want the stream's refusal of a third send under the first send's id", err, ids)
		}
		if !errors.Is(err, errEarlierAttemptInProcess) {
			t.Fatalf("the keep answered %v, want it to say an earlier publish under its id may still be stored (errEarlierAttemptInProcess)", err)
		}
		if errors.Is(err, bus.ErrUnacknowledged) {
			t.Fatalf("the keep answered %v, want no send of its own named unanswered (bus.ErrUnacknowledged)", err)
		}
	})
}
