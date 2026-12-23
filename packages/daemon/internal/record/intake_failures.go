package record

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// giveUpNoticeDelay is how long the intake-gave-up notice a give-up opens waits for its publish,
// so the give-ups after it join it rather than wake the controller one by one. Give-ups come in
// bursts of one cause: on 2026-11-18 one project's daemon terminated 2,293 messages that did not
// decode. A minute folds such a burst into a few notices and puts off the controller's first word
// of a give-up by no more than that minute.
const giveUpNoticeDelay = time.Minute

// giveUpNoticeNames bounds the give-ups one notice names; its count goes on past the bound. A name
// is a record id, a consumer and a subject, a few hundred bytes at most, so a hundred keep the
// notice to tens of kilobytes, far below the 1 MiB NATS takes in one message (max_payload), and
// small in the controller's context. The state lists the open records, and a bulk replay or
// discard takes them by consumer and stream sequence rather than by name.
const giveUpNoticeNames = 100

// ConsumerMovedPastError is the error a sweep's give-up keeps (SweepPassedFailures): the message
// stopped coming back because its consumer's ack floor moved to or past it, which a durable made
// again past it or the stream's deletion of it does, and not because its handling stopped failing.
const ConsumerMovedPastError = "the consumer moved past it without delivering it again"

// IntakeGiveUpReason is why the intake gave a message up (intake_failures.give_up_reason).
type IntakeGiveUpReason string

const (
	// GiveUpBound is the count of deliveries and the hour since the first failure both reached.
	GiveUpBound IntakeGiveUpReason = "bound"
	// GiveUpDidNotEnd is a delivery that ended in no recorded failure, because the daemon stopped
	// or crashed while it ran or because the record of its failure was not written, found by the
	// next delivery once the bound was reached, which gives the message up before its handler runs
	// again.
	GiveUpDidNotEnd IntakeGiveUpReason = "did not end"
	// GiveUpRetention is a message the stream would delete before its next delivery.
	GiveUpRetention IntakeGiveUpReason = "retention"
	// GiveUpUndecodable is a message that did not decode, given up at its first delivery.
	GiveUpUndecodable IntakeGiveUpReason = "undecodable"
	// GiveUpConsumerMovedPast is an open failure the consumer moved past without delivering it
	// again, which the sweep finds.
	GiveUpConsumerMovedPast IntakeGiveUpReason = "consumer moved past"
	// GiveUpGone is a review kept for a pull request the daemon did not record yet whose body or
	// author's permission GitHub answered 404 or 410 when the pull request's recording read it:
	// the recording gives it up, holding the message the kept row held, and records the pull
	// request (GiveUpGoneKeptReview).
	GiveUpGone IntakeGiveUpReason = "gone"
)

// IntakeClosedHow is how a give-up's latest close ended it (intake_failures.closed_how): a replay
// that applied its fact, found it applied already, or found no fact in it, or a discard.
type IntakeClosedHow string

const (
	IntakeApplied        IntakeClosedHow = "applied"
	IntakeAlreadyApplied IntakeClosedHow = "already applied"
	IntakeNoFact         IntakeClosedHow = "no fact"
	IntakeDiscarded      IntakeClosedHow = "discarded"
)

// IntakeMessage is one message of a durable consumer as the record keeps it: whose project it is,
// the consumer that delivered it, its subject, its stream sequence, the time JetStream stored it,
// and its wake activation. The consumer, sequence, time and activation are its key. The record
// also keeps its header block (IntakeHeaders, nil for none), payload, and fact's source and event id,
// which are empty for a message that did not decode. The subject, header block and payload are kept
// byte for byte, so a replay decodes the subject and the payload the delivery decoded; a NUL or a
// byte that is no UTF-8 in them never makes the record's write fail. The source and the event id
// are kept as the store keeps text (storetext.Text), since a replay decodes them from the payload
// again. StreamCreated is when the stream that stored the message was made, the first part of its
// stream position (intake's StreamPoint), zero where the writer read no stream or the record
// predates the column: a replay orders the message on that stream.
// WakeStreamID and WakeRecordGeneration identify the activation that verified a project wake.
// A zero generation carries no wake activation evidence.
type IntakeMessage struct {
	Project              string
	Consumer             string
	Subject              string
	StreamSeq            uint64
	StreamCreated        time.Time
	WakeStreamID         string
	WakeRecordGeneration int64
	StoredAt             time.Time
	Headers              []byte
	Payload              []byte
	EventSource          string
	EventID              string
}

// WakeFailureKey identifies the activation within which a project wake's positions can be reused.
// The zero value is for messages that have no wake activation.
type WakeFailureKey struct {
	StreamID   string
	Generation int64
}

// IntakeFailure is one row of intake_failures. It is an open failure while GivenUpAt is zero, and
// a give-up after: open while ClosedAt is zero, and closed by a replay or a discard after.
// ClosedHow, ClosedAt and ClosedBy are its latest close; DiscardedAt, DiscardedBy and
// DiscardReason its discard, which a replay's close after it keeps. NoticeID is the outbox row of
// the notice that counted the give-up, 0 where no controller was registered. ReplayClaimedAt is
// the claim of the replay that runs it, zero for none. A zero time is a null column.
type IntakeFailure struct {
	ID int64
	IntakeMessage
	FirstFailedAt   time.Time
	UpdatedAt       time.Time
	Deliveries      int
	EndedDelivery   int
	LastError       string
	GivenUpAt       time.Time
	GiveUpReason    IntakeGiveUpReason
	NoticeID        int64
	ReplayClaimedAt time.Time
	ClosedAt        time.Time
	ClosedHow       IntakeClosedHow
	ClosedBy        string
	DiscardedAt     time.Time
	DiscardedBy     string
	DiscardReason   string
}

// GivenUp says whether the intake gave the message up: a record, where false is an open failure.
func (f IntakeFailure) GivenUp() bool { return !f.GivenUpAt.IsZero() }

// OpenFailure is an open failure as ListPassedFailures lists it: its id, which the sweep gives it
// up by, and its stream sequence, by which a consumer made again knows that a delivery may have an
// open failure (intake's remadeFailures).
type OpenFailure struct {
	ID        int64
	StreamSeq uint64
}

// IntakeGiveUpCount is one consumer's open give-ups: how many, and the highest stream sequence
// among them, which a bulk replay or discard of all of them names.
type IntakeGiveUpCount struct {
	Consumer  string
	Open      int
	NewestSeq uint64
}

// IntakeGiveUps is what the state reads of a project's open give-ups (OpenIntakeGiveUps).
type IntakeGiveUps struct {
	Consumers []IntakeGiveUpCount
	Newest    []IntakeFailure
}

