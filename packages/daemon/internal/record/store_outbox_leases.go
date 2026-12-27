package record

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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

// OutboxRowsGone is each of ids that names no row of the outbox, of any kind or lease: a row
// another transaction finished or deleted.
func (s *Postgres) OutboxRowsGone(ctx context.Context, tx pgx.Tx, ids []int64) ([]int64, error) {
	rows, err := tx.Query(ctx, `select wanted.id from unnest($1::bigint[]) as wanted(id)
		where not exists (select 1 from outbox where outbox.id = wanted.id)`, ids)
	if err != nil {
		return nil, fmt.Errorf("read which of %d outbox rows are gone: %w", len(ids), err)
	}
	gone, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read which of %d outbox rows are gone: %w", len(ids), err)
	}
	return gone, nil
}

func (s *Postgres) ExpediteOutbox(ctx context.Context, tx pgx.Tx, row OutboxRow, now time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, "update outbox set next_at = $2 where id = $1 and next_at > $2", row.ID, now)
	if err != nil {
		return false, fmt.Errorf("expedite outbox row %d: %w", row.ID, err)
	}
	return tag.RowsAffected() > 0, nil
}

const queuedAgainMark = "+queued-again"

const queueAgainLeaseSQL = `case when outbox.lease_token = '' or outbox.lease_token like '%` + queuedAgainMark + `'
			then outbox.lease_token else outbox.lease_token || '` + queuedAgainMark + `' end`

func heldUnder(p string) string {
	return "(lease_token = " + p + "::text or lease_token = " + p + "::text || '" + queuedAgainMark + "')"
}

