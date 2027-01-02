package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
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
	info, err := ReadStreamInfo(ctx, api, stream)
	if err != nil {
		return StreamSummary{LastSeq: info.State.LastSeq}, err
	}
	return StreamSummary{ID: info.ID, FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq}, nil
}

// StreamInfo is one leader-confirmed snapshot of a store's identity, settings and bounds. Created is
// when the store was made, and At when the server answered, by the server's clock.
type StreamInfo struct {
	ID      string
	Config  jetstream.StreamConfig
	State   jetstream.StreamState
	Created time.Time
	At      time.Time
}

// Ends is the reading in the form that OldEnd judges.
func (i StreamInfo) Ends() NotificationStreamState {
	return NotificationStreamState{
		FirstSeq: i.State.FirstSeq, LastSeq: i.State.LastSeq, FirstTime: i.State.FirstTime, LastTime: i.State.LastTime,
		Epoch: StreamEpoch(i.Created), Now: i.At, MaxAge: i.Config.MaxAge, Replicas: i.Config.Replicas,
	}
}

// ReadStreamInfo reads the stream's present state and settings from its leader. For a stream without an
// identity it returns them beside ErrNoStreamID.
func ReadStreamInfo(ctx context.Context, api JetStreamAPI, stream string) (StreamInfo, error) {
	info, err := leaderInfo(ctx, api, stream, nil)
	if err != nil {
		return StreamInfo{}, fmt.Errorf("bus: read stream %s's state: %w", stream, err)
	}
	read := info.StreamInfo()
	if read.ID == "" {
		return read, fmt.Errorf("bus: stream %s: %w", stream, ErrNoStreamID)
	}
	return read, nil
}

// ErrNoMessage says that the stream's leader returned no message for the number or the filter that a read asked for.
// It never proves the message absent: nats-server v2.15.4 gives the same answer for a load error and from a leader
// that lost its quorum (server/jetstream_api.go). A caller proves absence only by a bound that it reads after the
// miss and that a stale answer can only weaken, such as the stream's first sequence above the place searched, or by a
// SubjectIndex that leaves the subject out, and that for the time of its reading alone.
var ErrNoMessage = errors.New("bus: the stream's leader holds no such message")

// ErrWrongSequence means that a server returned another number instead of the requested message.
var ErrWrongSequence = fmt.Errorf("bus: the stream returned a different sequence: %w", ErrOtherAnswer)

// ErrBrokenHeader says that nats.go cannot decode the header of a stored message. NATS stores such a message from any
// client, and nats.go gives it to a subscriber without a header.
var ErrBrokenHeader = errors.New("bus: the header of a stored message cannot be decoded")

// ErrStreamIdentityChanged means that a read spanned two different stores.
var ErrStreamIdentityChanged = errors.New("bus: the stream identity changed during the read")

// ExactReading carries an exact-number result and the leader's bounds after that read.
// Header is Value's header as nats.go decodes it, and nil where nats.go cannot.
// A missing number proves no loss. ReturnedSequence records a server's substitute without its body.
type ExactReading struct {
	Value            StreamValue
	Header           nats.Header
	Info             StreamInfo
	ReturnedSequence uint64
}

// ReadExactValue requests only seq, without a search or an identity reading. Its caller must
// validate the store's identity and bounds around the read before using the returned value.
// A message with a broken header comes together with ErrBrokenHeader. Data is the body as it is stored, whatever the
// header says: any client can set the header of a deleted key on a message of a stream that holds no keys.
func ReadExactValue(ctx context.Context, api JetStreamAPI, stream string, seq uint64) (ExactReading, error) {
	if seq == 0 {
		return ExactReading{}, errors.New("bus: an exact read needs a sequence above zero")
	}
	value, header, err := storedValue(ctx, api, stream, struct {
		Seq uint64 `json:"seq"`
	}{seq})
	if LeaderReturnedNoMessage(err) {
		return ExactReading{}, ErrNoMessage
	}
	if err != nil && !errors.Is(err, ErrBrokenHeader) {
		return ExactReading{}, err
	}
	if value.Seq != seq {
		return ExactReading{ReturnedSequence: value.Seq}, ErrWrongSequence
	}
	return ExactReading{Value: value, Header: header}, err
}