// IntakeSelector names the give-ups a replay or a discard takes: one record by its id, or every
// open record of a consumer at or below a stream sequence. It names exactly one form (Validate).
type IntakeSelector struct {
	ID         int64
	Consumer   string
	ThroughSeq uint64
}

// Validate refuses a selector that names neither form or both, a negative id, and a bulk form
// with no consumer or a stream sequence below 1.
func (s IntakeSelector) Validate() error {
	bulk := s.Consumer != "" || s.ThroughSeq != 0
	switch {
	case s.ID != 0 && bulk:
		return errors.New("a selector names one give-up id or a consumer and a stream sequence, not both")
	case s.ID < 0:
		return fmt.Errorf("a give-up id is positive, not %d", s.ID)
	case s.ID > 0:
		return nil
	case !bulk:
		return errors.New("a selector names one give-up id or a consumer and a stream sequence")
	case s.Consumer == "" || s.ThroughSeq < 1:
		return errors.New("a selector of a consumer's give-ups names the consumer and a stream sequence of 1 or more")
	}
	return nil
}

// throughSeqArg is a stream sequence as the bigint column compares it: one above the column's
// range compares as its highest.
func throughSeqArg(seq uint64) int64 {
	return int64(min(seq, math.MaxInt64))
}

// IntakeReplayClaim is what a replay's claim took (ClaimIntakeReplay): the records, in stream
// order, and how many open records of the selector it did not take, past the caller's batch or
// under another replay's live claim.
type IntakeReplayClaim struct {
	Records   []IntakeFailure
	Unclaimed int
}

// ErrIntakeGiveUpNotFound is a selector's id that names no give-up of the project: no record, an
// open failure, which is no give-up, or another project's record.
var ErrIntakeGiveUpNotFound = errors.New("no give-up of this project has that id")

// ErrIntakeGiveUpBeingReplayed is a selector's id whose record a live replay claims.
var ErrIntakeGiveUpBeingReplayed = errors.New("a replay running now holds that give-up")

// IntakeGiveUpClosedError is a selector's id whose record is closed in a way the action may not
// take: a replay of a record a replay closed, or a discard of a closed one. It names how and when.
type IntakeGiveUpClosedError struct {
	ID  int64
	How IntakeClosedHow
	At  time.Time
}

func (e *IntakeGiveUpClosedError) Error() string {
	return fmt.Sprintf("give-up %d is closed: %s at %s", e.ID, e.How, e.At.UTC().Format(time.RFC3339))
}

// IntakeHeaders is a message's header block as intake_failures.headers keeps it, in the NATS/1.0
// form: "NATS/1.0\r\n", then "Key: value\r\n" for each key in sorted order and each of its values
// in order, then "\r\n". Each key and value is written as its raw bytes, so a header is kept byte
// for byte and no encoding replaces a byte that is no UTF-8. It is nil for a message with no
// header, which the column keeps as null. It takes a nats.Header as it is.
func IntakeHeaders(headers map[string][]string) []byte {
	if len(headers) == 0 {
		return nil
	}
	const version, end = "NATS/1.0\r\n", "\r\n"
	keys := slices.Sorted(maps.Keys(headers))
	size := len(version) + len(end)
	for _, key := range keys {
		for _, value := range headers[key] {
			size += len(key) + len(": ") + len(value) + len(end)
		}
	}
	block := make([]byte, 0, size)
	block = append(block, version...)
	for _, key := range keys {
		for _, value := range headers[key] {
			block = append(block, key...)
			block = append(block, ": "...)
			block = append(block, value...)
			block = append(block, end...)
		}
	}
	return append(block, end...)
}

// The columns of a record as scanIntakeFailure reads them, and the same with its headers and
// payload read as null. Only the replay's claim reads the message bytes (ClaimIntakeReplay),
// since a replay decodes the payload; every other statement reads neither, the failure path's
// among them, which runs at each failed delivery and would otherwise read back a payload of up to
// the megabyte NATS takes in one message each time for a caller that never looks at it.
const (
	intakeFailureKey  = `id, project, consumer, subject, stream_seq, stored_at, stream_created, wake_stream_id, wake_record_generation, `
	intakeFailureRest = `, coalesce(event_source, ''), coalesce(event_id, ''), first_failed_at, updated_at, deliveries,
	ended_delivery, last_error, given_up_at, coalesce(give_up_reason, ''), coalesce(notice_id, 0), replay_claimed_at, closed_at,
	coalesce(closed_how, ''), coalesce(closed_by, ''), discarded_at, coalesce(discarded_by, ''), coalesce(discard_reason, '')`
	intakeFailureColumns = intakeFailureKey + `headers, payload` + intakeFailureRest
	intakeGiveUpColumns  = intakeFailureKey + `null::bytea, null::bytea` + intakeFailureRest
)

// The states of a record the statements below select by: an open give-up, and a give-up a replay
// may still close, open or discarded.
const (
	openGiveUp     = `given_up_at is not null and closed_at is null`
	replayClosable = `given_up_at is not null and (closed_at is null or closed_how = '` + string(IntakeDiscarded) + `')`
)

// scanIntakeFailure reads one row of intakeFailureColumns, each time in UTC and each null time
// as the zero time.
func scanIntakeFailure(row scanner) (IntakeFailure, error) {
	var f IntakeFailure
	var subject []byte
	var seq int64
	var givenUp, claimed, closed, discarded, streamCreated *time.Time
	var reason, how string
	if err := row.Scan(&f.ID, &f.Project, &f.Consumer, &subject, &seq, &f.StoredAt, &streamCreated, &f.WakeStreamID,
		&f.WakeRecordGeneration, &f.Headers, &f.Payload, &f.EventSource, &f.EventID, &f.FirstFailedAt, &f.UpdatedAt,
		&f.Deliveries, &f.EndedDelivery, &f.LastError, &givenUp, &reason, &f.NoticeID,
		&claimed, &closed, &how, &f.ClosedBy, &discarded, &f.DiscardedBy, &f.DiscardReason); err != nil {
		return IntakeFailure{}, err
	}
	f.Subject, f.StreamSeq = string(subject), uint64(seq)
	f.StoredAt, f.FirstFailedAt, f.UpdatedAt, f.StreamCreated = f.StoredAt.UTC(), f.FirstFailedAt.UTC(), f.UpdatedAt.UTC(), utcOrZero(streamCreated)
	f.GivenUpAt, f.ReplayClaimedAt, f.ClosedAt, f.DiscardedAt = utcOrZero(givenUp), utcOrZero(claimed), utcOrZero(closed), utcOrZero(discarded)
	f.GiveUpReason, f.ClosedHow = IntakeGiveUpReason(reason), IntakeClosedHow(how)
	return f, nil
}

