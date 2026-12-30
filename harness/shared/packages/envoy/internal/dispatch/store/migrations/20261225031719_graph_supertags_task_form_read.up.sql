-- A version 24 reader can read task metadata while the version 25 writer is unavailable.
-- Keep unrelated staged fields and task placement unwritable by the task-form writer.
with held as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{creatable_since}',
        case when id = 'plan_task/attests' then '25'::jsonb else '26'::jsonb end)
    where attributes->>'creatable_since' in ('24', '25')
      and ((kind = 'attribute' and (split_part(id, '/', 1) in ('requirement', 'check', 'component', 'conclusion')
          or id in ('plan_task/attests', 'plan_task/pull_request', 'plan_task/workspace')))
        or (kind = 'supertag' and id in ('component', 'conclusion')))
      and (id <> 'plan_task/attests' or attributes->>'creatable_since' = '24'
        or (select t.who->>'id' from graph_tuples t
            where t.from_kind = graph_nodes.kind and t.from_id = graph_nodes.id
              and t.kind = 'creatable_since' and t.to_kind = 'value' and t.asserted
            order by t.seq desc limit 1) = 'block-schema-plan-task-defect')
    returning kind, id, attributes->>'creatable_since' as writer
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select kind, id, 'creatable_since', 'value', writer, now(), '{"kind":"system","id":"block-schema-task-form-read"}', 0, null, true
from held;

with held as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{issue_tree_creatable_since}', '26'::jsonb)
    where kind = 'attribute' and id = 'plan_task/needs' and attributes->>'issue_tree_creatable_since' in ('24', '25')
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', id, 'issue_tree_creatable_since', 'value', '26', now(), '{"kind":"system","id":"block-schema-task-form-read"}', 0, null, true
from held;

with prior as (
    select id, state, visibility, attributes
    from graph_nodes where kind = 'attribute' and id in ('plan_task/role', 'plan_task/agent', 'plan_task/model')
), slot as (
    select coalesce(max((attributes->>'position')::integer), -1) as last_position
    from graph_nodes where kind = 'attribute' and id like 'plan_task/%' and state <> 'gone'
), missing as (
    select field, slot.last_position + row_number() over (order by ordinal) as position
    from (values ('role', 1), ('agent', 2), ('model', 3)) as task(field, ordinal)
    cross join slot
    left join prior on prior.id = 'plan_task/' || task.field
    where prior.id is null or prior.state = 'gone'
), added as (
    insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
    select 'attribute', 'plan_task/' || field, 'attribute', 'project', 'live',
        jsonb_build_object('kind', 'string', 'name', field, 'store_name', field, 'position', position, 'since', 24, 'creatable_since', 25),
        now(), '{"kind":"system","id":"block-schema-task-form-read"}', 0
    from missing
    on conflict (kind, id) do update
    set state = excluded.state, visibility = excluded.visibility, attributes = excluded.attributes
    where graph_nodes.state = 'gone'
    returning id, state, visibility, attributes
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'attribute', a.id, fact.kind, fact.destination, fact.value, now(), '{"kind":"system","id":"block-schema-task-form-read"}', 0, null, true
from added a left join prior on prior.id = a.id
cross join lateral (
    select 'state' as kind, 'value' as destination, a.state as value
    union all select 'visibility', 'value', a.visibility where a.visibility is distinct from prior.visibility
    union all select 'attribute_of', 'supertag', 'plan_task'
    union all select key, 'value', value from jsonb_each_text(a.attributes) where value is distinct from prior.attributes->>key
) fact;

with changed as (
    update graph_nodes
    set attributes = jsonb_set(attributes, '{version}', '24'::jsonb)
    where kind = 'supertag' and attributes @> '{"block_type":true,"version":23}'
    returning id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '24', now(), '{"kind":"system","id":"block-schema-task-form-read"}', 0, null, true
from changed;
