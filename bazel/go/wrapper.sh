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
#   --record <inbazel>
#       (RecordInside Job only) runs the inner with LEGION_RAN_DIR, so that each of its processes says
#       what it ran into record/ran of the undeclared outputs, and once it has passed writes there
#       record/answers.json, what the processes asked of the file system and of their variables, by
#       names from the runfiles. The record holds only for the inner's own arguments: their lines go to
#       record/args, and a stored pass made with other arguments is not left out.
#   --check <check>
#       saves the inner's output, its stdout and stderr together, to
#       $TEST_UNDECLARED_OUTPUTS_DIR/inner.log as well, and once the inner has passed runs
#       <check> <that log> <the inner's arguments>; the test fails when the check fails.
# The inner and the check run with the test's own environment (XML_OUTPUT_FILE as Bazel set it)
# and its working directory, the runfiles root of the main repository, from which the target's
# $(rootpath) arguments are found.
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

usage='usage: wrapper.sh [--tagged <tagged-tests> <tag> <package directory>] [--shard <index> <count>] [--check <check>] [--native <adapter runfile>] [--record <inbazel>] <inner> [<argument>...]'
tagged_tests='' tag='' package='' check='' shard='' shards='' native=${LEGION_GO_CASE_ADAPTER:-} recorder=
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
    --record)
      [ "$#" -ge 2 ] || { echo "$usage" >&2; exit 2; }
      recorder=$2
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
own_args_digest=''
if [ -n "$recorder" ]; then
  case $recorder in /*) ;; *) recorder=$PWD/$recorder ;; esac
  own_args=${TEST_TMPDIR:?Bazel sets TEST_TMPDIR for a test}/record-args
  printf '%s\n' "$@" > "$own_args"
  own_args_digest=$(sha256sum < "$own_args" | cut -c1-16)
fi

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
      -test.skip|--test.skip)
        [ "$#" -ge 2 ] || break
        shift
        skip_filter=$1 ;;
      -test.skip=*|--test.skip=*) skip_filter=${1#*=} ;;
    esac
    shift
  done
}

shard_filter='' run_filter='' run_flag=0 skip_filter=''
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

# The converter allows an empty report whenever -test.run, -test.skip or Bazel's --test_filter
# (TESTBRIDGE_TEST_ONLY) is given, so an unsharded run that selects or skips tests by name (its
# own args, the caller's or the filter) must record one case. A shard of Bazel's shard_count
# (TEST_TOTAL_SHARDS of 2 or more) may hold none of the selected tests, so it is not checked here.
zero_case=''
if [ -z "$shards" ] && [ "${TEST_TOTAL_SHARDS:-0}" -le 1 ] 2>/dev/null; then
  run_filter='' run_flag=0 skip_filter=''
  find_run_filter "$@"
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

stored_target=${LEGION_CASE_CAP_TARGET:-} stored_file='' stored_whole=''
case $stored_target in
  //*:*)
    stored_at=${stored_target#//}
    stored_file=${LEGION_GO_CASE_RUNFILES:-${TEST_SRCDIR:-}}/${TEST_WORKSPACE:-_main}/${stored_at%%:*}/${stored_at#*:}_stored_passes.tsv ;;
esac
if [ -n "$stored_file" ] && [ -s "$stored_file" ]; then
  own_run=0 own_skips=0 own_skip='' own_names=''
  for arg in "$@"; do
    if [ "$own_skips" = next ]; then own_skips=1 own_skip=$arg; continue; fi
    case $arg in
      --|-) break ;;
      -test.run|--test.run|-test.run=*|--test.run=*) own_run=1 ;;
      -test.skip|--test.skip) [ "$own_skips" = 0 ] && own_skips=next || own_skips=2 ;;
      -test.skip=*|--test.skip=*) [ "$own_skips" = 0 ] && own_skips=1 own_skip=${arg#*=} || own_skips=2 ;;
    esac
  done
  case $own_skip in
    '') ;;
    '^('*')$') own_names=${own_skip#'^('} own_names=${own_names%')$'} ;;
    *) own_names='|' ;;
  esac
  case $own_names in *[!A-Za-z0-9_\|]*|'|'*|*'|'|*'||'*) own_names='|' ;; esac
  if [ -n "$check" ]; then stored_whole="its check $check reads the tests that ran"
  elif [ -n "$tag" ]; then stored_whole="it runs the tests of the tag $tag"
  elif [ -n "$native" ]; then stored_whole="it runs through the adapter $native"
  elif [ -n "${TESTBRIDGE_TEST_ONLY:-}" ] || [ -n "$shard_filter" ] || [ "$own_run" = 1 ]; then stored_whole="its tests are chosen by name"
  elif [ "$own_skips" != 0 ] && [ "$own_skips" != 1 ]; then stored_whole="it has more than one -test.skip"
  elif [ "$own_names" = '|' ]; then stored_whole="its own -test.skip is no list of names"
  fi
  if [ -n "$stored_whole" ]; then
    echo "wrapper.sh: $stored_target: runs whole in spite of $(wc -l < "$stored_file") stored passes: $stored_whole" >&2
  else
    stored_dir=${TEST_UNDECLARED_OUTPUTS_DIR:-${TEST_TMPDIR:?Bazel sets TEST_TMPDIR for a test}}
    mkdir -p "$stored_dir"
    declared=${GO_TEST_DECLARED_TESTS:-$stored_dir/declared-tests.txt} here=${GO_TEST_SHARD_TESTS:-$declared}
    if [ -z "${GO_TEST_DECLARED_TESTS:-}" ] &&
      ! GO_TEST_WRAP=0 GORACE="${GORACE:+$GORACE }atexit_sleep_ms=0" "$inner" -test.list '^(Test|Fuzz|Example)' > "$declared"; then
      echo "wrapper.sh: $inner -test.list failed, so its tests could not be named and none ran" >&2
      exit 1
    fi
    export GO_TEST_LEFT_OUT_TESTS="$stored_dir/left-out-tests.tsv"
    : > "$GO_TEST_LEFT_OUT_TESTS"
    names='' left=0
    while IFS= read -r line || [ -n "$line" ]; do
      name=${line%%"	"*} why=${line#"$name"}
      why=${why#"	"}
      case $name in
        ''|[!A-Za-z_]*|*[!A-Za-z0-9_]*) name="'$name'" ;;
      esac
      if ! grep -qxF -- "$name" "$declared"; then
        echo "wrapper.sh: $stored_target: the stored passes name $name, which is no test of $inner, so the list is wrong and no test ran" >&2
        rm -f -- "$GO_TEST_LEFT_OUT_TESTS"
        exit 1
      fi
      grep -qxF -- "$name" "$here" || continue
      case $why in
        *' args '*)
          if [ "${why##* args }" != "$own_args_digest" ]; then
            echo "wrapper.sh: $stored_target: runs $name: its stored pass was made with other arguments (${why##* args }, these $own_args_digest)" >&2
            continue
          fi ;;
      esac
      names=${names:+$names|}$name left=$((left + 1))
      printf '%s\t%s\n' "$name" "${why:-a stored pass holds}" >> "$GO_TEST_LEFT_OUT_TESTS"
    done < "$stored_file"
    echo "wrapper.sh: $stored_target: leaves out $left of its $(wc -l < "$here") tests, each by a stored pass that still holds" >&2
    while IFS="	" read -r name why; do
      echo "wrapper.sh: left out $name: $why" >&2
    done < "$GO_TEST_LEFT_OUT_TESTS"
    if [ "$left" -gt 0 ]; then
      still=$(printf '%s\n' "$names" "$own_names" | tr '|' '\n' | awk 'NF' | grep -cvxF -f - "$here" || true)
      if [ "$still" = 0 ]; then
        echo "wrapper.sh: $stored_target: every test that would run is left out, so the inner does not start" >&2
        exit 0
      fi
      pattern="^(${own_names:+$own_names|}$names)\$"
      if [ -z "$own_skip" ]; then
        set -- -test.skip "$pattern" "$@"
      else
        count=$# done=0
        while [ "$count" -gt 0 ]; do
          arg=$1
          shift
          count=$((count - 1))
          case $done:$arg in
            0:--|0:-) done=1 ;;
            0:-test.skip|0:--test.skip) set -- "$@" "$arg" "$pattern"; shift; count=$((count - 1)); done=1; continue ;;
            0:-test.skip=*|0:--test.skip=*) set -- "$@" "${arg%%=*}=$pattern"; done=1; continue ;;
          esac
          set -- "$@" "$arg"
        done
      fi
      zero_case="no case ran of the $still tests that no stored pass holds"
    fi
  fi
fi

if [ -z "$native" ] && [ -n "${LEGION_DEADLINE_END:-}" ]; then
  left=$((LEGION_DEADLINE_END - $(date +%s) - 1))
  export TEST_TIMEOUT=$((left > 0 ? left : 1))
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

record=$outputs/casecap/go-cases.jsonl
if [ -n "$native" ]; then
  record=$outputs/casecap/go-$$.jsonl
fi
[ ! -e "$record" ] || case_error "$target: stale report $record"
ran='' recorded=''
# A record is left only where the inner and every judgment after it passed: any other end takes the record away.
drop_record() { [ -z "$ran" ] || [ -n "$recorded" ] || rm -rf "$outputs/record"; }
if [ -n "$recorder" ]; then
  trap drop_record EXIT
  ran=$outputs/record/ran
  mkdir -p "$ran" && cp "$own_args" "$outputs/record/args" && "$recorder" ready "$ran" ||
    case_error "$target: the record's directory $ran could not be made ready"
fi
record_answers() {
  [ -n "$ran" ] || return 0
  exec_root=${runfiles%%/bazel-out/*}
  "$recorder" compose -ran "$ran" -out "$outputs/record/answers.json" -start "$PWD" -args "$outputs/record/args" \
    "runfiles=$runfiles" "tmp=${TEST_TMPDIR:-}" "exec=$exec_root" ||
    case_error "$target: the record's answers could not be written"
  recorded=1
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
  elif [ -n "$ran" ]; then
    LEGION_RAN_DIR=$ran LEGION_GO_CASE_RECORD=$record GO_TEST_WRAP=1 "$inner" "$@"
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
  if [ -z "$ran" ]; then
    if [ -n "$shard_filter" ] || [ -n "$zero_case" ]; then
      check_case_records
      exit $?
    fi
    exec "$checker" --runner go --target "$target" --caps "$caps" --records "$record"
  fi
  # With a record: every judgment first, so that only a pass leaves a record.
  if [ -n "$shard_filter" ] || [ -n "$zero_case" ]; then
    check_case_records
  else
    "$checker" --runner go --target "$target" --caps "$caps" --records "$record"
  fi
  record_answers
  exit 0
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
record_answers
