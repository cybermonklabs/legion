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
)

const (
	sessionStateConnected  = "connected"
	sessionStateStopped    = "stopped"
	sessionStateNoReceiver = "no_receiver"
)

const connectionProbeTimeout = 1 * time.Second

type coreRequester interface {
	NewInbox() string
	RequestCore(ctx context.Context, subject, reply string, header nats.Header) (*nats.Msg, error)
}

// probeSessionConnection asks over the connection of the session consumers: a session's grant answers
// only under nats.go's default inbox prefix (bus.SessionReplies), which the main connection does not
// have, and a refused answer reads here as a session that is connected and slow.
func probeSessionConnection(ctx context.Context, c clock.Clock, client coreRequester, sessionID string, logger *logging.Logger) bool {
	probeCtx, cancel := c.WithTimeout(ctx, sendRequestBound(connectionProbeTimeout))
	defer cancel()
	reply := bus.SessionReplySubject(client.NewInbox(), sessionID)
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
