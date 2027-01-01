#!/usr/bin/env bash
set -euo pipefail

socket=$1 clock_reader=$2 tests=$3
if [[ $socket == clock ]]; then
  exec "$clock_reader" clock
fi

url="postgres://postgres@localhost/postgres?host=$socket&sslmode=disable"
tests="$PWD/$tests"
runfiles="$tests.runfiles"
cd "$runfiles/_main"
DISPATCH_TEST_DATABASE_URL=$url BROKER_TEST_DATABASE_URL=$url DISPATCH_TEST_BAZEL_TEMPLATE=1 DISPATCH_TEST_FULL_MARGIN_FIXTURE=build \
  GO_TEST_RUN_FROM_BAZEL=1 TMPDIR=$socket TEST_TMPDIR=$socket TEST_SRCDIR=$runfiles TEST_WORKSPACE=_main RUNFILES_DIR=$runfiles \
  "$tests" -test.v -test.timeout=5m -test.run='^TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBound$'
