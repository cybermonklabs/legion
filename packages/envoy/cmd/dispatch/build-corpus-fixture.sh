#!/usr/bin/env bash
set -euo pipefail

if (($# != 8)); then
  echo 'usage: build-corpus-fixture.sh SOCKET INNER PREVIOUS PLAIN STAMPED COMMIT OUTPUT TAR' >&2
  exit 2
fi
socket=$1 inner=$PWD/$2 previous=$PWD/$3 plain=$PWD/$4 stamped=$PWD/$5 commit=$6 output=$PWD/$7 tar=$PWD/$8
pgbin=$(dirname "$RUNFILES_DIR/$POSTGRES")
fixture_runfiles=$socket/corpus-runfiles
mkdir -p "$fixture_runfiles" "$output"
ln -s "$inner.runfiles/_main" "$fixture_runfiles/_main"
ln -s "$plain" "$fixture_runfiles/plain-dispatch"
ln -s "$stamped" "$fixture_runfiles/stamped-dispatch"

export PATH="$pgbin:$PATH"
export RUNFILES_DIR=$fixture_runfiles TEST_SRCDIR=$fixture_runfiles TEST_WORKSPACE=_main TEST_TMPDIR=$socket
export GO_TEST_RUN_FROM_BAZEL=1 GO_TEST_WRAP=0 GO_TEST_WRAP_TESTV=1
export DISPATCH_TEST_DATABASE_URL="postgres://postgres@127.0.0.1:5432/postgres?host=$socket&sslmode=disable"
export DISPATCH_TEST_LAZY_TEMPLATES=1 DISPATCH_PREVIOUS_BUILD=$previous DISPATCH_CURRENT_COMMIT=$commit
export DISPATCH_TEST_CORPUS_FIXTURE_OUT=$output
printf -v ENVOY_TEST_BINARIES '{"command":"envoy-dispatch","binaries":[{"flags":["-tags","testhooks"],"path":"plain-dispatch"},{"flags":["-tags","testhooks","-ldflags","-X main.buildCommit=%s"],"path":"stamped-dispatch"}]}' "$commit"
export ENVOY_TEST_BINARIES

cd "$fixture_runfiles/_main"
"$inner" '-test.run=^TestTwoBuildsReadAndEditEachOthersDocuments$' -test.timeout=120s -test.v
for file in corpus.json rows.gz; do
  if [[ ! -s $output/$file ]]; then
    echo "the fixture action did not write $file" >&2
    exit 1
  fi
done

data=$socket/pg-5432
"$pgbin/pg_ctl" -D "$data" -w -m fast stop
(umask 077 && LC_ALL=C getconf GNU_LIBC_VERSION >"$data/made-with-libc")
"$tar" --zstd -cf "$output/postgres.tar.zst" --exclude=postmaster.opts --exclude=pgstat.stat \
  --exclude=pg_internal.init -C "$data" .
