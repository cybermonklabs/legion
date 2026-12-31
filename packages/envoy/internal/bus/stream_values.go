package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
)

// StreamSummary is what a stream's leader says of it: its identity, and the sequences of its first and
// its last message. An empty stream's FirstSeq is the sequence after its last one, and 0 where it has
// held none.
type StreamSummary struct {
	ID       string
	FirstSeq uint64
	LastSeq  uint64
}

// ReadStreamSummary reads the summary of stream from its leader. For a stream without an identity it
// returns the last sequence beside ErrNoStreamID.
func ReadStreamSummary(ctx context.Context, api JetStreamAPI, stream string) (StreamSummary, error) {
	info, err := leaderInfo(ctx, api, stream, nil)
	if err != nil {
		return StreamSummary{}, fmt.Errorf("bus: read stream %s's state: %w", stream, err)
	}
	id := info.Config.Metadata[StreamIDMetadataKey]
	if id == "" {
		return StreamSummary{LastSeq: info.State.LastSeq}, fmt.Errorf("bus: stream %s: %w", stream, ErrNoStreamID)
	}
	return StreamSummary{ID: id, FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq}, nil
}

// StreamValue is one stored message of a key-value stream. Stored is when the server took it. Marker
// reports a deleted key, whose Data is nil. FromServer says that the server can have written the message:
// its header block is none that a client writes (WrittenByClient). A message without a header says nothing
// of it. The zero StreamValue is a subject that holds nothing.
type StreamValue struct {
	Subject string
	Seq     uint64
	Stored  time.Time
	Marker  bool
	Data    []byte

	FromServer bool
}

