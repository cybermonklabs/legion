package record

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// BlockerTrack is what the daemon knows of an issue's Dispatch history and of the pull requests
// Dispatch attributes to it, which decide a recorded blocker's merge (DispatchIssuesOf) beside the
// pull requests the record holds of it. Status is the issue's status at Seq. HistoryKnown says
// ReopenedAt, the time of the issue's last move from done to another status (zero for none), is
// known; AttributionKnown says Attributed, each pull request Dispatch attributes to the issue
// (its repository, number and the state Dispatch's answer named, which decides a pull request the
// record holds no row of), is.
type BlockerTrack struct {
	Issue            string
	Seq              int64
	Status           string
	HistoryKnown     bool
	ReopenedAt       time.Time
	AttributionKnown bool
	Attributed       []BlockerPullRequest
}

// PutBlockerTrack writes track, a read of the issue and its event log at track.Seq, over the
// history and the attribution the store holds where it is at least as new as each: a read covers
// the events up to its sequence, whatever of them the store applied before it. An attribution the
// read did not get changes nothing.
func (s *Postgres) PutBlockerTrack(ctx context.Context, tx pgx.Tx, track BlockerTrack) error {
	var reopened *time.Time
	if !track.ReopenedAt.IsZero() {
		reopened = &track.ReopenedAt
	}
	var attributed []byte
	if track.AttributionKnown {
		pulls := make([]map[string]any, 0, len(track.Attributed))
		for _, pull := range track.Attributed {
			pulls = append(pulls, map[string]any{"repo": pull.Repo, "number": pull.Number, "state": string(pull.State)})
		}
		var err error
		if attributed, err = json.Marshal(pulls); err != nil {
			return fmt.Errorf("encode the pull requests Dispatch attributes to %s: %w", track.Issue, err)
		}
	}
	tag, err := tx.Exec(ctx, `insert into blocker_tracks as held (issue, status, status_seq, history_known, reopened_at, attributed, attribution_seq)
		values ($1, $2, $3::bigint, $4, $5::timestamptz, $6::jsonb, case when $6::jsonb is null then 0::bigint else $3::bigint end)
		on conflict (issue) do update set
			status = case when held.status_seq <= $3::bigint then excluded.status else held.status end,
			history_known = case when held.status_seq <= $3::bigint then excluded.history_known else held.history_known end,
			reopened_at = case when held.status_seq <= $3::bigint then excluded.reopened_at else held.reopened_at end,
			status_seq = greatest(held.status_seq, $3::bigint),
			attributed = case when $6::jsonb is not null and held.attribution_seq <= $3::bigint then excluded.attributed else held.attributed end,
			attribution_seq = case when $6::jsonb is not null and held.attribution_seq <= $3::bigint then $3::bigint else held.attribution_seq end`,
		track.Issue, track.Status, track.Seq, track.HistoryKnown, reopened, attributed)
	if err != nil {
		return fmt.Errorf("put what a read found of %s's history and pull requests: %w", track.Issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// TrackBlockerStatus applies issue's status at seq, from a Dispatch issue event made at at or, for
// a zero at, from a read of the issue. Events reach the daemon in their order, so an event times
// each move from done it makes, and that time is the last reopen whatever came before. A read
// that shows a move from done the events have not made yet cannot time it: it makes the history
// unknown, which holds the wait until the event, or a read of the event log, times it.
func (s *Postgres) TrackBlockerStatus(ctx context.Context, tx pgx.Tx, issue string, seq int64, status string, at time.Time) error {
	var tag pgconn.CommandTag
	var err error
	if at.IsZero() {
		tag, err = tx.Exec(ctx, `update blocker_tracks set history_known = false, reopened_at = null
			where issue = $1 and status = 'done' and $3 <> 'done' and status_seq < $2 and history_known`, issue, seq, status)
	} else {
		tag, err = tx.Exec(ctx, `insert into blocker_tracks as held (issue, status, status_seq, history_known)
			select $1, $3, $2, false
			where exists (select 1 from dispatch_issues where blockers @> array[$1]::text[])
				or exists (select 1 from blocker_tracks where issue = $1)
			on conflict (issue) do update set
				reopened_at = case when held.status = 'done' and $3 <> 'done' then $4 else held.reopened_at end,
				history_known = held.history_known or (held.status = 'done' and $3 <> 'done'),
				status = $3, status_seq = $2
			where held.status_seq < $2`, issue, seq, status, at)
	}
	if err != nil {
		return fmt.Errorf("track the status of %s at %d: %w", issue, seq, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// TrackBlockerAttribution applies an issue.pull_request_attribution_changed of issue at seq: repo's
// pull request number reached the issue (reached) or left it. A move that names no pull request
// (number 0) makes the attribution unknown. A move applied to an attribution not yet known keeps it
// unknown but holds its sequence, so a read older than the move cannot make it known.
func (s *Postgres) TrackBlockerAttribution(ctx context.Context, tx pgx.Tx, issue string, seq int64, repo string, number int, reached bool) error {
	tag, err := tx.Exec(ctx, `insert into blocker_tracks as held (issue, status, status_seq, history_known, attribution_seq)
		select $1, '', 0, false, $2::bigint
		where exists (select 1 from dispatch_issues where blockers @> array[$1]::text[])
			or exists (select 1 from blocker_tracks where issue = $1)
		on conflict (issue) do update set attribution_seq = $2::bigint,
			attributed = case when held.attributed is null or $4::int <= 0 then null
				else (select coalesce(jsonb_agg(pull), '[]'::jsonb) from (
					select pull from jsonb_array_elements(held.attributed) pull
						where not (lower(pull->>'repo') = lower($3::text) and (pull->>'number')::int = $4::int)
					union all select jsonb_build_object('repo', $3::text, 'number', $4::int) where $5::boolean) kept) end
		where held.attribution_seq < $2::bigint`, issue, seq, repo, number, reached)
	if err != nil {
		return fmt.Errorf("track the pull request attribution of %s at %d: %w", issue, seq, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// PruneBlockerFacts keeps current-generation acceptances even if a link was removed: it can be
// added back during the same run. Unreferenced observations must be discarded together, so a
// later dependency cannot combine an old merge with a forgotten reopen.
func (s *Postgres) PruneBlockerFacts(ctx context.Context, tx pgx.Tx, project string) error {
	var changed bool
	err := tx.QueryRow(ctx, `with referenced as materialized (
			select distinct unnest(blockers) as key from dispatch_issues
		), old_tracks as (
			delete from blocker_tracks t where not exists (select 1 from referenced r where r.key = t.issue) returning 1
		), old_merges as (
			delete from blocker_merges m where not exists (select 1 from referenced r where r.key = m.issue) returning 1
		), old_acceptances as (
			delete from blocker_acceptances a using issues i
			where a.dependent = i.key and i.project = $1 and a.generation < i.generation returning 1
		), old_cuts as (
			delete from blocker_cuts c using issues i
			where c.dependent = i.key and i.project = $1 and c.generation < i.generation
		)
		select exists (select 1 from old_tracks) or exists (select 1 from old_merges)
			or exists (select 1 from old_acceptances)`, project).Scan(&changed)
	if err != nil {
		return fmt.Errorf("prune obsolete blocker facts: %w", err)
	}
	if changed {
		noteRecordWrite(ctx)
	}
	return nil
}
