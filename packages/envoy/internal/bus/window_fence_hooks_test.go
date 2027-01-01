//go:build testhooks

package bus

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARefusalTheStopOvertakesAnswersTheStop(t *testing.T) {
	t.Parallel()
	client := fenceClient(t)
	for _, row := range []struct {
		name string
		late error
		open func() *window
	}{
		{"its fence", ErrReplyPathShut, func() *window {
			return client.fencedWindowUntil(nil, func() bool { return false })
		}},
		{"its deadline", ErrWindowDeadline, func() *window {
			deadline := time.Now()
			return client.WindowUntil(func() time.Time { return deadline }).(*window)
		}},
	} {
		for _, kind := range []struct {
			name string
			send func(w *window, item contracts.Envelope) <-chan error
		}{
			{"a single publish", func(w *window, item contracts.Envelope) <-chan error { return w.PublishAsync(item) }},
			{"a request", func(w *window, item contracts.Envelope) <-chan error {
				return w.Request(item.Topic, item, RequestOptions{MsgID: StoredMsgID(item)})
			}},
		} {
			t.Run(kind.name+" refused by "+row.name, func(t *testing.T) {
				for _, afterCheck := range []bool{false, true} {
					when := "before the final stopped check"
					if afterCheck {
						when = "after the final stopped check, before enqueue"
					}
					t.Run(when, func(t *testing.T) {
						w := row.open()
						stopped := make(chan struct{})
						stopOvertook := false
						stop := func() {
							ids := make(chan uint64, 1)
							go func() {
								ids <- goroutinetest.ID()
								w.Stop()
								close(stopped)
							}()
							id := testwait.Receive(t, "the id of the goroutine stopping the refused send", ids)
							stopOvertook = testwait.Until(t, "Stop to finish or wait for the refusal's enqueue", func() (bool, bool) {
								select {
								case <-stopped:
									return true, true
								default:
								}
								trace, live := goroutinetest.Trace(id)
								header, _, _ := strings.Cut(trace, "\n")
								return false, live && strings.Contains(header, "[sync.Mutex.Lock") && strings.Contains(trace, "bus.(*answerBook).stop(")
							})
						}
						if afterCheck {
							w.beforeRefusalEnqueue.Store(&stop)
						} else {
							w.beforeRefusal.Store(&stop)
						}
						answer := kind.send(w, internalBatchItems()[0])
						testwait.Receive(t, "Stop to finish before reading the refusal's answer", stopped)
						err := answeredAtOnce(t, kind.name, answer)
						want, absent := row.late, ErrWindowStopped
						if stopOvertook {
							want, absent = ErrWindowStopped, row.late
						}
						if !errors.Is(err, ErrUnsent) || !errors.Is(err, want) || errors.Is(err, absent) {
							t.Fatalf("%s refused by %s, with Stop returning before its enqueue %t, answered %v, want ErrUnsent wrapping %v and not %v", kind.name, row.name, stopOvertook, err, want, absent)
						}
					})
				}
			})
		}
	}
}
