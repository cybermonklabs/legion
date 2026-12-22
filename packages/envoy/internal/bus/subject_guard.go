// The guard of a write that expects its subject to hold no message
// (Nats-Expected-Last-Subject-Sequence: 0). The stream's leader alone checks that expectation, and
// nats-server v2.15.4's check reads the subject's last sequence with a load that drops the error
// of a message block the leader cannot open (filestore.go LoadLastSeq), so it takes the write over
// a record in such a block as over an empty subject
// (https://github.com/nats-io/nats-server/issues/9072). The leader's index of subjects still lists
// the subject then, so the guard asks that index first.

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

// ErrSubjectExists is a guarded create over a subject whose last message is a value: it wrote
// nothing, or its write was refused and the subject read again holds a value (CreateIfAbsent). The
// error CreateIfAbsent answers is a *SubjectExistsError.
var ErrSubjectExists = errors.New("the subject holds a value")

// SubjectExistsError is ErrSubjectExists for one subject of one stream, whose value is at Seq: a
// writer tells another writer's value from its own earlier attempt's by that value.
type SubjectExistsError struct {
	Stream, Subject string
	Seq             uint64
}

func (e *SubjectExistsError) Error() string {
	return fmt.Sprintf("bus: stream %s, subject %s holds a value at sequence %d: %v", e.Stream, e.Subject, e.Seq, ErrSubjectExists)
}

func (e *SubjectExistsError) Is(target error) bool { return target == ErrSubjectExists }

// ErrCreateUnknown wraps a guarded create's refused write whose subject, read again, holds no value:
// the write that refused it may still be in flight (10164), so nothing is known of the subject, and
// the caller reads it again before it decides, taking it neither as done nor as another writer's.
var ErrCreateUnknown = errors.New("the guarded create's write was refused and its subject holds no value")

// ErrUnreadableSubject is a subject the stream's leader lists in its index but whose last message
// it cannot read (ReadSubject). The error ReadSubject answers is an *UnreadableSubjectError.
var ErrUnreadableSubject = errors.New("the stream's leader lists the subject but cannot read its last message")

// UnreadableSubjectError is ErrUnreadableSubject for one subject of one stream.
type UnreadableSubjectError struct {
	Stream, Subject string
}

func (e *UnreadableSubjectError) Error() string {
	return fmt.Sprintf("bus: stream %s, subject %s: %v", e.Stream, e.Subject, ErrUnreadableSubject)
}

func (e *UnreadableSubjectError) Is(target error) bool { return target == ErrUnreadableSubject }

// RegisterUnreadableSubjects adds envoy_unreadable_subject_total to registry and answers it, for
// the JetStreamAPI of every guard the binary runs. A nil registry adds none and answers nil, which
// counts nothing (metrics.Counter.Add).
func RegisterUnreadableSubjects(registry *metrics.Registry) *metrics.Counter {
	if registry == nil {
		return nil
	}
	return registry.NewCounter("envoy_unreadable_subject_total",
		"Subjects a stream's leader lists in its index but whose last message it cannot read, by stream and writer; each read wrote nothing")
}

// JetStreamAPI is what ReadSubject and CreateIfAbsent reach a stream through.
type JetStreamAPI struct {
	// Requests is request-reply over the caller's own connection: a *nats.Conn, or a Client's
	// APIRequester.
	Requests interface {
		RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
	}
	// Prefix is the JetStream API prefix of the caller's account, "$JS.API" where it is empty.
	Prefix string
	// Unreadable counts each unreadable subject (RegisterUnreadableSubjects).
	Unreadable *metrics.Counter
}

func (api JetStreamAPI) subject(kind, stream string) string {
	prefix := strings.TrimSuffix(api.Prefix, ".")
	if prefix == "" {
		prefix = "$JS.API"
	}
	return prefix + "." + kind + "." + stream
}

// RegisterUnreadableSeries exports api.Unreadable's series of stream and writer at 0 until its
// first count. A caller registers each stream and writer it guards at its start, so an alert on
// the series' increase sees its first unreadable record.
func (api JetStreamAPI) RegisterUnreadableSeries(stream, writer string) {
	api.Unreadable.Declare(unreadableLabels(stream, writer)...)
}

// unreadableLabels are the labels of envoy_unreadable_subject_total's series of stream and writer,
// in the one order that names that series.
func unreadableLabels(stream, writer string) [][2]string {
	return [][2]string{{"stream", stream}, {"writer", writer}}
}

// SubjectRead is what a stream's leader holds on one subject.
type SubjectRead struct {
	// Listed is whether the leader's index lists a message on the subject.
	Listed bool
	// Seq is the sequence of the subject's last message, 0 where it is not listed.
	Seq uint64
	// Marker is whether that message is a KV delete or purge marker.
	Marker bool
}

