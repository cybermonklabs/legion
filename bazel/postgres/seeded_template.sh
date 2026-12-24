#!/usr/bin/env bash
# The action of postgres_seeded_template (defs.bzl): a PostgreSQL 18 server of its own, listening
# only on a socket in a directory of its own, the writer's seeded database on it, and pg_dump of
# that database.
#
# usage: seeded_template.sh <bin/postgres> <locale C.utf8/LC_CTYPE or ""> <writer> <dump> <keys>
#          [<change base state> <migrations directory below the base's files/>]
#
# The writer is a store test binary: with DISPATCH_SEEDED_TEMPLATE_KEYS set, its TestMain migrates
# the database dispatch_seeded_template through the set, seeds it and writes the made keys there.
# With a change base whose state is not base, both outputs are empty: the change base names no set.
# The server's locales are the pinned ones pg_server.sh uses; an empty locale argument takes the
# host's en_US.utf8, for a run outside Bazel.
set -euo pipefail

if [ $# -ne 5 ] && [ $# -ne 7 ]; then
  echo "usage: seeded_template.sh <postgres> <locale ctype> <writer> <dump> <keys> [<state> <migrations>]" >&2
  exit 2
fi
postgres=$1 locale_ctype=$2 writer=$3 dump=$4 keys=$5 state=${6:-} migrations=${7:-}

set_dir=
if [ -n "$state" ]; then
  case $(cat -- "$state") in
    base) set_dir=$(cd "$(dirname -- "$state")" && pwd)/files/$migrations ;;
    none | unset)
      : >"$dump"
      : >"$keys"
      exit 0
      ;;
    *)
      echo "seeded_template.sh: the change base's state is $(cat -- "$state"), none of base, none and unset" >&2
      exit 1
      ;;
  esac
  if [ ! -d "$set_dir" ]; then
    echo "seeded_template.sh: the change base holds no directory $migrations below its files/" >&2
    exit 1
  fi
fi

bin=$(cd "$(dirname -- "$postgres")" && pwd)
for program in initdb postgres pg_isready pg_dump; do
  if [ ! -x "$bin/$program" ]; then
    echo "seeded_template.sh: the server's tree holds no $program beside $postgres" >&2
    exit 1
  fi
done
writer=$(cd "$(dirname -- "$writer")" && pwd)/$(basename -- "$writer")
dump=$(cd "$(dirname -- "$dump")" && pwd)/$(basename -- "$dump")
keys=$(cd "$(dirname -- "$keys")" && pwd)/$(basename -- "$keys")

export TZ=UTC
# A Unix socket's path holds at most 107 bytes, and an execroot's paths do not fit in that.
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
  echo "seeded_template.sh: $1; the server's log:" >&2
  tail -n 40 -- "$work/server.log" >&2 || true
  exit 1
}
trap stop EXIT

if [ -n "$locale_ctype" ]; then
  case $locale_ctype in
    */C.utf8/LC_CTYPE) LOCPATH=$(cd "$(dirname -- "$locale_ctype")/.." && pwd) ;;
    *) echo "seeded_template.sh: $locale_ctype does not name C.utf8/LC_CTYPE" >&2; exit 2 ;;
  esac
  export LOCPATH
  mkdir -- "$work/locale-bin"
  printf '%s\n' '#!/bin/sh' '[ "$#" -eq 1 ] && [ "$1" = "-a" ] || exit 2' \
    "printf '%s\\n' C C.utf8 en_US.utf8 POSIX" >"$work/locale-bin/locale"
  chmod 0555 "$work/locale-bin/locale"
  export PATH="$work/locale-bin:$PATH"
fi

if ! "$bin/initdb" -D "$work/data" -U postgres --auth-local=trust -c dynamic_shared_memory_type=mmap \
  -E UTF8 --locale=en_US.utf8 --no-sync --no-instructions >"$work/initdb.log" 2>&1; then
  cat -- "$work/initdb.log" >&2
  echo "seeded_template.sh: initdb failed; its output is above" >&2
  exit 1
fi
"$bin/postgres" -D "$work/data" -c listen_addresses= -c unix_socket_directories="$work" \
  -c fsync=off -c full_page_writes=off -c synchronous_commit=off \
  -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off >"$work/server.log" 2>&1 &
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
  DISPATCH_SEEDED_TEMPLATE_KEYS="$keys" DISPATCH_SEEDED_TEMPLATE_SET="$set_dir" "$writer" >"$work/writer.log" 2>&1; then
  tail -n 60 -- "$work/writer.log" >&2
  fail "the writer failed; the end of its output is above"
fi
"$bin/pg_dump" -Fc -Z0 --no-owner -h "$work" -U postgres -d dispatch_seeded_template -f "$dump" ||
  fail "pg_dump of the seeded template failed"
