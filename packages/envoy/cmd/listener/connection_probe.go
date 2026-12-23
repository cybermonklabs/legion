package main

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	sessionStateConnected  = "connected"
	sessionStateStopped    = "stopped"
	sessionStateNoReceiver = "no_receiver"
)

const connectionProbeTimeout = 1 * time.Second

// relayProbe is what one probe of a session's relay subject heard (probeRelaySubject), or
// relayUnprobed where none was sent.
type relayProbe uint8

const (
	// relayUnprobed: no probe was sent.
	relayUnprobed relayProbe = iota
	// relayAnswered: a subscriber replied, as a plugin of the session does.
	relayAnswered
	// relaySilent: the server accepted the probe, and its own bound ended with no reply.
	relaySilent
	// relayNoResponders: no subscription on this server's cluster holds the subject.
	relayNoResponders
	// relayFailed: the probe was never published, or failed any other way, or its caller's
	// context ended before the probe's own bound did.
	relayFailed
)

func probeRelaySubject(ctx context.Context, c clock.Clock, client *bus.Client, request coreRequest, sessionID string) (relayProbe, error) {
	if request == nil {
		request = client.RequestCore
	}
	probeCtx, cancel := c.WithTimeout(ctx, sendRequestBound(connectionProbeTimeout))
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

// coreRequest is the request a connection probe sends, in bus.Client.RequestCore's shape. A test
// hands one to listenerDeps.probeRequest or listenerDeliveryHandlerConfig.probeRequest to fail a
// probe a way a live connection cannot be made to on cue: a reconnect, or a window that ends,
// after a route's other reads and before its probe is published.
type coreRequest func(ctx context.Context, subject, reply string, header nats.Header) (*nats.Msg, error)

// stampWhileProbing probes recipient's relay subject (probeRelaySubject) on a goroutine of its own
// while it stamps item with its sender's registration (senderStamp of stampSession), so the pair
// spend the one second they share of the send's budget (connectionProbeTimeout), and reports what
// the probe heard.
func stampWhileProbing(ctx context.Context, d *listenerDeps, recipient, stampSession string, item *contracts.Envelope) (relayProbe, error) {
	type probed struct {
		heard relayProbe
		err   error
	}
	done := make(chan probed, 1)
	go func() {
		heard, err := probeRelaySubject(ctx, d.clk(), d.client, d.probeRequest, recipient)
		done <- probed{heard, err}
	}()
	item.Sender = senderStamp(ctx, d.clk(), d.registry, d.sessions, stampSession)
	result := <-done
	return result.heard, result.err
}
