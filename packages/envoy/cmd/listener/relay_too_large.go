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

// relayTooLargeReason is the reason a too-large notice's payload names (relayTooLargePayload).
const relayTooLargeReason = "too_large"

// relayNoticeDedupePrefix begins the dedupe key of every too-large notice (tooLargeMessage),
// which, with its source envoy, is how an edge listener's relay socket tells a frame that claims to
// be a notice (relayNoticeClaimed).
const relayNoticeDedupePrefix = "envoy." + relayTooLargeReason + "."

// relayNoticeFieldRunes is the most runes a notice copies of each text of the message it cuts to
// one line (noticeField): the 160 runes of a summary line (contracts.OneLineSummary). Those texts
// are the event id, source, source session, summary and trace id, and the topic only where the
// notice's own summary names it; noticeTexts.carried keeps the topic, the repo and the role mark
// whole, or leaves each out or replaces it by a rule of its own.
const relayNoticeFieldRunes = 160

// githubOwnerRunes and githubNameRunes are the longest owner and repository name GitHub allows, the
// longest repo a notice copies (noticeRepo).
const (
	githubOwnerRunes = 39
	githubNameRunes  = 100
)

// errRelayNoticeTooLarge is the failure to build a notice that fits the room its frame leaves under
// the server's max payload, even with every text of the message left out (relayTooLargeNotice):
// only a server whose max payload is smaller than the notice's fixed fields, its subject and the
// relay's headers meets it.
var errRelayNoticeTooLarge = errors.New("the notice of a frame too large to publish does not fit its own frame")

// relayTooLargePayload is the payload of the notice a session is sent in place of a frame too large
// to publish (relayTooLargeNotice): which message it stands for - its event id, the topic it was
// sent on and its stream sequence - how large it is - its stored bytes, the frame they make with
// the relay's headers, and the server's max payload they are past - and who sent it, as far as
// the message says. repo is the repository a GitHub event names (eventRepository), which the
// session reads the notice of a GitHub event by; an edge listener's relay socket does not take it
// as the message's, and judges the message the stream holds (relaySocket.noticeVerdict).
//
// cut names each text of the message the notice does not carry as the message holds it - cut
// short, left out, or a topic replaced by the subject the stream stored the message on - so a
// reader can tell a value the message held whole from one the notice changed; it is absent when
// the notice carries every text the message holds whole. A text is named where the notice carries
// it: by its name in this payload for the six this payload carries (event_id, original_topic,
// source, source_session, payload_summary, repo), and by its name in the notice's own envelope
// (contracts.Envelope) for the role mark and the trace id, which the envelope carries (role,
// trace_id). noticeTexts.cut is the one rule that names them.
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

// publishTooLargeNotice publishes the notice of msg (relayTooLargeNotice) on frame, the frame the
// bus refused for its size with refusal, in place of its data, so it goes under the frame's own
// headers and the notice reply subject sendFrame gave it (noticeReply), and writes one line naming
// the message. The frame's size and the max payload it was held to are the refusal's own, so the
// notice and the line name the numbers the refusal was made on, and so is the room the notice may
// take: the refusal counted the frame's data and headers (bus.MessageBytes), so its size less the
// data is the headers the notice goes under. A notice that cannot fit (errRelayNoticeTooLarge) and
// a notice that cannot be published are the frame's failure, which the relay answers as every
// failed publish: a restart at the ack floor.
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

// relayTooLargeNotice is the envelope, encoded, that the relay sends a session in place of msg, a
// message stored at stream sequence msg.StreamSeq of stream streamID whose frame of frameSize bytes
// is past maxPayload, issued at issuedAt, with the payload it carries (relayTooLargePayload). room
// is the most bytes the notice may take: the max payload less the frame's own headers, which it
// goes under. It is the full notice where that fits room, and the bare one, built only then,
// otherwise (tooLargeMessage); a bare notice still past room is errRelayNoticeTooLarge, and nothing
// is published. An edge listener's relay socket builds it again from the message the stream holds
// and passes a notice only as these bytes (relaySocket.canonicalNotice).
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

// relayNoticeForm is one of the two notices of a message (tooLargeMessage), encoded, with the
// payload it carries.
type relayNoticeForm struct {
	data    []byte
	payload relayTooLargePayload
}

