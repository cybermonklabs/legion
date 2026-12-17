package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// DispatchIssueRow is one row of the daemon's copy of Dispatch's issues: what the readings of
// Dispatch said about an issue of the project, whether or not the daemon records the issue itself.
// Each of its five values, Status, Parent, Blockers, Labels and Rank, is the one shown by the
// reading of the highest sequence that carried it, the first such reading where two share that
// sequence, and keeps that reading's sequence beside it in the table (PutDispatchIssue); Seq is
// the highest sequence of any reading the row took. Blockers are the keys the issue waits on, in
// Dispatch's own order, Parent the key of its Dispatch parent ("" for none), Labels its labels and
// Rank its board rank. A value no reading has written holds its column's default: "", no parent,
// or no keys or labels. ClaimedBy is who Dispatch showed holding the issue's claim, `<kind>:<id>`
// ("" for nobody), and ClaimSeq the sequence of the reading that showed it, 0 when none has. The
// claim is kept apart from the row, with a fence of its own, since a claim event says nothing of
// the issue's values and may arrive before the issue's first reading (PutDispatchClaim).
type DispatchIssueRow struct {
	Key       string
	Project   string
	Status    string
	Blockers  []string
	Seq       int64
	ClaimedBy string
	ClaimSeq  int64
	Parent    string
	Labels    []string
	Rank      string
	// Merge is the issue's merge read as a blocker (Store.PutBlockerMerge), nil where none is
	// stored; Accepted is the generation of the issue at which it accepted each blocker's merge
	// (Store.AcceptBlockers). Only DispatchIssuesOf reads them.
	Merge    *BlockerMerge
	Accepted map[string]uint64
	// MergeRuleOff says no merge ends a wait for this row's reader (blockers.WithMergeRule): Merge
	// and Accepted then read empty, and the reader plans no merge read and writes no cut.
	MergeRuleOff bool
}

// Carried is one value a reading of Dispatch carries; its zero value is a value the reading does
// not carry, which the write leaves as the copy holds it.
type Carried[T any] struct {
	Value   T
	Carried bool
}

// Carry is value, carried.
func Carry[T any](value T) Carried[T] { return Carried[T]{Value: value, Carried: true} }

