package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/metrics"
)

const TakeoverSubjectPrefix = NotificationTopicPrefix + "envoy.takeover."

func TakeoverSubject(role, previous, attempt string) string {
	return TakeoverSubjectPrefix + role + "." + previous + "." + attempt
}

const handoverAttemptPrefix = "handover-"

func HandoverSubject(role, previous, successor string) string {
	return TakeoverSubject(role, previous, handoverAttemptPrefix+successor)
}

func TakeoverSuccessor(subject string) (string, bool) {
	_, _, successor, ok := handoverOf(subject)
	return successor, ok
}

const frameAttemptPrefix = "frame-"

// FrameTakeoverSubject names the per-frame takeover record for stream sequence seq of role on previous's agent lane.
func FrameTakeoverSubject(role, previous string, seq uint64) string {
	return TakeoverSubject(role, previous, frameAttemptPrefix+strconv.FormatUint(seq, 10))
}

// TakeoverFrameSequence parses the target stream sequence from a per-frame takeover subject.
func TakeoverFrameSequence(subject string) (uint64, bool) {
	rest, found := strings.CutPrefix(subject, TakeoverSubjectPrefix)
	last := strings.LastIndexByte(rest, '.')
	if !found || last < 0 {
		return 0, false
	}
	raw, named := strings.CutPrefix(rest[last+1:], frameAttemptPrefix)
	rest = rest[:last]
	before := strings.LastIndexByte(rest, '.')
	if !named || raw == "" || before <= 0 || before == len(rest)-1 {
		return 0, false
	}
	seq, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || seq == 0 {
		return 0, false
	}
	return seq, true
}

func handoverOf(subject string) (role, previous, successor string, ok bool) {
	rest, found := strings.CutPrefix(subject, TakeoverSubjectPrefix)
	last := strings.LastIndexByte(rest, '.')
	if !found || last < 0 {
		return "", "", "", false
	}
	successor, named := strings.CutPrefix(rest[last+1:], handoverAttemptPrefix)
	rest = rest[:last]
	before := strings.LastIndexByte(rest, '.')
	if !named || successor == "" || before <= 0 || before == len(rest)-1 {
		return "", "", "", false
	}
	return rest[:before], rest[before+1:], successor, true
}

func (c *Client) HandoverSuccessors(ctx context.Context, previous string) ([]string, error) {
	if _, ok := SessionConsumerName(previous); !ok {
		return nil, nil
	}
	if err := c.connForRequest(ctx); err != nil {
		return nil, err
	}
	var successors []string
	for _, filter := range []string{TakeoverSubjectPrefix + "*." + previous + ".*", TakeoverSubjectPrefix + "*.*." + previous + ".*"} {
		info, err := RequestOnConnection(ctx, c, func(ctx context.Context) (*nats.StreamInfo, error) {
			return c.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: filter}, nats.Context(ctx))
		})
		if err != nil {
			return nil, fmt.Errorf("bus: read %s's handover records of %s: %w", Stream, previous, err)
		}
		for subject, held := range info.State.Subjects {
			if _, named, successor, ok := handoverOf(subject); ok && held > 0 && named == previous {
				successors = append(successors, successor)
			}
		}
	}
	slices.Sort(successors)
	return slices.Compact(successors), nil
}

type TakeoverRecord struct {
	Role         string `json:"role"`
	Previous     string `json:"previous"`
	ClaimedAt    int64  `json:"claimed_at"`
	Next         uint64 `json:"next,omitempty"`
	FloorMissed  bool   `json:"floor_missed,omitempty"`
	Finished     bool   `json:"finished,omitempty"`
	HolderSeenAt int64  `json:"holder_seen_at,omitempty"`
}

type StoredTakeoverRecord struct {
	Subject  string
	Sequence uint64
	Record   TakeoverRecord
	Written  time.Time
}

var ErrTakeoverRecordMoved = errors.New("bus: the takeover record changed under this write")

var ErrTakeoverRecordFinished = errors.New("bus: the takeover record is finished")

