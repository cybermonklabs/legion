package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// NoticeEndedSource is a logical telling's terminal end, not successful delivery and not one of
// its bounded exception-copy marks. The floor itself lives only in outbox.retry_after_at.
const NoticeEndedSource = "outbox-notice-ended"

var ErrNoticeEnded = errors.New("the logical notice ended without publication")

const noticeLogicalID = `coalesce((payload->>'resend_of')::bigint, id)`

// AnswerClass is what an outbox row knows, from its durable state alone, of the listener's answer
// to its kept first publish (OutboxRow.FirstPublish): its row's first_publish, with the answer key
// its writers keep (Postgres.KeepFirstPublish, Postgres.RetryOutbox, Postgres.EndNotice) and the
// notice_recorded key AcceptRoleNotice keeps. Only an unknown answer lets a row of an ended notice
// send (OutboxSendState.EndStops).
type AnswerClass int

const (
	// AnswerUnsent is a row that keeps no first publish: it has sent nothing.
	AnswerUnsent AnswerClass = iota
	// AnswerUnknown is a row whose kept bytes the listener may have stored with nobody knowing its
	// answer: a send in flight or unanswered ("sending"), a send after an earlier one
	// ("maybe_stored"), a row kept by a build that wrote no answer, or an answer this build does
	// not know. Its kept bytes, sent again, recover the answer while RecoveryWindow lasts.
	AnswerUnknown
	// AnswerNotStored is a row each of whose sends the listener answered before it stored anything
	// (its 429 sender_rate_limited): there is no answer to recover.
	AnswerNotStored
	// AnswerHandled is a row whose own run ended its notice under its lease (Postgres.EndNotice),
	// in the transaction that recorded what that run held of the answer.
	AnswerHandled
	// AnswerRecorded is a row whose role notice the listener's answer owed is recorded
	// (AcceptRoleNotice), whatever its answer key says.
	AnswerRecorded
)

const (
	answerSending     = "sending"
	answerMaybeStored = "maybe_stored"
	answerNotStored   = "not_stored"
	answerHandled     = "handled"
)

var firstPublishAnswerClass = fmt.Sprintf(`case when first_publish is null then %d
	when first_publish ? 'notice_recorded' then %d
	when first_publish->>'answer' = '%s' then %d
	when first_publish->>'answer' = '%s' then %d
	else %d end`, AnswerUnsent, AnswerRecorded, answerNotStored, AnswerNotStored, answerHandled, AnswerHandled, AnswerUnknown)

const firstPublishSentAt = `coalesce((first_publish->>'sent_at')::timestamptz, created_at)`

// RecoveryWindow is how long after a row first sent its kept first publish a send of the same
// bytes still recovers the listener's answer to them: the Envoy stream's duplicate window of 72
// hours (Envoy's contracts.DeliveryDuplicateWindow, in a package of Envoy's internal/ that the
// daemon cannot import), within which the listener names a repeat of the key as the message it
// stored. Past it, the same bytes would be a first delivery.
const RecoveryWindow = 72 * time.Hour

// RecoveryWindowPassed is the end of a row of an ended notice whose answer is unknown and whose
// first send (SentAt) is older than RecoveryWindow: its answer can no longer be recovered, so it
// sends nothing. It is ErrNoticeEnded (errors.Is).
type RecoveryWindowPassed struct {
	SentAt time.Time
}

func (p RecoveryWindowPassed) Error() string {
	return fmt.Sprintf("%s: the answer to its first publish, sent at %s, was not recovered within the stream's duplicate window of %s",
		ErrNoticeEnded, p.SentAt.UTC().Format(time.RFC3339), RecoveryWindow)
}

func (RecoveryWindowPassed) Unwrap() error { return ErrNoticeEnded }

var errNoRecoveryClock = errors.New("a row of an ended notice whose answer is unknown needs the outbox's now to read its recovery window")

