package main

// relay_socket_notice.go is how a relay socket judges a frame that claims to be the relay's notice
// of a message too large to relay (relayNoticeClaimed): by the message the stream holds at the
// frame's own headers (relayNoticeIdentity), judged under the socket's own token as every frame is
// (edgeFrameVerdict), and passed only as the notice the relay builds of that message
// (canonicalNotice). A notice it cannot show so is held and answered nak (withhold), and the run of
// such holds is logged once when it starts and once when it ends (logNoticeHold, endNoticeHolds).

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

// relaySocketNoticeCheckWait bounds the whole check of one frame that claims to be a too-large
// notice (relaySocket.noticeVerdict), its read of the message the stream stores and of the
// stream's identity under one context: within the relay's receipt wait (relayReceiptWait, 3 s),
// so a check that gets no answer is held and answered nak before the relay takes the session
// for one that does not answer.
const relaySocketNoticeCheckWait = 2 * time.Second

// withheldNoticeUnread is why the relay socket holds a frame that claims to be a too-large notice
// whose message it could not read from the stream by the frame's own headers: a header missing,
// named twice or spelt in another case, a sequence that is none, no message at that sequence that
// the relay shows under that subject (relayShownSubject: the subject itself, or for the session's
// agent subject one of the session's own per-session forms too), a stream whose identity is
// another, or a read that did not answer in time (relaySocket.noticeVerdict).
const withheldNoticeUnread = "notice_unread"

// withheldNoticeNotCanonical is why the relay socket holds a frame that claims to be the too-large
// notice of a message it passes when the frame is not the notice the relay sends of that message:
// other bytes, or a message whose frame the max payload takes or that no known max payload refuses
// (relaySocket.canonicalNotice).
const withheldNoticeNotCanonical = "notice_not_canonical"

// noticeHold is the verdict on a frame that claims to be a too-large notice and cannot be shown to
// be one, for reason: held, answered nak and never counted (withhold).
func noticeHold(reason string) frameVerdict {
	return frameVerdict{action: frameHold, reason: reason}
}

// frameVerdict is the edge's verdict on msg, a relay frame of the socket's session whose
// Envoy-Subject header names subject, under the token the socket was opened with, and, for a hold,
// why it was held. A frame that shows a per-session form's subject is withheld
// (withheldShownFormSubject), a claimed notice among them: the relay shows every copy on a form,
// and its notice, under the session's agent subject (relayShownSubject), and nothing on the relay
// subject is the relay's word. A frame is judged as it stands (edgeFrameVerdict), unless it claims
// to be a too-large notice (relayNoticeClaimed): a notice's own fields are the relay's and not the
// message's, and a bare notice keeps no repository, project or role mark of it, so such a frame is
// judged by the message the stream holds (noticeVerdict).
func (socket *relaySocket) frameVerdict(subject string, msg *nats.Msg) (frameVerdict, error) {
	if contracts.UnderPerSessionFormPrefix(subject) {
		return frameDrops(withheldShownFormSubject), nil
	}
	if !relayNoticeClaimed(msg.Data) {
		return edgeFrameVerdict(socket.repositories, socket.session, socket.admitted.Projects, subject, msg.Data), nil
	}
	return socket.noticeVerdict(msg)
}

