#!/bin/sh
# Runs the Go binary of a public test and checks the top-level case records the rules_go
# converter writes. A deadline bounds test selection, execution and checks together.
#
#   --tagged <tagged-tests> <tag> <package directory>
#       runs tagged-tests over the package's test files first, and gives the inner
#       -test.run <the tag's tests> before its other arguments; a refusal fails the test, and no
#       test runs.
#   --shard <index> <count>
#       runs the inner as shard <index> (counted from 0) of <count> unless the caller
#       selects tests by name. For a shard run it exports
#       TEST_TOTAL_SHARDS=<count>, TEST_SHARD_INDEX=<index> and TEST_SHARD_STATUS_FILE, a file under
#       TEST_TMPDIR, which rules_go's test main reads (testsInShard in its generated main): of the
#       binary's tests, in the order the binary lists them, it runs those whose position modulo
#       <count> is <index>. Each shard of a go_test with `shards` is a test target of its own, so
#       CI places its shards in different legs, where Bazel's shard_count would put every shard of
#       the target in one leg. Before the inner runs it lists, with the inner's own
#       -test.list '^(Test|Fuzz|Example)' (what a run without -test.bench runs), the tests of this
#       shard and every test the binary declares, one a line, into shard-tests.txt and
#       declared-tests.txt of the undeclared outputs (or TEST_TMPDIR), and exports their paths as
#       GO_TEST_SHARD_TESTS and GO_TEST_DECLARED_TESTS for the check. A target Bazel also shards
#       (TEST_TOTAL_SHARDS above 0 already) is refused.
#   --check <check>
#       saves the inner's output, its stdout and stderr together, to
#       $TEST_UNDECLARED_OUTPUTS_DIR/inner.log as well, and once the inner has passed runs
#       <check> <that log> <the inner's arguments>; the test fails when the check fails.
# The inner and the check run with the test's own environment (XML_OUTPUT_FILE as Bazel set it)
# and its working directory, the runfiles root of the main repository, from which the target's
# $(rootpath) arguments are found.
#
# Under deadline.sh, the inner runs with TEST_TIMEOUT set to the whole seconds left of the
# deadline's budget (deadline.sh's LEGION_DEADLINE_END, 5 s before its TERM) less one, after what
# this script and the runner that ran it spent first (the builds dispatch-build-test.sh prepares):
# rules_go sets the inner's -test.timeout from TEST_TIMEOUT, so its alarm, and t.Deadline(), come
# no later than the budget's end, before deadline.sh's TERM; an inner whose TestMain spends more
# runs its tests through testwait.Run, which shortens the alarm to the budget's end again. At least
# 1 s, as 0 would turn the alarm off.
#
# deadline.sh's TERM reaches this script and tee as well as the inner, which ignores it (rules_go's
# test main does when TEST_TIMEOUT is set) and writes its own failure, or Go's goroutine dump at
# its alarm, if it still runs. So a checked inner's run waits for the inner, and tee ignores TERM,
# which keeps what the inner writes after the TERM in the test's output and in inner.log. The
# processes the inner started still get the TERM.
#
# Usage (the target's args):
#   wrapper.sh [--tagged <tagged-tests> <tag> <package directory>] [--shard <index> <count>] [--check <check>] <inner> [<argument>...]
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

# A build Job gives a run no test environment of its own, so the run and commit a record belongs
# to arrive as test arguments. They are taken off here, before any count of the inner's arguments,
# so that a run that records passes them to every test and only a recording test reads them.
record_commit='' record_run='' record_writer=unverified
rest=$#
while [ "$rest" -gt 0 ]; do
  arg=$1
  shift
  rest=$((rest - 1))
  case $arg in
    --legion-record-commit=*) record_commit=${arg#*=} ;;
    --legion-record-run=*) record_run=${arg#*=} ;;
    --legion-record-writer=*) record_writer=${arg#*=} ;;
    *) set -- "$@" "$arg" ;;
  esac
done

find_run_filter() {
  count=${LEGION_GO_TARGET_ARG_COUNT:-0}
  [ "$#" -gt "$count" ] || return 0
  shift "$count"
  while [ "$#" -gt 0 ]; do
    case $1 in
      --|-) break ;;
      -test.run|--test.run)
        [ "$#" -ge 2 ] || break
        shift
        run_filter=$1 run_flag=1 ;;
      -test.run=*|--test.run=*) run_filter=${1#*=} run_flag=1 ;;
    esac
    shift
  done
}

shard_filter='' run_filter='' run_flag=0
if [ -n "$shards" ]; then
  find_run_filter "$@"
  if [ "$run_flag" = 1 ]; then
    shard_filter=$run_filter
  else
    case ,${TESTBRIDGE_TEST_ONLY:-} in
      *,[!,-]*) shard_filter=$TESTBRIDGE_TEST_ONLY ;;
    esac
  fi
fi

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
fi

if [ -n "$shard_filter" ]; then
  export LEGION_GO_SHARD_FILTER="$shard_filter"
