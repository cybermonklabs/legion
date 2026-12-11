-- packages/envoy/internal/cipher/store/testdata/audit_partition_by_month.sql
--
-- The future conversion of the broker's audit table to monthly range partitions of at, with
-- primary key (at, id). It is a test fixture, not a migration: no migration applies it, no broker
-- code runs it, and this release partitions no production table. store/audit_partition_test.go,
-- store/audit_keep_test.go and store/audit_backfill_partition_test.go apply it to databases of
-- their own (store/auditpartitiontest), as the runtime harness does:
--
--   psql -X -v ON_ERROR_STOP=1 [-v history_before=YYYY-MM-01] -f audit_partition_by_month.sql
--
-- in a session whose search_path names the broker's schema. The exit status is the verdict, and
-- nothing reads what psql prints. The file builds the standalone id index, defines four
-- functions and then converts the table in one call of partition_audit_by_month, one
-- transaction, so a refusal leaves the table, its rows and its sequence as they were, and the
-- file can be applied again:
--
--   partition_audit_by_month(history_before date default null) converts audit;
--   create_audit_month_partition(month_start date) returns regclass adds a later month;
--   copy_audit_privileges(source regclass, target regclass) gives a new table source's owner
--   and privileges;
--   protect_audit_relation(target regclass) installs one relation's statement-level refusal.
--
-- No row is copied, updated or deleted, and no table or partition is dropped, detached or
-- truncated. The existing table keeps its tuples by becoming the historical partition,
-- audit_history: a rename and an attach rewrite nothing. What the conversion removes holds no
-- row: the id-only primary key constraint, which PostgreSQL will not attach beneath a parent
-- keyed (at, id); a non-unique (at, id) index, which the composite key makes a duplicate; and the
-- bound CHECK it adds to history, once the attach has made the partition bound hold it. The
-- obsolete key goes only after the unique (at, id) index that replaces it is built and valid.
--
-- Month bounds are UTC month starts whatever the session's TimeZone: create_audit_month_partition
-- and partition_audit_by_month set TimeZone to UTC for their own run, and each bound is computed
-- AT TIME ZONE 'UTC'. History holds every row
-- before its bound. With no history_before the bound is the first UTC month start after both now
-- and the latest retained row, so rows of the current month stay in history rather than in a
-- current-month partition that would overlap them. A history_before must be a month's first day
-- later than every retained row, or the conversion refuses. Month partitions follow the bound
-- through at least the three months after the current one, and a default partition takes every
-- later date.
--
-- Append-only protection reaches every partition. refuse_audit_change() (migration 0054) refuses
-- an UPDATE, DELETE or TRUNCATE with SQLSTATE 23514. A statement-level trigger on a partitioned
-- parent fires only for statements that name the parent, so the parent, history (whose 0054
-- trigger stays), each month and the default each carry a statement-level trigger: that is what
-- refuses a TRUNCATE and a statement matching no row, which no row trigger sees. A row-level
-- trigger on the parent is cloned onto every partition, including one created later by any
-- means. create_audit_month_partition creates a later month and its statement trigger in one
-- transaction, and refuses that transaction, unchanged, when the default partition already
-- holds rows of the month, rather than moving them.
--
-- The id sequence stays the same object, with its last_value and is_called, and the parent's id
-- default is the same nextval of it. Its OWNED BY moves from the historical table to the parent's
-- id. Columns, defaults, NOT NULL and CHECK constraints, storage, comments and every secondary
-- index are copied from the table as it stands (LIKE ... INCLUDING ALL), so an expansion's
-- columns and indexes carry over without this file naming them.
--
-- A table takes its creator as owner and its creator's default privileges at the time of its
-- creation (ALTER DEFAULT PRIVILEGES), which may grant roles the source table never granted and
-- leave out what it did. So each table this file creates, the parent, each month and the default,
-- is given the source's owner and exactly the source's table privileges in the transaction that
-- creates it (copy_audit_privileges): history's for the parent, the parent's for a partition.

\set ON_ERROR_STOP on

-- The standalone id lookup. Today's id primary key is also the grant-log reader's id path; the
-- partitioned key (at, id) is not, so this index keeps it. CREATE INDEX CONCURRENTLY runs in no
-- transaction or function, so it stands here, before the conversion, which refuses to start
-- unless the index is valid: a build that failed leaves an invalid index, which the operator
-- drops before applying this file again, as the conversion's refusal says.
create index concurrently if not exists audit_id_lookup on audit (id);

