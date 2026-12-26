package activityoverview

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Tables reads and fills this module's two tables: activity_overview_issue, one row of the
// derived state of each issue, and activity_overview_pass, the one row that says what the last
// pass read and through when. No request writes either; the woken loop in worker.go does.
type Tables struct {
	Pool *store.Pool
	// read is the connection the table reads run on. It is nil outside a snapshot, where each
	// read takes its own connection, and the snapshot's transaction inside one.
	read store.Queryer
}

// queryer is what this surface's reads run on: the snapshot's transaction where one is open, and
// the pool otherwise.
func (t *Tables) queryer() store.Queryer {
	if t.read != nil {
		return t.read
	}
	return t.Pool
}

// Snapshot runs fn over one repeatable-read view of this module's tables, so the pass metadata a
// figure claims from and the rows it counts are the same pass. Without it a worker's commit
// between two statements mixes a pass's metadata with the next pass's rows, and the answer's
// claim describes neither.
//
// It is read-only and deferrable, so it takes no snapshot the writer must wait behind, and it
// covers this module's own tables alone: the pull request reads are live by design and say so.
func (t *Tables) Snapshot(ctx context.Context, fn func(*Tables) error) error {
	tx, err := t.Pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:       pgx.RepeatableRead,
		AccessMode:     pgx.ReadOnly,
		DeferrableMode: pgx.Deferrable,
	})
	if err != nil {
		return fmt.Errorf("open the overview's read snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(&Tables{Pool: t.Pool, read: tx}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// passTimeout bounds one read of the tables, so a request never waits on a lock longer than a
// route's own deadline allows.
const passTimeout = 5 * time.Second

// noPass is the reason a figure is unknown before any pass has filled the tables.
const noPass = "no pass has read the issue rows yet"

// LastPass is what the last pass left: the source state every figure of a read claims from. A
// table with no row is a missing source, not an empty one, so no figure shows a zero.
func (t *Tables) LastPass(ctx context.Context) (Source, error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	var observed time.Time
	var completeFrom *time.Time
	var reason *string
	var pending bool
	err := t.queryer().QueryRow(ctx,
		`select observed_at, complete_from, failed_reason, pending from activity_overview_pass`).
		Scan(&observed, &completeFrom, &reason, &pending)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// No pass has published. Where an attempt failed, that is why, and a reader is told so
		// rather than being left with a figure that is missing for no stated reason.
		return t.missingPass(ctx)
	case err != nil:
		return Source{}, err
	}
	source := Source{Observed: observed, CompleteFrom: completeFrom, Pending: pending}
	if reason != nil {
		// The pass that failed left the rows of the pass before it, so the figures keep their
		// numbers and say how old they are, rather than showing nothing.
		source.Behind, source.Reason = true, *reason
	}
	return source, nil
}

// counts are the issues of the selection at the cut by what the rows say of each. An issue whose
// state the rows do not name counts as unknown, never as open or done.
type counts struct {
	Total, Open, Done, ClosedOther, Unknown, Blocked int
}

// missingPass is the source of a surface no pass has published: missing, with the reason the
// last attempt failed where one did.
func (t *Tables) missingPass(ctx context.Context) (Source, error) {
	var reason string
	err := t.queryer().QueryRow(ctx, `select reason from activity_overview_attempt`).Scan(&reason)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Source{Missing: true, Reason: noPass}, nil
	case err != nil:
		return Source{}, err
	}
	return Source{Missing: true, Reason: reason}, nil
}

// Counts reads the issues of the selection at the cut from the derived rows alone.
func (t *Tables) Counts(ctx context.Context, selection Selection) (counts, error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	all, sees := selection.sees()
	var read counts
	err := t.queryer().QueryRow(ctx, `select count(*),
			count(*) filter (where state = 'open'), count(*) filter (where state = 'done'),
			count(*) filter (where state = 'closed_other'), count(*) filter (where state = 'unknown'),
			-- Waiting on an open prerequisite is read here, not stored: a link is added and
			-- removed without touching its issue, so a pass that carries changed issues would
			-- never carry a link change and the stored flag would go stale. The read is indexed
			-- (issue_links_target) and runs inside the answer's own snapshot.
			count(*) filter (where exists (
			select 1 from issue_links l join issues t on t.key = l.target_key
			where l.issue_key = a.issue_key and l.kind = 'blocked_by'
				and (t.status is null or t.status not in ('done', 'canceled', 'duplicate', 'rejected'))
		))
		from activity_overview_issue a
		where project_key = $1 and filed_at < $2
			-- the caller's access, inside the selection and before the counts above aggregate
			and ($3::boolean or project_key = any($4::text[]))`,
		selection.Project, selection.To, all, sees).
		Scan(&read.Total, &read.Open, &read.Done, &read.ClosedOther, &read.Unknown, &read.Blocked)
	if err != nil {
		return counts{}, err
	}
	return read, nil
}