elif [ -n "$shards" ]; then
  lists=${TEST_UNDECLARED_OUTPUTS_DIR:-${TEST_TMPDIR:?Bazel sets TEST_TMPDIR for a test}}
  mkdir -p "$lists"
  export TEST_SHARD_STATUS_FILE="${TEST_TMPDIR:-$lists}/wrapper-shard-status"
  export GO_TEST_SHARD_TESTS="$lists/shard-tests.txt" GO_TEST_DECLARED_TESTS="$lists/declared-tests.txt"
  list_race=${GORACE:+$GORACE }atexit_sleep_ms=0
  if ! GO_TEST_WRAP=0 GORACE="$list_race" env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX "$inner" -test.list '^(Test|Fuzz|Example)' > "$GO_TEST_DECLARED_TESTS"; then
    echo "wrapper.sh: $inner -test.list failed, so its tests could not be named and none ran" >&2
    exit 1
  fi
  export TEST_TOTAL_SHARDS="$shards" TEST_SHARD_INDEX="$shard"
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

# Use the public launcher's PID to distinguish concurrent converter reports. The
# converter opens the report exclusively and writes its XML before returning.
record=$outputs/casecap/go-$$.jsonl
[ ! -e "$record" ] || case_error "$target: stale report $record"

# A test binary built with the recorder's rewrite on (//bazel/go:record) writes one raw file for
# each process of its run; one built without it writes none. So the directory is always offered
# and what the binary wrote decides whether this run has records to convert. The converter, which
# turns those files into the records of tools/reuse, is a runfile the target declares.
record_raw='' record_store=''
if [ -n "${LEGION_RECORD_CONVERTER:-}" ]; then
  converter=$runfiles/$LEGION_RECORD_CONVERTER
  [ -x "$converter" ] || case_error "$target: missing converter runfile $converter"
  record_raw=$outputs/reuse/raw
  record_store=$outputs/reuse/store
  mkdir -p "$record_raw"
  LEGION_RECORD_RAW=$record_raw
  export LEGION_RECORD_RAW
fi

# A test whose body panics or calls runtime.Goexit is written as a pass, because the testing
# package runs cleanups before it marks the test failed, so the record's own result is only as
# good as a run that ended cleanly. The converter takes the run's exit status and holds every
# record of a run that did not end cleanly to be incomplete.
write_records() {
  inner_exit=$1
  [ -n "$record_raw" ] || return 0
  set -- "$record_raw"/*.jsonl
  if [ ! -e "$1" ]; then
    # A target declared as recorded that wrote no raw file would otherwise pass while recording
    # nothing, which reads the same as a clean recorded run.
    [ -z "${LEGION_RECORD_REQUIRED:-}" ] ||
      case_error "$target is a recorded target and its run wrote no raw file in $record_raw"
    return 0
  fi
  [ -n "$record_commit" ] && [ -n "$record_run" ] ||
    case_error "$target recorded its run: give it --test_arg=--legion-record-commit=<commit> and --test_arg=--legion-record-run=<run>"
  # The records are undeclared outputs, which a reader of the log would otherwise have to guess at.
  echo "wrapper.sh: $target recorded $# raw files; its records are under $record_store" >&2
  mkdir -p "$record_store"
  set -- -store "$record_store" -target "$LEGION_RECORD_TARGET" -exit "$inner_exit" \
    -run "$record_run" -commit "$record_commit" -writer "$record_writer"
  # The converter can itself be a recorded build; it must not add a file to the run it reads.
  LEGION_RECORD_RAW= "$converter" "$@" "$record_raw" || return "$?"
  [ -n "${LEGION_RECORD_REQUIRED:-}" ] || return 0
  # A recorded target shows one of its records, which are undeclared outputs a reader of the log
  # cannot otherwise see.
  set -- "$record_store"/*/*/*.json
  echo "wrapper.sh: $target wrote $# records; the first of them, $1:" >&2
  head -c 2000 "$1" >&2
  echo >&2
}

# Catch TERM rather than ignoring it: the converter gets the default disposition.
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

check_case_records() {
  "$checker" --runner go --target "$target" --caps "$caps" --records "$record"
  if [ -n "$shard_filter" ]; then
    IFS= read -r first_record < "$record"
    if [ "$first_record" = '{"complete":true}' ]; then
      echo "wrapper.sh: $target: no tests matched filter $shard_filter" >&2
      return 1
    fi
  fi
}

if [ -z "$check" ]; then
  inner_status=0
  run_inner "$@" || inner_status=$?
  write_records "$inner_status" || exit "$?"
  [ "$inner_status" -eq 0 ] || exit "$inner_status"
  if [ -n "$shard_filter" ]; then
    check_case_records
    exit $?
  fi
  exec "$checker" --runner go --target "$target" --caps "$caps" --records "$record"
fi

# POSIX pipelines return the logger's status. Read the test's status first so
# neither a logging error nor the checker can mask a test failure.
status_file=${TEST_TMPDIR:-$outputs}/.go-case-status-$$
log=$outputs/inner.log
tee_status=0
(
  status=0
  run_inner "$@" || status=$?
  printf '%s\n' "$status" > "$status_file"
) 2>&1 | (trap '' TERM; exec tee "$log") || tee_status=$?
read -r status < "$status_file" || case_error "$target: could not read Go converter status"
write_records "$status" || exit "$?"
[ "$status" -eq 0 ] || exit "$status"
[ "$tee_status" -eq 0 ] || exit "$tee_status"
check_case_records
# Required-case checks use this to decide whether XML contains passing cases.
export GO_TEST_WRAP_TESTV=1
check_status=0
"$check" "$log" "$@" || check_status=$?
if [ "$check_status" -ne 0 ]; then
  echo "wrapper.sh: the inner passed, and its check $check failed (status $check_status) over $log" >&2
  exit "$check_status"
fi