// StreamValue is one stored message. StoredAt is when the server took it. Marker says that its header is
// that of a deleted key: the reads of a key, LastValue and NextValue, then give no Data. FromServer says
// that the server can have written the message: its header block is none that a client writes
// (WrittenByClient). A message without a header says nothing of it. The zero StreamValue is a subject that
// holds nothing.
type StreamValue struct {
	Subject  string
	Seq      uint64
	Marker   bool
	Data     []byte
	Header   []byte
	StoredAt time.Time

	FromServer bool
}

// LastValue reads the newest message on subject from the leader of stream. It answers the zero
// StreamValue only where the leader's index does not list the subject, and *UnreadableSubjectError where
// the leader goes on listing a message that it does not return. A server can give one request the answer
// of another, so each read here refuses an answer that names another stream, or a subject outside the one
// it asked for. A message with a broken header comes together with ErrBrokenHeader, as from NextValue.
// Under the header of a deleted key it gives Marker and no Data. Any client can set that header, also on a
// message of a stream that holds no keys.
func LastValue(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (StreamValue, error) {
	stored, err := lastStored(ctx, api, stream, subject)
	if LeaderReturnedNoMessage(err) {
		return listedValue(ctx, api, stream, subject, writer)
	}
	return stored, err
}

func lastStored(ctx context.Context, api JetStreamAPI, stream, subject string) (StreamValue, error) {
	stored, err := storedKey(ctx, api, stream, lastStoredMessageRequest{LastFor: subject})
	if stored, err = onSubject(subject, stored, err); err != nil {
		return stored, fmt.Errorf("bus: read stream %s's last message on %s: %w", stream, subject, err)
	}
	return stored, nil
}

func onSubject(asked string, stored StreamValue, err error) (StreamValue, error) {
	if err != nil && !errors.Is(err, ErrBrokenHeader) {
		return StreamValue{}, err
	}
	if outside := RefuseOutside(asked, stored.Subject); outside != nil {
		return StreamValue{}, outside
	}
	return stored, err
}

// NextValue reads the first message at or after seq whose subject filter matches, from the leader of
// stream. It answers ErrNoMessage where the leader returns none, which proves nothing: a value that the
// server cannot read hides all behind it. A caller settles that by ListSubjects. Like LastValue it gives no
// Data under the header of a deleted key.
func NextValue(ctx context.Context, api JetStreamAPI, stream, filter string, seq uint64) (StreamValue, error) {
	stored, err := storedKey(ctx, api, stream, struct {
		Seq     uint64 `json:"seq"`
		NextFor string `json:"next_by_subj"`
	}{seq, filter})
	stored, err = onSubject(filter, stored, err)
	if stored.Seq != 0 {
		if before := refuseBefore(seq, stored.Seq); before != nil {
			stored, err = StreamValue{}, before
		}
	}
	if LeaderReturnedNoMessage(err) {
		return StreamValue{}, fmt.Errorf("%w: stream %s, %s from sequence %d", ErrNoMessage, stream, filter, seq)
	}
	if err != nil {
		return stored, fmt.Errorf("bus: read stream %s's next message on %s from sequence %d: %w", stream, filter, seq, err)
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
// All pages must name the same store, last number and count of subjects, so a partial index never counts as whole.
func ListSubjectsInfo(ctx context.Context, api JetStreamAPI, stream, filter string) ([]string, StreamInfo, error) {
	return listSubjects(ctx, api, stream, filter, true)
}

func listSubjects(ctx context.Context, api JetStreamAPI, stream, filter string, identified bool) ([]string, StreamInfo, error) {
	subjects := map[string]struct{}{}
	var snapshot StreamInfo
	var total int
	for offset := 0; ; {
		info, err := subjectsInfo(ctx, api, stream, filter, offset)
		if err != nil {
			return nil, StreamInfo{}, fmt.Errorf("bus: read stream %s's index of %s: %w", stream, filter, err)
		}
		if identified {
			read := info.StreamInfo()
			if read.ID == "" {
				return nil, StreamInfo{}, fmt.Errorf("bus: stream %s: %w", stream, ErrNoStreamID)
			}
			cutShort := len(info.State.Subjects) == 0 && offset < info.Total
			if cutShort || offset != 0 && (snapshot.ID != read.ID || snapshot.State.LastSeq != read.State.LastSeq || total != info.Total) {
				return nil, StreamInfo{}, errors.New("bus: stream changed while its subject index was read")
			}
			snapshot, total = read, info.Total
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
		if err := RefuseOutside(filter, subject); err != nil {
			return leaderAnswer{}, err
		}
	}
	return info, nil
}

// RefuseOutside ends with ErrOtherAnswer where the answer to a question about the subjects asked names a subject
// outside them. A client can publish on a literal `>` (ConcreteSubject), and the server finds such a subject under
// `*`, so a `>` in the answered subject is a word as any other.
func RefuseOutside(asked, answered string) error {
	words := strings.Split(answered, ".")
	for i, word := range words {
		if word == ">" {
			words[i] = "*"
		}
	}
	if !TokensContain(strings.Split(asked, "."), words) {
		return fmt.Errorf("%w: the stream's answer names subject %q, outside %q", ErrOtherAnswer, answered, asked)
	}
	return nil
}

// refuseBefore ends with ErrOtherAnswer where the answer to a question for the first message from a number on
// names an earlier one.
func refuseBefore(from, answered uint64) error {
	if answered < from {
		return fmt.Errorf("%w: the stream's answer is message %d, before %d", ErrOtherAnswer, answered, from)
	}
	return nil
}

// RefuseOtherStream ends with ErrOtherAnswer where the answer to a question about the stream asked names another
// one.
func RefuseOtherStream(asked, answered string) error {
	if answered != asked {
		return fmt.Errorf("%w: the question for stream %s was answered with stream %q", ErrOtherAnswer, asked, answered)
	}
	return nil
}

// RefuseOtherStreamInfo is RefuseOtherStream for an answer whose error its caller has not looked at yet. An error
// names no stream, so only the type of such an answer says that it answers a STREAM.INFO.
func RefuseOtherStreamInfo(asked, answeredType, answered string, failed bool) error {
	if answeredType != "io.nats.jetstream.api.v1.stream_info_response" {
		return fmt.Errorf("%w: the question for stream %s was answered with %q", ErrOtherAnswer, asked, answeredType)
	}
	if failed {
		return nil
	}
	return RefuseOtherStream(asked, answered)
}

// HoldsSequence judges a read by number that found nothing, by the rule of StoredMessageAt: it reports
// whether the leader of stream holds a message at seq, though it cannot read it.
func HoldsSequence(ctx context.Context, api JetStreamAPI, stream string, seq uint64) (bool, error) {
	held, _, err := ReachedSequence(ctx, api, stream, seq)
	return held, err
}

// ReachedSequence is HoldsSequence for a caller that knows that seq was stored: isReached is false where the
// leader's last number is lower, so that a leader that lags says nothing about seq.
func ReachedSequence(ctx context.Context, api JetStreamAPI, stream string, seq uint64) (held, isReached bool, err error) {
	held, err = holdsSequence(seq, func(removed removedRequest) (jetstream.StreamState, error) {
		info, err := leaderInfo(ctx, api, stream, removed)
		isReached = info.State.LastSeq >= seq
		return info.State, err
	}, func() (uint64, error) {
		first, err := NextValue(ctx, api, stream, ">", 1)
		return first.Seq, err
	})
	if err != nil {
		return false, false, fmt.Errorf("bus: judge sequence %d of stream %s: %w", seq, stream, err)
	}
	return held, isReached, nil
}

// MessageAt reads message seq of stream at the stream's leader. Its error is nats.ErrMsgNotFound where the
// leader returns none (LeaderReturnedNoMessage). An answer can name another number, which the caller checks.
// A jetstream.Stream would ask any copy of a stream that allows direct gets, and a copy can lag.
func MessageAt(ctx context.Context, api JetStreamAPI, stream string, seq uint64) (*jetstream.RawStreamMsg, error) {
	return readMessage(ctx, api, stream, struct {
		Seq uint64 `json:"seq"`
	}{seq})
}

// NewestMessage reads the newest message under filter as MessageAt does. An answer can name a subject
// outside filter, which the caller checks.
func NewestMessage(ctx context.Context, api JetStreamAPI, stream, filter string) (*jetstream.RawStreamMsg, error) {
	return readMessage(ctx, api, stream, lastStoredMessageRequest{LastFor: filter})
}

func readMessage(ctx context.Context, api JetStreamAPI, stream string, request any) (*jetstream.RawStreamMsg, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	answer, err := api.Requests.RequestWithContext(ctx, api.subject("STREAM.MSG.GET", stream), body)
	if err != nil {
		return nil, err
	}
	stored, err := readStoredMessage[storedAnswer](stream, answer.Data)
	eventline.APIError("readMessage", "STREAM.MSG.GET", err)
	if err != nil {
		return nil, err
	}
	message := &jetstream.RawStreamMsg{Subject: stored.Subject, Sequence: stored.Sequence, Data: stored.Data, Time: stored.Time}
	if len(stored.Header) > 0 {
		if message.Header, err = nats.DecodeHeadersMsg(stored.Header); err != nil {
			return nil, fmt.Errorf("bus: read the header of message %d of stream %s: %w", stored.Sequence, stream, err)
		}
	}
	return message, nil
}

func (api JetStreamAPI) ask(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	return api.Requests.RequestWithContext(ctx, subject, body)
}

type leaderAnswer struct {
	Total   int
	State   jetstream.StreamState
	Config  jetstream.StreamConfig
	Created time.Time
	At      time.Time
}

func (a leaderAnswer) StreamInfo() StreamInfo {
	return StreamInfo{ID: a.Config.Metadata[StreamIDMetadataKey], Config: a.Config, State: a.State, Created: a.Created, At: a.At}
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
	page, err := decodeSubjectsPage(answer.Data, stream)
	eventline.APIError("leaderInfo", "STREAM.INFO", err)
	if err != nil {
		return leaderAnswer{}, err
	}
	if err := answeredByLeader(page.Cluster, page.Config.Replicas); err != nil {
		return leaderAnswer{}, err
	}
	return leaderAnswer{Total: page.Total, State: *page.State, Config: page.Config, Created: page.Created, At: page.At}, nil
}

func storedKey(ctx context.Context, api JetStreamAPI, stream string, request any) (StreamValue, error) {
	value, _, err := storedValue(ctx, api, stream, request)
	if value.Marker {
		value.Data = nil
	}
	return value, err
}

func storedValue(ctx context.Context, api JetStreamAPI, stream string, request any) (StreamValue, nats.Header, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return StreamValue{}, nil, err
	}
	answer, err := api.ask(ctx, api.subject("STREAM.MSG.GET", stream), body)
	if err != nil {
		return StreamValue{}, nil, err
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
		return StreamValue{}, nil, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if got.Error != nil {
		eventline.APIErrorCode("storedValue", "STREAM.MSG.GET", int(got.Error.ErrorCode))
		return StreamValue{}, nil, got.Error
	}
	if got.Message == nil {
		return StreamValue{}, nil, fmt.Errorf("%w: %w: the stream's answer holds no message", ErrOtherAnswer, jetstream.ErrInvalidJetStreamResponse)
	}
	value := StreamValue{
		Subject: got.Message.Subject, Seq: got.Message.Sequence,
		Header: got.Message.Header, Data: got.Message.Data, StoredAt: got.Message.StoredAt,
	}
	if value.Data == nil {
		value.Data = []byte{}
	}
	var header nats.Header
	var broken error
	if len(got.Message.Header) > 0 {
		value.FromServer = !WrittenByClient(got.Message.Header)
		if header, err = nats.DecodeHeadersMsg(got.Message.Header); err != nil {
			broken = fmt.Errorf("%w: message %d: %w", ErrBrokenHeader, got.Message.Sequence, err)
		}
		value.Marker = kvOperation(header) != nats.KeyValuePut
	}
	return value, header, broken
}
