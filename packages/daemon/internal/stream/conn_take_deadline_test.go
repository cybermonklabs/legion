package stream

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOrderedGetStateCanOutlastTheConnectionRPCTimeout(t *testing.T) {
	t.Parallel()
	h := startListener(t, harnessOptions{rpcTimeout: 250 * time.Millisecond})
	p := h.connect(testToken)
	ctx := testwait.Context(t)
	request, ordered := h.getTakeState(ctx, p)

	// The plain request starts later. When its RPC timeout passes, the earlier ordered
	// request has waited longer than that timeout but is still within its caller's bound.
	conn := h.conn()
	plain := async(func() error { _, err := conn.GetState(ctx); return err })
	p.expect(shimwire.TypeGetState)
	if err := awaitResult(t, plain); !errors.Is(err, runtime.ErrNoAnswer) {
		t.Fatalf("plain GetState = %v, want the connection's RPC timeout", err)
	}
	p.send(answerState(t, request))
	if err := awaitResult(t, ordered); err != nil {
		t.Fatalf("ordered GetState returned before its caller's bound: %v", err)
	}
	if got, want := h.next(), (TurnAnswered{Claim: testClaim, Ask: request.ID}); got != want {
		t.Fatalf("event = %#v, want %#v", got, want)
	}
}
