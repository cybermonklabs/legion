package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
)

const (
	sessionStateConnected  = "connected"
	sessionStateStopped    = "stopped"
	sessionStateNoReceiver = "no_receiver"
)

const connectionProbeTimeout = 1 * time.Second

func probeSessionConnection(ctx context.Context, c clock.Clock, client *bus.Client, sessionID string, binding *session.EdgeBinding, logger *logging.Logger) bool {
	probeCtx, cancel := c.WithTimeout(ctx, sendRequestBound(connectionProbeTimeout))
	defer cancel()
	reply := bus.SessionReplySubject(client.Connection().NewInbox(), sessionID)
	subject, err := deliverySubjectOf(sessionID, binding)
	if err != nil {
		return false
	}
	_, err = client.RequestCore(probeCtx, subject, reply, nats.Header{bus.ConnectionProbeHeader: []string{"1"}})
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
