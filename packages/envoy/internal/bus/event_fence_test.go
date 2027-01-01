package bus

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEndEventsJoinsTheRunningCallbackWorkAndRefusesLaterEvents(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{testnats.URL(t)}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	entered := make(chan struct{})
	var runs atomic.Int32
	client.AddReconnectHook(func(ctx context.Context, _ *nats.Conn) error {
		if runs.Add(1) == 1 {
			close(entered)
		}
		<-ctx.Done()
		return context.Cause(ctx)
	})
	client.queueReconnect(client.Connection())
	testwait.Receive(t, "the reconnect callback work to run the hook", entered)
	testwait.Returns(t, "EndEvents to cancel the running hook and wait for its worker's return", client.EndEvents)
	var ran atomic.Bool
	if client.runEventWork(func(context.Context) { ran.Store(true) }) {
		t.Error("callback work was admitted after EndEvents")
	}
	client.queueReconnect(client.Connection())
	testwait.Returns(t, "every admitted callback worker to return", client.eventWork.Wait)
	if got := runs.Load(); got != 1 || ran.Load() {
		t.Fatalf("after EndEvents the hook had run %d time(s) and later callback work ran %t, want only the one cancelled run", got, ran.Load())
	}
}

func TestEndEventsReturnsWhileAStalledWriterHoldsTheConnectionLock(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	conn := client.Connection()
	entered, proceed := make(chan struct{}), make(chan struct{})
	var once sync.Once
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		once.Do(func() {
			close(entered)
			<-proceed
		})
		return nil
	})
	client.queueReconnect(conn)
	testwait.Receive(t, "the reconnect callback work to run the hook", entered)
	unlock := hold.HoldWriteLock(t, conn)
	t.Cleanup(unlock)
	close(proceed)
	testwait.Until(t, "the hook run's superseded check to wait for the held connection lock", func() (string, bool) {
		for _, trace := range goroutinetest.Traces() {
			if strings.Contains(trace, ".RunEnded(") && strings.Contains(trace, ".runSuperseded(") {
				return trace, true
			}
		}
		return "no hook run reads its connection's status", false
	})
	testwait.Returns(t, "EndEvents to return while a stalled writer holds the connection lock", client.EndEvents)
	testnats.RequireLockHeld(t, conn)
	unlock()
}

func TestARefusalWatchedCallAnswersItsContextsEndWhileItsSendIsHeld(t *testing.T) {
	t.Parallel()
	client := exitCloseClient(t, testnats.URL(t))
	held := make(chan struct{})
	releaseSend := sync.OnceFunc(func() { close(held) })
	t.Cleanup(releaseSend)
	ctx, cancel := context.WithCancel(t.Context())
	answered := make(chan error, 1)
	go func() {
		_, err := refusedBy(ctx, client, client.Connection(), []string{jsAPI("STREAM.INFO", "KV_refusal_held")}, func() (int, error) {
			<-held
			return 1, nil
		})
		answered <- err
	}()
	cancel()
	if err := testwait.Receive(t, "the refusal-watched call to answer its context's end while its send is held", answered); !errors.Is(err, context.Canceled) {
		t.Fatalf("a refusal-watched call whose context ended answered %v, want context.Canceled", err)
	}
	releaseSend()
}
