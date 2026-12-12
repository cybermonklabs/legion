package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func (s *Postgres) PutDispatchIssue(ctx context.Context, tx pgx.Tx, reading DispatchReading) error {
	if !reading.Status.Carried && !reading.Parent.Carried && !reading.Blockers.Carried &&
		!reading.Labels.Carried && !reading.Rank.Carried {
		return fmt.Errorf("put the Dispatch copy of %s: the reading at %d carries no value", reading.Key, reading.Seq)
	}
	// A zero sequence is no reading of Dispatch's at all: it is a fact the daemon minted from its
	// own record. Written, it would put a value the daemon means into the copy as Dispatch's, on a
	// new row or over a value no reading has written yet, which any reading fills (sequence 0).
	// Such a fact writes nothing, and the next event, the periodic turn or the next boot writes
	// what Dispatch says.
	if reading.Seq == 0 {
		return nil
	}
	// A value the reading does not carry goes into a new row as its column's default, and a nil
	// list it carries as the empty list, since neither list column takes null; a parent of none
	// is null.
	status, rank := carriedOr(reading.Status, ""), carriedOr(reading.Rank, "")
	blockers, labels := carriedOr(reading.Blockers, nil), carriedOr(reading.Labels, nil)
	if blockers == nil {
		blockers = []string{}
	}
	if labels == nil {
		labels = []string{}
	}
	parent := ParentOf(carriedOr(reading.Parent, ""))
	// Each value carried is inserted at the reading's sequence, and each one not carried at 0.
	// Over a row that exists, each value the reading carries changes, with its sequence, only where
	// no reading has written it (0) or an older one did. The applied sequence rises to the
	// reading's own only for an applied reading, and only where it stands lower: an issue fact is
	// applied at a sequence the values may already hold, from a turn's re-read or a listing that
	// read the issue after the fact was published, so it is fenced apart from them. The where clause
	// skips a reading that would replace no value and raise no applied sequence, so the project and
	// the row's sequence move only with one of those.
	tag, err := tx.Exec(ctx, `insert into dispatch_issues as held (key, project, dispatch_seq,
			status, status_seq, parent, parent_seq, blockers, blockers_seq, labels, labels_seq, rank, rank_seq, applied_seq)
		values ($1, $2, $3::bigint,
			$4, case when $5 then $3 else 0 end,
			$6, case when $7 then $3 else 0 end,
			$8, case when $9 then $3 else 0 end,
			$10, case when $11 then $3 else 0 end,
			$12, case when $13 then $3 else 0 end,
			case when $14 then $3 else 0 end)
		on conflict (key) do update set project = excluded.project,
			dispatch_seq = greatest(held.dispatch_seq, excluded.dispatch_seq),
			status = case when $5 and (held.status_seq = 0 or held.status_seq < $3) then excluded.status else held.status end,
			status_seq = case when $5 and (held.status_seq = 0 or held.status_seq < $3) then $3 else held.status_seq end,
			parent = case when $7 and (held.parent_seq = 0 or held.parent_seq < $3) then excluded.parent else held.parent end,
			parent_seq = case when $7 and (held.parent_seq = 0 or held.parent_seq < $3) then $3 else held.parent_seq end,
			blockers = case when $9 and (held.blockers_seq = 0 or held.blockers_seq < $3) then excluded.blockers else held.blockers end,
			blockers_seq = case when $9 and (held.blockers_seq = 0 or held.blockers_seq < $3) then $3 else held.blockers_seq end,
			labels = case when $11 and (held.labels_seq = 0 or held.labels_seq < $3) then excluded.labels else held.labels end,
			labels_seq = case when $11 and (held.labels_seq = 0 or held.labels_seq < $3) then $3 else held.labels_seq end,
			rank = case when $13 and (held.rank_seq = 0 or held.rank_seq < $3) then excluded.rank else held.rank end,
			rank_seq = case when $13 and (held.rank_seq = 0 or held.rank_seq < $3) then $3 else held.rank_seq end,
			applied_seq = greatest(held.applied_seq, excluded.applied_seq)
		where ($5 and (held.status_seq = 0 or held.status_seq < $3))
			or ($7 and (held.parent_seq = 0 or held.parent_seq < $3))
			or ($9 and (held.blockers_seq = 0 or held.blockers_seq < $3))
			or ($11 and (held.labels_seq = 0 or held.labels_seq < $3))
			or ($13 and (held.rank_seq = 0 or held.rank_seq < $3))
			or ($14 and held.applied_seq < $3)`,
		reading.Key, reading.Project, reading.Seq,
		status, reading.Status.Carried,
		parent, reading.Parent.Carried,
		blockers, reading.Blockers.Carried,
		labels, reading.Labels.Carried,
		rank, reading.Rank.Carried,
		reading.Applied)
	if err != nil {
		return fmt.Errorf("put the Dispatch copy of %s: %w", reading.Key, err)
	}
	// A reading the fences refuse whole writes no row, so it changes nothing a pass reads.
	noteRowsWritten(ctx, tag)
	noteMirrorWrite(ctx, tag, reading.Key)
	return s.PutDispatchClaim(ctx, tx, reading.Key, reading.ClaimedBy, reading.ClaimSeq)
}

