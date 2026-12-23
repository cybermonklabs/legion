package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

const relayTooLargeReason = "too_large"

const relayNoticeDedupePrefix = "envoy." + relayTooLargeReason + "."

const relayNoticeFieldRunes = 160

const (
	githubOwnerRunes = 39
	githubNameRunes  = 100
)

var errRelayNoticeTooLarge = errors.New("the notice of a frame too large to publish does not fit its own frame")

type relayTooLargePayload struct {
	Reason         string   `json:"reason"`
	EventID        string   `json:"event_id,omitempty"`
	OriginalTopic  string   `json:"original_topic"`
	StreamSeq      uint64   `json:"stream_seq"`
	Size           int      `json:"size"`
	FrameSize      int64    `json:"frame_size"`
	MaxPayload     int64    `json:"max_payload"`
	Source         string   `json:"source,omitempty"`
	SourceSession  string   `json:"source_session,omitempty"`
	PayloadSummary string   `json:"payload_summary,omitempty"`
	Repo           string   `json:"repo,omitempty"`
	Cut            []string `json:"cut,omitempty"`
}

func (m *sessionRelays) publishTooLargeNotice(ctx context.Context, sessionID string, frame *nats.Msg, msg bus.SessionMessage, streamID string, refusal *bus.MessageTooLargeError, publish func(context.Context, *nats.Msg) error) error {
	room := refusal.MaxPayload - (refusal.Size - int64(len(frame.Data)))
	notice, payload, err := relayTooLargeNotice(msg, streamID, refusal.Size, refusal.MaxPayload, room, contracts.NowMillis())
	if err != nil {
		return errors.Join(refusal, err)
	}
	frame.Data = notice
	if err := publish(ctx, frame); err != nil {
		return errors.Join(refusal, fmt.Errorf("publish its notice: %w", err))
	}
	m.logger.Warn("session relay sent a notice in place of a message too large to relay; the session's answer to the notice settles the message",
		slog.String("session_id", sessionID),
		slog.Uint64("stream_seq", msg.StreamSeq),
		slog.String("event_id", payload.EventID),
		slog.String("topic", payload.OriginalTopic),
		slog.Int("size", payload.Size),
		slog.Int64("frame_size", payload.FrameSize),
		slog.Int64("max_payload", payload.MaxPayload),
		slog.Any("cut", payload.Cut),
		slog.String("error", refusal.Error()))
	return nil
}

func relayTooLargeNotice(msg bus.SessionMessage, streamID string, frameSize, maxPayload, room, issuedAt int64) ([]byte, relayTooLargePayload, error) {
	message := newTooLargeMessage(msg, streamID, frameSize, maxPayload, issuedAt)
	full, err := message.fullNotice()
	if err != nil {
		return nil, relayTooLargePayload{}, err
	}
	if int64(len(full.data)) <= room {
		return full.data, full.payload, nil
	}
	bare, err := message.bareNotice()
	if err != nil {
		return nil, relayTooLargePayload{}, err
	}
	if int64(len(bare.data)) > room {
		return nil, bare.payload, fmt.Errorf("%w: the bare notice takes %d bytes and its frame leaves %d", errRelayNoticeTooLarge, len(bare.data), room)
	}
	return bare.data, bare.payload, nil
}

type relayNoticeForm struct {
	data    []byte
	payload relayTooLargePayload
}

type tooLargeMessage struct {
	msg                             bus.SessionMessage
	held                            noticeTexts
	seq, noticeID                   string
	frameSize, maxPayload, issuedAt int64
}

func newTooLargeMessage(msg bus.SessionMessage, streamID string, frameSize, maxPayload, issuedAt int64) tooLargeMessage {
	var original contracts.Envelope
	_ = json.Unmarshal(msg.Data, &original)
	seq := strconv.FormatUint(msg.StreamSeq, 10)
	return tooLargeMessage{msg: msg, held: heldNoticeTexts(original, msg.Subject, msg.Data), seq: seq,
		noticeID:  keyedEventID(relayTooLargeReason + "\x00" + streamID + "\x00" + seq),
		frameSize: frameSize, maxPayload: maxPayload, issuedAt: issuedAt}
}

func (m tooLargeMessage) fullNotice() (relayNoticeForm, error) {
	return m.notice(m.held.carried(m.msg.Subject))
}

func (m tooLargeMessage) bareNotice() (relayNoticeForm, error) {
	return m.notice(noticeTexts{originalTopic: m.msg.Subject})
}

func (m tooLargeMessage) notice(carried noticeTexts) (relayNoticeForm, error) {
	payload := relayTooLargePayload{
		Reason:         relayTooLargeReason,
		EventID:        carried.eventID,
		OriginalTopic:  carried.originalTopic,
		StreamSeq:      m.msg.StreamSeq,
		Size:           len(m.msg.Data),
		FrameSize:      m.frameSize,
		MaxPayload:     m.maxPayload,
		Source:         carried.source,
		SourceSession:  carried.sourceSession,
		PayloadSummary: carried.payloadSummary,
		Repo:           carried.repo,
		Cut:            m.held.cut(carried),
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return relayNoticeForm{payload: payload}, fmt.Errorf("encode the too-large notice: %w", err)
	}
	named := payload.EventID
	if named == "" {
		named = "the message at stream sequence " + m.seq
	}
	notice := contracts.Envelope{
		EventID:        m.noticeID,
		Source:         "envoy",
		SourceEventID:  cmp.Or(payload.EventID, m.noticeID),
		Topic:          payload.OriginalTopic,
		DedupeKey:      relayNoticeDedupePrefix + m.noticeID,
		IssuedAt:       m.issuedAt,
		PayloadSummary: fmt.Sprintf("a message too large to deliver: %s on %s, %d bytes", named, noticeField(payload.OriginalTopic), payload.Size),
		Payload:        string(encoded),
		TraceID:        cmp.Or(carried.traceID, m.noticeID),
		Role:           carried.role,
	}
	if err := notice.Validate(); err != nil {
		return relayNoticeForm{payload: payload}, fmt.Errorf("validate the too-large notice: %w", err)
	}
	data, err := json.Marshal(notice)
	if err != nil {
		return relayNoticeForm{payload: payload}, fmt.Errorf("encode the too-large notice: %w", err)
	}
	return relayNoticeForm{data: data, payload: payload}, nil
}

