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
# LEGION_GO_TARGET_ARG_COUNT is the count of the target's own arguments after <inner>; those after
# them are the caller's (bazel test --test_arg). Go keeps the last value of a flag, so a caller's
# -test.run or -test.skip would replace the target's own, and a part would run other targets' tests
# under its own deadline; a flag of the target's own would replace Bazel's --test_filter in turn.
# Where the target's own arguments (or --tagged) select tests by name, the caller's selection (its
# -test.run, else the names of --test_filter) narrows that selection instead: the inner also skips
# the tests that the caller selects and the target's own -test.run leaves out, and the target's own
# -test.skip, the caller's and the exclusions of --test_filter stay in force. Where the target's own
# selection holds none of the tests that the caller selects, and the binary declares one of them, no
# test runs and the target passes.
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
own_count=${LEGION_GO_TARGET_ARG_COUNT:-0}

# find_run_filter <first> <count> <argument>...: the last -test.run and -test.skip in the <count>
# arguments after the first <first> of them, or in all after them where <count> is -1.
find_run_filter() {
  first=$1 to_scan=$2
  shift 2
  [ "$#" -gt "$first" ] || return 0
  shift "$first"
  while [ "$#" -gt 0 ] && [ "$to_scan" != 0 ]; do
    case $1 in
      --|-) break ;;
      -test.run|--test.run)
        [ "$#" -ge 2 ] && [ "$to_scan" != 1 ] || break
        shift
        to_scan=$((to_scan - 1))
        run_filter=$1 run_flag=1 ;;
      -test.run=*|--test.run=*) run_filter=${1#*=} run_flag=1 ;;
      -test.skip|--test.skip)
        [ "$#" -ge 2 ] && [ "$to_scan" != 1 ] || break
        shift
        to_scan=$((to_scan - 1))
        skip_filter=$1 ;;
      -test.skip=*|--test.skip=*) skip_filter=${1#*=} ;;
    esac
    shift
    to_scan=$((to_scan - 1))
  done
}

shard_filter='' run_filter='' run_flag=0 skip_filter=''
if [ -n "$shards" ]; then
  find_run_filter "$own_count" -1 "$@"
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
  own_count=$((own_count + 2))
fi

# The converter allows an empty report whenever -test.run, -test.skip or Bazel's --test_filter
# (TESTBRIDGE_TEST_ONLY) is given, so an unsharded run that selects or skips tests by name (its
# own args, the caller's or the filter) must record one case. A shard of Bazel's shard_count
# (TEST_TOTAL_SHARDS of 2 or more) may hold none of the selected tests, so it is not checked here.
zero_case=''
if [ -z "$shards" ] && [ "${TEST_TOTAL_SHARDS:-0}" -le 1 ] 2>/dev/null; then
  run_filter='' run_flag=0 skip_filter=''
  find_run_filter 0 -1 "$@"
  selector='' skipped=''
  if [ "$run_flag" = 1 ]; then
    selector=$run_filter
  fi
  if [ -n "$skip_filter" ]; then
    skipped="-test.skip $skip_filter"
  fi
  case ,${TESTBRIDGE_TEST_ONLY:-} in
    *,[!,-]*) [ "$run_flag" = 1 ] || selector=$TESTBRIDGE_TEST_ONLY ;;
    *,-?*) [ -n "$skipped" ] || skipped="--test_filter $TESTBRIDGE_TEST_ONLY" ;;
    *) [ "$run_flag" = 1 ] || selector=${TESTBRIDGE_TEST_ONLY:-} ;;
  esac
  if [ -n "$skipped" ] && [ -n "$selector" ]; then
    zero_case="no tests matched filter $selector and $skipped"
  elif [ -n "$skipped" ]; then
    zero_case="$skipped skipped every test"
  elif [ -n "$selector" ]; then
    zero_case="no tests matched filter $selector"
  fi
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

case " ${GORACE:-} " in
  *[[:space:],:]atexit_sleep_ms=*) ;;
  *) export GORACE="${GORACE:+$GORACE }atexit_sleep_ms=0" ;;
esac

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

