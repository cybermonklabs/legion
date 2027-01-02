package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func approvalDecidedAfter(root, step, generation string) string {
	return `exists (select from (select string_to_array(event_id, ' ') as part from processed_events
			where source = '` + keptApprovalDecidedSource + `') decided
		where decided.part[1] = ` + root + ` and decided.part[2] = ` + step + `
			and case when decided.part[3] ~ '^[0-9]+$' then decided.part[3]::numeric > ` + generation + ` end)`
}

var (
	rowDecidedAfter  = builtSQL(approvalDecidedAfter("kept_approvals.issue", "kept_approvals.step", "kept_approvals.generation"))
	taskDecidedAfter = builtSQL(approvalDecidedAfter("root.key", "named.step", "pending.generation"))
)

// TakeOverKeptApprovals takes over what an earlier release wrote to readmitted_approvals, and answers the
// roots of project that are owed an approval that no message names. Each row of the old table replaces the
// row of its root and step in kept_approvals, since a trigger keeps the two equal while this release runs.
//
// An earlier release leaves kept_approvals as it is, so a row can be older than what that release decided.
// Where the gate of a row's step shows an approval, the row goes unless it is that one: no message can tell
// another. Without one, the row goes where an admission decided on its step since. The gate comes first,
// because an earlier release keeps one approval of a root and forgets the other.
//
// Where an earlier release ran last, an unconfirmed task of a root's architect also gets back the approval
// that it names: that release deletes the approval at the confirmation and forgets it when the task is
// taken back. It runs in the transaction of the boot's record, before the boot has its own.
func TakeOverKeptApprovals(ctx context.Context, tx pgx.Tx, project string) ([]string, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `insert into kept_approvals (issue, step, artifact, approved_version, latest_version, generation, claimed_by, held_by_claim, held_by_delivery)
		select issue, step, artifact, approved_version, latest_version, (select generation from issues where key = readmitted_approvals.issue), claimed_by, held_by_claim, held_by_delivery
		from readmitted_approvals where `+projectIssues+` and step = any($2::text[]) -- kept for one release: design-gate-rows
		on conflict (issue, step) do update set artifact = excluded.artifact, approved_version = excluded.approved_version,
		latest_version = excluded.latest_version, generation = excluded.generation, claimed_by = excluded.claimed_by, held_by_claim = excluded.held_by_claim,
		held_by_delivery = excluded.held_by_delivery
		where (kept_approvals.artifact, kept_approvals.approved_version, kept_approvals.latest_version, kept_approvals.generation, kept_approvals.claimed_by,
			kept_approvals.held_by_claim, kept_approvals.held_by_delivery) is distinct from (excluded.artifact, excluded.approved_version,
			excluded.latest_version, excluded.generation, excluded.claimed_by, excluded.held_by_claim, excluded.held_by_delivery)`,
		project, DesignSteps()); err != nil {
		return nil, fmt.Errorf("take over the approvals that an earlier release kept for the roots of %s: %w", project, err)
	}
	if _, err := tx.Exec(ctx, `delete from kept_approvals using issues root
		where root.key = kept_approvals.issue and root.project = $1
			and coalesce((select kept_approvals.artifact not in ('', gate.artifact_id) or gate.approved_version <> kept_approvals.approved_version
				and gate.kept_person_version is distinct from kept_approvals.approved_version
				from design_gates gate where gate.issue = kept_approvals.issue and gate.step = kept_approvals.step
				and gate.approved_version is not null), `+string(rowDecidedAfter)+`)`, project); err != nil {
		return nil, fmt.Errorf("delete the approvals of %s that are older than what an earlier release decided: %w", project, err)
	}
	if _, err := tx.Exec(ctx, `insert into kept_approvals (issue, step, artifact, approved_version, latest_version, generation, held_by_claim, held_by_delivery)
		select root.key, named.step, named.artifact, named.approved, named.latest, root.generation, pending.claim_token, pending.delivery_id
		from pending_task_deliveries pending
		join claims holder on holder.token = pending.claim_token and holder.role = 'architect' and holder.issue = holder.tree
		join issues root on root.key = holder.tree and root.project = $1
		cross join lateral (select coalesce(nullif(pending.kept_decisions->>'step', ''), 'spec') as step,
			coalesce(pending.kept_decisions->>'artifact', '') as artifact, (pending.kept_decisions->>'approved')::integer as approved,
			(pending.kept_decisions->>'latest')::integer as latest) named
		where pending.generation > 0 and pending.confirmed_at is null and named.approved > 0 and named.step = any($2::text[]) -- kept for one release: design-gate-rows
			and not exists (select from processed_events marked where marked.source = 'kept-approvals-boot'
				and marked.event_id = (select id::text from daemon_boot where project = $1 order by id desc limit 1))
			and not `+string(taskDecidedAfter)+`
		on conflict (issue, step) do nothing`, project, DesignSteps()); err != nil {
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
