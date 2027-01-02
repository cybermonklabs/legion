package supervise

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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
