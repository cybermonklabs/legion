#!/usr/bin/env bash
here=$(cd "$(dirname "$0")" && pwd); root=$(cd "$here/.." && pwd); cd "$root" || exit 1
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
"$here/run.sh"
names=$(cd packages/envoy/internal/cipher && ls sessionpath/testdata/mutants/*.patch api/testdata/mutants/nats-session-path-*.patch | xargs -n1 basename | sed 's/\.patch$//' | sort -u)
echo "MUTANTS $(echo "$names" | wc -l)"
packages/envoy/scripts/airlock-mutants.sh $names; echo "MUTANTS exit $?"
