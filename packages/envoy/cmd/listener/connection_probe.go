package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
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
	_, err := client.RequestCore(probeCtx, &nats.Msg{Subject: bus.DeliverSubject(sessionID), Reply: reply, Header: nats.Header{bus.ConnectionProbeHeader: []string{"1"}}})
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