// tooLargeMessage is msg, a message stored at stream sequence msg.StreamSeq of stream streamID
// whose frame of frameSize bytes is past maxPayload, read once for its two notices (fullNotice and
// bareNotice), each issued at issuedAt and built only when asked for. It holds nothing but its
// arguments, the clock among them, so the relay that sends a notice (relayTooLargeNotice) and an
// edge listener's relay socket that checks one against the message the stream holds
// (relaySocket.canonicalNotice) build the same bytes from the same message.
//
// A notice is the listener's own (source envoy), and it stands for the message where the session's
// plugin reads a frame: the frame's headers are the message's own (publishFrame), its topic is the
// message's, and so is its role mark, so the plugin shows it under the topic the message was sent
// on. An edge socket does not judge it by these fields, which a bare notice does not keep: it judges
// the message the stream holds, and passes the notice only as the one the relay sends of it
// (relaySocket.noticeVerdict). Its event id and dedupe key are drawn from the stream and the
// sequence, so every notice of one message is one event to the plugin's ledger, and a notice sent
// again after a restart at the ack floor is answered done there without being shown twice.
//
// The full notice fits by construction. The stored message is read only here and can hold any
// bytes a publisher gave it, so each text the notice copies is bounded (noticeTexts.carried), and
// the rest is fixed in size. The largest part is the topic, up to contracts.SubjectMaxBytes, each
// byte of which JSON may escape to six (`<` is written \u003c): the envelope's topic carries it
// escaped once and the payload's original_topic, a string inside the envelope, escaped again at
// seven bytes a byte, so such a topic takes some 52 KB of the notice, and the texts cut to one line
// some 10 KB more, under 64 KB in all. The bare notice leaves out every text of the message and
// names the stored subject for its topic, for a frame whose room the full one is past. Both are
// built from the same parts (notice), and each names in its cut every text it does not carry as
// the message holds it (noticeTexts.cut).
type tooLargeMessage struct {
	msg bus.SessionMessage
	// held is each text the message holds, decoded once (heldNoticeTexts).
	held noticeTexts
	// seq is the message's stream sequence in decimal, and noticeID the id every notice of the
	// message carries, drawn from the stream and that sequence (keyedEventID).
	seq, noticeID                   string
	frameSize, maxPayload, issuedAt int64
}

// newTooLargeMessage reads msg once for its notices (tooLargeMessage).
func newTooLargeMessage(msg bus.SessionMessage, streamID string, frameSize, maxPayload, issuedAt int64) tooLargeMessage {
	// A message that does not decode, or decodes in part, still has its notice: the fields it
	// does not name are left out, and the notice names it by the subject and sequence it was
	// stored at.
	var original contracts.Envelope
	_ = json.Unmarshal(msg.Data, &original)
	seq := strconv.FormatUint(msg.StreamSeq, 10)
	return tooLargeMessage{msg: msg, held: heldNoticeTexts(original, msg.Subject, msg.Data), seq: seq,
		noticeID:  keyedEventID(relayTooLargeReason + "\x00" + streamID + "\x00" + seq),
		frameSize: frameSize, maxPayload: maxPayload, issuedAt: issuedAt}
}

// fullNotice is the notice that carries each text of the message, each bounded
// (noticeTexts.carried).
func (m tooLargeMessage) fullNotice() (relayNoticeForm, error) {
	return m.notice(m.held.carried(m.msg.Subject))
}

// bareNotice is the notice that carries no text of the message: the topic the stored subject,
// which the frame's own Envoy-Subject header already carries, and the numbers kept.
func (m tooLargeMessage) bareNotice() (relayNoticeForm, error) {
	return m.notice(noticeTexts{originalTopic: m.msg.Subject})
}

// notice is the notice of the message that carries carried of its texts, encoded and validated.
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

