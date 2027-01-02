package record

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
=======
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
const giveUpNoticeDelay = time.Minute

const giveUpNoticeNames = 20

=======
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
const ConsumerMovedPastError = "the consumer moved past it without delivering it again"

type IntakeGiveUpReason string

const (
	GiveUpBound             IntakeGiveUpReason = "bound"
	GiveUpDidNotEnd         IntakeGiveUpReason = "did not end"
	GiveUpRetention         IntakeGiveUpReason = "retention"
	GiveUpUndecodable       IntakeGiveUpReason = "undecodable"
	GiveUpConsumerMovedPast IntakeGiveUpReason = "consumer moved past"
	GiveUpGone              IntakeGiveUpReason = "gone"
)

type IntakeClosedHow string

const (
	IntakeApplied        IntakeClosedHow = "applied"
	IntakeAlreadyApplied IntakeClosedHow = "already applied"
	IntakeNoFact         IntakeClosedHow = "no fact"
	IntakeDiscarded      IntakeClosedHow = "discarded"
)

type IntakeMessage struct {
	Project     string
	Consumer    string
	Subject     string
	StreamSeq   uint64
	StoredAt    time.Time
	Headers     []byte
	Payload     []byte
	EventSource string
	EventID     string
}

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
	// Dropped says the give-up kept no record: no Legion issue owns its event.
	Dropped bool
}

func (f IntakeFailure) GivenUp() bool { return !f.GivenUpAt.IsZero() }

func (f IntakeFailure) OnRecord() bool { return f.ID != 0 }

type OpenFailure struct {
	ID        int64
	StreamSeq uint64
}

type IntakeGiveUpCount struct {
	Consumer  string
	Open      int
	NewestSeq uint64
}

type IntakeGiveUps struct {
	Consumers []IntakeGiveUpCount
	Newest    []IntakeFailure
}

type IntakeSelector struct {
	ID         int64
	Consumer   string
	ThroughSeq uint64
}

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

func throughSeqArg(seq uint64) int64 {
	return int64(min(seq, math.MaxInt64))
}

type IntakeReplayClaim struct {
	Records   []IntakeFailure
	Unclaimed int
}

var ErrIntakeGiveUpNotFound = errors.New("no give-up of this project has that id")

var ErrIntakeGiveUpBeingReplayed = errors.New("a replay running now holds that give-up")

type IntakeGiveUpClosedError struct {
	ID  int64
	How IntakeClosedHow
	At  time.Time
}

func (e *IntakeGiveUpClosedError) Error() string {
	return fmt.Sprintf("give-up %d is closed: %s at %s", e.ID, e.How, e.At.UTC().Format(time.RFC3339))
}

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

const (
	intakeFailureKey  = `id, project, consumer, subject, stream_seq, stored_at, `
	intakeFailureRest = `, coalesce(event_source, ''), coalesce(event_id, ''), first_failed_at, updated_at, deliveries,
	ended_delivery, last_error, given_up_at, coalesce(give_up_reason, ''), coalesce(notice_id, 0), replay_claimed_at, closed_at,
	coalesce(closed_how, ''), coalesce(closed_by, ''), discarded_at, coalesce(discarded_by, ''), coalesce(discard_reason, '')`
	intakeFailureColumns = intakeFailureKey + `headers, payload` + intakeFailureRest
	intakeGiveUpColumns  = intakeFailureKey + `null::bytea, null::bytea` + intakeFailureRest
)

const (
	openGiveUp     = `given_up_at is not null and closed_at is null`
	replayClosable = `given_up_at is not null and (closed_at is null or closed_how = '` + string(IntakeDiscarded) + `')`
	discardGiveUp  = `update intake_failures set closed_at = $3, closed_how = '` + string(IntakeDiscarded) + `', closed_by = $4,
		discarded_at = $3, discarded_by = $4, discard_reason = $5, replay_claimed_at = null, updated_at = $3`
)

