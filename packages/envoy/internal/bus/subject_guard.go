package bus

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/metrics"
)

var ErrSubjectExists = errors.New("the subject holds a value")

var ErrUnreadableSubject = errors.New("the stream's leader lists a message on the subject that it does not return")

type UnreadableSubjectError struct {
	Stream, Subject string
	unreported      func()
}

// Report writes the ERROR line of the read that ended on e and counts it, where the read did not because
// its caller asked for that (WithUnreadableUnreported). It does so once for each such read.
func (e *UnreadableSubjectError) Report() {
	if report := e.unreported; report != nil {
		e.unreported = nil
		report()
	}
}

type unreportedKey struct{}

// WithUnreadableUnreported makes a stored-message read under ctx that ends on ErrUnreadableSubject write
// and count nothing, for a caller that finds out first what lies there and then reports it: with the
// error's own Report, or with CountUnreadKept and a line of its own.
func WithUnreadableUnreported(ctx context.Context) context.Context {
	return context.WithValue(ctx, unreportedKey{}, true)
}

func (e *UnreadableSubjectError) Error() string {
	return fmt.Sprintf("bus: stream %s, subject %s: %v", e.Stream, e.Subject, ErrUnreadableSubject)
}

func (e *UnreadableSubjectError) Is(target error) bool { return target == ErrUnreadableSubject }

// ErrNoLeaderAnswer is the guard's answer when its read's four leader requests are spent before
// the stream's leader has answered each read it needs. A filtered STREAM.INFO answer counts as the
// leader's only where it names a leader, its replicas list leaves that leader out, and, on a
// stream of more than one copy, it carries leader_since. That answer, or a message, which belongs to
// another request (ErrOtherAnswer) counts no more. Either is asked again and spends one request. The guard has written nothing, read the subject neither absent nor present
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

// RegisterUnreadableSubjects registers envoy_unreadable_subject_total on registry with each of
// series at 0, and beside it the gauge envoy_unreadable_subjects, which serves at every scrape each
// series the counter holds, at its count, and no other: those series from the registration on, and
// one a writer declares later (RegisterUnreadableSeries) from then on. A process names there the
// series of every writer its settings open: Managed Prometheus drops the first sample it scrapes
// of each counter series but keeps a gauge's, so a counter series that first appeared when its
// writer opened could lose that writer's first counts, and the gauge keeps them. A nil registry
// registers nothing.
func RegisterUnreadableSubjects(registry *metrics.Registry, series ...UnreadableSeries) *metrics.Counter {
	if registry == nil {
		return nil
	}
	counter := registry.NewCounter("envoy_unreadable_subject_total",
		"Reads of a value that the stream's leader lists and does not return, by stream and writer")
	JetStreamAPI{Unreadable: counter}.RegisterUnreadableSeries(series...)
	registry.NewGaugeSetFunc("envoy_unreadable_subjects",
		"Each series of envoy_unreadable_subject_total at its count, read at each scrape",
		counter.Samples)
	return counter
}

// Requester sends a request and waits for its answer within ctx.
type Requester interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

// JetStreamAPI supplies the leader reads and counter of the expected-empty guard. Indexed, where set,
// is given the store and last number of each index in which LastValue, ReadSubject or ReadSubjectIndex
// looks a subject up, since their answer that the subject holds nothing is true of that store at that
// number alone. The ID is empty where the stream names none.
type JetStreamAPI struct {
	Requests   Requester
	Prefix     string
	Unreadable *metrics.Counter
	Indexed    func(StreamInfo)
}

func (api JetStreamAPI) subject(kind, stream string) string {
	prefix := strings.TrimSuffix(api.Prefix, ".")
	if prefix == "" {
		prefix = "$JS.API"
	}
	return prefix + "." + kind + "." + stream
}