// intakeFailureRow is scanIntakeFailure as pgx.CollectRows takes it.
func intakeFailureRow(row pgx.CollectableRow) (IntakeFailure, error) {
	return scanIntakeFailure(row)
}

// utcOrZero is *at in UTC, or the zero time for a null column.
func utcOrZero(at *time.Time) time.Time {
	if at == nil {
		return time.Time{}
	}
	return at.UTC()
}

// messageArgs is message's key and contents as the statements below take them, $1 to $7: the
// project, the consumer, the subject as bytes, which the bytea column keeps as they came, the
// stream sequence, the stored time truncated to the microseconds PostgreSQL keeps (never rounded
// up), the header block and the payload. An empty
// payload is written as no bytes rather than as null, which the column refuses: a NATS message may
// carry none.
func messageArgs(message IntakeMessage) []any {
	payload := message.Payload
	if payload == nil {
		payload = []byte{}
	}
	return []any{message.Project, message.Consumer, []byte(message.Subject), int64(message.StreamSeq),
		message.StoredAt.Truncate(time.Microsecond), message.Headers, payload}
}

// streamCreatedArg is message's StreamCreated as an insert below takes it, after its other
// arguments: truncated to the microseconds PostgreSQL keeps, and null for the zero time.
func streamCreatedArg(message IntakeMessage) any {
	if message.StreamCreated.IsZero() {
		return nil
	}
	return message.StreamCreated.Truncate(time.Microsecond)
}

// noteIntakeFailure runs statement, an insert of message's record that updates an open failure
// of the same message on conflict and leaves one given up as it is, and answers the row it
// returns; where it returns none, the record is given up, and it answers that record as it stands.
// Either is read without the message's bytes (intakeGiveUpColumns), which no caller reads.
// Positions reused by another wake activation have a separate row.
func noteIntakeFailure(ctx context.Context, tx pgx.Tx, message IntakeMessage, statement string, args ...any) (IntakeFailure, error) {
	failure, err := scanIntakeFailure(tx.QueryRow(ctx, statement, args...))
	if !errors.Is(err, pgx.ErrNoRows) {
		if err != nil {
			return IntakeFailure{}, fmt.Errorf("note the failure of %s's message %d: %w", message.Consumer, message.StreamSeq, err)
		}
		return failure, nil
	}
	failure, err = scanIntakeFailure(tx.QueryRow(ctx, `select `+intakeGiveUpColumns+` from intake_failures
		where project = $1 and consumer = $2 and stream_seq = $3 and stored_at = $4
		and wake_stream_id = $5 and wake_record_generation = $6`,
		message.Project, message.Consumer, int64(message.StreamSeq), message.StoredAt.Truncate(time.Microsecond),
		message.WakeStreamID, message.WakeRecordGeneration))
	if errors.Is(err, pgx.ErrNoRows) {
		return IntakeFailure{}, fmt.Errorf("note the failure of %s's message %d: another project's record holds its key", message.Consumer, message.StreamSeq)
	}
	if err != nil {
		return IntakeFailure{}, fmt.Errorf("read the record of %s's message %d: %w", message.Consumer, message.StreamSeq, err)
	}
	return failure, nil
}

// NoteRedelivery notes delivery delivered (JetStream's count, 2 or more) of message before its
// handling: it inserts the open failure when the message has none, with the first failure at now,
// which starts the clock for a message whose handling never ended, and otherwise sets the count
// and the time of the note. It answers the record as it stands, without the message's bytes, so
// the intake decides from it before the handler runs: a record given up already, which this leaves
// as it is, is a termination that was lost.
func (s *Postgres) NoteRedelivery(ctx context.Context, tx pgx.Tx, message IntakeMessage, delivered int, now time.Time) (IntakeFailure, error) {
	return noteIntakeFailure(ctx, tx, message, `insert into intake_failures (project, consumer, subject, stream_seq, stored_at,
		headers, payload, event_source, event_id, first_failed_at, updated_at, deliveries, stream_created, wake_stream_id, wake_record_generation)
		values ($1, $2, $3, $4, $5, $6, $7, nullif($8, ''), nullif($9, ''), $10, $10, $11, $12, $13, $14)
		on conflict on constraint intake_failures_activation_key do update set updated_at = excluded.updated_at, deliveries = excluded.deliveries
		where intake_failures.project = excluded.project and intake_failures.given_up_at is null
		returning `+intakeGiveUpColumns, append(messageArgs(message), storetext.Text(message.EventSource), storetext.Text(message.EventID),
		now, delivered, streamCreatedArg(message), message.WakeStreamID, message.WakeRecordGeneration)...)
}

// NoteFailure records that delivery delivered of message failed with lastError, a far side's
// error text kept as storetext.FarSideError keeps it (the caller logs it whole): it inserts the
// open failure at the message's first failed delivery, and sets the count, the delivery that
// ended, the error and the time of the note on it after. It answers the record, whose first
// failure the bound reads, without the message's bytes; a record given up already it leaves as it
// is and answers, and the intake terminates the message.
func (s *Postgres) NoteFailure(ctx context.Context, tx pgx.Tx, message IntakeMessage, delivered int, lastError string, now time.Time) (IntakeFailure, error) {
	return noteIntakeFailure(ctx, tx, message, `insert into intake_failures (project, consumer, subject, stream_seq, stored_at,
		headers, payload, event_source, event_id, first_failed_at, updated_at, deliveries, ended_delivery, last_error, stream_created,
		wake_stream_id, wake_record_generation)
		values ($1, $2, $3, $4, $5, $6, $7, nullif($8, ''), nullif($9, ''), $10, $10, $11, $11, $12, $13, $14, $15)
		on conflict on constraint intake_failures_activation_key do update set updated_at = excluded.updated_at,
			deliveries = excluded.deliveries, ended_delivery = excluded.ended_delivery, last_error = excluded.last_error
		where intake_failures.project = excluded.project and intake_failures.given_up_at is null
		returning `+intakeGiveUpColumns, append(messageArgs(message), storetext.Text(message.EventSource), storetext.Text(message.EventID),
		now, delivered, storetext.FarSideError(lastError), streamCreatedArg(message), message.WakeStreamID, message.WakeRecordGeneration)...)
}