-- protect_audit_relation installs the statement-level refusal on one relation of the partitioned
-- audit table: the parent, a month or the default partition.
create or replace function protect_audit_relation(target regclass) returns void
language plpgsql as $$
begin
  execute format('create trigger audit_append_only before update or delete or truncate on %s for each statement execute function refuse_audit_change()', target);
end
$$;

-- copy_audit_privileges gives target, a table just created, the owner of source and exactly the
-- table and row-type privileges of source. Every privilege target or its row type holds, from its
-- creator's default privileges, its owner's implicit ones or a type's built-in PUBLIC USAGE, is
-- revoked from every grantee, the owner included, and each of source's is granted again. A
-- privilege granted by a role other than its owner, through a grant option, could not be granted
-- again as it was, so such a source is refused.
create or replace function copy_audit_privileges(source regclass, target regclass) returns void
language plpgsql as $$
declare
  source_owner regrole;
  grantee_name text;
  entry record;
begin
  select relowner::regrole into source_owner from pg_class where oid = source;
  if exists (select from pg_class c cross join lateral aclexplode(c.relacl) a
             where c.oid = source and a.grantor <> c.relowner)
     or exists (select from pg_class c join pg_type t on t.oid = c.reltype
                cross join lateral aclexplode(t.typacl) a
                where c.oid = source and a.grantor <> t.typowner) then
    raise exception '% holds a privilege granted by a role other than its owner, which % cannot be given as it was', source, target
      using errcode = 'feature_not_supported';
  end if;
  if (select relowner from pg_class where oid = target) <> source_owner then
    execute format('alter table %s owner to %s', target, source_owner);
  end if;
  for grantee_name in
    select distinct case when a.grantee = 0 then 'public' else a.grantee::regrole::text end
    from pg_class c cross join lateral aclexplode(coalesce(c.relacl, acldefault('r', c.relowner))) a
    where c.oid = target
  loop
    execute format('revoke all on %s from %s cascade', target, grantee_name);
  end loop;
  for entry in
    select a.privilege_type, a.is_grantable, case when a.grantee = 0 then 'public' else a.grantee::regrole::text end as grantee
    from pg_class c cross join lateral aclexplode(coalesce(c.relacl, acldefault('r', c.relowner))) a
    where c.oid = source
  loop
    execute format('grant %s on %s to %s%s', entry.privilege_type, target, entry.grantee,
      case when entry.is_grantable then ' with grant option' else '' end);
  end loop;
  for grantee_name in
    select distinct case when a.grantee = 0 then 'public' else a.grantee::regrole::text end
    from pg_class c join pg_type t on t.oid = c.reltype
    cross join lateral aclexplode(coalesce(t.typacl, acldefault('T', t.typowner))) a
    where c.oid = target
  loop
    execute format('revoke all on type %s from %s cascade',
      (select reltype::regtype from pg_class where oid = target), grantee_name);
  end loop;
  for entry in
    select a.privilege_type, a.is_grantable, case when a.grantee = 0 then 'public' else a.grantee::regrole::text end as grantee
    from pg_class c join pg_type t on t.oid = c.reltype
    cross join lateral aclexplode(coalesce(t.typacl, acldefault('T', t.typowner))) a
    where c.oid = source
  loop
    execute format('grant %s on type %s to %s%s', entry.privilege_type,
      (select reltype::regtype from pg_class where oid = target), entry.grantee,
      case when entry.is_grantable then ' with grant option' else '' end);
  end loop;
end
$$;

-- create_audit_month_partition creates the partition of the UTC month that starts on
-- month_start, with the parent's owner and privileges and its own statement-level refusal, in the
-- caller's transaction, and answers it. It refuses, changing nothing, when month_start is no
-- month's first day, when audit is not partitioned, and when the default partition holds a row of
-- that month: PostgreSQL would refuse the create too, and the rows stay where they are. Writers
-- wait from its first lock to the commit, so the default's rows cannot change between its check
-- and the create.
create or replace function create_audit_month_partition(month_start date) returns regclass
language plpgsql set timezone = 'UTC' as $$
declare
  parent regclass := 'audit'::regclass;
  schema_name name;
  partition_name name;
  first_instant timestamptz;
  end_instant timestamptz;
  default_partition oid;
  default_holds_month boolean;
  created regclass;
