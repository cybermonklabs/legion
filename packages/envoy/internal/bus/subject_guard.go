package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/metrics"
)

var ErrSubjectExists = errors.New("the subject holds a value")

type SubjectExistsError struct {
	Stream, Subject string
	Seq             uint64
}

func (e *SubjectExistsError) Error() string {
	return fmt.Sprintf("bus: stream %s, subject %s holds a value at sequence %d: %v", e.Stream, e.Subject, e.Seq, ErrSubjectExists)
}

func (e *SubjectExistsError) Is(target error) bool { return target == ErrSubjectExists }

var ErrCreateUnknown = errors.New("the guarded create's write was refused and its subject holds no value")

var ErrUnreadableSubject = errors.New("the stream's leader lists the subject but cannot read its last message")

type UnreadableSubjectError struct {
	Stream, Subject string
}

func (e *UnreadableSubjectError) Error() string {
	return fmt.Sprintf("bus: stream %s, subject %s: %v", e.Stream, e.Subject, ErrUnreadableSubject)
}

func (e *UnreadableSubjectError) Is(target error) bool { return target == ErrUnreadableSubject }

func RegisterUnreadableSubjects(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter("envoy_unreadable_subject_total",
		"Subjects a stream's leader lists in its index but whose last message it cannot read, by stream and writer; each read wrote nothing")
}

const CatchupWriter = "catchup"

type JetStreamAPI struct {
	Requests interface {
		RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
	}
	Prefix     string
	Unreadable *metrics.Counter
}

func (api JetStreamAPI) subject(kind, stream string) string {
	prefix := strings.TrimSuffix(api.Prefix, ".")
	if prefix == "" {
		prefix = "$JS.API"
	}
	return prefix + "." + kind + "." + stream
}

func (api JetStreamAPI) RegisterUnreadableSeries(stream, writer string) {
	api.Unreadable.Declare(unreadableLabels(stream, writer)...)
}

func unreadableLabels(stream, writer string) [][2]string {
	return [][2]string{{"stream", stream}, {"writer", writer}}
}

type SubjectRead struct {
	Listed bool
	Seq    uint64
	Marker bool
}

// SubjectMessageRead is what ReadSubjectMessage answers of one subject: what the stream's leader
// holds there (Read), its last message (the zero message where the subject is not listed), and
// LastSeq, the stream's last sequence in the filtered STREAM.INFO that decided the answer.
type SubjectMessageRead struct {
	Read    SubjectRead
	Message SubjectMessage
	LastSeq uint64
}

