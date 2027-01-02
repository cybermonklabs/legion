package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire"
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
	checked, refusal := copyrules.ReadStoredFrame(subject, data)
	if refusal != "" {
		return frameEnds(refusal)
	}
	return edgeFrameVerdict(socket.repositories, socket.admitted.Projects, checkedCopyScope(socket.session, origin, checked))
}

func (socket *relaySocket) noticeVerdict(msg *nats.Msg, stored string) (frameVerdict, error) {
	ctx, cancel := context.WithTimeout(context.Background(), relaySocketNoticeCheckWait)
	defer cancel()
	subject, seq, streamID, err := relayNoticeIdentity(msg.Header)
	if err != nil {
		return noticeHold(withheldNoticeUnread), err
	}
	registered, err := relayNoticeProjects(msg.Header)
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
	checked, refusal := copyrules.ReadStoredFrame(original.Subject, original.Data)
	if refusal != "" {
		return frameVerdict{action: frameEnd, reason: refusal, storedSubject: original.Subject}, nil
	}
	if reason := copyrules.LaneMessageRefusal(original.Subject, original.HeaderBlock); reason != "" {
		return frameVerdict{action: frameEnd, reason: reason, storedSubject: original.Subject}, nil
	}
	if registered == nil && bytes.Equal(msg.Data, original.Data) {
		socket.endNoticeHolds()
		return socket.judge(original.Subject, original.Keep.Origin, msg.Data), nil
	}
	basis := original.Data
	if registered != nil {
		relayed := cutForProjects(checkedCopyScope(socket.session, original.Keep.Origin, checked), registered)
		if relayed.action != framePass {
			return noticeHold(withheldNoticeNotCanonical), fmt.Errorf("the message at stream sequence %d cannot be cut for the projects %q that the frame names", original.Sequence, registered)
		}
		basis = relayed.data(original.Data)
	}
	basis, err = historicalNoticeBasis(socket.session, msg.Data, original, basis)
	if err != nil {
		return noticeHold(withheldNoticeNotCanonical), err
	}
	verdict := socket.judge(original.Subject, original.Keep.Origin, basis)
	if verdict.action != framePass {
		return verdict, nil
	}
	cut := verdict.data(basis)
	verdict.projected = nil
	if registered == nil {
		basis = cut
	}
	notice, err := socket.readNotice(msg, subject, streamID, original.Sequence)
	if err != nil {
		return noticeHold(withheldNoticeNotCanonical), err
	}
	epochless, err := notice.canonical(basis)
	if err != nil {
		return noticeHold(withheldNoticeNotCanonical), err
	}
	if registered != nil {
		shown, _, err := frameprojects.WithoutListenerFields(cut)
		if err != nil {
			return frameUnread(err), err
		}
		if verdict.projected, err = notice.replacement(shown, epochless); err != nil {
			return noticeHold(withheldNoticeNotCanonical), err
		}
	}
	socket.endNoticeHolds()
	return verdict, nil
}

func historicalNoticeBasis(sessionID string, notice []byte, original bus.StoredMessage, basis []byte) ([]byte, error) {
	if recipient, direct := bus.HistoricalDirectMailboxSession(original.Subject); !direct || recipient != sessionID {
		return basis, nil
	}
	item, err := listenerwire.DecodeDeliveryEnvelope(notice)
	if err != nil || item.DispatchDeliveryClass() != contracts.ControllerDeliveryDeliberate {
		return basis, nil
	}
	if mail, historical := historicalStoredDirectMail(original); !historical || !mail.Deliberate {
		return basis, nil
	}
	marked := markHistoricalRelayMail(framePasses(), basis)
	if marked.action != framePass {
		return nil, fmt.Errorf("could not reconstruct the deliberate mail at stream sequence %d", original.Sequence)
	}
	return marked.data(basis), nil
}

