package supervise

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// registerShim connects a shim to h's claim through a real stream.Listener on ctx, as the daemon
// would: the listener resolves bootToken to h's claim at its current generation, with rpcTimeout
// as the stream's RPC timeout (stream.Options.RPCTimeout); the shim's socket sends the hello and
// reads its answer; and the stream's connection, once the listener has registered it, is the one
// the Machine prompts through (h.conns). It answers the listener, that connection and the shim's
// end of the socket.
func registerShim(t *testing.T, ctx context.Context, h *harness, rpcTimeout time.Duration, bootToken string) (*stream.Listener, runtime.Conn, net.Conn) {
	t.Helper()
	generation := h.generation()
	listener, err := stream.Listen(ctx, "tcp://127.0.0.1:0", func(token string) (claim.Token, uint64, bool, bool, error) {
		return h.token, generation, false, token == bootToken, nil
	}, stream.Options{RPCTimeout: rpcTimeout, Log: h.deps.Log})
	if err != nil {
		t.Fatal(err)
	}
	shim, err := net.DialTimeout("tcp", strings.TrimPrefix(listener.Addr(), "tcp://"), helperWait(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = shim.Close() })
	if err := shimwire.NewWriter(shim).WriteFrame(shimwire.Hello2{BootToken: bootToken}); err != nil {
		t.Fatal(err)
	}
	if _, err := shimwire.NewReader(shim).ReadLine(); err != nil {
		t.Fatal(err)
	}
	testwait.ReceiveWithin(t, helperWait(t), "stream hello", "the stream did not register", listener.Events())
	conn, err := listener.Await(ctx, h.token)
	if err != nil {
		t.Fatal(err)
	}
	h.conns.Register(h.token, conn)
	return listener, conn, shim
}

// superviseEventOf is the Machine's event for a stream event, field for field as the daemon's
// supervisor maps it (superviseEvent in internal/daemon, which this package cannot import, since
// internal/daemon imports it), for the four kinds the tests over a real stream hand a Machine: a
// turn's start and end, a prompt's result and a late refusal. It is false for any other. It is a
// copy: TestEveryStreamEventMapsToItsSuperviseEvent checks the daemon's mapping, send ids
// included, and nothing checks that the two agree.
func superviseEventOf(event stream.Event) (Event, bool) {
	switch ev := event.(type) {
	case stream.TurnStart:
		return StreamTurnStart{Claim: ev.Claim, DeliveryID: ev.DeliveryID}, true
	case stream.TurnEnd:
		return StreamTurnEnd{Claim: ev.Claim}, true
	case stream.PromptResult:
		return StreamPromptResult{Claim: ev.Claim, DeliveryID: ev.DeliveryID, SendID: ev.SendID,
			AgentInvoked: ev.AgentInvoked, Status: ev.Status, Error: ev.Error, Retryable: ev.Retryable,
			HTTPStatus: ev.HTTPStatus, Provider: ev.Provider, Model: ev.Model, Code: ev.Code, Outcome: ev.Outcome,
			TurnSequence: ev.TurnSequence}, true
	case stream.LateRefusal:
		return StreamLateRefusal{Claim: ev.Claim, DeliveryID: ev.DeliveryID, SendID: ev.SendID, Error: ev.Error,
			Outcome: ev.Outcome, Replayed: ev.Replayed, Unanswered: ev.Unanswered, ConnSequence: ev.ConnSequence}, true
	}
	return nil, false
}
