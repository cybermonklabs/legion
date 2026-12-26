#!/usr/bin/env bash
# The action of dispatch_seeded_template (dispatch_seeded_template.bzl): a PostgreSQL 18 server of
# its own, started as bazel/postgres/pg_start.sh starts the tests' servers and listening only on a
# socket in a directory of its own under /tmp, since a Unix socket's path holds at most 107 bytes and
# an execroot's paths do not fit in that; the database the writer migrates and seeds on it; and
# pg_dump of that database.
#
# usage: dispatch_seeded_template.sh [--fixture=<name>] <pg_start.sh> <bin/postgres>
#          <locale C.utf8/LC_CTYPE> <writer> <dump> <keys> [<change base state>]
#
# The writer is Dispatch's store test binary. With DISPATCH_SEEDED_TEMPLATE_KEYS set, its TestMain
# migrates the database DISPATCH_SEEDED_TEMPLATE_DATABASE names through the set, seeds it and writes
# the set's digest, the made keys, database/login defaults and the role-isolation decision to the
# keys file. DISPATCH_SEEDED_TEMPLATE_BASE names the change base's state file, whose set the writer reads
# in place of its embedded one; where the state is not base, the writer makes no database and leaves
# the keys file empty, and the dump is empty too. DISPATCH_SEEDED_TEMPLATE_FIXTURE, which --fixture
# sets, names a fixture set of the writer's own, which it migrates in place of either set.
set -euo pipefail

fixture=
case ${1:-} in
  --fixture=*)
    fixture=${1#--fixture=}
    shift
    ;;
esac
if [ $# -ne 6 ] && [ $# -ne 7 ]; then
  echo "usage: dispatch_seeded_template.sh [--fixture=<name>] <pg_start.sh> <postgres> <locale ctype> <writer> <dump> <keys> [<state>]" >&2
  exit 2
fi
start=$1 postgres=$2 locale_ctype=$3 writer=$4 dump=$5 keys=$6 state=${7:-}
database=dispatch_seeded_template

case $locale_ctype in
  */C.utf8/LC_CTYPE) ;;
  *) echo "dispatch_seeded_template.sh: $locale_ctype does not name C.utf8/LC_CTYPE" >&2; exit 2 ;;
esac
# shellcheck source=bazel/postgres/pg_start.sh
source "$start"

bin=$(cd "$(dirname -- "$postgres")" && pwd)
for program in initdb postgres pg_isready pg_dump; do
  if [ ! -x "$bin/$program" ]; then
    echo "dispatch_seeded_template.sh: the server's tree holds no $program beside $postgres" >&2
    exit 1
  fi
done
locales=$(cd "$(dirname -- "$locale_ctype")/.." && pwd)
writer=$(cd "$(dirname -- "$writer")" && pwd)/$(basename -- "$writer")
dump=$(cd "$(dirname -- "$dump")" && pwd)/$(basename -- "$dump")
keys=$(cd "$(dirname -- "$keys")" && pwd)/$(basename -- "$keys")
if [ -n "$state" ]; then
  state=$(cd "$(dirname -- "$state")" && pwd)/$(basename -- "$state")
fi

work=$(mktemp -d /tmp/seeded-template.XXXXXX)
server=
stop() {
  if [ -n "$server" ] && kill -0 "$server" 2>/dev/null; then
    kill -INT "$server"
    wait "$server" || true
  fi
  rm -rf -- "$work"
}
fail() {
  echo "dispatch_seeded_template.sh: $1; the server's log:" >&2
  tail -n 40 -- "$work/server.log" >&2 || true
  exit 1
}
trap stop EXIT

pg_pin_locales_and_timezone dispatch_seeded_template.sh "$bin" "$locales" "$work/locale-bin"

if ! pg_initdb "$bin" "$work/data" >"$work/initdb.log" 2>&1; then
  cat -- "$work/initdb.log" >&2
  echo "dispatch_seeded_template.sh: initdb failed; its output is above" >&2
  exit 1
fi
pg_exec_server "$bin" "$work/data" "" "$work" >"$work/server.log" 2>&1 &
server=$!
for _ in $(seq 1 600); do
  if "$bin/pg_isready" -q -h "$work" -U postgres; then
    break
  fi
  kill -0 "$server" 2>/dev/null || fail "the server exited before it accepted connections"
  sleep 0.1
done
"$bin/pg_isready" -q -h "$work" -U postgres || fail "the server accepted no connection within a minute"

if ! DISPATCH_TEST_DATABASE_URL="postgres://postgres@/postgres?host=$work&sslmode=disable" \
  DISPATCH_SEEDED_TEMPLATE_DATABASE="$database" DISPATCH_SEEDED_TEMPLATE_KEYS="$keys" \
  DISPATCH_SEEDED_TEMPLATE_BASE="$state" DISPATCH_SEEDED_TEMPLATE_FIXTURE="$fixture" \
  "$writer" >"$work/writer.log" 2>&1; then
  tail -n 60 -- "$work/writer.log" >&2
  fail "the writer failed; the end of its output is above"
fi
if [ ! -s "$keys" ]; then
  : >"$dump"
  exit 0
fi
"$bin/pg_dump" -Fc -Z0 --no-owner -h "$work" -U postgres -d "$database" -f "$dump" ||
  fail "pg_dump of the seeded template failed"
