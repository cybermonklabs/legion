-- replaces: 20261115130000_graph_supertags_element_versions.up.sql sha256:0b8b9e934ca74b080752f3fddf394dc47dfd6452bc7dc8b8e1e00fa234757040
-- replaces: 20261115130000_graph_supertags_element_versions.up.sql sha256:1ae7f6461bdbcfbea8cbea3b9c699a50f56b2a6f562bdb61e6d63bfb7755403f
update graph_nodes node
set attributes = node.attributes || jsonb_build_object('since', versions.since, 'creatable_since', versions.creatable_since)
from (values ('supertag', 'requirement', 3, 3),
             ('supertag', 'plan_task', 3, 3),
             ('supertag', 'check', 3, 3),
             ('attribute', 'check/ci_check', 4, 4)) as versions(kind, id, since, creatable_since)
where node.kind = versions.kind and node.id = versions.id;

-- The same values as the tuples they are, one of each kind for each node, as the values the
-- node rows above now carry. A node the store does not hold gets no tuple.
with change as (
  select now() as at, '{"kind": "system", "id": "block-schema-element-versions"}'::jsonb as writer
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, legacy_source_seq, asserted)
select node.kind, node.id, fact.kind, 'value', fact.value, change.at, change.writer, 0, null, true
from change, graph_nodes node
cross join lateral (values ('since', node.attributes->>'since'),
                           ('creatable_since', node.attributes->>'creatable_since')) as fact(kind, value)
where (node.kind, node.id) in (('supertag', 'requirement'), ('supertag', 'plan_task'),
                               ('supertag', 'check'), ('attribute', 'check/ci_check'))
  and not exists (
    select 1 from graph_tuples held
    where held.from_kind = node.kind and held.from_id = node.id and held.kind = fact.kind
      and held.to_kind = 'value' and held.to_id = fact.value
      and held.source_event = 0 and held.asserted
  )
order by node.kind, node.id, fact.kind;