// SubjectMessageRead is what ReadSubjectMessage answers of one subject: what the stream's leader
// holds there (Read), the subject's last message as the get that answered returned it, the zero
// message where the subject is not listed, and LastSeq, the stream's last sequence in the filtered
// STREAM.INFO that decided the answer, the second index read's where that read ran.
type SubjectMessageRead struct {
	Read    SubjectRead
	Message SubjectMessage
	LastSeq uint64
}

// ReadSubject reads what stream's leader holds on subject (ReadSubjectMessage), and answers what
// that read answers of it, without the message.
func ReadSubject(ctx context.Context, api JetStreamAPI, stream, subject, writer string) (SubjectRead, error) {
	read, err := ReadSubjectMessage(ctx, api, stream, subject, writer)
	return read.Read, err
}

// ReadSubjectMessage reads what stream's leader holds on subject, one literal subject. A subject
// the leader's index does not list holds no message. A listed one is read for its last message, a
// value or a KV delete or purge marker, which it answers with the message. A listed subject whose
// last message the leader cannot read is an *UnreadableSubjectError, counted on api.Unreadable
// under stream and writer. Every other failure is answered, named with the stream and the subject,
// and uncounted. A ctx with no deadline is bounded by RequestTimeout.
//
// Each read is a request the stream's leader answers: a direct get is answered by any copy, so
// one of a damaged record answers the old value or nothing by which copy took it. The index read
// is needed because STREAM.MSG.GET answers "no message found" (10037) both for a subject never
// written and for one whose block the leader cannot open. Where it answers so for a listed
// subject, both are read once more: a message that left between the reads, by its age or a
// filtered purge, leaves the index too, and a write can land after the read, while a block the
// leader cannot open keeps its subject listed and its message unread. So only a second "no message
// found" for a subject still listed is unreadable, and the read sends four requests at most.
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

// readSubjectOnce reads subject in the leader's index and, where it is listed, its last message.
// A listed subject on which the leader finds no message is jetstream.ErrMsgNotFound, with the
// index read's last sequence; every other error is named with the stream and the subject.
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

// subjectListed reports whether stream's leader lists a message on subject, and the stream's last
// sequence, from a STREAM.INFO filtered to it. An answer from a copy that is not the leader, which
// a group with no leader gives (nats-server jetstream_api.go jsStreamInfoRequest), is refused: that
// copy can lack the subject.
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

// lastOnSubject reads subject's last message in stream with STREAM.MSG.GET and last_by_subj, which
// the stream's leader alone answers, and answers it beside what it is. A subject that holds no
// message the leader can read is jetstream.ErrMsgNotFound.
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

// CreateIfAbsent makes write, a write to subject in stream that expects the subject's last
// sequence to be the one it is handed, only where stream's leader holds no value on the subject
// (ReadSubject): at 0 where the subject is not listed, and at the marker's sequence where its last
// message is a KV delete or purge marker, as nats.go's KV Create writes over a marker. Over a value
// it writes nothing and answers a *SubjectExistsError, and over a record the leader cannot read it
// writes nothing and answers ReadSubject's *UnreadableSubjectError; every other error of
// ReadSubject is answered before any write.
//
// A write the stream refuses as wrong last sequence (ErrWrongLastSequence) is no proof that another
// writer won: the leader answers 10164 while another write on the subject is in flight, and a
// leader whose read of the subject failed answers 10071 as for a stored value
// (nats-io/nats-server#9072). A 10071 that names sequence 0 can only be such a failed read, since a
// stored message names a sequence above 0, and is an *UnreadableSubjectError at once. After any
// other refusal the subject is read once more (ReadSubject): a value then is a *SubjectExistsError,
// another writer's or this writer's own earlier attempt's, which the writer tells apart by the
// value; an unreadable record is ReadSubject's *UnreadableSubjectError, and any other failure of
// that read is its own error; no value is the write's refusal wrapped with ErrCreateUnknown. Every
// other answer of write is answered as it is.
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
	if !errors.Is(err, ErrWrongLastSequence) {
		return written, err
	}
	if refusedAtZero(err) {
		return none, &UnreadableSubjectError{Stream: stream, Subject: subject}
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

// refusedAtZero reports whether err holds the stream's 10071 refusal naming last sequence 0, in its
// description "wrong last sequence: 0".
func refusedAtZero(err error) bool {
	var refusal *jetstream.APIError
	if !errors.As(err, &refusal) || refusal.ErrorCode != jetstream.JSErrCodeStreamWrongLastSequence {
		return false
	}
	seq, ok := strings.CutPrefix(refusal.Description, "wrong last sequence: ")
	return ok && seq == "0"
}