// LockHeldReview takes the kept review reviewID's row for key share, where it is still there,
// before a write takes the row of a failure whose hold names that review: a held recorder's
// failure write (intake's consumerRun.recordFailure) and the delete of a failure once its fact
// commits (ClearIntakeFailure). A delete of the review takes the review's row and then, through
// held_review_id's on delete set null, the failure's; the foreign key's check of
// SetIntakeHeldReview asks for the review's row after the failure's, even for a marker that names
// it already, since the transaction wrote the failure's row first, and a fact's transaction that
// deletes the failure goes on to take that review at its recording. Taking the review's row first
// puts each in the delete's order, so PostgreSQL never aborts either as a deadlock (40P01).
func LockHeldReview(ctx context.Context, tx pgx.Tx, reviewID int64, project string) error {
	if _, err := tx.Exec(ctx, `select 1 from kept_pull_request_facts where id = $1 and project = $2 and kind = 'review' for key share`,
		reviewID, project); err != nil {
		return fmt.Errorf("lock the kept review %d holding a recorder: %w", reviewID, err)
	}
	return nil
}

// SetIntakeHeldReview marks failure as waiting on the kept review, if that review is still present.
// Deleting the review clears the marker through its foreign key. Its caller takes the review's row
// first (LockHeldReview).
func SetIntakeHeldReview(ctx context.Context, tx pgx.Tx, failureID, reviewID int64, project string) error {
	_, err := tx.Exec(ctx, `update intake_failures set held_review_id =
		(select id from kept_pull_request_facts where id = $2 and project = $3 and kind = 'review')
		where id = $1 and project = $3 and given_up_at is null`, failureID, reviewID, project)
	if err != nil {
		return fmt.Errorf("mark intake failure %d held by review %d: %w", failureID, reviewID, err)
	}
	return nil
}

// IntakeHeldReviewWithinBound reports whether failure still names a kept review newer than before.
func IntakeHeldReviewWithinBound(ctx context.Context, tx pgx.Tx, failureID int64, before time.Time) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `select exists (select 1 from intake_failures f join kept_pull_request_facts k
		on k.id = f.held_review_id where f.id = $1 and k.kept_at > $2)`, failureID, before).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("read the kept review holding intake failure %d: %w", failureID, err)
	}
	return held, nil
}

// GiveUpIntakeMessage is the whole of a give-up's step in the record, in the transaction that
// decides it: the open failure id of project is marked given up at now for reason, with lastError
// as storetext.FarSideError keeps it, and, where a controller is registered, counted in a notice
// whose outbox id the record keeps (countIntakeGiveUp). It answers the record as it left it,
// without the message's bytes, and false, with nothing written, where project has no open failure
// of that id: one given up already, or none.
func (s *Postgres) GiveUpIntakeMessage(ctx context.Context, tx pgx.Tx, project string, id int64, reason IntakeGiveUpReason, lastError string, now time.Time) (IntakeFailure, bool, error) {
	switch reason {
	case GiveUpBound, GiveUpDidNotEnd, GiveUpRetention, GiveUpUndecodable, GiveUpConsumerMovedPast:
	default:
		return IntakeFailure{}, false, fmt.Errorf("give up intake record %d: %q is no reason to give a message up", id, reason)
	}
	failure, err := scanIntakeFailure(tx.QueryRow(ctx, `update intake_failures
		set given_up_at = $3, give_up_reason = $4, last_error = $5, updated_at = $3
		where id = $1 and project = $2 and given_up_at is null
		returning `+intakeGiveUpColumns, id, project, now, string(reason), storetext.FarSideError(lastError)))
	if errors.Is(err, pgx.ErrNoRows) {
		return IntakeFailure{}, false, nil
	}
	if err != nil {
		return IntakeFailure{}, false, fmt.Errorf("give up intake record %d: %w", id, err)
	}
	given, err := s.countGiveUp(ctx, tx, project, failure, now)
	if err != nil {
		return IntakeFailure{}, false, err
	}
	return given, true, nil
}

// RecordUndecodable records message, which did not decode, as given up at its delivery delivered
// with decodeError, holding its payload and headers and no event id, and counts it in a notice as
// a give-up does. An open failure of the same message is given up with it. It answers the record,
// without the message's bytes, and true; and false, with nothing written, for a message recorded
// as given up already, which is a termination that was lost: no second record and no second
// count.
func (s *Postgres) RecordUndecodable(ctx context.Context, tx pgx.Tx, message IntakeMessage, delivered int, decodeError string, now time.Time) (IntakeFailure, bool, error) {
	failure, err := scanIntakeFailure(tx.QueryRow(ctx, `insert into intake_failures (project, consumer, subject, stream_seq, stored_at,
		headers, payload, first_failed_at, updated_at, deliveries, ended_delivery, last_error, given_up_at, give_up_reason, stream_created,
		wake_stream_id, wake_record_generation)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $8, $9, $9, $10, $8, $11, $12, $13, $14)
		on conflict on constraint intake_failures_activation_key do update set given_up_at = excluded.given_up_at,
			give_up_reason = excluded.give_up_reason, last_error = excluded.last_error, deliveries = excluded.deliveries,
			ended_delivery = excluded.ended_delivery, updated_at = excluded.updated_at
		where intake_failures.project = excluded.project and intake_failures.given_up_at is null
		returning `+intakeGiveUpColumns,
		append(messageArgs(message), now, delivered, storetext.FarSideError(decodeError), string(GiveUpUndecodable),
			streamCreatedArg(message), message.WakeStreamID, message.WakeRecordGeneration)...))
	if errors.Is(err, pgx.ErrNoRows) {
		return IntakeFailure{}, false, nil
	}
	if err != nil {
		return IntakeFailure{}, false, fmt.Errorf("record %s's undecodable message %d: %w", message.Consumer, message.StreamSeq, err)
	}
	given, err := s.countGiveUp(ctx, tx, message.Project, failure, now)
	if err != nil {
		return IntakeFailure{}, false, err
	}
	return given, true, nil
}

