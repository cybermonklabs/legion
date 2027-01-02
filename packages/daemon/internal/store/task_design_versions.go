package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const launchDesignSnapshot = `with member as (
	select tree from issues where key = l.issue
), gates as (
	select g.step, g.artifact_id, g.step || ':' || g.artifact_id as key, g.latest_version, g.approved_version
	from design_gates g join member on member.tree = g.issue
), related as (
	select prior.issue, prior.binding_id, prior.design_versions, prior.design_receipt_sources
	from task_agent_launches prior
	join issues owner on owner.key = prior.issue
	join member on member.tree = owner.tree
	where prior.binding_id <> l.binding_id and (prior.session = l.session
		or (prior.issue = l.issue and prior.task_key = l.task_key and prior.team_run = l.team_run))
), holders as (
	select told.agent from design_news_told told
	where told.issue = l.issue and told.audience = 'holder' and told.agent <> '' and told.session = l.session
), known as (
	select g.key, (prior.design_versions->>g.key)::int as version
	from related prior cross join gates g
	union all
	select g.key, item."to"
	from member
	cross join lateral design_news_told_in(member.tree) told
	join holders on holders.agent = told.agent
	join claims holder on holder.issue = told.issue and holder.session = told.session
	join pending_task_deliveries delivery on delivery.claim_token = holder.token and delivery.confirmed_at is not null
	cross join lateral jsonb_to_recordset(coalesce(delivery.carried_news->'items', '[]'::jsonb)) as item
		(issue text, audience text, agent text, step text, artifact text, "to" int, generation bigint, tree_generation bigint)
	join gates g on g.step = item.step and g.artifact_id = item.artifact
	where told.issue = l.issue and told.audience = 'holder' and told.session = l.session
		and item.issue = told.issue and item.audience = told.audience
		and design_news_recipient(item.issue, item.audience, coalesce(item.agent, '')) = told.agent
		and design_news_current(item.issue, item.audience, item.generation, item.tree_generation)
		and item."to" between 1 and g.latest_version
		and item."to" <= (told.versions->>g.step)::int
), baseline as (
	select coalesce(
		(select jsonb_object_agg(key, version) from
			(select key, max(version) as version from known where version is not null group by key) best),
		case when $3::boolean or exists (select from related where issue = l.issue)
			or exists (select from holders)
			or exists (select from workflow_report_launches old where old.issue = l.issue and old.session = l.session)
			or exists (select from step_starts old where old.issue = l.issue and old.record->>'session' = l.session)
			then '{}'::jsonb end,
		(select jsonb_object_agg(key, approved_version) filter (where approved_version is not null) from gates),
		'{}'::jsonb) as versions
), receipt_sources as (
	select array_agg(original.binding_id order by original.binding_id) as bindings
	from (
		select binding_id from related
		union
		select unnest(design_receipt_sources) from related
	) candidate
	join task_agent_launches original using (binding_id)
	join issues owner on owner.key = original.issue
	join member on member.tree = owner.tree
	where original.binding_id <> l.binding_id and original.design_notice is not null
		and (not coalesce((original.design_notice->>'Failed')::boolean, false)
			or coalesce(original.design_notice->>'ExpiredMessageID', '') <> ''
			or coalesce((original.design_notice->>'PreviousDeliveryUncertain')::boolean, false))
)
select baseline.versions, baseline.versions, clock_timestamp(), receipt_sources.bindings
from baseline cross join receipt_sources`

func startLaunchDesign(ctx context.Context, tx pgx.Tx, issue, binding string, existingSession bool) error {
	if err := treelock.ProjectRead(ctx); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `update task_agent_launches l
		set (design_versions, design_start_versions, design_versions_at, design_receipt_sources) = (`+launchDesignSnapshot+`)
		where l.issue = $1 and l.binding_id = $2::uuid and l.ended_at is null and l.session <> '' and l.design_versions is null`,
		issue, binding, existingSession)
	if err != nil {
		return fmt.Errorf("record the design versions of launch binding %s of %s: %w", binding, issue, err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'design_changes', i.tree, '{}'::jsonb, 0, now(), ''
		from task_agent_launches l join issues i on i.key = l.issue
		where l.issue = $1 and l.binding_id = $2::uuid and exists (select from design_gates g
			where g.issue = i.tree and g.approved_version > coalesce((l.design_versions->>(g.step || ':' || g.artifact_id))::int, 0))
		  and not exists (select 1 from outbox o where o.kind = 'design_changes' and o.issue = i.tree
			and (o.lease_until is null or o.lease_until <= now()) for update skip locked)`, issue, binding); err != nil {
		return fmt.Errorf("queue the design news of launch binding %s of %s: %w", binding, issue, err)
	}
	return nil
}

// FillLaunchDesign records baselines for already running launches with no saved version.
func FillLaunchDesign(ctx context.Context, pool TxPool, project string) error {
	return TransactScoped(ctx, pool, "fill design versions of open task launches", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select l.issue, l.binding_id::text from task_agent_launches l
			join issues i on i.key = l.issue where i.project = $1 and l.ended_at is null and
			l.session <> '' and l.design_versions is null order by l.issue, l.task_key, l.launch`, project)
		if err != nil {
			return err
		}
		type binding struct{ issue, id string }
		open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (binding, error) {
			var value binding
			err := row.Scan(&value.issue, &value.id)
			return value, err
		})
		if err != nil {
			return err
		}
		for _, value := range open {
			if err := startLaunchDesign(ctx, tx, value.issue, value.id, true); err != nil {
				return err
			}
		}
		return nil
	})
}
