package main

import (
	"context"
	"errors"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/nats-io/nats.go"
)

const (
	sessionStateConnected  = listenerwire.SendConnected
	sessionStateStopped    = listenerwire.SendStopped
	sessionStateNoReceiver = listenerwire.SendNoReceiver
)

const connectionProbeTimeout = 1 * time.Second

type relayProbe uint8

const (
	relayUnprobed relayProbe = iota
	relayAnswered
	relaySilent
	relayNoResponders
	relayFailed
)

func probeRelaySubject(ctx context.Context, c clock.Clock, client *bus.Client, request coreRequest, sessionID string) (relayProbe, error) {
	if request == nil {
		request = client.RequestCore
	}
	probeCtx, cancel := c.WithTimeout(ctx, connectionProbeTimeout)
	defer cancel()
	reply := bus.SessionReplySubject(client.Connection().NewInbox(), sessionID)
	_, err := request(probeCtx, bus.DeliverSubject(sessionID), reply, nats.Header{bus.ConnectionProbeHeader: []string{"1"}})
	switch {
	case err == nil:
		return relayAnswered, nil
	case errors.Is(err, nats.ErrNoResponders):
		return relayNoResponders, nil
	case errors.Is(err, bus.ErrNoReply) && ctx.Err() == nil:
		return relaySilent, nil
	default:
		return relayFailed, err
	}
}

type coreRequest func(ctx context.Context, subject, reply string, header nats.Header) (*nats.Msg, error)

func stampWhileProbing(ctx context.Context, d *listenerDeps, recipient, stampSession string, item *contracts.Envelope, readers ...string) (relayProbe, error) {
	type probed struct {
		heard relayProbe
		err   error
	}
	done := make(chan probed, 1)
	go func() {
		heard, err := probeRelaySubject(ctx, d.clk(), d.client, d.probeRequest, recipient)
		done <- probed{heard, err}
	}()
	item.Sender = senderStamp(ctx, d.clk(), d.registry, d.sessions, stampSession, readers...)
	result := <-done
	return result.heard, result.err
}
