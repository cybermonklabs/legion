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
