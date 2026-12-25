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
	"github.com/sjawhar/envoy/internal/contracts"
)

const relaySocketNoticeCheckWait = 2 * time.Second

const withheldNoticeUnread = "notice_unread"

const withheldNoticeNotCanonical = "notice_not_canonical"

const withheldScopeSubject = "scope_subject"

func noticeHold(reason string) frameVerdict {
	return frameVerdict{action: frameHold, reason: reason}
}

func (socket *relaySocket) frameVerdict(shown string, msg *nats.Msg) (frameVerdict, error) {
	if contracts.UnderPerSessionFormPrefix(shown) {
		if testerCtrl("new-shown-form-drops") {
			return frameDrops(withheldShownFormSubject), nil
		}
		return frameEnds(withheldShownFormSubject), nil
	}
	subject, origin, ok := relayFrameCopy(shown, msg.Header)
	if !ok {
		return frameEnds(withheldScopeSubject), nil
	}
	if relayNoticeClaimed(msg.Data) {
		return socket.noticeVerdict(msg)
	}
	return edgeFrameVerdict(socket.repositories, socket.admitted.Projects, copyScopeOf(socket.session, subject, origin, msg.Data)), nil
}

func relayFrameCopy(shown string, header nats.Header) (subject, origin string, ok bool) {
	if _, _, varied := relayHeaderVariant(header, bus.RelayHeaderScopeSubject); varied {
		return "", "", false
	}
	values, named := header[bus.RelayHeaderScopeSubject]
	switch {
	case !named:
		return bus.RelayFrameCopy(shown, "")
	case len(values) != 1 || values[0] == "":
		return "", "", false
	}
	if testerCtrl("new-scope-pair-any") {
		return shown, values[0], true
	}
	return bus.RelayFrameCopy(shown, values[0])
}

func relayHeaderVariant(header nats.Header, names ...string) (string, string, bool) {
	for key := range header {
		for _, name := range names {
			if key != name && strings.EqualFold(key, name) {
				return name, key, true
			}
		}
	}
	return "", "", false
}

func (socket *relaySocket) noticeVerdict(msg *nats.Msg) (frameVerdict, error) {
	ctx, cancel := context.WithTimeout(context.Background(), relaySocketNoticeCheckWait)
	defer cancel()
	subject, seq, streamID, err := relayNoticeIdentity(msg.Header)
	if err != nil {
		return noticeHold(withheldNoticeUnread), err
	}
	read := subject
	if subject == contracts.LegacyAgentSubject(socket.session) {
		read = ">"
	}
	original, err := readStoredAt(ctx, socket.sockets.client, read, seq)
	if err == nil {
		if shown, _ := bus.RelayFrameSubjects(original.Subject, original.Keep.Origin); shown != subject {
			err = fmt.Errorf("the stream holds sequence %d on %s, which the relay shows as %s, not %s", seq, original.Subject, shown, subject)
		}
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
	if reason := bus.LaneMessageRefusal(original); reason != "" && !testerCtrl("lane-socket-notice-no-rule") {
		return frameVerdict{action: frameEnd, reason: reason, storedSubject: original.Subject}, nil
	}
	if bytes.Equal(msg.Data, original.Data) {
		socket.endNoticeHolds()
		return edgeFrameVerdict(socket.repositories, socket.admitted.Projects, copyScopeOf(socket.session, original.Subject, original.Keep.Origin, msg.Data)), nil
	}
	verdict := edgeFrameVerdict(socket.repositories, socket.admitted.Projects, copyScopeOf(socket.session, original.Subject, original.Keep.Origin, original.Data))
	if verdict.action != framePass {
		return verdict, nil
	}
	original.Data = verdict.data(original.Data)
	if err := socket.canonicalNotice(msg, subject, original, streamID); err != nil {
		return noticeHold(withheldNoticeNotCanonical), err
	}
	socket.endNoticeHolds()
	verdict.projected = nil
	return verdict, nil
}

func relayNoticeIdentity(header nats.Header) (subject string, seq uint64, streamID string, err error) {
	names := []string{bus.RelayHeaderSubject, bus.RelayHeaderStreamSeq, bus.RelayHeaderStreamID}
	if name, key, varied := relayHeaderVariant(header, names...); varied {
		return "", 0, "", fmt.Errorf("the frame names %s as %q too", name, key)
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

func (socket *relaySocket) canonicalNotice(msg *nats.Msg, subject string, original bus.StoredMessage, streamID string) error {
	limit := socket.sockets.client.PayloadLimit()
	headerBytes := int64(bus.MessageBytes(msg) - len(msg.Data))
	frameSize := int64(len(original.Data)) + headerBytes
	switch {
	case limit <= 0:
		return fmt.Errorf("the socket's connection knows no max payload, so the message at stream sequence %d is none too large to relay", original.Sequence)
	case frameSize <= limit:
		return fmt.Errorf("the message at stream sequence %d reaches the session in a frame of %d bytes, which the max payload of %d takes: it is relayed as itself, never as a notice", original.Sequence, frameSize, limit)
	}
	raw, named, err := exactJSONField(bytes.TrimPrefix(msg.Data, utf8BOM), "issued_at")
	if err != nil || !named {
		return fmt.Errorf("the notice names no single issued_at: %v", err)
	}
	issuedAt, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return fmt.Errorf("the notice's issued_at %.40s is no time in milliseconds", raw)
	}
	message := bus.SessionMessage{StreamSeq: original.Sequence, Subject: subject, Data: original.Data}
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
		socket.sockets.logger.Warn("listener: the relay socket held a frame it could not verify against the message the stream holds; it answers each such frame nak, unlogged, until it verifies one, which is logged",
			slog.String("session_id", socket.session), slog.String("subject", subject), slog.String("stream_seq", msg.Header.Get(bus.RelayHeaderStreamSeq)),
			slog.String("reason", reason), slog.String("answer", answer), slog.String("error", fmt.Sprint(cause)))
	}
}

func (socket *relaySocket) endNoticeHolds() {
	if held := socket.noticeHolds.Swap(0); held > 0 {
		socket.sockets.logger.Info("listener: the relay socket verifies its session's stored frames again",
			slog.String("session_id", socket.session), slog.Int64("held", held))
	}
}
