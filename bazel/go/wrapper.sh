#!/bin/sh
# Runs the Go binary of a public test and checks the top-level case records the rules_go
# converter writes. A deadline bounds test selection, execution and checks together.
#
#   --tagged <tagged-tests> <tag> <package directory>
#       restricts the binary to the tests tagged by tagged-tests.
#   --shard <index> <count>
#       runs tests whose position in rules_go's list modulo <count> is <index> (counted from 0).
#       Each shard is a separate test target. The wrapper refuses to shard a Bazel shard again.
#       GO_TEST_SHARD_TESTS and GO_TEST_DECLARED_TESTS give the test and check its inventories.
#   --check <check>
#       saves the inner's stdout and stderr to $TEST_UNDECLARED_OUTPUTS_DIR/inner.log and
#       invokes <check> <that log> <the inner's arguments> after the converter and case cap pass.
#       The check also receives the selected names, effective skip and completed case record.
#       It also receives the original Bazel filter and whether the caller gave a Go filter.
#
# LEGION_GO_TARGET_ARG_COUNT counts the target's arguments after <inner>. The target's -test.run
# and --tagged selection, the caller's -test.run and Bazel's --test_filter inclusions all apply.
# Exclusions from the target, the caller and --test_filter apply together. A merged skip tries
# shallower paths first because Go stops at its first matching alternative, even a partial match.
# One skip expression retains its own order. A caller's inclusion must match a name declared
# somewhere in the binary. A shard or part with no selected test runs the converter and verifies
# its completed empty case record. Benchmark and fuzz flags have their own Go selectors.
# Without a caller filter, only explicit shards and launchers with shard checks need inventories.
# GO_TEST_TARGET_RUN holds the target's own -test.run when one was declared.
#
# deadline.sh's TERM reaches this script and tee as well as the inner, which ignores it (rules_go's
# test main does when TEST_TIMEOUT is set) and writes its own failure, or Go's goroutine dump at
# its alarm, if it still runs. A checked inner's run waits for the inner and tee ignores TERM,
# which keeps what the inner writes after the TERM in the test's output and in inner.log. The
# processes the inner started still get the TERM.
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
own_count=${LEGION_GO_TARGET_ARG_COUNT:-0}

flag_kind() {
  kind_from_help=''
  case $1 in
    test.artifacts|test.benchmem|test.failfast|test.fullpath|test.fuzzworker|test.paniconexit0|test.short|test.v)
      kind=bool ;;
    test.bench|test.benchtime|test.blockprofile|test.blockprofilerate|test.count|test.coverprofile|\
    test.cpu|test.cpuprofile|test.fuzz|test.fuzzcachedir|test.fuzzminimizetime|test.fuzztime|\
    test.gocoverdir|test.list|test.memprofile|test.memprofilerate|test.mutexprofile|\
    test.mutexprofilefraction|test.outputdir|test.parallel|test.run|test.shuffle|test.skip|\
    test.testlogfile|test.timeout|test.trace)
      kind=value ;;
    *)
      if [ -z "$native" ]; then
        discover
        kind=$("$helper" flag-kind "$target" "$inventory_file" "$1")
        [ -z "$kind" ] || return 0
      fi
      if [ -z "$read_help" ]; then
        read_help=1
        flag_help=$(GO_TEST_WRAP=0 GORACE="$list_race" env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX \
          "$inner" -help 2>&1) || :
      fi
      kind_from_help=1
      kind=$(printf '%s\n' "$flag_help" | awk -F '\t' -v flag="  -$1" '
        $1 == flag { print "bool"; exit }
        index($1, flag " ") == 1 { print "value"; exit }
      ') ;;
  esac
}

flag_error() { echo "wrapper.sh: $target: $*" >&2; exit 2; }

