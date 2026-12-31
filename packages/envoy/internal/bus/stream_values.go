package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
)

// StreamSummary is what a stream's leader says of it: its identity and its last sequence.
type StreamSummary struct {
	ID      string
	LastSeq uint64
}

// ReadStreamSummary reads the summary of stream from its leader.
func ReadStreamSummary(ctx context.Context, api JetStreamAPI, stream string) (StreamSummary, error) {
	info, err := askTwiceWithin(ctx, func(ctx context.Context) (leaderAnswer, error) { return leaderInfo(ctx, api, stream, "", 0) })
	if err != nil {
		return StreamSummary{}, fmt.Errorf("bus: read stream %s's state: %w", stream, err)
	}
	id := info.Config.Metadata[StreamIDMetadataKey]
	if id == "" {
		return StreamSummary{}, fmt.Errorf("bus: stream %s names no %s", stream, StreamIDMetadataKey)
	}
	return StreamSummary{ID: id, LastSeq: info.State.LastSeq}, nil
}

// StreamValue is one stored message of a key-value stream. Marker reports a deleted key, whose Data is
// nil. FromServer says that the server can have written the message: its header block is none that a
// client writes (WrittenByClient). A message without a header says nothing of it. The zero StreamValue is
// a subject that holds nothing.
type StreamValue struct {
	Subject string
	Seq     uint64
	Marker  bool
	Data    []byte

	FromServer bool
}

// LastValue reads the newest message on subject from the leader of stream. It answers the zero
// StreamValue only where the leader's index does not list the subject, and *UnreadableSubjectError where
// the leader goes on listing a message that it does not return.
func LastValue(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (StreamValue, error) {
	stored, err := askTwiceWithin(ctx, func(ctx context.Context) (StreamValue, error) { return lastStored(ctx, api, stream, subject) })
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return listedValue(ctx, api, stream, subject, writer)
	}
	return stored, err
}

func lastStored(ctx context.Context, api JetStreamAPI, stream, subject string) (StreamValue, error) {
	stored, err := storedValue(ctx, api, stream, subject, lastStoredMessageRequest{LastFor: subject})
	if err != nil {
		return StreamValue{}, fmt.Errorf("bus: read stream %s's last message on %s: %w", stream, subject, err)
	}
	return stored, nil
}

// NextValue reads the first message at or after seq whose subject filter matches, from the leader of
// stream. It answers ErrNoMessage where the leader returns none, which proves nothing: a value that the
// server cannot read hides all behind it. A caller settles that by ListSubjects.
func NextValue(ctx context.Context, api JetStreamAPI, stream, filter string, seq uint64) (StreamValue, error) {
	stored, err := askTwiceWithin(ctx, func(ctx context.Context) (StreamValue, error) {
		next, err := storedValue(ctx, api, stream, filter, struct {
			Seq     uint64 `json:"seq"`
			NextFor string `json:"next_by_subj"`
		}{seq, filter})
		if err != nil {
			return StreamValue{}, err
		}
		return next, refuseOlder(seq, next.Seq)
	})
	if errors.Is(err, jetstream.ErrMsgNotFound) {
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
		info, err := askTwiceWithin(ctx, func(ctx context.Context) (leaderAnswer, error) { return leaderInfo(ctx, api, stream, filter, offset) })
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

func askTwiceWithin[A any](ctx context.Context, ask func(context.Context) (A, error)) (A, error) {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	return AskTwice(func() (A, error) { return ask(ctx) })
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

func leaderInfo(ctx context.Context, api JetStreamAPI, stream, filter string, offset int) (leaderAnswer, error) {
	var body []byte
	if filter != "" {
		var err error
		if body, err = json.Marshal(struct {
			SubjectsFilter string `json:"subjects_filter"`
			Offset         int    `json:"offset,omitempty"`
		}{filter, offset}); err != nil {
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
	if AnsweredByLeader(page.Cluster, page.Config.Replicas) != nil {
		return leaderAnswer{}, errNotLeader
	}
	if err := page.refuseCrossed(stream, filter); err != nil {
		return leaderAnswer{}, err
	}
	return leaderAnswer{Total: page.Total, State: *page.State, Config: page.Config}, nil
}

func storedValue(ctx context.Context, api JetStreamAPI, stream, filter string, request any) (StreamValue, error) {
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
			Subject  string `json:"subject"`
			Sequence uint64 `json:"seq"`
			Header   []byte `json:"hdrs,omitempty"`
			Data     []byte `json:"data,omitempty"`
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
	if err := RefuseCrossed(filter, got.Message.Subject); err != nil {
		return StreamValue{}, err
	}
	value := StreamValue{Subject: got.Message.Subject, Seq: got.Message.Sequence}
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
