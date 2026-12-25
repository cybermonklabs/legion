#!/usr/bin/env bash
# The test of each race_2153_tests target (race.bzl): one package's race test binary, run as go test
# runs it, failing unless every top-level test it selects passes and no test skips.
#
# Usage (the macro writes it):
#   run.sh <binaries> <module> <package> [-test.run <pattern>] [-test.skip <pattern>] [-shard <n>/<count>]
#
# -shard runs every <count>th of the selected top-level tests, from the <n>th on.
set -euo pipefail

root=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR}/_main
binary=$root/$1/${3##*/}.test
dir=$root/$2/$3
shift 3
run=.
skip=
shard=1/1
while [ $# -gt 0 ]; do
  if [ $# -lt 2 ]; then
    echo "run.sh: $1 takes a value" >&2
    exit 2
  fi
  case $1 in
    -test.run) run=$2 ;;
    -test.skip) skip=$2 ;;
    -shard) shard=$2 ;;
    *)
      echo "run.sh: $1 is none of -test.run, -test.skip and -shard" >&2
      exit 2
      ;;
  esac
  shift 2
done
if ! [[ $shard =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] || ((BASH_REMATCH[1] > BASH_REMATCH[2])); then
  echo "run.sh: -shard takes <n>/<count>, with n at most count, not '$shard'" >&2
  exit 2
fi
place=${BASH_REMATCH[1]} shards=${BASH_REMATCH[2]}
if [[ $shards -gt 1 && $run == */* ]]; then
  echo "run.sh: -shard deals top-level tests, and -test.run '$run' selects subtests" >&2
  exit 2
fi

listed=$(cd "$dir" && "$binary" -test.list "${run%%/*}")
selected=()
dealt=0
while IFS= read -r name; do
  [[ $name =~ ^(Test|Fuzz|Example) ]] || continue
  [[ -n $skip && $name =~ $skip ]] && continue
  dealt=$((dealt + 1))
  (((dealt - place) % shards == 0)) || continue
  selected+=("$name")
done <<<"$listed"
if [ ${#selected[@]} -eq 0 ]; then
  echo "run.sh: ${binary##*/} has no top-level test that -test.run '$run' selects and -test.skip '$skip' leaves in shard $shard" >&2
  exit 1
fi
if [ "$shards" -gt 1 ]; then
  run="^($(IFS='|' && echo "${selected[*]}"))\$"
fi

left=$((${LEGION_DEADLINE_END:?deadline.sh sets LEGION_DEADLINE_END} - $(date +%s) - 1))
log=$(mktemp "${TEST_TMPDIR:?Bazel sets TEST_TMPDIR}/run.XXXXXX.log")
status=0
(
  cd "$dir"
  exec "$binary" -test.paniconexit0 -test.v -test.count=1 -test.timeout "$((left > 0 ? left : 1))s" \
    -test.run "$run" ${skip:+-test.skip "$skip"}
) 2>&1 | tee "$log" || status=$?

failed=0
for name in "${selected[@]}"; do
  if ! grep -qE "^--- PASS: $name \(" "$log"; then
    echo "run.sh: $name did not pass" >&2
    failed=1
  elif [[ $run == */* ]] && ! grep -qE "^ +--- PASS: $name/" "$log"; then
    echo "run.sh: $name passed with no subtest that -test.run '$run' selects" >&2
    failed=1
  fi
done
if grep -q -- '--- SKIP:' "$log"; then
  echo "run.sh: a test skipped, and every test of ${binary##*/} runs on nats-server v2.15.3" >&2
  failed=1
fi
if [ "$status" -ne 0 ]; then
  exit "$status"
fi
exit "$failed"
