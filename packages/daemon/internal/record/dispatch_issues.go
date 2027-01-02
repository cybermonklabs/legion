package record

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type DispatchIssueRow struct {
	Key               string
	Project           string
	Status            string
	Blockers          []string
	Seq               int64
	CancelledCloseSeq int64
	ClaimedBy         string
	ClaimSeq          int64
	Parent            string
	Labels            []string
	Rank              string
}

type Carried[T any] struct {
	Value   T
	Carried bool
}

func Carry[T any](value T) Carried[T] { return Carried[T]{Value: value, Carried: true} }

type DispatchReading struct {
	Key, Project      string
	Seq               int64
	Status            Carried[string]
	CancelledCloseSeq int64
	Parent            Carried[string]
	Blockers          Carried[[]string]
	ClearBlockers     bool
	Labels            Carried[[]string]
	Rank              Carried[string]
	ClaimedBy         string
	ClaimSeq          int64
	Applied           bool
}

func (s *Postgres) PutDispatchIssue(ctx context.Context, tx pgx.Tx, reading DispatchReading) error {
	args, err := dispatchIssueArgs(reading)
	if err != nil || args == nil {
		return err
	}
	tag, err := tx.Exec(ctx, putDispatchIssueSQL, args...)
	if err != nil {
		return fmt.Errorf("put the Dispatch copy of %s: %w", reading.Key, err)
	}
	noteRowsWritten(ctx, tag)
	return s.PutDispatchClaim(ctx, tx, reading.Key, reading.ClaimedBy, reading.ClaimSeq)
}

func (s *Postgres) PutDispatchIssues(ctx context.Context, tx pgx.Tx, readings []DispatchReading) error {
	batch := &pgx.Batch{}
	for _, reading := range readings {
		args, err := dispatchIssueArgs(reading)
		if err != nil {
			return err
		}
		if args == nil {
			continue
		}
		batch.Queue(putDispatchIssueSQL, args...).Exec(func(tag pgconn.CommandTag) error {
			noteRowsWritten(ctx, tag)
			return nil
		})
		if reading.ClaimSeq > 0 {
			batch.Queue(putDispatchClaimSQL, reading.Key, reading.ClaimedBy, reading.ClaimSeq).Exec(func(tag pgconn.CommandTag) error {
				noteRowsWritten(ctx, tag)
				return nil
			})
		}
	}
	if batch.Len() == 0 {
		return nil
	}
	return tx.SendBatch(ctx, batch).Close()
}
func dispatchIssueArgs(reading DispatchReading) ([]any, error) {
	if !reading.Status.Carried && !reading.Parent.Carried && !reading.Blockers.Carried &&
		!reading.Labels.Carried && !reading.Rank.Carried {
		return nil, fmt.Errorf("put the Dispatch copy of %s: the reading at %d carries no value", reading.Key, reading.Seq)
	}
	if reading.Seq == 0 {
		return nil, nil
	}
	status, rank := carriedOr(reading.Status, ""), carriedOr(reading.Rank, "")
	blockers, labels := carriedOr(reading.Blockers, nil), carriedOr(reading.Labels, nil)
	if blockers == nil {
		blockers = []string{}
	}
	if labels == nil {
		labels = []string{}
	}
	parent := ParentOf(carriedOr(reading.Parent, ""))
	return []any{reading.Key, reading.Project, reading.Seq,
		status, reading.Status.Carried,
		parent, reading.Parent.Carried,
		blockers, reading.Blockers.Carried,
		labels, reading.Labels.Carried,
		rank, reading.Rank.Carried,
		reading.Applied, reading.ClearBlockers, reading.CancelledCloseSeq}, nil
}

