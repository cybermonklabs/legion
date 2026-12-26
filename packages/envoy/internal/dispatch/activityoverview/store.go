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
type Tables struct{ Pool *store.Pool }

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
	var observed, latest time.Time
	var completeFrom *time.Time
	var reason *string
	err := t.Pool.QueryRow(ctx, `select observed_at, complete_from, failed_reason,
		(select max(changed_at) from activity_overview_issue) from activity_overview_pass`).
		Scan(&observed, &completeFrom, &reason, &latest)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Source{Missing: true, Reason: noPass}, nil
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

// Counts reads the issues of the selection at the cut from the derived rows alone.
func (t *Tables) Counts(ctx context.Context, selection Selection) (counts, error) {
	ctx, cancel := context.WithTimeout(ctx, passTimeout)
	defer cancel()
	var read counts
	err := t.Pool.QueryRow(ctx, `select count(*),
			count(*) filter (where state = 'open'), count(*) filter (where state = 'done'),
			count(*) filter (where state = 'closed_other'), count(*) filter (where state = 'unknown'),
			count(*) filter (where blocked)
		from activity_overview_issue
		where project_key = $1 and filed_at < $2`, selection.Project, selection.To).
		Scan(&read.Total, &read.Open, &read.Done, &read.ClosedOther, &read.Unknown, &read.Blocked)
	if err != nil {
		return counts{}, err
	}
	return read, nil
}

// fill rewrites the derived rows of every issue that changed since the last pass, and records the
// pass. It runs in one transaction, so a read sees one pass or the one before it, never a mix.
func (t *Tables) fill(ctx context.Context, now time.Time) (int, error) {
	tx, err := t.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `insert into activity_overview_issue
			(issue_key, project_key, state, blocked, filed_at, changed_at)
		select i.key, i.project_key,
			case
				when i.status = 'done' then 'done'
				when i.status in ('canceled', 'duplicate', 'rejected') then 'closed_other'
				when i.status is null or i.status = '' then 'unknown'
				else 'open'
			end,
			exists (select 1 from issue_blockers b where b.issue_key = i.key and b.cleared_at is null),
			i.created_at, $1
		from issues i
		on conflict (issue_key) do update set project_key = excluded.project_key,
			state = excluded.state, blocked = excluded.blocked, filed_at = excluded.filed_at,
			changed_at = excluded.changed_at
		where (activity_overview_issue.state, activity_overview_issue.blocked,
			activity_overview_issue.project_key, activity_overview_issue.filed_at)
			is distinct from (excluded.state, excluded.blocked, excluded.project_key, excluded.filed_at)`, now)
	if err != nil {
		return 0, fmt.Errorf("fill the overview's issue rows: %w", err)
	}
	if _, err := tx.Exec(ctx, `delete from activity_overview_issue a
		where not exists (select 1 from issues i where i.key = a.issue_key)`); err != nil {
		return 0, fmt.Errorf("drop the overview rows of issues that are gone: %w", err)
	}
	if _, err := tx.Exec(ctx, `insert into activity_overview_pass (one, observed_at, complete_from, failed_reason)
		values (true, $1, null, null)
		on conflict (one) do update set observed_at = excluded.observed_at,
			complete_from = excluded.complete_from, failed_reason = null`, now); err != nil {
		return 0, fmt.Errorf("record the overview's pass: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// recordFailure leaves the rows of the pass before this one and says why they are the newest
// there are, so every figure of the next read states its age rather than showing nothing.
func (t *Tables) recordFailure(ctx context.Context, reason string) error {
	_, err := t.Pool.Exec(ctx, `update activity_overview_pass set failed_reason = $1 where one`, reason)
	return err
}