// GiveUpGoneKeptReview gives up the kept review id, a review of a pull request the daemon did not
// record whose body or author's permission GitHub answered 404 or 410 when the recording read it,
// in tx, the recorder's: it writes the message the kept row holds into a record given up at now as
// GiveUpGone, with lastError as storetext.FarSideError keeps it, counts it in a notice as every
// give-up is counted, and deletes the kept row. A record of the same message already in the table
// (the give-up a replay kept the review from, closed as applied, or the open failure of a
// redelivery) is given up again as gone and opened: its close and its claim are cleared, and its
// first failure, deliveries and discard stay. It answers the record, without the message's bytes,
// and true; and false, with nothing written, where no kept review id is left (the deletion of
// expired kept facts took it). A record of the message that another project keeps refuses the
// give-up, and the kept row stays.
func (s *Postgres) GiveUpGoneKeptReview(ctx context.Context, tx pgx.Tx, id int64, lastError string, now time.Time) (IntakeFailure, bool, error) {
	failure, err := scanIntakeFailure(tx.QueryRow(ctx, `insert into intake_failures (project, consumer, subject, stream_seq, stream_created,
		stored_at, headers, payload, event_source, event_id, first_failed_at, updated_at, deliveries, ended_delivery, last_error,
		given_up_at, give_up_reason, wake_record_generation)
		select project, consumer, subject, stream_seq, stream_created, stored_at, headers, payload, source, event_id, $2, $2, 1, 0, $3, $2, $4, 0
		from kept_pull_request_facts where id = $1 and kind = 'review'
		on conflict on constraint intake_failures_activation_key do update set given_up_at = excluded.given_up_at,
			give_up_reason = excluded.give_up_reason, last_error = excluded.last_error, updated_at = excluded.updated_at,
			stream_created = excluded.stream_created, replay_claimed_at = null, closed_at = null, closed_how = null, closed_by = null
		where intake_failures.project = excluded.project
		returning `+intakeGiveUpColumns, id, now, storetext.FarSideError(lastError), string(GiveUpGone)))
	if errors.Is(err, pgx.ErrNoRows) {
		var kept bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from kept_pull_request_facts where id = $1 and kind = 'review')`, id).Scan(&kept); err != nil {
			return IntakeFailure{}, false, fmt.Errorf("read whether the kept review %d is left: %w", id, err)
		}
		if kept {
			return IntakeFailure{}, false, fmt.Errorf("give up the gone kept review %d: another project's record holds its message's key", id)
		}
		return IntakeFailure{}, false, nil
	}
	if err != nil {
		return IntakeFailure{}, false, fmt.Errorf("give up the gone kept review %d: %w", id, err)
	}
	if _, err := tx.Exec(ctx, `delete from kept_pull_request_facts where id = $1`, id); err != nil {
		return IntakeFailure{}, false, fmt.Errorf("delete the gone kept review %d: %w", id, err)
	}
	given, err := s.countGiveUp(ctx, tx, failure.Project, failure, now)
	if err != nil {
		return IntakeFailure{}, false, err
	}
	return given, true, nil
}

// countGiveUp is countGiveUps of the one record failure, which it answers as it left it.
func (s *Postgres) countGiveUp(ctx context.Context, tx pgx.Tx, project string, failure IntakeFailure, now time.Time) (IntakeFailure, error) {
	given := []IntakeFailure{failure}
	if err := s.countGiveUps(ctx, tx, project, given, now); err != nil {
		return IntakeFailure{}, err
	}
	return given[0], nil
}

// countGiveUps counts each of failures, project's records given up in this transaction, in the
// project's notice where a controller is registered, and keeps that notice's id on each record and
// in failures. The statement that gave each up wrote its updated_at, at now, already. With no
// controller registered it writes nothing, and the records keep no notice for good: a controller
// that registers later reads them in the state.
func (s *Postgres) countGiveUps(ctx context.Context, tx pgx.Tx, project string, failures []IntakeFailure, now time.Time) error {
	if len(failures) == 0 {
		return nil
	}
	// The replacement's give-up covers the same stored wake. Keep any earlier give-up as
	// history, but remove its open failure so it cannot raise a second notice.
	for i := range failures {
		failure := &failures[i]
		if failure.WakeStreamID == "" || failure.WakeRecordGeneration <= 1 {
			continue
		}
		if _, err := tx.Exec(ctx, `delete from intake_failures
			where project = $1 and consumer = $2 and wake_stream_id = $3 and stream_seq = $4 and stored_at = $5
				and wake_record_generation < $6 and given_up_at is null`,
			project, failure.Consumer, failure.WakeStreamID, int64(failure.StreamSeq), failure.StoredAt, failure.WakeRecordGeneration); err != nil {
			return fmt.Errorf("clear superseded open failures of wake record %d: %w", failure.ID, err)
		}
	}
	session, err := s.ControllerSession(ctx, tx, project)
	if err != nil || session == "" {
		return err
	}
	for i := range failures {
		failure := &failures[i]
		// The notice is a jsonb row, which refuses the \u0000 escape a NUL in the subject encodes
		// to, so it names the subject as the store keeps text, as the state shows it.
		named := NoticeGiveUp{ID: failure.ID, Consumer: failure.Consumer, Subject: storetext.Text(failure.Subject)}
		notice, err := s.countIntakeGiveUp(ctx, tx, project, named, now)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update intake_failures set notice_id = $2 where id = $1`, failure.ID, notice); err != nil {
			return fmt.Errorf("keep notice %d on intake record %d: %w", notice, failure.ID, err)
		}
		failure.NoticeID = notice
	}
	return nil
}

// countIntakeGiveUp counts giveUp in project's intake-gave-up notice and answers that notice's
// outbox id. It takes the project's transaction-scoped lock first, so the give-ups of the three
// consumers, each in a transaction of its own, join one row rather than each opening one. The
// notice it joins is the oldest of the project's that no publish has taken: no lease holds it and
// no attempt has run it. Its count rises by one, and it names giveUp while it names fewer than
// giveUpNoticeNames. A count raised in a row a publish took may never reach the controller: a
// leased row is being published, and a row the outbox gave back to retry may have reached the
// controller in the attempt that failed, while its retry publishes under the same key
// (OutboxPublishKey), which Envoy does not deliver twice. So with no row left to join it opens one
// on the project key, due giveUpNoticeDelay after now, counting and naming giveUp.
func (s *Postgres) countIntakeGiveUp(ctx context.Context, tx pgx.Tx, project string, giveUp NoticeGiveUp, now time.Time) (int64, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return 0, err
	}
	if err := pg.TakeLock(ctx, tx, pg.KeyIntakeGiveUpNotice, project); err != nil {
		return 0, fmt.Errorf("lock %s's intake-gave-up notice: %w", project, err)
	}
	row, err := scanOutbox(tx.QueryRow(ctx, `select `+outboxColumns+` from outbox
		where kind = '`+string(OutboxKindControllerNotice)+`' and project = $1 and payload->>'kind' = $2 and lease_until is null and attempts = 0
		order by id limit 1 for update`, project, string(IntakeGaveUpNotice)))
	if errors.Is(err, pgx.ErrNoRows) {
		opened, err := NewOutboxRow(project, ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: []NoticeGiveUp{giveUp}}, now.Add(giveUpNoticeDelay))
		if err != nil {
			return 0, fmt.Errorf("open %s's intake-gave-up notice: %w", project, err)
		}
		return s.EnqueueID(ctx, tx, opened)
	}
	if err != nil {
		return 0, fmt.Errorf("read %s's intake-gave-up notice: %w", project, err)
	}
	payload, err := DecodeOutboxPayload(row)
	if err != nil {
		return 0, fmt.Errorf("read %s's intake-gave-up notice: %w", project, err)
	}
	notice, _ := payload.(ControllerNotice)
	notice.Count++
	if len(notice.GiveUps) < giveUpNoticeNames {
		notice.GiveUps = append(notice.GiveUps, giveUp)
	}
	counted, err := NewOutboxRow(row.Issue, notice, row.NextAt)
	if err != nil {
		return 0, fmt.Errorf("count a give-up in %s's intake-gave-up notice %d: %w", project, row.ID, err)
	}
	if _, err := tx.Exec(ctx, `update outbox set payload = $2 where id = $1`, row.ID, string(counted.Payload)); err != nil {
		return 0, fmt.Errorf("count a give-up in %s's intake-gave-up notice %d: %w", project, row.ID, err)
	}
	return row.ID, nil
}

