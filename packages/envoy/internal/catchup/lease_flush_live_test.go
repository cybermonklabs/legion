//go:build natslive

package catchup_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTwoSendsFlushOneAtATimeOnASendingConnection(t *testing.T) {
	var armed atomic.Bool
	entered := make(chan struct{}, 8)
	r := newSendingRig(t, testnats.AnswerCapped, catchup.Hooks{FlushHeld: func(context.Context, string) {
		if armed.Load() {
			entered <- struct{}{}
		}
	}}, nil)
	old := r.sender(t)
	sent := make(chan error, 2)
	for _, suffix := range []string{"serial-1", "serial-2"} {
		go func() {
			sent <- catchup.SendOnForTest(testwait.Context(t), r.p.service, old, bus.SubjectWrite{Subject: queuedReplies + "." + suffix, Data: []byte(suffix)})
		}()
	}
	for range 2 {
		if err := testwait.Receive(t, "a concurrent send", sent); err != nil {
			t.Fatal(err)
		}
	}
	pinged, release := r.wire.holdPongs()
	defer release()
	armed.Store(true)
	first := make(chan error, 1)
	go func() { first <- catchup.FlushSendingForTest(testwait.Context(t), r.p.service) }()
	testwait.Receive(t, "the first flush hook", entered)
	testwait.Receive(t, "the first flush PING", pinged)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	second := make(chan error, 1)
	go func() { second <- catchup.FlushSendingForTest(ctx, r.p.service) }()
	if err := testwait.Receive(t, "the canceled concurrent flush", second); !errors.Is(err, context.Canceled) {
		t.Errorf("concurrent flush answered %v, want context.Canceled", err)
	}
	select {
	case <-entered:
		t.Error("the second flush entered while the first PONG was held")
	default:
	}
	release()
	if err := testwait.Receive(t, "the first flush after concurrent cancellation", first); err == nil {
		t.Error("the canceled concurrent flush left the first flush running")
	}
	if old.Connected() {
		t.Error("the canceled concurrent flush left its connection open")
	}
}
