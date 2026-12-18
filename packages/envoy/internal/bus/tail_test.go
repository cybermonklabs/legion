package bus_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEndingATailReleasesItsSubjectAcrossConnectionRecovery(t *testing.T) {
	t.Parallel()
	_, uri := startNATS(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer client.Close()
	first, endFirst := context.WithCancel(testwait.Context(t))
	defer endFirst()
	if err := client.TailEnvelopes(first, "notifications.role.tail-first", func(string, map[string][]string, []byte) {}); err != nil {
		t.Fatalf("start first tail: %v", err)
	}
	endFirst()

	second, endSecond := context.WithCancel(testwait.Context(t))
	defer endSecond()
	var received atomic.Int32
	testwait.Until(t, "a canceled tail to release its subject", func() (error, bool) {
		err := client.TailEnvelopes(second, "notifications.role.tail-second", func(subject string, header map[string][]string, data []byte) {
			if subject == "notifications.role.tail-second" && string(data) == "after recovery" {
				received.Add(1)
			}
		})
		return err, err == nil
	})
	old := client.Connection()
	old.Close()
	testwait.Until(t, "the live tail to recover on a replacement connection", func() (bool, bool) {
		ready := client.Connection() != old && client.CoreSubOK()
		return ready, ready
	})
	publisher := testnats.Connect(t, uri)
	if err := publisher.Publish("notifications.role.tail-second", []byte("after recovery")); err != nil {
		t.Fatalf("publish after recovery: %v", err)
	}
	if err := publisher.Flush(); err != nil {
		t.Fatalf("flush after recovery: %v", err)
	}
	testwait.Until(t, "the recovered tail to deliver the message", func() (int32, bool) {
		n := received.Load()
		return n, n == 1
	})
	endSecond()
	third, endThird := context.WithCancel(testwait.Context(t))
	defer endThird()
	testwait.Until(t, "the canceled recovered tail to release its registration", func() (error, bool) {
		err := client.TailEnvelopes(third, "notifications.role.tail-third", func(string, map[string][]string, []byte) {})
		return err, err == nil
	})
}

func TestClosingATailUnsubscribesBeforeItsConnectionEnds(t *testing.T) {
	t.Parallel()
	for _, cancelFirst := range []bool{false, true} {
		name := "while tailing"
		if cancelFirst {
			name = "immediately after cancellation"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, uri := startNATS(t)
			var mu sync.Mutex
			var operations []testnats.ProxyOperation
			proxy := testnats.StartProxy(t, uri, testnats.WithOperationRecorder(func(operation testnats.ProxyOperation) {
				if operation.Direction == testnats.FromClient {
					mu.Lock()
					operations = append(operations, operation)
					mu.Unlock()
				}
			}))
			client, err := bus.Connect([]string{proxy.URL()}, bus.Answered(t)...)
			if err != nil {
				t.Fatalf("connect tail: %v", err)
			}
			defer client.Close()
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			const subject = "notifications.role.tail-close"
			if err := client.TailEnvelopes(ctx, subject, func(string, map[string][]string, []byte) {}); err != nil {
				t.Fatalf("start tail: %v", err)
			}
			mu.Lock()
			index := slices.IndexFunc(operations, func(operation testnats.ProxyOperation) bool {
				return operation.Verb == "SUB" && operation.Subject == subject
			})
			if index < 0 {
				mu.Unlock()
				t.Fatal("the recorder saw no tail subscription")
			}
			subscription := operations[index]
			mu.Unlock()
			if cancelFirst {
				cancel()
			}
			client.Close()
			testwait.Until(t, "the proxy to finish relaying the tail's closed connection", func() (int, bool) {
				connections := server.Connections(t)
				open := 0
				for _, connection := range connections {
					if connection.Stop == nil {
						open++
					}
				}
				return open, len(connections) > 0 && open == 0
			})
			mu.Lock()
			defer mu.Unlock()
			unsubscribes := 0
			for _, operation := range operations {
				if operation.Connection == subscription.Connection && operation.Verb == "UNSUB" && operation.SID == subscription.SID {
					if operation.Max != "" {
						t.Errorf("the tail's UNSUB carries a maximum %q, want an immediate unsubscribe", operation.Max)
					}
					unsubscribes++
				}
			}
			if unsubscribes != 1 {
				t.Fatalf("the closed connection %d sent %d UNSUBs for tail SID %s, want exactly one before it ended; operations: %+v",
					subscription.Connection, unsubscribes, subscription.SID, operations)
			}
		})
	}
}
