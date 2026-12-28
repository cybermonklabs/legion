#!/usr/bin/env bash
set -euo pipefail

if (($# < 8)); then
  echo "usage: pg_filled_snapshot.sh LAUNCHER POSTGRES LOCALE_CTYPE BASE TAR BUILDER RUNFILES_PACKAGE OUT [BUILDER_ARG...]
Start LAUNCHER's server from the cluster archive BASE, run the Go test binary BUILDER with BUILDER_ARGs
in RUNFILES_PACKAGE of its runfiles against that server, stop it, and write its cluster to OUT." >&2
  exit 2
fi
launcher=$1 postgres=$2 locale=$3 base=$4 tar=$5 builder=$PWD/$6 package=$7 out=$8
shift 8
work=$(mktemp -d /tmp/pg-filled.XXXXXXXX)
data=$work/pg-5432
log=$work/server.log
bin=$(dirname -- "$postgres")

trap '[[ ! -f $data/postmaster.pid ]] || "$bin/pg_ctl" -D "$data" -w -m immediate stop >&2 || true; rm -rf -- "$work"' EXIT
fail() { echo "pg_filled_snapshot.sh: $*" >&2; tail -n 40 -- "$log" >&2; exit 1; }

# The server a test's service starts from BASE (pg_server.sh), with that service's settings, so the
# fill runs as it runs in a test today; on a socket alone, since the action has no network.
RUNFILES_DIR=$PWD POSTGRES=$postgres LOCALE_CTYPE=$locale PORT=5432 TEST_TMPDIR=$work \
  PG_SNAPSHOT_ARCHIVE=$base PG_SNAPSHOT_TAR=$tar \
  bash "$launcher" -c listen_addresses= -c unix_socket_directories="$work" >"$log" 2>&1 &
server=$!
end=$((SECONDS + 120))
until "$bin/pg_isready" -q -h "$work" -p 5432; do
  kill -0 "$server" 2>/dev/null || fail "the server ended before it answered"
  ((SECONDS < end)) || fail "the server did not answer in 120 seconds"
  sleep 0.05
done
snapshots() {
  "$bin/psql" -XAtq -h "$work" -p 5432 -U postgres -d postgres -v ON_ERROR_STOP=1 -c \
    "select count(*) from pg_database where datname like 'dispatch\_snapshot\_%'"
}
before=$(snapshots)

# A Go test binary runs in its package's directory of its runfiles, as Bazel runs a test: the fill
# reads its testdata and the migrations by paths relative to it.
began=$SECONDS
if ! (
  cd "$builder.runfiles/$package"
  TMPDIR=$work HOME=$work RUNFILES_DIR=$builder.runfiles TEST_SRCDIR=$builder.runfiles \
    DISPATCH_TEST_DATABASE_URL="postgres://postgres@/postgres?host=$work&port=5432&sslmode=disable" \
    DISPATCH_TEST_BAZEL_TEMPLATE=1 \
    "$builder" "$@"
) >"$work/builder.log" 2>&1; then
  tail -n 200 -- "$work/builder.log" >&2
  fail "$builder failed"
fi
made=$(snapshots)
if ((made <= before)); then
  tail -n 200 -- "$work/builder.log" >&2
  fail "$builder ended and made no dispatch_snapshot_ template (the server held $before before it and $made after)"
fi
printf 'pg_filled_snapshot.sh: %s made %d template(s) in %d s\n' "${builder##*/}" $((made - before)) $((SECONDS - began))

"$bin/pg_ctl" -D "$data" -w -m fast stop
# The stopped cluster needs no record of its log, and pg_resetwal leaves one segment of it.
"$bin/pg_resetwal" -D "$data"

# Left out, as postgres_snapshot leaves them out (pg_snapshot.sh): the command line, with this
# directory's name; the statistics; and the relation caches. A server writes each again.
(cd "$data" && find . -mindepth 1 ! -name postmaster.opts ! -name pgstat.stat ! -name pg_internal.init -print0) |
  LC_ALL=C sort -z |
  "$tar" --zstd -cf "$out" --null --no-recursion -T - --format=ustar --mtime=@0 \
    --uid=0 --gid=0 --uname='' --gname='' -C "$data"
