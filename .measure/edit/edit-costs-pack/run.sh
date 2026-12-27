#!/usr/bin/env bash
# run.sh <checkout's packages/envoy> <results file> [cases of one process]...
#
# Compiles the test binary of internal/dispatch/api once and runs TestOrdinaryWriteCosts one process after another.
# Each further argument is the cases of one process, with commas between them. A checkout without write_costs_test.go
# is compiled with $WRITE_COSTS_TEST laid over it, and stays as it is.
#
# DISPATCH_TEST_DATABASE_URL, or LEGION_TEST_PG_DSN where it is unset, names the server.
# WRITE_COSTS_VARIANTS is the variants to run (default: as-built,without-row-security,without-mark-source).
# WRITE_COSTS_TIMEOUT bounds each process (default: 60m).
#
# The results file gets one line that names the checkout and then each JSON line of the test. The full output of each
# process goes beside it, in <results file>.<cases>.log. The script ends with 1 where a process failed.
set -uo pipefail

if [ "$#" -lt 2 ]; then
  sed -n '2,14s/^# \{0,1\}//p' "$0" >&2
  exit 2
fi
envoy=$(cd "$1" && pwd) || exit 2
results=$(cd "$(dirname "$2")" && pwd)/$(basename "$2") || exit 2
shift 2
if [ "$#" -eq 0 ]; then
  set -- session-first-use,session-first-project edit-1000-blocks-809kb edit-75-blocks-58kb \
    create-23-blocks,create-169-blocks create-1000-blocks comment,comment-with-three-links,message
fi

server=${DISPATCH_TEST_DATABASE_URL:-${LEGION_TEST_PG_DSN:-}}
if [ -z "$server" ]; then
  echo "run.sh: set DISPATCH_TEST_DATABASE_URL or LEGION_TEST_PG_DSN" >&2
  exit 2
fi
if [ -e "$results" ]; then
  echo "run.sh: $results exists; name a new file" >&2
  exit 2
fi
package=$envoy/internal/dispatch/api
source=${WRITE_COSTS_TEST:-$(cd "$(dirname "$0")" && pwd)/write_costs_test.go}

work=$(mktemp -d) || exit 2
trap 'rm -rf "$work"' EXIT

export GOFLAGS="${GOFLAGS:--p=1}" GOMAXPROCS="${GOMAXPROCS:-2}" GOMEMLIMIT="${GOMEMLIMIT:-2GiB}"
overlay=()
if [ ! -e "$package/write_costs_test.go" ]; then
  printf '{"Replace":{"%s":"%s"}}\n' "$package/write_costs_test.go" "$source" >"$work/overlay.json"
  overlay=(-overlay="$work/overlay.json")
  measured=$source
else
  measured=$package/write_costs_test.go
fi
if ! (cd "$envoy" && go test -c ${overlay[@]+"${overlay[@]}"} -o "$work/api.test" ./internal/dispatch/api); then
  echo "run.sh: the test binary did not compile" >&2
  exit 1
fi

commit=$(git -C "$envoy" rev-parse HEAD 2>/dev/null || echo unknown)
printf '{"checkout":"%s","commit":"%s","test_sha256":"%s","binary_sha256":"%s","cpus":%s,"gomaxprocs":"%s"}\n' \
  "$envoy" "$commit" "$(sha256sum <"$measured" | cut -d' ' -f1)" "$(sha256sum <"$work/api.test" | cut -d' ' -f1)" \
  "$(nproc)" "$GOMAXPROCS" >"$results"

failed=0
for cases in "$@"; do
  log=$results.${cases//,/+}.log
  echo "run.sh: $cases" >&2
  (
    cd "$package" || exit 1
    unset DISPATCH_TEST_DATABASE_URL_FROM
    DISPATCH_TEST_DATABASE_URL=$server DISPATCH_WRITE_COSTS=$cases \
      DISPATCH_WRITE_COSTS_VARIANTS=${WRITE_COSTS_VARIANTS:-as-built,without-row-security,without-mark-source} \
      "$work/api.test" -test.run='^TestOrdinaryWriteCosts$' -test.count=1 -test.v -test.timeout="${WRITE_COSTS_TIMEOUT:-60m}"
  ) >"$log" 2>&1
  status=$?
  grep '^{"case":' "$log" >>"$results"
  if grep -q '^--- PASS: TestOrdinaryWriteCosts ' "$log"; then
    if [ "$status" -ne 0 ]; then
      echo "run.sh: $cases passed, but its process ended with $status after the test; read the end of $log" >&2
      failed=1
    fi
  else
    echo "run.sh: $cases did not pass (exit $status); read $log" >&2
    grep -E '^ *--- (FAIL|SKIP)|write_costs_test\.go:' "$log" | head -20 >&2
    failed=1
  fi
done
exit "$failed"
