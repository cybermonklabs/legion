package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// ErrNoMessage is wrapped by the error of a read that the stream answered with no message. It never
// proves the message absent: nats-server v2.15.4 gives the same answer for a load error and from a
// leader that lost its quorum (server/jetstream_api.go). LastValue settles it by the stream's index, and
// a caller of NextValue by ListSubjects: a value that the server cannot read hides all behind it.
var ErrNoMessage = errors.New("bus: the stream's leader holds no such message")

// StreamSummary is what a stream's leader says of it: its identity and its last sequence.
type StreamSummary struct {
	ID      string
	LastSeq uint64
}

// ReadStreamSummary reads the summary of stream from its leader.
func ReadStreamSummary(ctx context.Context, api JetStreamAPI, stream string) (StreamSummary, error) {
	info, err := leaderInfo(ctx, api, stream, nil)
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
// nil. The zero StreamValue is a subject that holds nothing.
type StreamValue struct {
	Subject string
	Seq     uint64
	Marker  bool
	Data    []byte
}

// LastValue reads the newest message on subject from the leader of stream. It answers the zero
// StreamValue only where ReadSubject finds the subject empty, and *UnreadableSubjectError where the
// leader lists a message that it does not return.
func LastValue(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (StreamValue, error) {
	request := lastStoredMessageRequest{LastFor: subject}
	stored, err := storedValue(ctx, api, stream, request)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		read, guardErr := ReadSubject(ctx, api, stream, subject, writer)
		if guardErr != nil || !read.Listed {
			return StreamValue{}, guardErr
		}
		stored, err = storedValue(ctx, api, stream, request)
	}
	if err != nil {
		return StreamValue{}, fmt.Errorf("bus: read stream %s's last message on %s: %w", stream, subject, err)
	}
	return stored, nil
}

// NextValue reads the first message at or after seq whose subject filter matches, from the leader of
// stream. It answers ErrNoMessage where the leader returns none.
func NextValue(ctx context.Context, api JetStreamAPI, stream, filter string, seq uint64) (StreamValue, error) {
	stored, err := storedValue(ctx, api, stream, struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{seq, filter})
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return StreamValue{}, fmt.Errorf("%w: stream %s, %s from sequence %d", ErrNoMessage, stream, filter, seq)
	}
	if err != nil {
		return StreamValue{}, fmt.Errorf("bus: read stream %s's next message on %s from sequence %d: %w", stream, filter, seq, err)
	}
	return stored, nil
}

// DirectValue reads the newest message on subject by a direct get, which any server that holds the stream
// can answer, with an old value too. It is for a caller that may read its own subjects alone. It answers
// ErrNoMessage where that server returns none.
func DirectValue(ctx context.Context, api JetStreamAPI, stream, subject string) (StreamValue, error) {
	failed := func(err error) (StreamValue, error) {
		return StreamValue{}, fmt.Errorf("bus: read stream %s's value on %s: %w", stream, subject, err)
	}
	answer, err := api.ask(ctx, api.subject("DIRECT.GET", stream)+"."+subject, nil)
	if err != nil {
		return failed(err)
	}
	switch status := answer.Header.Get("Status"); status {
	case "":
	case "404":
		return failed(ErrNoMessage)
	default:
		return failed(fmt.Errorf("the answer is %s %s", status, answer.Header.Get("Description")))
	}
	seq, err := strconv.ParseUint(answer.Header.Get(jetstream.SequenceHeader), 10, 64)
	if err != nil {
		return failed(fmt.Errorf("the answer names no sequence: %w", err))
	}
	value := StreamValue{Subject: subject, Seq: seq, Marker: IsKeyMarker(answer.Header)}
	if !value.Marker {
		value.Data = append([]byte{}, answer.Data...)
	}
	return value, nil
}

// ListSubjects returns the subjects under filter that the leader of stream lists, in order. The index
// lists a message also where the server cannot read it.
func ListSubjects(ctx context.Context, api JetStreamAPI, stream, filter string) ([]string, error) {
	subjects := map[string]struct{}{}
	for offset := 0; ; {
		info, err := leaderInfo(ctx, api, stream, struct {
			SubjectsFilter string `json:"subjects_filter"`
			Offset         int    `json:"offset,omitempty"`
		}{filter, offset})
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

// IsKeyMarker reports whether header is that of a key-value message that deletes or purges its key.
func IsKeyMarker(header nats.Header) bool { return kvOperation(header) != nats.KeyValuePut }

// ask sends one request and waits for its answer, at most RequestTimeout where ctx has no deadline. A
// stream without a leader answers nothing, also once it has a leader again.
func (api JetStreamAPI) ask(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	if _, isLimited := ctx.Deadline(); !isLimited {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, RequestTimeout)
		defer cancel()
	}
	return api.Requests.RequestWithContext(ctx, subject, body)
}

type leaderAnswer struct {
	Total  int
	State  jetstream.StreamState
	Config jetstream.StreamConfig
}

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
	if err != nil {
		return leaderAnswer{}, err
	}
	cluster := page.Cluster
	if cluster == nil || cluster.Leader == "" || slices.ContainsFunc(cluster.Replicas, func(peer *jetstream.PeerInfo) bool {
		return peer != nil && peer.Name == cluster.Leader
	}) {
		return leaderAnswer{}, errors.New("the copy of the stream that answered is not its leader")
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
		return StreamValue{}, got.Error
	}
	if got.Message == nil {
		return StreamValue{}, errors.New("the stream's answer holds no message")
	}
	value := StreamValue{Subject: got.Message.Subject, Seq: got.Message.Sequence}
	if len(got.Message.Header) > 0 {
		header, err := nats.DecodeHeadersMsg(got.Message.Header)
		if err != nil {
			return StreamValue{}, fmt.Errorf("decode the headers of message %d: %w", got.Message.Sequence, err)
		}
		value.Marker = IsKeyMarker(header)
	}
	if !value.Marker {
		value.Data = append([]byte{}, got.Message.Data...)
	}
	return value, nil
}
