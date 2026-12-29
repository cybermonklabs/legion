package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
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
		return frameEnds(withheldShownFormSubject), nil
	}
	subject, origin, ok := relayFrameCopy(shown, msg.Header)
	if !ok {
		return frameEnds(withheldScopeSubject), nil
	}
	if relayNoticeClaimed(msg.Data) {
		return socket.noticeVerdict(msg, subject)
	}
	return socket.judge(subject, origin, msg.Data), nil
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

func (socket *relaySocket) judge(subject, origin string, data []byte) frameVerdict {
	return edgeFrameVerdict(socket.repositories, socket.admitted.Projects, copyScopeOf(socket.session, subject, origin, data))
}

func (socket *relaySocket) noticeVerdict(msg *nats.Msg, stored string) (frameVerdict, error) {
	ctx, cancel := context.WithTimeout(context.Background(), relaySocketNoticeCheckWait)
	defer cancel()
	subject, seq, streamID, err := relayNoticeIdentity(msg.Header)
	if err != nil {
		return noticeHold(withheldNoticeUnread), err
	}
	original, err := socket.noticeOriginal(ctx, subject, stored, seq)
	if err == nil {
		var current string
		if current, err = socket.sockets.client.StreamID(ctx); err == nil && current != streamID {
			err = fmt.Errorf("the stream's identity is %s, not %s", current, streamID)
		}
	}
	if err != nil {
		return noticeHold(withheldNoticeUnread), err
	}
	if reason := bus.LaneMessageRefusal(original); reason != "" {
		return frameVerdict{action: frameEnd, reason: reason, storedSubject: original.Subject}, nil
	}
	if bytes.Equal(msg.Data, original.Data) {
		socket.endNoticeHolds()
		return socket.judge(original.Subject, original.Keep.Origin, msg.Data), nil
	}
	verdict := socket.judge(original.Subject, original.Keep.Origin, original.Data)
	if verdict.action != framePass {
		return verdict, nil
	}
	cut, safe := original, original
	cut.Data = verdict.data(original.Data)
	safe.Data, err = frameprojects.WithoutListenerFields(cut.Data)
	if err != nil {
		return frameUnread(err), err
	}
	if err := socket.canonicalNotice(msg, subject, original, streamID); err != nil {
		if cutErr := socket.canonicalNotice(msg, subject, cut, streamID); cutErr != nil {
			if safeErr := socket.canonicalNotice(msg, subject, safe, streamID); safeErr != nil {
				return noticeHold(withheldNoticeNotCanonical), errors.Join(err, cutErr, safeErr)
			}
		}
	}
	socket.endNoticeHolds()
	if bytes.Equal(safe.Data, original.Data) {
		verdict.projected = nil
		return verdict, nil
	}
	limit := socket.sockets.client.PayloadLimit()
	headerBytes := int64(bus.MessageBytes(msg) - len(msg.Data))
	if int64(len(safe.Data))+headerBytes <= limit {
		projected := json.RawMessage(safe.Data)
		verdict.projected = &projected
		return verdict, nil
	}
	issuedAt, _, err := roleframe.JSONField(roleframe.TrimBOM(msg.Data), "issued_at")
	if err != nil {
		return noticeHold(withheldNoticeNotCanonical), err
	}
	var at int64
	if err := json.Unmarshal(issuedAt, &at); err != nil {
		return noticeHold(withheldNoticeNotCanonical), err
	}
	projected, _, err := newTooLargeMessage(bus.SessionMessage{
		StreamSeq: safe.Sequence, Subject: subject, Data: safe.Data,
	}, streamID, int64(len(safe.Data))+headerBytes, limit, at).fitting(limit - headerBytes)
	if err != nil {
		return noticeHold(withheldNoticeNotCanonical), err
	}
	safeNotice := json.RawMessage(projected)
	verdict.projected = &safeNotice
	return verdict, nil
}

func (socket *relaySocket) noticeOriginal(ctx context.Context, shown, stored string, seq uint64) (bus.StoredMessage, error) {
	original, err := storedMessageOn(ctx, socket.sockets.client, stored, seq)
	if err == nil || stored == shown {
		return original, err
	}
	copied, copiedErr := storedMessageOn(ctx, socket.sockets.client, shown, seq)
	if copiedErr == nil && copied.Keep.Origin != stored {
		copiedErr = fmt.Errorf("the message at sequence %d of %s was first published on %s, not %s", seq, shown, copied.Keep.Origin, stored)
	}
	if copiedErr != nil {
		return bus.StoredMessage{}, errors.Join(err, copiedErr)
	}
	return copied, nil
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
	raw, named, err := roleframe.JSONField(roleframe.TrimBOM(msg.Data), "issued_at")
	if err != nil || !named {
		return fmt.Errorf("the notice names no single issued_at: %v", err)
	}
	issuedAt, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return fmt.Errorf("the notice's issued_at %.40s is no time in milliseconds", raw)
	}
	message := newTooLargeMessage(bus.SessionMessage{StreamSeq: original.Sequence, Subject: subject, Data: original.Data},
		streamID, frameSize, limit, issuedAt)
	var unbuilt error
	for _, form := range []tooLargeMessage{message, message.beforeHolderEpoch()} {
		notice, _, err := form.fitting(limit - headerBytes)
		if err == nil && bytes.Equal(msg.Data, notice) {
			return nil
		}
		unbuilt = errors.Join(unbuilt, err)
	}
	if unbuilt != nil {
		return fmt.Errorf("build the notice of the message at stream sequence %d: %w", original.Sequence, unbuilt)
	}
	return fmt.Errorf("the frame is not a notice the relay sends of the message at stream sequence %d", original.Sequence)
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