// putDispatchIssueSQL writes the values the reading carries, each only over a value of a lower
// sequence. A native admission read carries no blockers and clears them ($15): blockers_seq goes
// back to zero, so that any later reading fills them again, and blockers_cleared_seq keeps the
// sequence of the clear. Repository recovery compares a staged row against that sequence, so a row
// staged before the clear no longer reads as newer than it (the migration of the recovery mirror).
const putDispatchIssueSQL = `insert into dispatch_issues as held (key, project, dispatch_seq,
			status, status_seq, parent, parent_seq, blockers, blockers_seq, blockers_cleared_seq,
			labels, labels_seq, rank, rank_seq, applied_seq, cancelled_close_seq)
		values ($1, $2, $3::bigint,
			$4, case when $5 then $3 else 0 end,
			$6, case when $7 then $3 else 0 end,
			$8, case when $9 then $3 else 0 end, case when $15 then $3 else 0 end,
			$10, case when $11 then $3 else 0 end,
			$12, case when $13 then $3 else 0 end,
			case when $14 then $3 else 0 end, $16)
		on conflict (key) do update set project = excluded.project,
			dispatch_seq = greatest(held.dispatch_seq, excluded.dispatch_seq),
			status = case when $5 and (held.status_seq = 0 or held.status_seq < $3) then excluded.status else held.status end,
			status_seq = case when $5 and (held.status_seq = 0 or held.status_seq < $3) then $3 else held.status_seq end,
			cancelled_close_seq = case when $5 and (held.status_seq = 0 or held.status_seq < $3) then excluded.cancelled_close_seq else held.cancelled_close_seq end,
			parent = case when $7 and (held.parent_seq = 0 or held.parent_seq < $3) then excluded.parent else held.parent end,
			parent_seq = case when $7 and (held.parent_seq = 0 or held.parent_seq < $3) then $3 else held.parent_seq end,
			blockers = case when $15 and held.blockers_seq <= $3 then '{}'
				when $9 and (held.blockers_seq = 0 or held.blockers_seq < $3) then excluded.blockers else held.blockers end,
			blockers_seq = case when $15 and held.blockers_seq <= $3 then 0
				when $9 and (held.blockers_seq = 0 or held.blockers_seq < $3) then $3 else held.blockers_seq end,
			blockers_cleared_seq = case when $15 and held.blockers_seq <= $3 then greatest(held.blockers_cleared_seq, $3)
				else held.blockers_cleared_seq end,
			labels = case when $11 and (held.labels_seq = 0 or held.labels_seq < $3) then excluded.labels else held.labels end,
			labels_seq = case when $11 and (held.labels_seq = 0 or held.labels_seq < $3) then $3 else held.labels_seq end,
			rank = case when $13 and (held.rank_seq = 0 or held.rank_seq < $3) then excluded.rank else held.rank end,
			rank_seq = case when $13 and (held.rank_seq = 0 or held.rank_seq < $3) then $3 else held.rank_seq end,
			applied_seq = greatest(held.applied_seq, excluded.applied_seq)
		where ($5 and (held.status_seq = 0 or held.status_seq < $3))
			or ($7 and (held.parent_seq = 0 or held.parent_seq < $3))
			or ($9 and (held.blockers_seq = 0 or held.blockers_seq < $3))
			or ($15 and held.blockers_seq <= $3 and (held.blockers_seq > 0 or held.blockers_cleared_seq < $3))
			or ($11 and (held.labels_seq = 0 or held.labels_seq < $3))
			or ($13 and (held.rank_seq = 0 or held.rank_seq < $3))
			or ($14 and held.applied_seq < $3)`

func carriedOr[T any](value Carried[T], none T) T {
	if value.Carried {
		return value.Value
	}
	return none
}

// TakeDispatchRefill takes the project's refill mark if it is open, and then empties the project's
// copy for the boot's listing to write again. listed gives the sequence at which that listing shows
// each issue. A row above that sequence stays: Dispatch's sequence only grows, so only a reading
// newer than the listing, taken by the same boot, can have written it. A row at or below the
// sequence leaves, so the listing writes it again. The project's preparing and published recovery
// generations are discarded, so that no fold writes their older readings back. removed names each
// issue whose row or published reading leaves.
func (s *Postgres) TakeDispatchRefill(ctx context.Context, tx pgx.Tx, project string, listed map[string]int64) ([]string, bool, error) {
	tag, err := tx.Exec(ctx, `update dispatch_issue_refills set refilled_at = now()
		where project = $1 and refilled_at is null`, project)
	if err != nil {
		return nil, false, fmt.Errorf("take the Dispatch copy's refill mark of %s: %w", project, err)
	}
	if tag.RowsAffected() == 0 {
		return nil, false, nil
	}
	keys, seqs := make([]string, 0, len(listed)), make([]int64, 0, len(listed))
	for key, seq := range listed {
		keys, seqs = append(keys, key), append(seqs, seq)
	}
	rows, err := tx.Query(ctx, `with newer as (
			select held.key from dispatch_issues held
			join unnest($2::text[], $3::bigint[]) as listed (key, seq) on listed.key = held.key
			where held.project = $1 and held.dispatch_seq > listed.seq
		), published as (
			select key from published_dispatch_recovery_rows where project = $1 and key not in (select key from newer)
		), discarded as (
			update dispatch_recovery_generations set state = 'discarded' where project = $1 and state in ('preparing', 'published')
		), removed as (
			delete from dispatch_issues where project = $1 and key not in (select key from newer) returning key
		)
		select key from removed union select key from published order by key`, project, keys, seqs)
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

// ForgetDispatchIssue takes key, an issue of another project that Dispatch no longer shows to project, out of what
// project's issues wait on: the copy's row of it, its name among their blockers, and its name in a wait on children. The
// copy then takes the blockers of such an issue again from a reading at the sequence it holds, since a key that Dispatch
// shows again raises no sequence of the issue it blocks, and still refuses an older one. Where key's own project keeps
// records in this database, the row stays, since the daemon of that project reads it, and a parent of key still waits.
func (s *Postgres) ForgetDispatchIssue(ctx context.Context, tx pgx.Tx, project, key string) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	const childNamed = `'\m' || $2::text || ' \([a-z_]+\)'`
	for _, statement := range []string{
		`delete from dispatch_issues held where held.key = $2 and held.project <> $1
			and not exists (select from issues own where own.project = held.project)`,
		`update dispatch_issues set blockers = array_remove(blockers, $2),
			blockers_seq = least(blockers_seq, greatest(dispatch_seq - 1, 0))
			where project = $1 and $2 = any(blockers)`,
		`update issues set row_version = row_version + 1, children_wait_children = array_remove(children_wait_children, $2),
			children_wait_reason = regexp_replace(regexp_replace(children_wait_reason,
				', while these Dispatch children of \S+ were open: ' || ` + childNamed + ` || '$', ''),
				` + childNamed + ` || ', |, ' || ` + childNamed + `, '', 'g')
			where project = $1 and $2 = any(children_wait_children)`,
	} {
		tag, err := tx.Exec(ctx, statement, project, key)
		if err != nil {
			return fmt.Errorf("take %s out of what %s waits on: %w", key, project, err)
		}
		noteRowsWritten(ctx, tag)
	}
	return nil
}