// ClearIntakeFailure deletes the project's open failures of this message across activation
// generations once a delivery succeeds. It retains give-ups and failures from other streams.
// It takes the row of the kept review an open non-wake failure names first (LockHeldReview).
func (s *Postgres) ClearIntakeFailure(ctx context.Context, tx pgx.Tx, project, consumer string, streamSeq uint64, storedAt time.Time, wakeStreamID string) (bool, error) {
	storedAt = storedAt.Truncate(time.Microsecond)
	var held *int64
	err := tx.QueryRow(ctx, `select held_review_id from intake_failures
		where project = $1 and consumer = $2 and stream_seq = $3 and stored_at = $4
			and wake_stream_id = $5 and given_up_at is null and held_review_id is not null`,
		project, consumer, int64(streamSeq), storedAt, wakeStreamID).Scan(&held)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("read the hold of %s's message %d: %w", consumer, streamSeq, err)
	}
	if held != nil {
		if err := LockHeldReview(ctx, tx, *held, project); err != nil {
			return false, err
		}
	}
	tag, err := tx.Exec(ctx, `delete from intake_failures
		where project = $1 and consumer = $2 and stream_seq = $3 and stored_at = $4
			and wake_stream_id = $5 and given_up_at is null`,
		project, consumer, int64(streamSeq), storedAt, wakeStreamID)
	if err != nil {
		return false, fmt.Errorf("clear the open failure of %s's message %d: %w", consumer, streamSeq, err)
	}
	return tag.RowsAffected() > 0, nil
}

// A wake on another verified stream cannot reach the active reader, regardless of its sequence.
// On the same stream the floor applies; an active-generation row already accounts for that
// exact stored message. The write repeats this predicate after the second list.
const sweepableIntakeFailure = `(
		(failed.wake_stream_id = $4 and failed.wake_record_generation = $5 and failed.stream_seq <= $3)
		or ($5 > 0 and failed.wake_stream_id <> '' and failed.wake_stream_id <> $4)
		or ($5 > 0 and failed.wake_stream_id = $4 and failed.wake_record_generation < $5
			and failed.stream_seq <= $3 and not exists (
				select 1 from intake_failures as active
				where active.project = failed.project and active.consumer = failed.consumer
					and active.wake_stream_id = $4 and active.wake_record_generation = $5
					and active.stream_seq = failed.stream_seq and active.stored_at = failed.stored_at
			))
	)`

// ListPassedFailures returns open failures the consumer's active reader cannot deliver again.
func (s *Postgres) ListPassedFailures(ctx context.Context, tx pgx.Tx, project, consumer string, throughSeq uint64, wake WakeFailureKey) ([]OpenFailure, error) {
	rows, err := tx.Query(ctx, `select id, stream_seq from intake_failures as failed
		where project = $1 and consumer = $2 and given_up_at is null and `+sweepableIntakeFailure+`
		order by stream_seq, stored_at, id`, project, consumer, throughSeqArg(throughSeq), wake.StreamID, wake.Generation)
	if err != nil {
		return nil, fmt.Errorf("list the open failures of %s through %d: %w", consumer, throughSeq, err)
	}
	failures, err := pgx.CollectRows(rows, scanOpenFailure)
	if err != nil {
		return nil, fmt.Errorf("list the open failures of %s through %d: %w", consumer, throughSeq, err)
	}
	return failures, nil
}

// ListRemadeFailures identifies messages whose successful redelivery must clear an open failure.
// Unlike the sweep, it includes earlier generations: the same stored wake can be delivered again
// by a replacement consumer. It does not include other streams.
func (s *Postgres) ListRemadeFailures(ctx context.Context, tx pgx.Tx, project, consumer, wakeStreamID string) ([]OpenFailure, error) {
	rows, err := tx.Query(ctx, `select id, stream_seq from intake_failures
		where project = $1 and consumer = $2 and wake_stream_id = $3 and given_up_at is null`,
		project, consumer, wakeStreamID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanOpenFailure)
}

func scanOpenFailure(row pgx.CollectableRow) (OpenFailure, error) {
	var failure OpenFailure
	var seq int64
	err := row.Scan(&failure.ID, &seq)
	failure.StreamSeq = uint64(seq)
	return failure, err
}

// SweepPassedFailures gives up, at now, each of project's open failures among ids that no
// statement wrote since listedAt, the sweep's previous pass, which listed them at or below the
// consumer's ack floor too: the reason is GiveUpConsumerMovedPast and the error
// ConsumerMovedPastError, and each is counted in a notice as a give-up is. A failure written since
// is one a delivery reached, which the next pass lists again or finds gone. It answers the records
// it gave up, in stream order.
func (s *Postgres) SweepPassedFailures(ctx context.Context, tx pgx.Tx, project string, ids []int64, throughSeq uint64, wake WakeFailureKey, listedAt, now time.Time) ([]IntakeFailure, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `update intake_failures as failed
		set given_up_at = $6, give_up_reason = $7, last_error = $8, updated_at = $6
		where project = $1 and id = any($2) and given_up_at is null and updated_at < $9
			and `+sweepableIntakeFailure+`
		returning `+intakeGiveUpColumns, project, ids, throughSeqArg(throughSeq), wake.StreamID, wake.Generation,
		now, string(GiveUpConsumerMovedPast), ConsumerMovedPastError, listedAt)
	if err != nil {
		return nil, fmt.Errorf("give up %s's open failures its consumers moved past: %w", project, err)
	}
	given, err := pgx.CollectRows(rows, intakeFailureRow)
	if err != nil {
		return nil, fmt.Errorf("give up %s's open failures its consumers moved past: %w", project, err)
	}
	slices.SortFunc(given, inStreamOrder)
	if err := s.countGiveUps(ctx, tx, project, given, now); err != nil {
		return nil, err
	}
	return given, nil
}