// carriedOr is the value a reading carries, or none when it does not carry one.
func carriedOr[T any](value Carried[T], none T) T {
	if value.Carried {
		return value.Value
	}
	return none
}

func (s *Postgres) TakeDispatchRefill(ctx context.Context, tx pgx.Tx, project string) ([]string, bool, error) {
	tag, err := tx.Exec(ctx, `update dispatch_issue_refills set refilled_at = now()
		where project = $1 and refilled_at is null`, project)
	if err != nil {
		return nil, false, fmt.Errorf("take the Dispatch copy's refill mark of %s: %w", project, err)
	}
	if tag.RowsAffected() == 0 {
		return nil, false, nil
	}
	rows, err := tx.Query(ctx, `with removed as (delete from dispatch_issues where project = $1 returning key)
		select key from removed order by key`, project)
	if err != nil {
		return nil, false, fmt.Errorf("empty the Dispatch copy of %s: %w", project, err)
	}
	removed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, fmt.Errorf("empty the Dispatch copy of %s: %w", project, err)
	}
	if len(removed) > 0 {
		noteRecordWrite(ctx)
	}
	return removed, true, nil
}

func (s *Postgres) PutDispatchClaim(ctx context.Context, tx pgx.Tx, key, holder string, seq int64) error {
	if seq <= 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, `insert into dispatch_claims (key, claimed_by, claim_seq) values ($1, $2, $3)
		on conflict (key) do update set claimed_by = excluded.claimed_by, claim_seq = excluded.claim_seq
		where dispatch_claims.claim_seq < excluded.claim_seq`,
		key, holder, seq)
	if err != nil {
		return fmt.Errorf("put the Dispatch claim of %s: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) DispatchIssueApplied(ctx context.Context, tx pgx.Tx, key string) (int64, error) {
	var seq int64
	err := tx.QueryRow(ctx, `select applied_seq from dispatch_issues where key = $1`, key).Scan(&seq)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return 0, nil
	case err != nil:
		return 0, fmt.Errorf("read the sequence of the newest issue fact of %s the daemon applied: %w", key, err)
	}
	return seq, nil
}

func (s *Postgres) DispatchClaim(ctx context.Context, tx pgx.Tx, key string) (string, error) {
	var holder string
	err := tx.QueryRow(ctx, `select claimed_by from dispatch_claims where key = $1`, key).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the Dispatch claim of %s: %w", key, err)
	}
	return holder, nil
}

func (s *Postgres) DispatchIssues(ctx context.Context, tx pgx.Tx, project string) ([]DispatchIssueRow, error) {
	mirrored, err := queryDispatchIssues(ctx, tx, `select i.key, i.project, i.status, i.blockers, i.dispatch_seq, coalesce(c.claimed_by, ''), coalesce(c.claim_seq, 0), coalesce(i.parent, ''), i.labels, i.rank
		from dispatch_issues i left join dispatch_claims c on c.key = i.key
		where i.project = $1 order by i.key`, project)
	if err != nil {
		return nil, fmt.Errorf("list the Dispatch mirror of %s: %w", project, err)
	}
	return mirrored, nil
}