func (s *Postgres) PutDispatchClaim(ctx context.Context, tx pgx.Tx, key, holder string, seq int64) error {
	if seq <= 0 {
		return nil
	}
	tag, err := tx.Exec(ctx, putDispatchClaimSQL, key, holder, seq)
	if err != nil {
		return fmt.Errorf("put the Dispatch claim of %s: %w", key, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

const putDispatchClaimSQL = `insert into dispatch_claims (key, claimed_by, claim_seq) values ($1, $2, $3)
		on conflict (key) do update set claimed_by = excluded.claimed_by, claim_seq = excluded.claim_seq
		where dispatch_claims.claim_seq < excluded.claim_seq`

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

type DispatchParent struct {
	Seq    int64
	Parent string
}

const effectiveDispatchParentsSQL = `select requested.position,
	coalesce(greatest(folded.parent_seq, published.seq), 0) as seq,
	coalesce(case when published.seq > coalesce(folded.parent_seq, 0)
		then published.parent else folded.parent end, '') as parent
	from unnest($1::text[]) with ordinality requested(key, position)
	left join dispatch_issues folded on folded.key = requested.key
	left join published_dispatch_recovery_rows published on published.key = requested.key`

func (s *Postgres) DispatchParent(ctx context.Context, tx pgx.Tx, key string) (DispatchParent, error) {
	var held DispatchParent
	err := tx.QueryRow(ctx, `select seq, parent from (`+effectiveDispatchParentsSQL+`) effective`, []string{key}).
		Scan(&held.Seq, &held.Parent)
	if err != nil {
		return DispatchParent{}, fmt.Errorf("read the effective Dispatch parent of %s: %w", key, err)
	}
	return held, nil
}

// CheckDispatchParentReads compares a prepared chain to the current mirror without applying it.
func (s *Postgres) CheckDispatchParentReads(ctx context.Context, tx pgx.Tx, reads []DispatchReading) (bool, error) {
	_, current, err := s.compareDispatchParentReads(ctx, tx, reads, false)
	return current, err
}

// PutDispatchParentReads records parent edges without counting a lifecycle event as applied.
func (s *Postgres) PutDispatchParentReads(ctx context.Context, tx pgx.Tx, reads []DispatchReading) (DispatchParent, bool, error) {
	return s.compareDispatchParentReads(ctx, tx, reads, true)
}

func (s *Postgres) compareDispatchParentReads(ctx context.Context, tx pgx.Tx, reads []DispatchReading, write bool) (DispatchParent, bool, error) {
	if len(reads) == 0 {
		return DispatchParent{}, false, nil
	}
	keys := make([]string, len(reads))
	for i, read := range reads {
		keys[i] = read.Key
	}
	rows, err := tx.Query(ctx, `select seq, parent from (`+effectiveDispatchParentsSQL+`) effective
		order by effective.position`, keys)
	if err != nil {
		return DispatchParent{}, false, fmt.Errorf("read the effective Dispatch chain of %s: %w", reads[0].Key, err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (DispatchParent, error) {
		var parent DispatchParent
		err := row.Scan(&parent.Seq, &parent.Parent)
		return parent, err
	})
	if err != nil {
		return DispatchParent{}, false, fmt.Errorf("read the effective Dispatch chain of %s: %w", reads[0].Key, err)
	}
	current := true
	var newer []DispatchReading
	for i, read := range reads {
		switch {
		case read.Seq <= 0 || held[i].Seq > read.Seq || held[i].Seq == read.Seq && held[i].Parent != read.Parent.Value:
			current = false
		case read.Seq > held[i].Seq:
			if write {
				newer = append(newer, read)
			}
			held[i] = DispatchParent{Seq: read.Seq, Parent: read.Parent.Value}
		}
	}
	if len(newer) > 0 {
		if err := s.PutDispatchIssues(ctx, tx, newer); err != nil {
			return DispatchParent{}, false, err
		}
	}
	return held[0], current, nil
}

func (s *Postgres) DispatchIssuesApplied(ctx context.Context, tx pgx.Tx, keys []string) (map[string]int64, error) {
	rows, err := tx.Query(ctx, `select key, applied_seq from dispatch_issues where key = any($1::text[])`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	applied := make(map[string]int64, len(keys))
	for _, key := range keys {
		applied[key] = 0
	}
	for rows.Next() {
		var key string
		var seq int64
		if err := rows.Scan(&key, &seq); err != nil {
			return nil, err
		}
		applied[key] = seq
	}
	return applied, rows.Err()
}

func (s *Postgres) DispatchClaim(ctx context.Context, tx pgx.Tx, key string) (string, error) {
	var holder string
	err := tx.QueryRow(ctx, `select claimed_by from dispatch_mirror_rows(array[$1::text])`, key).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the Dispatch claim of %s: %w", key, err)
	}
	return holder, nil
}

const dispatchIssueColumns = `select i.key, i.project, i.status, i.blockers, i.dispatch_seq,
	i.claimed_by, i.claim_seq, coalesce(i.parent, ''), i.labels, i.rank, i.cancelled_close_seq`

const dispatchIssueFrom = ` from dispatch_mirror_rows(array(%s)) i`

const dispatchIssueSelect = dispatchIssueColumns + dispatchIssueFrom

func (s *Postgres) DispatchIssues(ctx context.Context, tx pgx.Tx, project string) ([]DispatchIssueRow, error) {
	const keys = `select key from dispatch_issues where project = $1
		union select key from published_dispatch_recovery_rows where project = $1`
	query := fmt.Sprintf(dispatchIssueSelect, keys) + ` where i.project = $1 order by i.key`
	mirrored, err := queryDispatchIssues(ctx, tx, query, project)
	if err != nil {
		return nil, fmt.Errorf("list the Dispatch mirror of %s: %w", project, err)
	}
	return mirrored, nil
}

func (s *Postgres) DispatchIssuesOf(ctx context.Context, tx pgx.Tx, keys []string) ([]DispatchIssueRow, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	const keysWithBlockers = `select unnest($1::text[])
		union select unnest(judged.blockers) from dispatch_mirror_rows($1) judged`
	const selection = ` where i.project is not null order by i.key`
	mirrored, err := queryDispatchIssues(ctx, tx, fmt.Sprintf(dispatchIssueSelect, keysWithBlockers)+selection, keys)
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch mirror of %v: %w", keys, err)
	}
	return mirrored, nil
}

const dispatchKeysUnderParents = `select key from dispatch_issues where parent = any($1::text[])
	union select key from published_dispatch_recovery_rows where parent = any($1::text[])`

func (s *Postgres) DispatchChildren(ctx context.Context, tx pgx.Tx, parents []string) (map[string][]DispatchIssueRow, error) {
	children := make(map[string][]DispatchIssueRow, len(parents))
	if len(parents) == 0 {
		return children, nil
	}
	const selection = ` where i.parent = any($1) order by i.key`
	mirrored, err := queryDispatchIssues(ctx, tx, fmt.Sprintf(dispatchIssueSelect, dispatchKeysUnderParents)+selection, parents)
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch children of %v: %w", parents, err)
	}
	for _, row := range mirrored {
		children[row.Parent] = append(children[row.Parent], row)
	}
	return children, nil
}

const hasDispatchChildrenSQL = `select exists (
	select 1 from (
		select key from dispatch_issues where parent = $1
		union all select key from published_dispatch_recovery_rows where parent = $1
	) candidates cross join lateral dispatch_mirror_rows(array[candidates.key]) i
	where i.parent = $1)`

func (s *Postgres) HasDispatchChildren(ctx context.Context, tx pgx.Tx, parent string) (bool, error) {
	var has bool
	if err := tx.QueryRow(ctx, hasDispatchChildrenSQL, parent).Scan(&has); err != nil {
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
		if err := rows.Scan(&row.Key, &row.Project, &row.Status, &row.Blockers, &row.Seq,
			&row.ClaimedBy, &row.ClaimSeq, &row.Parent, &row.Labels, &row.Rank, &row.CancelledCloseSeq); err != nil {
			return nil, err
		}
		mirrored = append(mirrored, row)
	}
	return mirrored, rows.Err()
}