func (t *Tables) fill(ctx context.Context, clock func() time.Time, horizon *events.Horizon) (int, bool, error) {
	safe, err := horizon.Safe(ctx)
	if err != nil {
		return 0, false, err
	}
	return t.fillThrough(ctx, clock, safe, horizon.HeldBack(safe))
}

func (t *Tables) fillThrough(ctx context.Context, clock func() time.Time, safe int64, heldBack bool) (int, bool, error) {
	tx, err := t.Pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	from, err := lockCursor(ctx, tx)
	if err != nil {
		return 0, false, err
	}
	if from.eventID == nil && safe == 0 && heldBack {
		// An open writer can leave the first observation at zero even with retained events.
		// Establish the replay boundary before scanning any issue keys.
		return 0, true, nil
	}
	now := clock().UTC()
	batch, backlog, err := from.next(ctx, tx, safe)
	if err != nil {
		return 0, false, err
	}
	changed, err := writeIssues(ctx, tx, now, batch)
	if err != nil {
		return 0, false, err
	}
	if err := from.save(ctx, tx); err != nil {
		return 0, false, err
	}
	backlog = backlog || heldBack
	if err := recordPass(ctx, tx, now, backlog); err != nil {
		return 0, false, err
	}
	return changed, backlog, tx.Commit(ctx)
}

func writeIssues(ctx context.Context, tx pgx.Tx, now time.Time, batch []string) (int, error) {
	if len(batch) == 0 {
		return 0, nil
	}
	tag, err := tx.Exec(ctx, `insert into activity_overview_issue
			(issue_key, project_key, state, filed_at, changed_at, priority, claimed, changed_at_source)
		select i.key, i.project_key,
			case
				when i.status = 'done' then 'done'
				when i.status in ('canceled', 'duplicate', 'rejected') then 'closed_other'
				when i.status is null or i.status = '' then 'unknown'
				else 'open'
			end,
			i.created_at, $1, i.priority, i.claimed_by is not null, coalesce(i.last_event_at, i.created_at)
		from issues i where i.key = any($2::text[])
		on conflict (issue_key) do update set project_key = excluded.project_key,
			state = excluded.state, filed_at = excluded.filed_at,
			changed_at = excluded.changed_at, priority = excluded.priority, claimed = excluded.claimed,
			changed_at_source = excluded.changed_at_source
		where (activity_overview_issue.state,
			activity_overview_issue.project_key, activity_overview_issue.filed_at,
			activity_overview_issue.priority, activity_overview_issue.claimed,
			activity_overview_issue.changed_at_source)
			is distinct from (excluded.state, excluded.project_key, excluded.filed_at,
			excluded.priority, excluded.claimed, excluded.changed_at_source)`,
		now, batch)
	if err != nil {
		return 0, fmt.Errorf("fill the overview's issue rows: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

// failureWriteTimeout bounds the failure write on its own. The pass it describes has already run
// out of its budget, and the context it ran under belongs to the loop: a failure write that
// waited on that context could hold the wake loop open for as long as the server runs.
const failureWriteTimeout = 5 * time.Second

// recordFailure leaves the rows of the pass before this one and says why they are the newest
// there are, so every figure of the next read states its age rather than showing nothing.
//
// It is fenced by the pass it describes. `saw` is the pass this worker read before it tried, and
// the mark lands only while that is still the published pass: another process that finished a
// pass in the meantime has moved observed_at, and marking its successful pass as failed would
// tell every reader that current data is stale. A failure before any pass ever finished has no
// row to mark, so it is recorded as the attempt it was, and a read with no pass answers missing
// with this reason rather than missing with none.
func (t *Tables) recordFailure(ctx context.Context, saw Source, reason string, at time.Time) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), failureWriteTimeout)
	defer cancel()
	if _, err := t.Pool.Exec(ctx, `insert into activity_overview_attempt (one, failed_at, reason)
		values (true, $1, $2)
		on conflict (one) do update set failed_at = excluded.failed_at, reason = excluded.reason`,
		at, reason); err != nil {
		return err
	}
	if saw.Missing {
		// No pass was published when this one began, so there is nothing of a pass to mark.
		return nil
	}
	_, err := t.Pool.Exec(ctx, `update activity_overview_pass set failed_reason = $1
		where one and observed_at = $2`, reason, saw.Observed)
	return err
}

