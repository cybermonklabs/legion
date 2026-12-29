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

// StreamSummary is what a stream's leader says of it: its identity and its last sequence.
type StreamSummary struct {
	ID      string
	LastSeq uint64
}

// ReadStreamSummary reads the summary of stream from its leader.
func ReadStreamSummary(ctx context.Context, api JetStreamAPI, stream string) (StreamSummary, error) {
	info, err := ReadStreamInfo(ctx, api, stream)
	if err != nil {
		return StreamSummary{}, err
	}
	return StreamSummary{ID: info.ID, LastSeq: info.State.LastSeq}, nil
}

// StreamInfo is one leader-confirmed snapshot of a store's identity, settings and bounds.
type StreamInfo struct {
	ID     string
	Config jetstream.StreamConfig
	State  jetstream.StreamState
}

// ReadStreamInfo reads the stream's present state and settings from its leader.
func ReadStreamInfo(ctx context.Context, api JetStreamAPI, stream string) (StreamInfo, error) {
	info, err := leaderInfo(ctx, api, stream, nil)
	if err != nil {
		return StreamInfo{}, fmt.Errorf("bus: read stream %s's state: %w", stream, err)
	}
	id := info.Config.Metadata[StreamIDMetadataKey]
	if id == "" {
		return StreamInfo{}, fmt.Errorf("bus: stream %s names no %s", stream, StreamIDMetadataKey)
	}
	return StreamInfo{ID: id, Config: info.Config, State: info.State}, nil
}

// ErrWrongSequence means that a server returned another number instead of the requested message.
var ErrWrongSequence = errors.New("bus: the stream returned a different sequence")

// ErrStreamIdentityChanged means that a read spanned two different stores.
var ErrStreamIdentityChanged = errors.New("bus: the stream identity changed during the read")

// ExactReading carries an exact-number result and the leader's bounds after that read.
// A missing number proves no loss. ReturnedSequence records a server's substitute without its body.
type ExactReading struct {
	Value            StreamValue
	Info             StreamInfo
	ReturnedSequence uint64
}

// ExactValue reads seq alone, with identity snapshots on both sides. ErrNoMessage and
// ErrWrongSequence retain the final identity and bounds, but never supply a substitute value.
func ExactValue(ctx context.Context, api JetStreamAPI, stream string, seq uint64) (ExactReading, error) {
	if seq == 0 {
		return ExactReading{}, errors.New("bus: an exact read needs a sequence above zero")
	}
	before, err := ReadStreamInfo(ctx, api, stream)
	if err != nil {
		return ExactReading{}, err
	}
	got, readErr := ReadExactValue(ctx, api, stream, seq)
	after, err := ReadStreamInfo(ctx, api, stream)
	if err != nil {
		return ExactReading{}, err
	}
	got.Info = after
	if before.ID != after.ID {
		return ExactReading{Info: after}, ErrStreamIdentityChanged
	}
	if after.State.LastSeq < before.State.LastSeq {
		return ExactReading{Info: after}, ErrStreamWentBack
	}
	return got, readErr
}

// ReadExactValue requests only seq, without a search or an identity reading. Its caller must
// validate the store's identity and bounds around the read before using the returned value.
func ReadExactValue(ctx context.Context, api JetStreamAPI, stream string, seq uint64) (ExactReading, error) {
	if seq == 0 {
		return ExactReading{}, errors.New("bus: an exact read needs a sequence above zero")
	}
	value, err := storedValue(ctx, api, stream, struct {
		Seq uint64 `json:"seq"`
	}{seq})
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return ExactReading{}, ErrNoMessage
	}
	if err != nil {
		return ExactReading{}, err
	}
	if value.Seq != seq {
		return ExactReading{ReturnedSequence: value.Seq}, ErrWrongSequence
	}
	return ExactReading{Value: value}, nil
}

// StreamValue is one stored message of a key-value stream. Marker reports a deleted key, whose Data is
// nil. The zero StreamValue is a subject that holds nothing.
type StreamValue struct {
	Subject  string
	Seq      uint64
	Marker   bool
	Data     []byte
	Header   []byte
	StoredAt time.Time
}

