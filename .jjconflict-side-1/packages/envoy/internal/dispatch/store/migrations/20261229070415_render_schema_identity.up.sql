-- Preserve the deployment's ordered schema inputs before any process installs a later schema.
-- The snapshot contains only schema nodes and current attribute_of edges. schemanodes decodes
-- them through the same manifest builder as a live read, preserving attribute positions and
-- projecting newer elements for each build. No document or display-tree row is rewritten.
-- Older builds keep their existing keys and can read and write throughout the rollout.
create table public.block_schema_baseline (
    singleton boolean primary key default true check (singleton),
    snapshot json not null
);

insert into public.block_schema_baseline (snapshot)
select json_build_object(
    'version', coalesce((select max((n.attributes->>'version')::integer)
        from public.graph_nodes n where n.kind = 'supertag' and n.state <> 'gone'
        and coalesce((n.attributes->>'block_type')::boolean, false)), 0),
    'supertags', (select coalesce(json_agg(json_build_object(
        'id', n.id, 'state', n.state, 'attributes', n.attributes) order by n.id), '[]'::json)
        from public.graph_nodes n where n.kind = 'supertag'),
    'attributes', (select coalesce(json_agg(json_build_object(
        'id', n.id, 'state', n.state, 'attributes', n.attributes) order by n.id), '[]'::json)
        from public.graph_nodes n where n.kind = 'attribute'),
    'ties', (select coalesce(json_agg(json_build_object(
        'type', t.to_id, 'attribute', t.from_id) order by t.to_id, t.from_id), '[]'::json)
        from (select distinct on (t.to_id, t.from_kind, t.from_id)
            t.to_id, t.from_id, t.asserted
            from public.graph_tuples t
            where t.to_kind = 'supertag' and t.kind = 'attribute_of' and t.from_kind = 'attribute'
            order by t.to_id, t.from_kind, t.from_id, t.seq desc) t
        where t.asserted)
);

grant select (singleton, snapshot) on public.block_schema_baseline to dispatch_reader;

alter table public.artifact_version_forms
    add column schema_digest text not null default '';
grant select (schema_digest) on public.artifact_version_forms to dispatch_reader;
