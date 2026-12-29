package bus

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAReservedNotificationCommitNeedsItsStoredPermit(t *testing.T) {
	t.Parallel()
	for _, change := range []string{"cancel", "delete", "cursor_moved", "no_change"} {
		t.Run(change, func(t *testing.T) {
			ctx := testwait.Context(t)
			_, uri := testnats.Start(t)
			operator := testnats.Connect(t, uri)
			js, err := jetstream.New(operator)
			if err != nil {
				t.Fatal(err)
			}
			stream, err := js.CreateStream(ctx, jetstream.StreamConfig{
				Name: Stream, Subjects: StreamCarriedSubjects(), Storage: jetstream.FileStorage,
				Retention: jetstream.LimitsPolicy, AllowAtomicPublish: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			target := KeptRoleOrdinaryCursorSubject("guarded-ordinary-role")
			base, err := js.Publish(ctx, target, []byte("claiming"))
			if err != nil || base.Sequence == 0 {
				t.Fatalf("store the existing cursor: %+v, %v", base, err)
			}
			blocked := testnats.StartUnansweredRelayOn(t, uri, target)
			client := serverClient(t, blocked.URL())
			reader := serverClient(t, uri)
			permit, err := client.PrepareDeliveryPermit(ctx, change)
			if err != nil || permit.Sequence == 0 {
				t.Fatalf("store the real permit: %+v, %v", permit, err)
			}
			permitSubject := ControllerDeliveryPermits + permit.ID
			pending, err := stream.GetLastMsgForSubject(ctx, permitSubject)
			if err != nil || pending.Sequence != permit.Sequence || string(pending.Data) != "pending" {
				t.Fatalf("the original permit is absent or differs: %+v, %v", pending, err)
			}
			release := make(chan struct{})
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			blocked.HoldNext(release)
			type result struct {
				ack StoredAck
				err error
			}
			answers := make(chan result, 1)
			go func() {
				ack, err := client.CommitDeliveryPermit(ctx, permit, nats.Msg{
					Subject: target, Header: expectLastSubjectSequence(base.Sequence), Data: []byte("complete"),
				})
				answers <- result{ack, err}
			}()
			testwait.Eventually(t, "the staged batch to reach its final broker write", func() bool { return blocked.Sent() == 1 })
			wantCursor := "claiming"
			switch change {
			case "cancel":
				if result, err := reader.ResolveDeliveryPermit(ctx, permit); err != nil || result != DeliveryPermitCanceled {
					t.Fatalf("cancel before commit: %q, %v", result, err)
				}
			case "delete":
				if err := stream.DeleteMsg(ctx, permit.Sequence); err != nil {
					t.Fatal(err)
				}
				if _, err := stream.GetLastMsgForSubject(ctx, permitSubject); !errors.Is(err, jetstream.ErrMsgNotFound) {
					t.Fatalf("the permit has gone, expected verified absence: %v", err)
				}
			case "cursor_moved":
				wantCursor = "different claim"
				if _, err := reader.PublishCursorAt(ctx, target, []byte(wantCursor), base.Sequence); err != nil {
					t.Fatal(err)
				}
			case "no_change":
				wantCursor = "complete"
			}
			close(release)
			answer := testwait.Receive(t, "the guarded write's final acknowledgement", answers)
			stored, err := stream.GetLastMsgForSubject(ctx, target)
			if err != nil || string(stored.Data) != wantCursor {
				t.Fatalf("cursor after commit = %+v, %v, want %q", stored, err, wantCursor)
			}
			if change == "no_change" {
				if answer.err != nil || answer.ack.Sequence != stored.Sequence {
					t.Fatalf("the permitted cursor change was not acknowledged: %+v, %v", answer.ack, answer.err)
				}
				if result, err := reader.ResolveDeliveryPermit(ctx, permit); err != nil || result != DeliveryPermitCommitted {
					t.Fatalf("read the committed result after a late cancellation: %q, %v", result, err)
				}
			} else if !errors.Is(answer.err, ErrDeliveryPermitLost) || answer.ack.Sequence != 0 {
				t.Fatalf("stale operation returned %+v, %v, want a definite permit refusal", answer.ack, answer.err)
			}
		})
	}
}
