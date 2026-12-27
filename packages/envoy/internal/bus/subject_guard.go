package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		"Reads for which the stream's leader lists a message on the subject that it does not return, by stream and writer")
	JetStreamAPI{Unreadable: counter}.RegisterUnreadableSeries(series...)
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

func (api JetStreamAPI) RegisterUnreadableSeries(series ...UnreadableSeries) {
	for _, s := range series {
		api.Unreadable.Declare(unreadableLabels(s.Stream, s.Writer)...)
	}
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
// resend (WriteTakeoverRecord), a kept-role cursor's write at expected 0 (PublishCursorAt), a
// direct Send's origin and handling records (RecordDirectSendOrigin, RecordDirectSendHandling) and
// a consumer-name record's first write (consumernames.RecordWriter).
func ClientUnreadableSeries(writer string) []UnreadableSeries {
	reads := []UnreadableSeries{{Stream: Stream, Writer: writer}}
	if writer == "listener" {
		reads = []UnreadableSeries{{Stream: Stream, Writer: listenerSessionUnreadableWriter}, {Stream: Stream, Writer: listenerRoleUnreadableWriter}}
	}
	return append(reads,
		UnreadableSeries{Stream: Stream, Writer: handoverRecordWriter},
		UnreadableSeries{Stream: Stream, Writer: takeoverRecordWriter},
		UnreadableSeries{Stream: Stream, Writer: keptRoleCursorWriter},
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
}

func ReadSubject(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (SubjectRead, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, RequestTimeout)
		defer cancel()
	}
	reads := &subjectReads{api: api, stream: stream, subject: subject, left: leaderRequests}
	read, err := reads.once(ctx)
	if !errors.Is(err, jetstream.ErrMsgNotFound) {
		return read, err
	}
	read, err = reads.once(ctx)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		api.Unreadable.Inc(unreadableLabels(stream, writer)...)
		return SubjectRead{}, &UnreadableSubjectError{Stream: stream, Subject: subject}
	}
	return read, err
}

const leaderRequests = 4

type subjectReads struct {
	api             JetStreamAPI
	stream, subject string
	left            int
}

func (r *subjectReads) once(ctx context.Context) (SubjectRead, error) {
	listed, err := r.listed(ctx)
	if err != nil || !listed {
		return SubjectRead{}, err
	}
	if r.left == 0 {
		return SubjectRead{}, r.noLeaderAnswer()
	}
	r.left--
	read, err := lastOnSubject(ctx, r.api, r.stream, r.subject)
	if err != nil && !errors.Is(err, jetstream.ErrMsgNotFound) {
		return SubjectRead{}, fmt.Errorf("bus: read stream %s's last message on %s: %w", r.stream, r.subject, err)
	}
	return read, err
}

func (r *subjectReads) listed(ctx context.Context) (bool, error) {
	for r.left > 0 {
		r.left--
		listed, led, err := subjectListed(ctx, r.api, r.stream, r.subject)
		if err != nil {
			return false, fmt.Errorf("bus: read stream %s's index of %s: %w", r.stream, r.subject, err)
		}
		if led {
			return listed, nil
		}
	}
	return false, r.noLeaderAnswer()
}

func (r *subjectReads) noLeaderAnswer() error {
	return fmt.Errorf("bus: stream %s, subject %s: %w", r.stream, r.subject, ErrNoLeaderAnswer)
}

func subjectListed(ctx context.Context, api JetStreamAPI, stream, subject string) (listed, led bool, err error) {
	request, err := json.Marshal(struct {
		SubjectsFilter string `json:"subjects_filter"`
	}{subject})
	if err != nil {
		return false, false, err
	}
	answer, err := api.Requests.RequestWithContext(ctx, api.subject("STREAM.INFO", stream), request)
	if err != nil {
		return false, false, err
	}
	page, err := decodeSubjectsPage(answer.Data)
	if err != nil {
		return false, false, err
	}
	if !leaderRuleHolds(page.Cluster, answer.Data) {
		return false, false, nil
	}
	return page.State.Subjects[subject] > 0, true, nil
}

func leaderRuleHolds(cluster *jetstream.ClusterInfo, answer []byte) bool {
	if answeredByLeader(cluster) != nil {
		return false
	}
	if cluster.LeaderSince != nil {
		return true
	}
	var info struct {
		Config struct {
			Replicas int `json:"num_replicas"`
		} `json:"config"`
	}
	return json.Unmarshal(answer, &info) == nil && info.Config.Replicas <= 1
}

func lastOnSubject(ctx context.Context, api JetStreamAPI, stream, subject string) (SubjectRead, error) {
	request, err := json.Marshal(lastStoredMessageRequest{LastFor: subject})
	if err != nil {
		return SubjectRead{}, err
	}
	answer, err := api.Requests.RequestWithContext(ctx, api.subject("STREAM.MSG.GET", stream), request)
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
		return none, err
	}
	if read.Listed && !read.Marker {
		return none, valueHeld(stream, subject, read.Seq)
	}
	written, err := write(ctx, read.Seq)
	if !refusedAsWrongLastSequence(err) {
		return written, err
	}
	return none, readAfterRefusal(ctx, api, stream, subject, writer, err)
}

func valueHeld(stream, subject string, seq uint64) error {
	return fmt.Errorf("bus: stream %s, subject %s holds a value at sequence %d: %w", stream, subject, seq, ErrSubjectExists)
}

func refusedAsWrongLastSequence(err error) bool {
	var legacy *nats.APIError
	if errors.As(err, &legacy) {
		return legacy.ErrorCode == nats.JSErrCodeStreamWrongLastSequence || legacy.ErrorCode == nats.JSErrCodeStreamWrongLastSequenceConstant
	}
	var current *jetstream.APIError
	return errors.As(err, &current) &&
		(current.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence || current.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant)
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

// CreateIfAbsentKeepingRead is CreateIfAbsent for a writer that read the subject empty and keeps
// that read: a role claim (row A4) and a consumer-repair claim (row A16). A delete or purge marker
// the guard finds is a release made since that read, so it answers ErrChangedSinceRead and never
// writes at the marker's revision, which could land over a newer claim's release. A write the
// stream refuses as wrong last sequence is read again and answered as CreateIfAbsent answers it.
func CreateIfAbsentKeepingRead[A any](ctx context.Context, api JetStreamAPI, stream, subject, writer string, write func(ctx context.Context) (A, error)) (A, error) {
	var none A
	read, err := ReadSubject(ctx, api, stream, subject, writer)
	if err != nil {
		return none, err
	}
	switch {
	case read.Listed && read.Marker:
		return none, fmt.Errorf("bus: stream %s, subject %s holds a marker at sequence %d: %w", stream, subject, read.Seq, ErrChangedSinceRead)
	case read.Listed:
		return none, valueHeld(stream, subject, read.Seq)
	}
	written, err := write(ctx)
	if !refusedAsWrongLastSequence(err) {
		return written, err
	}
	return none, readAfterRefusal(ctx, api, stream, subject, writer, err)
}
