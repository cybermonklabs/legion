-- background.sql: copies of the document model.md in every table that a save of a document writes to, so that a scan costs more than a
-- search by index, and the rows of one save lie on index pages of their own, as in a large database. The links of a copy go to
-- other issues than those of the next one. Variables: copies.
-- It runs without triggers, so it writes what the server wrote for the model and nothing else.
begin;
set local statement_timeout = 0;
set local session_replication_role = replica;
create temporary table model on commit drop as
  select a.id, a.ref_key from public.artifacts a join public.issues i on i.key = a.issue_key where i.title = 'Background' and a.name = 'model.md';
create temporary table copies on commit drop as
  select n, md5('background ' || n)::uuid as id, m.ref_key || '-copy-' || n as ref_key, length(m.ref_key) + 1 as cut
  from model m, generate_series(1, :copies) n;
create temporary table targets on commit drop as
  select key, row_number() over (order by key) - 1 as place, count(*) over () as all_of_them from public.issues where starts_with(title, 'Linked ');
create temporary table links on commit drop as
  select c.n, t.key as old_key, other.key as new_key
  from copies c cross join targets t join targets other on other.place = (t.place + c.n * 37) % t.all_of_them;
create unique index on links (n, old_key);
analyze links;

insert into public.artifacts (id, issue_key, slug, name, kind, created_by, created_at, project_key, ref_key, last_seq)
select c.id, a.issue_key, a.slug || '-copy-' || c.n, 'copy-' || c.n || '-of-' || a.name, a.kind, a.created_by, a.created_at, a.project_key, c.ref_key, a.last_seq
from copies c cross join model m join public.artifacts a on a.id = m.id;

do $copy$
declare
  job record;
  named text;
  given text;
begin
  for job in select * from (values
    ('graph_nodes', 'g.id = m.ref_key or starts_with(g.id, m.ref_key || ''#'')',
      '{"id": "c.ref_key || substr(g.id, c.cut)"}'::jsonb, null),
    ('graph_tuples', 'g.from_id = m.ref_key or starts_with(g.from_id, m.ref_key || ''#'')',
      '{"from_id": "c.ref_key || substr(g.from_id, c.cut)", "to_id": "case when g.to_id = (select ref_key from model) or starts_with(g.to_id, (select ref_key from model) || ''#'') then c.ref_key || substr(g.to_id, c.cut) else coalesce(l.new_key, g.to_id) end"}', 'to_id'),
    ('block_refs', 'g.artifact_id = m.id',
      '{"artifact_id": "c.id", "from_node": "c.ref_key || substr(g.from_node, c.cut)", "node_address": "c.ref_key || substr(g.node_address, c.cut)", "to_id": "coalesce(l.new_key, g.to_id)"}', 'to_id'),
    ('refs', 'g.from_kind = ''artifact'' and g.from_id = m.id::text',
      '{"from_id": "c.id::text", "to_id": "coalesce(l.new_key, g.to_id)"}', 'to_id'),
    ('document_blocks', 'g.artifact_id = m.id', '{"artifact_id": "c.id", "node_address": "c.ref_key || substr(g.node_address, c.cut)"}', null),
    ('document_block_texts', 'g.artifact_id = m.id', '{"artifact_id": "c.id"}', null)
  ) j (relation, of_the_model, changed, linked) loop
    select string_agg(quote_ident(attname), ', ' order by attnum), string_agg(coalesce(job.changed ->> attname::text, 'g.' || quote_ident(attname)), ', ' order by attnum)
      into named, given
      from pg_attribute where attrelid = ('public.' || job.relation)::regclass and attnum > 0 and not attisdropped and attgenerated = '' and attname <> 'seq';
    execute format('create temporary table held on commit drop as select g.* from public.%I g, model m where %s', job.relation, job.of_the_model);
    execute format('insert into public.%I (%s) select %s from copies c cross join held g %s', job.relation, named, given,
      case when job.linked is null then '' else format('left join links l on l.n = c.n and g.to_kind = ''issue'' and l.old_key = g.%I', job.linked) end);
    drop table held;
  end loop;
end $copy$;

-- 200 and 1,000 graph rows name each session of the second and of the third group before its first use, each from a source of its own.
create temporary table source on commit drop as select id::text as id from public.comments where body = 'A comment of many sessions.';
do $sessions$
declare
  named text;
  given text;
begin
  select string_agg(quote_ident(attname), ', ' order by attnum), string_agg(case attname when 'id' then 'md5(''session source '' || n)::uuid::text' else 'g.' || quote_ident(attname) end, ', ' order by attnum)
    into named, given
    from pg_attribute where attrelid = 'public.graph_nodes'::regclass and attnum > 0 and not attisdropped and attgenerated = '';
  execute format('insert into public.graph_nodes (%s) select %s from public.graph_nodes g join source s on g.kind = ''comment'' and g.id = s.id cross join generate_series(2, 1000) n', named, given);
  select string_agg(quote_ident(attname), ', ' order by attnum), string_agg(case attname when 'from_id' then 'md5(''session source '' || n)::uuid::text' else 'g.' || quote_ident(attname) end, ', ' order by attnum)
    into named, given
    from pg_attribute where attrelid = 'public.graph_tuples'::regclass and attnum > 0 and not attisdropped and attgenerated = '' and attname <> 'seq';
  execute format('insert into public.graph_tuples (%s) select %s from public.graph_tuples g join source s on g.from_kind = ''comment'' and g.from_id = s.id and g.to_kind = ''session''
    cross join lateral generate_series(2, case when g.to_id like ''00000000-0000-4000-8003-%%'' then 1000 else 200 end) n', named, given);
end $sessions$;
commit;
select 'BACKGROUND ' || string_agg(relation || ' ' || rows, ', ')
from (select 'artifacts' as relation, count(*) as rows from public.artifacts union all select 'graph_nodes', count(*) from public.graph_nodes
  union all select 'graph_tuples', count(*) from public.graph_tuples union all select 'block_refs', count(*) from public.block_refs
  union all select 'refs', count(*) from public.refs union all select 'document_blocks', count(*) from public.document_blocks
  union all select 'issues', count(*) from public.issues) counted;