// EndStops is whether the logical end s read stops its row from sending at now, the outbox's
// clock: nil where the notice has not ended, and where the row's kept first publish has an unknown
// answer (AnswerUnknown) sent within RecoveryWindow of now, so that its one send after the end,
// those same bytes again, may recover the answer; RecoveryWindowPassed past that window; and
// ErrNoticeEnded for every other row of an ended notice. A zero now cannot read the window, so an
// ended row with an unknown answer is refused with an error that is not ErrNoticeEnded.
func (s OutboxSendState) EndStops(now time.Time) error {
	switch {
	case !s.Ended:
		return nil
	case s.Answer != AnswerUnknown:
		return ErrNoticeEnded
	case now.IsZero():
		return errNoRecoveryClock
	case now.After(s.SentAt.Add(RecoveryWindow)):
		return RecoveryWindowPassed{SentAt: s.SentAt}
	}
	return nil
}

// RecoversAnswer reports whether the row can repeat its kept first publish within the duplicate window.
func (s OutboxSendState) RecoversAnswer(now time.Time) bool {
	return s.Answer == AnswerUnknown && !now.IsZero() && !now.After(s.SentAt.Add(RecoveryWindow))
}

// LockNoticeSend serializes short floor, rehold and finalization transactions by logical key.
// Callers transferring kept claims lock facts and their decision rows first. No caller holds
// this lock over HTTP, a goroutine join or any other external wait.
func LockNoticeSend(ctx context.Context, tx pgx.Tx, id int64) error {
	if err := pg.TakeLock(ctx, tx, pg.KeyOutboxNotice, OutboxKey(id)); err != nil {
		return fmt.Errorf("lock logical notice %s: %w", OutboxKey(id), err)
	}
	return nil
}