func scanIntakeFailure(row scanner) (IntakeFailure, error) {
	var f IntakeFailure
	var subject []byte
	var seq int64
	var givenUp, claimed, closed, discarded *time.Time
	var reason, how string
	if err := row.Scan(&f.ID, &f.Project, &f.Consumer, &subject, &seq, &f.StoredAt, &f.Headers, &f.Payload, &f.EventSource,
		&f.EventID, &f.FirstFailedAt, &f.UpdatedAt, &f.Deliveries, &f.EndedDelivery, &f.LastError, &givenUp, &reason, &f.NoticeID,
		&claimed, &closed, &how, &f.ClosedBy, &discarded, &f.DiscardedBy, &f.DiscardReason); err != nil {
		return IntakeFailure{}, err
	}
	f.Subject, f.StreamSeq = string(subject), uint64(seq)
	f.StoredAt, f.FirstFailedAt, f.UpdatedAt = f.StoredAt.UTC(), f.FirstFailedAt.UTC(), f.UpdatedAt.UTC()
	f.GivenUpAt, f.ReplayClaimedAt, f.ClosedAt, f.DiscardedAt = utcOrZero(givenUp), utcOrZero(claimed), utcOrZero(closed), utcOrZero(discarded)
	f.GiveUpReason, f.ClosedHow = IntakeGiveUpReason(reason), IntakeClosedHow(how)
	return f, nil
}

func intakeFailureRow(row pgx.CollectableRow) (IntakeFailure, error) {
	return scanIntakeFailure(row)
}

func utcOrZero(at *time.Time) time.Time {
	if at == nil {
		return time.Time{}
	}
	return at.UTC()
}

func messageArgs(message IntakeMessage) []any {
	payload := message.Payload
	if payload == nil {
		payload = []byte{}
	}
	return []any{message.Project, message.Consumer, []byte(message.Subject), int64(message.StreamSeq),
		message.StoredAt.Truncate(time.Microsecond), message.Headers, payload}
}

func noteIntakeFailure(ctx context.Context, tx pgx.Tx, message IntakeMessage, statement string, args ...any) (IntakeFailure, error) {
	failure, err := scanIntakeFailure(tx.QueryRow(ctx, statement, args...))
	if !errors.Is(err, pgx.ErrNoRows) {
		if err != nil {
			return IntakeFailure{}, fmt.Errorf("note the failure of %s's message %d: %w", message.Consumer, message.StreamSeq, err)
		}
		return failure, nil
	}
	failure, err = scanIntakeFailure(tx.QueryRow(ctx, `select `+intakeGiveUpColumns+` from intake_failures
		where project = $1 and consumer = $2 and stream_seq = $3 and stored_at = $4`,
		message.Project, message.Consumer, int64(message.StreamSeq), message.StoredAt.Truncate(time.Microsecond)))
	if errors.Is(err, pgx.ErrNoRows) {
		return IntakeFailure{}, fmt.Errorf("note the failure of %s's message %d: another project's record holds its key", message.Consumer, message.StreamSeq)
	}
	if err != nil {
		return IntakeFailure{}, fmt.Errorf("read the record of %s's message %d: %w", message.Consumer, message.StreamSeq, err)
	}
	return failure, nil
}

func (s *Postgres) NoteRedelivery(ctx context.Context, tx pgx.Tx, message IntakeMessage, delivered int, now time.Time) (IntakeFailure, error) {
	return noteIntakeFailure(ctx, tx, message, `insert into intake_failures (project, consumer, subject, stream_seq, stored_at,
		headers, payload, event_source, event_id, first_failed_at, updated_at, deliveries)
		values ($1, $2, $3, $4, $5, $6, $7, nullif($8, ''), nullif($9, ''), $10, $10, $11)
		on conflict (consumer, stream_seq, stored_at) do update set updated_at = excluded.updated_at, deliveries = excluded.deliveries
		where intake_failures.project = excluded.project and intake_failures.given_up_at is null
		returning `+intakeGiveUpColumns, append(messageArgs(message), storetext.Text(message.EventSource), storetext.Text(message.EventID),
		now, delivered)...)
}