# top_level <pattern>: the pattern that a top-level test's name meets in a -test.run or -test.skip
# pattern. Go's testing splits the pattern at each | and / outside brackets and parentheses, and
# matches a top-level test against the first piece of each alternative.
top_level() {
  case $1 in
    */*) ;;
    *) printf '%s\n' "$1"; return 0 ;;
  esac
  rest=$1 piece='' top='' brackets=0 parens=0 first_piece=1
  while [ -n "$rest" ]; do
    char=${rest%"${rest#?}"}
    rest=${rest#?}
    case $char in
      \\)
        [ "$first_piece" = 0 ] || piece=$piece$char${rest%"${rest#?}"}
        rest=${rest#?}
        continue ;;
      '[') brackets=$((brackets + 1)) ;;
      ']') brackets=$((brackets > 0 ? brackets - 1 : 0)) ;;
      '(') [ "$brackets" != 0 ] || parens=$((parens + 1)) ;;
      ')') [ "$brackets" != 0 ] || parens=$((parens - 1)) ;;
      /)
        if [ "$brackets" = 0 ] && [ "$parens" = 0 ]; then
          first_piece=0
          continue
        fi ;;
      '|')
        if [ "$brackets" = 0 ] && [ "$parens" = 0 ]; then
          top=$top$piece'|' piece='' first_piece=1
          continue
        fi ;;
    esac
    [ "$first_piece" = 0 ] || piece=$piece$char
  done
  printf '%s\n' "$top$piece"
}

# list_tests <pattern> <file>: the tests of the inner that <pattern> selects, one a line.
list_tests() {
  if ! GO_TEST_WRAP=0 env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX "$inner" -test.list "$(top_level "$1")" > "$2.listed"; then
    echo "wrapper.sh: $target: $inner -test.list failed, so the tests that $1 selects could not be named and none ran" >&2
    exit 1
  fi
  grep -E '^(Test|Fuzz|Example)' "$2.listed" > "$2" || [ "$?" = 1 ]
}

# lines_in <names> <file> and lines_not_in <names> <file>: the lines of <file> that are, or are not,
# lines of <names>.
lines_in() { grep -Fx -f "$1" "$2" || [ "$?" = 1 ]; }
lines_not_in() { grep -Fvx -f "$1" "$2" || [ "$?" = 1 ]; }

# skip_union <pattern>...: a -test.skip pattern that skips what each nonempty <pattern> skips. Where
# each is an anchored list of whole names, ^(A|B)$ or ^A$, it is one such list, which the checks
# of the inner's run read; else it is the patterns as alternatives, in their order.
skip_union() {
  names='' joined='' listed=1
  for pattern do
    [ -n "$pattern" ] || continue
    joined=${joined:+$joined|}$pattern
    case $pattern in
      '^('*')$') list=${pattern#'^('} list=${list%')$'} ;;
      '^'*'$') list=${pattern#'^'} list=${list%'$'}
        case $list in *'|'*) list='' ;; esac ;;
      *) list='' ;;
    esac
    case $list in
      ''|'|'*|*'|'|*'||'*|*[!A-Za-z0-9_\|]*) listed=0 ;;
      *) names=${names:+$names|}$list ;;
    esac
  done
  if [ "$listed" = 1 ]; then
    printf '^(%s)$\n' "$names"
  else
    printf '%s\n' "$joined"
  fi
}

# Bazel's --test_filter (TESTBRIDGE_TEST_ONLY): rules_go's test main joins its names into -test.run
# and its exclusions (each after a -) into -test.skip before it reads the flags, so a flag replaces
# them.
bazel_run='' bazel_skip=''
set -f
old_ifs=$IFS IFS=,
for entry in ${TESTBRIDGE_TEST_ONLY:-}; do
  case $entry in
    -?*) bazel_skip=${bazel_skip:+$bazel_skip|}${entry#-} ;;
    ?*) bazel_run=${bazel_run:+$bazel_run|}$entry ;;
  esac
done
IFS=$old_ifs
set +f

own_run='' own_run_flag=0 own_skip=''
run_filter='' run_flag=0 skip_filter=''
find_run_filter 0 "$own_count" "$@"
own_run=$run_filter own_run_flag=$run_flag own_skip=$skip_filter
run_filter='' run_flag=0 skip_filter=''
find_run_filter "$own_count" -1 "$@"
selected_by="-test.run $run_filter"
# Without a -test.run of the caller's, the names of Bazel's filter are the caller's selection. The
# target's own -test.run would replace them, so they go after it as a flag.
add_run=''
if [ "$run_flag" = 0 ] && [ -n "$bazel_run" ]; then
  run_filter=$bazel_run run_flag=1 selected_by="--test_filter $TESTBRIDGE_TEST_ONLY"
  [ "$own_run_flag" = 0 ] || add_run=$bazel_run
fi
narrow=''
if [ "$run_flag" = 1 ] && { [ "$own_run_flag" = 1 ] || [ -n "$own_skip" ]; }; then
  selection=$(mktemp -d "${TEST_TMPDIR:-$outputs}/wrapper-selection.XXXXXX")
  list_tests "$run_filter" "$selection/caller"
  if [ "$own_run_flag" = 1 ]; then
    list_tests "$own_run" "$selection/own"
    lines_in "$selection/own" "$selection/caller" > "$selection/kept"
    lines_not_in "$selection/own" "$selection/caller" > "$selection/others"
  else
    cp "$selection/caller" "$selection/kept"
    : > "$selection/others"
  fi
  if [ -n "$own_skip" ]; then
    list_tests "$own_skip" "$selection/own-skip"
    lines_not_in "$selection/own-skip" "$selection/kept" > "$selection/kept-unskipped"
    mv "$selection/kept-unskipped" "$selection/kept"
  fi
  if [ -s "$selection/caller" ] && [ ! -s "$selection/kept" ]; then
    echo "wrapper.sh: $target: the target's own selection holds none of the tests that $selected_by selects, so no test ran" >&2
    exit 0
  fi
  while IFS= read -r name; do
    narrow=${narrow:+$narrow|}$name
  done < "$selection/others"
  if [ -n "$narrow" ]; then
    echo "wrapper.sh: $target: of the tests that $selected_by selects, the target's own -test.run $own_run leaves out $(wc -l < "$selection/others"), which -test.skip leaves out too" >&2
    narrow="^($narrow)\$"
  fi
fi
skip_flag=''
if [ -n "$narrow" ] || { [ -n "$own_skip" ] && { [ -n "$skip_filter" ] || [ -n "$bazel_skip" ]; }; }; then
  skip_flag=$(skip_union "$narrow" "$own_skip" "$skip_filter" "$bazel_skip")
fi
if [ -n "$add_run" ] || [ -n "$skip_flag" ]; then
  [ -z "$add_run" ] || [ -z "$zero_case" ] || zero_case="no tests matched filter $add_run${skipped:+ and $skipped}"
  # Go stops reading flags at -- or -, so the flags go before the first of them that the caller gives.
  count=$# index=0 added=''
  for arg do
    if [ -z "$added" ] && [ "$index" -ge "$own_count" ]; then
      case $arg in
        --|-)
          [ -z "$add_run" ] || set -- "$@" -test.run "$add_run"
          [ -z "$skip_flag" ] || set -- "$@" -test.skip "$skip_flag"
          added=1 ;;
      esac
    fi
    set -- "$@" "$arg"
    index=$((index + 1))
  done
  shift "$count"
  if [ -z "$added" ]; then
    [ -z "$add_run" ] || set -- "$@" -test.run "$add_run"
    [ -z "$skip_flag" ] || set -- "$@" -test.skip "$skip_flag"
  fi
fi

if [ -z "$native" ] && [ -n "${LEGION_DEADLINE_END:-}" ]; then
  left=$((LEGION_DEADLINE_END - $(date +%s) - 1))
  export TEST_TIMEOUT=$((left > 0 ? left : 1))
fi

record=$outputs/casecap/go-cases.jsonl
if [ -n "$native" ]; then
  record=$outputs/casecap/go-$$.jsonl
fi
[ ! -e "$record" ] || case_error "$target: stale report $record"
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
    zero_case="no tests matched filter $shard_filter"
  fi
  if [ -n "$zero_case" ]; then
    first_record=''
    if ! IFS= read -r first_record < "$record" || [ "$first_record" = '{"complete":true}' ]; then
      echo "wrapper.sh: $target: $zero_case" >&2
      return 1
    fi
  fi
}

if [ -z "$check" ]; then
  run_inner "$@" || exit "$?"
  if [ -n "$shard_filter" ] || [ -n "$zero_case" ]; then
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
"$check" "$log" "$@" || check_status=$?
if [ "$check_status" -ne 0 ]; then
  echo "wrapper.sh: the inner passed, and its check $check failed (status $check_status) over $log" >&2
  exit "$check_status"
fi
