package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func runProductionWithdrawalWrites(t *testing.T) {
	t.Helper()
	t.Run("RD7", func(t *testing.T) {
		t.Run("production-lost-PubAck", func(t *testing.T) {
			client := setupPublishTestClient(t)
			original, mark := legacyIndexFixture(t, client, "ses_prod_ack", "prod-ack")
			selected := withdrawalSelection{Role: "prod-ack", FrameSequence: original.Sequence}
			set := withdrawalWriteSet{Frames: []withdrawalSelection{selected}, Count: 1}
			proxy := testnats.StartProxy(t, client.Connection().ConnectedUrl())
			fake := clocktest.New(time.Unix(0, 0))
			sender, err := bus.Connect([]string{proxy.URL()}, heldClient(t, bus.WithPublishAcknowledgementClock(fake))...)
			if err != nil {
				t.Fatal(err)
			}
			defer sender.Close()
			publish := sender.PublishRetainedIfAbsent
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := bootstrapWithdrawalIndex(ctx, client, set, func(ctx context.Context, subject string, data []byte, id string) (bus.StoredAck, error) {
					proxy.FreezeServerReplies()
					return publish(ctx, subject, data, id)
				})
				done <- err
			}()
			subject, _ := withdrawalIndexSubject(selected.Role, selected.FrameSequence)
			testwait.Eventually(t, "the actual production metadata write to store without its PubAck", func() bool {
				_, found, err := client.ExactStoredMessage(testwait.Context(t), subject)
				if err != nil {
					t.Fatal(err)
				}
				return found
			})
			armed := fake.Armed() // Storage proves the write already passed the bound's start.
			if len(armed) == 0 {
				cancel()
				testwait.Receive(t, "the unbounded producer to unwind for cleanup", done)
				t.Fatal("production metadata write started without its acknowledgement bound")
			}
			fake.Set(armed[0])
			if err := testwait.Receive(t, "the production write to return at its own PubAck bound", done); !errors.Is(err, bus.ErrUnacknowledged) || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("lost production PubAck was not ambiguous: %v", err)
			}
			proxy.Cut()
			result, err := bootstrapWithdrawalIndex(testwait.Context(t), client, set, client.PublishRetainedIfAbsent)
			if err != nil || !result.Complete || countStoredMatching(t, client, withdrawalIndexPrefix+">", anyStored) != 1 {
				t.Fatalf("production retry did not retain one fact: %+v %v (legacy %d)", result, err, mark.Sequence)
			}
		})
		t.Run("production-concurrent-insert", func(t *testing.T) {
			client := setupPublishTestClient(t)
			original, _ := legacyIndexFixture(t, client, "ses_prod_cas", "prod-cas")
			selected := withdrawalSelection{Role: "prod-cas", FrameSequence: original.Sequence}
			set := withdrawalWriteSet{Frames: []withdrawalSelection{selected}, Count: 1}
			publish := client.PublishRetainedIfAbsent
			_, err := bootstrapWithdrawalIndex(testwait.Context(t), client, set, func(ctx context.Context, subject string, data []byte, id string) (bus.StoredAck, error) {
				if _, err := client.PublishRetained(ctx, subject, []byte(`{"kind":"foreign"}`), "concurrent-fact"); err != nil {
					t.Fatal(err)
				}
				return publish(ctx, subject, data, id)
			})
			if err == nil {
				t.Fatal("production bootstrap overwrote a concurrent fact instead of refusing its CAS")
			}
			subject, _ := withdrawalIndexSubject(selected.Role, selected.FrameSequence)
			actual, found, readErr := client.ExactStoredMessage(testwait.Context(t), subject)
			if readErr != nil || !found || string(actual.Data) != `{"kind":"foreign"}` || countStoredMatching(t, client, withdrawalIndexPrefix+">", anyStored) != 1 {
				t.Fatalf("CAS changed the concurrent winner: %+v %v", actual, readErr)
			}
		})
	})
}
