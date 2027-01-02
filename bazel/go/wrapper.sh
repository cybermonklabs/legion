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
# LEGION_GO_TARGET_ARG_COUNT counts the target's arguments after <inner>. The caller's
# arguments follow them. The caller's -test.run, or the inclusion from --test_filter when
# no -test.run is given, narrows the target's -test.run and --tagged selection.
# An owned subtest selector can name one literal parent and child, as the Roleservice parts do.
# Exclusions from the target, the caller and --test_filter apply together.
# A nonempty inclusion must match a top-level name declared by the binary across all shards.
# When all such names are outside the target's selection, the wrapper can write an empty
# case record and check its cap. With --check it runs the binary and passes the proof of
# disjoint selection to the check. Checks that require specific cases still reject their absence.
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

flag_kind() {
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
      if [ -z "$read_help" ]; then
        read_help=1
        flag_help=$(GO_TEST_WRAP=0 GORACE="$list_race" env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX \
          "$inner" -help 2>&1) || :
      fi
      kind=$(printf '%s\n' "$flag_help" | awk -v flag="-$1" '
        $1 == flag && /^  -/ { print (NF == 1 ? "bool" : "value"); exit }
      ') ;;
  esac
}

# Scan the same prefix that flag.Parse reads, including a flag's value when it looks like a
# terminator. Use that prefix for both ownership and insertion.
scan_flags() {
  flag_end=0 read_help='' must_run='' list_mode='' extra_tests=''
  own_run='' own_run_flag='' own_skip='' own_skip_flag=''
  caller_run='' caller_run_flag='' caller_skip='' caller_skip_flag=''
  while [ "$#" -gt 0 ]; do
    case $1 in --|-|[!-]*|'') break ;; esac
    name=${1#-} name=${name#-}
    width=1
    case $name in
      -*|=*) must_run=1; break ;;
      *=*) value=${name#*=} name=${name%%=*} ;;
      *)
        flag_kind "$name"
        case $kind in
          bool) value=true ;;
          value)
            if [ "$#" -lt 2 ]; then must_run=1; break; fi
            value=$2 width=2 ;;
          *) must_run=1; break ;;
        esac ;;
    esac
    case $name in
      test.run)
        if [ "$flag_end" -lt "$own_count" ]; then
          own_run=$value own_run_flag=1
        else
          caller_run=$value caller_run_flag=1
        fi ;;
      test.skip)
        if [ "$flag_end" -lt "$own_count" ]; then
          own_skip=$value own_skip_flag=1
        else
          caller_skip=$value caller_skip_flag=1
        fi ;;
      test.list) list_mode=$value ;;
      test.bench|test.fuzz) must_run=1; extra_tests=$extra_tests$value ;;
      test.v)
        case $value in true|false|test2json) ;; *) must_run=1 ;; esac ;;
      test.paniconexit0)
        case $value in 1|t|T|TRUE|true|True|0|f|F|FALSE|false|False) ;; *) must_run=1 ;; esac ;;
      *) must_run=1 ;;
    esac
    shift "$width"
    flag_end=$((flag_end + width))
  done
}

