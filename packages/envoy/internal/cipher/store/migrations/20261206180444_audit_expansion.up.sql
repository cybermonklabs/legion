-- replaces: 20261206180444_audit_expansion.up.sql sha256:ec042acb7a9dbcf7eeebb99f28dc09ef27f0fc96533017e826bb5916dfa49531
-- replaces: 20261206180444_audit_expansion.up.sql sha256:f5f6d9529fd2854c6c5b57689475420108b2814eac2f484ec11b27d247a215f5
-- replaces: 20261206180444_audit_expansion.up.sql sha256:6ed8782dae608fad83f7e138791c4ea0cb946a331998509bcb459642b60177fe
-- 20261206180444_audit_expansion.up.sql
--
-- The audit expansion: each new audit row records the facts the grant log joins for it, the
-- transaction that wrote it and the source generation it belongs to, and the database keeps the
-- generation registry, each generation's export progress and an append-only table for facts a
-- later backfill freezes for older rows. Every statement here is additive, and all of them commit
-- together, so no writer appends a row between the new nullable xact_id column and its default.
--
-- What it keeps. No audit row is updated, deleted or rewritten, and the append-only trigger
-- (0054) stays enabled: facts and xact_id are nullable columns with no default when they are
-- added, and source_generation is added with one constant UUID as its default, which PostgreSQL
-- records in the catalog for every existing row without rewriting the table (ddl-alter.html,
-- "Adding a Column"). Only then are the defaults set, and a later SET DEFAULT changes no existing
-- row. So an older row keeps its tuple, its id and the audit sequence, reads NULL facts and a NULL
-- xact_id, and belongs to the initial generation.
--
-- What a writer gets. An INSERT that names its columns, as the broker's writer does and the
-- previous release's did, takes the new defaults: xact_id is pg_current_xact_id(), the writing
-- transaction's id, and source_generation is audit_source_generation(), the active generation the
-- registry names. at is audit_at(), which takes the transaction's id in a statement of its own
-- before it reads clock_timestamp(), so every row's at is read after its transaction holds an id,
-- whichever of the column defaults PostgreSQL evaluates first. The previous release writes no
-- facts, so its rows hold NULL there; the writer of this release writes the facts it froze, an
-- empty object for a row that names neither an enrollment nor a request.
--
-- The generation. The initial generation's UUID is made here once, by gen_random_uuid(), and
-- written as the literal constant default of the new column. audit_source_generation() reads the
-- one registry row FOR SHARE, inside the inserting transaction, so a rotation (store's
-- RotateAuditGeneration), which takes audit in SHARE ROW EXCLUSIVE mode and then that row FOR
-- UPDATE, waits for every writer already appending and is waited for by every writer after it. A
-- READ COMMITTED writer queued behind the rotation reads the new generation; a REPEATABLE READ or
-- SERIALIZABLE transaction whose snapshot predates the rotation fails with SQLSTATE 40001 rather
-- than append into the sealed one. A locking read needs UPDATE on the locked table, which a
-- serving role will not hold on the registry, so the helper is SECURITY DEFINER, owned by the
-- login that runs the migrations; EXECUTE on both helpers is revoked from PUBLIC, and the role
-- split grants it to the serving role. Both helpers are VOLATILE and run under the search path
-- 0047 gives its guards, pg_catalog, the broker's schema, pg_temp.

create table audit_generations (
  id uuid primary key,
  predecessor uuid unique references audit_generations (id),
  state text not null check (state in ('active', 'sealed')),
  created_at timestamptz not null default now(),
  sealed_at timestamptz,
  check ((state = 'sealed') = (sealed_at is not null)),
  check (predecessor <> id)
);
-- One generation is active, and one, the initial generation, has no predecessor.
create unique index audit_generations_active on audit_generations ((true)) where state = 'active';
create unique index audit_generations_initial on audit_generations ((true)) where predecessor is null;

-- The one registry row: the active generation, how many rotations made it so, and when.
-- A rotation updates this row in place; nothing deletes or inserts it again.
create table audit_generation_registry (
  singleton boolean primary key default true check (singleton),
  active uuid not null references audit_generations (id),
  rotation bigint not null default 0 check (rotation >= 0),
  rotated_at timestamptz not null default now()
);

-- Each generation's export progress: the phase it is in (legacy rows, which hold no xact_id, in
-- id order, then xid rows in (xact_id, id) order), the last xact_id and id it confirmed, and the
-- archive object that confirmation names, by key and object generation. A compare-and-set of
-- this row compares phase, xact_id and last_id together.
create table audit_export_cursor (
  source_generation uuid primary key references audit_generations (id),
  phase text not null default 'legacy' check (phase in ('legacy', 'xid')),
  xact_id xid8,
  last_id bigint not null default 0 check (last_id >= 0),
  confirmed_object text,
  confirmed_object_generation bigint,
  check (phase = 'xid' or xact_id is null),
  check ((confirmed_object is null) = (confirmed_object_generation is null))
);

-- Facts a backfill freezes for a row whose own facts are NULL, keyed by the row's generation and
-- id, since ids repeat across generations; at is the row's own, so it joins a table partitioned
-- on (at, id). Nothing fills it at boot.
create table audit_facts_backfill (
  source_generation uuid not null references audit_generations (id),
  audit_id bigint not null,
  at timestamptz not null,
  facts jsonb not null,
  frozen_at timestamptz not null,
  primary key (source_generation, audit_id)
);

