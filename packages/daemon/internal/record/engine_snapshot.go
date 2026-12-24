package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func PutEngineRank(ctx context.Context, tx pgx.Tx, project string, rank engineevent.EngineSnapshotRank) error {
	_, err := tx.Exec(ctx, `insert into engine_rank (project, rank_revision, ordered_keys)
		values ($1, $2, coalesce($3::text[], array[]::text[]))
		on conflict (project) do update set rank_revision = excluded.rank_revision, ordered_keys = excluded.ordered_keys
		where excluded.rank_revision >= engine_rank.rank_revision`, project, rank.RankRevision, rank.OrderedKeys)
	return err
}

func ReplaceEngineSnapshot(ctx context.Context, tx pgx.Tx, snapshot engineevent.EngineSnapshot) error {
	current, err := EngineFeedCursor(ctx, tx, snapshot.Project)
	if err != nil || snapshot.Watermark < current {
		return err
	}
	for _, issue := range snapshot.Issues {
		if claim.ProjectOfKey(issue.IssueKey) != snapshot.Project {
			return fmt.Errorf("snapshot of %s names issue %s from another project", snapshot.Project, issue.IssueKey)
		}
	}
	for _, obligation := range snapshot.Obligations {
		if claim.ProjectOfKey(obligation.IssueKey) != snapshot.Project {
			return fmt.Errorf("snapshot of %s names an obligation for issue %s from another project", snapshot.Project, obligation.IssueKey)
		}
	}
	if _, err := tx.Exec(ctx, `with incoming as materialized (
			select * from jsonb_to_recordset(coalesce(nullif($3::jsonb, 'null'), '[]')) as i (
				issue_key text, status text, revision bigint, run_epoch bigint, mode text, mode_epoch bigint,
				mode_state text, legion boolean, eligible boolean, eligibility_revision bigint,
				close_basis_holds boolean, basis_revision bigint, created_at timestamptz, a1_close_write_id text)
		), removed as (
			delete from engine_issues i where i.project = $1 and i.applied_event_seq <= $2
			and not exists (select 1 from incoming where incoming.issue_key = i.issue_key)
		)
		insert into engine_issues (issue_key, project, status, revision, run_epoch, mode, mode_epoch,
			mode_state, legion, eligible, eligibility_revision, close_basis_holds, basis_revision, created_at, applied_event_seq, a1_close_epoch)
		select issue_key, $1, status, revision, run_epoch, mode, mode_epoch,
			mode_state, legion, eligible, eligibility_revision, close_basis_holds, basis_revision, created_at, $2,
			case when mode = 'a1' and status = 'done' and exists (
				select 1 from status_write_ids w where w.issue = incoming.issue_key and w.write_id::text = incoming.a1_close_write_id
				and w.a1_close_from_epoch = incoming.run_epoch - 1)
			then run_epoch end from incoming
		on conflict (issue_key) do update set status = excluded.status, revision = excluded.revision,
			run_epoch = excluded.run_epoch, mode = excluded.mode, mode_epoch = excluded.mode_epoch,
			a1_close_epoch = coalesce(excluded.a1_close_epoch, case when excluded.run_epoch = engine_issues.a1_close_epoch then engine_issues.a1_close_epoch end),
			mode_state = excluded.mode_state, legion = excluded.legion,
			eligible = case when excluded.eligibility_revision >= engine_issues.eligibility_revision then excluded.eligible else engine_issues.eligible end,
			eligibility_revision = greatest(excluded.eligibility_revision, engine_issues.eligibility_revision),
			close_basis_holds = case when excluded.basis_revision >= engine_issues.basis_revision then excluded.close_basis_holds else engine_issues.close_basis_holds end,
			basis_revision = greatest(excluded.basis_revision, engine_issues.basis_revision),
			created_at = excluded.created_at, applied_event_seq = excluded.applied_event_seq
		where engine_issues.project = excluded.project and engine_issues.revision <= excluded.revision
			and engine_issues.applied_event_seq <= excluded.applied_event_seq`, snapshot.Project, snapshot.Watermark, snapshot.Issues); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `with incoming as materialized (
			select * from jsonb_to_recordset(coalesce(nullif($3::jsonb, 'null'), '[]')) as o (
				obligation_id uuid, issue_key text, owed_since timestamptz, deadline timestamptz)
		), removed as (
			delete from engine_obligations o where split_part(o.issue_key, '-', 1) = $1 and o.applied_event_seq <= $2
			and not exists (select 1 from incoming where incoming.obligation_id = o.obligation_id)
		)
		insert into engine_obligations (obligation_id, issue_key, owed_since, deadline, state, applied_event_seq)
		select obligation_id, issue_key, owed_since, deadline, 'open', $2 from incoming
		on conflict (obligation_id) do update set owed_since = excluded.owed_since, deadline = excluded.deadline,
			state = excluded.state, applied_event_seq = excluded.applied_event_seq
		where engine_obligations.issue_key = excluded.issue_key
			and engine_obligations.applied_event_seq <= excluded.applied_event_seq`, snapshot.Project, snapshot.Watermark, snapshot.Obligations); err != nil {
		return err
	}
	for _, authority := range snapshot.ArchitectAuthority {
		if claim.ProjectOfKey(authority.IssueKey) != snapshot.Project || authority.AuthorityEpoch < 1 {
			return fmt.Errorf("snapshot of %s has invalid architect authority for %s", snapshot.Project, authority.IssueKey)
		}
		if err := ProjectArchitectAuthority(ctx, tx, authority.IssueKey, authority.AuthorityEpoch, 0); err != nil {
			return err
		}
	}
	if err := PutEngineRank(ctx, tx, snapshot.Project, snapshot.Rank); err != nil {
		return err
	}
	return AdvanceEngineFeedCursor(ctx, tx, snapshot.Project, snapshot.Watermark)
}