begin
  if month_start is null or month_start <> date_trunc('month', month_start::timestamp)::date then
    raise exception 'a month partition starts on the first day of a month, not %', month_start
      using errcode = 'invalid_parameter_value';
  end if;
  if (select relkind from pg_class where oid = parent) <> 'p' then
    raise exception 'audit is not partitioned: partition_audit_by_month converts it first'
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  lock table audit in share row exclusive mode;
  select n.nspname into schema_name
    from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.oid = parent;
  first_instant := month_start::timestamp at time zone 'UTC';
  end_instant := (month_start + interval '1 month') at time zone 'UTC';
  select partdefid into default_partition from pg_partitioned_table where partrelid = parent;
  if default_partition <> 0 then
    execute format('select exists (select from %s where at >= $1 and at < $2)', default_partition::regclass)
      into default_holds_month using first_instant, end_instant;
    if default_holds_month then
      raise exception 'the default partition % holds audit rows of %: no partition is created, and no row is moved',
        default_partition::regclass, to_char(month_start, 'YYYY-MM')
        using errcode = 'check_violation';
    end if;
  end if;
  partition_name := 'audit_y' || to_char(month_start, 'YYYY') || 'm' || to_char(month_start, 'MM');
  execute format('create table %I.%I partition of %s for values from (%L) to (%L)',
    schema_name, partition_name, parent, first_instant, end_instant);
  created := format('%I.%I', schema_name, partition_name)::regclass;
  perform copy_audit_privileges(parent, created);
  perform protect_audit_relation(created);
  return created;
end
$$;

-- partition_audit_by_month converts audit, in one transaction. Writers wait from its first lock;
-- readers wait from the swap of the id key onward. lock_timeout bounds each lock wait, so a
-- conversion behind a long transaction refuses rather than queueing every reader behind it.
create or replace function partition_audit_by_month(history_before date default null) returns void
language plpgsql set timezone = 'UTC' set lock_timeout = '5s' as $$
declare
  original regclass := 'audit'::regclass;
  schema_name name;
  at_column int2;
  id_column int2;
  id_sequence regclass;
  retained_until timestamptz;
  bound timestamptz;
  old_key name;
  duplicate regclass;
  month_start date;
  months_end date;