func (api JetStreamAPI) RegisterUnreadableSeries(series ...UnreadableSeries) {
	for _, s := range series {
		api.Unreadable.Declare(unreadableLabels(s.Stream, s.Writer)...)
	}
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
// each under its own writer: the handover record's (WriteHandoverRecord), a takeover record's
// resend (WriteTakeoverRecord), a direct Send's origin and handling records (RecordDirectSendOrigin,
// RecordDirectSendHandling) and a consumer-name record's first write (consumernames.RecordWriter). A
// kept-role cursor's write (PublishCursorAt) has none: a cursor in a part of the stream that the server
// cannot read is replaced by one behind it.
func ClientUnreadableSeries(writer string) []UnreadableSeries {
	reads := []UnreadableSeries{{Stream: Stream, Writer: writer}}
	if writer == "listener" {
		reads = []UnreadableSeries{{Stream: Stream, Writer: listenerSessionUnreadableWriter}, {Stream: Stream, Writer: listenerRoleUnreadableWriter}}
	}
	return append(reads,
		UnreadableSeries{Stream: Stream, Writer: handoverRecordWriter},
		UnreadableSeries{Stream: Stream, Writer: takeoverRecordWriter},
		UnreadableSeries{Stream: Stream, Writer: directSendReceiptWriter},
		UnreadableSeries{Stream: "KV_" + consumernames.SessionBucket, Writer: consumernames.RecordWriter})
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

type SubjectRead struct {
	Listed bool
	Seq    uint64
	Marker bool
	// FromServer says that the server can have written the value: its header block is none that a client
	// writes (WrittenByClient). A value without a header says nothing of it.
	FromServer bool
	Value      string
}

func ReadSubject(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (SubjectRead, error) {
	stored, err := listedValue(ctx, api, stream, subject, writer)
	return SubjectRead{Listed: stored.Seq > 0, Seq: stored.Seq, Marker: stored.Marker, FromServer: stored.FromServer, Value: string(stored.Data)}, err
}

func listedValue(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (StreamValue, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, RequestTimeout)
		defer cancel()
	}
	reads := &subjectReads{api: api, stream: stream, subject: subject, left: leaderRequests}
	stored, err := reads.once(ctx)
	if !LeaderReturnedNoMessage(err) {
		return stored, err
	}
	stored, err = reads.once(ctx)
	if LeaderReturnedNoMessage(err) {
		api.CountUnreadable(stream, writer)
		return StreamValue{}, &UnreadableSubjectError{Stream: stream, Subject: subject}
	}
	return stored, err
}

const streamReadFailed = 10051

// LeaderReturnedNoMessage reports whether err is how a stream's leader answers the read of a message
// that it does not hold or cannot read: "no message found", nats.ErrKeyNotFound where the read was of
// a bucket's key, or its store's error (500 with err_code 10051). Whether it holds the message is for
// its list or its state to say.
func LeaderReturnedNoMessage(err error) bool {
	if errors.Is(err, nats.ErrMsgNotFound) || errors.Is(err, jetstream.ErrMsgNotFound) || errors.Is(err, nats.ErrKeyNotFound) {
		return true
	}
	var stored *nats.APIError
	if errors.As(err, &stored) {
		return stored.Code == http.StatusInternalServerError && stored.ErrorCode == streamReadFailed
	}
	var value *jetstream.APIError
	return errors.As(err, &value) && value.Code == http.StatusInternalServerError && value.ErrorCode == streamReadFailed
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
	for r.left > 0 {
		r.left--
		stored, err := lastStored(ctx, r.api, r.stream, r.subject)
		if !errors.Is(err, ErrOtherAnswer) {
			return stored, err
		}
	}
	return StreamValue{}, r.noLeaderAnswer()
}

func (r *subjectReads) listed(ctx context.Context) (bool, error) {
	for r.left > 0 {
		r.left--
		info, err := subjectsInfo(ctx, r.api, r.stream, r.subject, 0)
		if errors.Is(err, ErrNotFromLeader) || errors.Is(err, ErrOtherAnswer) {
			continue
		}
		if err != nil {
			return false, fmt.Errorf("bus: read stream %s's index of %s: %w", r.stream, r.subject, err)
		}
		if r.api.Indexed != nil {
			r.api.Indexed(info.StreamInfo())
		}
		return len(info.State.Subjects) > 0, nil
	}
	return false, r.noLeaderAnswer()
}

func (r *subjectReads) noLeaderAnswer() error {
	return fmt.Errorf("bus: stream %s, subject %s: %w", r.stream, r.subject, ErrNoLeaderAnswer)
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
