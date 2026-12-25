//go:build natslive

package catchup_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type heldRequestHistory struct {
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (h *heldRequestHistory) ReadProfile(ctx context.Context, _ string) (catchup.ProfileReading, error) {
	if h.armed.CompareAndSwap(true, false) {
		close(h.entered)
		select {
		case <-h.release:
		case <-ctx.Done():
			return catchup.ProfileReading{}, ctx.Err()
		}
	}
	return catchuptest.CreatedNative(), nil
}

func requestKeepsItsPin(t *testing.T, part bool) {
	t.Helper()
	r := newRig(t, rigConfig{})
	history := &heldRequestHistory{entered: make(chan struct{}), release: make(chan struct{})}
	a := r.start("a", 0, replicaConfig{histories: history})
	release := sync.OnceFunc(func() { close(history.release) })
	t.Cleanup(release)
	c := r.contextOf(1, rigSession, 0)
	original := catchup.PinnedClientForTest(a.service)
	before := r.writer.Head(c.sid, c.ctx)
	request := c.registerRequest(alphaTopic)
	body := encode(t, request)
	text, err := listenerwire.EncodeCatchupTopicText(alphaTopic)
	if err != nil {
		t.Fatal(err)
	}
	if part {
		body, err = native.EncodeContextPartRequest(native.ContextPartRequest{Change: request.Change, Items: []native.ContextPartItem{{Kind: native.ContextPartTopicText, Bytes: text}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	history.armed.Store(true)
	answer := make(chan asked[[]byte], 1)
	ctx := testnats.Context(t)
	go func() {
		msg, err := c.conn.RequestWithContext(ctx, c.subject(listenerwire.CatchupVerbRegister), body)
		if err != nil {
			answer <- asked[[]byte]{err: err}
			return
		}
		answer <- asked[[]byte]{answer: msg.Data}
	}()
	testwait.Receive(t, "the history read after the request's hold read", history.entered)
	a.pinned.Cut()
	a.pinned.Restore()
	testwait.Until(t, "the replacement pinned connection", func() (bool, bool) {
		current := catchup.PinnedClientForTest(a.service)
		replaced := current != nil && current != original && current.Connected()
		return replaced, replaced
	})
	release()
	got := testwait.Receive(t, "the request held across the pin replacement", answer)
	if got.err != nil {
		t.Fatal(got.err)
	}
	refusal, err := native.DecodeContextRefusal(got.answer)
	if err != nil || refusal.Refused != native.ContextRefusalUnavailable || refusal.RetryAfterMs == 0 {
		t.Errorf("the request across two pinned connections answered %q (%v), want unavailable", got.answer, err)
	}
	if after := r.writer.Head(c.sid, c.ctx); after.Revision != before.Revision {
		t.Errorf("the request whose hold read used the ended connection moved its head from %d to %d", before.Revision, after.Revision)
	}
	if part {
		sendContextPart(c, listenerwire.CatchupVerbRegister, request.Change, native.ContextPartItem{Kind: native.ContextPartTopicText, Bytes: text})
		if h := r.writer.Head(c.sid, c.ctx); h.Creation == nil {
			t.Fatalf("the part retried on the replacement left %+v, want its creation record", h)
		}
	} else {
		c.registered(alphaTopic)
	}
}

func TestAPartRequestKeepsThePinItReadItsHoldOn(t *testing.T) {
	requestKeepsItsPin(t, true)
}

func TestARegistrationKeepsThePinItReadItsHoldOn(t *testing.T) {
	requestKeepsItsPin(t, false)
}