func takeoverBody(subject string, record TakeoverRecord) ([]byte, error) {
	if _, _, _, handover := handoverOf(subject); handover {
		record.Role, record.Previous = "", ""
	}
	return json.Marshal(record)
}

// TakeoverAttempt is the subject of one takeover record, named by an attempt id drawn for its first
// send. WriteTakeoverRecord sends and resends it.
type TakeoverAttempt struct {
	subject string
	sent    atomic.Bool
}

// NewTakeoverAttempt is role's takeover from previous under attempt, an id the caller drew for
// this attempt's first send (id.New()).
func NewTakeoverAttempt(role, previous, attempt string) *TakeoverAttempt {
	return &TakeoverAttempt{subject: TakeoverSubject(role, previous, attempt)}
}

func (a *TakeoverAttempt) Subject() string { return a.subject }

// WriteTakeoverRecord stores record on attempt's subject while the subject is empty. The first send
// on attempt expects the subject empty with no read before it, since nothing is stored under an
// attempt id drawn for that send. Each later send on attempt, a resend, goes through the guard of a
// write that expects its subject empty (CreateIfAbsent): a subject that holds a record answers an
// error wrapping ErrSubjectExists, as the stream's refusal of a resend answers, and one the
// stream's leader lists but cannot read answers ErrUnreadableSubject and sends no write. A write
// whose acknowledgement was lost answers nil once the subject holds this claim's record.
func (c *Client) WriteTakeoverRecord(ctx context.Context, attempt *TakeoverAttempt, record TakeoverRecord) error {
	subject := attempt.subject
	data, err := takeoverBody(subject, record)
	if err != nil {
		return err
	}
	if attempt.sent.CompareAndSwap(false, true) {
		_, err = c.publishStoredRaw(ctx, subject, data, expectLastSubjectSequence(0))
	} else {
		_, err = CreateIfAbsent(ctx, c.subjectGuard(), Stream, subject, takeoverRecordWriter, func(ctx context.Context, expected uint64) (StoredAck, error) {
			return c.publishStoredRaw(ctx, subject, data, expectLastSubjectSequence(expected))
		})
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrUnacknowledged) && c.heldTakeoverClaim(ctx, subject, record) {
		return nil
	}
	return fmt.Errorf("bus: write the takeover record %s: %w", subject, err)
}

func (c *Client) heldTakeoverClaim(ctx context.Context, subject string, record TakeoverRecord) bool {
	stored, err := c.LastStoredMessage(ctx, subject)
	if err != nil {
		return false
	}
	var held TakeoverRecord
	if err := json.Unmarshal(stored.Data, &held); err != nil {
		return false
	}
	return held.Role == record.Role && held.Previous == record.Previous && held.ClaimedAt == record.ClaimedAt
}

const (
	handoverRecordWriter = "handover_record"
	takeoverRecordWriter = "takeover_record"
)

// WithUnreadableSubjects names the process's envoy_unreadable_subject_total counter
// (RegisterUnreadableSubjects), which the client's guarded writes count on, each under its writer:
// the handover record's (WriteHandoverRecord) under handover_record, a takeover record's resend
// (WriteTakeoverRecord) under takeover_record, a kept-role cursor's write at expected 0
// (PublishCursorAt) under kept_role_cursor, and a direct Send's origin and handling records
// (RecordDirectSendOrigin, RecordDirectSendHandling) under direct_send_receipt. The client exports
// those series at 0 from its start. A client without it counts nothing.
func WithUnreadableSubjects(counter *metrics.Counter) ConnectOption {
	return clientOption(func(o *connectOpts) { o.unreadableSubjects = counter })
}

// ClientUnreadableSeries names the envoy_unreadable_subject_total series of a client's guarded
// writes (WithUnreadableSubjects) and of its consumer-name record's first write
// (consumernames.RecordWriter), which a client exports at 0 from its start.
func ClientUnreadableSeries() []UnreadableSeries {
	return []UnreadableSeries{
		{Stream: Stream, Writer: handoverRecordWriter},
		{Stream: Stream, Writer: takeoverRecordWriter},
		{Stream: Stream, Writer: keptRoleCursorWriter},
		{Stream: Stream, Writer: directSendReceiptWriter},
		{Stream: "KV_" + consumernames.SessionBucket, Writer: consumernames.RecordWriter},
	}
}

