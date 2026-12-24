#!/usr/bin/env bash
set -euo pipefail

usage='usage: wrapper.sh [--tagged <tagged-tests> <tag> <package directory>] [--shard <index> <count>] [--check <check>] <inner> [<argument>...]'
tagged_tests= tag= package= check= shard= shards=
while [ "$#" -gt 0 ]; do
  case $1 in
    --tagged)
      [ "$#" -ge 4 ] || { echo "$usage" >&2; exit 2; }
      tagged_tests=$2 tag=$3 package=$4
      shift 4 ;;
    --shard)
      [ "$#" -ge 3 ] || { echo "$usage" >&2; exit 2; }
      shard=$2 shards=$3
      shift 3 ;;
    --check)
      [ "$#" -ge 2 ] || { echo "$usage" >&2; exit 2; }
      check=$2
      shift 2 ;;
    *) break ;;
  esac
done
if [ "$#" -eq 0 ]; then
  echo "$usage" >&2
  exit 2
fi
inner=$1
shift

arguments=("$@")
if [ -n "$tag" ]; then
  if ! pattern=$("$tagged_tests" --tag "$tag" "$package"); then
    echo "wrapper.sh: tagged-tests refused the tests of $package tagged $tag, so no test ran" >&2
    exit 1
  fi
  arguments=(-test.run "$pattern" "${arguments[@]}")
fi

if [ -n "$shards" ]; then
  if ! [[ $shards =~ ^[1-9][0-9]*$ && $shard =~ ^(0|[1-9][0-9]*)$ ]] || [ "$shards" -lt 2 ] || [ "$shard" -ge "$shards" ]; then
    echo "wrapper.sh: --shard $shard $shards is no shard: the count is a whole number of 2 or more, and the index one from 0 to the count less one; $usage" >&2
    exit 2
  fi
  if [ "${TEST_TOTAL_SHARDS:-0}" != 0 ]; then
    echo "wrapper.sh: Bazel shards this target too (TEST_TOTAL_SHARDS=$TEST_TOTAL_SHARDS), so its shards would be shards of shards: give it shards or shard_count, not both" >&2
    exit 2
  fi
  lists=${TEST_UNDECLARED_OUTPUTS_DIR:-${TEST_TMPDIR:?Bazel sets TEST_TMPDIR for a test}}
  mkdir -p "$lists"
  export TEST_SHARD_STATUS_FILE=${TEST_TMPDIR:-$lists}/wrapper-shard-status
  export GO_TEST_SHARD_TESTS=$lists/shard-tests.txt GO_TEST_DECLARED_TESTS=$lists/declared-tests.txt
  list_race=${GORACE:+$GORACE }atexit_sleep_ms=0
  if ! GO_TEST_WRAP=0 GORACE="$list_race" env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX "$inner" -test.list '^(Test|Fuzz|Example)' > "$GO_TEST_DECLARED_TESTS"; then
    echo "wrapper.sh: $inner -test.list failed, so its tests could not be named and none ran" >&2
    exit 1
  fi
  export TEST_TOTAL_SHARDS=$shards TEST_SHARD_INDEX=$shard
  if ! GO_TEST_WRAP=0 GORACE="$list_race" "$inner" -test.list '^(Test|Fuzz|Example)' > "$GO_TEST_SHARD_TESTS"; then
    echo "wrapper.sh: $inner -test.list failed as shard $shard of $shards, so its tests could not be named and none ran" >&2
    exit 1
  fi
  echo "wrapper.sh: shard $shard of $shards: $(wc -l < "$GO_TEST_SHARD_TESTS") of the $(wc -l < "$GO_TEST_DECLARED_TESTS") tests $inner declares" >&2
fi

if [ -n "${LEGION_DEADLINE_END:-}" ]; then
  left=$((LEGION_DEADLINE_END - $(date +%s) - 1))
  export TEST_TIMEOUT=$((left > 0 ? left : 1))
fi

case " ${GORACE:-} " in
  *[[:space:],:]atexit_sleep_ms=*) ;;
  *) export GORACE="${GORACE:+$GORACE }atexit_sleep_ms=0" ;;
esac

if [ -z "$check" ]; then
  exec "$inner" "${arguments[@]}"
fi

outputs=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel sets TEST_UNDECLARED_OUTPUTS_DIR for a test}
mkdir -p "$outputs"
log=$outputs/inner.log
trap : TERM
set +e
"$inner" "${arguments[@]}" 2>&1 | (trap '' TERM; exec tee "$log")
status=${PIPESTATUS[0]}
set -e
if [ "$status" -ne 0 ]; then
  exit "$status"
fi
check_status=0
"$check" "$log" "${arguments[@]}" || check_status=$?
if [ "$check_status" -ne 0 ]; then
  echo "wrapper.sh: the inner passed, and its check $check failed (status $check_status) over $log" >&2
  exit "$check_status"
fi
