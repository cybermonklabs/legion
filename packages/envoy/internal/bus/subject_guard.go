package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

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
	Data   []byte
}

func ReadSubject(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (SubjectRead, error) {
	if recorder, owner := api.recording(); recorder != nil {
		return recorder.subjectRead(owner, stream, subject, func() (SubjectRead, error) { return readSubject(ctx, api, stream, subject, writer) })
	}
	return readSubject(ctx, api, stream, subject, writer)
}

func readSubject(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (SubjectRead, error) {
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
		return SubjectRead{}, &UnreadableSubjectError{Stream: stream, Subject: subject}
	}
	return read, err
}

func readSubjectOnce(ctx context.Context, api JetStreamAPI, stream, subject string) (SubjectRead, error) {
	listed, err := askLeader(ctx, func(ctx context.Context) (bool, error) { return subjectListed(ctx, api, stream, subject) })
	if err != nil {
		return SubjectRead{}, fmt.Errorf("bus: read stream %s's index of %s: %w", stream, subject, err)
	}
	if !listed {
		return SubjectRead{}, nil
	}
	read, err := askLeader(ctx, func(ctx context.Context) (SubjectRead, error) { return lastOnSubject(ctx, api, stream, subject) })
	if err != nil && !errors.Is(err, jetstream.ErrMsgNotFound) {
		return SubjectRead{}, fmt.Errorf("bus: read stream %s's last message on %s: %w", stream, subject, err)
	}
	return read, err
}

func subjectListed(ctx context.Context, api JetStreamAPI, stream, subject string) (bool, error) {
	answer, err := requestSubjectListing(ctx, api, stream, subject)
	if err != nil {
		return false, err
	}
	page, err := decodeSubjectsPage(answer.Data)
	if err != nil {
		return false, err
	}
	cluster := page.Cluster
	if cluster == nil || cluster.Leader == "" || slices.ContainsFunc(cluster.Replicas, func(peer *jetstream.PeerInfo) bool {
		return peer != nil && peer.Name == cluster.Leader
	}) {
		return false, notLeaderError("the copy of the stream that answered is not its leader")
	}
	return page.State.Subjects[subject] > 0, nil
}

func requestSubjectListing(ctx context.Context, api JetStreamAPI, stream, subject string) (*nats.Msg, error) {
	request, err := json.Marshal(struct {
		SubjectsFilter string `json:"subjects_filter"`
	}{subject})
	if err != nil {
		return nil, err
	}
	return api.Requests.RequestWithContext(ctx, api.subject("STREAM.INFO", stream), request)
}

func requestLastOnSubject(ctx context.Context, api JetStreamAPI, stream, subject string) (*nats.Msg, error) {
	request, err := json.Marshal(lastStoredMessageRequest{LastFor: subject})
	if err != nil {
		return nil, err
	}
	return api.Requests.RequestWithContext(ctx, api.subject("STREAM.MSG.GET", stream), request)
}

func lastOnSubject(ctx context.Context, api JetStreamAPI, stream, subject string) (SubjectRead, error) {
	answer, err := requestLastOnSubject(ctx, api, stream, subject)
	if err != nil {
		return SubjectRead{}, err
	}
	var got struct {
		Error   *jetstream.APIError `json:"error,omitempty"`
		Message *struct {
			Sequence uint64 `json:"seq"`
			Header   []byte `json:"hdrs,omitempty"`
			Data     []byte `json:"data,omitempty"`
		} `json:"message,omitempty"`
	}
	if err := json.Unmarshal(answer.Data, &got); err != nil {
		return SubjectRead{}, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if got.Error != nil {
		return SubjectRead{}, got.Error
	}
	if got.Message == nil {
		return SubjectRead{}, errors.New("the stream's answer holds no message")
	}
	read := SubjectRead{Listed: true, Seq: got.Message.Sequence, Data: got.Message.Data}
	if len(got.Message.Header) > 0 {
		header, err := nats.DecodeHeadersMsg(got.Message.Header)
		if err != nil {
			return SubjectRead{}, fmt.Errorf("decode the headers of message %d: %w", got.Message.Sequence, err)
		}
		read.Marker = kvOperation(header) != nats.KeyValuePut
	}
	return read, nil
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
	if !sequenceRefused(err) {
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

func sequenceRefused(err error) bool {
	var refusal *jetstream.APIError
	return errors.Is(err, ErrWrongLastSequence) || errors.As(err, &refusal) &&
		(refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant)
}

func refusedAtZero(err error) bool {
	var refusal *jetstream.APIError
	return errors.As(err, &refusal) && lastSequenceZero(refusal)
}

func lastSequenceZero(refusal *jetstream.APIError) bool {
	seq, ok := strings.CutPrefix(refusal.Description, "wrong last sequence: ")
	return refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence && ok && seq == "0"
}
