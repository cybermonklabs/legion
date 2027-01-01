#!/usr/bin/env bash
set -euo pipefail

if (($# != 12)); then
  echo 'usage: pg_snapshot_fill_check.sh LAUNCHER POSTGRES LOCALE_CTYPE CLOCK BUILDER TAR ARCHIVE REFERENCE SOURCE DIGEST EXECUTION VERIFIED' >&2
  exit 2
fi
launcher=$1 postgres=$2 locale=$3 clock=$PWD/$4 builder=$5 tar=$6 archive=$7
reference=$8 source=$9 digest_file=${10} execution_file=${11} verified=${12}
bin=$(dirname -- "$postgres")
digest=$(cat -- "$digest_file")
actual=$(sha256sum -- "$archive")
if [[ ! $digest =~ ^[a-f0-9]{64}$ || ${actual%% *} != "$digest" ]]; then
  echo "pg_snapshot_fill_check.sh: archive digest differs from $digest_file" >&2
  exit 1
fi
printf 'Checking filled PostgreSQL archive sha256:%s\n' "$digest"
[[ -s $execution_file ]] || { echo 'pg_snapshot_fill_check.sh: no producer execution receipt' >&2; exit 1; }

work=$(mktemp -d /tmp/pg-snapshot-fill-check.XXXXXXXX)
declare -A launchers=()
set -m
stop() {
  local side pid
  for side in "${!launchers[@]}"; do
    pid=${launchers[$side]}
    if [[ ! -f $work/$side/pg-5432/postmaster.pid ]] ||
       ! "$bin/pg_ctl" -D "$work/$side/pg-5432" -w -m immediate stop >&2; then
      kill -TERM -- "-$pid" 2>/dev/null || true
    fi
    wait "$pid" 2>/dev/null || true
  done
  rm -rf -- "$work"
}
trap stop EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
fail() {
  printf 'pg_snapshot_fill_check.sh:%s: %s\n' "${BASH_LINENO[0]}" "$*" >&2
  exit 1
}

start() {
  local side=$1 image=$2 pid end
  shift 2
  local environment=()
  while (($#)) && [[ $1 == *=* ]]; do
    environment+=("$1")
    shift
  done
  mkdir -- "$work/$side"
  env "${environment[@]}" RUNFILES_DIR="$PWD" POSTGRES="$postgres" LOCALE_CTYPE="$locale" PORT=5432 \
    TEST_TMPDIR="$work/$side" PG_SNAPSHOT_ARCHIVE="$image" PG_SNAPSHOT_TAR="$tar" \
    bash "$launcher" -c listen_addresses= -c unix_socket_directories="$work/$side" "$@" \
    >"$work/$side.log" 2>&1 &
  pid=$! end=$((SECONDS + 120))
  launchers[$side]=$pid
  until "$bin/pg_isready" -q -h "$work/$side" -p 5432 -U postgres; do
    if ! kill -0 "$pid" 2>/dev/null || ((SECONDS >= end)); then
      cat -- "$work/$side.log" >&2
      fail "the $side server did not answer"
    fi
    sleep 0.05
  done
}

sql() {
  local side=$1 database=$2
  shift 2
  "$bin/psql" -XAtq -h "$work/$side" -U postgres -d "$database" -v ON_ERROR_STOP=1 "$@"
}

clock_env=("LD_PRELOAD=$clock" "FIXED_CLOCK=$("$builder" clock)")
if [[ ${PG_SNAPSHOT_STEPPED_CLOCK:-} == 1 ]]; then
  export FIXED_CLOCK_STEP="$work/clock-step"
  printf '\0\0\0\0\0\0\0\0' >"$FIXED_CLOCK_STEP"
fi
start restored "$archive"
start fresh "$reference" "${clock_env[@]}" \
  -c autovacuum=off -c checkpoint_timeout=1d -c max_wal_size=16GB -c wal_level=minimal -c max_wal_senders=0 \
  -c max_parallel_maintenance_workers=0 -c max_parallel_workers_per_gather=0 -c synchronous_commit=on
cp -- "$source" "$work/fresh/snapshot-fill-source"
filled=$("$builder" fill-copy "$work/fresh") || fail 'fresh fill failed'
[[ $filled != *$'\n'* ]] || fail 'fresh fill must return its templates on one line'
read -r -a templates <<<"$filled"
((${#templates[@]} == 2)) && [[ ${templates[0]} != "${templates[1]}" ]] || fail 'fresh fill must return two distinct templates'
for template in "${templates[@]}"; do
  [[ $template =~ ^dispatch_snapshot_[0-9a-f]{16}$ ]] || fail "invalid template name $template"
done
expected=$(printf '%s\n' "${templates[@]}" | LC_ALL=C sort)
key=$("$builder" dump-key)
fixture_digests=()
for side in restored fresh; do
  observed=$(sql "$side" postgres -c "select case when datallowconn or datconnlimit = -2 then 'unusable:' else '' end || datname
    from pg_database where starts_with(datname::text, 'dispatch_snapshot_') order by datname collate \"C\"")
  [[ $observed == "$expected" ]] || fail "$side snapshot template inventory differs from the fresh fill"
  sql "$side" postgres -c "select jsonb_build_array(d.datname, r.rolname, s.setconfig)
    from pg_db_role_setting s left join pg_database d on d.oid = s.setdatabase
    left join pg_roles r on r.oid = s.setrole" | LC_ALL=C sort >"$work/$side.settings"
  for template in "${templates[@]}"; do
    sql "$side" postgres -c "alter database \"$template\" with allow_connections true"
    projects=$(sql "$side" "$template" -c 'select count(*) from public.projects')
    [[ $projects =~ ^[1-9][0-9]*$ ]] || fail "empty project table for $side template $template"
    dump=$work/$side-$template.dump
    "$bin/pg_dump" --create --no-password --restrict-key="$key" -h "$work/$side" -U postgres -d "$template" >"$dump"
    [[ -s $dump ]] || fail "empty dump for $side template $template"
    sql "$side" "$template" -c "select pg_get_indexdef(i.indexrelid), i.indisready, i.indisvalid, i.indislive
      from pg_index i join pg_class c on c.oid = i.indrelid join pg_namespace n on n.oid = c.relnamespace
      where n.nspname in ('public', 'corpus', 'search_corpus') order by 1, 2, 3" >"$work/$side-$template.indexes"
    [[ -s $work/$side-$template.indexes ]] || fail "empty index inventory for $side template $template"
    sql "$side" "$template" -c "select n.nspname, c.relname, pg_relation_size(c.oid), pg_relation_size(c.oid, 'vm')
      from pg_class c join pg_namespace n on n.oid = c.relnamespace
      where n.nspname in ('public', 'corpus', 'search_corpus') and c.relkind in ('r', 'm', 'i')
      order by 1, 2" >"$work/$side-$template.relations"
    [[ -s $work/$side-$template.relations ]] || fail "empty relation inventory for $side template $template"
    # Read the map itself. Updating a row can clear a bit without changing a fork's size or
    # pg_class.relallvisible before the next maintenance run.
    sql "$side" "$template" -c "begin;
      create schema snapshot_visibility_check;
      create extension pg_visibility with schema snapshot_visibility_check;
      select n.nspname, c.relname, v.blkno, v.all_visible, v.all_frozen
      from pg_class c join pg_namespace n on n.oid = c.relnamespace
      cross join lateral snapshot_visibility_check.pg_visibility_map(c.oid) v
      where n.nspname in ('public', 'corpus', 'search_corpus') and c.relkind in ('r', 'm')
        and (v.all_visible or v.all_frozen)
      order by 1, 2, 3;
      rollback" >"$work/$side-$template.visibility"
    if [[ $side == fresh ]]; then
      [[ -s $work/$side-$template.visibility ]] || fail "empty visibility maps for fresh template $template"
      fixture_digest=$("$builder" fixture-digest "$work/$side" "$template") || fail "cannot digest fresh template $template"
      [[ $fixture_digest =~ ^[a-f0-9]{64}$ ]] || fail "invalid fresh fixture digest for $template"
      fixture_digests+=("$fixture_digest")
    fi
    sql "$side" postgres -c "alter database \"$template\" with allow_connections false"
  done
done
for template in "${templates[@]}"; do
  cmp -- "$work/restored-$template.dump" "$work/fresh-$template.dump" || fail "restored template $template differs from the fresh fill"
  cmp -- "$work/restored-$template.indexes" "$work/fresh-$template.indexes" || fail "restored template $template has different index definitions or readiness"
  cmp -- "$work/restored-$template.relations" "$work/fresh-$template.relations" || fail "restored template $template has different main or visibility-map fork sizes"
  cmp -- "$work/restored-$template.visibility" "$work/fresh-$template.visibility" || fail "restored template $template has different visibility maps"
  printf 'Restored template %s and fresh fill agree on all %s dump bytes\n' "$template" "$(wc -c <"$work/restored-$template.dump")"
done
cmp -- "$work/restored.settings" "$work/fresh.settings" || fail 'restored databases have different role or database settings'
"$builder" compare "$work/restored" "$work/fresh" || fail 'restored and fresh planner or database state differ'
mkdir -p -- "$verified"
cp --reflink=auto -- "$archive" "$verified/$digest.tar.zst"
printf '%s\n' "$digest" >"$verified/archive.sha256"
printf '%s\n' "${fixture_digests[@]}" >"$verified/fixture.sha256"
printf 'Verified PostgreSQL archive sha256:%s\n' "$digest"
