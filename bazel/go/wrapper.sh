#!/bin/sh
set -eu

usage='usage: wrapper.sh [--tagged <tagged-tests> <tag> <package directory>] [--shard <index> <count>] [--check <check>] [--native <adapter runfile>] <inner> [<argument>...]'
tagged_tests='' tag='' package='' check='' shard='' shards='' native=${LEGION_GO_CASE_ADAPTER:-}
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
    --native)
      [ "$#" -ge 2 ] || { echo "$usage" >&2; exit 2; }
      native=$2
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

if [ -n "$tag" ]; then
  if ! pattern=$("$tagged_tests" --tag "$tag" "$package"); then
    echo "wrapper.sh: tagged-tests refused the tests of $package tagged $tag, so no test ran" >&2
    exit 1
  fi
  set -- -test.run "$pattern" "$@"
fi

valid_shard() {
  case $shards in ''|0*|*[!0-9]*) return 1 ;; esac
  case $shard in ''|0?*|*[!0-9]*) return 1 ;; esac
  [ "$shards" -ge 2 ] 2>/dev/null && [ "$shard" -lt "$shards" ] 2>/dev/null
}

if [ -n "$shards" ]; then
  if ! valid_shard; then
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

if [ -z "$native" ] && [ -n "${LEGION_DEADLINE_END:-}" ]; then
  left=$((LEGION_DEADLINE_END - $(date +%s) - 1))
  export TEST_TIMEOUT=$((left > 0 ? left : 1))
fi

case_error() { echo "wrapper.sh: case cap: $*" >&2; exit 2; }
target=${LEGION_CASE_CAP_TARGET:-}
caps=${LEGION_CASE_CAPS:-}
checker=${LEGION_CASE_CAP_CHECK:-}
runfiles=${LEGION_GO_CASE_RUNFILES:-${TEST_SRCDIR:-}}
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-}
[ -n "$target" ] && [ -n "$caps" ] && [ -n "$checker" ] && [ -n "$runfiles" ] && [ -n "$outputs" ] ||
  case_error "missing declared inputs or output directory"
checker=$runfiles/$checker
[ -x "$checker" ] || case_error "$target: missing checker runfile $checker"
if [ -n "$native" ]; then
  native=$runfiles/$native
  [ -x "$native" ] || case_error "$target: missing native adapter runfile $native"
fi
if [ "$caps" != default ]; then
  caps=$runfiles/$caps
  [ -f "$caps" ] || case_error "$target: missing caps runfile $caps"
fi

record=$outputs/casecap/go-$$.jsonl
[ ! -e "$record" ] || case_error "$target: stale report $record"
trap : TERM
run_inner() {
  unset LEGION_CASE_CAPS LEGION_CASE_CAP_TARGET LEGION_CASE_CAP_CHECK \
    LEGION_GO_CASE_RUNFILES LEGION_GO_CASE_ADAPTER
  if [ -n "$native" ]; then
    (
      unset XML_OUTPUT_FILE
      export LEGION_GO_CASE_RECORD="$record"
      exec "$native" "$inner" "$@"
    )
  else
    LEGION_GO_CASE_RECORD=$record GO_TEST_WRAP=1 "$inner" "$@"
  fi
}

if [ -z "$check" ]; then
  run_inner "$@" || exit "$?"
  exec "$checker" --runner go --target "$target" --caps "$caps" --records "$record"
fi

status_file=${TEST_TMPDIR:-$outputs}/.go-case-status-$$
log=$outputs/inner.log
tee_status=0
(
  status=0
  run_inner "$@" || status=$?
  printf '%s\n' "$status" > "$status_file"
) 2>&1 | (trap '' TERM; exec tee "$log") || tee_status=$?
read -r status < "$status_file" || case_error "$target: could not read Go converter status"
[ "$status" -eq 0 ] || exit "$status"
[ "$tee_status" -eq 0 ] || exit "$tee_status"
"$checker" --runner go --target "$target" --caps "$caps" --records "$record"
export GO_TEST_WRAP_TESTV=1
check_status=0
"$check" "$log" "$@" || check_status=$?
if [ "$check_status" -ne 0 ]; then
  echo "wrapper.sh: the inner passed, and its check $check failed (status $check_status) over $log" >&2
  exit "$check_status"
fi
