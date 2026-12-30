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

// ErrOtherWrite is the error of a write whose acknowledgement cannot be its own. It says nothing of whether the write
// was stored.
var ErrOtherWrite = errors.New("the acknowledgement is of another write")

// AskTwice asks once more where an answer does not fit what was asked for. After two that do not fit it returns
// ErrOtherSubject.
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

// ErrNoLeaderAnswer is the guard's answer when its read's four leader requests are spent before
// the stream's leader has answered each read it needs. A filtered STREAM.INFO answer counts as the
// leader's only where it names a leader, its replicas list leaves that leader out, and, on a
// stream of more than one copy, it carries leader_since; any other answer is asked again and
// spends one request. The guard has written nothing, read the subject neither absent nor present
// and counted nothing, so the writer answers unavailable and a later attempt reads again.
var ErrNoLeaderAnswer = errors.New("the stream's leader did not answer within the guard's four requests")

// ErrWriteUnknown is the guarded write's answer when the stream refused it as wrong last sequence
// (10071 naming a sequence above 0, or 10164) and the guard's read after that refusal finds no
// value on the subject: the write neither landed nor met a stored value. It carries the refusal as
// text alone, so IsCASConflict never reads it as another writer's win.
var ErrWriteUnknown = errors.New("the stream refused the write, and the subject holds no value after it")

// GuardedWriteNotAppliedError reports a write that was not admitted or was explicitly refused.
// Cause retains the guard or caller failure, even when a refusal reread is unfinished.
type GuardedWriteNotAppliedError struct {
	Cause error
}

func (e *GuardedWriteNotAppliedError) Error() string { return e.Cause.Error() }
func (e *GuardedWriteNotAppliedError) Unwrap() error { return e.Cause }

// UnreadableSeries is one series of envoy_unreadable_subject_total: the stream whose subject a
// stored-message read or a writer's guard reads, and the writer's label.
type UnreadableSeries struct {
	Stream, Writer string
}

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

// Requester sends a request and waits for its answer within ctx.
type Requester interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

