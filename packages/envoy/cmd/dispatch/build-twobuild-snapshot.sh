#!/usr/bin/env bash
set -euo pipefail

if (($# < 7 || $# > 8)); then
  echo 'usage: build-twobuild-snapshot.sh SOCKET ARCHIVE INNER PREVIOUS PLAIN STAMPED COMMIT [EXPECTED]' >&2
  exit 2
fi

socket=$1 archive=$PWD/$2 inner=$PWD/$3 previous=$PWD/$4 plain=$PWD/$5 stamped=$PWD/$6 commit=$7 expected=${8:-}
postgres=$RUNFILES_DIR/$POSTGRES
pgbin=$(dirname -- "$postgres")
dump=$socket/dump
fixture_runfiles=$socket/twobuild-runfiles
mkdir -p -- "$dump" "$fixture_runfiles"
ln -s -- "$inner.runfiles/_main" "$fixture_runfiles/_main"
ln -s -- "$plain" "$fixture_runfiles/plain-dispatch"
ln -s -- "$stamped" "$fixture_runfiles/stamped-dispatch"

(
  export PATH="$pgbin:$PATH"
  export RUNFILES_DIR=$fixture_runfiles TEST_SRCDIR=$fixture_runfiles TEST_WORKSPACE=_main TEST_TMPDIR=$socket
  export GO_TEST_RUN_FROM_BAZEL=1 GO_TEST_WRAP=0 GO_TEST_WRAP_TESTV=1
  export DISPATCH_TEST_DATABASE_URL="postgres://postgres@127.0.0.1:5432/postgres?host=$socket&sslmode=disable"
  export DISPATCH_TEST_LAZY_TEMPLATES=1 DISPATCH_PREVIOUS_BUILD=$previous DISPATCH_CURRENT_COMMIT=$commit
  export DISPATCH_TEST_TWOBUILD_DUMP=$dump/database.sql
  if [[ -n $expected ]]; then
    export DISPATCH_TEST_TWOBUILD_SNAPSHOT=1
  fi
  printf -v ENVOY_TEST_BINARIES '{"command":"envoy-dispatch","binaries":[{"flags":["-tags","testhooks"],"path":"plain-dispatch"},{"flags":["-tags","testhooks","-ldflags","-X main.buildCommit=%s"],"path":"stamped-dispatch"}]}' "$commit"
  export ENVOY_TEST_BINARIES
  cd "$fixture_runfiles/_main"
  "$inner" '-test.run=^TestAnEventOneBuildSentAndDidNotMarkIsStoredOnceAfterTheOtherTakesTheHold$' -test.timeout=120s -test.v
)

if [[ ! -s $dump/database.sql ]]; then
  echo 'the two-build test did not dump its template clone' >&2
  exit 1
fi
"$pgbin/pg_dumpall" -h "$socket" -U postgres --globals-only --restrict-key=twobuild --file="$dump/globals.sql"
if [[ -n $expected ]]; then
  cmp -- "$expected/database.sql" "$dump/database.sql"
  cmp -- "$expected/globals.sql" "$dump/globals.sql"
  printf 'The restored two-build clone and original clone have identical database and cluster-global dumps (%s database bytes).\n' "$(wc -c < "$dump/database.sql")"
  exit 0
fi

data=$socket/pg-5432
tar=$PWD/$PG_FIXTURE_TAR
"$pgbin/pg_ctl" -D "$data" -w -m fast stop
(umask 077 && LC_ALL=C getconf GNU_LIBC_VERSION >"$data/made-with-libc")
"$tar" --zstd -cf "$archive" --exclude=postmaster.opts --exclude=pgstat.stat --exclude=pg_internal.init -C "$data" .

launcher=$RUNFILES_DIR/$PG_SERVER
locale=$RUNFILES_DIR/$LOCALE_CTYPE
RUNFILES_DIR=/ PG_SERVER="$launcher" POSTGRES="$postgres" LOCALE_CTYPE="$locale" \
  PG_SNAPSHOT_ARCHIVE="$archive" PG_SNAPSHOT_TAR="$tar" \
  "$PG_FIXTURE_SCHEMA" --fixture "$0" "${@:2}" "$dump"
