package main

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roleframe"
)

const relaySocketNoticeCheckWait = 2 * time.Second

const withheldNoticeUnread = "notice_unread"

const withheldNoticeNotCanonical = "notice_not_canonical"

const withheldNoticeRecipient = "notice_recipient_withheld"

func noticeHold(reason string) frameVerdict {
	return frameVerdict{action: frameHold, reason: reason}
}

func (socket *relaySocket) frameVerdict(subject string, msg *nats.Msg) (frameVerdict, error) {
	if !relayNoticeClaimed(msg.Data) {
		return edgeFrameVerdict(socket.repositories, socket.session, socket.admitted.Projects, subject, msg.Data), nil
	}
	return socket.noticeVerdict(msg)
}

func (socket *relaySocket) noticeVerdict(msg *nats.Msg) (frameVerdict, error) {
	ctx, cancel := context.WithTimeout(context.Background(), relaySocketNoticeCheckWait)
	defer cancel()
	subject, seq, streamID, err := relayNoticeIdentity(msg.Header)
	if err != nil {
		return noticeHold(withheldNoticeUnread), err
	}
	original, err := readStoredAt(ctx, socket.sockets.client, subject, seq)
	if err == nil && original.Subject != subject {
		err = fmt.Errorf("the stream holds sequence %d on %s, not on %s", seq, original.Subject, subject)
	}
	if err == nil {
		var current string
		if current, err = socket.sockets.client.StreamID(ctx); err == nil && current != streamID {
			err = fmt.Errorf("the stream's identity is %s, not %s", current, streamID)
		}
	}
	if err != nil {
		return noticeHold(withheldNoticeUnread), err
	}
	verdict := edgeFrameVerdict(socket.repositories, socket.session, socket.admitted.Projects, subject, original.Data)
	if verdict.action != framePass {
		return verdict, nil
	}
	itself := bytes.Equal(msg.Data, original.Data)
	original.Data = verdict.data(original.Data)
	if socket.sockets.recipient != nil {
		message := bus.SessionMessage{Subject: original.Subject, Data: original.Data, StreamSeq: original.Sequence, StoredAt: original.Time}
		recipient := socket.sockets.recipient(ctx, socket.session, message)
		if recipient.action != framePass {
			return noticeHold(withheldNoticeRecipient), nil
		}
		if recipient.projected != nil {
			verdict.projected, original.Data = recipient.projected, *recipient.projected
		}
	}
	if itself {
		return verdict, nil
	}
	if err := socket.canonicalNotice(msg, original, streamID); err != nil {
		return noticeHold(withheldNoticeNotCanonical), err
	}
	socket.endNoticeHolds()
	verdict.projected = nil
	return verdict, nil
}

func relayNoticeIdentity(header nats.Header) (subject string, seq uint64, streamID string, err error) {
	names := []string{bus.RelayHeaderSubject, bus.RelayHeaderStreamSeq, bus.RelayHeaderStreamID}
	for key := range header {
		for _, name := range names {
			if key != name && strings.EqualFold(key, name) {
				return "", 0, "", fmt.Errorf("the frame names %s as %q too", name, key)
			}
		}
	}
	for _, name := range names {
		if values := header[name]; len(values) != 1 || values[0] == "" {
			return "", 0, "", fmt.Errorf("the frame names %s %d times, want once", name, len(values))
		}
	}
	seq, err = strconv.ParseUint(header[bus.RelayHeaderStreamSeq][0], 10, 64)
	if err != nil || seq == 0 {
		return "", 0, "", fmt.Errorf("the frame names stream sequence %q, which is no message", header[bus.RelayHeaderStreamSeq][0])
	}
	return header[bus.RelayHeaderSubject][0], seq, header[bus.RelayHeaderStreamID][0], nil
}

func (socket *relaySocket) canonicalNotice(msg *nats.Msg, original bus.StoredMessage, streamID string) error {
	limit := socket.sockets.client.PayloadLimit()
	headerBytes := int64(bus.MessageBytes(msg) - len(msg.Data))
	frameSize := int64(len(original.Data)) + headerBytes
	switch {
	case limit <= 0:
		return fmt.Errorf("the socket's connection knows no max payload, so the message at stream sequence %d is none too large to relay", original.Sequence)
	case frameSize <= limit:
		return fmt.Errorf("the message at stream sequence %d reaches the session in a frame of %d bytes, which the max payload of %d takes: it is relayed as itself, never as a notice", original.Sequence, frameSize, limit)
	}
	raw, named, err := exactJSONField(roleframe.TrimBOM(msg.Data), "issued_at")
	if err != nil || !named {
		return fmt.Errorf("the notice names no single issued_at: %v", err)
	}
	issuedAt, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return fmt.Errorf("the notice's issued_at %.40s is no time in milliseconds", raw)
	}
	message := bus.SessionMessage{StreamSeq: original.Sequence, Subject: original.Subject, Data: original.Data}
	notice, _, err := relayTooLargeNotice(message, streamID, frameSize, limit, limit-headerBytes, issuedAt)
	if err != nil {
		return fmt.Errorf("build the notice of the message at stream sequence %d: %w", original.Sequence, err)
	}
	if !bytes.Equal(msg.Data, notice) {
		return fmt.Errorf("the frame is not the notice the relay sends of the message at stream sequence %d", original.Sequence)
	}
	return nil
}

func (socket *relaySocket) logNoticeHold(msg *nats.Msg, subject, reason, answer string, cause error) {
	if socket.noticeHolds.Add(1) == 1 {
		socket.sockets.logger.Warn("listener: the relay socket held a notice of a message too large to relay that it could not verify against the message the stream holds; it answers each such notice nak, unlogged, until it verifies one, which is logged",
			slog.String("session_id", socket.session), slog.String("subject", subject), slog.String("stream_seq", msg.Header.Get(bus.RelayHeaderStreamSeq)),
			slog.String("reason", reason), slog.String("answer", answer), slog.String("error", fmt.Sprint(cause)))
	}
}

func (socket *relaySocket) endNoticeHolds() {
	if held := socket.noticeHolds.Swap(0); held > 0 {
		socket.sockets.logger.Info("listener: the relay socket verifies its session's notices of messages too large to relay again",
			slog.String("session_id", socket.session), slog.Int64("held", held))
	}
}