func finishLease(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) (bool, error) {
	tag, err := tx.Exec(ctx, "delete from outbox where id = $1 and lease_token = $2", id, leaseToken)
	if err != nil {
		return false, fmt.Errorf("finish outbox row %d: %w", id, err)
	}
	if tag.RowsAffected() == 1 {
		return true, nil
	}
	tag, err = tx.Exec(ctx, `update outbox set lease_token = '', lease_until = null, attempts = 0, last_error = '', awaits_pod_since = null,
		first_publish = null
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
	err := tx.QueryRow(ctx, `select first_publish from outbox where id = $1 and `+heldUnder("$2")+` for no key update`, id, leaseToken).Scan(&kept)
	if errors.Is(err, pgx.ErrNoRows) {
		return FirstPublish{}, fmt.Errorf("keep the first publish of outbox row %d: %w", id, ErrOutboxLeaseLost)
	}
	if err != nil {
		return FirstPublish{}, fmt.Errorf("keep the first publish of outbox row %d: %w", id, err)
	}
	if kept != nil {
		var stored FirstPublish
		if err := json.Unmarshal(kept, &stored); err != nil {
			return FirstPublish{}, fmt.Errorf("read the first publish that outbox row %d keeps: %w", id, err)
		}
		return stored, nil
	}
	encoded, err := json.Marshal(first)
	if err != nil {
		return FirstPublish{}, fmt.Errorf("encode the first publish of outbox row %d: %w", id, err)
	}
	if _, err := tx.Exec(ctx, `update outbox set first_publish = $2::jsonb where id = $1`, id, string(encoded)); err != nil {
		return FirstPublish{}, fmt.Errorf("keep the first publish of outbox row %d: %w", id, err)
	}
	if withholding != nil {
		if err := s.keepWithholding(ctx, tx, *withholding); err != nil {
			return FirstPublish{}, fmt.Errorf("keep whether the first publish of outbox row %d withholds its kept approval: %w", id, err)
		}
	}
	return first, nil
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

func AcceptRoleNotice(ctx context.Context, tx pgx.Tx, row OutboxRow) (bool, error) {
	tag, err := tx.Exec(ctx, `update outbox set first_publish = first_publish || '{"notice_recorded":true}'::jsonb
		where id = $1 and `+heldUnder("$2")+` and first_publish is not null
		and not first_publish ? 'notice_recorded'`, row.ID, row.LeaseToken)
	return tag.RowsAffected() != 0, err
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
	if _, err := tx.Exec(ctx, `update outbox set attempts = attempts + 1, next_at = $3, last_error = $4,
		awaits_pod_since = case when $5::timestamptz is null then null else coalesce(awaits_pod_since, $5::timestamptz) end,
		lease_token = '', lease_until = null where id = $1 and `+heldUnder("$2"), id, leaseToken, nextAt, storetext.FarSideError(lastErr), awaitsPodAt); err != nil {
		return fmt.Errorf("retry outbox row %d: %w", id, err)
	}
	return nil
}

func (s *Postgres) NoteOutboxRefusal(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	if _, err := tx.Exec(ctx, `update outbox set refusals = refusals + 1, first_publish = null where id = $1 and `+heldUnder("$2"), id, leaseToken); err != nil {
		return fmt.Errorf("count the refused or taken attempt of outbox row %d: %w", id, err)
	}
	return nil
}

func (s *Postgres) HoldOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string) error {
	if _, err := tx.Exec(ctx, `update outbox set next_at = $3, last_error = $4,
		lease_token = '', lease_until = null where id = $1 and `+heldUnder("$2"), id, leaseToken, nextAt, lastErr); err != nil {
		return fmt.Errorf("hold outbox row %d: %w", id, err)
	}
	return nil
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

// FoldedRead is a read of an issue's checks that FoldCloseReads folded into another row of the
// issue: its id, and its due time and failed attempts as the fold found them.
type FoldedRead struct {
	ID       int64
	NextAt   time.Time
	Attempts int
}

// FoldCloseReads folds into row, a read of its issue's checks (OutboxKindCloseRead) whose read
// failed, every other read of the issue that no live lease holds: one an ask queued while row ran,
// since the read in flight may have read Dispatch before the ask's event, or one a crashed process
// left whose lease has lapsed. It runs only while row.LeaseToken still holds row (heldUnder),
// and locks row so first: where the lease no longer holds it, another runner took the row or it is
// gone, and it folds nothing and answers ErrOutboxLeaseLost. It deletes the rows it folds in one
// statement that leaves row's own id out, so a row whose own lease lapsed on the database's clock
// is never folded into itself, and a row a live lease holds runs on. Under the project hold
// (store.ProjectLock), such a row is another daemon's only in the seconds before a daemon that lost
// its hold stops. It answers each row it folded, and row's failed attempts raised to the
// greatest of its own and theirs, which it writes to row, so the retry the caller makes next in tx
// (RetryOutbox) counts this failure on the longest climb among them, and the caller backs off from
// the same count.
func (s *Postgres) FoldCloseReads(ctx context.Context, tx pgx.Tx, row OutboxRow) ([]FoldedRead, int, error) {
	var own int
	err := tx.QueryRow(ctx, "select attempts from outbox where id = $1 and "+heldUnder("$2")+" for update", row.ID, row.LeaseToken).Scan(&own)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, 0, fmt.Errorf("fold the waiting reads of %s into outbox row %d: %w", row.Issue, row.ID, ErrOutboxLeaseLost)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("lock outbox row %d to fold the waiting reads of %s: %w", row.ID, row.Issue, err)
	}
	rows, err := tx.Query(ctx, `delete from outbox where issue = $1 and kind = $2 and id <> $3
		and not coalesce(lease_token <> '' and lease_until > now(), false)
		returning id, next_at, attempts`, row.Issue, string(OutboxKindCloseRead), row.ID)
	if err != nil {
		return nil, 0, fmt.Errorf("fold the waiting reads of %s into outbox row %d: %w", row.Issue, row.ID, err)
	}
	folded, err := pgx.CollectRows(rows, pgx.RowToStructByPos[FoldedRead])
	if err != nil {
		return nil, 0, fmt.Errorf("fold the waiting reads of %s into outbox row %d: %w", row.Issue, row.ID, err)
	}
	most := own
	for _, read := range folded {
		most = max(most, read.Attempts)
	}
	if most != own {
		if _, err := tx.Exec(ctx, "update outbox set attempts = $2 where id = $1", row.ID, most); err != nil {
			return nil, 0, fmt.Errorf("raise outbox row %d to the failed attempts of the reads it folded: %w", row.ID, err)
		}
	}
	return folded, most, nil
}

func leaseToken() (string, error) {
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("mint outbox lease token: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}
