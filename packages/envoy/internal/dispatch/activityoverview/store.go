package activityoverview

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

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
	// The pass row alone says what the last pass read. An earlier form also selected
	// max(changed_at) over the issue rows and scanned it into a non-nullable time: a pass that
	// finished over an empty table answers null there, so a successful empty fill made every
	// read of this surface fail. The aggregate decided nothing, so it is gone rather than given
	// an empty case.
	var observed time.Time
	var completeFrom *time.Time
	var reason *string
	err := t.queryer().QueryRow(ctx,
		`select observed_at, complete_from, failed_reason from activity_overview_pass`).
		Scan(&observed, &completeFrom, &reason)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// No pass has published. Where an attempt failed, that is why, and a reader is told so
		// rather than being left with a figure that is missing for no stated reason.
		return t.missingPass(ctx)
	case err != nil:
		return Source{}, err
	}
	source := Source{Observed: observed, CompleteFrom: completeFrom}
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

// fill rewrites the derived rows of every issue that changed since the last pass, and records the
// pass. It runs in one transaction, so a read sees one pass or the one before it, never a mix.
//
// It reads the `issues` table directly, which is this server's pattern for that table rather
// than an exception to the ownership rule: 172 files of other modules read it, among them
// delivery, access, going and the api package, and dispatch-issues exports no issue-row reader
// to use instead. The pass reads six of its columns: the key, the project, the status, the
// priority, whether a session holds it now (the claim, never the assignee) and when it last
// changed.
func (t *Tables) fill(ctx context.Context, now time.Time) (carried int, backlog bool, err error) {
	tx, err := t.Pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	cursor, err := readCursor(ctx, tx)
	if err != nil {
		return 0, false, err
	}
	// The batch is named before it is written, so the cursor advances over exactly the issues
	// this pass carried - including the ones whose rows did not change. A cursor taken from the
	// rows instead would stand still on a batch that changed nothing and read it again for ever.
	batch, edge, err := nextBatch(ctx, tx, cursor)
	if err != nil {
		return 0, false, err
	}
	if len(batch) == 0 {
		// Nothing has changed since the cursor. The pass still records itself, so a reader can
		// see when it last ran, and it writes no issue row: this is the constant-cost liveness.
		if err := recordPass(ctx, tx, now); err != nil {
			return 0, false, err
		}
		return 0, false, tx.Commit(ctx)
	}
	tag, err := tx.Exec(ctx, `insert into activity_overview_issue
			(issue_key, project_key, state, blocked, filed_at, changed_at, priority, claimed, changed_at_source)
		select i.key, i.project_key,
			case
				when i.status = 'done' then 'done'
				when i.status in ('canceled', 'duplicate', 'rejected') then 'closed_other'
				when i.status is null or i.status = '' then 'unknown'
				else 'open'
			end,
			-- An issue waits on an open prerequisite: a blocked_by link whose target issue is
			-- itself not done and not closed. This rule is derived from this schema, not carried
			-- over from the database the preview read.
			--
			-- What stood here read issue_blockers with cleared_at is null, and this schema has
			-- neither: no such relation, and no such column. The missing relation was the lesser
			-- half. Had only the name been wrong, replacing it would have produced a wrong number
			-- rather than a failing query, and a wrong number is the harder fault: it runs, it
			-- looks like data, and nothing fails. A prerequisite here is cleared by removing the
			-- link, so the link's existence is not the answer; a link to an issue that is done
			-- blocks nothing, and counting links alone would have read as a blocked count.
			--
			-- A target whose status is null is not proof the prerequisite finished, so it blocks;
			-- a link whose target row is gone cannot be shown as open, so it does not.
			exists (
				select 1 from issue_links l join issues t on t.key = l.target_key
				where l.issue_key = i.key and l.kind = 'blocked_by'
					and (t.status is null or t.status not in ('done', 'canceled', 'duplicate', 'rejected'))
			),
			i.created_at, $1, i.priority, i.claimed_by is not null, coalesce(i.last_event_at, i.created_at)
		from issues i where i.key = any($2::text[])
		on conflict (issue_key) do update set project_key = excluded.project_key,
			state = excluded.state, blocked = excluded.blocked, filed_at = excluded.filed_at,
			changed_at = excluded.changed_at, priority = excluded.priority, claimed = excluded.claimed,
			changed_at_source = excluded.changed_at_source
		where (activity_overview_issue.state, activity_overview_issue.blocked,
			activity_overview_issue.project_key, activity_overview_issue.filed_at,
			activity_overview_issue.priority, activity_overview_issue.claimed,
			activity_overview_issue.changed_at_source)
			is distinct from (excluded.state, excluded.blocked, excluded.project_key, excluded.filed_at,
			excluded.priority, excluded.claimed, excluded.changed_at_source)`,
		now, batch)
	if err != nil {
		return 0, false, fmt.Errorf("fill the overview's issue rows: %w", err)
	}
	if err := advanceCursor(ctx, tx, edge, len(batch)); err != nil {
		return 0, false, fmt.Errorf("move the overview's cursor: %w", err)
	}
	// The rows of issues that are gone are dropped only once the cursor has caught up, because
	// a catch-up pass has read a prefix of the issues and everything beyond it would look gone.
	if _, err := tx.Exec(ctx, `delete from activity_overview_issue a
		where (select caught_up from activity_overview_cursor)
			and not exists (select 1 from issues i where i.key = a.issue_key)`); err != nil {
		return 0, false, fmt.Errorf("drop the overview rows of issues that are gone: %w", err)
	}
	if err := recordPass(ctx, tx, now); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	// A batch that came back full means more issues changed than one pass carries. The loop is
	// told, so it wakes again at once: a bound on the batch must not become a wait for the
	// timed tick, which would turn a backlog into fifteen-minute stalls.
	return int(tag.RowsAffected()), len(batch) == fillBatch, nil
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

// cursor is how far a committed pass has read the issues: the newest last_event_at it carried
// and the key that breaks that moment's tie, with whether the first full read has caught up.
type cursor struct {
	through  *time.Time
	key      *string
	caughtUp bool
}

func readCursor(ctx context.Context, q store.Queryer) (cursor, error) {
	var read cursor
	err := q.QueryRow(ctx, `select through, key, caught_up from activity_overview_cursor`).
		Scan(&read.through, &read.key, &read.caughtUp)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// No pass has read anything, so the next one starts at the beginning. That is the
		// catch-up at boot: it is the same path as the catch-up after a reconnect.
		return cursor{}, nil
	case err != nil:
		return cursor{}, fmt.Errorf("read the overview's cursor: %w", err)
	}
	return read, nil
}