// inStreamOrder orders records by consumer, stream sequence and stored time, then id.
func inStreamOrder(a, b IntakeFailure) int {
	return cmp.Or(cmp.Compare(a.Consumer, b.Consumer), cmp.Compare(a.StreamSeq, b.StreamSeq), a.StoredAt.Compare(b.StoredAt), cmp.Compare(a.ID, b.ID))
}

// OpenIntakeGiveUps is what the state shows of project's open give-ups: each consumer's count and
// highest stream sequence, by consumer, and the newest of them, at most newest, latest given up
// first. The records are read without their headers and payload, which the state does not show.
func (s *Postgres) OpenIntakeGiveUps(ctx context.Context, tx pgx.Tx, project string, newest int) (IntakeGiveUps, error) {
	rows, err := tx.Query(ctx, `select consumer, count(*), max(stream_seq) from intake_failures
		where project = $1 and `+openGiveUp+`
		group by consumer order by consumer`, project)
	if err != nil {
		return IntakeGiveUps{}, fmt.Errorf("count %s's open give-ups: %w", project, err)
	}
	consumers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (IntakeGiveUpCount, error) {
		var count IntakeGiveUpCount
		var seq int64
		err := row.Scan(&count.Consumer, &count.Open, &seq)
		count.NewestSeq = uint64(seq)
		return count, err
	})
	if err != nil {
		return IntakeGiveUps{}, fmt.Errorf("count %s's open give-ups: %w", project, err)
	}
	rows, err = tx.Query(ctx, `select `+intakeGiveUpColumns+` from intake_failures
		where project = $1 and `+openGiveUp+`
		order by given_up_at desc, id desc limit $2`, project, max(newest, 0))
	if err != nil {
		return IntakeGiveUps{}, fmt.Errorf("list %s's newest open give-ups: %w", project, err)
	}
	listed, err := pgx.CollectRows(rows, intakeFailureRow)
	if err != nil {
		return IntakeGiveUps{}, fmt.Errorf("list %s's newest open give-ups: %w", project, err)
	}
	return IntakeGiveUps{Consumers: consumers, Newest: listed}, nil
}

// IntakeRecords is every row of intake_failures, of every project, in id order, each read whole
// by scanIntakeFailure: the open failures and the records given up alike. The daemon never reads
// the table whole; a test that holds the table to what the intake wrote reads it here, so the
// record's columns and their scan are written once.
func (s *Postgres) IntakeRecords(ctx context.Context, tx pgx.Tx) ([]IntakeFailure, error) {
	rows, err := tx.Query(ctx, `select `+intakeFailureColumns+` from intake_failures order by id`)
	if err != nil {
		return nil, fmt.Errorf("read the intake's records: %w", err)
	}
	records, err := pgx.CollectRows(rows, intakeFailureRow)
	if err != nil {
		return nil, fmt.Errorf("read the intake's records: %w", err)
	}
	return records, nil
}

// giveUpForUpdate is project's give-up id, locked for the rest of the transaction, and
// ErrIntakeGiveUpNotFound where project has none of that id: no record, or an open failure. It
// reads the record without its headers and payload, which neither caller reads.
func giveUpForUpdate(ctx context.Context, tx pgx.Tx, project string, id int64) (IntakeFailure, error) {
	failure, err := scanIntakeFailure(tx.QueryRow(ctx, `select `+intakeGiveUpColumns+` from intake_failures
		where id = $1 and project = $2 for update`, id, project))
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !failure.GivenUp() {
		return IntakeFailure{}, ErrIntakeGiveUpNotFound
	}
	if err != nil {
		return IntakeFailure{}, fmt.Errorf("read give-up %d: %w", id, err)
	}
	return failure, nil
}

// closedError is the refusal of failure, which is closed.
func closedError(failure IntakeFailure) error {
	return &IntakeGiveUpClosedError{ID: failure.ID, How: failure.ClosedHow, At: failure.ClosedAt}
}

// claimHolds says whether a replay's claim of failure holds at the moment live: one made at or
// after it.
func claimHolds(failure IntakeFailure, live time.Time) bool {
	return !failure.ReplayClaimedAt.IsZero() && !failure.ReplayClaimedAt.Before(live)
}

// ClaimIntakeReplay claims for a replay, at now, the give-ups of project selector names, and
// commits with the caller's transaction, so the replay runs each outside it. A claim made less
// than staleAfter before now holds its record (the intake passes its HandlerLimit, the longest a
// replay of one record runs); an older one is stale and is taken again. One id takes its record
// when it is open or discarded, and refuses one a replay closed (IntakeGiveUpClosedError), one a
// claim holds (ErrIntakeGiveUpBeingReplayed) and an id of no give-up of project
// (ErrIntakeGiveUpNotFound). The bulk form takes the consumer's open records at or below its
// stream sequence that no claim holds, in stream order, at most batch, and leaves discarded ones.
func (s *Postgres) ClaimIntakeReplay(ctx context.Context, tx pgx.Tx, project string, selector IntakeSelector, batch int, staleAfter time.Duration, now time.Time) (IntakeReplayClaim, error) {
	if err := selector.Validate(); err != nil {
		return IntakeReplayClaim{}, err
	}
	if batch < 1 || staleAfter <= 0 {
		return IntakeReplayClaim{}, fmt.Errorf("claim a replay: a batch of %d and a claim that holds %s take nothing", batch, staleAfter)
	}
	live := now.Add(-staleAfter)
	if selector.ID > 0 {
		failure, err := giveUpForUpdate(ctx, tx, project, selector.ID)
		if err != nil {
			return IntakeReplayClaim{}, err
		}
		if !failure.ClosedAt.IsZero() && failure.ClosedHow != IntakeDiscarded {
			return IntakeReplayClaim{}, closedError(failure)
		}
		if claimHolds(failure, live) {
			return IntakeReplayClaim{}, ErrIntakeGiveUpBeingReplayed
		}
		claimed, err := scanIntakeFailure(tx.QueryRow(ctx, `update intake_failures set replay_claimed_at = $2, updated_at = $2
			where id = $1 returning `+intakeFailureColumns, failure.ID, now))
		if err != nil {
			return IntakeReplayClaim{}, fmt.Errorf("claim give-up %d for a replay: %w", failure.ID, err)
		}
		return IntakeReplayClaim{Records: []IntakeFailure{claimed}}, nil
	}
	// The rows another transaction is claiming are skipped rather than waited on: that claim holds
	// them once it commits, and this one counts them among the records it did not take.
	rows, err := tx.Query(ctx, `update intake_failures set replay_claimed_at = $6, updated_at = $6
		where id in (select id from intake_failures
			where project = $1 and consumer = $2 and stream_seq <= $3 and `+openGiveUp+`
			and (replay_claimed_at is null or replay_claimed_at < $4)
			order by stream_seq, stored_at, id limit $5
			for update skip locked)
		returning `+intakeFailureColumns, project, selector.Consumer, throughSeqArg(selector.ThroughSeq), live, batch, now)
	if err != nil {
		return IntakeReplayClaim{}, fmt.Errorf("claim %s's give-ups through %d for a replay: %w", selector.Consumer, selector.ThroughSeq, err)
	}
	claimed, err := pgx.CollectRows(rows, intakeFailureRow)
	if err != nil {
		return IntakeReplayClaim{}, fmt.Errorf("claim %s's give-ups through %d for a replay: %w", selector.Consumer, selector.ThroughSeq, err)
	}
	slices.SortFunc(claimed, inStreamOrder)
	var open int
	if err := tx.QueryRow(ctx, `select count(*) from intake_failures
		where project = $1 and consumer = $2 and stream_seq <= $3 and `+openGiveUp,
		project, selector.Consumer, throughSeqArg(selector.ThroughSeq)).Scan(&open); err != nil {
		return IntakeReplayClaim{}, fmt.Errorf("count %s's give-ups through %d: %w", selector.Consumer, selector.ThroughSeq, err)
	}
	return IntakeReplayClaim{Records: claimed, Unclaimed: open - len(claimed)}, nil
}