// noticeVerdict is the edge's verdict on msg, a frame that claims to be the relay's too-large notice
// of the message stored at its Envoy-Stream-Seq in the stream its Envoy-Stream-Id names, which the
// relay shows under its Envoy-Subject (publishTooLargeNotice). Nothing on the relay subject is the
// relay's word: whoever the edge's grant lets publish there writes the frame and its headers alike.
// So the stream decides, under one context of relaySocketNoticeCheckWait:
//
//   - each of the three headers is there once (relayNoticeIdentity), the stream holds a message at
//     that sequence that the relay shows under that subject (relayShownSubject), and the stream's
//     identity, read after the message so a stream made again since the relay's pull is caught, is
//     the header's; a frame that fails any of this is held (withheldNoticeUnread). A notice under
//     the session's agent subject may stand for a copy on one of its own forms, which the relay
//     shows under that subject, so it is read at its sequence on any subject, and taken where the
//     subject it is stored on is the agent subject or such a form; a copy stored on the session's
//     agent subject of a project is shown under that subject, so it is not taken under this one.
//     A notice under any other subject is read on that subject (readStoredAt, and the subject
//     compared, since the read takes the next message on any subject a wildcard matches);
//   - a frame byte for byte the stored message is that message relayed as itself, however much it
//     looks like a notice, and is judged as every frame is, by the subject it is stored on, so a
//     message stored to look like one is not held for good;
//   - otherwise the stored message is judged under the socket's own token and repository reader,
//     by every rule of edgeFrameVerdict on the subject it is stored on: a message this socket
//     withholds is withheld, answered and counted as that message would be, and neither it nor its
//     notice reaches the session;
//   - the notice of a message that passes reaches the session only as the notice the relay sends of
//     it, which only a frame past a known max payload has (canonicalNotice); any other is held
//     (withheldNoticeNotCanonical).
//
// A message the stream holds on one of the session's lanes that the lanes' rule refuses
// (bus.LaneMessageRefusal) is withheld under the rule's reason before any of the last three, its
// verdict naming the subject it is stored under: the relay refuses such a message before it builds
// a notice, so a notice of one is no notice the relay sent.
//
// A hold is answered nak (withhold), so the message stays unacknowledged and the relay sends it
// again: a notice that could not be shown to be the message's is never answered done for it.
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
		if shown := relayShownSubject(socket.session, original.Subject); shown != subject {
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
	if reason := bus.LaneMessageRefusal(original); reason != "" {
		return frameVerdict{action: frameDrop, reason: reason, storedSubject: original.Subject}, nil
	}
	if bytes.Equal(msg.Data, original.Data) {
		return edgeFrameVerdict(socket.repositories, socket.session, socket.admitted.Projects, original.Subject, msg.Data), nil
	}
	verdict := edgeFrameVerdict(socket.repositories, socket.session, socket.admitted.Projects, original.Subject, original.Data)
	if verdict.action != framePass {
		return verdict, nil
	}
	if err := socket.canonicalNotice(msg, subject, original, streamID); err != nil {
		return noticeHold(withheldNoticeNotCanonical), err
	}
	socket.endNoticeHolds()
	return verdict, nil
}

// relayNoticeIdentity is the stored message a notice's frame names by its headers: the subject
// (bus.RelayHeaderSubject), the stream sequence (bus.RelayHeaderStreamSeq) and the stream's
// identity (bus.RelayHeaderStreamID). Each must be there once, with one value that is not empty,
// under its own name and under no other spelling of it, since readers that take a header by another
// case would read another message; and the sequence must be a number past zero, which names a
// message.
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

// canonicalNotice is why msg, the frame of a notice of original, a message the stream streamID
// holds, which the frame shows under subject, is not the notice the relay sends of it
// (relayTooLargeNotice), and nil when it is that notice byte for byte. The relay builds the notice
// of the subject its frame shows, so it is built here of subject too. The numbers the relay built
// from are taken on this side: the frame's size is original's bytes and the bytes the frame's
// headers take as it arrived (bus.MessageBytes), which are the relay's frame headers unchanged, and
// the max payload the one this socket's connection holds every send to (bus.Client.PayloadLimit),
// so the room the notice may take is that max payload less those headers, and the form, full or
// bare, is the one the relay chooses in it.
// A message stands for no notice unless that max payload is known and the frame is past it: a
// connection that knows no max payload refuses nothing, and a frame the max payload takes is
// relayed as itself, so a notice of either is none the relay sends. Only the notice's issued_at is
// read from the frame, by its exact key, which the relay stamped as it built it and which says
// nothing of the message. A relay and a socket of builds whose notices differ, or whose
// connections hold sends to different max payloads, so hold each notice until both agree.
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

// logNoticeHold counts a too-large notice the socket held (withhold) in its run of held notices
// (noticeHolds), and logs it, with cause, why it was held, only when it starts the run, which a
// verified notice ends (endNoticeHolds): the relay delivers each again at each nak, for as long as
// it cannot be judged.
func (socket *relaySocket) logNoticeHold(msg *nats.Msg, subject, reason, answer string, cause error) {
	if socket.noticeHolds.Add(1) == 1 {
		socket.sockets.logger.Warn("listener: the relay socket held a notice of a message too large to relay that it could not verify against the message the stream holds; it answers each such notice nak, unlogged, until it verifies one, which is logged",
			slog.String("session_id", socket.session), slog.String("subject", subject), slog.String("stream_seq", msg.Header.Get(bus.RelayHeaderStreamSeq)),
			slog.String("reason", reason), slog.String("answer", answer), slog.String("error", fmt.Sprint(cause)))
	}
}

// endNoticeHolds ends the socket's run of too-large notices held unverified (noticeHolds) once it
// verifies one (noticeVerdict), and logs the end with the count of notices it held.
func (socket *relaySocket) endNoticeHolds() {
	if held := socket.noticeHolds.Swap(0); held > 0 {
		socket.sockets.logger.Info("listener: the relay socket verifies its session's notices of messages too large to relay again",
			slog.String("session_id", socket.session), slog.Int64("held", held))
	}
}
