package main

// lane_rule.go applies the lanes' readers' rule (bus.LaneMessageRefusal) on each path of the
// listener that hands a message stored on the broker's lane or the notice lane to a session or wakes
// one for it: the relay loop (sessionRelays.judgeFrame) and the durable path
// (jetStreamDeliveryHandler), which each read a lane message again by its sequence for its raw
// header block (laneReadAt), since nats.go keeps only its decode of the block of a message a
// consumer delivers; the takeover pass (runTakeoverPass), on the stored message each step reads; and
// an edge relay socket's check of a notice (relaySocket.noticeVerdict). Each refusal is counted on
// envoy_lane_messages_refused_total by reason and path, and logged at INFO.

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

// The paths envoy_lane_messages_refused_total counts a refusal under (newLaneRefusedCounter).
const (
	laneRefusedRelay        = "relay"
	laneRefusedDurable      = "durable"
	laneRefusedHandover     = "handover"
	laneRefusedSocketNotice = "socket_notice"
)

// relayLaneReReadWait bounds the relay loop's read of a lane frame by its sequence
// (relayLaneRead): a read that has not answered within it gives the frame back, and its
// redelivery reads again.
const relayLaneReReadWait = 2 * time.Second

// newLaneRefusedCounter registers envoy_lane_messages_refused_total, every listener's count of the
// messages on the broker's lane or the notice lane that the lanes' rule refused, by reason
// (bus.LaneMessageRefusal) and path.
func newLaneRefusedCounter(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_lane_messages_refused_total",
		"Messages stored on the broker's lane or the notice lane that the listener refused under the lanes' rule, by reason: lane_header_block, a header block with bytes past its first empty line; lane_direct_get, a header of a direct get's answer; lane_message_id, a Nats-Msg-Id in no form of a writer of the lane, or none; and by path: relay and durable, acknowledged undelivered, handover, passed over by a takeover pass, a role takeover's included, and socket_notice, a notice of one an edge relay socket answered done")
}

// laneRefusal reports whether reason is one the lanes' rule refuses under.
func laneRefusal(reason string) bool {
	switch reason {
	case bus.LaneRefusedHeaderBlock, bus.LaneRefusedDirectGet, bus.LaneRefusedMessageID:
		return true
	}
	return false
}

// laneRead is a read of a lane message by its sequence (laneReadAt): the message the stream holds
// there, or why the read failed. Its zero value is no read, which only a caller that made none
// hands on.
type laneRead struct {
	stored bus.StoredMessage
	err    error
	read   bool
}

// laneReadAt reads, through reader, the message the stream holds at seq on subject, a lane: an
// answer at another sequence or on another subject is a failed read, as one that fails is. The read
// is a STREAM.MSG.GET (bus.Client.NextStoredMessage), never a direct get, whose answer carries the
// direct get's headers past the stored block, which would refuse every writer's message.
func laneReadAt(ctx context.Context, reader storedReader, subject string, seq uint64) laneRead {
	stored, err := readStoredAt(ctx, reader, subject, seq)
	if err == nil && stored.Subject != subject {
		err = fmt.Errorf("the stream holds sequence %d on %s, not %s", seq, stored.Subject, subject)
	}
	return laneRead{stored: stored, err: err, read: true}
}

// verdict is the relay loop's verdict on a frame on a lane of its own session by read: given back,
// uncounted, where the read failed or none was made, so the frame is judged again at its
// redelivery; refused under the rule's reason; and passed on to the relay's other rules otherwise.
func (read laneRead) verdict() frameVerdict {
	if !read.read || read.err != nil {
		return frameGivesBack()
	}
	if reason := bus.LaneMessageRefusal(read.stored); reason != "" {
		return frameDrops(reason)
	}
	return framePasses()
}

// laneSession is the session subject names where subject is one of a session's lanes, the broker's
// or the notice lane (contracts.PerSessionFormOf); a subject under a lane's prefix that names no
// session is no session's lane.
func laneSession(subject string) (string, bool) {
	if !bus.OnEnvoyLane(subject) {
		return "", false
	}
	form, ok := contracts.PerSessionFormOf(subject)
	return form.Session, ok
}

// laneReader is the read a lane message is read again through: storedReader, or client where the
// configuration sets none, as main.go's does.
func (cfg listenerDeliveryHandlerConfig) laneReader() storedReader {
	if cfg.storedReader != nil {
		return cfg.storedReader
	}
	return cfg.client
}

// relayLaneRead reads msg, a frame sessionID's relay loop pulled, again by its sequence within
// relayLaneReReadWait, where msg is on one of sessionID's lanes; any other frame, another session's
// lane copy among them, which judgeFrame withholds first, is no read and costs none. A read that
// fails is logged at WARN: judgeFrame gives its frame back.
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

// durableLaneRefused applies the lanes' rule to message, a durable message on one of a session's
// lanes, on the message it reads again by its sequence within deliverySessionReadBound, and reports
// whether it settled message: a read that failed is logged at WARN and naks it with
// durableRetryDelay (finalize), and a refusal acknowledges it, counted and logged, so it takes no
// hold, no wake and no hand-off. A message the rule applies, and one on no session's lane, are left
// to the durable's other paths.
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

// refuseLaneMessage counts on refused, under path, a message stored on subject, a lane of
// sessionID, that the lanes' rule refused for reason, and logs it at INFO: the durable path's and
// the takeover pass's, which write no line of their own for a message they drop. The relay's and an
// edge relay socket's refusals are counted where they write theirs (acknowledgeWithheld,
// relaySocket.withhold).
func refuseLaneMessage(refused *metrics.Counter, logger *logging.Logger, path, sessionID, subject, reason string) {
	refused.Inc([2]string{"reason", reason}, [2]string{"path", path})
	logger.Info("listener refused a message on a lane: the lanes' rule applies only its writer's own message",
		slog.String("session_id", sessionID), slog.String("subject", subject), slog.String("reason", reason), slog.String("path", path))
}