-- audit_facts_backfill is appended to as audit is (0054): an UPDATE, a DELETE or a TRUNCATE of it
-- is refused with SQLSTATE 23514, once for each statement, whatever it matches.
create function refuse_audit_facts_backfill_change() returns trigger language plpgsql as $$
begin
  raise exception 'audit_facts_backfill holds facts frozen once for an audit row, and its rows are only appended: % is refused', tg_op
    using errcode = 'check_violation';
end
$$;

create trigger audit_facts_backfill_append_only before update or delete or truncate on audit_facts_backfill
  for each statement execute function refuse_audit_facts_backfill_change();

create function audit_at() returns timestamptz language plpgsql volatile as $$
begin
  perform pg_current_xact_id();
  return clock_timestamp();
end
$$;

create function audit_source_generation() returns uuid language plpgsql volatile security definer as $$
declare
  generation uuid;
begin
  select r.active into strict generation from audit_generation_registry r where r.singleton for share;
  return generation;
end
$$;

revoke execute on function audit_at() from public;
revoke execute on function audit_source_generation() from public;

alter table audit add column facts jsonb, add column xact_id xid8;
alter table audit alter column xact_id set default pg_current_xact_id();

do $$
declare
  initial uuid := gen_random_uuid();
begin
  insert into audit_generations (id, state) values (initial, 'active');
  insert into audit_generation_registry (active) values (initial);
  insert into audit_export_cursor (source_generation) values (initial);
  execute format('alter table %I.audit add column source_generation uuid not null default %L::uuid', current_schema(), initial);
  execute format('alter function %I.refuse_audit_facts_backfill_change() set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
  execute format('alter function %I.audit_at() set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
  execute format('alter function %I.audit_source_generation() set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
end
$$;

alter table audit alter column source_generation set default audit_source_generation();
alter table audit alter column at set default audit_at();

-- BEGIN GENERATED CIPHER RIGHTS
-- Generated from roles_policy.json by roles_generate.py. Do not edit this snapshot.
-- Only these roots and their catalog-verified dependents receive ACL writes.
-- The locked current-policy guard, not this historical snapshot, owns completeness.
do $cipher_rights$
declare
  policy constant jsonb := $cipher_policy${"additional_application_objects":[],"catalog_classes":["pg_namespace","pg_class","pg_index","pg_constraint","pg_inherits","pg_partitioned_table","pg_trigger","pg_proc","pg_type","pg_operator","pg_opclass","pg_opfamily","pg_collation","pg_conversion","pg_ts_config","pg_ts_dict","pg_statistic_ext","pg_cast via pg_depend","pg_depend","pg_default_acl","pg_parameter_acl"],"compatibility_status":"unresolved: released no-boot-DDL deployed and rollback image digests and source commits have not been observed; current-source rights only, not release compatibility proof","compatible_image_record_fields":["purpose","image_digest","source_commit"],"compatible_images":[],"database":{"compatibility":["CONNECT"],"identity":"current_database()","migration":["CONNECT","CREATE"],"owner":"administrator","public":[],"serving":["CONNECT"]},"defaults":[{"compatibility":[],"kind":"function","owner":"cipher_migrate","public":[],"scope":"global","serving":[]},{"compatibility":[],"kind":"table","owner":"cipher_migrate","public":[],"scope":"global","serving":[]},{"compatibility":[],"kind":"sequence","owner":"cipher_migrate","public":[],"scope":"global","serving":[]},{"compatibility":[],"kind":"type","owner":"cipher_migrate","public":[],"scope":"global","serving":[]},{"compatibility":[],"kind":"function","owner":"cipher_migrate","public":[],"scope":"public","serving":[]},{"compatibility":[],"kind":"table","owner":"cipher_migrate","public":[],"scope":"public","serving":[]},{"compatibility":[],"kind":"sequence","owner":"cipher_migrate","public":[],"scope":"public","serving":[]},{"compatibility":[],"kind":"type","owner":"cipher_migrate","public":[],"scope":"public","serving":[]}],"dependent_objects":[{"catalog":"pg_index","dependency":"pg_depend directly or through pg_constraint.conindid/conrelid","kind":"index","owner":"cipher_migrate","parent":"indrelid","serving":[]},{"catalog":"pg_type","dependency":"pg_depend","kind":"row_type","owner":"cipher_migrate","parent":"typrelid","serving":[]},{"catalog":"pg_type","dependency":"pg_depend; effective USAGE follows element type, array ACL cannot be granted independently","kind":"array_type","owner":"cipher_migrate","parent":"typelem/typarray","serving":[]},{"catalog":"pg_class","dependency":"pg_depend internal dependency on application relation","kind":"toast","owner":"cipher_migrate","parent":"reltoastrelid","serving":[]}],"deployment_metadata":[{"objects":[{"acl":{"broker":["SELECT"]},"kind":"table","name":"record","owner":"cipher_migrate"}],"presence":"optional_schema_complete","schema":"database_switch","schema_acl":{"broker":["USAGE"]},"schema_owner":"cipher_migrate"},{"objects":[{"acl":{"cipher_drill_observer":["SELECT"]},"columns":["source_generation:uuid","id:bigint","xact_id:xid8"],"definition":"SELECT source_generation, id, xact_id FROM audit;","kind":"view","name":"cipher_drill_audit_ids","owner":"cipher_migrate"},{"acl":{"cipher_drill_observer":["SELECT"]},"columns":["active_generation:uuid"],"definition":"SELECT active AS active_generation FROM audit_generation_registry;","kind":"view","name":"cipher_drill_source_state","owner":"cipher_migrate"}],"presence":"optional_complete_group","schema":"__SCHEMA__","schema_acl":{"cipher_drill_observer":["USAGE"]},"schema_owner":"administrator"}],"format":"cipher-database-rights/1","migration_role":"cipher_migrate","objects":[{"kind":"table","name":"audit_generations","serving":["SELECT"],"source":"store/audit_export.go: generation discovery and sealed drain"},{"kind":"table","name":"audit_generation_registry","serving":[],"source":"store/audit_generation.go: migration-only rotation and exact audit_source_generation definer"},{"kind":"table","name":"audit_export_cursor","serving":["SELECT","UPDATE"],"source":"store/audit_export.go: cursor reads and compare-and-set"},{"kind":"table","name":"audit_facts_backfill","serving":["SELECT"],"source":"store/grantlog.go: frozen historical facts; backfill writes use migration authority"},{"arguments":"","kind":"function","name":"audit_at","routine":{"body_sha256":"286e94a0bf97ff5c03987bcdca11972c11d759c3d68f14ae259784a97d4bb104","language":"plpgsql","leakproof":false,"parallel":"u","returns":"timestamp with time zone","security_definer":false,"set_returning":false,"settings":["search_path=pg_catalog, __SCHEMA__, pg_temp"],"strict":false,"volatility":"v"},"serving":["EXECUTE"],"source":"audit.at default, including compatible column-list inserts"},{"arguments":"","kind":"function","name":"audit_source_generation","routine":{"body_sha256":"85e2fa62eaa5dec111c486cf01dd64027df925ed1dce269587743153b4f73b22","language":"plpgsql","leakproof":false,"parallel":"u","returns":"uuid","security_definer":true,"set_returning":false,"settings":["search_path=pg_catalog, __SCHEMA__, pg_temp"],"strict":false,"volatility":"v"},"serving":["EXECUTE"],"source":"audit.source_generation default: singleton FOR SHARE read, no direct registry right"},{"arguments":"","kind":"function","name":"refuse_audit_facts_backfill_change","routine":{"body_sha256":"3d4bef05601c7a323e02ac78ef71baa002e373c8bae041096416d3e988f804d5","language":"plpgsql","leakproof":false,"parallel":"u","returns":"trigger","security_definer":false,"set_returning":false,"settings":["search_path=pg_catalog, __SCHEMA__, pg_temp"],"strict":false,"volatility":"v"},"serving":[],"source":"audit_facts_backfill_append_only trigger, no caller EXECUTE"}],"parameter_acl_rules":{"explicit_application_grants":[],"public_delegated_setting_grants":[]},"partitioned_audit":{"default_bound":"DEFAULT","history_bound_prefix":"FOR VALUES FROM (MINVALUE) TO (","minimum_month_partitions":3,"minimum_partitions":5,"objects":[{"arguments":"date","kind":"function","name":"partition_audit_by_month","routine":{"body_sha256":"9233646190c4ab70bd053c81270206b12f0f26bac9cb52b8e3fa7224e0a1111b","language":"plpgsql","leakproof":false,"parallel":"u","returns":"void","security_definer":false,"set_returning":false,"settings":["TimeZone=UTC","lock_timeout=5s","search_path=pg_catalog, __SCHEMA__, pg_temp"],"strict":false,"volatility":"v"},"serving":[],"source":"testdata/audit_partition_by_month.sql: migration-only future conversion fixture"},{"arguments":"date","kind":"function","name":"create_audit_month_partition","routine":{"body_sha256":"2deab346af4722833bf66b5a85a7effd895c1f1ae177942e6db2dcd1269bbd56","language":"plpgsql","leakproof":false,"parallel":"u","returns":"regclass","security_definer":false,"set_returning":false,"settings":["TimeZone=UTC","search_path=pg_catalog, __SCHEMA__, pg_temp"],"strict":false,"volatility":"v"},"serving":[],"source":"testdata/audit_partition_by_month.sql: migration-only later partition maintenance"},{"arguments":"regclass, regclass","kind":"function","name":"copy_audit_privileges","routine":{"body_sha256":"3f70cbad9ae811301bb25c1ba6b109c8f987bfc5abcd28d2c8b152973138e43a","language":"plpgsql","leakproof":false,"parallel":"u","returns":"void","security_definer":false,"set_returning":false,"settings":["search_path=pg_catalog, __SCHEMA__, pg_temp"],"strict":false,"volatility":"v"},"serving":[],"source":"testdata/audit_partition_by_month.sql: migration-only exact owner and ACL copying"},{"arguments":"regclass","kind":"function","name":"protect_audit_relation","routine":{"body_sha256":"2d81b9762e51947306c54266e5349d68ada626bef8b49e01d5435ce7885d489b","language":"plpgsql","leakproof":false,"parallel":"u","returns":"void","security_definer":false,"set_returning":false,"settings":["search_path=pg_catalog, __SCHEMA__, pg_temp"],"strict":false,"volatility":"v"},"serving":[],"source":"testdata/audit_partition_by_month.sql: migration-only statement refusal installation"}],"partition_key":"RANGE (at)","partition_kind":"table","partitioned_kind":"partitioned_table","refusal_triggers":[{"arguments":"","columns":"","constraint":false,"deferrable":false,"enabled":"O","function":"refuse_audit_change()","initially_deferred":false,"name":"audit_append_only","type":58,"when":false},{"arguments":"","columns":"","constraint":false,"deferrable":false,"enabled":"O","function":"refuse_audit_change()","initially_deferred":false,"name":"audit_append_only_rows","type":27,"when":false}],"rights_from":"audit","root":"audit","unpartitioned_kind":"table"},"roles":[{"bypassrls":false,"createdb":false,"createrole":false,"login":false,"memberships":[],"name":"cipher_migrate","replication":false,"superuser":false},{"bypassrls":false,"createdb":false,"createrole":false,"login":false,"memberships":[],"name":"cipher_serving","replication":false,"superuser":false}],"schema":{"compatibility":["USAGE"],"identity":"public","migration":["USAGE","CREATE"],"owner":"administrator","public":[],"serving":["USAGE"]},"schema_binding":{"allowed_fixture_targets":["broker_test"],"from":"public","other_substitutions":false},"security_definer_allowlist":["public.audit_source_generation()"],"serving_role":"cipher_serving","session_operations":["LISTEN/NOTIFY use database CONNECT and no additional object grant","request, work and listener pools use the same serving role"],"source_schema":"public"}$cipher_policy$::jsonb;
  schema_name text := current_schema();
  object jsonb;
  catalog_snapshot jsonb;
  actual jsonb;
  scoped_objects jsonb;
  form jsonb;
  root jsonb;
  root_rights jsonb;
  expected_triggers jsonb;
  partition_count integer;
  history_count integer;
  month_count integer;
  default_count integer;
  found_root boolean;
  qualified text;
  sql_kind text;
  grants text;
  entry record;
  acl_entry record;
  default_kind text;
  default_scope text;
begin
  if schema_name not in ('public', 'broker_test') then
    raise exception 'cipher rights: unsupported schema binding %', schema_name;
  end if;
  if current_user <> policy->>'migration_role' then
    raise exception 'cipher migration bootstrap required: current role must be cipher_migrate';
  end if;
  for entry in select value from jsonb_array_elements(policy->'roles') loop
    if not exists(select from pg_catalog.pg_roles where rolname=entry.value->>'name'
      and not rolcanlogin and not rolsuper and not rolcreatedb and not rolcreaterole and not rolreplication and not rolbypassrls)
      or exists(select from pg_catalog.pg_auth_members m join pg_catalog.pg_roles r on r.oid=m.member where r.rolname=entry.value->>'name') then
      raise exception 'cipher migration bootstrap required: fixed NOLOGIN role % has missing or unsafe attributes/memberships',entry.value->>'name';
    end if;
  end loop;
  -- Validate all scoped identities and dependents before the first ACL write.
  select coalesce(jsonb_agg(catalog_object),'[]'::jsonb) into catalog_snapshot
    from (with objects as (
with ns as (select oid from pg_catalog.pg_namespace where nspname=schema_name), roots as (
 select c.oid,c.reltoastrelid from pg_catalog.pg_class c join ns on ns.oid=c.relnamespace
), relations as (
 select oid from roots union select reltoastrelid from roots where reltoastrelid<>0
 union select i.indexrelid from pg_catalog.pg_index i join roots r on r.reltoastrelid=i.indrelid
)
 select 'pg_catalog.pg_class'::regclass classid,c.oid,c.relname name,
   case c.relkind when 'r' then 'table' when 'p' then 'partitioned_table' when 'v' then 'view'
     when 'm' then 'materialized_view' when 'S' then 'sequence' when 'i' then 'index' when 'I' then 'index'
     when 'f' then 'foreign_table' when 't' then 'toast' else 'relation:'||c.relkind::text end kind,
   ''::text arguments,c.relowner owner,false security_definer,
   coalesce((select parent.relname from pg_catalog.pg_index i join pg_catalog.pg_class parent on parent.oid=i.indrelid
     where i.indexrelid=c.oid and (parent.relnamespace=c.relnamespace or parent.oid in(select reltoastrelid from roots)) and (
       exists(select from pg_catalog.pg_depend d where d.classid='pg_catalog.pg_class'::regclass and d.objid=c.oid
         and d.refclassid='pg_catalog.pg_class'::regclass and d.refobjid=parent.oid)
       or exists(select from pg_catalog.pg_constraint con join pg_catalog.pg_depend d
         on d.refclassid='pg_catalog.pg_constraint'::regclass and d.refobjid=con.oid
         where con.conrelid=parent.oid and con.conindid=c.oid
           and d.classid='pg_catalog.pg_class'::regclass and d.objid=c.oid and d.deptype='i'))),
     (select parent.relname from pg_catalog.pg_class parent join roots r on r.oid=parent.oid
       where parent.reltoastrelid=c.oid and exists(select from pg_catalog.pg_depend d
         where d.classid='pg_catalog.pg_class'::regclass and d.objid=c.oid and d.refclassid='pg_catalog.pg_class'::regclass and d.refobjid=parent.oid and d.deptype='i')),
     (select parent.relname from pg_catalog.pg_inherits i join pg_catalog.pg_class parent on parent.oid=i.inhparent
       where c.relispartition and i.inhrelid=c.oid and not i.inhdetachpending
         and parent.relnamespace=c.relnamespace and parent.relkind='p'), '') parent,
   coalesce(c.relacl,pg_catalog.acldefault(case when c.relkind='S' then 's'::"char" else 'r'::"char" end,c.relowner)) acl,c.relacl raw_acl
 from pg_catalog.pg_class c join relations r on r.oid=c.oid
 union all
 select 'pg_catalog.pg_proc'::regclass,p.oid,p.proname,
   case p.prokind when 'p' then 'procedure' when 'a' then 'aggregate' when 'f' then 'function' else 'routine:'||p.prokind::text end,
   pg_catalog.oidvectortypes(p.proargtypes),p.proowner,p.prosecdef,'',coalesce(p.proacl,pg_catalog.acldefault('f',p.proowner)),p.proacl
 from pg_catalog.pg_proc p join ns on ns.oid=p.pronamespace
 union all
 select 'pg_catalog.pg_type'::regclass,t.oid,t.typname,
   case when c.oid is not null then 'row_type' when element.oid is not null then 'array_type' else 'type' end,
   '',t.typowner,false,coalesce(c.relname,element.typname,''),
   case when element.oid is not null then coalesce(element.typacl,pg_catalog.acldefault('T',element.typowner))
     else coalesce(t.typacl,pg_catalog.acldefault('T',t.typowner)) end,t.typacl
 from pg_catalog.pg_type t join ns on ns.oid=t.typnamespace
 left join pg_catalog.pg_class c on c.oid=t.typrelid and c.relnamespace=t.typnamespace and exists (
   select from pg_catalog.pg_depend d where d.classid='pg_catalog.pg_type'::regclass and d.objid=t.oid
     and d.refclassid='pg_catalog.pg_class'::regclass and d.refobjid=c.oid and d.deptype='i')
 left join pg_catalog.pg_type element on element.oid=t.typelem and element.typarray=t.oid and element.typnamespace=t.typnamespace and exists (
   select from pg_catalog.pg_depend d where d.classid='pg_catalog.pg_type'::regclass and d.objid=t.oid
     and d.refclassid='pg_catalog.pg_type'::regclass and d.refobjid=element.oid and d.deptype in ('i','a'))
 union all
 select 'pg_catalog.pg_operator'::regclass,o.oid,o.oprname,'operator',
   pg_catalog.format_type(o.oprleft,null)||', '||pg_catalog.format_type(o.oprright,null),o.oprowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_operator o join ns on ns.oid=o.oprnamespace
 union all
 select 'pg_catalog.pg_opclass'::regclass,o.oid,o.opcname,'operator_class',a.amname,o.opcowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_opclass o join ns on ns.oid=o.opcnamespace join pg_catalog.pg_am a on a.oid=o.opcmethod
 union all
 select 'pg_catalog.pg_opfamily'::regclass,o.oid,o.opfname,'operator_family',a.amname,o.opfowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_opfamily o join ns on ns.oid=o.opfnamespace join pg_catalog.pg_am a on a.oid=o.opfmethod
 union all
 select 'pg_catalog.pg_collation'::regclass,o.oid,o.collname,'collation','',o.collowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_collation o join ns on ns.oid=o.collnamespace
 union all
 select 'pg_catalog.pg_conversion'::regclass,o.oid,o.conname,'conversion','',o.conowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_conversion o join ns on ns.oid=o.connamespace
 union all
 select 'pg_catalog.pg_ts_config'::regclass,o.oid,o.cfgname,'text_search_configuration','',o.cfgowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_ts_config o join ns on ns.oid=o.cfgnamespace
 union all
 select 'pg_catalog.pg_ts_dict'::regclass,o.oid,o.dictname,'text_search_dictionary','',o.dictowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_ts_dict o join ns on ns.oid=o.dictnamespace
 union all
 select 'pg_catalog.pg_statistic_ext'::regclass,o.oid,o.stxname,'extended_statistics','',o.stxowner,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_statistic_ext o join ns on ns.oid=o.stxnamespace
 union all
 select distinct 'pg_catalog.pg_cast'::regclass,c.oid,c.oid::text,'cast','',0::oid,false,'',null::aclitem[],null::aclitem[]
 from pg_catalog.pg_cast c join pg_catalog.pg_depend d on d.classid='pg_catalog.pg_cast'::regclass and d.objid=c.oid
 where (d.refclassid='pg_catalog.pg_type'::regclass and exists(select from pg_catalog.pg_type t join ns on ns.oid=t.typnamespace where t.oid=d.refobjid))
   or (d.refclassid='pg_catalog.pg_proc'::regclass and exists(select from pg_catalog.pg_proc p join ns on ns.oid=p.pronamespace where p.oid=d.refobjid))
)
select jsonb_build_object('kind',o.kind,'name',o.name,'arguments',o.arguments,
 'schema',identified.schema,'identity',identified.identity,
 'owner',pg_catalog.pg_get_userbyid(o.owner),'parent',o.parent,'security_definer',o.security_definer,
 'relation',case when c.oid is null then null else jsonb_build_object(
   'is_partition',c.relispartition,
   'parents',coalesce((select jsonb_agg(pg_catalog.format('%I.%I',n.nspname,parent.relname) order by i.inhseqno)
     from pg_catalog.pg_inherits i join pg_catalog.pg_class parent on parent.oid=i.inhparent
     join pg_catalog.pg_namespace n on n.oid=parent.relnamespace where i.inhrelid=c.oid),'[]'::jsonb),
   'detaching',exists(select from pg_catalog.pg_inherits i where i.inhrelid=c.oid and i.inhdetachpending),
   'partition_key',case when c.relkind='p' then pg_catalog.pg_get_partkeydef(c.oid) else '' end,
   'bound',coalesce(pg_catalog.pg_get_expr(c.relpartbound,c.oid),''),
   'partition_count',(select count(*) from pg_catalog.pg_inherits i where i.inhparent=c.oid),
   'column_acl',exists(select from pg_catalog.pg_attribute a cross join lateral pg_catalog.aclexplode(a.attacl) acl
     where a.attrelid=c.oid and acl.grantee<>c.relowner),
   'triggers',coalesce((select jsonb_agg(jsonb_build_object(
     'name',t.tgname,'function',pg_catalog.format('%I.%I(%s)',n.nspname,f.proname,pg_catalog.oidvectortypes(f.proargtypes)),
     'type',t.tgtype,'enabled',t.tgenabled::text,'constraint',t.tgconstraint<>0,
     'deferrable',t.tgdeferrable,'initially_deferred',t.tginitdeferred,
     'arguments',pg_catalog.encode(t.tgargs,'hex'),'columns',t.tgattr::text,'when',t.tgqual is not null)
     order by t.tgname) from pg_catalog.pg_trigger t join pg_catalog.pg_proc f on f.oid=t.tgfoid
     join pg_catalog.pg_namespace n on n.oid=f.pronamespace where t.tgrelid=c.oid and not t.tgisinternal),'[]'::jsonb)) end,
 'extension',coalesce(e.extname,''),
 'extension_safe',coalesce(e.extname='btree_gist' and e.extnamespace=(select oid from pg_catalog.pg_namespace where nspname=schema_name)
   and exists(select from pg_catalog.pg_available_extension_versions v where v.name=e.extname and v.version=e.extversion and v.trusted)
   and (o.owner=(select oid from pg_catalog.pg_roles where rolname='cipher_migrate')
     or exists(select from pg_catalog.pg_roles r where r.oid=o.owner and r.rolsuper))
   and e.extowner<>(select oid from pg_catalog.pg_roles where rolname='cipher_serving'),false),
 'routine',case when p.oid is null then null else jsonb_build_object(
   'returns',pg_catalog.pg_get_function_result(p.oid),'set_returning',p.proretset,
   'language',(select lanname from pg_catalog.pg_language where oid=p.prolang),
   'volatility',p.provolatile::text,'security_definer',p.prosecdef,'strict',p.proisstrict,
   'leakproof',p.proleakproof,'parallel',p.proparallel::text,
   'settings',coalesce(to_jsonb(p.proconfig),'[]'::jsonb),
   'body_sha256',pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p.prosrc,'UTF8')),'hex')) end,
 'acl',coalesce((select jsonb_agg(jsonb_build_object('role',case when a.grantee=0 then 'PUBLIC' else pg_catalog.pg_get_userbyid(a.grantee) end,
   'privilege',a.privilege_type,'grant_option',a.is_grantable) order by a.grantee,a.privilege_type)
   from pg_catalog.aclexplode(o.acl) a),'[]'::jsonb),
 'raw_acl',coalesce((select jsonb_agg(jsonb_build_object('role',case when a.grantee=0 then 'PUBLIC' else pg_catalog.pg_get_userbyid(a.grantee) end,
   'privilege',a.privilege_type,'grant_option',a.is_grantable) order by a.grantee,a.privilege_type)
   from pg_catalog.aclexplode(o.raw_acl) a),'[]'::jsonb))
from objects o cross join lateral pg_catalog.pg_identify_object(o.classid,o.oid,0) identified
left join pg_catalog.pg_proc p on o.classid='pg_catalog.pg_proc'::regclass and p.oid=o.oid
left join pg_catalog.pg_class c on o.classid='pg_catalog.pg_class'::regclass and c.oid=o.oid
left join pg_catalog.pg_depend extension_dependency on extension_dependency.classid=o.classid and extension_dependency.objid=o.oid
 and extension_dependency.refclassid='pg_catalog.pg_extension'::regclass and extension_dependency.deptype='e'
left join pg_catalog.pg_extension e on e.oid=extension_dependency.refobjid
order by o.kind,o.name,o.arguments
) catalog(catalog_object);
  -- BEGIN CIPHER AUDIT FORM
  -- The fixture census consumes this same form selection, never a second list
  -- of partition/helper privileges. A snapshot without audit stays scoped.
  scoped_objects := policy->'objects';
  form := policy->'partitioned_audit';
  if exists(select from jsonb_array_elements(scoped_objects) o where o->>'name'=form->>'root') then
    select value into root from jsonb_array_elements(catalog_snapshot)
      where value->>'name'=form->>'root' and value->'relation'<>'null'::jsonb;
    if root is null or root->>'kind'=form->>'unpartitioned_kind' then
      if exists(select from jsonb_array_elements(catalog_snapshot) a join jsonb_array_elements(form->'objects') h
          on a->>'name'=h->>'name')
        or (root is not null and (root->>'parent'<>'' or (root->'relation'->>'is_partition')::boolean
          or jsonb_array_length(root->'relation'->'parents')<>0 or (root->'relation'->>'partition_count')::integer<>0)) then
        raise exception 'cipher rights: incomplete or mixed audit application form';
      end if;
    else
      if root->>'kind'<>form->>'partitioned_kind' or root->>'parent'<>''
        or (root->'relation'->>'is_partition')::boolean or jsonb_array_length(root->'relation'->'parents')<>0
        or root->'relation'->>'partition_key'<>form->>'partition_key' or (root->'relation'->>'column_acl')::boolean then
        raise exception 'cipher rights: unsupported partitioned audit application form';
      end if;
      select value into strict root_rights from jsonb_array_elements(scoped_objects)
        where value->>'name'=form->>'rights_from' and value->>'kind'=form->>'unpartitioned_kind';
      if form->>'root'<>form->>'rights_from' then raise exception 'cipher rights: missing canonical audit rights'; end if;
      select jsonb_agg(case when o->>'name'=form->>'root' then o||jsonb_build_object('kind',form->>'partitioned_kind') else o end)
        into scoped_objects from jsonb_array_elements(scoped_objects) o;
      scoped_objects := scoped_objects || (form->'objects');
      for object in select value from jsonb_array_elements(form->'objects') loop
        if not exists(select from jsonb_array_elements(catalog_snapshot) a where a->>'parent'=''
          and a->>'kind'=object->>'kind' and a->>'name'=object->>'name'
          and a->>'arguments'=object->>'arguments') then
          raise exception 'cipher rights: incomplete partitioned audit form: missing helper %',object->>'name';
        end if;
      end loop;
      select jsonb_agg(t||jsonb_build_object('function',format('%I.',schema_name)||(t->>'function')) order by t->>'name')
        into expected_triggers from jsonb_array_elements(form->'refusal_triggers') t;
      partition_count := 0; history_count := 0; month_count := 0; default_count := 0;
      for actual in select value from jsonb_array_elements(catalog_snapshot)
        where value->>'parent'=form->>'root' and (value->'relation'->>'is_partition')::boolean
      loop
        if actual->>'kind'<>form->>'partition_kind' or (actual->'relation'->>'detaching')::boolean
          or actual->'relation'->'parents'<>jsonb_build_array(format('%I.%I',schema_name,form->>'root'))
          or (actual->'relation'->>'partition_count')::integer<>0 or (actual->'relation'->>'column_acl')::boolean then
          raise exception 'cipher rights: unsafe audit partition %',actual->>'identity';
        end if;
        if actual->'relation'->'triggers'<>expected_triggers then
          raise exception 'cipher rights: unsafe audit refusal triggers on %',actual->>'identity';
        end if;
        partition_count := partition_count+1;
        if actual->'relation'->>'bound'=form->>'default_bound' then default_count := default_count+1;
        elsif starts_with(actual->'relation'->>'bound',form->>'history_bound_prefix') then history_count := history_count+1;
        elsif starts_with(actual->'relation'->>'bound','FOR VALUES FROM (') then month_count := month_count+1;
        else raise exception 'cipher rights: unsupported audit partition bound %',actual->>'identity';
        end if;
        scoped_objects := scoped_objects||jsonb_build_array(root_rights||jsonb_build_object(
          'name',actual->>'name','kind',actual->>'kind'));
      end loop;
      if partition_count<>(root->'relation'->>'partition_count')::integer
        or partition_count<(form->>'minimum_partitions')::integer or history_count<>1 or default_count<>1
        or month_count<(form->>'minimum_month_partitions')::integer then
        raise exception 'cipher rights: incomplete partitioned audit form: history/month/default coverage';
      end if;
      if root->'relation'->'triggers'<>expected_triggers then
        raise exception 'cipher rights: unsafe audit refusal triggers on %',root->>'identity';
      end if;
    end if;
  end if;
  -- END CIPHER AUDIT FORM
  for object in select value from jsonb_array_elements(scoped_objects) loop
    found_root := false;
    for actual in
      select catalog_object from jsonb_array_elements(catalog_snapshot) catalog(catalog_object)
      where (catalog_object->>'name'=object->>'name'
        and catalog_object->>'arguments'=coalesce(object->>'arguments',''))
        or catalog_object->>'parent'=object->>'name'
        or catalog_object->>'parent' in (
          select child->>'name' from jsonb_array_elements(catalog_snapshot) dependents(child)
          where child->>'parent'=object->>'name')
    loop
      if actual->>'name'=object->>'name' and actual->>'arguments'=coalesce(object->>'arguments','')
        and (actual->>'parent'='' or actual->>'kind'=form->>'partition_kind') then
        if actual->>'kind'<>object->>'kind' then
          raise exception 'cipher rights: wrong kind for %',actual->>'identity';
        end if;
        found_root := true;
      elsif actual->>'kind' not in ('index','toast','row_type','array_type') and not exists(
        select from jsonb_array_elements(scoped_objects) o where o->>'name'=actual->>'name' and o->>'kind'=actual->>'kind') then
        raise exception 'cipher rights: unsafe dependent %',actual->>'identity';
      end if;
      if actual->>'owner'<>policy->>'migration_role' or actual->>'extension'<>'' then
        raise exception 'cipher migration bootstrap required: % owner must be cipher_migrate and not an extension member',actual->>'identity';
      end if;
      if actual->>'name'=object->>'name' and actual->>'kind'=object->>'kind' and object ? 'routine' then
        if actual->'routine' is distinct from replace((object->'routine')::text,'__SCHEMA__',schema_name)::jsonb then
          raise exception 'cipher rights: unsafe helper definition %',actual->>'identity';
        end if;
      elsif (actual->>'security_definer')::boolean then
        raise exception 'cipher rights: SECURITY DEFINER % is not allowlisted',actual->>'identity';
      end if;
    end loop;
    if not found_root then
      raise exception 'cipher rights: missing application object %.%(%)',schema_name,object->>'name',coalesce(object->>'arguments','');
    end if;
  end loop;
  -- An IN SCHEMA revoke cannot remove the built-in global PUBLIC defaults.
  for entry in select d.defaclnamespace,d.defaclobjtype,a.grantee
    from pg_catalog.pg_default_acl d cross join lateral pg_catalog.aclexplode(d.defaclacl) a
    where d.defaclrole=(select oid from pg_catalog.pg_roles where rolname=policy->>'migration_role')
      and d.defaclnamespace in (0,(select oid from pg_catalog.pg_namespace where nspname=schema_name))
      and a.grantee not in (0,d.defaclrole)
  loop
    default_kind := case entry.defaclobjtype when 'r' then 'tables' when 'S' then 'sequences' when 'f' then 'functions' when 'T' then 'types' when 'n' then 'schemas' end;
    if default_kind is null then raise exception 'cipher rights: unknown default ACL kind %',entry.defaclobjtype; end if;
    default_scope := case when entry.defaclnamespace=0 then '' else format(' in schema %I',schema_name) end;
    execute format('alter default privileges for role %I%s revoke all on %s from %I',policy->>'migration_role',default_scope,default_kind,pg_catalog.pg_get_userbyid(entry.grantee));
  end loop;
  for entry in select value from jsonb_array_elements(policy->'defaults') loop
    default_kind := case entry.value->>'kind' when 'function' then 'functions' when 'sequence' then 'sequences' when 'type' then 'types' else 'tables' end;
    default_scope := case when entry.value->>'scope'='global' then '' else format(' in schema %I',schema_name) end;
    execute format('alter default privileges for role %I%s revoke all on %s from public, %I',policy->>'migration_role',default_scope,default_kind,policy->>'serving_role');
  end loop;
  for object in select value from jsonb_array_elements(scoped_objects) loop
    qualified := format('%I.%I',schema_name,object->>'name');
    sql_kind := case object->>'kind' when 'sequence' then 'sequence' when 'function' then 'function' when 'procedure' then 'procedure' when 'aggregate' then 'function' when 'type' then 'type' else 'table' end;
    if sql_kind in ('function','procedure') then qualified := qualified || '(' || coalesce(object->>'arguments','') || ')'; end if;
    for acl_entry in
      select distinct a.grantee from (
        select p.proacl acl from pg_catalog.pg_proc p where p.oid=case when sql_kind in ('function','procedure') then qualified::regprocedure end
        union all
        select c.relacl from pg_catalog.pg_class c where c.oid=case when sql_kind in ('table','sequence') then to_regclass(qualified) end
        union all
        select t.typacl from pg_catalog.pg_type t where t.oid=case when sql_kind='type' then to_regtype(qualified) end
      ) acl cross join lateral pg_catalog.aclexplode(acl.acl) a
      where a.grantee not in (0,(select oid from pg_catalog.pg_roles where rolname=policy->>'migration_role'))
    loop
      execute format('revoke all on %s %s from %I cascade',sql_kind,qualified,pg_catalog.pg_get_userbyid(acl_entry.grantee));
    end loop;
    if sql_kind='table' then
      for acl_entry in select a.attname,acl.grantee from pg_catalog.pg_attribute a cross join lateral pg_catalog.aclexplode(a.attacl) acl
        where a.attrelid=to_regclass(qualified) and acl.grantee<>(select oid from pg_catalog.pg_roles where rolname=policy->>'migration_role')
      loop
        execute format('revoke all (%I) on table %s from %s cascade',acl_entry.attname,qualified,
          case when acl_entry.grantee=0 then 'public' else quote_ident(pg_catalog.pg_get_userbyid(acl_entry.grantee)) end);
      end loop;
      -- Only the declared relation's dependent row type is writable here.
      for entry in select t.oid,t.typname,t.typacl from pg_catalog.pg_type t
        join pg_catalog.pg_depend d on d.classid='pg_catalog.pg_type'::regclass and d.objid=t.oid
          and d.refclassid='pg_catalog.pg_class'::regclass and d.refobjid=to_regclass(qualified) and d.deptype='i'
        where t.typrelid=to_regclass(qualified)
      loop
        for acl_entry in select distinct a.grantee from pg_catalog.aclexplode(entry.typacl) a
          where a.grantee not in (0,(select oid from pg_catalog.pg_roles where rolname=policy->>'migration_role'))
        loop
          execute format('revoke all on type %I.%I from %I cascade',schema_name,entry.typname,pg_catalog.pg_get_userbyid(acl_entry.grantee));
        end loop;
        execute format('revoke all on type %I.%I from public, %I',schema_name,entry.typname,policy->>'serving_role');
      end loop;
    end if;
    execute format('revoke all on %s %s from public, %I',sql_kind,qualified,policy->>'serving_role');
    select string_agg(value, ', ' order by ordinality) into grants from jsonb_array_elements_text(object->'serving') with ordinality;
    if grants is not null then execute format('grant %s on %s %s to %I',grants,sql_kind,qualified,policy->>'serving_role'); end if;
  end loop;
end
$cipher_rights$;