// JetStreamAPI supplies the leader reads and counter of the expected-empty guard.
type JetStreamAPI struct {
	Requests   Requester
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

// ClientUnreadableSeries names every envoy_unreadable_subject_total series of a client that
// WithUnreadableSubjects gives writer: its stored-message reads', which are listener_session and
// listener_role for writer "listener" and writer itself for any other, and its guarded writes',
// each under its own writer: the handover record's (WriteHandoverRecord).
func ClientUnreadableSeries(writer string) []UnreadableSeries {
	reads := []UnreadableSeries{{Stream: Stream, Writer: writer}}
	if writer == "listener" {
		reads = []UnreadableSeries{{Stream: Stream, Writer: listenerSessionUnreadableWriter}, {Stream: Stream, Writer: listenerRoleUnreadableWriter}}
	}
	return append(reads, UnreadableSeries{Stream: Stream, Writer: handoverRecordWriter})
}

// WithUnreadableSubjects counts each persistent stored-message miss on counter and its gauge.
// Writer "listener" uses bounded listener_role and listener_session values; caller-known identity
// refines a shared read's family. Other writers retain their configured label. The client's
// guarded writes count on counter too, each under its own writer. The client exports each series
// of ClientUnreadableSeries at 0 from its start. A client without this option counts nothing.
func WithUnreadableSubjects(counter *metrics.Counter, writer string) ConnectOption {
	return clientOption(func(o *connectOpts) {
		for _, series := range ClientUnreadableSeries(writer) {
			counter.Declare(unreadableLabels(series.Stream, series.Writer)...)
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
	reads := &subjectReads{api: api, stream: stream, subject: subject, left: leaderRequests}
	stored, err := reads.once(ctx)
	if !errors.Is(err, jetstream.ErrMsgNotFound) {
		return stored, err
	}
	stored, err = reads.once(ctx)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		api.CountUnreadable(stream, writer)
		return StreamValue{}, &UnreadableSubjectError{Stream: stream, Subject: subject}
	}
	return stored, err
}

const leaderRequests = 4

type subjectReads struct {
	api             JetStreamAPI
	stream, subject string
	left            int
}

func (r *subjectReads) once(ctx context.Context) (StreamValue, error) {
	listed, err := r.listed(ctx)
	if err != nil || !listed {
		return StreamValue{}, err
	}
	stored, err := AskTwice(func() (StreamValue, error) {
		if r.left == 0 {
			return StreamValue{}, ErrNoLeaderAnswer
		}
		r.left--
		return storedValue(ctx, r.api, r.stream, lastStoredMessageRequest{LastFor: r.subject})
	}, func(stored StreamValue) bool { return stored.Subject == r.subject })
	if err != nil {
		return StreamValue{}, fmt.Errorf("bus: read stream %s's last message on %s: %w", r.stream, r.subject, err)
	}
	return stored, nil
}

func (r *subjectReads) listed(ctx context.Context) (bool, error) {
	info, err := AskTwice(func() (leaderAnswer, error) { return r.index(ctx) },
		func(page leaderAnswer) bool { return SubjectContainsAll(r.subject, page.State.Subjects) })
	if err != nil {
		return false, fmt.Errorf("bus: read stream %s's index of %s: %w", r.stream, r.subject, err)
	}
	return info.State.Subjects[r.subject] > 0, nil
}

func (r *subjectReads) index(ctx context.Context) (leaderAnswer, error) {
	for r.left > 0 {
		r.left--
		info, err := leaderInfo(ctx, r.api, r.stream, struct {
			SubjectsFilter string `json:"subjects_filter"`
		}{r.subject})
		if !errors.Is(err, errNotLeader) {
			return info, err
		}
	}
	return leaderAnswer{}, ErrNoLeaderAnswer
}

func listedUnder(ctx context.Context, api JetStreamAPI, stream, filter string, offset int) (leaderAnswer, error) {
	return AskTwice(func() (leaderAnswer, error) {
		return leaderInfo(ctx, api, stream, struct {
			SubjectsFilter string `json:"subjects_filter"`
			Offset         int    `json:"offset,omitempty"`
		}{filter, offset})
	}, func(page leaderAnswer) bool { return SubjectContainsAll(filter, page.State.Subjects) })
}

// CreateIfAbsent sends write only where the guard's reads (ReadSubject) find subject empty: at
// expected last subject sequence 0 where the stream does not list it, and at the marker's sequence
// over a delete or purge marker; a value answers ErrSubjectExists. A write the stream refuses as
// wrong last sequence is never sent again: the guard reads the subject again, and a value then
// answers ErrSubjectExists, an unreadable record ErrUnreadableSubject, and no value
// ErrWriteUnknown. A refusal naming sequence 0 (WrongLastSequenceAtZero) answers
// ErrUnreadableSubject, which the read after it counts only where it finds the record unreadable.
func CreateIfAbsent[A any](ctx context.Context, api JetStreamAPI, stream, subject, writer string, write func(ctx context.Context, expectedLastSubjectSeq uint64) (A, error)) (A, error) {
	var none A
	read, err := ReadSubject(ctx, api, stream, subject, writer)
	if err != nil {
		return none, &GuardedWriteNotAppliedError{Cause: err}
	}
	if read.Listed && !read.Marker {
		return none, &GuardedWriteNotAppliedError{Cause: valueHeld(stream, subject, read.Seq)}
	}
	written, err := write(ctx, read.Seq)
	if !isWrongLastSequence(err) {
		return written, err
	}
	return none, &GuardedWriteNotAppliedError{Cause: readAfterRefusal(ctx, api, stream, subject, writer, err)}
}

func valueHeld(stream, subject string, seq uint64) error {
	return fmt.Errorf("bus: stream %s, subject %s holds a value at sequence %d: %w", stream, subject, seq, ErrSubjectExists)
}

func readAfterRefusal(ctx context.Context, api JetStreamAPI, stream, subject, writer string, refused error) error {
	read, err := ReadSubject(ctx, api, stream, subject, writer)
	switch {
	case errors.Is(err, ErrUnreadableSubject):
		return err
	case WrongLastSequenceAtZero(refused):
		return ExpectedEmptyRefusal(stream, subject, refused)
	case err != nil:
		return fmt.Errorf("bus: stream %s refused the write of %s (%v), and the read after the refusal failed: %w", stream, subject, refused, err)
	case read.Listed && !read.Marker:
		return valueHeld(stream, subject, read.Seq)
	}
	return fmt.Errorf("bus: stream %s, subject %s: %w (the stream answered %q)", stream, subject, ErrWriteUnknown, refused.Error())
}

// ErrChangedSinceRead is a guarded write's answer when its subject changed after the writer read
// it, so the write was not sent.
var ErrChangedSinceRead = errors.New("the subject changed since the writer read it")

// CreateIfAbsentKeepingRead is CreateIfAbsent for a writer that keeps its earlier read of an empty
// subject. A delete or purge marker is a release since that read: adopting its revision could
// overwrite a newer claim's release.
func CreateIfAbsentKeepingRead[A any](ctx context.Context, api JetStreamAPI, stream, subject, writer string, write func(ctx context.Context) (A, error)) (A, error) {
	return CreateIfAbsent(ctx, api, stream, subject, writer, func(ctx context.Context, expected uint64) (A, error) {
		if expected != 0 {
			var none A
			return none, fmt.Errorf("bus: stream %s, subject %s holds a marker at sequence %d: %w", stream, subject, expected, ErrChangedSinceRead)
		}
		return write(ctx)
	})
}
