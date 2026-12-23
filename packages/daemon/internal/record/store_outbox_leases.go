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

// ClaimRow leases row id for leaseFor from now, if a lane may still run it at now: it is in the
// outbox, due, under no live lease, in order, and no other lifecycle row of its issue is running
// (outboxClaimable). The claim is one conditional update, never a read and then a write, so two
// lanes that listed the same due row take it exactly once whichever commits first: the other's
// update waits on the row lock, then finds the lease taken, the row finished and gone, or an older
// row of its issue since queued ahead of it, and claims nothing. False is nothing claimed.
//
// The lane rule (outboxLaneFree) is the one predicate the row lock does not cover. Two lanes
// claiming different lifecycle rows of one issue at once — two daemons', where a daemon of an
// earlier release, which takes no project hold, runs during an upgrade — update different rows,
// so neither waits on the other's row lock, and each update's subquery runs in its own READ
// COMMITTED snapshot, where the other's uncommitted lease is invisible: Postgres rechecks a
// concurrently updated row's new version against the where clause, but only the row being
// updated, never a subquery over other rows, so both claims would succeed and the issue would have
// two lifecycle rows running side by side. So a lifecycle claim is two statements: first a
// transaction-scoped advisory lock keyed by the row's issue, then the update. The second claim
// blocks on the lock until the first commits, and its update then takes a fresh snapshot, in
// which the first's lease is live, and
// refuses. The lock statement is a select over the row, so a board row, or a row finished and gone,
// selects nothing and locks nothing: an issue's board lane never waits on its lifecycle claim. The
// lock is released at the claim transaction's commit, so it is held for the claim alone, never
// across an executor. The project barrier intake.ApplyFact holds (treelock) is a different key,
// and no transaction takes both — a lane claims in a transaction of its own, and no fact handler
// claims a row — so no lock ordering arises between them.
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
	// A catch-up's claim takes an advisory lock of its own, keyed by its issue, which DropCatchUps
	// takes too: that drop reads the claims (lease tokens) of the issue's catch-ups in a subquery
	// over other rows, which the same recheck does not cover, so a claim committing beside it would
	// be unseen and its row deleted under it. Under the lock a claim either commits before the drop
	// takes it, and the drop's delete, a statement of its own, sees the claim, or it waits for the
	// drop and finds the row gone when the drop deleted it. A row of another kind, a notice that is
	// no catch-up, and a row finished and gone each select nothing and lock nothing.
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

// RenewOutboxLease moves the lease on row id to until while leaseToken still holds it, so a lane
// running a long row keeps it from the lapse that would let another claim it mid-run. A lease an
// enqueue marked queued again (queuedAgainMark) is still the run's, and is renewed. renewed
// false is a lease no longer the caller's, and gone says whether that is because the row is
// finished rather than leased by another. gone is read by a statement of its own, after the
// update: an update that waited on the lock of a transaction finishing the row finds it deleted
// once that commits, which only a later statement's snapshot shows.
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

// OutboxLeased is whether leaseToken still holds row id, a lease an enqueue marked queued again
// (queuedAgainMark) included.
func (s *Postgres) OutboxLeased(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) (bool, error) {
	var leased bool
	if err := tx.QueryRow(ctx, "select exists(select 1 from outbox where id = $1 and "+heldUnder("$2")+")", id, leaseToken).Scan(&leased); err != nil {
		return false, fmt.Errorf("read the lease of outbox row %d: %w", id, err)
	}
	return leased, nil
}

func (s *Postgres) ExpediteOutbox(ctx context.Context, tx pgx.Tx, row OutboxRow, now time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, "update outbox set next_at = $2 where id = $1 and next_at > $2", row.ID, now)
	if err != nil {
		return false, fmt.Errorf("expedite outbox row %d: %w", row.ID, err)
	}
	return tag.RowsAffected() > 0, nil
}

// queuedAgainMark is what an enqueue writes after the lease token of a row a lane holds when it
// queues that row again (queueAgainLeaseSQL: EnqueueDesignGates, and store.EnqueueRoleHolders,
// which writes the same mark): the row then says both which run holds it and that what the row
// stands for changed after that run read it. The lease is still that run's: its renewal, its
// retry and the read of its lease match the marked token as they match its own (heldUnder), so no
// other lane claims the row while the run is on. Only its finish reads the mark: the run sent what
// it read before the change, so the finish frees the row to run again at once rather than delete
// it (finishLease), and the lane's next list runs it with what the change made. A retry clears the
// mark with the lease, and the row's next run, after its backoff, reads what the change made too.
// A token a claim mints is hex (leaseToken), so no fresh lease ends with the mark, and a run whose
// lease lapsed and which another lane has claimed since matches neither that lane's token nor its
// mark.
const queuedAgainMark = "+queued-again"

// queueAgainLeaseSQL is the lease_token an upsert writes over the row it queues again: an
// unleased row stays unleased, and a leased one keeps its run's token with queuedAgainMark after
// it, once, however many times the row is queued again while that run holds it.
const queueAgainLeaseSQL = `case when outbox.lease_token = '' or outbox.lease_token like '%` + queuedAgainMark + `'
			then outbox.lease_token else outbox.lease_token || '` + queuedAgainMark + `' end`