func ReadSubject(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (SubjectRead, error) {
	if recorder, owner := api.recording(); recorder != nil {
		return recorder.subjectRead(owner, stream, subject, func() (SubjectRead, error) { return readSubject(ctx, api, stream, subject, writer) })
	}
	return readSubject(ctx, api, stream, subject, writer)
}

func readSubject(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (SubjectRead, error) {
	read, err := ReadSubjectMessage(ctx, api, stream, subject, writer)
	return read.Read, err
}

// ReadSubjectMessage reads what stream's leader holds on subject as ReadSubject does, and answers
// the subject's last message beside it.
func ReadSubjectMessage(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (SubjectMessageRead, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, RequestTimeout)
		defer cancel()
	}
	read, err := readSubjectOnce(ctx, api, stream, subject)
	if !errors.Is(err, jetstream.ErrMsgNotFound) {
		return read, err
	}
	read, err = readSubjectOnce(ctx, api, stream, subject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		api.Unreadable.Inc(unreadableLabels(stream, writer)...)
		return SubjectMessageRead{}, &UnreadableSubjectError{Stream: stream, Subject: subject}
	}
	return read, err
}

func readSubjectOnce(ctx context.Context, api JetStreamAPI, stream, subject string) (SubjectMessageRead, error) {
	listed, lastSeq, err := subjectListed(ctx, api, stream, subject)
	if err != nil {
		return SubjectMessageRead{}, fmt.Errorf("bus: read stream %s's index of %s: %w", stream, subject, err)
	}
	if !listed {
		return SubjectMessageRead{LastSeq: lastSeq}, nil
	}
	read, message, err := lastOnSubject(ctx, api, stream, subject)
	if err != nil && !errors.Is(err, jetstream.ErrMsgNotFound) {
		return SubjectMessageRead{}, fmt.Errorf("bus: read stream %s's last message on %s: %w", stream, subject, err)
	}
	return SubjectMessageRead{Read: read, Message: message, LastSeq: lastSeq}, err
}

func subjectListed(ctx context.Context, api JetStreamAPI, stream, subject string) (bool, uint64, error) {
	request, err := json.Marshal(struct {
		SubjectsFilter string `json:"subjects_filter"`
	}{subject})
	if err != nil {
		return false, 0, err
	}
	answer, err := api.Requests.RequestWithContext(ctx, api.subject("STREAM.INFO", stream), request)
	if err != nil {
		return false, 0, err
	}
	page, err := decodeSubjectsPage(answer.Data)
	if err != nil {
		return false, 0, err
	}
	cluster := page.Cluster
	if cluster == nil || cluster.Leader == "" || slices.ContainsFunc(cluster.Replicas, func(peer *jetstream.PeerInfo) bool {
		return peer != nil && peer.Name == cluster.Leader
	}) {
		return false, 0, errors.New("the copy of the stream that answered is not its leader")
	}
	return page.State.Subjects[subject] > 0, page.State.LastSeq, nil
}

func lastOnSubject(ctx context.Context, api JetStreamAPI, stream, subject string) (SubjectRead, SubjectMessage, error) {
	request, err := json.Marshal(lastStoredMessageRequest{LastFor: subject})
	if err != nil {
		return SubjectRead{}, SubjectMessage{}, err
	}
	answer, err := api.Requests.RequestWithContext(ctx, api.subject("STREAM.MSG.GET", stream), request)
	if err != nil {
		return SubjectRead{}, SubjectMessage{}, err
	}
	var got struct {
		Error   *jetstream.APIError `json:"error,omitempty"`
		Message *struct {
			Subject  string    `json:"subject"`
			Sequence uint64    `json:"seq"`
			Header   []byte    `json:"hdrs,omitempty"`
			Data     []byte    `json:"data,omitempty"`
			Time     time.Time `json:"time"`
		} `json:"message,omitempty"`
	}
	if err := json.Unmarshal(answer.Data, &got); err != nil {
		return SubjectRead{}, SubjectMessage{}, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if got.Error != nil {
		return SubjectRead{}, SubjectMessage{}, got.Error
	}
	if got.Message == nil {
		return SubjectRead{}, SubjectMessage{}, errors.New("the stream's answer holds no message")
	}
	stored := got.Message
	read := SubjectRead{Listed: true, Seq: stored.Sequence}
	message := SubjectMessage{Subject: stored.Subject, Data: stored.Data, Sequence: stored.Sequence, Time: stored.Time}
	if len(stored.Header) > 0 {
		header, err := nats.DecodeHeadersMsg(stored.Header)
		if err != nil {
			return SubjectRead{}, SubjectMessage{}, fmt.Errorf("decode the headers of message %d: %w", stored.Sequence, err)
		}
		read.Marker = kvOperation(header) != nats.KeyValuePut
		message.Header = header
	}
	return read, message, nil
}

func CreateIfAbsent[A any](ctx context.Context, api JetStreamAPI, stream, subject, writer string, write func(ctx context.Context, expectedLastSubjectSeq uint64) (A, error)) (A, error) {
	var none A
	read, err := ReadSubject(ctx, api, stream, subject, writer)
	if err != nil {
		return none, err
	}
	if read.Listed && !read.Marker {
		return none, &SubjectExistsError{Stream: stream, Subject: subject, Seq: read.Seq}
	}
	written, err := write(ctx, read.Seq)
	if refusedAtZero(err) {
		return none, &UnreadableSubjectError{Stream: stream, Subject: subject}
	}
	if !errors.Is(err, ErrWrongLastSequence) {
		return written, err
	}
	again, readErr := ReadSubject(ctx, api, stream, subject, writer)
	if readErr != nil {
		return none, readErr
	}
	if again.Listed && !again.Marker {
		return none, &SubjectExistsError{Stream: stream, Subject: subject, Seq: again.Seq}
	}
	return none, fmt.Errorf("%w: %w", ErrCreateUnknown, err)
}

func refusedAtZero(err error) bool {
	var refusal *jetstream.APIError
	return errors.As(err, &refusal) && lastSequenceZero(refusal)
}

func lastSequenceZero(refusal *jetstream.APIError) bool {
	seq, ok := strings.CutPrefix(refusal.Description, "wrong last sequence: ")
	return refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence && ok && seq == "0"
}
