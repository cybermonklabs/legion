package record

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (s *Postgres) ClaimRow(ctx context.Context, tx pgx.Tx, id int64, now time.Time, leaseFor time.Duration) (OutboxRow, bool, error) {
	if leaseFor <= 0 {
		return OutboxRow{}, false, fmt.Errorf("claim outbox row %d: lease duration must be positive", id)
	}
	token, err := leaseToken()
	if err != nil {
		return OutboxRow{}, false, err
	}
	if err := pg.TakeLockEach(ctx, tx, pg.KeyOutboxLifecycle, id, lifecycleKindNames); err != nil {
		return OutboxRow{}, false, fmt.Errorf("claim outbox row %d: %w", id, err)
	}
	if err := pg.TakeLockEach(ctx, tx, pg.KeyOutboxCatchUp, id, string(OutboxKindNotice)); err != nil {
		return OutboxRow{}, false, fmt.Errorf("claim outbox row %d: %w", id, err)
	}
	row, err := scanOutbox(tx.QueryRow(ctx, string(claimRowSQL), outboxDueArgs(now, id, token, now.Add(leaseFor))...))
	if errors.Is(err, pgx.ErrNoRows) {
		return OutboxRow{}, false, nil
	}
	if err != nil {
		return OutboxRow{}, false, fmt.Errorf("claim outbox row %d: %w", id, err)
	}
	return row, true, nil
}

func (s *Postgres) RenewOutboxLease(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, until time.Time) (renewed, gone bool, err error) {
	tag, err := tx.Exec(ctx, "update outbox set lease_until = $3 where id = $1 and "+heldUnder("$2"), id, leaseToken, until)
	if err != nil {
		return false, false, fmt.Errorf("renew the lease of outbox row %d: %w", id, err)
	}
	if tag.RowsAffected() == 1 {
		return true, false, nil
	}
	var present bool
	if err := tx.QueryRow(ctx, "select exists (select 1 from outbox where id = $1)", id).Scan(&present); err != nil {
		return false, false, fmt.Errorf("read whether outbox row %d is finished: %w", id, err)
	}
	return false, !present, nil
}

func (s *Postgres) OutboxLeased(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) (bool, error) {
	var leased bool
	if err := tx.QueryRow(ctx, "select exists(select 1 from outbox where id = $1 and "+heldUnder("$2")+")", id, leaseToken).Scan(&leased); err != nil {
		return false, fmt.Errorf("read the lease of outbox row %d: %w", id, err)
	}
	return leased, nil
}

// LockCheckWakeLease keeps the lease stable during the fact. Contention fails immediately so
// normal outbox settlement can retry after the fact releases the project lock.
func (s *Postgres) LockCheckWakeLease(ctx context.Context, tx pgx.Tx, issue string, id int64, leaseToken string, now time.Time) error {
	if leaseToken == "" {
		return ErrOutboxLeaseLost
	}
	var held int64
	err := tx.QueryRow(ctx, `select id from outbox where id = $1 and `+heldUnder("$2")+`
		and issue = $3 and kind = $4 and lease_until > $5 for update nowait`, id, leaseToken, issue, OutboxKindCheckWake, now).Scan(&held)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrOutboxLeaseLost
	}
	if err != nil {
		return fmt.Errorf("lock the lease of check wake row %d: %w", id, err)
	}
	return nil
}

// ExpediteOutbox makes a waiting row due at now, but never before the time that the last answer to its send named.
func (s *Postgres) ExpediteOutbox(ctx context.Context, tx pgx.Tx, row OutboxRow, now time.Time) (bool, error) {
	const due = `greatest($2::timestamptz, (send_fault->>'not_before')::timestamptz)`
	tag, err := tx.Exec(ctx, "update outbox set next_at = "+due+" where id = $1 and next_at > "+due, row.ID, now)
	if err != nil {
		return false, fmt.Errorf("expedite outbox row %d: %w", row.ID, err)
	}
	return tag.RowsAffected() > 0, nil
}

// checkDeferral matches the last error of a linger_close row that a release before SAMI-1 put off to
// a production check's bound: its lingerExpired answered "tree <root> lingers past its deadline;
// member <issue>'s production check is open", and the outbox kept that text as the row's last error.
const checkDeferral = `%tree % lingers past its deadline; member %'s production check is open%`

// expediteCheckDeferrals makes due at $2, but never before the time that the last answer to its send
// named, each waiting linger_close row ($3) that a release before SAMI-1 put off to a production
// check's bound ($4, checkDeferral), whose tree's linger at the row's generation ended at or before
// $2, and that waits past $2. A row that waits for any other reason, as a retry after an error, keeps
// its time. The statement ends with the condition that names the issues it covers.
const expediteCheckDeferrals = `update outbox set next_at = greatest($2::timestamptz, (outbox.send_fault->>'not_before')::timestamptz) from issues
	where issues.key = outbox.issue and issues.linger_until <= $2
	and outbox.kind = $3 and outbox.last_error like $4
	and (outbox.payload->>'generation')::bigint = issues.generation
	and not coalesce(outbox.lease_token <> '' and outbox.lease_until > $2, false)
	and outbox.next_at > greatest($2::timestamptz, (outbox.send_fault->>'not_before')::timestamptz)
	and `

