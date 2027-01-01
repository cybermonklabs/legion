//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // HoldStalledWrite inspects every goroutine's stack to identify the stalled transport write.
func TestRetainedOversizedPublishReturnsWhileTransportWriterIsHeld(t *testing.T) {
	testnats.RequireSocketQueues(t)
	for _, path := range []struct {
		name, topic string
		stored      bool
		publish     func(context.Context, *Client, contracts.Envelope) error
	}{
		{"JetStream", "notifications.team.bounded-payload-read", true, func(ctx context.Context, client *Client, item contracts.Envelope) error {
			ack, err := client.PublishAckWithin(ctx, item)
			if ack != (StoredAck{}) {
				return fmt.Errorf("the oversized publish acknowledged %+v", ack)
			}
			return err
		}},
		{"core", contracts.RoleTopicPrefix + "bounded-payload-read", false, func(ctx context.Context, client *Client, item contracts.Envelope) error {
			return client.PublishCoreContext(ctx, item.Topic, item)
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
			conn := client.Connection()
			limit := conn.MaxPayload()
			if cached := client.maxPayload.Load(); limit <= 0 || cached != limit {
				t.Fatalf("the connection reports a payload limit of %d and caches %d, want the same positive limit", limit, cached)
			}
			if core := client.UsesCoreTransport(path.topic); core == path.stored {
				t.Fatalf("UsesCoreTransport(%q) = %t, want %t", path.topic, core, !path.stored)
			}
			item := sizeEnvelope(path.topic, "p")
			headerBytes := 0
			if path.stored {
				headerBytes = MessageBytes(&nats.Msg{Header: msgIDHeader(physicalMessageID(StoredMsgID(item)))})
			}
			_ = sizeEnvelopeJSON(t, &item, int(limit)+1-headerBytes)
			ended, cancelExecution := context.WithCancel(context.Background())
			cancelExecution()
			cutoff, cancelCutoff := context.WithCancel(testwait.Context(t))
			defer cancelCutoff()
			release := hold.HoldStalledWrite(t, conn)
			defer release()
			if t.Failed() {
				return
			}
			var owner duty.Work
			invocations := make(chan uint64, 1)
			callerReturned := make(chan struct{})
			published := startHeldCall(func() error {
				defer close(callerReturned)
				value, answered, err := BoundedRetained(cutoff, ended, &owner, func(ctx context.Context) (int, error) {
					invocations <- goroutinetest.ID()
					return 0, path.publish(ctx, client, item)
				})
				if value != 0 || !answered {
					return fmt.Errorf("the retained publish returned %d, %t, %v, want its actual size answer", value, answered, err)
				}
				return err
			})
			t.Cleanup(func() {
				cancelCutoff()
				release()
				owner.Stop()
				testwait.ReceiveInCleanup(t, "the retained publish caller to return after releasing the writer", callerReturned)
				_, idle := callExitClose(t, owner.Wait)
				testwait.ReceiveInCleanup(t, "the retained publish owner to finish its released work", idle)
			})
			invocation := testwait.Receive(t, "the actual publish invocation to start", invocations)
			err, answered := testwait.Within(published.answer, time.Second)
			if !answered {
				t.Fatal("the oversized publish did not answer within one second while the real transport writer remained held")
			}
			var refusal *MessageTooLargeError
			if !errors.As(err, &refusal) || refusal.Size != limit+1 || refusal.Data != 0 || refusal.MaxPayload != limit ||
				!errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
				t.Fatalf("the oversized publish returned %v, want a physical refusal of %d bytes against the cached limit %d", err, limit+1, limit)
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrReconnecting) ||
				errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrUnacknowledged) || errors.Is(err, ErrPublishUnconfirmed) {
				t.Fatalf("the physical refusal was replaced or combined with cancellation or a transport result: %v", err)
			}
			wantDiagnostic := fmt.Sprintf("%s: a message of %d bytes, its headers included, against the server's max payload of %d bytes", ErrTooLarge, limit+1, limit)
			if err.Error() != wantDiagnostic {
				t.Errorf("the physical refusal says %q, want %q", err, wantDiagnostic)
			}
			testnats.RequireLockHeld(t, conn)
			owner.Stop()
			_, waited := callExitClose(t, owner.Wait)
			t.Cleanup(func() {
				release()
				testwait.ReceiveInCleanup(t, "the canonical owner Wait to return after cleanup releases the writer", waited)
			})
			if _, returned := testwait.Within(waited, time.Second); !returned {
				t.Fatal("the canonical owner Wait did not return within one second while the actual NATS writer remained held; the payload lookup left work behind")
			}
			testwait.Eventually(t, "the actual retained publish invocation to return without releasing the transport writer", func() bool {
				return !goroutinetest.Live(invocation)
			})
			testwait.Receive(t, "the actual bounded publish caller to return while the writer is held", callerReturned)
			if err := owner.WaitContext(ended); err != nil {
				t.Errorf("the owner stayed busy after its canonical Wait returned: %v", err)
			}
			for _, reader := range goroutinetest.Running("(*Conn).MaxPayload(") {
				trace, live := goroutinetest.Trace(reader)
				if live && strings.Contains(trace, fmt.Sprintf(" in goroutine %d\n", invocation)) {
					t.Errorf("the returned publish invocation left an actual MaxPayload reader behind:\n%s", trace)
				}
			}
			testnats.RequireLockHeld(t, conn)
		})
	}
}