begin
  lock table audit in share row exclusive mode;
  if (select relkind from pg_class where oid = original) <> 'r' then
    raise exception 'audit is already partitioned' using errcode = 'object_not_in_prerequisite_state';
  end if;
  select n.nspname into schema_name
    from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.oid = original;
  select attnum into at_column from pg_attribute where attrelid = original and attname = 'at' and not attisdropped;
  select attnum into id_column from pg_attribute where attrelid = original and attname = 'id' and not attisdropped;

  -- What a LIKE copy would not carry to the parent is refused rather than left behind: an
  -- identity column (whose copy takes a new sequence), a trigger other than the append-only
  -- refusal, a column privilege and row security.
  if exists (select from pg_attribute where attrelid = original and attnum = id_column and attidentity <> '') then
    raise exception 'audit.id is an identity column, whose copy would take a sequence of its own'
      using errcode = 'feature_not_supported';
  end if;
  if exists (select from pg_trigger where tgrelid = original and not tgisinternal
             and tgfoid <> 'refuse_audit_change()'::regprocedure) then
    raise exception 'audit has a trigger the conversion would not carry to its partitions'
      using errcode = 'feature_not_supported';
  end if;
  if exists (select from pg_attribute where attrelid = original and attnum > 0 and attacl is not null)
     or (select relrowsecurity from pg_class where oid = original)
     or exists (select from pg_policy where polrelid = original) then
    raise exception 'audit has column privileges or row security, which the conversion does not copy'
      using errcode = 'feature_not_supported';
  end if;
  id_sequence := pg_get_serial_sequence(original::text, 'id')::regclass;
  if id_sequence is null then
    raise exception 'audit.id takes its values from no sequence that audit owns'
      using errcode = 'object_not_in_prerequisite_state';
  end if;
  if not exists (
    select from pg_index i join pg_class ic on ic.oid = i.indexrelid join pg_am am on am.oid = ic.relam
    where i.indrelid = original and not i.indisunique and i.indisvalid and i.indisready
      and i.indnatts = 1 and i.indkey[0] = id_column and i.indpred is null and i.indexprs is null
      and am.amname = 'btree' and pg_get_indexdef(i.indexrelid, 1, true) = 'id'
  ) then
    raise exception 'audit has no valid standalone index on id: drop an invalid audit_id_lookup and apply this file again'
      using errcode = 'object_not_in_prerequisite_state';
  end if;

  -- The history bound, read while writers wait, so no row can pass it before the commit.
  select max(at) into retained_until from audit;
  if history_before is null then
    bound := (date_trunc('month', greatest(now(), retained_until) at time zone 'UTC') + interval '1 month')
      at time zone 'UTC';
  else
    if history_before <> date_trunc('month', history_before::timestamp)::date then
      raise exception 'history_before must be the first day of a month, not %', history_before
        using errcode = 'invalid_parameter_value';
    end if;
    bound := history_before::timestamp at time zone 'UTC';
    if retained_until >= bound then
      raise exception 'audit holds a row at %, which is not before the history bound %: history_before must be later than every retained row',
        retained_until, bound
        using errcode = 'check_violation';
    end if;
  end if;

  -- The composite key, built and valid while the id primary key still stands.
  execute format('create unique index audit_history_pkey on %I.audit (at, id)', schema_name);
  if not exists (select from pg_index
                 where indexrelid = format('%I.audit_history_pkey', schema_name)::regclass
                   and indisunique and indisvalid and indisready) then
    raise exception 'the unique (at, id) index of audit is not valid' using errcode = 'object_not_in_prerequisite_state';
  end if;

  -- From here readers wait too.
  lock table audit in access exclusive mode;
  select conname into old_key from pg_constraint
    where conrelid = original and contype = 'p' and conkey = array[id_column];
  if old_key is null then
    raise exception 'audit''s primary key is not id alone' using errcode = 'object_not_in_prerequisite_state';
  end if;
  execute format('alter table %I.audit drop constraint %I, add constraint audit_history_pkey primary key using index audit_history_pkey',
    schema_name, old_key);
  for duplicate in
    select i.indexrelid::regclass
    from pg_index i join pg_class ic on ic.oid = i.indexrelid join pg_am am on am.oid = ic.relam
    where i.indrelid = original and not i.indisunique and i.indnatts = 2
      and i.indkey[0] = at_column and i.indkey[1] = id_column and i.indpred is null and i.indexprs is null
      and am.amname = 'btree' and pg_get_indexdef(i.indexrelid, 1, true) = 'at'
      and pg_get_indexdef(i.indexrelid, 2, true) = 'id'
  loop
    execute format('drop index %s', duplicate);
  end loop;

  -- The parent: the same columns, defaults, constraints and indexes, the primary key (at, id)
  -- among them. It is made before history's bound is checked, so the bound is not copied to it.
  -- It takes history's owner, which the sequence's OWNED BY needs, and history's privileges.
  execute format('alter table %I.audit rename to audit_history', schema_name);
  execute format('create table %1$I.audit (like %1$I.audit_history including all) partition by range (at)', schema_name);
  perform copy_audit_privileges(original, format('%I.audit', schema_name)::regclass);
  execute format('alter sequence %s owned by %I.audit.id', id_sequence, schema_name);

  -- History's bound, validated by a CHECK so the attach need not scan again, then dropped: the
  -- partition bound holds it from the attach on.
  execute format('alter table %I.audit_history add constraint audit_history_bound check (at < %L)', schema_name, bound);
  execute format('alter table %1$I.audit attach partition %1$I.audit_history for values from (minvalue) to (%2$L)',
    schema_name, bound);
  execute format('alter table %I.audit_history drop constraint audit_history_bound', schema_name);

  perform protect_audit_relation(format('%I.audit', schema_name)::regclass);
  execute format('create trigger audit_append_only_rows before update or delete on %I.audit for each row execute function refuse_audit_change()',
    schema_name);

  month_start := (bound at time zone 'UTC')::date;
  months_end := (greatest(month_start, (date_trunc('month', now() at time zone 'UTC') + interval '1 month')::date)
    + interval '3 months')::date;
  while month_start < months_end loop
    perform create_audit_month_partition(month_start);
    month_start := (month_start + interval '1 month')::date;
  end loop;
  execute format('create table %1$I.audit_default partition of %1$I.audit default', schema_name);
  perform copy_audit_privileges(format('%I.audit', schema_name)::regclass, format('%I.audit_default', schema_name)::regclass);
  perform protect_audit_relation(format('%I.audit_default', schema_name)::regclass);
end
$$;

-- Each function resolves names under a search_path of its own, as 0054's refuse_audit_change
-- does and for the reason 0047 gives.
do $$
begin
  execute format('alter function %I.protect_audit_relation(regclass) set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
  execute format('alter function %I.copy_audit_privileges(regclass, regclass) set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
  execute format('alter function %I.create_audit_month_partition(date) set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
  execute format('alter function %I.partition_audit_by_month(date) set search_path = pg_catalog, %I, pg_temp', current_schema(), current_schema());
end
$$;

\if :{?history_before}
select partition_audit_by_month(:'history_before');
\else
select partition_audit_by_month();
\endif
