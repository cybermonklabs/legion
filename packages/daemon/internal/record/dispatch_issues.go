package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type DispatchIssueRow struct {
	Key       string
	Project   string
	Status    string
	Eligible  *bool
	Seq       int64
	ClaimedBy string
	ClaimSeq  int64
	Parent    string
	Labels    []string
	Rank      string
	Place     int
	Placed    bool
}

func (s *Postgres) PutRankOrder(ctx context.Context, tx pgx.Tx, project string, revision int64, keys []string) error {
	if keys == nil {
		keys = []string{}
	}
	tag, err := tx.Exec(ctx, `with taken as (
			insert into dispatch_rank_orders as held (project, revision) values ($1, $2)
			on conflict (project) do update set revision = excluded.revision
			where held.revision < excluded.revision
			returning project),
		placed as (
			insert into dispatch_issues as held (key, project, dispatch_seq, status, order_place)
			select o.key, $1, 0, '', o.place - 1 from unnest($3::text[]) with ordinality as o(key, place)
			where exists (select from taken)
			on conflict (key) do update set order_place = excluded.order_place
			returning key)
		update dispatch_issues set order_place = null
		where project = $1 and order_place is not null and key <> all($3::text[]) and exists (select from taken)`,
		project, revision, keys)
	if err != nil {
		return fmt.Errorf("put Dispatch's committed order of %s at revision %d: %w", project, revision, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) RankOrderRevision(ctx context.Context, tx pgx.Tx, project string) (int64, error) {
	var revision int64
	if err := tx.QueryRow(ctx, `select coalesce((select revision from dispatch_rank_orders where project = $1), 0)`,
		project).Scan(&revision); err != nil {
		return 0, fmt.Errorf("read the revision of Dispatch's committed order of %s: %w", project, err)
	}
	return revision, nil
}

type Carried[T any] struct {
	Value   T
	Carried bool
}

func Carry[T any](value T) Carried[T] { return Carried[T]{Value: value, Carried: true} }

type DispatchReading struct {
	Key, Project string
	Seq          int64
	Status       Carried[string]
	Parent       Carried[string]
	Eligible     Carried[bool]
	Labels       Carried[[]string]
	Rank         Carried[string]
	ClaimedBy    string
	ClaimSeq     int64
	Applied      bool
}

func (s *Postgres) PutDispatchIssue(ctx context.Context, tx pgx.Tx, reading DispatchReading) error {
	if !reading.Status.Carried && !reading.Parent.Carried && !reading.Eligible.Carried &&
		!reading.Labels.Carried && !reading.Rank.Carried {
		return fmt.Errorf("put the Dispatch copy of %s: the reading at %d carries no value", reading.Key, reading.Seq)
	}
	status, rank := carriedOr(reading.Status, ""), carriedOr(reading.Rank, "")
	eligible, labels := carriedOr(reading.Eligible, false), carriedOr(reading.Labels, nil)
	if labels == nil {
		labels = []string{}
	}
	parent := ParentOf(carriedOr(reading.Parent, ""))
	tag, err := tx.Exec(ctx, `insert into dispatch_issues as held (key, project, dispatch_seq,
			status, status_seq, parent, parent_seq, eligible, eligible_seq, labels, labels_seq, rank, rank_seq, applied_seq)
		values ($1, $2, $3::bigint,
			$4, case when $5 then $3 else 0 end,
			$6, case when $7 then $3 else 0 end,
			case when $9 then $8::boolean end, case when $9 then $3 else 0 end,
			$10, case when $11 then $3 else 0 end,
			$12, case when $13 then $3 else 0 end,
			case when $14 then $3 else 0 end)
		on conflict (key) do update set project = excluded.project,
			dispatch_seq = greatest(held.dispatch_seq, excluded.dispatch_seq),
			status = case when $5 and (held.status_seq = 0 or held.status_seq < $3) then excluded.status else held.status end,
			status_seq = case when $5 and (held.status_seq = 0 or held.status_seq < $3) then $3 else held.status_seq end,
			parent = case when $7 and (held.parent_seq = 0 or held.parent_seq < $3) then excluded.parent else held.parent end,
			parent_seq = case when $7 and (held.parent_seq = 0 or held.parent_seq < $3) then $3 else held.parent_seq end,
			eligible = case when $9 and (held.eligible_seq = 0 or held.eligible_seq < $3) then excluded.eligible else held.eligible end,
			eligible_seq = case when $9 and (held.eligible_seq = 0 or held.eligible_seq < $3) then $3 else held.eligible_seq end,
			labels = case when $11 and (held.labels_seq = 0 or held.labels_seq < $3) then excluded.labels else held.labels end,
			labels_seq = case when $11 and (held.labels_seq = 0 or held.labels_seq < $3) then $3 else held.labels_seq end,
			rank = case when $13 and (held.rank_seq = 0 or held.rank_seq < $3) then excluded.rank else held.rank end,
			rank_seq = case when $13 and (held.rank_seq = 0 or held.rank_seq < $3) then $3 else held.rank_seq end,
			applied_seq = greatest(held.applied_seq, excluded.applied_seq)
		where $3 > 0 and (($5 and (held.status_seq = 0 or held.status_seq < $3))
			or ($7 and (held.parent_seq = 0 or held.parent_seq < $3))
			or ($9 and (held.eligible_seq = 0 or held.eligible_seq < $3))
			or ($11 and (held.labels_seq = 0 or held.labels_seq < $3))
			or ($13 and (held.rank_seq = 0 or held.rank_seq < $3))
			or ($14 and held.applied_seq < $3))`,
		reading.Key, reading.Project, reading.Seq,
		status, reading.Status.Carried,
		parent, reading.Parent.Carried,
		eligible, reading.Eligible.Carried,
		labels, reading.Labels.Carried,
		rank, reading.Rank.Carried,
		reading.Applied)
	if err != nil {
		return fmt.Errorf("put the Dispatch copy of %s: %w", reading.Key, err)
	}
	noteRowsWritten(ctx, tag)
	return s.PutDispatchClaim(ctx, tx, reading.Key, reading.ClaimedBy, reading.ClaimSeq)
}

func (s *Postgres) PutDispatchStatusAt(ctx context.Context, tx pgx.Tx, key string, seq int64, status string) error {
	tag, err := tx.Exec(ctx, `update dispatch_issues set status = $3 where key = $1 and status_seq <= $2`, key, seq, status)
	if err != nil {
		return fmt.Errorf("put the status %s of the Dispatch copy of %s at %d: %w", status, key, seq, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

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
	rows, err := tx.Query(ctx, `with unordered as (delete from dispatch_rank_orders where project = $1),
		removed as (delete from dispatch_issues where project = $1 returning key)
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

const dispatchIssueColumns = `select i.key, i.project, i.status, i.eligible, i.dispatch_seq,
	coalesce(c.claimed_by, ''), coalesce(c.claim_seq, 0), coalesce(i.parent, ''), i.labels, i.rank, i.order_place
	from dispatch_issues i left join dispatch_claims c on c.key = i.key`

func (s *Postgres) DispatchIssues(ctx context.Context, tx pgx.Tx, project string) ([]DispatchIssueRow, error) {
	mirrored, err := queryDispatchIssues(ctx, tx, dispatchIssueColumns+` where i.project = $1 order by i.key`, project)
	if err != nil {
		return nil, fmt.Errorf("list the Dispatch mirror of %s: %w", project, err)
	}
	return mirrored, nil
}

func (s *Postgres) DispatchIssuesOf(ctx context.Context, tx pgx.Tx, keys []string) ([]DispatchIssueRow, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	mirrored, err := queryDispatchIssues(ctx, tx, dispatchIssueColumns+` where i.key = any($1) order by i.key`, keys)
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch mirror of %v: %w", keys, err)
	}
	return mirrored, nil
}

func (s *Postgres) DispatchChildren(ctx context.Context, tx pgx.Tx, parents []string) (map[string][]DispatchIssueRow, error) {
	children := make(map[string][]DispatchIssueRow, len(parents))
	if len(parents) == 0 {
		return children, nil
	}
	mirrored, err := queryDispatchIssues(ctx, tx, dispatchIssueColumns+` where i.parent = any($1) order by i.key`, parents)
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch children of %v: %w", parents, err)
	}
	for _, row := range mirrored {
		children[row.Parent] = append(children[row.Parent], row)
	}
	return children, nil
}

func (s *Postgres) HasDispatchChildren(ctx context.Context, tx pgx.Tx, parent string) (bool, error) {
	var has bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from dispatch_issues where parent = $1)`, parent).Scan(&has); err != nil {
		return false, fmt.Errorf("read whether %s has a Dispatch child: %w", parent, err)
	}
	return has, nil
}

func queryDispatchIssues(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]DispatchIssueRow, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var mirrored []DispatchIssueRow
	for rows.Next() {
		var row DispatchIssueRow
		var place *int
		if err := rows.Scan(&row.Key, &row.Project, &row.Status, &row.Eligible, &row.Seq,
			&row.ClaimedBy, &row.ClaimSeq, &row.Parent, &row.Labels, &row.Rank, &place); err != nil {
			return nil, err
		}
		if place != nil {
			row.Place, row.Placed = *place, true
		}
		mirrored = append(mirrored, row)
	}
	return mirrored, rows.Err()
}