func TestPayloadChecksUseReloadedInfoInsteadOfStaleCache(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                      string
		initial, live, stale, cap int64
		bound                     int
	}{
		{"increased_INFO_stale_low", 4096, 8192, 2048, 0, 8192},
		{"decreased_INFO_stale_high", 8192, 4096, 16384, 0, 4096},
		{"cap_below_increased_INFO", 4096, 8192, 16384, 6144, 6144},
		{"decreased_INFO_below_cap", 8192, 4096, 16384, 6144, 4096},
	} {
		t.Run(row.name, func(t *testing.T) {
			config := func(limit int64) string {
				return fmt.Sprintf("server_name: payload-info\nmax_payload: %d\ncluster {\nname: payload-info\nlisten: '127.0.0.1:-1'\npool_size: -1\n}\n", limit)
			}
			server, url := testnats.StartConfig(t, config(row.initial), nil, true)
			client, err := Connect([]string{url}, WithStreamSubjectsRefresh(time.Hour), WithMaxPayloadCap(row.cap))
			if err != nil {
				t.Fatalf("connect the payload-check client: %v", err)
			}
			t.Cleanup(client.Close)
			conn := client.Connection()
			if limit := conn.MaxPayload(); limit != row.initial {
				t.Fatalf("the initial physical INFO limit is %d, want %d", limit, row.initial)
			}
			beforeReload := conn.Stats().Reconnects
			client.connFlagMu.Lock()
			defer client.connFlagMu.Unlock()
			client.maxPayload.Store(row.stale)
			if err := server.Reload(t, config(row.live)); err != nil {
				t.Fatalf("reload the real NATS payload limit: %v", err)
			}
			peer, _ := testnats.StartConfig(t, fmt.Sprintf("server_name: payload-info-peer\ncluster {\nname: payload-info\nlisten: '127.0.0.1:-1'\npool_size: -1\nroutes: [%q]\n}\n", server.RouteURL(t)), nil, true)
			testwait.Until(t, "the physical connection to consume the reloaded INFO payload limit", func() (int64, bool) {
				limit := conn.MaxPayload()
				return limit, limit == row.live
			})
			if reconnects := conn.Stats().Reconnects; reconnects != beforeReload || client.Connection() != conn {
				t.Fatalf("the INFO reload reconnected or replaced the client: reconnects %d to %d", beforeReload, reconnects)
			}
			if cached := client.maxPayload.Load(); cached != row.stale {
				t.Fatalf("the stale-cache control changed to %d, want %d", cached, row.stale)
			}
			before := conn.Stats().OutMsgs
			if limit, answered := client.MaxPayload(testwait.Context(t)); !answered || limit != row.live {
				t.Errorf("the bounded live payload read returned (%d, %t), want (%d, true)", limit, answered, row.live)
			}
			if limit := client.PayloadLimit(); limit != int64(row.bound) {
				t.Errorf("the payload limit after INFO reload is %d, want %d", limit, row.bound)
			}
			const topic = contracts.RoleTopicPrefix + "reloaded-payload-limit"
			for _, size := range []int{row.bound, row.bound + 1} {
				item := sizeEnvelope(topic, "p")
				_ = sizeEnvelopeJSON(t, &item, size)
				err := client.TooLargeToPublish(item)
				if size == row.bound {
					if err != nil {
						t.Errorf("the %d-byte core envelope at the live/capped bound was refused: %v", size, err)
					}
					continue
				}
				var refusal *MessageTooLargeError
				if !errors.As(err, &refusal) || refusal.Size != int64(row.bound+1) || refusal.Data != 0 || refusal.MaxPayload != int64(row.bound) ||
					!errors.Is(err, ErrTooLarge) || !errors.Is(err, ErrRefused) {
					t.Errorf("the %d-byte core envelope returned %v, want a physical refusal against %d", size, err, row.bound)
					continue
				}
				wantDiagnostic := fmt.Sprintf("%s: a message of %d bytes, its headers included, against the server's max payload of %d bytes", ErrTooLarge, row.bound+1, row.bound)
				if err.Error() != wantDiagnostic {
					t.Errorf("the reloaded-limit refusal says %q, want %q", err, wantDiagnostic)
				}
			}
			if sent := conn.Stats().OutMsgs - before; sent != 0 {
				t.Errorf("the live payload reads and size checks sent %d messages, want none", sent)
			}
			if err := server.Reload(t, config(row.initial)); err != nil {
				t.Fatalf("roll the real NATS payload limit back: %v", err)
			}
			peer.Stop(t)
			testwait.Until(t, "the same connection to consume INFO after rolling the payload limit back", func() (int64, bool) {
				limit := conn.MaxPayload()
				return limit, limit == row.initial
			})
			if limit, answered := client.MaxPayload(testwait.Context(t)); !answered || limit != row.initial {
				t.Errorf("the bounded live read after rollback returned (%d, %t), want (%d, true)", limit, answered, row.initial)
			}
			if reconnects := conn.Stats().Reconnects; reconnects != beforeReload || client.Connection() != conn {
				t.Errorf("the INFO rollback reconnected or replaced the client: reconnects %d to %d", beforeReload, reconnects)
			}
			if cached := client.maxPayload.Load(); cached != row.stale {
				t.Errorf("the stale-cache control after rollback changed to %d, want %d", cached, row.stale)
			}
		})
	}
}