// ExpediteLingerClosesPastLinger makes due each linger_close row of the project that a release
// before SAMI-1 put off to a production check's bound (expediteCheckDeferrals). It answers the trees
// it moved.
func (s *Postgres) ExpediteLingerClosesPastLinger(ctx context.Context, tx pgx.Tx, project string, now time.Time) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, expediteCheckDeferrals+`issues.project = $1 returning outbox.issue`,
		project, now, string(OutboxKindLingerClose), checkDeferral)
	if err != nil {
		return nil, fmt.Errorf("make due the linger closes of %s past their linger: %w", project, err)
	}
	moved, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("make due the linger closes of %s past their linger: %w", project, err)
	}
	return moved, nil
}

// ExpediteLingerCloseOf makes due each linger_close row of root that a release before SAMI-1 put off
// to a production check's bound (expediteCheckDeferrals), and answers whether it moved one. It
// answers also whether root has a saved close of its tree at its generation, moved or not: a close
// queued beside it would share its event.
func (s *Postgres) ExpediteLingerCloseOf(ctx context.Context, tx pgx.Tx, root string, now time.Time) (moved, saved bool, err error) {
	tag, err := tx.Exec(ctx, expediteCheckDeferrals+`outbox.issue = $1`, root, now, string(OutboxKindLingerClose), checkDeferral)
	if err != nil {
		return false, false, fmt.Errorf("make due the linger close of %s past its linger: %w", root, err)
	}
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox join issues on issues.key = outbox.issue
		where outbox.issue = $1 and outbox.kind = $2 and outbox.payload->'retrosEnded' is null
		and (outbox.payload->>'generation')::bigint = issues.generation)`, root, string(OutboxKindLingerClose)).Scan(&saved); err != nil {
		return false, false, fmt.Errorf("read whether the linger close of %s is saved: %w", root, err)
	}
	return tag.RowsAffected() > 0, saved, nil
}

const queuedAgainMark = "+queued-again"

const queueAgainLeaseSQL = `case when outbox.lease_token = '' or outbox.lease_token like '%` + queuedAgainMark + `'
			then outbox.lease_token else outbox.lease_token || '` + queuedAgainMark + `' end`

func heldUnder(p string) string {
	return "(lease_token = " + p + "::text or lease_token = " + p + "::text || '" + queuedAgainMark + "')"
}

func finishLease(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) (bool, error) {
	var finished bool
	err := tx.QueryRow(ctx, `with ended as (
		delete from outbox where id = $1 and lease_token = $2
		returning kind, payload, first_publish, first_publish is null and not coalesce(`+hasUndecidedBeforeSQL+`, false) as unsent
	), pending as (
		delete from processed_events part using ended where part.source = $5 || $1::bigint::text
		returning part.event_id
	), linked as (
		delete from processed_events link using ended
		where ended.kind = 'notice' and ended.payload->>'kind' = $4 and link.source = $3 || $1::bigint::text
		returning link.event_id::jsonb as mark, ended.unsent,
			case when not coalesce(ended.first_publish ? 'notice_recorded', false)
				then coalesce(ended.first_publish::text, (select `+verificationPublicationJoinSQL+` from pending)) end as publication
	), forgotten as (
		delete from processed_events held using linked
		where linked.unsent and linked.publication is null and held.source = linked.mark->>0 and held.event_id = linked.mark->>1
	), saved as (
		insert into processed_events (source, event_id)
		select $5 || (mark->>0) || '/' || (mark->>1), `+verificationPublicationPartSQL+`
		from linked `+verificationPublicationPartsSQL+`
	)
	select exists(select 1 from ended)`, id, leaseToken, verificationNoticeQueueMarkPrefix,
		string(ProductionVerificationEndedNotice), verificationNoticeReplayMarkPrefix).Scan(&finished)
	if err != nil {
		return false, fmt.Errorf("finish outbox row %d: %w", id, err)
	}
	if finished {
		return true, nil
	}
	tag, err := tx.Exec(ctx, `update outbox set lease_token = '', lease_until = null, attempts = 0, last_error = '', awaits_pod_since = null,
		first_publish = null, first_reading = null, first_attempt_at = null
		where id = $1 and lease_token = $2::text || '`+queuedAgainMark+`'`, id, leaseToken)
	if err != nil {
		return false, fmt.Errorf("free outbox row %d, queued again while it ran: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) FinishOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	_, err := finishLease(ctx, tx, id, leaseToken)
	return err
}

func (s *Postgres) FinishLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	finished, err := finishLease(ctx, tx, id, leaseToken)
	if err != nil {
		return err
	}
	if !finished {
		return fmt.Errorf("finish outbox row %d: %w", id, ErrOutboxLeaseLost)
	}
	return nil
}

func (s *Postgres) KeepFirstPublish(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, first FirstPublish, withholding *Withholding) (FirstPublish, error) {
	var kept []byte
	var briefWaiting bool
	var queuedRole string
	err := tx.QueryRow(ctx, `select first_publish, coalesce(send_fault ? '`+taskBriefWaitKey+`', false),
		coalesce(first_publish->>'queued_role', payload->>'role', '')
		from outbox where id = $1 and `+heldUnder("$2")+` for no key update`, id, leaseToken).Scan(&kept, &briefWaiting, &queuedRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return FirstPublish{}, fmt.Errorf("keep the first publish of outbox row %d: %w", id, ErrOutboxLeaseLost)
	}
	if err != nil {
		return FirstPublish{}, fmt.Errorf("keep the first publish of outbox row %d: %w", id, err)
	}
	if briefWaiting {
		if _, err := tx.Exec(ctx, `update outbox set send_fault = nullif(send_fault - '`+taskBriefWaitKey+`', '{}'::jsonb) where id = $1`, id); err != nil {
			return FirstPublish{}, fmt.Errorf("clear the brief wait of outbox row %d before publishing: %w", id, err)
		}
	}
	if kept != nil {
		var stored FirstPublish
		if err := json.Unmarshal(kept, &stored); err != nil {
			return FirstPublish{}, fmt.Errorf("read the first publish that outbox row %d keeps: %w", id, err)
		}
		if stored.TaskNoticeTarget.Session == "" && first.TaskNoticeTarget.Session != "" {
			target, err := json.Marshal(first.TaskNoticeTarget)
			if err != nil {
				return FirstPublish{}, err
			}
			if _, err := tx.Exec(ctx, `update outbox set
				first_publish = first_publish || jsonb_build_object('task_notice_target', $2::jsonb,
					'queued_role', $3::text, 'dedupe_key', $5::text),
				payload = jsonb_set(payload, '{role}', to_jsonb($4::text))
				where id = $1`, id, string(target), queuedRole, first.TaskNoticeTarget.Role, first.DedupeKey); err != nil {
				return FirstPublish{}, fmt.Errorf("keep the CI notice target for outbox row %d: %w", id, err)
			}
			stored.TaskNoticeTarget = first.TaskNoticeTarget
			stored.DedupeKey = first.DedupeKey
			stored.QueuedRole = queuedRole
		}
		return stored, nil
	}
	if first.TaskNoticeTarget.Role != "" {
		first.QueuedRole = queuedRole
	}
	encoded, err := json.Marshal(first)
	if err != nil {
		return FirstPublish{}, fmt.Errorf("encode the first publish of outbox row %d: %w", id, err)
	}
	if _, err := tx.Exec(ctx, `update outbox set first_publish = $2::jsonb, payload = case when $3::text = '' then payload
		else jsonb_set(payload, '{role}', to_jsonb($3::text)) end where id = $1`, id, string(encoded), first.TaskNoticeTarget.Role); err != nil {
		return FirstPublish{}, fmt.Errorf("keep the first publish of outbox row %d: %w", id, err)
	}
	if withholding != nil {
		if err := s.keepWithholding(ctx, tx, *withholding); err != nil {
			return FirstPublish{}, fmt.Errorf("keep whether the first publish of outbox row %d withholds its kept approval: %w", id, err)
		}
	}
	return first, nil
}

// KeepTaskCheckFailureRecipient saves the selected recipient in the first publication's transaction.
func KeepTaskCheckFailureRecipient(ctx context.Context, tx pgx.Tx, row OutboxRow, check *TaskCheckFailure) error {
	tag, err := tx.Exec(ctx, `update outbox set task_check_failure = $3 where id = $1 and `+heldUnder("$2")+`
		and first_publish is null`, row.ID, row.LeaseToken, check)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("keep the selected CI notice recipient for outbox row %d: %w", row.ID, ErrOutboxLeaseLost)
	}
	return nil
}

// ClearFirstTaskNoticePublish lets an unattempted recipient be chosen after a definite refusal.
func ClearFirstTaskNoticePublish(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	tag, err := tx.Exec(ctx, `update outbox set first_publish = null,
		payload = jsonb_set(payload, '{role}', coalesce(first_publish->'queued_role', payload->'role'))
		where id = $1 and `+heldUnder("$2"), row.ID, row.LeaseToken)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("clear the first CI notice publish for outbox row %d: %w", row.ID, ErrOutboxLeaseLost)
	}
	return nil
}

// CountTaskNoticeRefusal advances the key of a refused CI notice while keeping the saved recipient and content.
func CountTaskNoticeRefusal(ctx context.Context, tx pgx.Tx, row OutboxRow, refusedKey, nextKey string) error {
	tag, err := tx.Exec(ctx, `update outbox set refusals = refusals + 1,
		first_publish = jsonb_set(first_publish, '{dedupe_key}', to_jsonb($4::text))
		where id = $1 and `+heldUnder("$2")+` and first_publish->>'dedupe_key' = $3`,
		row.ID, row.LeaseToken, refusedKey, nextKey)
	if err != nil {
		return fmt.Errorf("count the CI notice refusal on row %d: %w", row.ID, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("count the CI notice refusal on row %d: %w", row.ID, ErrOutboxLeaseLost)
	}
	return nil
}

func (s *Postgres) KeepFirstReading(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, reading int64) (int64, error) {
	var kept *int64
	err := tx.QueryRow(ctx, `select first_reading from outbox where id = $1 and `+heldUnder("$2")+` for no key update`, id, leaseToken).Scan(&kept)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("keep the first reading of outbox row %d: %w", id, ErrOutboxLeaseLost)
	}
	if err != nil {
		return 0, fmt.Errorf("keep the first reading of outbox row %d: %w", id, err)
	}
	if kept != nil && *kept <= reading {
		return *kept, nil
	}
	if _, err := tx.Exec(ctx, `update outbox set first_reading = $2 where id = $1`, id, reading); err != nil {
		return 0, fmt.Errorf("keep the first reading of outbox row %d: %w", id, err)
	}
	return reading, nil
}

func (s *Postgres) keepWithholding(ctx context.Context, tx pgx.Tx, withholding Withholding) error {
	told, err := s.Processed(ctx, tx, KeptToldSource, withholding.Key)
	if err != nil || told {
		return err
	}
	if withholding.Withheld {
		_, err = s.MarkProcessed(ctx, tx, KeptApprovalWithheldSource, withholding.Key)
		return err
	}
	return s.ForgetProcessed(ctx, tx, KeptApprovalWithheldSource, withholding.Key)
}

// WaitForTaskNoticeFailure keeps the attempted send available without holding later role messages.
func WaitForTaskNoticeFailure(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	tag, err := tx.Exec(ctx, `update outbox set first_publish = jsonb_set(first_publish, '{task_notice_target,waiting_for_failure}', 'true')
		where id = $1 and `+heldUnder("$2"), row.ID, row.LeaseToken)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("mark the CI notice waiting for its check in outbox row %d: %w", row.ID, ErrOutboxLeaseLost)
	}
	return nil
}

const taskBriefWaitKey = "waiting_for_brief"

func WaitForTaskNoticeBrief(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	tag, err := tx.Exec(ctx, `update outbox set send_fault = coalesce(send_fault, '{}'::jsonb) || '{"`+taskBriefWaitKey+`":true}'::jsonb
		where id = $1 and `+heldUnder("$2"), row.ID, row.LeaseToken)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("mark the CI notice waiting for its brief in outbox row %d: %w", row.ID, ErrOutboxLeaseLost)
	}
	return nil
}

func ClearTaskNoticeTarget(ctx context.Context, tx pgx.Tx, row OutboxRow) error {
	tag, err := tx.Exec(ctx, `update outbox set first_publish = first_publish - 'task_notice_target' - 'notice_recorded'
		where id = $1 and `+heldUnder("$2"), row.ID, row.LeaseToken)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("clear the CI notice target for outbox row %d: %w", row.ID, ErrOutboxLeaseLost)
	}
	return nil
}

func AcceptRoleNotice(ctx context.Context, tx pgx.Tx, row OutboxRow) (bool, error) {
	tag, err := tx.Exec(ctx, `update outbox set first_publish = first_publish || '{"notice_recorded":true}'::jsonb
		where id = $1 and `+heldUnder("$2")+` and first_publish is not null
		and not first_publish ? 'notice_recorded'`, row.ID, row.LeaseToken)
	return tag.RowsAffected() != 0, err
}

// KeptCopy is what a row records of the copy of its message that the listener keeps for the role's next holder: until
// when the row waits for the listener's report of that copy (zero where the row holds no such wait yet), and the report
// once it came: Taken where a session took the copy, and otherwise Dropped, why the listener dropped it.
type KeptCopy struct {
	Until   time.Time
	Dropped string
	Taken   bool
}

// HoldKeptCopy records on a leased row, whose first publish it keeps, that the listener keeps its message and that the
// row waits until until for the listener's report of that copy. The caller writes it in the transaction that accepts the
// listener's answer (AcceptRoleNotice), so a row that recorded the answer also waits for the report.
func HoldKeptCopy(ctx context.Context, tx pgx.Tx, row OutboxRow, until time.Time) error {
	_, err := tx.Exec(ctx, `update outbox set first_publish = first_publish || jsonb_build_object('kept_until', $3::text)
		where id = $1 and `+heldUnder("$2")+` and first_publish is not null`, row.ID, row.LeaseToken, until.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("hold outbox row %d for the listener's report of the copy it keeps: %w", row.ID, err)
	}
	return nil
}

// KeptCopyOf reads what HoldKeptCopy and EndKeptCopy recorded on a row.
func KeptCopyOf(ctx context.Context, tx pgx.Tx, id int64) (KeptCopy, error) {
	kept, err := readKeptCopy(tx.QueryRow(ctx, keptCopySQL, id), id)
	if errors.Is(err, pgx.ErrNoRows) {
		return KeptCopy{}, nil
	}
	return kept, err
}

// LockLeasedKeptCopy reads the report while holding the row against EndKeptCopy until the transaction ends.
func LockLeasedKeptCopy(ctx context.Context, tx pgx.Tx, row OutboxRow) (KeptCopy, error) {
	kept, err := readKeptCopy(tx.QueryRow(ctx, keptCopySQL+` and `+heldUnder("$2")+` for no key update`, row.ID, row.LeaseToken), row.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return KeptCopy{}, fmt.Errorf("lock the kept copy of outbox row %d: %w", row.ID, ErrOutboxLeaseLost)
	}
	return kept, err
}

const keptCopySQL = `select first_publish->>'kept_until', first_publish->>'dropped', coalesce(first_publish ? 'taken', false)
	from outbox where id = $1`

func readKeptCopy(row pgx.Row, id int64) (KeptCopy, error) {
	var until, dropped *string
	var taken bool
	if err := row.Scan(&until, &dropped, &taken); err != nil {
		return KeptCopy{}, fmt.Errorf("read the kept copy of outbox row %d: %w", id, err)
	}
	kept := KeptCopy{Taken: taken}
	if dropped != nil {
		kept.Dropped = *dropped
	}
	if until != nil {
		var err error
		if kept.Until, err = time.Parse(time.RFC3339Nano, *until); err != nil {
			return KeptCopy{}, fmt.Errorf("read the kept copy of outbox row %d: %w", id, err)
		}
	}
	return kept, nil
}

// EndKeptCopy records the first report for the row's persisted send key and makes the row due at receivedAt.
// A report counts before the hold is written if the listener's answer is still unrecorded. Once the hold
// exists, receivedAt must precede its deadline. The saved lease preserves the report's due time on that
// lease's retry. It returns the row's issue and kind only when it records the report.
func EndKeptCopy(ctx context.Context, tx pgx.Tx, id int64, key, dropped string, receivedAt time.Time) (string, OutboxKind, error) {
	word := map[string]any{"taken": true}
	if dropped != "" {
		word = map[string]any{"dropped": dropped}
	}
	encoded, err := json.Marshal(word)
	if err != nil {
		return "", "", err
	}
	var issue, kind string
	err = tx.QueryRow(ctx, `update outbox set first_publish = first_publish || $3::jsonb || jsonb_build_object('reported_under', lease_token),
		next_at = least(next_at, $4)
		where id = $1 and first_publish->>'dedupe_key' = $2 and not first_publish ?| array['dropped', 'taken']
		and case when first_publish ? 'kept_until' then $4::timestamptz < (first_publish->>'kept_until')::timestamptz
			else not first_publish ? 'notice_recorded' end
		returning issue, kind`, id, key, string(encoded), receivedAt).Scan(&issue, &kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("record the listener's report of the kept copy of outbox row %d: %w", id, err)
	}
	return issue, OutboxKind(kind), nil
}

func (s *Postgres) FinishStateRows(ctx context.Context, tx pgx.Tx, head OutboxRow, through int64) error {
	if err := s.FinishLeasedOutbox(ctx, tx, head.ID, head.LeaseToken); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into state_published (project, seq) values ($1, $2)
		on conflict (project) do update set seq = greatest(state_published.seq, excluded.seq)`,
		head.Issue, max(head.StateSeq, through)); err != nil {
		return fmt.Errorf("record state sequence %d of %s published: %w", max(head.StateSeq, through), head.Issue, err)
	}
	if through <= head.StateSeq {
		return nil
	}
	if _, err := tx.Exec(ctx, `delete from outbox where issue = $1 and state_tx = $2 and state_seq > $3 and state_seq <= $4
		and state_tx is not null`, head.Issue, head.StateTx, head.StateSeq, through); err != nil {
		return fmt.Errorf("finish the state rows of row %d through sequence %d: %w", head.ID, through, err)
	}
	return nil
}

