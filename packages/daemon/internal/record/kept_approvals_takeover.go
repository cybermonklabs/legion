package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// TakeOverKeptApprovals takes over what an earlier release wrote to readmitted_approvals, and answers the
// roots of project that are owed an approval that no message names. Each row of the old table replaces the
// row of its root and step in kept_approvals, since a trigger keeps the two equal while this release runs.
// Where an earlier release ran last, an unconfirmed task of a root's architect also gets back the approval
// that it names: that release deletes the approval at the confirmation and forgets it when the task is
// taken back. That approval replaces the one of its step: a step gets another approval only at an admission,
// and a task from before the last admission that decided on its step gets nothing back.
//
// Every other row stays and is told, also one that the earlier release told or ended. That release has room
// for one approval of a root, and marks the step whose approval it forgets like the one that it keeps.
//
// It runs in the transaction of the boot's record, before the boot has its own.
func TakeOverKeptApprovals(ctx context.Context, tx pgx.Tx, project string) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `insert into kept_approvals (issue, step, artifact, approved_version, latest_version, claimed_by, held_by_claim, held_by_delivery)
		select issue, step, artifact, approved_version, latest_version, claimed_by, held_by_claim, held_by_delivery
		from readmitted_approvals where `+projectIssues+` and step = any($2::text[]) -- kept for one release: design-gate-rows
		on conflict (issue, step) do update set artifact = excluded.artifact, approved_version = excluded.approved_version,
		latest_version = excluded.latest_version, claimed_by = excluded.claimed_by, held_by_claim = excluded.held_by_claim,
		held_by_delivery = excluded.held_by_delivery
		where (kept_approvals.artifact, kept_approvals.approved_version, kept_approvals.latest_version, kept_approvals.claimed_by,
			kept_approvals.held_by_claim, kept_approvals.held_by_delivery) is distinct from (excluded.artifact, excluded.approved_version,
			excluded.latest_version, excluded.claimed_by, excluded.held_by_claim, excluded.held_by_delivery)`,
		project, DesignSteps()); err != nil {
		return nil, fmt.Errorf("take over the approvals that an earlier release kept for the roots of %s: %w", project, err)
	}
	if _, err := tx.Exec(ctx, `insert into kept_approvals (issue, step, artifact, approved_version, latest_version, held_by_claim, held_by_delivery)
		select root.key, named.step, named.artifact, named.approved, named.latest, pending.claim_token, pending.delivery_id
		from pending_task_deliveries pending
		join claims holder on holder.token = pending.claim_token and holder.role = 'architect' and holder.issue = holder.tree
		join issues root on root.key = holder.tree and root.project = $1
		cross join lateral (select coalesce(nullif(pending.kept_decisions->>'step', ''), 'spec') as step,
			coalesce(pending.kept_decisions->>'artifact', '') as artifact, (pending.kept_decisions->>'approved')::integer as approved,
			(pending.kept_decisions->>'latest')::integer as latest) named
		where pending.generation > 0 and pending.confirmed_at is null and named.approved > 0 and named.step = any($2::text[]) -- kept for one release: design-gate-rows
			and not exists (select from processed_events marked where marked.source = 'kept-approvals-boot'
				and marked.event_id = (select id::text from daemon_boot where project = $1 order by id desc limit 1))
			and not exists (select from (select string_to_array(event_id, ' ') as part from processed_events where source = $3) decided
				where decided.part[1] = root.key and decided.part[2] = named.step
				and case when decided.part[3] ~ '^[0-9]+$' then decided.part[3]::numeric > pending.generation end)
		on conflict (issue, step) do update set artifact = excluded.artifact, approved_version = excluded.approved_version,
		latest_version = excluded.latest_version, claimed_by = null, held_by_claim = excluded.held_by_claim, held_by_delivery = excluded.held_by_delivery
		where (kept_approvals.artifact, kept_approvals.approved_version, kept_approvals.latest_version)
			is distinct from (excluded.artifact, excluded.approved_version, excluded.latest_version)`, project, DesignSteps(), keptApprovalDecidedSource); err != nil {
		return nil, fmt.Errorf("give the unconfirmed tasks of %s back the approvals that they name: %w", project, err)
	}
	rows, err := tx.Query(ctx, `select distinct owner.key from kept_approvals join issues owner on owner.key = kept_approvals.issue
		where owner.project = $1 and `+string(approvalNameable)+` order by owner.key`, project)
	if err != nil {
		return nil, fmt.Errorf("read the roots of %s that are owed an approval: %w", project, err)
	}
	roots, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the roots of %s that are owed an approval: %w", project, err)
	}
	return roots, nil
}