type jetStreamRequests interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error)
}

func (c *Client) subjectGuard() JetStreamAPI {
	if c.subjectGuardRequests != nil {
		return JetStreamAPI{Requests: c.subjectGuardRequests, Unreadable: c.unreadableSubjects}
	}
	return JetStreamAPI{Requests: c.APIRequester(), Unreadable: c.unreadableSubjects}
}

// WriteHandoverRecord stores record on subject while the subject is empty, through the guard of a
// write that expects its subject empty (CreateIfAbsent). A subject that already holds a record
// answers nil, since the handover it records stands. Every other answer of the guard is an error,
// so the caller answers unavailable; a subject the stream's leader lists but cannot read is among
// them, and sends no write. A write whose acknowledgement was lost answers nil once the stream's
// leader holds a record on subject.
func (c *Client) WriteHandoverRecord(ctx context.Context, subject string, record TakeoverRecord) error {
	data, err := takeoverBody(subject, record)
	if err != nil {
		return err
	}
	_, err = CreateIfAbsent(ctx, c.subjectGuard(), Stream, subject, handoverRecordWriter, func(ctx context.Context, expected uint64) (StoredAck, error) {
		return c.publishStoredRaw(ctx, subject, data, expectLastSubjectSequence(expected))
	})
	if err == nil || errors.Is(err, ErrSubjectExists) {
		return nil
	}
	if errors.Is(err, ErrUnacknowledged) {
		if _, readErr := c.LastStoredMessage(ctx, subject); readErr == nil {
			return nil
		}
	}
	return fmt.Errorf("bus: write the handover record %s: %w", subject, err)
}

// EnsureFrameTakeoverRecord creates a per-frame takeover record on subject while empty, returning nil if one already exists.
func (c *Client) EnsureFrameTakeoverRecord(ctx context.Context, subject string, record TakeoverRecord) error {
	data, err := takeoverBody(subject, record)
	if err != nil {
		return err
	}
	_, err = CreateIfAbsent(ctx, c.subjectGuard(), Stream, subject, takeoverRecordWriter, func(ctx context.Context, expected uint64) (StoredAck, error) {
		return c.publishStoredRaw(ctx, subject, data, expectLastSubjectSequence(expected))
	})
	if err == nil || errors.Is(err, ErrSubjectExists) {
		return nil
	}
	if errors.Is(err, ErrUnacknowledged) {
		if _, readErr := c.LastStoredMessage(ctx, subject); readErr == nil {
			return nil
		}
	}
	return fmt.Errorf("bus: write the frame takeover record %s: %w", subject, err)
}

func (c *Client) WriteTakeoverRecordAt(ctx context.Context, stored StoredTakeoverRecord, record TakeoverRecord) (uint64, error) {
	if stored.Record.Finished {
		return 0, fmt.Errorf("%w: %s", ErrTakeoverRecordFinished, stored.Subject)
	}
	data, err := takeoverBody(stored.Subject, record)
	if err != nil {
		return 0, err
	}
	ack, err := c.publishStoredRaw(ctx, stored.Subject, data, expectLastSubjectSequence(stored.Sequence))
	if err != nil {
		if preconditionLost(err) {
			return 0, fmt.Errorf("%w: %s after %d: %w", ErrTakeoverRecordMoved, stored.Subject, stored.Sequence, err)
		}
		return 0, fmt.Errorf("bus: write the takeover record %s: %w", stored.Subject, err)
	}
	return ack.Sequence, nil
}