func relayNoticeClaimed(data []byte) bool {
	source, named, err := exactFrameField(data, "source")
	if err != nil || !named || source != "envoy" {
		return false
	}
	key, named, err := exactFrameField(data, "dedupe_key")
	return err != nil || (named && strings.HasPrefix(key, relayNoticeDedupePrefix))
}

type noticeTexts struct {
	eventID, originalTopic, source, sourceSession, payloadSummary, repo, role, traceID string
	repoUnread                                                                         bool
}

func heldNoticeTexts(original contracts.Envelope, subject string, data []byte) noticeTexts {
	held := noticeTexts{
		eventID:        original.EventID,
		originalTopic:  original.Topic,
		source:         original.Source,
		sourceSession:  original.SourceSession,
		payloadSummary: original.PayloadSummary,
		role:           original.Role,
		traceID:        original.TraceID,
	}
	owner, name, named, err := eventRepository(subject, data)
	switch {
	case err != nil:
		held.repoUnread = true
	case named:
		held.repo = owner + "/" + name
	}
	return held
}

func eventRepository(subject string, data []byte) (owner, name string, named bool, err error) {
	if !frameIsJSON(data) {
		return "", "", false, nil
	}
	payload, named, err := exactFramePayload(data)
	if err != nil || !named {
		return "", "", false, err
	}
	var repo string
	ci := contracts.IsGithubCIKindSubject(subject)
	if ci {
		repo, named, err = ciFrameRepository(payload)
	} else {
		repo, named, err = exactJSONString(payload, "repo")
	}
	if err != nil || !named {
		return "", "", false, err
	}
	owner, name, found := strings.Cut(repo, "/")
	if !found || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", "", false, nil
	}
	if ci {
		rest, ok := strings.CutPrefix(subject, contracts.GithubTopicPrefix)
		subjectOwner, rest, ownerOK := strings.Cut(rest, ".")
		subjectRepo, _, repoOK := strings.Cut(rest, ".")
		if !ok || !ownerOK || !repoOK || !strings.EqualFold(subjectOwner, contracts.SanitizeSubjectSegment(owner)) ||
			!strings.EqualFold(subjectRepo, contracts.SanitizeSubjectSegment(name)) {
			return "", "", false, nil
		}
	}
	return owner, name, true, nil
}

func ciFrameRepository(payload []byte) (string, bool, error) {
	repository, found, err := exactJSONField(payload, "repository")
	if err != nil || !found {
		return "", false, err
	}
	var markerRepo string
	if err := json.Unmarshal(repository, &markerRepo); err == nil && markerRepo != "" {
		_, marker, err := exactJSONString(payload, "body_omitted")
		return markerRepo, marker, err
	}
	fullName, found, err := exactJSONString(repository, "full_name")
	if err != nil || found {
		return fullName, found, err
	}
	holder, found, err := exactJSONField(repository, "owner")
	if err != nil || !found {
		return "", false, err
	}
	owner, found, err := exactJSONString(holder, "login")
	if err != nil || !found {
		return "", false, err
	}
	name, found, err := exactJSONString(repository, "name")
	if err != nil || !found {
		return "", false, err
	}
	return owner + "/" + name, true, nil
}

func (held noticeTexts) carried(subject string) noticeTexts {
	topic := held.originalTopic
	if strings.TrimSpace(topic) == "" || len(topic) > contracts.SubjectMaxBytes {
		topic = subject
	}
	role := noticeField(held.role)
	if role != held.role {
		role = ""
	}
	return noticeTexts{
		eventID:        noticeField(held.eventID),
		originalTopic:  topic,
		source:         noticeField(held.source),
		sourceSession:  noticeField(held.sourceSession),
		payloadSummary: noticeField(held.payloadSummary),
		repo:           noticeRepo(held.repo),
		role:           role,
		traceID:        noticeField(held.traceID),
	}
}

func (held noticeTexts) cut(carried noticeTexts) []string {
	var cut []string
	for _, text := range []struct {
		name, held, carried string
		unread              bool
	}{
		{"event_id", held.eventID, carried.eventID, false},
		{"original_topic", held.originalTopic, carried.originalTopic, false},
		{"source", held.source, carried.source, false},
		{"source_session", held.sourceSession, carried.sourceSession, false},
		{"payload_summary", held.payloadSummary, carried.payloadSummary, false},
		{"repo", held.repo, carried.repo, held.repoUnread},
		{"role", held.role, carried.role, false},
		{"trace_id", held.traceID, carried.traceID, false},
	} {
		if text.unread || (text.held != "" && text.carried != text.held) {
			cut = append(cut, text.name)
		}
	}
	return cut
}

func noticeField(text string) string {
	return contracts.OneLineSummary(strings.TrimSpace(text))
}

func noticeRepo(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	if utf8.RuneCountInString(owner) > githubOwnerRunes || utf8.RuneCountInString(name) > githubNameRunes {
		return ""
	}
	return repo
}