func (s *Postgres) NoteFailure(ctx context.Context, tx pgx.Tx, message IntakeMessage, delivered int, lastError string, now time.Time) (IntakeFailure, error) {
	return noteIntakeFailure(ctx, tx, message, `insert into intake_failures (project, consumer, subject, stream_seq, stored_at,
		headers, payload, event_source, event_id, first_failed_at, updated_at, deliveries, ended_delivery, last_error)
		values ($1, $2, $3, $4, $5, $6, $7, nullif($8, ''), nullif($9, ''), $10, $10, $11, $11, $12)
		on conflict (consumer, stream_seq, stored_at) do update set updated_at = excluded.updated_at,
			deliveries = excluded.deliveries, ended_delivery = excluded.ended_delivery, last_error = excluded.last_error
		where intake_failures.project = excluded.project and intake_failures.given_up_at is null
		returning `+intakeGiveUpColumns, append(messageArgs(message), storetext.Text(message.EventSource), storetext.Text(message.EventID),
		now, delivered, storetext.FarSideError(lastError))...)
}

// NoteOpenFailure notes a later failure of a message whose failure is on record. Where no record of
// it stands, it writes nothing and answers the zero IntakeFailure: a second delivery of the message
// can have ended and deleted the record.
func (s *Postgres) NoteOpenFailure(ctx context.Context, tx pgx.Tx, message IntakeMessage, delivered int, lastError string, now time.Time) (IntakeFailure, error) {
	var id int64
	err := tx.QueryRow(ctx, `select id from intake_failures
		where project = $1 and consumer = $2 and stream_seq = $3 and stored_at = $4 for update`,
		message.Project, message.Consumer, int64(message.StreamSeq), message.StoredAt.Truncate(time.Microsecond)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return IntakeFailure{}, nil
	}
	if err != nil {
		return IntakeFailure{}, fmt.Errorf("lock the record of %s's message %d: %w", message.Consumer, message.StreamSeq, err)
	}
	return s.NoteFailure(ctx, tx, message, delivered, lastError, now)
}

func LockHeldReview(ctx context.Context, tx pgx.Tx, reviewID int64, project string) error {
	if _, err := tx.Exec(ctx, `select 1 from kept_pull_request_facts where id = $1 and project = $2 and kind = 'review' for key share`,
		reviewID, project); err != nil {
		return fmt.Errorf("lock the kept review %d holding a recorder: %w", reviewID, err)
	}
	return nil
}

func SetIntakeHeldReview(ctx context.Context, tx pgx.Tx, failureID, reviewID int64, project string) error {
	_, err := tx.Exec(ctx, `update intake_failures set held_review_id =
		(select id from kept_pull_request_facts where id = $2 and project = $3 and kind = 'review')
		where id = $1 and project = $3 and given_up_at is null`, failureID, reviewID, project)
	if err != nil {
		return fmt.Errorf("mark intake failure %d held by review %d: %w", failureID, reviewID, err)
	}
	return nil
}

func IntakeHeldReviewWithinBound(ctx context.Context, tx pgx.Tx, failureID int64, before time.Time) (bool, error) {
	var held bool
	err := tx.QueryRow(ctx, `select exists (select 1 from intake_failures f join kept_pull_request_facts k
		on k.id = f.held_review_id where f.id = $1 and k.kept_at > $2)`, failureID, before).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("read the kept review holding intake failure %d: %w", failureID, err)
	}
	return held, nil
}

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
	return failure, true, nil
}

func (s *Postgres) RecordUndecodable(ctx context.Context, tx pgx.Tx, message IntakeMessage, delivered int, decodeError string, now time.Time) (IntakeFailure, bool, error) {
	failure, err := scanIntakeFailure(tx.QueryRow(ctx, `insert into intake_failures (project, consumer, subject, stream_seq, stored_at,
		headers, payload, first_failed_at, updated_at, deliveries, ended_delivery, last_error, given_up_at, give_up_reason)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $8, $9, $9, $10, $8, $11)
		on conflict (consumer, stream_seq, stored_at) do update set given_up_at = excluded.given_up_at,
			give_up_reason = excluded.give_up_reason, last_error = excluded.last_error, deliveries = excluded.deliveries,
			ended_delivery = excluded.ended_delivery, updated_at = excluded.updated_at
		where intake_failures.project = excluded.project and intake_failures.given_up_at is null
		returning `+intakeGiveUpColumns,
		append(messageArgs(message), now, delivered, storetext.FarSideError(decodeError), string(GiveUpUndecodable))...))
	if errors.Is(err, pgx.ErrNoRows) {
		return IntakeFailure{}, false, nil
	}
	if err != nil {
		return IntakeFailure{}, false, fmt.Errorf("record %s's undecodable message %d: %w", message.Consumer, message.StreamSeq, err)
	}
	return failure, true, nil
}