// fillBatch bounds one pass's read of the issues. A pass carries this many changed issues at
// most and leaves the rest to the next pass, which starts where this one committed: the cost of
// a pass follows the changes, not the size of the project.
const fillBatch = 500

type cursor struct {
	eventID  *int64
	key      string
	caughtUp bool
}

func lockCursor(ctx context.Context, tx pgx.Tx) (cursor, error) {
	if _, err := tx.Exec(ctx, `insert into activity_overview_cursor (one) values (true) on conflict do nothing`); err != nil {
		return cursor{}, err
	}
	// The cursor lock orders both the batch read and the pass receipt across workers.
	if err := store.ExecLockWait(ctx, tx, `select 1 from activity_overview_cursor where one for update`); err != nil {
		return cursor{}, fmt.Errorf("lock the overview's cursor: %w", err)
	}
	var read cursor
	err := tx.QueryRow(ctx, `select event_id, key, caught_up from activity_overview_cursor where one`).
		Scan(&read.eventID, &read.key, &read.caughtUp)
	if err != nil {
		return cursor{}, fmt.Errorf("read the overview's cursor: %w", err)
	}
	return read, nil
}

// recordPass publishes this pass: what it read and through when, and that it did not fail. A
// pass that carried no issue records itself too, so a reader can see when the loop last ran.
func recordPass(ctx context.Context, tx pgx.Tx, now time.Time, pending bool) error {
	if _, err := tx.Exec(ctx, `insert into activity_overview_pass (one, observed_at, pending)
		values (true, $1, $2)
		on conflict (one) do update set observed_at = excluded.observed_at,
			complete_from = null, failed_reason = null, pending = excluded.pending`, now, pending); err != nil {
		return fmt.Errorf("record the overview's pass: %w", err)
	}
	return nil
}

func (from *cursor) next(ctx context.Context, tx pgx.Tx, safe int64) ([]string, bool, error) {
	if !from.caughtUp {
		if from.eventID == nil {
			from.eventID = new(safe)
		}
		return from.nextIssues(ctx, tx, safe)
	}
	if *from.eventID >= safe {
		return nil, false, nil
	}
	// Limit the event page before selecting unique issue keys, so unrelated events also count
	// toward the bound. A later pass can process everything the horizon has not yet proven.
	var keys []string
	var count int
	var edge int64
	err := tx.QueryRow(ctx, `
		select coalesce(max(id), $1), count(*),
			coalesce(array_agg(distinct issue_key) filter (where issue_key is not null), '{}'::text[])
		from (select id, issue_key from events where id > $1 and id <= $2 order by id limit $3) as batch`,
		*from.eventID, safe, fillBatch).Scan(&edge, &count, &keys)
	if err != nil {
		return nil, false, fmt.Errorf("read events after the overview's cursor: %w", err)
	}
	if count < fillBatch {
		edge = safe
	}
	from.eventID = new(edge)
	return keys, edge < safe, nil
}

func (from *cursor) nextIssues(ctx context.Context, tx pgx.Tx, safe int64) ([]string, bool, error) {
	rows, err := tx.Query(ctx, `select key from issues where key > $1 order by key limit $2`, from.key, fillBatch)
	if err != nil {
		return nil, false, fmt.Errorf("read the overview's initial issue batch: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, err
	}
	if len(keys) > 0 {
		from.key = keys[len(keys)-1]
	}
	from.caughtUp = len(keys) < fillBatch
	return keys, !from.caughtUp || *from.eventID < safe, nil
}

func (from cursor) save(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `update activity_overview_cursor set event_id = $1, key = $2, caught_up = $3
		where one and (event_id, key, caught_up) is distinct from ($1, $2, $3)`,
		from.eventID, from.key, from.caughtUp)
	return err
}
