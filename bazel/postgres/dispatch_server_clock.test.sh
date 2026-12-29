#!/usr/bin/env bash
set -euo pipefail

psql=$(dirname -- "$TEST_SRCDIR/$POSTGRES")/psql
fail() { echo "dispatch_server_clock: $*" >&2; exit 1; }

before=$(date +%s)
now=$("$psql" -XAtq -v ON_ERROR_STOP=1 "$DISPATCH_TEST_DATABASE_URL" -c "select floor(extract(epoch from clock_timestamp()))")
after=$(date +%s)
((before <= now && now <= after)) || fail "the restored server's clock reads $now, and this machine's went from $before to $after"

library=$(find "$TEST_SRCDIR" -name '*fixed_clock*' -print -quit)
[[ -z $library ]] || fail "the build's fixed clock is among the test's files: $library"