// LastValue reads the newest message on subject from the leader of stream. It answers the zero
// StreamValue only where the leader's index does not list the subject, and *UnreadableSubjectError where
// the leader goes on listing a message that it does not return. A server can give one request the answer
// of another, so each read here refuses an answer that names another stream, or a subject outside the one
// it asked for.
func LastValue(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (StreamValue, error) {
	stored, err := lastStored(ctx, api, stream, subject)
	if LeaderReturnedNoMessage(err) {
		return listedValue(ctx, api, stream, subject, writer)
	}
	return stored, err
}

func lastStored(ctx context.Context, api JetStreamAPI, stream, subject string) (StreamValue, error) {
	stored, err := storedValue(ctx, api, stream, lastStoredMessageRequest{LastFor: subject})
	if err == nil {
		err = refuseOutside(subject, stored.Subject)
	}
	if err != nil {
		return StreamValue{}, fmt.Errorf("bus: read stream %s's last message on %s: %w", stream, subject, err)
	}
	return stored, nil
}

// NextValue reads the first message at or after seq whose subject filter matches, from the leader of
// stream. It answers ErrNoMessage where the leader returns none, which proves nothing: a value that the
// server cannot read hides all behind it. A caller settles that by ListSubjects.
func NextValue(ctx context.Context, api JetStreamAPI, stream, filter string, seq uint64) (StreamValue, error) {
	stored, err := storedValue(ctx, api, stream, struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{seq, filter})
	if err == nil {
		err = refuseOutside(filter, stored.Subject)
	}
	if err == nil && stored.Seq < seq {
		err = fmt.Errorf("the stream's answer is message %d", stored.Seq)
	}
	if LeaderReturnedNoMessage(err) {
		return StreamValue{}, fmt.Errorf("%w: stream %s, %s from sequence %d", ErrNoMessage, stream, filter, seq)
	}
	if err != nil {
		return StreamValue{}, fmt.Errorf("bus: read stream %s's next message on %s from sequence %d: %w", stream, filter, seq, err)
	}
	return stored, nil
}

// ListSubjects returns the subjects under filter that the leader of stream lists, in order. The index
// lists a message also where the server cannot read it.
func ListSubjects(ctx context.Context, api JetStreamAPI, stream, filter string) ([]string, error) {
	subjects := map[string]struct{}{}
	for offset := 0; ; {
		info, err := subjectsInfo(ctx, api, stream, filter, offset)
		if err != nil {
			return nil, fmt.Errorf("bus: read stream %s's index of %s: %w", stream, filter, err)
		}
		for subject := range info.State.Subjects {
			subjects[subject] = struct{}{}
		}
		offset += len(info.State.Subjects)
		if offset >= info.Total || len(info.State.Subjects) == 0 {
			return slices.Sorted(maps.Keys(subjects)), nil
		}
	}
}

// CountOnSubject returns how many messages the leader of stream holds on subject, which names no wildcard.
func CountOnSubject(ctx context.Context, api JetStreamAPI, stream, subject string) (uint64, error) {
	info, err := subjectsInfo(ctx, api, stream, subject, 0)
	if err != nil {
		return 0, fmt.Errorf("bus: count stream %s's messages on %s: %w", stream, subject, err)
	}
	return info.State.Subjects[subject], nil
}

func subjectsInfo(ctx context.Context, api JetStreamAPI, stream, filter string, offset int) (leaderAnswer, error) {
	info, err := leaderInfo(ctx, api, stream, struct {
		SubjectsFilter string `json:"subjects_filter"`
		Offset         int    `json:"offset,omitempty"`
	}{filter, offset})
	if err != nil {
		return leaderAnswer{}, err
	}
	for subject := range info.State.Subjects {
		if err := refuseOutside(filter, subject); err != nil {
			return leaderAnswer{}, err
		}
	}
	return info, nil
}

func refuseOutside(asked, answered string) error {
	if !SubjectContains(asked, answered) {
		return fmt.Errorf("the stream's answer names subject %q, outside %q", answered, asked)
	}
	return nil
}

func (api JetStreamAPI) ask(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	return api.Requests.RequestWithContext(ctx, subject, body)
}

type leaderAnswer struct {
	Total  int
	State  jetstream.StreamState
	Config jetstream.StreamConfig
}

var errNotLeader = errors.New("the copy of the stream that answered is not its leader")

func leaderInfo(ctx context.Context, api JetStreamAPI, stream string, request any) (leaderAnswer, error) {
	var body []byte
	if request != nil {
		var err error
		if body, err = json.Marshal(request); err != nil {
			return leaderAnswer{}, err
		}
	}
	answer, err := api.ask(ctx, api.subject("STREAM.INFO", stream), body)
	if err != nil {
		return leaderAnswer{}, err
	}
	page, err := decodeSubjectsPage(answer.Data)
	eventline.APIError("leaderInfo", "STREAM.INFO", err)
	if err != nil {
		return leaderAnswer{}, err
	}
	if page.Config.Name != stream {
		return leaderAnswer{}, fmt.Errorf("the answer is of stream %q", page.Config.Name)
	}
	if answeredByLeader(page.Cluster, page.Config.Replicas) != nil {
		return leaderAnswer{}, errNotLeader
	}
	return leaderAnswer{Total: page.Total, State: *page.State, Config: page.Config}, nil
}

func storedValue(ctx context.Context, api JetStreamAPI, stream string, request any) (StreamValue, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return StreamValue{}, err
	}
	answer, err := api.ask(ctx, api.subject("STREAM.MSG.GET", stream), body)
	if err != nil {
		return StreamValue{}, err
	}
	var got struct {
		Error   *jetstream.APIError `json:"error,omitempty"`
		Message *struct {
			Subject  string    `json:"subject"`
			Sequence uint64    `json:"seq"`
			Time     time.Time `json:"time"`
			Header   []byte    `json:"hdrs,omitempty"`
			Data     []byte    `json:"data,omitempty"`
		} `json:"message,omitempty"`
	}
	if err := json.Unmarshal(answer.Data, &got); err != nil {
		return StreamValue{}, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if got.Error != nil {
		eventline.APIErrorCode("storedValue", "STREAM.MSG.GET", int(got.Error.ErrorCode))
		return StreamValue{}, got.Error
	}
	if got.Message == nil {
		return StreamValue{}, errors.New("the stream's answer holds no message")
	}
	value := StreamValue{Subject: got.Message.Subject, Seq: got.Message.Sequence, Stored: got.Message.Time}
	if len(got.Message.Header) > 0 {
		value.FromServer = !WrittenByClient(got.Message.Header)
		header, err := nats.DecodeHeadersMsg(got.Message.Header)
		if err != nil {
			return StreamValue{}, fmt.Errorf("decode the headers of message %d: %w", got.Message.Sequence, err)
		}
		value.Marker = kvOperation(header) != nats.KeyValuePut
	}
	if !value.Marker {
		value.Data = append([]byte{}, got.Message.Data...)
	}
	return value, nil
}
