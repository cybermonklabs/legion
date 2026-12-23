package main

// The relay loop and the durable path read a lane message again by its sequence for its raw header
// block, since nats.go keeps only its decode of the block of a message a consumer delivers.

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	laneRefusedRelay        = "relay"
	laneRefusedDurable      = "durable"
	laneRefusedHandover     = "handover"
	laneRefusedSocketNotice = "socket_notice"
)

const relayLaneReReadWait = 2 * time.Second

func newLaneRefusedCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_lane_messages_refused_total",
		"Messages stored on the broker's lane or the notice lane that the listener refused under the lanes' rule, by reason: lane_header_block, a header block with bytes past its first empty line; lane_direct_get, a header of a direct get's answer; lane_message_id, a Nats-Msg-Id in no form of a writer of the lane, or none; and by path: relay and durable, acknowledged undelivered, handover, passed over by a takeover pass, a role takeover's included, once for each pass that passes it over, and socket_notice, a notice of one an edge relay socket answered done")
}

func laneRefusal(reason string) bool {
	switch reason {
	case bus.LaneRefusedHeaderBlock, bus.LaneRefusedDirectGet, bus.LaneRefusedMessageID:
		return true
	}
	return false
}

type laneRead struct {
	stored bus.StoredMessage
	err    error
	read   bool
}

// laneReadAt reads with STREAM.MSG.GET, never a direct get, whose answer carries the direct get's
// headers past the stored block, which would refuse every writer's message.
func laneReadAt(ctx context.Context, reader storedReader, subject string, seq uint64) laneRead {
	stored, err := readStoredAt(ctx, reader, subject, seq)
	if err == nil && stored.Subject != subject {
		err = fmt.Errorf("the stream holds sequence %d on %s, not %s", seq, stored.Subject, subject)
	}
	return laneRead{stored: stored, err: err, read: true}
}

func (read laneRead) verdict() frameVerdict {
	if !read.read || read.err != nil {
		return frameGivesBack()
	}
	if reason := bus.LaneMessageRefusal(read.stored); reason != "" {
		return frameDrops(reason)
	}
	return framePasses()
}

func laneSession(subject string) (string, bool) {
	if !bus.OnEnvoyLane(subject) {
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

func (m *sessionRelays) relayLaneRead(ctx context.Context, sessionID string, msg bus.SessionMessage) laneRead {
	if session, onLane := laneSession(msg.Subject); !onLane || session != sessionID {
		return laneRead{}
	}
	readCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayLaneReReadWait)
	defer cancel()
	read := laneReadAt(readCtx, m.cfg.laneReader(), msg.Subject, msg.StreamSeq)
	if read.err != nil {
		m.logger.Warn("listener could not read a lane frame again by its sequence; it gives the frame back, to be judged at its redelivery",
			slog.String("session_id", sessionID), slog.String("subject", msg.Subject), slog.Uint64("stream_seq", msg.StreamSeq), slog.String("error", read.err.Error()))
	}
	return read
}

func durableLaneRefused(cfg listenerDeliveryHandlerConfig, message deliveryMessage) bool {
	session, onLane := laneSession(message.subject)
	if !onLane {
		return false
	}
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), deliverySessionReadBound())
	defer cancel()
	read := laneReadAt(ctx, cfg.laneReader(), message.subject, message.storedSeq())
	if read.err != nil {
		cfg.logger.Warn("listener could not read a lane message again by its sequence; the stream delivers it again",
			slog.String("session_id", session), slog.String("subject", message.subject), slog.String("error", read.err.Error()))
		message.finalize(true)
		return true
	}
	reason := bus.LaneMessageRefusal(read.stored)
	if reason == "" {
		return false
	}
	refuseLaneMessage(cfg.laneRefused, cfg.logger, laneRefusedDurable, session, message.subject, reason)
	message.finalize(false)
	return true
}

// refuseLaneMessage logs for the durable path and the takeover pass, which write no line of their
// own for a message they drop. The relay and an edge relay socket count their refusals where they
// log them (acknowledgeWithheld, relaySocket.withhold).
func refuseLaneMessage(refused *metrics.Counter, logger *logging.Logger, path, sessionID, subject, reason string) {
	refused.Inc([2]string{"reason", reason}, [2]string{"path", path})
	logger.Info("listener refused a message on a lane: the lanes' rule applies only its writer's own message",
		slog.String("session_id", sessionID), slog.String("subject", subject), slog.String("reason", reason), slog.String("path", path))
}