# Match strings.Split and strings.Join in rules_go, including empty fields at either end.
bazel_filter=${TESTBRIDGE_TEST_ONLY:-}
bazel_run='' bazel_skip='' bazel_run_flag='' bazel_skip_flag=''
remaining=$bazel_filter
if [ -n "$remaining" ]; then
  while :; do
    entry=${remaining%%,*}
    case $entry in
      -*) bazel_skip=$bazel_skip${bazel_skip_flag:+|}${entry#-}; bazel_skip_flag=1 ;;
      *) bazel_run=$bazel_run${bazel_run_flag:+|}$entry; bazel_run_flag=1 ;;
    esac
    case $remaining in *,*) remaining=${remaining#*,} ;; *) break ;; esac
  done
fi

if [ -n "$tag" ]; then
  if ! pattern=$("$tagged_tests" --tag "$tag" "$package"); then
    echo "wrapper.sh: tagged-tests refused the tests of $package tagged $tag, so no test ran" >&2
    exit 1
  fi
  set -- -test.run "$pattern" "$@"
  own_count=$((own_count + 2))
fi

list_race=${GORACE:+$GORACE }atexit_sleep_ms=0
scan_flags "$@"

run_filter=$caller_run run_flag=$caller_run_flag selected_by="-test.run $caller_run"
add_run='' add_run_flag=''
if [ -z "$run_flag" ] && [ -n "$bazel_run_flag" ]; then
  run_filter=$bazel_run run_flag=1 selected_by="--test_filter $bazel_filter"
  if [ -n "$own_run_flag" ]; then add_run=$bazel_run add_run_flag=1; fi
fi

shard_filter=''
if [ -n "$shards" ] && [ -z "$list_mode" ] && [ -n "$run_filter" ]; then
  shard_filter=$run_filter
fi

zero_case=''
if [ -z "$shards" ] && [ "${TEST_TOTAL_SHARDS:-0}" -le 1 ] 2>/dev/null; then
  selector=$run_filter skipped=''
  if [ -z "$run_flag" ]; then selector=$own_run; fi
  if [ -z "$caller_run_flag" ] && [ -n "$bazel_run" ]; then selector=$bazel_filter; fi
  if [ -n "$caller_skip" ]; then
    skipped="-test.skip $caller_skip"
  elif [ -n "$own_skip" ]; then
    skipped="-test.skip $own_skip"
  elif [ -n "$bazel_skip" ]; then
    skipped="--test_filter $bazel_filter"
  fi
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

# Go splits run and skip at unescaped / and | outside brackets and parentheses.
# List mode matches the first level and compiles the rest in a branch that cannot match a name.
# For a merged skip, try shorter alternatives first. Go stops at the first match, even a
# partial match, so a longer alternative must not hide a complete exclusion.
go_pattern() {
  awk '
    function piece_done(    part) {
      part = piece
      gsub(/[[:space:]]/, "_", part)
      if (depth == 1) {
        head = part
      } else {
        suffix = suffix (suffix == "" ? "" : "|") "(" part ")"
      }
      piece = ""
    }
    function branch_done(    branch) {
      if (mode == "list") {
        heads = heads (branches++ ? "|" : "") "(" head ")"
      } else if (mode == "skip") {
        branch = substr(pattern, start, at - start)
        skips[depth] = (seen[depth]++ ? skips[depth] "|" : "") branch
      }
      if (depth > deepest) deepest = depth
      depth = 1
      start = at + 1
    }
    BEGIN {
      mode = ARGV[1]
      for (input = 2; input < ARGC; input++) {
        pattern = ARGV[input]
        if (mode == "skip" && pattern == "") continue
        start = depth = 1
        brackets = parens = 0
        for (at = 1; at <= length(pattern); at++) {
          char = substr(pattern, at, 1)
          if (char == "\\") {
            piece = piece substr(pattern, at, 2)
            at++
            continue
          }
          if (char == "[") brackets++
          if (char == "]" && brackets > 0) brackets--
          if (char == "(" && brackets == 0) parens++
          if (char == ")" && brackets == 0) parens--
          if (brackets == 0 && parens == 0 && (char == "/" || char == "|")) {
            piece_done()
            if (char == "/") depth++
            else branch_done()
          } else {
            piece = piece char
          }
        }
        at = length(pattern) + 1
        piece_done()
        branch_done()
      }
      if (mode == "depth") {
        print deepest
      } else if (mode == "list") {
        projection = branches == 1 ? head : heads
        if (projection == "") projection = "."
        print projection (suffix == "" ? "" : "|(^$.)(" suffix ")")
      } else {
        for (level = 1; level <= deepest; level++)
          if (seen[level]) printf "%s%s", written++ ? "|" : "", skips[level]
        printf "\n"
      }
      exit
    }
  ' "$@"
}

list_tests() {
  pattern=$(go_pattern list "$1")
  if ! GO_TEST_WRAP=0 GORACE="$list_race" env -u TEST_TOTAL_SHARDS -u TEST_SHARD_INDEX \
    "$inner" -test.list "$pattern" > "$2.listed"; then
    echo "wrapper.sh: $target: $inner -test.list failed, so the tests that $1 selects could not be named and none ran" >&2
    exit 1
  fi
  grep -E '^(Test|Fuzz|Example)[[:alnum:]_]*$' "$2.listed" > "$2" || [ "$?" = 1 ]
}

# lines_in <names> <file> and lines_not_in <names> <file>: the lines of <file> that are, or are not,
# lines of <names>.
lines_in() { grep -Fx -f "$1" "$2" || [ "$?" = 1 ]; }
lines_not_in() { grep -Fvx -f "$1" "$2" || [ "$?" = 1 ]; }

# Keep merged lists of whole names in the form that the checked launchers use.
skip_union() {
  names='' joined='' listed=1 merged=''
  for pattern do
    [ -n "$pattern" ] || continue
    if [ -n "$joined" ]; then merged=1; fi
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
  if [ -z "$merged" ]; then
    printf '%s\n' "$joined"
  elif [ "$listed" = 1 ]; then
    printf '^(%s)$\n' "$names"
  else
    case $joined in
      */*) go_pattern skip "$@" ;;
      *) printf '%s\n' "$joined" ;;
    esac
  fi
}

# The current nested target selectors are anchored literal parent/child pairs. Exclude
# every other child of that parent so Go can still apply the caller's own nested regexp.
other_children() {
  parent=${1%%/*} child=${1#*/}
  parent=${parent#^} parent=${parent%\$}
  child=${child#^} child=${child%\$}
  case $parent in ''|*[!A-Za-z0-9_]*) return 1 ;; esac
  case $child in ''|*[!A-Za-z0-9_]*) return 1 ;; esac
  [ "$1" = "^$parent\$/^$child\$" ] || return 1
  size=${#child}
  different=".{0,$((size - 1))}|.{$((size + 1)),}" prefix=''
  while [ -n "$child" ]; do
    char=${child%"${child#?}"}
    child=${child#?}
    different="$different|${prefix}[^$char].{${#child}}"
    prefix=$prefix$char
  done
  printf '^%s$/^(%s)$\n' "$parent" "$different"
}

record=$outputs/casecap/go-cases.jsonl
if [ -n "$native" ]; then
  record=$outputs/casecap/go-$$.jsonl
fi
[ ! -e "$record" ] || case_error "$target: stale report $record"
narrow='' nested_skip='' disjoint=''
if [ -z "$list_mode" ] && [ -n "$run_flag" ] &&
  { [ -n "$own_run" ] || [ -n "$own_skip" ] ||
    { [ -n "$run_filter" ] && [ "${TEST_TOTAL_SHARDS:-0}" -gt 1 ]; }; }; then
  selection=$(mktemp -d "${TEST_TMPDIR:-$outputs}/wrapper-selection.XXXXXX")
  list_tests "$run_filter" "$selection/caller"
  if [ ! -s "$selection/caller" ] && [ -n "$run_filter" ] && [ -z "$extra_tests" ]; then
    echo "wrapper.sh: $target: ${zero_case:-no tests matched filter $run_filter}" >&2
    exit 1
  fi
  if [ -n "$own_run" ]; then
    list_tests "$own_run" "$selection/own"
    lines_in "$selection/own" "$selection/caller" > "$selection/kept"
    lines_not_in "$selection/own" "$selection/caller" > "$selection/others"
    case $own_run in
      */*)
        if [ -s "$selection/kept" ] && [ "$(go_pattern depth "$own_run")" -gt 1 ]; then
          if ! nested_skip=$(other_children "$own_run"); then
            echo "wrapper.sh: $target: cannot narrow the target's subtest selector $own_run, which must name one literal parent and child" >&2
            exit 2
          fi
        fi ;;
    esac
  else
    cp "$selection/caller" "$selection/kept"
    : > "$selection/others"
  fi
  if [ -n "$own_skip" ]; then
    list_tests "$own_skip" "$selection/own-skip"
    if [ "$(go_pattern depth "$own_skip")" = 1 ]; then
      lines_not_in "$selection/own-skip" "$selection/kept" > "$selection/kept-unskipped"
      mv "$selection/kept-unskipped" "$selection/kept"
    fi
  fi
  if [ -s "$selection/caller" ] && [ ! -s "$selection/kept" ]; then
    disjoint=1
    zero_case='' shard_filter=''
  fi
  while IFS= read -r name; do
    narrow=${narrow:+$narrow|}$name
  done < "$selection/others"
  if [ -n "$narrow" ]; then
    if [ -z "$disjoint" ]; then
      echo "wrapper.sh: $target: of the tests that $selected_by selects, the target's own -test.run $own_run leaves out $(wc -l < "$selection/others"), which -test.skip leaves out too" >&2
    fi
    narrow="^($narrow)\$"
  fi
fi
if [ -n "$disjoint" ] && [ -z "$check$must_run$caller_skip$bazel_skip" ]; then
  echo "wrapper.sh: $target: the target's own selection holds none of the tests that $selected_by selects, so no test ran" >&2
  mkdir -p "${record%/*}"
  printf '{"complete":true}\n' > "$record"
  if [ -n "${TEST_SHARD_STATUS_FILE:-}" ]; then touch "$TEST_SHARD_STATUS_FILE"; fi
  exec "$checker" --runner go --target "$target" --caps "$caps" --records "$record"
fi
skip_flag=''
if [ -z "$list_mode" ] &&
  { [ -n "$narrow$nested_skip" ] ||
    { [ -n "$own_skip" ] && [ -n "$caller_skip_flag" ]; } ||
    { [ -n "$bazel_skip" ] && [ -n "$own_skip_flag$caller_skip_flag" ]; }; }; then
  skip_flag=$(skip_union "$narrow" "$nested_skip" "$own_skip" "$caller_skip" "$bazel_skip")
fi
if [ -z "$list_mode" ] && [ -n "$add_run_flag$skip_flag" ]; then
  count=$# index=0
  for arg do
    if [ "$index" -eq "$flag_end" ]; then
      [ -z "$add_run_flag" ] || set -- "$@" -test.run "$add_run"
      [ -z "$skip_flag" ] || set -- "$@" -test.skip "$skip_flag"
    fi
    set -- "$@" "$arg"
    index=$((index + 1))
  done
  shift "$count"
  if [ "$flag_end" -eq "$count" ]; then
    [ -z "$add_run_flag" ] || set -- "$@" -test.run "$add_run"
    [ -z "$skip_flag" ] || set -- "$@" -test.skip "$skip_flag"
  fi
fi

if [ -z "$native" ] && [ -n "${LEGION_DEADLINE_END:-}" ]; then
  left=$((LEGION_DEADLINE_END - $(date +%s) - 1))
  export TEST_TIMEOUT=$((left > 0 ? left : 1))
fi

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
GO_TEST_DISJOINT_SELECTION="$disjoint" "$check" "$log" "$@" || check_status=$?
if [ "$check_status" -ne 0 ]; then
  echo "wrapper.sh: the inner passed, and its check $check failed (status $check_status) over $log" >&2
  exit "$check_status"
fi