// CloseIntakeGiveUp closes project's give-up id as a replay ended it, how being applied, already
// applied or no fact, by the caller by, at now, and gives back its claim. A discarded record is
// closed again and keeps its discard. It answers false, with nothing written, where project has no
// such record open or discarded.
func (s *Postgres) CloseIntakeGiveUp(ctx context.Context, tx pgx.Tx, project string, id int64, how IntakeClosedHow, by string, now time.Time) (bool, error) {
	switch how {
	case IntakeApplied, IntakeAlreadyApplied, IntakeNoFact:
	default:
		return false, fmt.Errorf("close give-up %d: %q is no close a replay makes", id, how)
	}
	var closed bool
	err := tx.QueryRow(ctx, `with closed as (
		update intake_failures
		set closed_at = $4, closed_how = $3, closed_by = $5, replay_claimed_at = null, updated_at = $4
		where id = $1 and project = $2 and `+replayClosable+`
		returning consumer, stream_seq, stored_at, wake_stream_id
	), cleared_wake_failures as (
		delete from intake_failures as failed using closed
		where failed.project = $2 and failed.consumer = closed.consumer
			and failed.wake_stream_id = closed.wake_stream_id and closed.wake_stream_id <> ''
			and failed.stream_seq = closed.stream_seq and failed.stored_at = closed.stored_at
			and failed.given_up_at is null
	)
	select exists (select 1 from closed)`, id, project, string(how), now, by).Scan(&closed)
	if err != nil {
		return false, fmt.Errorf("close give-up %d as %s: %w", id, how, err)
	}
	return closed, nil
}

// FailIntakeReplay keeps lastError, the error of a replay of project's give-up id that failed, as
// storetext.FarSideError keeps it, and gives back its claim; the record stays open or discarded,
// as it stood. It answers false, with nothing written, where project has no such record open or
// discarded.
func (s *Postgres) FailIntakeReplay(ctx context.Context, tx pgx.Tx, project string, id int64, lastError string, now time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update intake_failures set last_error = $3, replay_claimed_at = null, updated_at = $4
		where id = $1 and project = $2 and `+replayClosable,
		id, project, storetext.FarSideError(lastError), now)
	if err != nil {
		return false, fmt.Errorf("keep the failed replay of give-up %d: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}

// DiscardIntakeGiveUps closes, as discarded by the caller by at now for reason, the open give-ups
// of project selector names that no replay's claim holds (staleAfter as ClaimIntakeReplay takes
// it), keeping the discard's time, caller and reason beside the close, and answers their ids in
// stream order. The reason is taken as the store keeps text (storetext.Text), and one that is
// empty is refused before any statement. One id refuses a closed record, discarded or replayed
// (IntakeGiveUpClosedError), one a claim holds (ErrIntakeGiveUpBeingReplayed) and an id of no
// give-up of project (ErrIntakeGiveUpNotFound); the bulk form passes over a claimed record.
func (s *Postgres) DiscardIntakeGiveUps(ctx context.Context, tx pgx.Tx, project string, selector IntakeSelector, by, reason string, staleAfter time.Duration, now time.Time) ([]int64, error) {
	if err := selector.Validate(); err != nil {
		return nil, err
	}
	if reason = storetext.Text(reason); reason == "" {
		return nil, errors.New("a discard names its reason")
	}
	live := now.Add(-staleAfter)
	const discard = `update intake_failures set closed_at = $3, closed_how = '` + string(IntakeDiscarded) + `', closed_by = $4,
		discarded_at = $3, discarded_by = $4, discard_reason = $5, replay_claimed_at = null, updated_at = $3`
	if selector.ID > 0 {
		failure, err := giveUpForUpdate(ctx, tx, project, selector.ID)
		if err != nil {
			return nil, err
		}
		if !failure.ClosedAt.IsZero() {
			return nil, closedError(failure)
		}
		if claimHolds(failure, live) {
			return nil, ErrIntakeGiveUpBeingReplayed
		}
		if _, err := tx.Exec(ctx, discard+` where id = $1 and project = $2`, failure.ID, project, now, by, reason); err != nil {
			return nil, fmt.Errorf("discard give-up %d: %w", failure.ID, err)
		}
		return []int64{failure.ID}, nil
	}
	rows, err := tx.Query(ctx, discard+`
		where project = $1 and consumer = $2 and stream_seq <= $6 and `+openGiveUp+`
		and (replay_claimed_at is null or replay_claimed_at < $7)
		returning id, stream_seq, stored_at`, project, selector.Consumer, now, by, reason, throughSeqArg(selector.ThroughSeq), live)
	if err != nil {
		return nil, fmt.Errorf("discard %s's give-ups through %d: %w", selector.Consumer, selector.ThroughSeq, err)
	}
	discarded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (IntakeFailure, error) {
		var failure IntakeFailure
		var seq int64
		err := row.Scan(&failure.ID, &seq, &failure.StoredAt)
		failure.StreamSeq = uint64(seq)
		return failure, err
	})
	if err != nil {
		return nil, fmt.Errorf("discard %s's give-ups through %d: %w", selector.Consumer, selector.ThroughSeq, err)
	}
	slices.SortFunc(discarded, inStreamOrder)
	ids := make([]int64, len(discarded))
	for i, failure := range discarded {
		ids[i] = failure.ID
	}
	return ids, nil
}