func (s *Postgres) GiveUpGoneKeptReview(ctx context.Context, tx pgx.Tx, id int64, lastError string, now time.Time) (IntakeFailure, bool, error) {
	failure, err := scanIntakeFailure(tx.QueryRow(ctx, `insert into intake_failures (project, consumer, subject, stream_seq, stream_created,
		stored_at, headers, payload, event_source, event_id, first_failed_at, updated_at, deliveries, ended_delivery, last_error,
		given_up_at, give_up_reason)
		select project, consumer, subject, stream_seq, stream_created, stored_at, headers, payload, source, event_id, $2, $2, 1, 0, $3, $2, $4
		from kept_pull_request_facts where id = $1 and kind = 'review'
		on conflict (consumer, stream_seq, stored_at) do update set given_up_at = excluded.given_up_at,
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
	return failure, true, nil
}

func ReadIntakeFailurePayload(ctx context.Context, tx pgx.Tx, failure IntakeFailure) ([]byte, error) {
	var payload []byte
	if err := tx.QueryRow(ctx, `select payload from intake_failures where project = $1 and id = $2`,
		failure.Project, failure.ID).Scan(&payload); err != nil {
		return nil, fmt.Errorf("read the payload of intake failure %d: %w", failure.ID, err)
	}
	return payload, nil
}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
// GiveUpIssue is the issue of project that the given-up message's subject is an event of. Only a
// Dispatch issue event names one.
func GiveUpIssue(project, subject string) (string, bool) {
	if private, found := strings.CutPrefix(subject, "private."); found {
		owner, plain, _ := strings.Cut(private, ".")
		if owner != project {
			return "", false
		}
		subject = plain
	}
	key, _, ok := subjectforms.IssueEventKey(subject)
	return key, ok && claim.KeyOfProject(project, key)
}

// countGiveUps tells the architect of a Legion issue of each give-up of that issue's event. A
// give-up of an event of an issue no Legion tree records is deleted: no Legion issue owns it, so the
// give-up log line is all that is kept of it. A give-up of any other event keeps its record for an
// operator.
func (s *Postgres) countGiveUps(ctx context.Context, tx pgx.Tx, project string, failures []IntakeFailure, now time.Time) error {
	for i := range failures {
		failure := &failures[i]
		key, ok := GiveUpIssue(project, failure.Subject)
		if !ok {
			continue
		}
		issue, err := s.Issue(ctx, tx, key)
		if err != nil {
			return fmt.Errorf("read the issue of intake record %d: %w", failure.ID, err)
		}
		if issue == nil {
			if _, err := tx.Exec(ctx, `delete from intake_failures where id = $1`, failure.ID); err != nil {
				return fmt.Errorf("delete the give-up %d of an event no Legion issue owns: %w", failure.ID, err)
			}
			failure.Dropped = true
			continue
		}
		notice, err := s.tellGiveUp(ctx, tx, key, failure.ID, now)
		if err != nil {
			return err
		}
		failure.NoticeID = notice
=======
func DropSweptIntakeFailure(ctx context.Context, tx pgx.Tx, failure IntakeFailure) error {
	if _, err := tx.Exec(ctx, `delete from intake_failures where project = $1 and id = $2 and give_up_reason = $3`,
		failure.Project, failure.ID, string(GiveUpConsumerMovedPast)); err != nil {
		return fmt.Errorf("delete the unowned intake failure %d: %w", failure.ID, err)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	}
	return nil
}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
// tellGiveUp names the give-up record in the notice not yet attempted that tells issue's architect of
// give-ups, opened if there is none, and writes every give-up the notice names into its words. The
// records name their notice, which sets these notices apart from the issue's other message-refused
// notices.
func (s *Postgres) tellGiveUp(ctx context.Context, tx pgx.Tx, issue string, record int64, now time.Time) (int64, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return 0, err
	}
	if err := pg.TakeLock(ctx, tx, pg.KeyIntakeGiveUpNotice, issue); err != nil {
		return 0, fmt.Errorf("lock %s's give-up notice: %w", issue, err)
	}
	var notice int64
	err := tx.QueryRow(ctx, `select id from outbox
		where kind = '`+string(OutboxKindNotice)+`' and issue = $1 and payload->>'kind' = $2 and lease_until is null and attempts = 0
			and exists (select 1 from intake_failures told where told.notice_id = outbox.id)
		order by id limit 1 for update`, issue, string(MessageRefusedNotice)).Scan(&notice)
	if errors.Is(err, pgx.ErrNoRows) {
		opened, openErr := NewOutboxRow(issue, giveUpsNotice(issue, 1, nil), now.Add(giveUpNoticeDelay))
		if openErr != nil {
			return 0, fmt.Errorf("open %s's give-up notice: %w", issue, openErr)
		}
		notice, err = s.EnqueueID(ctx, tx, opened)
	}
	if err != nil {
		return 0, fmt.Errorf("find %s's give-up notice: %w", issue, err)
	}
	if _, err := tx.Exec(ctx, `update intake_failures set notice_id = $2 where id = $1`, record, notice); err != nil {
		return 0, fmt.Errorf("keep notice %d on intake record %d: %w", notice, record, err)
	}
	rows, err := tx.Query(ctx, `select id, consumer, subject, count(*) over () from intake_failures
		where notice_id = $1 order by id limit $2`, notice, giveUpNoticeNames)
	if err != nil {
		return 0, fmt.Errorf("read the give-ups told in notice %d: %w", notice, err)
	}
	var named []namedGiveUp
	count := 0
	for rows.Next() {
		var giveUp namedGiveUp
		var subject []byte
		if err := rows.Scan(&giveUp.id, &giveUp.consumer, &subject, &count); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read the give-ups told in notice %d: %w", notice, err)
		}
		giveUp.subject = storetext.Text(string(subject))
		named = append(named, giveUp)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("read the give-ups told in notice %d: %w", notice, err)
	}
	told, err := NewOutboxRow(issue, giveUpsNotice(issue, count, named), now)
	if err != nil {
		return 0, fmt.Errorf("tell the give-ups of notice %d: %w", notice, err)
	}
	if _, err := tx.Exec(ctx, `update outbox set payload = $2 where id = $1`, notice, string(told.Payload)); err != nil {
		return 0, fmt.Errorf("tell the give-ups of notice %d: %w", notice, err)
	}
	return notice, nil
}

type namedGiveUp struct {
	id       int64
	consumer string
	subject  string
}

func giveUpsNotice(issue string, count int, named []namedGiveUp) Notice {
	events := "an event"
	if count != 1 {
		events = fmt.Sprintf("%d events", count)
	}
	names := make([]string, len(named))
	for i, giveUp := range named {
		names[i] = fmt.Sprintf("%d (consumer %s, subject %s)", giveUp.id, giveUp.consumer, giveUp.subject)
	}
	list := strings.Join(names, "; ")
	if more := count - len(named); more > 0 && len(named) > 0 {
		list += fmt.Sprintf("; and %d more", more)
	}
	reason := fmt.Sprintf("Legion could not process %s of %s and gave up: it applies no given-up event unless an operator replays it, "+
		"so what Legion holds of %s can be out of date.", events, issue, issue)
	if list != "" {
		reason += " The give-ups, by record: " + list + "."
	}
	reason += " An operator applies one again with `legion intake replay --give-up <id>`, or closes it with " +
		"`legion intake discard --give-up <id> --reason <why>`."
	return Notice{Kind: MessageRefusedNotice, Role: claim.RoleArchitect, Reason: reason}
}

=======
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
func (s *Postgres) ClearIntakeFailure(ctx context.Context, tx pgx.Tx, project, consumer string, streamSeq uint64, storedAt time.Time) (bool, error) {
	storedAt = storedAt.Truncate(time.Microsecond)
	var held *int64
	err := tx.QueryRow(ctx, `select held_review_id from intake_failures
		where project = $1 and consumer = $2 and stream_seq = $3 and stored_at = $4 and given_up_at is null`,
		project, consumer, int64(streamSeq), storedAt).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the hold of %s's message %d: %w", consumer, streamSeq, err)
	}
	if held != nil {
		if err := LockHeldReview(ctx, tx, *held, project); err != nil {
			return false, err
		}
	}
	tag, err := tx.Exec(ctx, `delete from intake_failures
		where project = $1 and consumer = $2 and stream_seq = $3 and stored_at = $4 and given_up_at is null`,
		project, consumer, int64(streamSeq), storedAt)
	if err != nil {
		return false, fmt.Errorf("clear the open failure of %s's message %d: %w", consumer, streamSeq, err)
	}
	return tag.RowsAffected() == 1, nil
}

// MoveOpenIntakeFailures keeps pending retry records with the consumer that now
// receives their subjects. Completed give-ups stay under the name that gave up.
// Where that consumer already holds a record of the same message, the old one
// stays open under its own name, so no record is lost. The time a stream stored
// a message tells the message from one that an earlier stream held at the same
// sequence.
func (s *Postgres) MoveOpenIntakeFailures(ctx context.Context, tx pgx.Tx, project, from, to, subjectPattern string) error {
	if _, err := tx.Exec(ctx, `update intake_failures old set consumer = $3
		where old.project = $1 and old.consumer = $2 and old.given_up_at is null and encode(old.subject, 'escape') ~ $4
		and not exists (select from intake_failures held
			where held.consumer = $3 and held.stream_seq = old.stream_seq and held.stored_at = old.stored_at)`,
		project, from, to, subjectPattern); err != nil {
		return fmt.Errorf("move open failures from %s to %s: %w", from, to, err)
	}
	return nil
}

func (s *Postgres) ListPassedFailures(ctx context.Context, tx pgx.Tx, project, consumer string, throughSeq uint64) ([]OpenFailure, error) {
	rows, err := tx.Query(ctx, `select id, stream_seq from intake_failures
		where project = $1 and consumer = $2 and stream_seq <= $3 and given_up_at is null
		order by stream_seq, stored_at, id`, project, consumer, throughSeqArg(throughSeq))
	if err != nil {
		return nil, fmt.Errorf("list the open failures of %s through %d: %w", consumer, throughSeq, err)
	}
	failures, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OpenFailure, error) {
		var failure OpenFailure
		var seq int64
		err := row.Scan(&failure.ID, &seq)
		failure.StreamSeq = uint64(seq)
		return failure, err
	})
	if err != nil {
		return nil, fmt.Errorf("list the open failures of %s through %d: %w", consumer, throughSeq, err)
	}
	return failures, nil
}

func (s *Postgres) SweepPassedFailures(ctx context.Context, tx pgx.Tx, project string, ids []int64, listedAt, now time.Time) ([]IntakeFailure, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `update intake_failures
		set given_up_at = $3, give_up_reason = $4, last_error = $5, updated_at = $3
		where project = $1 and id = any($2) and given_up_at is null and updated_at < $6
		returning `+intakeGiveUpColumns, project, ids, now, string(GiveUpConsumerMovedPast), ConsumerMovedPastError, listedAt)
	if err != nil {
		return nil, fmt.Errorf("give up %s's open failures its consumers moved past: %w", project, err)
	}
	given, err := pgx.CollectRows(rows, intakeFailureRow)
	if err != nil {
		return nil, fmt.Errorf("give up %s's open failures its consumers moved past: %w", project, err)
	}
	slices.SortFunc(given, inStreamOrder)
	return given, nil
}

func inStreamOrder(a, b IntakeFailure) int {
	return cmp.Or(cmp.Compare(a.Consumer, b.Consumer), cmp.Compare(a.StreamSeq, b.StreamSeq), a.StoredAt.Compare(b.StoredAt), cmp.Compare(a.ID, b.ID))
}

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

func (s *Postgres) OpenGiveUpsUnder(ctx context.Context, tx pgx.Tx, project, consumer string, subjectPrefixes []string) ([]IntakeFailure, error) {
	patterns := make([][]byte, len(subjectPrefixes))
	for i, prefix := range subjectPrefixes {
		patterns[i] = []byte(prefix + "%")
	}
	rows, err := tx.Query(ctx, `select `+intakeFailureColumns+` from intake_failures
		where project = $1 and consumer = $2 and `+openGiveUp+` and subject like any($3)
		order by stream_seq, stored_at, id`, project, consumer, patterns)
	if err != nil {
		return nil, fmt.Errorf("list %s's open give-ups of %s under %v: %w", consumer, project, subjectPrefixes, err)
	}
	given, err := pgx.CollectRows(rows, intakeFailureRow)
	if err != nil {
		return nil, fmt.Errorf("list %s's open give-ups of %s under %v: %w", consumer, project, subjectPrefixes, err)
	}
	return given, nil
}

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

func closedError(failure IntakeFailure) error {
	return &IntakeGiveUpClosedError{ID: failure.ID, How: failure.ClosedHow, At: failure.ClosedAt}
}

func claimHolds(failure IntakeFailure, live time.Time) bool {
	return !failure.ReplayClaimedAt.IsZero() && !failure.ReplayClaimedAt.Before(live)
}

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

func (s *Postgres) CloseIntakeGiveUp(ctx context.Context, tx pgx.Tx, project string, id int64, how IntakeClosedHow, by string, now time.Time) (bool, error) {
	switch how {
	case IntakeApplied, IntakeAlreadyApplied, IntakeNoFact:
	default:
		return false, fmt.Errorf("close give-up %d: %q is no close a replay makes", id, how)
	}
	tag, err := tx.Exec(ctx, `update intake_failures
		set closed_at = $4, closed_how = $3, closed_by = $5, replay_claimed_at = null, updated_at = $4
		where id = $1 and project = $2 and `+replayClosable,
		id, project, string(how), now, by)
	if err != nil {
		return false, fmt.Errorf("close give-up %d as %s: %w", id, how, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) FailIntakeReplay(ctx context.Context, tx pgx.Tx, project string, id int64, lastError string, now time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update intake_failures set last_error = $3, replay_claimed_at = null, updated_at = $4
		where id = $1 and project = $2 and `+replayClosable,
		id, project, storetext.FarSideError(lastError), now)
	if err != nil {
		return false, fmt.Errorf("keep the failed replay of give-up %d: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}

// EventEnd reads how an event of project ended: marked as processed, else the id of a give-up that
// holds it and was discarded, 0 for none. A discard writes no processed mark, because a later replay
// of the record would then apply nothing. The caller names the consumers that can hold the event,
// since no index leads to a closed give-up by its event.
func (s *Postgres) EventEnd(ctx context.Context, tx pgx.Tx, project string, consumers []string, source, eventID string) (processed bool, discarded int64, err error) {
	if err := tx.QueryRow(ctx, `select marked, case when marked then 0 else coalesce((select id from intake_failures
			where project = $1 and consumer = any($2) and closed_how = '`+string(IntakeDiscarded)+`' and event_source = $3 and event_id = $4 limit 1), 0) end
		from (select exists (select 1 from processed_events where source = $3 and event_id = $4) as marked) event`,
		project, consumers, source, eventID).Scan(&processed, &discarded); err != nil {
		return false, 0, fmt.Errorf("read whether %s event %s is processed or discarded: %w", source, eventID, err)
	}
	return processed, discarded, nil
}

func (s *Postgres) FollowIntakeDiscard(ctx context.Context, tx pgx.Tx, project string, id, discarded int64, by string, now time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, discardGiveUp+` where id = $1 and project = $2 and `+openGiveUp,
		id, project, now, by, fmt.Sprintf("another copy of this message was discarded with give-up %d", discarded))
	if err != nil {
		return false, fmt.Errorf("close give-up %d as discarded with give-up %d: %w", id, discarded, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) DiscardIntakeGiveUps(ctx context.Context, tx pgx.Tx, project string, selector IntakeSelector, by, reason string, staleAfter time.Duration, now time.Time) ([]int64, error) {
	if err := selector.Validate(); err != nil {
		return nil, err
	}
	if reason = storetext.Text(reason); reason == "" {
		return nil, errors.New("a discard names its reason")
	}
	live := now.Add(-staleAfter)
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
		if _, err := tx.Exec(ctx, discardGiveUp+` where id = $1 and project = $2`, failure.ID, project, now, by, reason); err != nil {
			return nil, fmt.Errorf("discard give-up %d: %w", failure.ID, err)
		}
		return []int64{failure.ID}, nil
	}
	rows, err := tx.Query(ctx, discardGiveUp+`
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
