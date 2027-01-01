package main

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const (
	laneRefusedRelay        = "relay"
	laneRefusedDurable      = "durable"
	laneRefusedHandover     = "handover"
	laneRefusedSocketNotice = "socket_notice"
)

const relayLaneReReadWait = 2 * time.Second

const (
	laneReadAgainLine   = "listener could not read a lane message again by its sequence; the stream delivers it again"
	laneReadGivenUpLine = "listener could not read a lane message again by its sequence; the durable path gives it up without waking the session; its own consumer can deliver it when the session runs"
)

func newLaneRefusedCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_lane_messages_refused_total",
		"Messages stored on the broker's lane or the notice lane refused by reason and path. Reasons: lane_header_block for a header block not in the form JetStream reads (a line not ended by CRLF or holding a bare CR, a status line other than NATS/1.0, a header line with no colon, no empty line or bytes after it, or the bytes of Nats-Msg-Id anywhere but as the name of one line); lane_direct_get for direct-get reply headers; lane_message_id for a missing ID or one outside the lane's writer forms. Paths: relay and durable for acknowledged refusals, handover for each pass that skips a refused message, and socket_notice for a notice answered done.")
}

func laneRefusal(reason string) bool {
	return slices.Contains(copyrules.LaneRefusals(), reason)
}

func laneSession(subject string) (string, bool) {
	if !copyrules.OnEnvoyLane(subject) {
		return "", false
	}
	form, ok := contracts.PerSessionFormOf(subject)
	return form.Session, ok
}

func (cfg listenerDeliveryHandlerConfig) laneReader() storedReader {
	if cfg.storedReader != nil {
		return cfg.storedReader
	}
	return cfg.client
}

func (m *sessionRelays) laneVerdict(ctx context.Context, sessionID string, msg bus.SessionMessage) frameVerdict {
	if session, onLane := laneSession(msg.Subject); !onLane || session != sessionID {
		return framePasses()
	}
	readCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayLaneReReadWait)
	defer cancel()
	stored, err := storedMessageOn(readCtx, m.cfg.laneReader(), msg.Subject, msg.StreamSeq)
	if err != nil {
		m.logger.Warn("listener could not read a lane frame again by its sequence; it gives the frame back, to be judged at its redelivery",
			slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.Uint64("stream_seq", msg.StreamSeq), slog.String("error", err.Error()))
		return frameGivesBack()
	}
	if reason := copyrules.LaneMessageRefusal(stored.Subject, stored.HeaderBlock); reason != "" {
		return frameDrops(reason)
	}
	return framePasses()
}

func durableLaneRefused(cfg listenerDeliveryHandlerConfig, message deliveryMessage) bool {
	session, onLane := laneSession(message.subject)
	if !onLane {
		return false
	}
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), deliverySessionReadBound())
	defer cancel()
	stored, err := storedMessageOn(ctx, cfg.laneReader(), message.subject, message.storedSeq())
	if err != nil {
		unread := []slog.Attr{slog.String("session_id", session), slog.String("subject", message.subject),
			slog.Uint64("stream_seq", message.storedSeq()), slog.String("error", err.Error())}
		if message.metadata != nil && cfg.lastTry(message) {
			cfg.logger.Warn(laneReadGivenUpLine, unread...)
			message.answer(durableGiveUp, 0)
			return true
		}
		cfg.logger.Warn(laneReadAgainLine, unread...)
		cfg.messagesNAKed.Inc()
		message.finalize(true)
		return true
	}
	reason := copyrules.LaneMessageRefusal(stored.Subject, stored.HeaderBlock)
	if reason == "" {
		return false
	}
	refuseLaneMessage(cfg.laneRefused, cfg.logger, laneRefusedDurable, session, message.subject, reason)
	message.finalize(false)
	return true
}

func refuseLaneMessage(refused *metrics.Counter, logger *logging.Logger, path, sessionID, subject, reason string) {
	refused.Inc([2]string{"reason", reason}, [2]string{"path", path})
	logger.Info("listener refused a message on a lane: the lanes' rule applies only its writer's own message",
		slog.String("session_id", sessionID), slog.String("subject", subject), slog.String("reason", reason), slog.String("path", path))
}
