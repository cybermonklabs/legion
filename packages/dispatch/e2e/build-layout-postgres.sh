#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C.UTF-8 TZ=UTC

pgbin=${1%/*}
dispatch=$(realpath "$2")
web_dist=$(realpath "$3")
output=$4
scratch=$(mktemp -d "${TMPDIR:-/tmp}/layout-pg.XXXXXX")
data="$scratch/pgdata"
cleanup() {
  if "$pgbin/pg_ctl" -D "$data" status >/dev/null 2>&1; then
    "$pgbin/pg_ctl" -D "$data" -m fast -w stop >&2
  fi
  rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

"$pgbin/initdb" -D "$data" -U postgres --auth=trust --no-sync -E UTF8 --locale=C.UTF-8
if ! "$pgbin/pg_ctl" -D "$data" -l "$scratch/postgres.log" -w start \
  -o "-h '' -k '$scratch' -c timezone=UTC -c shared_preload_libraries=pg_textsearch \
      -c fsync=off -c synchronous_commit=off -c jit=off -c autovacuum=off -c max_parallel_workers_per_gather=0"; then
  cat "$scratch/postgres.log" >&2
  exit 1
fi
psql=(env -i "$pgbin/psql" -X -h "$scratch" -U postgres -v ON_ERROR_STOP=1)
"${psql[@]}" -d postgres -c 'create database dispatch_e2e'
"${psql[@]}" -d dispatch_e2e -c 'create extension vector'
env -i DATABASE_URL="postgresql://postgres@/dispatch_e2e?host=$scratch&sslmode=disable" \
  DISPATCH_AGENT_TOKEN=e2e-token DISPATCH_IDENTITY=header:X-Dispatch-User \
  DISPATCH_IDENTITY_HEADER_TRUSTED=1 DISPATCH_NATS_DISABLED=1 DISPATCH_WEB_DIST="$web_dist" \
  HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent XDG_DATA_HOME=/nonexistent "$dispatch" migrate
"${psql[@]}" -d dispatch_e2e --single-transaction --file=- <<'SQL'
create temporary table fixture_migration_times on commit drop as
select applied_at,
       (select to_timestamp(max(version)::text, 'YYYYMMDDHH24MISS') from public.schema_migrations)
         + row_number() over (order by applied_at) * interval '1 millisecond' as fixture_at
from public.schema_migrations group by applied_at;

update public.graph_nodes n set made_at = m.fixture_at
from fixture_migration_times m where n.made_at = m.applied_at;
update public.graph_tuples t set at = m.fixture_at
from fixture_migration_times m where t.at = m.applied_at;
update public.embeddings_rate_limit r set last_refill_at = m.fixture_at
from fixture_migration_times m where r.last_refill_at = m.applied_at;
update public.search_items_fill f set completed_at = m.fixture_at
from fixture_migration_times m where f.completed_at = m.applied_at;
update public.search_items_bm25_terms_fill f set completed_at = m.fixture_at
from fixture_migration_times m where f.completed_at = m.applied_at;
update public.meaning_vectors_fill f set progress_at = m.fixture_at + interval '1 microsecond'
from fixture_migration_times m join public.schema_migrations s using (applied_at)
where s.version = 20261221001222;
update public.schema_migrations s set applied_at = m.fixture_at
from fixture_migration_times m where s.applied_at = m.applied_at;

select max(fixture_at) + interval '1 second' as release_at from fixture_migration_times \gset
update public.release_pass_receipts set completed_at = :'release_at';
update public.dashboard_builds set first_started_at = :'release_at', last_started_at = :'release_at';
update public.dashboard_assets set created_at = :'release_at';

update public.issue_resolved_fill set migration_xid = '0';
update public.priority_members_fill set migration_xid = '0';
update public.priority_members_fields_fill set migration_xid = '0';
update public.priority_members_order_fill set migration_xid = '0';

set local dispatch_fixture.release_at = :'release_at';
do $guard$
declare
  release_at constant timestamptz := current_setting('dispatch_fixture.release_at')::timestamptz;
  col record;
  scan_sql text;
  has_residual boolean;
begin
  for col in
    select c.relname, a.attname, t.base_type
    from pg_catalog.pg_attribute a
    join pg_catalog.pg_class c on c.oid = a.attrelid
    join pg_catalog.pg_namespace n on n.oid = c.relnamespace
    cross join lateral (select pg_catalog.pg_basetype(a.atttypid::regtype) as base_type) t
    where n.nspname = 'public' and c.relkind = 'r'
      and a.attnum > 0 and not a.attisdropped and a.attgenerated <> 'v'
      and t.base_type in ('timestamp'::regtype, 'timestamptz'::regtype, 'xid8'::regtype)
    order by c.relname, a.attnum
  loop
    scan_sql := format('select exists (select from only public.%I where %I > $1)', col.relname, col.attname);
    if col.base_type = 'xid8'::regtype then
      execute scan_sql into has_residual using '0'::xid8;
    else
      execute scan_sql into has_residual using release_at;
    end if;
    if has_residual then
      raise exception 'layout fixture has an unnormalized value in %', format('public.%I.%I', col.relname, col.attname);
    end if;
  end loop;
  if not found then
    raise exception 'layout fixture normalization found no timestamp or xid8 columns in public tables';
  end if;
end;
$guard$;
SQL
env -i "$pgbin/pg_dump" -h "$scratch" -U postgres -d dispatch_e2e \
  --format=plain --create --no-statistics --restrict-key=DispatchLayoutFixture --file="$output"
"$pgbin/pg_ctl" -D "$data" -m fast -w stop
