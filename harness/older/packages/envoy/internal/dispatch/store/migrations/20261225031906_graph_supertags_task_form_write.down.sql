-- Return the task metadata writer to its reader stage while this migration owns the version.
with owned as (
    select n.id
    from graph_nodes n
    cross join lateral (
        select t.to_id, t.who from graph_tuples t
        where t.from_kind = n.kind and t.from_id = n.id
          and t.kind = 'version' and t.to_kind = 'value' and t.asserted
        order by t.seq desc limit 1
    ) latest
    where n.kind = 'supertag' and n.attributes @> '{"block_type":true,"version":25}'
      and latest.to_id = '25' and latest.who->>'id' = 'block-schema-task-form-write'
), changed as (
    update graph_nodes n set attributes = jsonb_set(n.attributes, '{version}', '24'::jsonb)
    from owned where n.kind = 'supertag' and n.id = owned.id
    returning n.id
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select 'supertag', id, 'version', 'value', '24', now(), '{"kind":"system","id":"block-schema-task-form-write-rollback"}', 0, null, true
from changed;