func (c *Client) TakeoverRecords(ctx context.Context, role string) ([]StoredTakeoverRecord, error) {
	if err := c.connForRequest(ctx); err != nil {
		return nil, err
	}
	filter := TakeoverSubjectPrefix + ">"
	if role != "" {
		filter = TakeoverSubjectPrefix + role + ".>"
	}
	info, err := RequestOnConnection(ctx, c, func(ctx context.Context) (*nats.StreamInfo, error) {
		return c.JS().StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: filter}, nats.Context(ctx))
	})
	if err != nil {
		return nil, fmt.Errorf("bus: read %s's takeover records: %w", Stream, err)
	}
	subjects := make([]string, 0, len(info.State.Subjects))
	for subject, held := range info.State.Subjects {
		if held > 0 && strings.HasPrefix(subject, TakeoverSubjectPrefix) {
			subjects = append(subjects, subject)
		}
	}
	slices.Sort(subjects)
	caches := info.Config.MaxMsgsPerSubject <= 0
	if role == "" {
		c.finishedTakeovers.keepListed(info.State.Subjects)
	}
	records := make([]StoredTakeoverRecord, 0, len(subjects))
	for _, subject := range subjects {
		held := info.State.Subjects[subject]
		if stored, ok := c.finishedTakeovers.read(subject, held); ok && caches {
			records = append(records, stored)
			continue
		}
		stored, err := c.LastStoredMessage(ctx, subject)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("bus: read the takeover record %s: %w", subject, err)
		}
		var record TakeoverRecord
		err = json.Unmarshal(stored.Data, &record)
		if role, previous, _, handover := handoverOf(subject); handover {
			record.Role, record.Previous = role, previous
		}
		if err != nil || record.Role == "" || record.Previous == "" {
			continue
		}
		read := StoredTakeoverRecord{Subject: subject, Sequence: stored.Sequence, Record: record, Written: stored.Time}
		if record.Finished && caches {
			c.finishedTakeovers.hold(subject, held, read)
		}
		records = append(records, read)
	}
	return records, nil
}

type finishedTakeovers struct {
	mu   sync.Mutex
	held map[string]finishedTakeover
}

type finishedTakeover struct {
	messages uint64
	record   StoredTakeoverRecord
}

func (f *finishedTakeovers) read(subject string, messages uint64) (StoredTakeoverRecord, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	held, ok := f.held[subject]
	if !ok {
		return StoredTakeoverRecord{}, false
	}
	if held.messages != messages {
		delete(f.held, subject)
		return StoredTakeoverRecord{}, false
	}
	return held.record, true
}

func (f *finishedTakeovers) hold(subject string, messages uint64, record StoredTakeoverRecord) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.held == nil {
		f.held = map[string]finishedTakeover{}
	}
	f.held[subject] = finishedTakeover{messages: messages, record: record}
}

func (f *finishedTakeovers) keepListed(listed map[string]uint64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for subject := range f.held {
		if _, ok := listed[subject]; !ok {
			delete(f.held, subject)
		}
	}
}

func (c *Client) ProbeConsumerCalls(ctx context.Context) error {
	return sessionConsumersOn(c, 0, nil).ProbeConsumerCalls(ctx)
}

func (c *Client) SessionReadFloor(ctx context.Context, sessionID string) (uint64, bool, error) {
	consumers := c.sessionReader()
	info, err := consumers.Info(ctx, sessionID)
	if err == nil {
		return ackFloor(info), true, nil
	}
	if !errors.Is(err, ErrSessionConsumerNotFound) {
		return 0, false, err
	}
	state, err := consumers.streamState(ctx)
	if err != nil {
		return 0, false, err
	}
	return consumers.resumeFloor(ctx, sessionID, state.id)
}

func (c *Client) sessionReader() *SessionConsumers {
	c.sessionReaderOnce.Do(func() { c.sessionReaderHandle = sessionConsumersOn(c, 0, nil) })
	return c.sessionReaderHandle
}

func (c *Client) FirstStoredMessageSince(ctx context.Context, subject string, since time.Time) (StoredMessage, error) {
	return c.storedMessage(ctx, struct {
		StartTime time.Time `json:"start_time"`
		NextFor   string    `json:"next_by_subj"`
	}{StartTime: since.UTC(), NextFor: subject})
}