// relayNoticeClaimed reports whether data, a relay frame's, claims to be a too-large notice: its
// exact "source" key holds envoy, read as the session's plugin reads a frame (exactFrameField), and
// its "dedupe_key" either begins relayNoticeDedupePrefix under its exact key or is a key readers
// disagree on (named twice, or beside a spelling of it in another case), which some reader may
// read as a notice's. The claim decides only which judgment an edge listener's relay socket makes
// of the frame (relaySocket.frameVerdict), never that it passes: whoever the edge's grant lets
// publish on the relay subject can write it, and a source of envoy names no author (publishHandler
// takes it from any caller). A claimed frame is judged by the message the stream holds, and passes
// only as that message itself or as the relay's notice of it, so a dedupe key spelt two ways cannot
// carry a notice the relay never built past that judgment. A frame whose source readers disagree
// on claims nothing, and is withheld as every such frame is (edgeFrameVerdict's exact-key rule).
func relayNoticeClaimed(data []byte) bool {
	source, named, err := exactFrameField(data, "source")
	if err != nil || !named || source != "envoy" {
		return false
	}
	key, named, err := exactFrameField(data, "dedupe_key")
	return err != nil || (named && strings.HasPrefix(key, relayNoticeDedupePrefix))
}

// noticeTexts is each text of a message a notice copies, under the name the notice's cut gives it:
// the payload's own (relayTooLargePayload) for the six the payload carries, and the notice
// envelope's own (contracts.Envelope) for the role mark and the trace id, which the envelope
// carries. It is both what a message holds (heldNoticeTexts) and what a notice carries of it
// (carried, and the bare notice's), so a notice's cut is the difference of the two (cut), one rule
// for every text and the topic.
type noticeTexts struct {
	eventID, originalTopic, source, sourceSession, payloadSummary, repo, role, traceID string
	// repoUnread, on what a message holds, is a repository the event names in a way readers
	// disagree on (eventRepository's errAmbiguousFrameKey and errPrototypeFrameKey): it holds a
	// repo that no notice can carry, so cut names it. What a notice carries never sets it.
	repoUnread bool
}

// heldNoticeTexts is each text of original, the message the stream stored as data on subject, as
// the message holds it (noticeTexts). Its repo is the repository the GitHub event names
// (eventRepository, which reads a CI delivery's by its subject), owner/name, and none for an event
// that names none; an event that names one in a way readers disagree on holds one no notice
// carries (repoUnread).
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

// eventRepository reads a notice's repository from the stored payload. For a CI
// event it also checks that the repository agrees with the subject.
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

// ciFrameRepository reads a raw repository object or the generated CI marker.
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

// carried is what a notice carries of a message that holds held, each text bounded: the event
// id, source, source session, summary and trace id cut to one line of relayNoticeFieldRunes
// (noticeField); the topic whole up to what NATS takes as a subject (contracts.SubjectMaxBytes),
// and one that is empty or past that, which no publish of the bus made, replaced by subject, the
// one the stream stored the message on; a repo whole, or left out whole past GitHub's own limits
// (noticeRepo), and so is one readers disagree on; and a role mark whole, or left out whole where
// the notice would change it, since a role mark cut short would name another role to the session
// that reads it.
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

// cut is relayTooLargePayload's cut of a notice that carries carried of a message that holds held:
// the name of each text the message holds that the notice does not carry as the message holds it
// - cut short, left out, or a topic replaced by the stored subject - in the order the payload and
// then the envelope carry them, and nil when the notice carries every text the message holds
// whole. A text the message does not hold is no cut, whatever the notice carries in its place.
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

// noticeField is text as a notice carries it: its first non-empty line, cut to
// relayNoticeFieldRunes with an ellipsis (contracts.OneLineSummary), and "" for one that holds no
// such line. A text it does not return unchanged is one the notice does not carry whole, which
// noticeTexts.cut names. The message the notice stands for is read nowhere else, so nothing else
// bounds what its fields hold.
func noticeField(text string) string {
	return contracts.OneLineSummary(strings.TrimSpace(text))
}

// noticeRepo is repo, the owner/name a GitHub event names (heldNoticeTexts), as a notice carries
// it: whole, or left out whole when its owner or name is past GitHub's own limits, since such a
// repo names no GitHub repository and cutting it would name another one.
func noticeRepo(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	if utf8.RuneCountInString(owner) > githubOwnerRunes || utf8.RuneCountInString(name) > githubNameRunes {
		return ""
	}
	return repo
}