// LockKeptClaims takes existing ownership rows in the same stable issue/ref order as
// UnclaimedKept, before any logical-key or outbox-row lock. A copy may then move those claims
// without waiting for an unlocked decision while holding its logical key.
func LockKeptClaims(ctx context.Context, tx pgx.Tx, rows ...int64) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select 1 from parked_decisions where claimed_by = any($1)
		order by issue, ref for update`, rows); err != nil {
		return fmt.Errorf("lock outbox decisions: %w", err)
	}
	if _, err := tx.Exec(ctx, `select 1 from readmitted_approvals where claimed_by = any($1)
		order by issue for update`, rows); err != nil {
		return fmt.Errorf("lock outbox approvals: %w", err)
	}
	return nil
}

// NoticeSendState reads the current maximum floor and terminal marker of a logical Notice.
// A normal successful source may already be gone; its subsequent exception still uses this key.
func NoticeSendState(ctx context.Context, tx pgx.Tx, id int64) (OutboxSendState, error) {
	var state OutboxSendState
	if err := treelock.ProjectRead(ctx); err != nil {
		return state, err
	}
	err := tx.QueryRow(ctx, `select
		exists(select 1 from processed_events where source=$1 and event_id=$2),
		(select max(retry_after_at) from outbox where kind='notice' and `+noticeLogicalID+`=$3)`,
		NoticeEndedSource, OutboxKey(id), id).Scan(&state.Ended, &state.RetryAfterAt)
	if err != nil {
		return state, fmt.Errorf("read logical notice %s: %w", OutboxKey(id), err)
	}
	return state, nil
}

// OutboxSendState is one database snapshot of permission to send: current lease, current
// logical end, current floor, and what the row knows of the answer to its kept first publish
// and when it first sent it. It takes no lock across the following external request.
func (s *Postgres) OutboxSendState(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) (OutboxSendState, error) {
	var state OutboxSendState
	if err := treelock.ProjectRead(ctx); err != nil {
		return state, err
	}
	var answer int
	err := tx.QueryRow(ctx, `select $2::text <> '' and `+heldUnder("$2")+`,
		o.kind='notice' and exists(select 1 from processed_events where source=$3
			and event_id=$4 || coalesce((o.payload->>'resend_of')::bigint, o.id)),
		case when o.kind='notice' then (select max(copy.retry_after_at) from outbox copy
			where copy.kind='notice' and coalesce((copy.payload->>'resend_of')::bigint, copy.id)=coalesce((o.payload->>'resend_of')::bigint, o.id))
		else o.retry_after_at end,
		`+firstPublishAnswerClass+`, `+firstPublishSentAt+`
		from outbox o where o.id=$1`, id, leaseToken, NoticeEndedSource, outboxKeyPrefix).
		Scan(&state.Leased, &state.Ended, &state.RetryAfterAt, &answer, &state.SentAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxSendState{}, nil
	}
	if err != nil {
		return state, fmt.Errorf("read the send gate of outbox row %d: %w", id, err)
	}
	state.Answer = AnswerClass(answer)
	return state, nil
}

func lockNoticeRow(ctx context.Context, tx pgx.Tx, id int64, decisions bool) (int64, error) {
	var logical int64
	err := tx.QueryRow(ctx, `select `+noticeLogicalID+` from outbox where id=$1 and kind='notice'`, id).Scan(&logical)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if decisions {
		if err := LockKeptClaims(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	return logical, LockNoticeSend(ctx, tx, logical)
}

// LockNoticeBeforeRow takes, where outbox row id is a Notice, the locks a write of the row takes
// before the row itself (lockNoticeRow): with decisions, the decisions the row claims, then its
// logical key. A row of another kind, or one gone, takes nothing.
func LockNoticeBeforeRow(ctx context.Context, tx pgx.Tx, id int64, decisions bool) error {
	_, err := lockNoticeRow(ctx, tx, id, decisions)
	return err
}

func endLogicalNotice(ctx context.Context, tx pgx.Tx, id int64, now time.Time) error {
	if _, err := tx.Exec(ctx, `insert into processed_events (source,event_id) values ($1,$2)
		on conflict do nothing`, NoticeEndedSource, OutboxKey(id)); err != nil {
		return err
	}
	cutoff := now.Add(-RecoveryWindow)
	if whole := cutoff.Truncate(time.Microsecond); whole.Before(cutoff) {
		cutoff = whole.Add(time.Microsecond)
	}
	_, err := tx.Exec(ctx, `update outbox set next_at=least(next_at,$2) where kind='notice'
		and `+noticeLogicalID+`=$1 and lease_token=''
		and not (`+firstPublishAnswerClass+`=$3 and `+firstPublishSentAt+`>=$4)`, id, now, int(AnswerUnknown), cutoff)
	return err
}

// LockLeasedNotice holds Notice row for the rest of tx under the lease that ran it: the decisions
// it claims, its logical key and the row itself for update, in that order (lockNoticeRow), while
// row.LeaseToken still holds it. It answers the logical id, or ErrOutboxLeaseLost when the row is
// gone or another lease holds it, so a settlement its caller writes on the row's behalf beside it
// commits only under that lease and rolls back with it otherwise.
func LockLeasedNotice(ctx context.Context, tx pgx.Tx, row OutboxRow) (int64, error) {
	logical, err := lockNoticeRow(ctx, tx, row.ID, true)
	if err != nil {
		return 0, err
	}
	if logical == 0 {
		return 0, ErrOutboxLeaseLost
	}
	var held bool
	err = tx.QueryRow(ctx, `select true from outbox where id=$1 and `+heldUnder("$2")+` for update`, row.ID, row.LeaseToken).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrOutboxLeaseLost
	}
	if err != nil {
		return 0, err
	}
	return logical, nil
}

// EndNotice records a logical end under row's lease (LockLeasedNotice), which treats the notice's
// other rows as EndNoticeSend says, and answers ErrOutboxLeaseLost, changing nothing, when the row
// is gone or another lease holds it. Where the row keeps a first publish, it marks the answer to it
// handled (AnswerHandled): the run that ends the row under its lease records what it holds of that
// answer in the same transaction, so the end stops the row's resend too.
func (s *Postgres) EndNotice(ctx context.Context, tx pgx.Tx, row OutboxRow, now time.Time) error {
	logical, err := LockLeasedNotice(ctx, tx, row)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update outbox set first_publish = first_publish || jsonb_build_object('answer', $2::text)
		where id = $1 and first_publish is not null`, row.ID, answerHandled); err != nil {
		return fmt.Errorf("mark the answer to the first publish of outbox row %d handled: %w", row.ID, err)
	}
	return endLogicalNotice(ctx, tx, logical, now)
}