// heldUnder is the SQL test that the row's lease is the one the text parameter p names: the token
// as the run's claim minted it, or as an enqueue marked it queued again (queuedAgainMark).
func heldUnder(p string) string {
	return "(lease_token = " + p + "::text or lease_token = " + p + "::text || '" + queuedAgainMark + "')"
}

// finishLease ends the run of row id that leaseToken holds, and answers whether that lease held
// it. A row the run still holds as it claimed it is deleted. A row an enqueue queued again while
// the run held it (queuedAgainMark) is freed instead, as the row that enqueue would have inserted
// after the delete: no lease, no attempt, no error, no wait for its pod (awaits_pod_since) and no
// first publish (first_publish), due at the next_at it holds, which is past, so the lane's next
// list runs it again at once with what the change made. The delete is the first
// statement, so an enqueue that marks the row while the delete waits on the row's lock leaves the
// delete nothing, and the free, a later statement, reads the mark that enqueue committed; an
// enqueue that waits on the delete's lock instead inserts a fresh row once the delete commits.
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

// FinishOutbox ends the run of row id that leaseToken holds (finishLease), and does nothing where
// that lease no longer holds the row.
func (s *Postgres) FinishOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	_, err := finishLease(ctx, tx, id, leaseToken)
	return err
}

// FinishLeasedOutbox is FinishOutbox that answers ErrOutboxLeaseLost where leaseToken no longer
// holds the row, so the caller's transaction writes nothing beside a finish that did not happen.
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

// KeepFirstPublish is Store.KeepFirstPublish. It writes first only over a null first_publish, so
// no later attempt replaces what an earlier one may have sent.
func (s *Postgres) KeepFirstPublish(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, first FirstPublish) (FirstPublish, error) {
	encoded, err := json.Marshal(first)
	if err != nil {
		return FirstPublish{}, fmt.Errorf("encode the first publish of outbox row %d: %w", id, err)
	}
	var kept []byte
	err = tx.QueryRow(ctx, `update outbox set first_publish = coalesce(first_publish, $3::jsonb)
		where id = $1 and `+heldUnder("$2")+` returning first_publish`, id, leaseToken, string(encoded)).Scan(&kept)
	if errors.Is(err, pgx.ErrNoRows) {
		return FirstPublish{}, fmt.Errorf("keep the first publish of outbox row %d: %w", id, ErrOutboxLeaseLost)
	}
	if err != nil {
		return FirstPublish{}, fmt.Errorf("keep the first publish of outbox row %d: %w", id, err)
	}
	var stored FirstPublish
	if err := json.Unmarshal(kept, &stored); err != nil {
		return FirstPublish{}, fmt.Errorf("read the first publish that outbox row %d keeps: %w", id, err)
	}
	return stored, nil
}

// AcceptRoleNotice records the listener's acceptance while the publishing attempt holds its
// lease. The marker lives with the first publish: a retry sends those bytes again, but a newly
// queued message that reuses the row starts with neither.
func AcceptRoleNotice(ctx context.Context, tx pgx.Tx, row OutboxRow) (bool, error) {
	tag, err := tx.Exec(ctx, `update outbox set first_publish = first_publish || '{"notice_recorded":true}'::jsonb
		where id = $1 and `+heldUnder("$2")+` and first_publish is not null
		and not first_publish ? 'notice_recorded'`, row.ID, row.LeaseToken)
	return tag.RowsAffected() != 0, err
}

// FinishStateRows finishes head while its lease still holds it, and with it every row of head's
// transaction whose sequence is above head's and at most through: the rows published beside head
// in one message (StateRowsAfter). A lease no longer head's is ErrOutboxLeaseLost, as
// FinishLeasedOutbox answers, and the caller's transaction then finishes none of them, so only the
// runner that holds head finishes the rows of its message. Those rows hold no lease of their own
// to fence on: while head is unfinished no lane can claim them (outboxInOrder).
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

// PublishedStateSeq answers the project's row of state_published, 0 where it has none.
func (s *Postgres) PublishedStateSeq(ctx context.Context, tx pgx.Tx, project string) (int64, error) {
	var seq int64
	if err := tx.QueryRow(ctx, `select coalesce((select seq from state_published where project = $1), 0)`, project).Scan(&seq); err != nil {
		return 0, fmt.Errorf("read the state sequence published for %s: %w", project, err)
	}
	return seq, nil
}

// tickRows is the predicate of a tick row of project's worker lane, whose rows carry the bare
// project key as their issue (internal/daemon's queueWorkerEvent): $1 is the worker_event kind and
// $2 the project.
const tickRows = `kind = $1 and issue = $2 and payload @> '{"events":[{"kind":"tick"}]}'`

