package copyform

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const tooLargeReason = "too_large"

const (
	ownerRunes    = 39
	repoNameRunes = 100
)

type tooLargePayload struct {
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

type wordTexts struct {
	eventID, topic, source, sourceSession, summary, repo, role, traceID string
	holderEpoch                                                         *int64
}

func (f Form) word(frameSize int64) (Copy, error) {
	held := f.heldTexts()
	var err error
	for _, carried := range []wordTexts{held.carried(f.message.Subject), {topic: f.message.Subject}} {
		var text []byte
		if text, err = f.notice(held, carried, frameSize); err != nil {
			return Copy{}, err
		}
		var word Copy
		if word, err = f.encode(native.CopyKindTooLarge, string(text)); err == nil {
			return word, nil
		}
	}
	return Copy{}, err
}

func (f Form) heldTexts() wordTexts {
	e := f.envelope
	held := wordTexts{
		eventID: e.EventID, topic: e.Topic, source: e.Source, sourceSession: e.SourceSession,
		holderEpoch: e.HolderEpoch, role: e.Role, traceID: e.TraceID,
	}
	if !f.namesAnotherProject() {
		held.summary = e.PayloadSummary
	}
	if _, repo, named := contracts.SubjectProject(f.message.Subject); named {
		held.repo = repo
	}
	return held
}

func (f Form) namesAnotherProject() bool {
	named, err := frameprojects.Read(f.message.Data).Projects()
	if err != nil {
		return true
	}
	named = append(named, contracts.SubjectProjects(f.message.Subject)...)
	named = append(named, contracts.SubjectProjects(f.first)...)
	return slices.ContainsFunc(named, func(project string) bool { return project != f.common.OriginProject })
}

func (held wordTexts) carried(subject string) wordTexts {
	topic := held.topic
	if strings.TrimSpace(topic) == "" || len(topic) > contracts.SubjectMaxBytes {
		topic = subject
	}
	role := wordField(held.role)
	if role != held.role {
		role = ""
	}
	var epoch *int64
	if held.holderEpoch != nil && *held.holderEpoch >= 1 {
		epoch = held.holderEpoch
	}
	return wordTexts{
		eventID: wordField(held.eventID), topic: topic, source: wordField(held.source),
		sourceSession: wordField(held.sourceSession), summary: wordField(held.summary),
		repo: wordRepo(held.repo), holderEpoch: epoch, role: role, traceID: wordField(held.traceID),
	}
}

func (held wordTexts) cut(carried wordTexts) []string {
	var cut []string
	for _, text := range []struct{ name, held, carried string }{
		{"event_id", held.eventID, carried.eventID},
		{"original_topic", held.topic, carried.topic},
		{"source", held.source, carried.source},
		{"source_session", held.sourceSession, carried.sourceSession},
		{"payload_summary", held.summary, carried.summary},
		{"repo", held.repo, carried.repo},
		{"holder_epoch", epochText(held.holderEpoch), epochText(carried.holderEpoch)},
		{"role", held.role, carried.role},
		{"trace_id", held.traceID, carried.traceID},
	} {
		if text.held != "" && text.carried != text.held {
			cut = append(cut, text.name)
		}
	}
	return cut
}

func (f Form) notice(held, carried wordTexts, frameSize int64) ([]byte, error) {
	seq := strconv.FormatUint(f.message.Seq, 10)
	noticeID := id.Keyed(tooLargeReason + "\x00" + f.message.LogID + "\x00" + seq)
	payload := tooLargePayload{
		Reason: tooLargeReason, EventID: carried.eventID, OriginalTopic: carried.topic, StreamSeq: f.message.Seq,
		Size: len(f.message.Data), FrameSize: frameSize, MaxPayload: copyrules.MaxFinishedBody, Source: carried.source,
		SourceSession: carried.sourceSession, PayloadSummary: carried.summary, Repo: carried.repo, Cut: held.cut(carried),
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	named := cmp.Or(payload.EventID, "the message at stream sequence "+seq)
	notice := contracts.Envelope{
		EventID:        noticeID,
		Source:         "envoy",
		SourceEventID:  cmp.Or(payload.EventID, noticeID),
		Topic:          payload.OriginalTopic,
		DedupeKey:      "envoy." + tooLargeReason + "." + noticeID,
		IssuedAt:       f.message.StoredAt / 1e6,
		PayloadSummary: fmt.Sprintf("a message too large to deliver: %s on %s, %d bytes", named, wordField(payload.OriginalTopic), payload.Size),
		Payload:        string(encoded),
		TraceID:        cmp.Or(carried.traceID, noticeID),
		HolderEpoch:    carried.holderEpoch,
		Role:           carried.role,
	}
	if err := notice.Validate(); err != nil {
		return nil, fmt.Errorf("copyform: the word for the message at %d: %w", f.message.Seq, err)
	}
	return json.Marshal(notice)
}

func epochText(epoch *int64) string {
	if epoch == nil {
		return ""
	}
	return strconv.FormatInt(*epoch, 10)
}

func wordField(text string) string {
	return contracts.OneLineSummary(strings.TrimSpace(text))
}

func wordRepo(repo string) string {
	owner, name, _ := strings.Cut(repo, "/")
	if utf8.RuneCountInString(owner) > ownerRunes || utf8.RuneCountInString(name) > repoNameRunes {
		return ""
	}
	return repo
}
