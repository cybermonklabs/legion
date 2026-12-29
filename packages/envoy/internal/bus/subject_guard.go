package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/metrics"
)

var ErrSubjectExists = errors.New("the subject holds a value")

var ErrUnreadableSubject = errors.New("the stream's leader lists a message on the subject that it does not return")

// ErrOtherSubject is the error of a read that asked twice and got two answers for a subject that it did not ask
// for. Nothing is known then of the one that it asked for.
var ErrOtherSubject = errors.New("the stream's leader answered for another subject")

// AskTwice asks once more where an answer does not fit what was asked for: a server can mix two answers up. After
// two that do not fit it returns ErrOtherSubject.
func AskTwice[A any](ask func() (A, error), fits func(A) bool) (A, error) {
	for range 2 {
		answer, err := ask()
		if err != nil || fits(answer) {
			return answer, err
		}
	}
	var none A
	return none, ErrOtherSubject
}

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
		"Reads of a value that the stream's leader lists and does not return, or that the reader cannot decode, by stream and writer")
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

func (api JetStreamAPI) RegisterUnreadableSeries(stream, writer string) {
	api.Unreadable.Declare(unreadableLabels(stream, writer)...)
}

// CountUnreadable counts one value of stream that writer read and could not use.
func (api JetStreamAPI) CountUnreadable(stream, writer string) {
	api.Unreadable.Inc(unreadableLabels(stream, writer)...)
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

// SubjectRead is what the leader has on one subject. FromServer says that the server can have written the value: its
// header block is none that a client writes (WrittenByClient). A value without a header says nothing of it.
type SubjectRead struct {
	Listed     bool
	Seq        uint64
	Marker     bool
	FromServer bool
}

// Absent says that the subject holds no value: nothing is stored there, or a client deleted what was.
func (r SubjectRead) Absent() bool { return !r.Listed || r.Marker && !r.FromServer }

func ReadSubject(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (SubjectRead, error) {
	stored, err := listedValue(ctx, api, stream, subject, writer)
	return SubjectRead{Listed: stored.Seq > 0, Seq: stored.Seq, Marker: stored.Marker, FromServer: stored.FromServer}, err
}

func listedValue(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (StreamValue, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, RequestTimeout)
		defer cancel()
	}
	stored, err := listedValueOnce(ctx, api, stream, subject)
	if !errors.Is(err, jetstream.ErrMsgNotFound) {
		return stored, err
	}
	stored, err = listedValueOnce(ctx, api, stream, subject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		api.CountUnreadable(stream, writer)
		return StreamValue{}, &UnreadableSubjectError{Stream: stream, Subject: subject}
	}
	return stored, err
}

func listedValueOnce(ctx context.Context, api JetStreamAPI, stream, subject string) (StreamValue, error) {
	listed, err := subjectListed(ctx, api, stream, subject)
	if err != nil {
		return StreamValue{}, fmt.Errorf("bus: read stream %s's index of %s: %w", stream, subject, err)
	}
	if !listed {
		return StreamValue{}, nil
	}
	return lastStored(ctx, api, stream, subject)
}

func subjectListed(ctx context.Context, api JetStreamAPI, stream, subject string) (bool, error) {
	page, err := listedUnder(ctx, api, stream, subject, 0)
	return page.State.Subjects[subject] > 0, err
}

func listedUnder(ctx context.Context, api JetStreamAPI, stream, filter string, offset int) (leaderAnswer, error) {
	return AskTwice(func() (leaderAnswer, error) {
		return leaderInfo(ctx, api, stream, struct {
			SubjectsFilter string `json:"subjects_filter"`
			Offset         int    `json:"offset,omitempty"`
		}{filter, offset})
	}, func(page leaderAnswer) bool { return SubjectContainsAll(filter, page.State.Subjects) })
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
