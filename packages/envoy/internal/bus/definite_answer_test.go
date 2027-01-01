//go:build testhooks

package bus

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heardSend struct {
	name    string
	options func(t *testing.T) []ConnectOption
	start   func(t *testing.T, w *window, timeout time.Duration) (hear func(), answer <-chan error)
}

func heldRequestFlush(t *testing.T) []ConnectOption {
	released := make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(released) }))
	return []ConnectOption{WithBeforeRequestFlush(func() { <-released })}
}

func noSendOptions(*testing.T) []ConnectOption { return nil }

func heardWindowRequest() heardSend {
	return heardSend{
		name:    "a window request",
		options: heldRequestFlush,
		start: func(_ *testing.T, w *window, timeout time.Duration) (func(), <-chan error) {
			item := internalBatchItems()[0]
			answer := w.Request(item.Topic, item, RequestOptions{MsgID: StoredMsgID(item), Timeout: timeout})
			return func() { hearPublishRefusal(w.conn, permissionsViolationOf(item.Topic)) }, answer
		},
	}
}

func heardWindowPublish() heardSend {
	return heardSend{
		name:    "a window publish",
		options: noSendOptions,
		start: func(_ *testing.T, w *window, _ time.Duration) (func(), <-chan error) {
			item := internalBatchItems()[0]
			answer := w.PublishAsync(item)
			return func() { hearPublishRefusal(w.conn, permissionsViolationOf(item.Topic)) }, answer
		},
	}
}

func heardStoredForward() heardSend {
	return heardSend{
		name:    "a stored forward",
		options: noSendOptions,
		start: func(t *testing.T, w *window, timeout time.Duration) (func(), <-chan error) {
			item := internalBatchItems()[0]
			pending, err := w.client.StartRequestStoredTo(item.Topic, item, StoredMsgID(item), timeout, Keep{})
			if err != nil {
				t.Fatalf("control: the forward answered %v at its send, want it pending", err)
			}
			answer := make(chan error, 1)
			return func() {
				pending.sent.arm()
				hearPublishRefusal(pending.watch.conn, permissionsViolationOf(item.Topic))
				go func() {
					ack, err := pending.Wait()
					if err == nil && ack.Sequence != 1 {
						err = fmt.Errorf("the stream acknowledged sequence %d, want 1", ack.Sequence)
					}
					answer <- err
				}()
			}, answer
		},
	}
}

func TestAnOriginalAcknowledgementWinsWhileADefiniteRepeatWaits(t *testing.T) {
	t.Parallel()
	for _, row := range []heardSend{heardWindowRequest(), heardWindowPublish(), heardStoredForward()} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w, proxy := pinnedThroughProxy(t, row.options(t)...)
			held := proxy.WithholdPublishAck(Stream, 1)
			defer held.Release()
			dialing := make(chan struct{}, 1)
			dialIn := func(ctx context.Context) {
				select {
				case dialing <- struct{}{}:
				default:
				}
				<-ctx.Done()
			}
			w.client.definiteDialIn.Store(&dialIn)
			hear, answer := row.start(t, w, publishAcknowledgementTimeout)
			testwait.Receive(t, "the stream's acknowledgement of "+row.name+" to be held", held.Held())
			hear()
			testwait.Receive(t, "the repeat for a definite answer to begin its dial", dialing)
			held.Release()
			if err := testwait.Receive(t, "the answer of "+row.name, answer); err != nil {
				t.Fatalf("%s that heard a refusal of its subject answered %v, want the original's acknowledgement, which came while the repeat waited for its dial", row.name, err)
			}
		})
	}
}

func TestADefiniteWindowAcknowledgementIsTimedBeforeConnectionClose(t *testing.T) {
	t.Parallel()
	for _, row := range []heardSend{heardWindowRequest(), heardWindowPublish()} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			window := clocktest.New(time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC))
			w, proxy := pinnedThroughProxy(t, append(row.options(t), WithWindowClock(window))...)
			held := proxy.WithholdPublishAck(Stream, 1)
			defer held.Release()
			closing, closed := make(chan struct{}, 1), make(chan struct{})
			releaseClose := sync.OnceFunc(func() { close(closed) })
			t.Cleanup(releaseClose)
			closeHeld := func(*nats.Conn) {
				select {
				case closing <- struct{}{}:
				default:
				}
				<-closed
			}
			w.client.definiteClose.Store(&closeHeld)
			hear, answer := row.start(t, w, time.Minute)
			testwait.Receive(t, "the stream's acknowledgement of "+row.name+" to be held", held.Held())
			held.Drop()
			hear()
			testwait.Receive(t, "the close of the connection for a definite answer to be held", closing)
			read := window.Now()
			window.Advance(7 * time.Second)
			releaseClose()
			if err := testwait.Receive(t, "the answer of "+row.name, answer); err != nil {
				t.Fatalf("%s that heard a refusal of its subject answered %v, want the definite answer's acknowledgement", row.name, err)
			}
			if got := w.AcknowledgedAt(answer); !got.Equal(read) {
				t.Fatalf("%s has the time %v, want %v, when the bus read the definite answer, not when the connection for it closed", row.name, got, read)
			}
		})
	}
}