func (s *Postgres) PublishedStateSeq(ctx context.Context, tx pgx.Tx, project string) (int64, error) {
	var seq int64
	if err := tx.QueryRow(ctx, `select coalesce((select seq from state_published where project = $1), 0)`, project).Scan(&seq); err != nil {
		return 0, fmt.Errorf("read the state sequence published for %s: %w", project, err)
	}
	return seq, nil
}

const tickRows = `kind = $1 and issue = $2 and payload @> '{"events":[{"kind":"tick"}]}'`

func (s *Postgres) RefreshQueuedTick(ctx context.Context, tx pgx.Tx, project string, seq int64, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(jsonb_set(payload, '{events,0,state_seq}', to_jsonb($3::bigint)), '{at}', to_jsonb($4::text))
		where `+tickRows+` and lease_token = '' and attempts = 0`,
		string(OutboxKindWorkerEvent), project, seq, at.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return false, fmt.Errorf("refresh the tick of %s that waits in the outbox: %w", project, err)
	}
	return tag.RowsAffected() > 0, nil
}

func (s *Postgres) RetryOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string, awaitsPodAt *time.Time) error {
	_, err := s.RetryLeasedOutbox(ctx, tx, id, leaseToken, nextAt, lastErr, awaitsPodAt)
	return err
}

// RetryLeasedOutbox schedules the retry of row id, which the caller holds under leaseToken, as
// RetryOutbox does, and reports whether this call did so. It is false, and the call changed
// nothing, where the lease was lost or taken by another attempt, or the row is gone.
func (s *Postgres) RetryLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string, awaitsPodAt *time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update outbox set attempts = attempts + 1,
		next_at = case when $2::text <> '' and first_publish->>'reported_under' in ($2::text, $2::text || '`+queuedAgainMark+`')
			then least(next_at, $3) else $3 end, last_error = $4,
		awaits_pod_since = case when $5::timestamptz is null then null else coalesce(awaits_pod_since, $5::timestamptz) end,
		lease_token = '', lease_until = null where id = $1 and `+heldUnder("$2"), id, leaseToken, nextAt, storetext.FarSideError(lastErr), awaitsPodAt)
	if err != nil {
		return false, fmt.Errorf("retry outbox row %d: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}

// FreeTaskFinishedClose marks the task-finished notice of row id, which the caller holds under
// leaseToken, as one that no longer holds its issue's close (taskFinishedHoldsClose). The row stays
// queued for delivery as it is. It reports whether this call set the mark: false where the row is
// not such a notice, the lease is not held, or the mark was set before.
func (s *Postgres) FreeTaskFinishedClose(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) (bool, error) {
	tag, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{taskFinished,closeFreed}', 'true'::jsonb)
		where id = $1 and `+heldUnder("$2")+` and kind = $3 and payload->>'kind' = $4 and jsonb_typeof(payload->'taskFinished') = 'object'
		and not coalesce((payload->'taskFinished'->>'closeFreed')::boolean, false)`,
		id, leaseToken, string(OutboxKindNotice), string(TaskFinishedNotice))
	if err != nil {
		return false, fmt.Errorf("free the close the task-finished notice of outbox row %d holds: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}

// NoteOutboxRefusal counts a refused or taken attempt of a row, whose next attempt takes a new key. undecidedBefore says
// that an earlier attempt got no decision. The row keeps that until it ends, since the refusal of a later attempt does
// not say what became of an earlier one.
func (s *Postgres) NoteOutboxRefusal(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, undecidedBefore bool) error {
	if _, err := tx.Exec(ctx, `with pinned as (
		select id, first_publish from outbox where id = $1 and `+heldUnder("$2")+` for no key update
	), counted as (
		update outbox set refusals = refusals + 1, first_publish = null,
			send_fault = case when $3 then coalesce(send_fault, '{}'::jsonb) || `+markUndecidedBeforeSQL+` else send_fault end
		from pinned where outbox.id = pinned.id
		returning outbox.kind, outbox.payload, pinned.first_publish::text as publication, pinned.first_publish ? 'notice_recorded' as decided
	)
	insert into processed_events (source, event_id)
	select $6 || $1::bigint::text, `+verificationPublicationPartSQL+`
	from counted `+verificationPublicationPartsSQL+`
	where $3 and counted.kind = 'notice' and counted.payload->>'kind' = $5 and not counted.decided
		and exists (select from processed_events where source = $4 || $1::bigint::text)
		and not exists (select from processed_events where source = $6 || $1::bigint::text)`,
		id, leaseToken, undecidedBefore, verificationNoticeQueueMarkPrefix, string(ProductionVerificationEndedNotice),
		verificationNoticeReplayMarkPrefix); err != nil {
		return fmt.Errorf("count the refused or taken attempt of outbox row %d: %w", id, err)
	}
	return nil
}

// noticeFailsForItselfSource is the source of the processed_events mark that a notice row failed
// for what it sends at its next attempt (MarkNoticeFailsForItself).
const noticeFailsForItselfSource = "notice-fails-for-itself"

// noticeSendState is the SQL of an event id that names what the outbox row o sends at its next
// attempt. Where the row has a first publication saved, the id is the row's id, a colon, and the hex
// SHA-256 of that publication as jsonb text: Postgres writes a jsonb value as the same text each
// time, so the digest names that publication and no other. Where none is saved, the next attempt
// composes the notice again under the key its count of refusals gives, and the id is the row's id,
// ":refusals:" and that count. The id changes once the row saves another publication, drops its
// saved one, or counts another refusal.
const noticeSendState = `o.id::text || case when o.first_publish is null then ':refusals:' || o.refusals::text
	else ':' || encode(sha256(convert_to(o.first_publish::text, 'UTF8')), 'hex') end`

// MarkNoticeFailsForItself marks that notice row id failed for what it sends at its next attempt,
// under the event id noticeSendState gives for the row as the caller's transaction holds it.
// EarlierNotices reads the row as marked while that event id still names what the row sends. The
// caller marks a row only in the commit that schedules its retry, which holds the row's lease. A row
// holds one mark: the new mark replaces the marks of the row's earlier states, and takes with it the
// marks of rows that are gone. A mark that another transaction has locked is left for a later mark,
// so the statement waits for no other. It reports whether the mark is new: false where the row held
// it already or is gone.
func (s *Postgres) MarkNoticeFailsForItself(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return false, err
	}
	var mark string
	err := tx.QueryRow(ctx, `with state as (select `+noticeSendState+` as mark from outbox o where o.id = $1::bigint),
		stale as (select p.event_id from processed_events p where p.source = $2 and p.event_id is distinct from (select mark from state)
			and (split_part(p.event_id, ':', 1)::bigint = $1::bigint
				or not exists (select 1 from outbox o where o.id = split_part(p.event_id, ':', 1)::bigint))
			for update skip locked),
		replaced as (delete from processed_events p using stale where p.source = $2 and p.event_id = stale.event_id)
		insert into processed_events (source, event_id) select $2, mark from state
		on conflict (source, event_id) do nothing returning event_id`, id, noticeFailsForItselfSource).Scan(&mark)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("mark that notice row %d fails for what it sends next: %w", id, err)
	}
	return true, nil
}

// DeliveryRecorded reports whether AcceptRoleNotice recorded on a row that an attempt of it reached its role.
func (s *Postgres) DeliveryRecorded(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	var recorded bool
	if err := tx.QueryRow(ctx, `select coalesce((select first_publish ? 'notice_recorded' from outbox where id = $1), false)`, id).Scan(&recorded); err != nil {
		return false, fmt.Errorf("read whether outbox row %d is recorded as delivered: %w", id, err)
	}
	return recorded, nil
}

// UndecidedBefore reports whether NoteOutboxRefusal kept on a row that an earlier attempt got no decision.
func (s *Postgres) UndecidedBefore(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	var undecided bool
	if err := tx.QueryRow(ctx, `select coalesce((select `+hasUndecidedBeforeSQL+` from outbox where id = $1), false)`, id).Scan(&undecided); err != nil {
		return false, fmt.Errorf("read whether an attempt of outbox row %d got no decision: %w", id, err)
	}
	return undecided, nil
}

// HoldOutbox puts a claimed row back, due at nextAt, without counting an attempt. A held claim
// publishes nothing, so it writes no first attempt (StampFirstAttempt).
func (s *Postgres) HoldOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string) error {
	if _, err := tx.Exec(ctx, `update outbox set next_at = $3, last_error = $4,
		lease_token = '', lease_until = null where id = $1 and `+heldUnder("$2"), id, leaseToken, nextAt, lastErr); err != nil {
		return fmt.Errorf("hold outbox row %d: %w", id, err)
	}
	return nil
}

// StampFirstAttempt writes, once, when the outbox first asked anyone to take the row: at, the time
// of the commit that keeps the row's first publish before it is sent (internal/daemon's
// keepFirstPublish). A claim that ends before that publish, as one that a project release holds or
// one that waits for its architect's launch or for an earlier notice, asks no one and writes
// nothing. A publish that never settled, as when the daemon stops while it runs, keeps its stamp,
// since the commit came before the send. A row whose first publish is kept again, as after a
// refusal the listener counted, keeps its first stamp.
func StampFirstAttempt(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, at time.Time) error {
	tag, err := tx.Exec(ctx, `update outbox set first_attempt_at = coalesce(first_attempt_at, $3)
		where id = $1 and `+heldUnder("$2"), id, leaseToken, at)
	if err != nil {
		return fmt.Errorf("record the first attempt of outbox row %d: %w", id, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("record the first attempt of outbox row %d: %w", id, ErrOutboxLeaseLost)
	}
	return nil
}

const releaseHoldForm = "outbox row %s: %s"

func ReleaseHoldText(row int64, held string) string {
	return fmt.Sprintf(releaseHoldForm, strconv.FormatInt(row, 10), held)
}

func (s *Postgres) ExpediteReleaseHeldStarts(ctx context.Context, tx pgx.Tx, project, held string, now time.Time) (int64, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx, `update outbox set next_at = $3
		where project = $1 and kind = $4 and payload->>'op' = 'start' and next_at > $3 and last_error ~ $2`,
		project, "^"+fmt.Sprintf(releaseHoldForm, "[0-9]+", regexp.QuoteMeta(held))+"$", now, string(OutboxKindSupervise))
	if err != nil {
		return 0, fmt.Errorf("make due the starts the project release held in %s: %w", project, err)
	}
	return tag.RowsAffected(), nil
}

func (s *Postgres) StartFailure(ctx context.Context, tx pgx.Tx, project, issue string, generation, owedEffect int64) (string, bool, error) {
	var text string
	err := tx.QueryRow(ctx, `select last_error from core_start_errors
		where project = $1 and issue = $2 and generation = $3 and owed_effect = $4`,
		project, issue, generation, owedEffect).Scan(&text)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read start failure for %s effect %d: %w", issue, owedEffect, err)
	}
	return text, true, nil
}

func (s *Postgres) ClearStartFailure(ctx context.Context, tx pgx.Tx, project, issue string, generation, owedEffect int64) error {
	_, err := tx.Exec(ctx, `delete from core_start_errors
		where project = $1 and issue = $2 and generation = $3 and owed_effect = $4`,
		project, issue, generation, owedEffect)
	return err
}

func (s *Postgres) RecordRefusedStart(ctx context.Context, tx pgx.Tx, project, issue string, generation uint64, owedEffect int64, why string) (bool, error) {
	if project == "" || issue == "" || generation == 0 || generation > maxInt64 || owedEffect <= 0 {
		return false, fmt.Errorf("record a refused start: incomplete obligation identity")
	}
	tag, err := tx.Exec(ctx, `insert into core_start_errors(project,issue,generation,owed_effect,last_error)
		values ($1,$2,$3,$4,$5) on conflict (project,issue,generation,owed_effect) do nothing`,
		project, issue, int64(generation), owedEffect, storetext.FarSideError(redact.TokenRunsShown(why, "[redacted]")))
	if err != nil {
		return false, fmt.Errorf("record the refused start of %s effect %d: %w", issue, owedEffect, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) RecordLiveStartFailure(ctx context.Context, tx pgx.Tx, token claim.Token, identity supervise.StartObligation, launchGeneration uint64, lastErr string) (bool, error) {
	if !identity.Valid() || launchGeneration == 0 || launchGeneration > maxInt64 {
		return false, fmt.Errorf("record start failure: incomplete obligation or launch identity")
	}
	var locked int
	if err := tx.QueryRow(ctx, `select 1 from core_obligation_tables where core='workflow' and project=$1 for update`,
		identity.Project).Scan(&locked); err != nil {
		return false, fmt.Errorf("lock obligation table of %s: %w", identity.Project, err)
	}
	var encoded []byte
	var state string
	var hasProcess bool
	var storedGeneration int64
	err := tx.QueryRow(ctx, `select start_obligation, state, locator is not null, generation from claims where token=$1 for update`,
		string(token)).Scan(&encoded, &state, &hasProcess, &storedGeneration)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock start claim %s: %w", token, err)
	}
	var stored supervise.StartObligation
	if err := json.Unmarshal(encoded, &stored); err != nil {
		return false, fmt.Errorf("decode start obligation of %s: %w", token, err)
	}
	if stored != identity || state != string(supervise.StateLaunching) || hasProcess || storedGeneration != int64(launchGeneration) {
		return false, nil
	}
	err = tx.QueryRow(ctx, `select 1 from core_live_obligations
		where core='workflow' and project=$1 and issue=$2 and generation=$3
		and kind=$4 and subject=$5 and episode=$6 for update`,
		identity.Project, identity.Issue, int64(identity.Generation), identity.Kind, identity.Subject, identity.Episode).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock live start obligation: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into core_start_errors(project,issue,generation,owed_effect,last_error)
		values ($1,$2,$3,$4,$5) on conflict (project,issue,generation,owed_effect) do update
		set last_error=excluded.last_error, updated_at=clock_timestamp()`,
		identity.Project, identity.Issue, int64(identity.Generation), identity.Episode, storetext.FarSideError(redact.TokenRunsShown(lastErr, "[redacted]"))); err != nil {
		return false, fmt.Errorf("record start failure of %s: %w", identity.Issue, err)
	}
	return true, nil
}

func leaseToken() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("mint outbox lease token: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}