// DispatchIssuesOf reads the keys a judgement names and every key their rows wait on in one
// statement: the set is built first, from the keys and the blockers of their rows, and the rows are
// then read by primary key, so the read never scans the project's mirror.
//
// It names no project at all: a key the judgement asks for is read whatever project it is in,
// since an issue may wait on an issue of another project and a blocker whose row the judgement
// cannot read counts as unfinished for ever (blockers.Blocked), which would hold its slot back
// for good. The table is keyed by the issue alone, so a key names one row and project is the
// row's own. DispatchIssues keeps its project term, since it is the daemon's listing of its own
// project; DispatchChildren names no project either, since a parent's children may be of any.
func (s *Postgres) DispatchIssuesOf(ctx context.Context, tx pgx.Tx, keys []string) ([]DispatchIssueRow, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	mirrored, err := queryDispatchIssues(ctx, tx, `select i.key, i.project, i.status, i.blockers, i.dispatch_seq, coalesce(c.claimed_by, ''), coalesce(c.claim_seq, 0), coalesce(i.parent, ''), i.labels, i.rank
		from dispatch_issues i left join dispatch_claims c on c.key = i.key
		where i.key = any(array(
			select unnest($1::text[])
			union select unnest(judged.blockers) from dispatch_issues judged where judged.key = any($1)))
		order by i.key`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch mirror of %v: %w", keys, err)
	}
	return mirrored, nil
}

// DispatchChildren groups the mirror's children of each of parents under the parent they name, in
// every project. A later step reads it to decide whether a parent's own first phase waits for a
// child of its own that is still open, which is a question about every child Dispatch knows of,
// recorded here or not, so it is the mirror that answers it rather than the daemon's records. A
// child of another project is a child as well: Dispatch takes a parent of any project, the
// controller tick writes such a child's row under its own project (workflowRuntime.readObserved),
// and the parent waits for it as for a child of its own (ChildOpen).
func (s *Postgres) DispatchChildren(ctx context.Context, tx pgx.Tx, parents []string) (map[string][]DispatchIssueRow, error) {
	children := make(map[string][]DispatchIssueRow, len(parents))
	if len(parents) == 0 {
		return children, nil
	}
	mirrored, err := queryDispatchIssues(ctx, tx, `select i.key, i.project, i.status, i.blockers, i.dispatch_seq, coalesce(c.claimed_by, ''), coalesce(c.claim_seq, 0), coalesce(i.parent, ''), i.labels, i.rank
		from dispatch_issues i left join dispatch_claims c on c.key = i.key
		where i.parent = any($1) order by i.key`, parents)
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch children of %v: %w", parents, err)
	}
	for _, row := range mirrored {
		children[row.Parent] = append(children[row.Parent], row)
	}
	return children, nil
}

