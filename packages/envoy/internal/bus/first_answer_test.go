package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func oneSendAtATime(slotted bool) func(send func() (int, error)) (int, error) {
	if !slotted {
		return nil
	}
	slot := make(chan struct{}, 1)
	return func(send func() (int, error)) (int, error) {
		slot <- struct{}{}
		defer func() { <-slot }()
		return send()
	}
}

func TestAnAnswerCountsWhileAnotherSendIsOpen(t *testing.T) {
	t.Parallel()
	reply := reconnectingSend{refusal: nats.ErrStreamNotFound}
	for _, row := range []struct {
		name  string
		first time.Duration
		reply error
		want  int
		after time.Duration
	}{
		{"a late answer to the first send", time.Second, nil, 1, time.Second},
		{"the server's reply that a drop names ErrReconnecting", 0, reply, 0, firstReadLimit + bucketAppliedInterval},
	} {
		for _, slotted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, one send at a time %v", row.name, slotted), func(t *testing.T) {
				testwait.Bubble(t, func(t testing.TB) {
					ctx, cancel := context.WithTimeout(withReadLimit(context.Background()), 5*time.Second)
					defer cancel()
					end := make(chan struct{})
					defer synctest.Wait()
					defer close(end)
					var sent atomic.Int32
					began := time.Now()
					got, err := readAgainEach(ctx, slog.New(slog.DiscardHandler), "FIRST STREAM.INFO", readLimitOf(ctx), oneSendAtATime(slotted), func() (int, error) {
						switch send := int(sent.Add(1)); {
						case send == 1 && row.first > 0:
							time.Sleep(row.first)
							return send, nil
						case send == 2 && row.reply != nil:
							return 0, row.reply
						}
						<-end
						return 0, errors.New("the row ended")
					})
					if took := time.Since(began); got != row.want || !errors.Is(err, row.reply) || took != row.after || sent.Load() != 2 {
						t.Errorf("the read ended with %d and %v after %s and %d sends, want %d and %v after %s and 2 sends", got, err, took, sent.Load(), row.want, row.reply, row.after)
					}
				})
			})
		}
	}
}

func TestAnEarlierSendsAnswerCountsWhileARefusedResendWaitsForTheReconnect(t *testing.T) {
	t.Parallel()
	for _, slotted := range []bool{false, true} {
		t.Run(fmt.Sprintf("one send at a time %v", slotted), func(t *testing.T) {
			t.Parallel()
			client, hold := heldClient(t)
			t.Cleanup(hold.Restore)
			conn := client.Connection()
			reconnecting := conn.StatusChanged(nats.RECONNECTING)
			hold.Cut()
			testwait.Receive(t, "the client's RECONNECTING once the hold cut its connection", reconnecting)
			start := time.Now()
			fake := clocktest.New(start)
			ctx := startReads(t.Context(), fake)
			first, refused, answer := make(chan struct{}), make(chan struct{}), make(chan struct{})
			releaseAnswer := sync.OnceFunc(func() { close(answer) })
			defer releaseAnswer()
			var sent atomic.Int32
			var got int
			answers := runHeld(func() (err error) {
				got, err = readAgainEach(ctx, client.log(), "REFUSED STREAM.INFO", readLimitOf(ctx), oneSendAtATime(slotted), func() (int, error) {
					switch send := int(sent.Add(1)); send {
					case 1:
						close(first)
						<-answer
						return send, nil
					case 2:
						close(refused)
						return 0, reconnectingSend{refusal: nats.ErrReconnectBufExceeded, conn: conn}
					default:
						return send, nil
					}
				})
				return err
			})
			fake.AwaitArmedAt(t, "the first send's wait for its answer", start.Add(firstReadLimit))
			testwait.Receive(t, "the first send", first)
			fake.Set(start.Add(firstReadLimit))
			testwait.Receive(t, "the refused resend", refused)
			fake.AwaitArmedAt(t, "the refused resend's wait for the reconnect", start.Add(firstReadLimit+RequestTimeout))
			testwait.Quiet(t, "the read's answer", answers, outage, "the read waits for the reconnect or for the first send's answer, and neither has come")
			releaseAnswer()
			if err := testwait.Receive(t, "the first send's answer while the connection is still down", answers); err != nil || got != 1 || sent.Load() != 2 || conn.Status() == nats.CONNECTED {
				t.Fatalf("the read answered %d and %v after %d sends with the connection %s, want the first send's 1 after 2 with the connection still down", got, err, sent.Load(), conn.Status())
			}
		})
	}
}
