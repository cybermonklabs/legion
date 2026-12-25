//go:build natslive

package catchup_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASendDecidesAfterItsLeaseWait(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var allow atomic.Bool
	allow.Store(true)
	r := newSendingRig(t, testnats.AnswerCapped, catchup.Hooks{SendHeld: func(ctx context.Context, _ bus.SubjectWrite) {
		once.Do(func() {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	}}, nil)
	r.sender(t)
	type result struct {
		sent bool
		err  error
	}
	answered := make(chan result, 1)
	go func() {
		sent, err := catchup.SendDecidedForTest(testwait.Context(t), r.p.service, bus.SubjectWrite{Subject: queuedReplies + ".decided", Data: []byte("withheld")}, func() (bus.SubjectWrite, bool, error) {
			return bus.SubjectWrite{}, allow.Load(), nil
		})
		answered <- result{sent, err}
	}()
	testwait.Receive(t, "the send held before its decision", entered)
	allow.Store(false)
	close(release)
	got := testwait.Receive(t, "the withheld decision", answered)
	if got.sent || got.err != nil {
		t.Fatalf("decision after lease wait sent=%t error=%v, want false and nil", got.sent, got.err)
	}
	for _, send := range r.wire.sent() {
		if send.subject == queuedReplies+".decided" {
			t.Errorf("withheld decision reached NATS on %s", send.name)
		}
	}
	sub, err := r.operator.SubscribeSync(queuedReplies + ".rebuilt")
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	if err := r.operator.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	sent, err := catchup.SendDecidedForTest(testwait.Context(t), r.p.service, bus.SubjectWrite{Subject: queuedReplies + ".stale", Data: []byte("stale")}, func() (bus.SubjectWrite, bool, error) {
		return bus.SubjectWrite{Subject: queuedReplies + ".rebuilt", Header: map[string][]string{"Lease-Decided": {"rebuilt"}}, Data: []byte("rebuilt")}, true, nil
	})
	if err != nil || !sent {
		t.Fatalf("rebuilt decision sent=%t error=%v, want true and nil", sent, err)
	}
	if err := catchup.FlushSendingForTest(testwait.Context(t), r.p.service); err != nil {
		t.Fatal(err)
	}
	rebuilt := false
	for _, send := range r.wire.sent() {
		if send.subject == queuedReplies+".rebuilt" {
			rebuilt = true
		}
	}
	if !rebuilt {
		t.Fatal("rebuilt decision handed no replacement write to NATS")
	}
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil || string(msg.Data) != "rebuilt" || msg.Header.Get("Lease-Decided") != "rebuilt" {
		t.Fatalf("rebuilt decision payload=%v error=%v", msg, err)
	}
}