// LastValue reads the newest message on subject from the leader of stream. It answers the zero
// StreamValue only where the leader's index does not list the subject, and *UnreadableSubjectError where
// the leader goes on listing a message that it does not return.
func LastValue(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (StreamValue, error) {
	stored, err := lastStored(ctx, api, stream, subject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return listedValue(ctx, api, stream, subject, writer)
	}
	return stored, err
}

func lastStored(ctx context.Context, api JetStreamAPI, stream, subject string) (StreamValue, error) {
	stored, err := storedValue(ctx, api, stream, lastStoredMessageRequest{LastFor: subject})
	if err != nil {
		return StreamValue{}, fmt.Errorf("bus: read stream %s's last message on %s: %w", stream, subject, err)
	}
	if stored.Subject != subject {
		return StreamValue{}, fmt.Errorf("bus: stream %s returned subject %s instead of %s", stream, stored.Subject, subject)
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
	subjects, _, err := listSubjects(ctx, api, stream, filter, false)
	return subjects, err
}

// ListSubjectsInfo returns the subject index with the identity and bounds of its leader reading.
// All pages must name the same store and last number, so a partial index never counts as whole.
func ListSubjectsInfo(ctx context.Context, api JetStreamAPI, stream, filter string) ([]string, StreamInfo, error) {
	return listSubjects(ctx, api, stream, filter, true)
}

func listSubjects(ctx context.Context, api JetStreamAPI, stream, filter string, identified bool) ([]string, StreamInfo, error) {
	subjects := map[string]struct{}{}
	var snapshot StreamInfo
	for offset := 0; ; {
		info, err := leaderInfo(ctx, api, stream, struct {
			SubjectsFilter string `json:"subjects_filter"`
			Offset         int    `json:"offset,omitempty"`
		}{filter, offset})
		if err != nil {
			return nil, StreamInfo{}, fmt.Errorf("bus: read stream %s's index of %s: %w", stream, filter, err)
		}
		if identified {
			id := info.Config.Metadata[StreamIDMetadataKey]
			if id == "" {
				return nil, StreamInfo{}, fmt.Errorf("bus: stream %s names no %s", stream, StreamIDMetadataKey)
			}
			if offset != 0 && (snapshot.ID != id || snapshot.State.LastSeq != info.State.LastSeq) {
				return nil, StreamInfo{}, errors.New("bus: stream changed while its subject index was read")
			}
			snapshot = StreamInfo{ID: id, Config: info.Config, State: info.State}
		}
		for subject := range info.State.Subjects {
			subjects[subject] = struct{}{}
		}
		offset += len(info.State.Subjects)
		if offset >= info.Total || len(info.State.Subjects) == 0 {
			return slices.Sorted(maps.Keys(subjects)), snapshot, nil
		}
	}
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

func leaderRuleHolds(cluster *jetstream.ClusterInfo, replicas int) bool {
	return answeredByLeader(cluster) == nil && (cluster.LeaderSince != nil || replicas <= 1)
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
	eventline.APIError("leaderInfo", "STREAM.INFO", err)
	if err != nil {
		return leaderAnswer{}, err
	}
	if !leaderRuleHolds(page.Cluster, page.Config.Replicas) {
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
			Header   []byte    `json:"hdrs,omitempty"`
			Data     []byte    `json:"data,omitempty"`
			StoredAt time.Time `json:"time"`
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
	value := StreamValue{
		Subject: got.Message.Subject, Seq: got.Message.Sequence,
		Header: got.Message.Header, StoredAt: got.Message.StoredAt,
	}
	if len(got.Message.Header) > 0 {
		header, err := nats.DecodeHeadersMsg(got.Message.Header)
		if err != nil {
			return StreamValue{}, fmt.Errorf("decode the headers of message %d: %w", got.Message.Sequence, err)
		}
		value.Marker = kvOperation(header) != nats.KeyValuePut
	}
	if !value.Marker {
		value.Data = got.Message.Data
		if value.Data == nil {
			value.Data = []byte{}
		}
	}
	return value, nil
}
