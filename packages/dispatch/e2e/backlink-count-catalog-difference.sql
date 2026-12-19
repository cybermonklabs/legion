-- The issue backlink count's catalog difference: what a head's catalog adds or changes over its
-- base's. The c-write Job scripts and the c-page helper (backlink-count-pages-helpers.ts) both read
-- it from here, so neither holds a comparison of its own.
--
-- Run it with psql -X -tA, which prints one JSON value:
--   on the base's database, with no variable, it prints that database's listing, which the caller
--   keeps in a file;
--   on the head's database, with -v base_listing_file=<that file>, it prints the difference.
-- It reads the listing from the file itself, as a psql -v argument is bounded at 128 KiB, and
-- unsets both variables at its end, so a psql session that runs it again chooses afresh. Both runs
-- keep psql's search_path, which writes the signatures and definitions the two listings compare.
\if :{?base_listing_file}
\set base_listing `cat :'base_listing_file'`
\else
\set base_listing null
\endif
with recursive
base (listing) as (select :'base_listing'::jsonb),
-- Every function outside pg_catalog, with the body it calls other functions from: a C or internal
-- function's is a symbol, and comments are cut, so a name in one is not read as a call.
fn (oid, schema, name, signature, definition, runs_as_trigger, body) as (
  select p.oid, n.nspname, p.proname, p.oid::pg_catalog.regprocedure::text, pg_catalog.pg_get_functiondef(p.oid),
    p.prorettype in ('pg_catalog.trigger'::pg_catalog.regtype, 'pg_catalog.event_trigger'::pg_catalog.regtype),
    case when l.lanname in ('c', 'internal') then ''
      else pg_catalog.regexp_replace(pg_catalog.regexp_replace(p.prosrc, '/\*.*?\*/', '', 'g'), '--[^\n]*', '', 'g') end
  from pg_catalog.pg_proc p
  join pg_catalog.pg_namespace n on n.oid = p.pronamespace
  join pg_catalog.pg_language l on l.oid = p.prolang
  where p.prokind in ('f', 'p') and n.nspname <> 'pg_catalog'
),
-- What each function calls: what a body in SQL-standard form records in pg_depend, and each name
-- a body writes before an opening parenthesis, in its schema where the body names one. A function
-- that returns a trigger runs only as a trigger, so no body calls one.
called (caller, callee) as (
  select d.objid, d.refobjid
  from pg_catalog.pg_depend d
  where d.classid = 'pg_catalog.pg_proc'::pg_catalog.regclass and d.refclassid = 'pg_catalog.pg_proc'::pg_catalog.regclass
    and d.objid in (select oid from fn) and d.refobjid in (select oid from fn)
  union
  select f.oid, g.oid
  from fn f
  cross join lateral pg_catalog.regexp_matches(f.body,
    '(?:("[^"]+"|[[:alpha:]_][[:alnum:]_$]*)\s*\.\s*)?("[^"]+"|[[:alpha:]_][[:alnum:]_$]*)\s*\(', 'g') m
  join fn g on g.name = case when m[2] like '"%' then pg_catalog.btrim(m[2], '"') else pg_catalog.lower(m[2]) end
    and (m[1] is null or g.schema = case when m[1] like '"%' then pg_catalog.btrim(m[1], '"') else pg_catalog.lower(m[1]) end)
  where not g.runs_as_trigger
),
-- Each function and every function it calls, at any depth.
reach (root, oid) as (
  select oid, oid from fn
  union
  select r.root, c.callee from reach r join called c on c.caller = r.oid
),
trg (relation, name, definition, tgfoid) as (
  select n.nspname || '.' || c.relname, t.tgname, pg_catalog.pg_get_triggerdef(t.oid), t.tgfoid
  from pg_catalog.pg_trigger t
  join pg_catalog.pg_class c on c.oid = t.tgrelid
  join pg_catalog.pg_namespace n on n.oid = c.relnamespace
  where not t.tgisinternal and n.nspname <> 'pg_catalog'
),
rul (relation, name, view_return, definition) as (
  select n.nspname || '.' || c.relname, r.rulename, r.rulename = '_RETURN' and c.relkind in ('v', 'm'), pg_catalog.pg_get_ruledef(r.oid)
  from pg_catalog.pg_rewrite r
  join pg_catalog.pg_class c on c.oid = r.ev_class
  join pg_catalog.pg_namespace n on n.oid = c.relnamespace
  where n.nspname <> 'pg_catalog'
),
-- Every object outside pg_catalog, other than a function, that depends on a function outside
-- pg_catalog by pg_depend: a column default or generated column, a constraint, a domain's default,
-- an index, a policy, a rule (a view's _RETURN rule among them), a trigger's WHEN condition, or
-- any other. A trigger's dependency on the function it runs (tgfoid) is the trigger itself.
dependency (classid, objid, objsubid, function) as (
  select d.classid, d.objid, d.objsubid, d.refobjid
  from pg_catalog.pg_depend d
  where d.refclassid = 'pg_catalog.pg_proc'::pg_catalog.regclass and d.refobjid in (select oid from fn)
    and not (d.classid = 'pg_catalog.pg_proc'::pg_catalog.regclass
      and exists (select from pg_catalog.pg_proc p where p.oid = d.objid and p.prokind in ('f', 'p')))
    and not (d.classid = 'pg_catalog.pg_trigger'::pg_catalog.regclass
      and exists (select from pg_catalog.pg_trigger t where t.oid = d.objid and t.tgfoid = d.refobjid))
),
dependent (classid, objid, objsubid, object, functions) as (
  select d.classid, d.objid, d.objsubid, pg_catalog.pg_describe_object(d.classid, d.objid, d.objsubid),
    pg_catalog.array_agg(distinct d.function)
  from dependency d
  cross join lateral pg_catalog.pg_identify_object(d.classid, d.objid, d.objsubid) o
  where o.schema is distinct from 'pg_catalog'
  group by d.classid, d.objid, d.objsubid
),
dependent_listed (object, definition, functions) as (
  select d.object,
    case d.classid
      when 'pg_catalog.pg_attrdef'::pg_catalog.regclass then
        (select pg_catalog.pg_get_expr(a.adbin, a.adrelid) from pg_catalog.pg_attrdef a where a.oid = d.objid)
      when 'pg_catalog.pg_constraint'::pg_catalog.regclass then pg_catalog.pg_get_constraintdef(d.objid)
      when 'pg_catalog.pg_class'::pg_catalog.regclass then
        (select pg_catalog.pg_get_indexdef(i.indexrelid) from pg_catalog.pg_index i where i.indexrelid = d.objid)
      when 'pg_catalog.pg_rewrite'::pg_catalog.regclass then pg_catalog.pg_get_ruledef(d.objid)
      when 'pg_catalog.pg_trigger'::pg_catalog.regclass then pg_catalog.pg_get_triggerdef(d.objid)
      when 'pg_catalog.pg_policy'::pg_catalog.regclass then
        (select pg_catalog.concat_ws(' with check ', pg_catalog.pg_get_expr(p.polqual, p.polrelid), pg_catalog.pg_get_expr(p.polwithcheck, p.polrelid))
         from pg_catalog.pg_policy p where p.oid = d.objid)
      when 'pg_catalog.pg_type'::pg_catalog.regclass then
        (select t.typdefault from pg_catalog.pg_type t where t.oid = d.objid)
    end,
    d.functions
  from dependent d
),
listing (value) as (
  select pg_catalog.jsonb_build_object(
    'triggers', coalesce((select pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object(
        'relation', t.relation, 'name', t.name, 'definition', t.definition, 'function', t.tgfoid::pg_catalog.regprocedure::text)
      order by t.relation, t.name) from trg t), '[]'),
    'functions', coalesce((select pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object(
        'signature', f.signature, 'definition', f.definition,
        'calls', coalesce((select pg_catalog.jsonb_agg(g.signature order by g.signature)
          from reach r join fn g on g.oid = r.oid where r.root = f.oid and r.oid <> f.oid), '[]'))
      order by f.signature) from fn f), '[]'),
    'rules', coalesce((select pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object(
        'relation', r.relation, 'name', r.name, 'view_return', r.view_return, 'definition', r.definition)
      order by r.relation, r.name) from rul r), '[]'),
    'dependents', coalesce((select pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object(
        'object', d.object, 'definition', d.definition,
        'functions', (select pg_catalog.jsonb_agg(f.signature order by f.signature) from fn f where f.oid = any (d.functions)))
      order by d.object) from dependent_listed d), '[]'))
),
base_function (signature, definition) as (
  select f ->> 'signature', f ->> 'definition'
  from base, pg_catalog.jsonb_array_elements(coalesce(base.listing -> 'functions', '[]')) f
),
-- The functions the head adds or changes: no function of the base has the signature, or its
-- definition differs.
changed (oid) as (
  select f.oid from fn f left join base_function b on b.signature = f.signature
  where b.signature is null or b.definition is distinct from f.definition
),
base_trigger (relation, name, definition) as (
  select t ->> 'relation', t ->> 'name', t ->> 'definition'
  from base, pg_catalog.jsonb_array_elements(coalesce(base.listing -> 'triggers', '[]')) t
),
base_rule (relation, name) as (
  select r ->> 'relation', r ->> 'name'
  from base, pg_catalog.jsonb_array_elements(coalesce(base.listing -> 'rules', '[]')) r
),
-- The count's triggers: each trigger the base does not have, or has with another definition, or
-- whose function, or a function it calls at any depth, the head adds or changes.
listed (relation, name, tgfoid, why) as (
  select t.relation, t.name, t.tgfoid,
    case
      when b.name is null then 'the base has no such trigger'
      when b.definition is distinct from t.definition then 'its definition differs from the base''s'
      else 'the head adds or changes a function it runs: ' || (select pg_catalog.string_agg(g.signature, ', ' order by g.signature)
        from reach r join changed c on c.oid = r.oid join fn g on g.oid = r.oid where r.root = t.tgfoid)
    end
  from trg t
  left join base_trigger b on b.relation = t.relation and b.name = t.name
  where b.name is null or b.definition is distinct from t.definition
    or exists (select from reach r join changed c on c.oid = r.oid where r.root = t.tgfoid)
),
failure (value) as (
  select pg_catalog.jsonb_build_object('failure', 'the base listing is not one this file wrote: it holds no triggers, functions and rules')
  where not coalesce((select listing ? 'triggers' and listing ? 'functions' and listing ? 'rules' from base), false)
  union all
  select pg_catalog.jsonb_build_object('failure', 'it depends on a function that the head adds or changes',
    'object', d.object, 'definition', d.definition,
    'functions', (select pg_catalog.jsonb_agg(f.signature order by f.signature) from fn f join changed c on c.oid = f.oid where f.oid = any (d.functions)))
  from dependent_listed d
  where exists (select from changed c where c.oid = any (d.functions))
  union all
  select pg_catalog.jsonb_build_object('failure', 'the head adds a rule that is no view''s _RETURN rule',
    'object', 'rule ' || r.name || ' on ' || r.relation, 'definition', r.definition)
  from rul r
  where not r.view_return and not exists (select from base_rule b where b.relation = r.relation and b.name = r.name)
  union all
  select pg_catalog.jsonb_build_object('failure', 'the difference lists no trigger, so a read of its functions would time nothing')
  where not exists (select from listed)
),
difference (value) as (
  select pg_catalog.jsonb_build_object(
    'triggers', coalesce((select pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object(
        'relation', l.relation, 'name', l.name, 'function', l.tgfoid::pg_catalog.regprocedure::text, 'why', l.why)
      order by l.relation, l.name) from listed l), '[]'),
    -- The distinct functions of those triggers, each once: the set whose total_time a check sums.
    'functions', coalesce((select pg_catalog.jsonb_agg(pg_catalog.jsonb_build_object(
        'signature', o.tgfoid::pg_catalog.regprocedure::text, 'oid', o.tgfoid::bigint)
      order by o.tgfoid::pg_catalog.regprocedure::text) from (select distinct tgfoid from listed) o), '[]'),
    -- What those functions call at any depth, whose time their total_time holds.
    'calls', coalesce((select pg_catalog.jsonb_agg(distinct g.signature)
      from reach r join fn g on g.oid = r.oid where r.root in (select tgfoid from listed) and r.oid <> r.root
        and r.oid not in (select tgfoid from listed)), '[]'),
    'failures', coalesce((select pg_catalog.jsonb_agg(value) from failure), '[]'))
)
select case when :{?base_listing_file} then (select value from difference) else (select value from listing) end;
\unset base_listing
\unset base_listing_file