// DispatchReading is one reading of a Dispatch issue at Seq, the sequence Dispatch had run to when
// it was read: the values it carries, and the claim it showed (ClaimSeq above zero). Applied says
// the reading is an issue fact the daemon applies through its handlers — an issue event, or a view
// intake let through — rather than a reading that decides nothing: a listing, the periodic turn's
// re-read, or the release's read of the children it adopts.
type DispatchReading struct {
	Key, Project string
	Seq          int64
	Status       Carried[string]
	Parent       Carried[string] // Value "" is Dispatch showing no parent
	Blockers     Carried[[]string]
	Labels       Carried[[]string]
	Rank         Carried[string]
	ClaimedBy    string
	ClaimSeq     int64
	Applied      bool
}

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
	rows, err := tx.Query(ctx, `select i.key, i.project, i.status, i.blockers, i.dispatch_seq, coalesce(c.claimed_by, ''), coalesce(c.claim_seq, 0), coalesce(i.parent, ''), i.labels, i.rank,
			m.read_at, m.known, m.pull_requests, m.history_known, m.reopened_at, m.seq, m.status, m.planned,
			(select jsonb_object_agg(a.blocker, a.generation) from blocker_acceptances a where a.dependent = i.key),
			(select coalesce(jsonb_agg(jsonb_build_object('repo', coalesce(p.repo, named.repo), 'number', named.number, 'state', p.state, 'branch', p.branch, 'base', p.base,
					'defaultBranch', case when lower(coalesce(p.repo, named.repo)) in (lower(r.repo), lower(r.github_repo)) then r.default_branch
						else coalesce((select d.default_branch from repository_default_branches d where d.repo = lower(coalesce(p.repo, named.repo))), '') end,
					'mergedAt', p.merged_at)) filter (where named.number is not null), '[]'::jsonb)
				from issues r left join lateral (
					select distinct on (lower(source.repo), source.number) source.repo, source.number from (
						select own.repo, own.number from pull_requests own where own.issue = r.key
						union all select link.repo, link.number from pull_request_links link where link.issue = r.key
						union all select element->>'repo', (element->>'number')::int
							from blocker_tracks held, jsonb_array_elements(coalesce(held.attributed, '[]'::jsonb)) element where held.issue = r.key
					) source) named on true
				left join pull_requests p on lower(p.repo) = lower(named.repo) and p.number = named.number
				where r.key = i.key group by r.key),
			(select jsonb_agg(jsonb_build_object('task', pt.task, 'needs', pt.needs, 'merges', pt.merges, 'branch', pt.branch,
					'unstarted', pt.state = 'waiting' or pt.state = 'stopped' and pt.running_kind = '') order by pt.task)
				from issues r join plan_tasks pt on pt.issue = r.key and pt.generation = r.generation
				where r.key = i.key and pt.state <> 'left'),
			coalesce((select coalesce(nullif(r.github_repo, ''), r.repo) from issues r where r.key = i.key), ''),
			t.history_known, t.reopened_at, t.attributed, t.status_seq, t.status
		from dispatch_issues i left join dispatch_claims c on c.key = i.key left join blocker_merges m on m.issue = i.key
			left join blocker_tracks t on t.issue = i.key
		where i.key = any(array(
			select unnest($1::text[])
			union select unnest(judged.blockers) from dispatch_issues judged where judged.key = any($1)))
		order by i.key`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch mirror of %v: %w", keys, err)
	}
	defer rows.Close()
	var mirrored []DispatchIssueRow
	for rows.Next() {
		var row DispatchIssueRow
		var readAt, reopened, trackReopened *time.Time
		var known, historyKnown, trackHistory *bool
		var seq, trackSeq *int64
		var mergeStatus, trackStatus *string
		var repo string
		var pulls, planned, accepted, recorded, tasks, attributed []byte
		if err := rows.Scan(&row.Key, &row.Project, &row.Status, &row.Blockers, &row.Seq, &row.ClaimedBy, &row.ClaimSeq, &row.Parent, &row.Labels, &row.Rank,
			&readAt, &known, &pulls, &historyKnown, &reopened, &seq, &mergeStatus, &planned, &accepted, &recorded, &tasks, &repo, &trackHistory, &trackReopened, &attributed,
			&trackSeq, &trackStatus); err != nil {
			return nil, fmt.Errorf("read the Dispatch mirror of %v: %w", keys, err)
		}
		stored, err := scanBlockerMerge(row.Key, readAt, known, pulls, historyKnown, reopened, seq, mergeStatus, planned, trackReopened)
		if err != nil {
			return nil, err
		}
		if stored != nil && (trackHistory == nil || !*trackHistory) &&
			(row.Seq > stored.Seq || trackSeq != nil && *trackSeq > stored.Seq) {
			stored.HistoryKnown = false
		}
		row.Merge = stored
		if recorded != nil {
			// The track's history runs to its own sequence. A row past it — a boot listing, or a
			// turn's re-read — shows a move the track has not timed, so the history is unknown, which
			// holds the wait until a read of the event log times it, as for the stored read above.
			// The issue's planned merges are in its GitHub repository, which every task of its plan
			// works in.
			tracked := trackHistory != nil && *trackHistory && trackSeq != nil && row.Seq <= *trackSeq
			if row.Merge, err = recordedMerge(row.Key, repo, recorded, tasks, attributed, tracked, trackReopened, stored); err != nil {
				return nil, err
			}
			if trackSeq != nil {
				row.Merge.Seq = *trackSeq
			}
			if trackStatus != nil {
				row.Merge.Status = *trackStatus
			}
		}
		if accepted != nil {
			if err := json.Unmarshal(accepted, &row.Accepted); err != nil {
				return nil, fmt.Errorf("decode the blockers %s accepted: %w", row.Key, err)
			}
		}
		mirrored = append(mirrored, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the Dispatch mirror of %v: %w", keys, err)
	}
	return mirrored, nil
}

// DispatchIssueRowsOf reads the rows DispatchIssuesOf reads, by the same key set, with no merge
// read, no acceptance and none of the subqueries that build them: with blocker_merge_ends_wait off
// nothing reads those facts (blockers.WithMergeRule), so the off path costs only the mirror read.
func (s *Postgres) DispatchIssueRowsOf(ctx context.Context, tx pgx.Tx, keys []string) ([]DispatchIssueRow, error) {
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