# Scan the prefix that flag.Parse reads, including a flag's value when it looks like a terminator.
scan_flags() {
  flag_end=0 read_help='' list_mode='' extra_tests='' remove_flags=''
  own_run='' own_run_set='' own_skip='' caller_run='' caller_skip='' caller_filter=''
  while [ "$#" -gt 0 ]; do
    case $1 in --|-|[!-]*|'') break ;; esac
    name=${1#-} name=${name#-}
    width=1
    case $name in
      -*|=*) flag_error "malformed Go flag $1" ;;
      *=*) value=${name#*=} name=${name%%=*} ;;
      *)
        flag_kind "$name"
        case $kind in
          bool) value=true ;;
          value)
            [ "$#" -ge 2 ] || flag_error "Go flag $1 needs a value"
            case $2 in
              -*) [ -z "$kind_from_help" ] || flag_error "Go flag $1 has no registered arity and its value starts with '-'; write $1=value" ;;
            esac
            value=$2 width=2 ;;
          *) flag_error "cannot determine the arity of Go flag $1" ;;
        esac ;;
    esac
    if [ "$flag_end" -lt "$own_count" ] && [ "$((flag_end + width))" -gt "$own_count" ]; then
      flag_error "the target's Go flag $1 takes a value beyond its own arguments"
    fi
    case $name in
      test.run|test.skip)
        remove_flags="$remove_flags $flag_end"
        if [ "$width" = 2 ]; then remove_flags="$remove_flags $((flag_end + 1))"; fi
        case "$name:$((flag_end < own_count))" in
          test.run:1) own_run=$value own_run_set=1 ;;
          test.run:0) caller_run=$value caller_filter=1 ;;
          test.skip:1) own_skip=$value ;;
          test.skip:0) caller_skip=$value caller_filter=1 ;;
        esac ;;
      test.list) list_mode=$value ;;
      test.bench|test.fuzz) extra_tests=$extra_tests$value ;;
    esac
    shift "$width"
    flag_end=$((flag_end + width))
  done
}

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
helper=${LEGION_GO_TESTSELECT:-}
case $helper in /*) ;; *) helper=$runfiles/$helper ;; esac
[ -f "$helper" ] && [ -x "$helper" ] || case_error "$target: missing test selection helper $helper"

discover() {
  [ ! -f "$inventory_file" ] || return 0
  [ -z "$native" ] || flag_error "the native Go binary has no test inventory hook"
  if ! GO_TEST_WRAP=0 GO_TEST_CASE_FRAME='' GORACE="$list_race" LEGION_GO_TEST_INVENTORY="$selection" \
    env -u TESTBRIDGE_TEST_ONLY "$inner" -test.list 'a^' > "$selection/probe.log"; then
    cat "$selection/probe.log" >&2
    echo "wrapper.sh: $target: $inner test inventory probe failed, so no test ran" >&2
    exit 1
  fi
  [ -f "$inventory_file" ] || flag_error "the Go binary did not supply its test inventory"
}

read_inventories() {
  discover
  "$helper" inventory "$target" "$inventory_file" "$declared" "$partition"
  if [ "$sharded" = 1 ]; then
    export GO_TEST_SHARD_TESTS="$partition" GO_TEST_DECLARED_TESTS="$declared"
    echo "wrapper.sh: shard $TEST_SHARD_INDEX of $TEST_TOTAL_SHARDS: $(wc -l < "$partition") of the $(wc -l < "$declared") tests $inner declares" >&2
  fi
}

record=$outputs/casecap/go-cases.jsonl
if [ -n "$native" ]; then
  record=$outputs/casecap/go-$$.jsonl
fi
fresh_record() {
  if [ -e "$record" ] || [ -L "$record" ]; then
    case_error "$target: stale report $record"
  fi
}
fresh_record
case $own_count in ''|*[!0-9]*) flag_error "invalid target argument count $own_count" ;; esac
[ "$own_count" -le "$#" ] || flag_error "target argument count $own_count exceeds $# arguments"
unset GO_TEST_SELECTED_TESTS GO_TEST_REQUIRED_TESTS GO_TEST_EFFECTIVE_SKIP GO_TEST_DISJOINT_SELECTION GO_TEST_CHECK_CASE_RECORD
unset GO_TEST_TARGET_RUN GO_TEST_CALLER_FILTER LEGION_GO_TEST_INVENTORY
bazel_filter=${TESTBRIDGE_TEST_ONLY:-}
list_race=${GORACE:+$GORACE }atexit_sleep_ms=0
if [ -n "$shards" ]; then
  export TEST_SHARD_STATUS_FILE="${TEST_TMPDIR:-$outputs}/wrapper-shard-status"
  export TEST_TOTAL_SHARDS="$shards" TEST_SHARD_INDEX="$shard"
fi

selection=$(mktemp -d "${TEST_TMPDIR:-$outputs}/wrapper-selection.XXXXXX")
case $selection in /*) ;; *) selection=$PWD/$selection ;; esac
inventory_file=$selection/inventory.json
scan_flags "$@"
if [ -n "$own_run_set" ]; then export GO_TEST_TARGET_RUN="$own_run"; fi
if [ -n "$native" ] && [ -n "$caller_filter$bazel_filter" ]; then
  flag_error "caller filters require a Go test binary with the test inventory hook"
fi
effective_run='' effective_skip='' disjoint=false zero_case='' owned_inventory='' rewrite_args=''
tagged_run='' unfiltered=''
if [ -n "$list_mode" ]; then
  : > "$selection/selected"
  : > "$selection/required"
else
  if [ -n "$tag" ]; then
    if ! tagged_run=$("$tagged_tests" --tag "$tag" "$package"); then
      echo "wrapper.sh: tagged-tests refused the tests of $package tagged $tag, so no test ran" >&2
      exit 1
    fi
  fi
  sharded=0
  if [ "${TEST_TOTAL_SHARDS:-0}" -gt 1 ]; then sharded=1; fi
  declared=$selection/declared-tests.txt
  partition=$declared
  if [ "$sharded" = 1 ]; then
    declared=$outputs/declared-tests.txt
    partition=$outputs/shard-tests.txt
  fi
  if [ -n "$caller_filter$bazel_filter" ]; then
    read_inventories
    "$helper" plan "$target" "$selection" "$declared" "$partition" "$tagged_run" "$own_run" "$caller_run" \
      "$own_skip" "$caller_skip" "$bazel_filter" "$extra_tests" > "$selection/plan" || exit "$?"
    IFS= read -r disjoint < "$selection/plan"
    effective_run=$(cat "$selection/run" && printf .)
    effective_run=${effective_run%.}
    effective_skip=$(cat "$selection/skip" && printf .)
    effective_skip=${effective_skip%.}
    rewrite_args=1
    unset TESTBRIDGE_TEST_ONLY
  else
    unfiltered=1
    effective_run=${own_run:-$tagged_run}
    effective_skip=$own_skip
    if [ "$sharded" = 1 ] && { [ -n "$shards" ] || [ "${LEGION_GO_SHARD_INVENTORIES:-}" = 1 ]; }; then
      read_inventories
      owned_inventory=$partition
    fi
    if [ -n "$tagged_run" ]; then
      if [ -n "$own_run_set" ]; then
        effective_run=$("$helper" tagged-run "$target" "$tagged_run" "$own_run" "$extra_tests") || exit "$?"
        rewrite_args=1
      else
        set -- -test.run "$tagged_run" "$@"
      fi
    fi
  fi
  if [ "$disjoint" = true ]; then
    echo "wrapper.sh: $target: the target's selection and the caller's filter have no tests in common on this target" >&2
  elif [ -z "$extra_tests" ]; then
    if [ -z "$unfiltered" ] && [ -s "$selection/selected" ] && [ -n "$effective_run$effective_skip" ]; then
      zero_case="no selected test ran"
    elif [ "$sharded" = 0 ] && [ -z "$effective_run" ] && [ -n "$effective_skip" ]; then
      zero_case="-test.skip $effective_skip skipped every test"
    elif [ "$sharded" = 0 ] && [ -n "$effective_run" ]; then
      zero_case="no tests matched filter $effective_run"
    fi
  fi
fi
if [ -n "$rewrite_args" ]; then
  count=$# index=0
  [ -z "$effective_run" ] || set -- "$@" -test.run "$effective_run"
  [ -z "$effective_skip" ] || set -- "$@" -test.skip "$effective_skip"
  for arg do
    [ "$index" -lt "$count" ] || break
    case "$remove_flags " in
      *" $index "*) ;;
      *) set -- "$@" "$arg" ;;
    esac
    index=$((index + 1))
  done
  shift "$count"
fi
case " ${GORACE:-} " in
  *[[:space:],:]atexit_sleep_ms=*) ;;
  *) export GORACE="${GORACE:+$GORACE }atexit_sleep_ms=0" ;;
esac

if [ -z "$native" ] && [ -n "${LEGION_DEADLINE_END:-}" ]; then
  left=$((LEGION_DEADLINE_END - $(date +%s) - 1))
  export TEST_TIMEOUT=$((left > 0 ? left : 1))
fi

# Catch TERM rather than ignoring it: the converter gets the default disposition.
trap : TERM
run_inner() {
  fresh_record
  unset LEGION_CASE_CAPS LEGION_CASE_CAP_TARGET LEGION_CASE_CAP_CHECK \
    LEGION_GO_CASE_RUNFILES LEGION_GO_CASE_ADAPTER LEGION_GO_TESTSELECT LEGION_GO_SHARD_INVENTORIES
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
  "$checker" --runner go --target "$target" --caps "$caps" --records "$record" || return "$?"
  if [ -n "$unfiltered" ]; then
    disjoint=$("$helper" verify-owned "$target" "$selection" "$record" "$tagged_run" "$own_run" "$own_skip" \
      "$owned_inventory" "$zero_case") || return "$?"
  else
    "$helper" verify "$target" "$selection/selected" "$record" "$zero_case"
  fi
}

if [ -z "$check" ]; then
  run_inner "$@" || exit "$?"
  check_case_records
  exit $?
fi

# POSIX pipelines return the logger's status. Read the test's status first so
# neither a logging error nor the checker can mask a test failure.
status_file=${TEST_TMPDIR:-$outputs}/.go-case-status-$$
log=$outputs/inner.log
tee_status=0
(
  trap : TERM
  status=0
  run_inner "$@" || status=$?
  printf '%s\n' "$status" > "$status_file"
) 2>&1 | (trap '' TERM; exec tee "$log") || tee_status=$?
read -r status < "$status_file" || case_error "$target: could not read Go converter status"
[ "$status" -eq 0 ] || exit "$status"
[ "$tee_status" -eq 0 ] || exit "$tee_status"
check_case_records
# Required-case checks use this to decide whether XML contains passing cases.
export GO_TEST_WRAP_TESTV=1
check_status=0
GO_TEST_SELECTED_TESTS="$selection/selected" GO_TEST_REQUIRED_TESTS="$selection/required" \
  GO_TEST_EFFECTIVE_SKIP="$effective_skip" GO_TEST_DISJOINT_SELECTION="$disjoint" GO_TEST_CHECK_CASE_RECORD="$record" \
  GO_TEST_CALLER_FILTER="$caller_filter" TESTBRIDGE_TEST_ONLY="$bazel_filter" \
  "$check" "$log" "$@" || check_status=$?
if [ "$check_status" -ne 0 ]; then
  echo "wrapper.sh: the inner passed, and its check $check failed (status $check_status) over $log" >&2
  exit "$check_status"
fi
