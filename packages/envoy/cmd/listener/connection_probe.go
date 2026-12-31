package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/nats-io/nats.go"
)

const (
	sessionStateConnected  = listenerwire.SendConnected
	sessionStateStopped    = listenerwire.SendStopped
	sessionStateNoReceiver = listenerwire.SendNoReceiver
)

const connectionProbeTimeout = 1 * time.Second

func probeSessionConnection(ctx context.Context, c clock.Clock, client *bus.Client, sessionID string, logger *logging.Logger) bool {
	probeCtx, cancel := c.WithTimeout(ctx, connectionProbeTimeout)
	defer cancel()
	reply := bus.SessionReplySubject(client.Connection().NewInbox(), sessionID)
	_, err := client.RequestCore(probeCtx, bus.DeliverSubject(sessionID), reply, nats.Header{bus.ConnectionProbeHeader: []string{"1"}})
	switch {
	case err == nil, errors.Is(err, context.DeadlineExceeded):
		return true
	case errors.Is(err, nats.ErrNoResponders):
		return false
	default:
		logger.Warn("listener connection probe did not complete; the session counts as connected",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return true
	}
}