// HasDispatchChildren answers whether the mirror holds a child of parent, in any project as
// DispatchChildren reads them, in one exists query.
func (s *Postgres) HasDispatchChildren(ctx context.Context, tx pgx.Tx, parent string) (bool, error) {
	var has bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from dispatch_issues where parent = $1)`, parent).Scan(&has); err != nil {
		return false, fmt.Errorf("read whether %s has a Dispatch child: %w", parent, err)
	}
	return has, nil
}

// WaitsEndedBy is each recorded run of project whose wait one of keys can have ended, ordered by
// key: keys are the issues one fact wrote or mirrored (IssuesWritten, IssuesMirrored), and the
// pass rule runs the fact's pass in its own transaction where this finds a run, so the run takes
// its row back in the transaction that ended its wait (admit's Admission.Apply). A run is an issue
// of project with permission for its current generation (Continues) and still in the workflow: a
// phase short of done and a status OutOfWorkflowStatuses does not hold. It finds three kinds:
//
//   - a run whose row went back for a wait (Issue.ReleasedForWaitAt) and whose blocked-by links,
//     as its row of the copy holds them, are all done now, one of them a key of keys: a link is a
//     wait until the copy shows its issue done (blockers.Unfinished);
//   - the parent of a key of keys, as the key's row of the copy or its record names it, that waits
//     on its children — in awaiting_children, held before its retro for them (HeldForChildren),
//     or released for a wait, as a parent whose first phase waits for its children is — where no
//     child of it is open now, that key among them: its children are the rows of the copy that
//     name it as parent and the records of its tree that do, and a child is open unless the copy
//     shows it done or iceboxed, or its record has merged its work (verifying) or left the
//     workflow (ChildOpen, closedByRecord). A key whose close leaves a sibling open ends no wait;
//   - a key of keys that waits on a person (awaiting_person) with its wait answered, as
//     Issue.Answered reads it: a person's answer of the ask it waits on, their approval of the
//     design document its gate waits on, or any other act that answers the wait, which the fact
//     that applies the act writes on the root's own record (workflow's answerWait), so the root is
//     a key of that fact's.
//
// It is one statement and reads no live records of the project (LiveIssues). The keys' own rows of
// the copy, their own records and their parents' records are read by primary key, and a waiting
// parent's children by the copy's parent column and its tree; the project's records are read, for
// the runs that wait on a link, only where the copy shows a key of keys done, so a fact that closes
// nothing and names no waiting parent costs the read of its own keys' rows. No keys read nothing.
func (s *Postgres) WaitsEndedBy(ctx context.Context, tx pgx.Tx, project string, keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `with done as (
			select key from dispatch_issues where key = any($2) and status = 'done'
		), waiting as (
			select above.key, above.tree from issues above
			where above.key in (select named.parent from dispatch_issues named where named.key = any($2)
					union select recorded.parent from issues recorded where recorded.key = any($2))
				and above.project = $1 and above.run_permit_generation = above.generation
				and above.phase <> 'done' and above.status <> all($3)
				and (above.phase = 'awaiting_children' or (above.phase = 'held' and above.hold_reason = $4)
					or above.released_for_wait_at is not null)
		), children as (
			select parent, key from dispatch_issues where parent in (select key from waiting)
			union select child.parent, child.key from issues child join waiting on child.tree = waiting.tree and child.parent = waiting.key
		), still_open as (
			select parent from children
			where not exists (select 1 from dispatch_issues shown where shown.key = children.key and shown.status in ('done', 'icebox'))
				and not exists (select 1 from issues kept where kept.key = children.key
					and (kept.phase in ('done', 'verifying') or kept.status = any($3)))
		)
		select run.key from issues run join dispatch_issues links on links.key = run.key
		where exists (select 1 from done) and run.project = $1 and run.run_permit_generation = run.generation
			and run.phase <> 'done' and run.status <> all($3) and run.released_for_wait_at is not null
			and links.blockers && array(select key from done)
			and not exists (select 1 from unnest(links.blockers) as link (key)
				left join dispatch_issues blocker on blocker.key = link.key where blocker.status is distinct from 'done')
		union
		select waiting.key from waiting
		where waiting.key in (select parent from children where key = any($2))
			and not exists (select 1 from still_open where still_open.parent = waiting.key)
		union
		select answered.key from issues answered
		where answered.key = any($2) and answered.project = $1 and answered.run_permit_generation = answered.generation
			and answered.phase = 'awaiting_person' and answered.awaiting_answered_at is not null and answered.status <> all($3)
		order by 1`, project, keys, OutOfWorkflowStatuses, string(HoldForChildren))
	if err != nil {
		return nil, fmt.Errorf("read the runs of %s whose wait %v ended: %w", project, keys, err)
	}
	runs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the runs of %s whose wait %v ended: %w", project, keys, err)
	}
	return runs, nil
}

// queryDispatchIssues is every row of the copy query selects with args, in its order; an empty
// list of blockers or labels reads as an empty list.
func queryDispatchIssues(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]DispatchIssueRow, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var mirrored []DispatchIssueRow
	for rows.Next() {
		var row DispatchIssueRow
		if err := rows.Scan(&row.Key, &row.Project, &row.Status, &row.Blockers, &row.Seq, &row.ClaimedBy, &row.ClaimSeq, &row.Parent, &row.Labels, &row.Rank); err != nil {
			return nil, err
		}
		mirrored = append(mirrored, row)
	}
	return mirrored, rows.Err()
}
