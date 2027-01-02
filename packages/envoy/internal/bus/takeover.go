package bus

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/contracts"
)

const TakeoverSubjectPrefix = NotificationTopicPrefix + "envoy.takeover."

func TakeoverSubject(role, previous, attempt string) string {
	return TakeoverSubjectPrefix + role + "." + previous + "." + attempt
}

const handoverAttemptPrefix = "handover-"

func HandoverSubject(role, previous, successor string) string {
	return TakeoverSubject(role, previous, handoverAttemptPrefix+successor)
}

const handoverNoticeAttemptPrefix = "notice-"

// HandoverNoticeSubject holds the identifiers of the notice that role's handover from previous to
// successor is pending. Its attempt never reads as a handover's, whatever successor is.
func HandoverNoticeSubject(role, previous, successor string) string {
	return TakeoverSubject(role, previous, handoverNoticeAttemptPrefix+successor)
}

func holdsHandoverNotice(subject string) bool {
	return strings.HasPrefix(subject[strings.LastIndexByte(subject, '.')+1:], handoverNoticeAttemptPrefix)
}

func TakeoverSuccessor(subject string) (string, bool) {
	_, _, successor, ok := handoverOf(subject)
	return successor, ok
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
		eventline.APIError("Client.HandoverSuccessors", "STREAM.INFO", err)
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
		_, err = CreateIfAbsent(ctx, c.subjectGuard, Stream, subject, takeoverRecordWriter, func(ctx context.Context, expected uint64) (StoredAck, error) {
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
	_, err = CreateIfAbsent(ctx, c.subjectGuard, Stream, subject, handoverRecordWriter, func(ctx context.Context, expected uint64) (StoredAck, error) {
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

// TakeoverRecords returns readable records and ErrUnreadableSubject when another listed record
// cannot be read, so an independent role's handover need not wait for that record to recover. It
// leaves out a record whose former holder's agent subject ConcreteSubject refuses: a pass reads the
// mail on that subject, which for a wildcard is every session's.
func (c *Client) TakeoverRecords(ctx context.Context, role string) ([]StoredTakeoverRecord, error) {
	if err := c.connForRequest(ctx); err != nil {
		return nil, err
	}
	filter := TakeoverSubjectPrefix + ">"
	if role != "" {
		filter = TakeoverSubjectPrefix + role + ".>"
	}
	info, err := c.subjectsHeld(ctx, filter)
	if err != nil {
		return nil, fmt.Errorf("bus: read %s's takeover records: %w", Stream, err)
	}
	subjects := make([]string, 0, len(info.State.Subjects))
	for subject, held := range info.State.Subjects {
		if held > 0 && strings.HasPrefix(subject, TakeoverSubjectPrefix) && !holdsHandoverNotice(subject) {
			subjects = append(subjects, subject)
		}
	}
	slices.Sort(subjects)
	caches := info.Config.MaxMsgsPerSubject <= 0
	if role == "" {
		c.finishedTakeovers.keepListed(info.State.Subjects)
	}
	records := make([]StoredTakeoverRecord, 0, len(subjects))
	var readErrors []error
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
			if errors.Is(err, ErrUnreadableSubject) {
				readErrors = append(readErrors, fmt.Errorf("bus: read the takeover record %s: %w", subject, err))
				continue
			}
			return nil, fmt.Errorf("bus: read the takeover record %s: %w", subject, err)
		}
		var record TakeoverRecord
		err = json.Unmarshal(stored.Data, &record)
		if role, previous, _, handover := handoverOf(subject); handover {
			record.Role, record.Previous = role, previous
		}
		if err != nil || record.Role == "" || record.Previous == "" || !ConcreteSubject(contracts.LegacyAgentSubject(record.Previous)) {
			continue
		}
		read := StoredTakeoverRecord{Subject: subject, Sequence: stored.Sequence, Record: record, Written: stored.Time}
		if record.Finished && caches {
			c.finishedTakeovers.hold(subject, held, read)
		}
		records = append(records, read)
	}
	return records, errors.Join(readErrors...)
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

// SessionFloor is how far a session has read. Known is false where nothing says it. Consumer says that the session has
// a consumer. Without one the floor is that of its resume record, which only the delete of its consumer writes, or the
// start of a stay that has had no consumer yet (SetReturns), which is 0 in a stream that the session has never read.
type SessionFloor struct {
	Floor    uint64
	Known    bool
	Consumer bool
}

func (c *Client) SessionReadFloor(ctx context.Context, sessionID string) (uint64, bool, error) {
	read, err := c.sessionReadFloor(ctx, sessionID, c.LastStoredMessage)
	return read.Floor, read.Known, err
}

// SessionReadFloorInTurn is SessionReadFloor for a caller that reads the floors of many sessions. The resume record of
// a session with no consumer is read in its turn among the reads by number and asked for once. So this also answers
// ErrStoredReadsHeld and ErrStoredReadUnanswered, and neither says that the session has no floor.
func (c *Client) SessionReadFloorInTurn(ctx context.Context, sessionID string) (SessionFloor, error) {
	return c.sessionReadFloor(ctx, sessionID, c.lastStoredMessageInTurn)
}

func (c *Client) sessionReadFloor(ctx context.Context, sessionID string, last lastStoredRead) (SessionFloor, error) {
	reader := c.sessionReader()
	consumers := cmp.Or(c.sessionConsumers.Load(), reader)
	back := consumers.returnOf(sessionID)
	info, err := consumers.Info(ctx, sessionID)
	if err == nil && !back.IsOf(ConsumerStay(info)) {
		err = notOfThisStay(sessionID)
	}
	if err == nil {
		return SessionFloor{Floor: ackFloor(info), Known: true, Consumer: true}, nil
	}
	if !errors.Is(err, ErrSessionConsumerNotFound) {
		return SessionFloor{}, err
	}
	state, err := reader.streamState(ctx)
	if err != nil {
		return SessionFloor{}, err
	}
	record, known, err := reader.resumeRecordBy(ctx, sessionID, state.id, last, back)
	return SessionFloor{Floor: record.Floor, Known: known || err == nil && back.Stay != 0}, err
}

// ReadSessionConsumersThrough makes c ask for a session's consumer over the connection of consumers, which refuses the
// call until it has read the cutover marker. In a converted store the consumer's fixed name would answer that the
// session has none. The resume record stays c's own read, inside its limit on reads by number.
func (c *Client) ReadSessionConsumersThrough(consumers *SessionConsumers) {
	c.sessionConsumers.Store(consumers)
	c.sessionReader().returned = consumers.returnOf
}

func (c *Client) sessionReader() *SessionConsumers {
	c.sessionReaderOnce.Do(func() { c.sessionReaderHandle = sessionConsumersOn(c, 0, nil) })
	return c.sessionReaderHandle
}

// FirstStoredMessageSince reads the first message on subject stored at or after since, by
// NextStoredMessage's rule: it answers nats.ErrMsgNotFound only where the newest message the
// stream's leader lists on subject was stored before since, or it lists none. It passes by each
// message from before since that it is given: a server can give one request the answer of another,
// and a new leader whose clock is behind stores a message at an earlier time than the one before it.
func (c *Client) FirstStoredMessageSince(ctx context.Context, subject string, since time.Time) (StoredMessage, error) {
	stored, err := c.storedPastMiss(ctx, storedRead{subject: subject, read: "since", since: since}, func() (StoredMessage, error) {
		return c.storedMessage(ctx, struct {
			StartTime time.Time `json:"start_time"`
			NextFor   string    `json:"next_by_subj"`
		}{StartTime: since.UTC(), NextFor: subject}, searchReadTry)
	}, func(end storedEnd) bool { return end.seq != 0 && !end.time.Before(since) })
	for err == nil && stored.Time.Before(since) {
		stored, err = c.NextStoredMessage(ctx, subject, stored.Sequence+1)
	}
	return stored, err
}