// The cursor moves in the same transaction as the rows it describes, so a pass that fails for
// any reason - including a failure to move the cursor - leaves both alone and the next pass reads
// the same issues again. That is the deliberate choice: a cursor that moved without its rows
// would step over issues that were never carried, and no later pass would read them, so the page
// would be wrong with nothing to show for it. Losing a batch costs one pass; losing an issue
// costs a reader who cannot tell.

// recordPass publishes this pass: what it read and through when, and that it did not fail. A
// pass that carried no issue records itself too, so a reader can see when the loop last ran.
func recordPass(ctx context.Context, tx pgx.Tx, now time.Time) error {
	if _, err := tx.Exec(ctx, `insert into activity_overview_pass (one, observed_at, complete_from, failed_reason)
		values (true, $1, null, null)
		on conflict (one) do update set observed_at = excluded.observed_at,
			complete_from = excluded.complete_from, failed_reason = null`, now); err != nil {
		return fmt.Errorf("record the overview's pass: %w", err)
	}
	return nil
}

// batchEdge is the last issue of a batch in the pass's order: the cursor the next pass resumes
// at.
type batchEdge struct {
	at  time.Time
	key string
}

// nextBatch names the issues that changed since the cursor, oldest change first, bounded to one
// batch, and the edge the cursor moves to.
func nextBatch(ctx context.Context, q store.Queryer, from cursor) ([]string, batchEdge, error) {
	// last_event_at is nullable, and an issue that has never had an event still has to be
	// carried and ordered, so the change moment is that or the filing: one definite moment per
	// issue, the same one the row stores and the cursor walks.
	rows, err := q.Query(ctx, `select key, coalesce(last_event_at, created_at) as at from issues
		where ($1::timestamptz is null
				or coalesce(last_event_at, created_at) > $1
				or (coalesce(last_event_at, created_at) = $1 and key > $2::text))
		order by at, key
		limit $3`, from.through, from.key, fillBatch)
	if err != nil {
		return nil, batchEdge{}, fmt.Errorf("read the issues that changed since the overview's cursor: %w", err)
	}
	defer rows.Close()
	var keys []string
	var edge batchEdge
	for rows.Next() {
		var key string
		var at time.Time
		if err := rows.Scan(&key, &at); err != nil {
			return nil, batchEdge{}, err
		}
		keys = append(keys, key)
		edge = batchEdge{at: at, key: key}
	}
	return keys, edge, rows.Err()
}

// advanceCursor moves the cursor to the last issue this batch carried, in the same transaction
// as the rows, so a pass that does not commit leaves the cursor where it was and the next pass
// reads the same issues again rather than stepping over them. A batch short of its bound means
// the pass caught up with the issues, which is when rows of issues that are gone may be dropped.
func advanceCursor(ctx context.Context, tx pgx.Tx, edge batchEdge, carried int) error {
	_, err := tx.Exec(ctx, `insert into activity_overview_cursor (one, through, key, caught_up)
		values (true, $1, $2, $3)
		on conflict (one) do update set through = excluded.through, key = excluded.key,
			caught_up = activity_overview_cursor.caught_up or excluded.caught_up`,
		edge.at, edge.key, carried < fillBatch)
	return err
}
