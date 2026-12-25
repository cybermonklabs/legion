//go:build natslive

package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStorePermissionThatClosesDuringReadinessSendsNothing(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"conditional", "publication", "batch commit"} {
		t.Run(name, func(t *testing.T) {
			uri := testnats.URL(t)
			hold := testnats.StartHandshakeHold(t, uri)
			reader, _ := streamOn(t, uri, jetstream.StreamConfig{Name: "KV_handoff", Subjects: []string{"$KV.handoff.>"}, Storage: jetstream.MemoryStorage, AllowAtomicPublish: true})
			held := errors.New("the record form refuses stores")
			var closed atomic.Bool
			var checks atomic.Int32
			locked := make(chan func(), 1)
			var client *Client
			client = serverClient(t, hold.URL(), WithoutReconnect(), WithStoreGate(func(context.Context) error {
				at := checks.Add(1)
				if name != "batch commit" || at == 2 {
					release, err := hold.TakeWriteLock(client.Connection())
					if err != nil {
						return err
					}
					locked <- release
				}
				return nil
			}, func() error {
				if closed.Load() {
					return held
				}
				return nil
			}))
			answered := make(chan error, 1)
			var sent atomic.Int32
			go func() {
				ctx := testwait.Context(t)
				var err error
				switch name {
				case "conditional":
					_, err = client.PublishIfLastSubjectSequenceSent(ctx, "KV_handoff", SubjectWrite{Subject: "$KV.handoff.a"}, "", 0, func() { sent.Add(1) })
				case "publication":
					_, err = client.StoreMessage(ctx, "KV_handoff", SubjectWrite{Subject: "$KV.handoff.a"}, "handoff")
				default:
					_, err = client.PublishBatch(ctx, "KV_handoff", []BatchMessage{{Subject: "$KV.handoff.a"}, {Subject: "$KV.handoff.b"}})
				}
				answered <- err
			}()
			release := testwait.Receive(t, "the connection lock before readiness", locked)
			t.Cleanup(release)
			closed.Store(true)
			release()
			err := testwait.Receive(t, "the refused write", answered)
			if !errors.Is(err, held) || errors.Is(err, ErrUnacknowledged) {
				t.Fatalf("the write answered %v, want the form refusal without an uncertain store", err)
			}
			if sent.Load() != 0 {
				t.Error("the refused conditional write called sent")
			}
			if last := streamLast(t, reader, "KV_handoff"); last != 0 {
				t.Fatalf("the stream stored through %d after the permission closed, want no stored message", last)
			}
			closed.Store(false)
			client.storeGate.wait = nil
			if _, err := client.StoreMessage(testwait.Context(t), "KV_handoff", SubjectWrite{Subject: "$KV.handoff.healthy"}, "healthy"); err != nil {
				t.Fatalf("the same connection with permission restored: %v", err)
			}
		})
	}
}

func TestAStorePermissionThatClosesOnTheSendingGoroutineSendsNothing(t *testing.T) {
	t.Parallel()
	for _, batch := range []bool{false, true} {
		name := "conditional"
		if batch {
			name = "batch commit"
		}
		t.Run(name, func(t *testing.T) {
			client, reader := gatedStream(t, nil)
			held := errors.New("the record form refuses stores")
			var closed atomic.Bool
			client.storeGate.permission = func() error {
				if closed.Load() {
					return held
				}
				return nil
			}
			var err error
			if batch {
				defer client.RecordConditionalSendsForTest(func(send ConditionalSend) {
					if send.Subject == "$KV.gated.b" {
						closed.Store(true)
					}
				})()
				_, err = client.PublishBatch(testwait.Context(t), "KV_gated", []BatchMessage{{Subject: "$KV.gated.a"}, {Subject: "$KV.gated.b"}})
			} else {
				defer client.HoldStoresForTest(func(StoredWrite) { closed.Store(true) })()
				_, err = client.PublishIfLastSubjectSequence(testwait.Context(t), "KV_gated", SubjectWrite{Subject: "$KV.gated.a"}, "", 0)
			}
			if !errors.Is(err, held) || errors.Is(err, ErrUnacknowledged) {
				t.Fatalf("the handoff answered %v, want its permission refusal without an uncertain store", err)
			}
			if last := streamLast(t, reader, "KV_gated"); last != 0 {
				t.Fatalf("the stream stored through %d after the final permission closed, want nothing", last)
			}
		})
	}
}
