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
	"github.com/sjawhar/envoy/internal/siterecord"
)

var ErrSubjectExists = errors.New("the subject holds a value")

var ErrUnreadableSubject = errors.New("the stream's leader lists a message on the subject that it does not return")

type UnreadableSubjectError struct {
	Stream, Subject string
}

func (e *UnreadableSubjectError) Error() string {
	return fmt.Sprintf("bus: stream %s, subject %s: %v", e.Stream, e.Subject, ErrUnreadableSubject)
}

func (e *UnreadableSubjectError) Is(target error) bool { return target == ErrUnreadableSubject }

const (
	listenerSessionUnreadableWriter = "listener_session"
	listenerRoleUnreadableWriter    = "listener_role"
)

func RegisterUnreadableSubjects(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter := registry.NewCounter("envoy_unreadable_subject_total",
		"Reads for which the stream's leader lists a message on the subject that it does not return, by stream and writer")
	registry.NewGaugeSetFunc("envoy_unreadable_subjects",
		"Each series of envoy_unreadable_subject_total at its count, read at each scrape",
		counter.Samples)
	return counter
}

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

func requestConn(requests any) *nats.Conn {
	conn, _ := requests.(*nats.Conn)
	return conn
}

func (api JetStreamAPI) RegisterUnreadableSeries(stream, writer string) {
	api.Unreadable.Declare(unreadableLabels(stream, writer)...)
}

func unreadableLabels(stream, writer string) [][2]string {
	return [][2]string{{"stream", stream}, {"writer", writer}}
}

type unreadableSeries struct {
	counter *metrics.Counter
	writer  string
}

func (s unreadableSeries) count(listenerWriter string) string {
	writer := s.writer
	if writer == "listener" {
		writer = listenerWriter
	}
	if s.counter != nil {
		s.counter.Inc(unreadableLabels(Stream, writer)...)
	}
	return writer
}

// WithUnreadableSubjects counts each persistent stored-message miss on counter and its gauge.
// Writer "listener" uses bounded listener_role and listener_session values; caller-known identity
// refines a shared read's family. Other writers retain their configured label.
func WithUnreadableSubjects(counter *metrics.Counter, writer string) ConnectOption {
	return clientOption(func(o *connectOpts) {
		if writer == "listener" {
			counter.Declare(unreadableLabels(Stream, listenerSessionUnreadableWriter)...)
			counter.Declare(unreadableLabels(Stream, listenerRoleUnreadableWriter)...)
		} else {
			counter.Declare(unreadableLabels(Stream, writer)...)
		}
		o.unreadable = unreadableSeries{counter: counter, writer: writer}
	})
}

type SubjectRead struct {
	Listed bool
	Seq    uint64
	Marker bool
}

func ReadSubject(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (SubjectRead, error) {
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
	listed, err := subjectListed(ctx, api, stream, subject)
	if err != nil {
		return SubjectRead{}, fmt.Errorf("bus: read stream %s's index of %s: %w", stream, subject, err)
	}
	if !listed {
		return SubjectRead{}, nil
	}
	read, err := lastOnSubject(ctx, api, stream, subject)
	if err != nil && !errors.Is(err, jetstream.ErrMsgNotFound) {
		return SubjectRead{}, fmt.Errorf("bus: read stream %s's last message on %s: %w", stream, subject, err)
	}
	return read, err
}

func subjectListed(ctx context.Context, api JetStreamAPI, stream, subject string) (bool, error) {
	request, err := json.Marshal(struct {
		SubjectsFilter string `json:"subjects_filter"`
	}{subject})
	if err != nil {
		return false, err
	}
	info := api.subject("STREAM.INFO", stream)
	recorded := siterecord.Raw(ctx, requestConn(api.Requests), info)
	answer, err := api.Requests.RequestWithContext(ctx, info, request)
	if err == nil {
		recorded.Answered()
	}
	recorderReturned(recorded, err)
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
		return false, errors.New("the copy of the stream that answered is not its leader")
	}
	return page.State.Subjects[subject] > 0, nil
}

func lastOnSubject(ctx context.Context, api JetStreamAPI, stream, subject string) (SubjectRead, error) {
	request, err := json.Marshal(lastStoredMessageRequest{LastFor: subject})
	if err != nil {
		return SubjectRead{}, err
	}
	get := api.subject("STREAM.MSG.GET", stream)
	recorded := siterecord.Raw(ctx, requestConn(api.Requests), get)
	answer, err := api.Requests.RequestWithContext(ctx, get, request)
	if err == nil {
		recorded.Answered()
	}
	recorderReturned(recorded, err)
	if err != nil {
		return SubjectRead{}, err
	}
	var got struct {
		Error   *jetstream.APIError `json:"error,omitempty"`
		Message *struct {
			Sequence uint64 `json:"seq"`
			Header   []byte `json:"hdrs,omitempty"`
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
	read := SubjectRead{Listed: true, Seq: got.Message.Sequence}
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
		return none, fmt.Errorf("bus: stream %s, subject %s holds a value at sequence %d: %w", stream, subject, read.Seq, ErrSubjectExists)
	}
	return write(ctx, read.Seq)
}