// RetryOutbox atomically records one leased evaluation, preserving the longest observed server
// floor. A floor-gate deferral supplies EvaluateAt, not the original relative 429, so evaluating
// it again cannot extend the server wait. A stale lease changes nothing, including siblings. For a
// Notice, a retry marked NotStored turns a kept first publish answered "sending" into "not
// stored" first; then the row's send state at retry.Now decides (OutboxSendState.EndStops): a row
// its notice's end stops answers that end, ErrNoticeEnded or RecoveryWindowPassed, and records
// nothing, and every other row takes the ordinary retry.
func (s *Postgres) RetryOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, retry OutboxRetry) error {
	logical, err := lockNoticeRow(ctx, tx, id, false)
	if err != nil {
		return err
	}
	if logical != 0 {
		var held bool
		err := tx.QueryRow(ctx, `select true from outbox where id=$1 and `+heldUnder("$2")+` for update`, id, leaseToken).Scan(&held)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if retry.NotStored {
			if _, err := tx.Exec(ctx, `update outbox set first_publish = first_publish || jsonb_build_object('answer', $3::text)
				where id = $1 and first_publish->>'answer' = $2`, id, answerSending, answerNotStored); err != nil {
				return fmt.Errorf("mark the first publish of outbox row %d not stored: %w", id, err)
			}
		}
		state, err := s.OutboxSendState(ctx, tx, id, leaseToken)
		if err != nil {
			return err
		}
		if err := state.EndStops(retry.Now); err != nil {
			return err
		}
		if retry.RetryAfterAt != nil && (state.RetryAfterAt == nil || retry.RetryAfterAt.After(*state.RetryAfterAt)) {
			state.RetryAfterAt = retry.RetryAfterAt
		}
		if _, err := tx.Exec(ctx, `update outbox set retry_after_at=$2 where kind='notice' and `+noticeLogicalID+`=$1`, logical, state.RetryAfterAt); err != nil {
			return err
		}
		retry.RetryAfterAt = state.RetryAfterAt
	}
	_, err = tx.Exec(ctx, `update outbox set attempts=attempts+1,
		retry_after_at=greatest(retry_after_at,$6::timestamptz),
		next_at=least(greatest($3::timestamptz,retry_after_at,$6::timestamptz),$7::timestamptz),
		last_error=$4, awaits_pod_since=case when $5::timestamptz is null then null else coalesce(awaits_pod_since,$5::timestamptz) end,
		lease_token='', lease_until=null where id=$1 and `+heldUnder("$2"),
		id, leaseToken, retry.NextAt, storetext.FarSideError(retry.LastError), retry.AwaitsPodAt, retry.RetryAfterAt, retry.EvaluateAt)
	if err != nil {
		return fmt.Errorf("retry outbox row %d: %w", id, err)
	}
	return nil
}

// NoticeIssuesOfRows reads the notice lanes affected by dropping ids, before the drop can remove
// their rows. The drop's logical end leaves every other row of those notices, and each dropped row
// that still claims a decision, to its own run, which the lane's wake starts.
func NoticeIssuesOfRows(ctx context.Context, tx pgx.Tx, ids []int64) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct issue from outbox where kind='notice' and id=any($1)`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func noticeKeysOfRows(ctx context.Context, tx pgx.Tx, ids []int64) ([]int64, error) {
	rows, err := tx.Query(ctx, `select distinct `+noticeLogicalID+` from outbox
		where kind='notice' and id=any($1) order by 1`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func lockNoticeRows(ctx context.Context, tx pgx.Tx, ids []int64) error {
	keys, err := noticeKeysOfRows(ctx, tx, ids)
	if err != nil || len(keys) == 0 {
		return err
	}
	if err := LockKeptClaims(ctx, tx, ids...); err != nil {
		return err
	}
	for _, key := range keys {
		if err := LockNoticeSend(ctx, tx, key); err != nil {
			return err
		}
	}
	return nil
}

// EndNoticeSend ends logical notice id under no row's lease, as a report of an earlier publish of
// it does: it writes the marker and changes no row's answer, so a row that sent before it keeps
// what it knew of the answer (OutboxSendState.EndStops). It makes due at now each unleased row of
// the notice that the end stops, and leaves every other one, a kept first publish whose answer is
// unknown within RecoveryWindow, at its own next evaluation: the end does not move it before its
// ordinary retry time. Callers that transfer kept claims take their fact/decision locks before
// this logical-key lock.
func EndNoticeSend(ctx context.Context, tx pgx.Tx, id int64, now time.Time) error {
	if err := LockNoticeSend(ctx, tx, id); err != nil {
		return err
	}
	return endLogicalNotice(ctx, tx, id, now)
}
