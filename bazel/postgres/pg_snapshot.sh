#!/usr/bin/env bash
set -euo pipefail

if (($# != 7)); then
  echo "usage: pg_snapshot.sh LAUNCHER POSTGRES LOCALE_CTYPE CLOCK BUILDER TAR OUT
Start LAUNCHER's server with CLOCK's fixed time, run BUILDER with its socket directory, stop it, and write its cluster to OUT, the same bytes from the same inputs on machines with one GNU libc version." >&2
  exit 2
fi
launcher=$1 postgres=$2 locale=$3 clock=$PWD/$4 builder=$5 tar=$6 out=$7
libc=$(LC_ALL=C getconf GNU_LIBC_VERSION)
FIXED_CLOCK=$("$builder" clock)
export FIXED_CLOCK
work=$(mktemp -d /tmp/pg-snapshot.XXXXXXXX)
data=$work/pg-5432
log=$work/server.log
bin=$(dirname -- "$postgres")

trap '[[ ! -f $data/postmaster.pid ]] || "$bin/pg_ctl" -D "$data" -w -m immediate stop >&2 || true; rm -rf -- "$work"' EXIT
# postgres_snapshot's stepped_clock: the server and the builder share a file the clock adds to
# FIXED_CLOCK (fixed_clock.c), which only the builder writes.
if [[ ${PG_SNAPSHOT_STEPPED_CLOCK:-} == 1 ]]; then
  export FIXED_CLOCK_STEP=$work/clock-step
  printf '\0\0\0\0\0\0\0\0' >"$FIXED_CLOCK_STEP"
fi
fail() { echo "pg_snapshot.sh: $*" >&2; tail -n 40 -- "$log" >&2; exit 1; }

# Nothing here may write by the time of day or the machine's load: no background vacuum, no timed
# checkpoint or log record, no parallel index build, and no hint bit that waits for a later flush.
LD_PRELOAD=$clock RUNFILES_DIR=$PWD POSTGRES=$postgres LOCALE_CTYPE=$locale PORT=5432 TEST_TMPDIR=$work \
  bash "$launcher" -c listen_addresses= -c unix_socket_directories="$work" \
  -c autovacuum=off -c checkpoint_timeout=1d -c max_wal_size=16GB -c wal_level=minimal -c max_wal_senders=0 \
  -c max_parallel_maintenance_workers=0 -c max_parallel_workers_per_gather=0 -c synchronous_commit=on \
  >"$log" 2>&1 &
server=$!
end=$((SECONDS + 120))
until "$bin/pg_isready" -q -h "$work" -p 5432; do
  kill -0 "$server" 2>/dev/null || fail "the server ended before it answered"
  ((SECONDS < end)) || fail "the server did not answer in 120 seconds"
  sleep 0.05
done

collation=$("$bin/psql" -XAtq -h "$work" -U postgres -d postgres -v ON_ERROR_STOP=1 -c \
  "select concat_ws('|', datlocprovider, datcollate, pg_database_collation_actual_version(oid))
     from pg_database where datname = current_database()")
if [[ $collation != "c|en_US.utf8|${libc#glibc }" ]]; then
  printf 'pg_snapshot.sh: PostgreSQL collation %q does not have the version of this machine, %q\n' "$collation" "$libc" >&2
  exit 1
fi
printf 'PostgreSQL snapshot: %s; collation %s\n' "$libc" "$collation"

"$builder" "$work" || fail "$builder failed"
"$bin/pg_ctl" -D "$data" -w -m fast stop
if [[ ${PG_SNAPSHOT_CHECK_FILL:-} == 1 ]]; then
  # The fill's triggers store transaction IDs. Independent copies of the stopped base have
  # the same next ID, so the check can compare every byte, including the stored IDs.
  cp -a --reflink=auto -- "$data" "$work/fresh"
  key=$("$builder" dump-key)
  for side in checked fresh; do
    if [[ ${PG_SNAPSHOT_STEPPED_CLOCK:-} == 1 ]]; then
      printf '\0\0\0\0\0\0\0\0' >"$FIXED_CLOCK_STEP"
    fi
    # At this path pg_ctl can reuse the initial server's command line from postmaster.opts.
    LD_PRELOAD=$clock LOCPATH="$PWD/${locale%/C.utf8/LC_CTYPE}" TZ=UTC \
      "$bin/pg_ctl" -D "$data" -l "$log" -w restart || fail "start the $side copy"
    filled=$("$builder" fill-copy "$work") || fail "fill the $side copy"
    [[ $filled != *$'\n'* ]] || fail "the $side copy must report its filled templates on one line"
    read -r -a templates <<<"$filled"
    ((${#templates[@]} > 0)) || fail "the $side copy returned no filled templates"
    for template in "${templates[@]}"; do
      [[ $template =~ ^dispatch_snapshot_[0-9a-f]{16}$ ]] || fail "invalid filled template name"
      dump=$work/$side-$template.dump
      [[ ! -e $dump ]] || fail "duplicate filled template $template in the $side copy"
      "$bin/psql" -Xq -h "$work" -U postgres -d postgres -v ON_ERROR_STOP=1 \
        -c "alter database \"$template\" with allow_connections true" || fail "open the $side template to dump it"
      if [[ $side == fresh && $template == "${templates[0]}" ]]; then
        changed=$("$bin/psql" -XAtq -h "$work" -U postgres -d "$template" -v ON_ERROR_STOP=1 -c '
          with removed as (
            delete from public.meaning_vectors
              where (tableoid, ctid) in (
                select tableoid, ctid from public.meaning_vectors order by kind, id limit 1
              ) returning id
          ) select count(*) from removed') || fail "plant the pristine mirror fault"
        [[ $changed == 1 ]] || fail "pristine mirror fault removed $changed rows"
        echo "snapshot dump control: removed one row from the fresh pristine meaning_vectors"
      fi
      "$bin/pg_dump" --no-password --restrict-key="$key" -h "$work" -U postgres -d "$template" \
        >"$dump" || fail "dump the $side template"
      [[ -s $dump ]] || fail "empty dump of $template in the $side copy"
      "$bin/psql" -Xq -h "$work" -U postgres -d postgres -v ON_ERROR_STOP=1 \
        -c "alter database \"$template\" with allow_connections false" || fail "close the $side template"
    done
    "$bin/pg_ctl" -D "$data" -w -m fast stop
    if [[ $side == checked ]]; then
      checked_templates=$filled
      mv -- "$data" "$work/checked"
      mv -- "$work/fresh" "$data"
    fi
  done
  [[ $checked_templates == "$filled" ]] || fail "the checked and fresh copies hold different templates"
  for template in "${templates[@]}"; do
    cmp -- "$work/checked-$template.dump" "$work/fresh-$template.dump" || fail "the $template dumps differ"
    printf 'snapshot dump check: %s independently filled copies agree on all %s bytes\n' \
      "$template" "$(wc -c <"$work/checked-$template.dump")"
  done
  mv -- "$data" "$work/fresh"
  mv -- "$work/checked" "$data"
fi
# PostgreSQL leaves unset bytes between the records of its log. The stopped cluster needs no record.
LD_PRELOAD=$clock "$bin/pg_resetwal" -D "$data"
# pg_server.sh reads it before it starts a copy. The archive holds the file's mode.
(umask 077 && printf '%s\n' "$libc" >"$data/made-with-libc")

# Left out: the command line, with this directory's name; the statistics, with their timings; and the
# relation caches, with memory addresses. A server writes each again.
(cd "$data" && find . -mindepth 1 ! -name postmaster.opts ! -name pgstat.stat ! -name pg_internal.init -print0) |
  LC_ALL=C sort -z |
  "$tar" --zstd -cf "$out" --null --no-recursion -T - --format=ustar --mtime=@0 \
    --uid=0 --gid=0 --uname='' --gname='' -C "$data"