func (socket *relaySocket) noticeOriginal(ctx context.Context, shown, stored string, seq uint64) (bus.StoredMessage, error) {
	original, err := readStoredAt(ctx, socket.sockets.client, stored, seq)
	switch {
	case err != nil:
		return bus.StoredMessage{}, err
	case original.Subject == stored:
		return original, nil
	case original.Subject != shown:
		return bus.StoredMessage{}, fmt.Errorf("the message at sequence %d is on neither %s nor %s", seq, stored, shown)
	case original.Keep.Origin != stored:
		return bus.StoredMessage{}, fmt.Errorf("the message at sequence %d of %s was first published on %s, not %s", seq, shown, original.Keep.Origin, stored)
	}
	return original, nil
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

func relayNoticeProjects(header nats.Header) ([]string, error) {
	const name = bus.RelayHeaderProjects
	if _, key, varied := relayHeaderVariant(header, name); varied {
		return nil, fmt.Errorf("the frame names %s as %q", name, key)
	}
	values, named := header[name]
	switch {
	case !named:
		return nil, nil
	case len(values) != 1:
		return nil, fmt.Errorf("the frame names %s %d times, want once", name, len(values))
	}
	projects := strings.Split(values[0], " ")
	if err := oauthwire.ValidProjects(projects); err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return projects, nil
}

type claimedNotice struct {
	data                                       []byte
	event                                      bus.SessionMessage
	streamID                                   string
	limit, eventHeader, noticeHeader, issuedAt int64
}

func (socket *relaySocket) readNotice(msg *nats.Msg, subject, streamID string, seq uint64) (claimedNotice, error) {
	limit := socket.sockets.client.PayloadLimit()
	if limit <= 0 {
		return claimedNotice{}, fmt.Errorf("the socket's connection knows no max payload, so the message at stream sequence %d is none too large to relay", seq)
	}
	raw, named, err := roleframe.JSONField(roleframe.TrimBOM(msg.Data), "issued_at")
	if err != nil || !named {
		return claimedNotice{}, fmt.Errorf("the notice names no single issued_at: %v", err)
	}
	issuedAt, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return claimedNotice{}, errors.New("the notice's issued_at is no time in milliseconds")
	}
	header := maps.Clone(msg.Header)
	delete(header, bus.RelayHeaderProjects)
	return claimedNotice{
		data: msg.Data, event: bus.SessionMessage{StreamSeq: seq, Subject: subject, Header: header}, streamID: streamID, limit: limit, issuedAt: issuedAt,
		eventHeader: int64(bus.MessageBytes(&nats.Msg{Header: header})), noticeHeader: int64(bus.MessageBytes(msg) - len(msg.Data)),
	}, nil
}

func (n claimedNotice) fitting(data []byte, header int64, epochless bool) ([]byte, error) {
	event := n.event
	event.Data = data
	message := newTooLargeMessage(event, n.streamID, int64(len(data))+header, n.limit, n.issuedAt)
	if epochless {
		message = message.beforeHolderEpoch()
	}
	notice, _, err := message.fitting(n.limit - header)
	return notice, err
}

func (n claimedNotice) canonical(data []byte) (epochless bool, err error) {
	if frameSize := int64(len(data)) + n.eventHeader; frameSize <= n.limit {
		return false, fmt.Errorf("the message at stream sequence %d reaches the session in a frame of %d bytes, which the max payload of %d takes: it is relayed as itself, never as a notice", n.event.StreamSeq, frameSize, n.limit)
	}
	var unbuilt error
	for _, epochless := range []bool{false, true} {
		notice, err := n.fitting(data, n.noticeHeader, epochless)
		if err == nil && bytes.Equal(n.data, notice) {
			return epochless, nil
		}
		unbuilt = errors.Join(unbuilt, err)
	}
	if unbuilt != nil {
		return false, fmt.Errorf("build the notice of the message at stream sequence %d: %w", n.event.StreamSeq, unbuilt)
	}
	return false, fmt.Errorf("the frame is not a notice the relay sends of the message at stream sequence %d", n.event.StreamSeq)
}

func (n claimedNotice) replacement(data []byte, epochless bool) (*json.RawMessage, error) {
	if int64(len(data))+n.eventHeader > n.limit {
		notice, err := n.fitting(data, n.eventHeader, epochless)
		if err != nil {
			return nil, err
		}
		data = notice
	}
	replaced := json.RawMessage(data)
	return &replaced, nil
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