// RefreshQueuedTick gives each tick of project's worker lane that no run has ever claimed (no
// lease, and no attempt counted) seq and at, in one statement, and answers whether it gave one:
// the daemon queues a tick only where no such tick waits, so at most one waits. The answer is the
// statement's own count, so a tick a run claims or finishes while this runs is not counted and the
// caller queues one: a due tick is never lost to a racing claim or finish. A tick a run has
// claimed is never changed again, a retry of a failed attempt and a lease that lapsed included:
// every attempt of the row sends the bytes its first attempt sent, which the listener stores once
// under the row's key, so a late attempt cannot store an older tick beside a newer one. Its at and
// state_seq stay the pair of its last refresh, and the tick that comes due after names the
// sequence current then.
func (s *Postgres) RefreshQueuedTick(ctx context.Context, tx pgx.Tx, project string, seq int64, at time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(jsonb_set(payload, '{events,0,state_seq}', to_jsonb($3::bigint)), '{at}', to_jsonb($4::text))
		where `+tickRows+` and lease_token = '' and attempts = 0`,
		string(OutboxKindWorkerEvent), project, seq, at.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return false, fmt.Errorf("refresh the tick of %s that waits in the outbox: %w", project, err)
	}
	return tag.RowsAffected() > 0, nil
}

// RetryOutbox returns row id to the outbox, due again at nextAt, while leaseToken holds it, a lease
// an enqueue marked queued again (queuedAgainMark) included: one more attempt, its lease cleared,
// and lastErr as its last error. The run failed whatever it carried, so a row queued again waits
// its backoff as any other. lastErr is a far side's error text, so the row holds
// storetext.FarSideError of it, and the caller logs the whole text (storetext.LogWhole).
//
// awaitsPodAt is the moment, by the daemon's clock, of a try that ended in a wait for the issue's
// pod (runtime.ErrAwaitsPodUpdate), nil for a try that ended any other way. The same statement
// writes the row's awaits_pod_since from it: a first wait sets the column to awaitsPodAt, a later
// one keeps the moment the first set, and any other end clears it. That column, and never the
// text of lastErr, is what every reader of such a wait tests (pods.StartWaitsForPodSQL).
func (s *Postgres) RetryOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string, awaitsPodAt *time.Time) error {
	if _, err := tx.Exec(ctx, `update outbox set attempts = attempts + 1, next_at = $3, last_error = $4,
		awaits_pod_since = case when $5::timestamptz is null then null else coalesce(awaits_pod_since, $5::timestamptz) end,
		lease_token = '', lease_until = null where id = $1 and `+heldUnder("$2"), id, leaseToken, nextAt, storetext.FarSideError(lastErr), awaitsPodAt); err != nil {
		return fmt.Errorf("retry outbox row %d: %w", id, err)
	}
	return nil
}

// NoteOutboxRefusal counts one more attempt of row id that the Envoy listener refused, or gave a
// session other than the one the row was for, while leaseToken holds it, a lease an enqueue marked
// queued again (queuedAgainMark) included, and drops the row's first publish, which that key's
// attempts sent. Nothing else writes the count, so no retry, free or re-queue of the row takes it
// back, and the next attempt's key names it (SendKey).
func (s *Postgres) NoteOutboxRefusal(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	if _, err := tx.Exec(ctx, `update outbox set refusals = refusals + 1, first_publish = null where id = $1 and `+heldUnder("$2"), id, leaseToken); err != nil {
		return fmt.Errorf("count the refused or taken attempt of outbox row %d: %w", id, err)
	}
	return nil
}

// HoldOutbox is RetryOutbox without the attempt: it puts back a row its lane claimed and did not
// run, which is a row the daemon's project release holds (the daemon's outbox.runRow), while
// leaseToken holds it, a lease an enqueue marked queued again (queuedAgainMark) included.
func (s *Postgres) HoldOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, nextAt time.Time, lastErr string) error {
	if _, err := tx.Exec(ctx, `update outbox set next_at = $3, last_error = $4,
		lease_token = '', lease_until = null where id = $1 and `+heldUnder("$2"), id, leaseToken, nextAt, lastErr); err != nil {
		return fmt.Errorf("hold outbox row %d: %w", id, err)
	}
	return nil
}

// StartFailure reads only an actual failed attempt of this exact owed start.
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

// ClearStartFailure forgets an episode's failure after the composed table ends it.
func (s *Postgres) ClearStartFailure(ctx context.Context, tx pgx.Tx, project, issue string, generation, owedEffect int64) error {
	_, err := tx.Exec(ctx, `delete from core_start_errors
		where project = $1 and issue = $2 and generation = $3 and owed_effect = $4`,
		project, issue, generation, owedEffect)
	return err
}

// RecordRefusedStart records why the engine queued no start of an owed step (the workflow's
// refuseLostStart: the deployment no longer lists its model), against that step's owed
// effect at the obligation's generation, as the start error StartFailure reads and the obligation's
// end clears. It answers whether it wrote the row: a refusal already recorded for that owed start
// writes nothing, so its caller tells the controller once.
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

// RecordLiveStartFailure records a real start failure only while both the claim's persisted start
// and the composed table still name the exact episode. The project lock precedes the claim and
// projection locks, matching the composed runner's ordering.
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
