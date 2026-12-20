#!/usr/bin/env bash
# The tests and run targets of the daemon cores' Lean copies (cores.bzl, lean_cores), run under
# with-tools.sh with the declared lean, lake and go first on PATH; LEANCORES is leancores, which
# reads the entries and the runs, and FUZZ_BINARY, for entry and fuzz, the test binary of the
# entry's fuzz package built with coverage instrumentation (cores.bzl's lean_fuzz_binary), which
# every fuzz run runs. A run target's launcher (compare.sh) gives it the variables `bazel test`
# gives a test: TEST_SRCDIR, TEST_TMPDIR, TEST_TIMEOUT and TEST_UNDECLARED_OUTPUTS_DIR.
#
# entry, harness, fixed-seed, seeded and fuzz run the Go test binaries lean_go_tests built with the
# tag leancopy, each linked with its entry's archive. Each runs from its package's directory of a
# copy of the runfiles tree in real, writable files, which holds the Lake project with the build of
# each of the entry's modules (their lean_module targets), so the `lake build` each TestLean_ test
# runs (leanlink's Theorems) finds every module built and writes only in the copy. go tool
# test2json reads each binary's -test.v=test2json output into the events go test -json gives.
# - entry: the entry's limit is the target's deadline; the binaries run, and the entry's fuzz target
#   (go.fuzz) fuzzes for 60 s with no failure beside them; `leancores verdict` holds the run to the
#   entry (each test it names passed by a pass event of its own with no fail or skip, so a
#   TestLean_ test whose function is gone fails; each package passed a test; every package is one
#   of go.packages and every pattern has a package); and the run ends within the limit.
# - harness: the binaries run, and `leancores verdict` holds them to the harness's go.packages.
# - fixed-seed: the fixed-seed test: the binaries but their TestLean_ tests over the seeds from
#   <base> to <base>+<count>-1 (LEANCOPY_SEED, LEANCOPY_COUNT), which must all agree, with every
#   fuzz target's corpus (testdata/fuzz/<target>/, where a finding of a run target is kept); then
#   the control: <test>, the core's seed comparison, over <base> alone with LEANCOMPARE_PLANT=1,
#   which plants one difference, must report it.
# - seeded: the fresh-seed comparison, the run target <core>_seeded_compare: the binaries but their
#   TestLean_ tests over seeds from this run's clock (LEANCOPY_SEED, unless given) for 20 minutes
#   (LEANCOPY_DURATION, unless given or LEANCOPY_COUNT is); the seeds that fail are kept in
#   failures.txt in the outputs directory (LEANCOPY_FAILURES).
# - fuzz: the fuzz run target <core>_fuzz_compare: the entry's fuzz target for 30 minutes
#   (LEANCOMPARE_FUZZTIME, unless given) with four workers; a failing input is kept in the outputs
#   directory.
# - models: the model entries' modules are built (their lean_module targets are this test's data);
#   no model entry at all fails, as UNKNOWN: no model was built.
# fixed-seed, seeded and fuzz end with one line on stdout, the last, which INFRA-6532's off-box kit
# reads with the exit status:
#   leancompare: target=<name> seeds=<n> differences=<k> first_seed=<s> last_seed=<e> seconds=<t>
# where <name> is LEANCOMPARE_TARGET, seeds the seeds compared (a fuzz run: the executions the
# engine reports), differences the seeds at which Go and the copy differ, and first_seed and
# last_seed the range that LEANCOPY_SEED=<s> LEANCOPY_COUNT=<n> runs again (a fuzz run: the failing
# seed, or none). The run exits non-zero on a difference, on any other failure, and when it
# compared no seed.
#
# Usage (the target's args):
#   entry-test.sh entry <deadline seconds> <entry> <binary>...
#   entry-test.sh fixed-seed <base> <count> <test> <entry> <binary>...
#   entry-test.sh (harness | seeded | fuzz) <entry> <binary>...
#   entry-test.sh models <module>...
# Each path is a runfile's path below the runfiles root.
set -euo pipefail

usage='usage: entry-test.sh (entry <deadline> | fixed-seed <base> <count> <test> | harness | seeded | fuzz) <entry> <binary>... | models <module>...'
lean_package=packages/daemon/internal/core/lean
start=$(date +%s)
mode=${1:?$usage}
shift
case $mode in
  models)
    # No model entry means no model was built: that is no pass.
    (($#)) || { echo "UNKNOWN: no model entry under $lean_package/entries/models, so no model was built" >&2; exit 1; }
    echo "each model entry's modules built (their lean_module targets, this test's data): $*"
    exit 0
    ;;
  entry) deadline=${1:?$usage}; shift ;;
  fixed-seed)
    fixed_base=${1:?$usage} fixed_count=${2:?$usage} fixed_test=${3:?$usage}
    shift 3
    deadline=${TEST_TIMEOUT:?Bazel sets TEST_TIMEOUT}
    ;;
  harness | seeded | fuzz) deadline=${TEST_TIMEOUT:?Bazel sets TEST_TIMEOUT, and compare.sh for a run target} ;;
  *) echo "$usage" >&2; exit 2 ;;
esac
leancores=$TEST_SRCDIR/${LEANCORES:?cores.bzl names leancores in LEANCORES}
entry=$TEST_SRCDIR/${1:?$usage}
shift
binaries=("$@")
id=$(basename "$entry" .json)
((${#binaries[@]})) || { echo "UNKNOWN: no Go test binary to run, so no test of $id ran" >&2; exit 1; }

limit_seconds= fuzz_package= fuzz_target=
if [ "$mode" != harness ]; then
  IFS=$'\t' read -r limit_seconds fuzz_package fuzz_target < <("$leancores" info "$entry") ||
    { echo "FAIL: leancores info could not read $id" >&2; exit 1; }
fi
if [ "$mode" = entry ] && ((limit_seconds != deadline)); then
  echo "FAIL: entry $id's limit is $limit_seconds s, and its test's deadline is $deadline s: make them one (cores.bzl's _ENTRY_DEADLINE sets the deadline tag and the timeout)" >&2
  exit 1
fi

# The runfiles tree of the binaries, in real files: the Lake project with its modules' builds,
# writable, where lake keeps its lock, and each binary's package directory without the binary.
root=$TEST_TMPDIR/runfiles
mkdir -p "$root/_main/$lean_package"
cp -RL "$TEST_SRCDIR/_main/$lean_package/." "$root/_main/$lean_package/"
packages=()
for binary in "${binaries[@]}"; do
  directory=${binary%/*}
  package=${directory%/*}
  packages+=("${package#_main/}")
  [ -d "$root/$package" ] && continue
  mkdir -p "$root/$package"
  tar -C "$TEST_SRCDIR/$package" -chf - --exclude="./${directory##*/}" . | tar -C "$root/$package" -xf -
done
chmod -R u+w "$root"

# Each binary at once, as go test runs packages at once; a TestLean_ test's lake build waits on
# another's lock in the one project copy. The run's own environment, but for the runfiles root the
# binary changes to its package's directory of (TEST_SRCDIR, as Bazel runs it), and no report of
# its own (XML_OUTPUT_FILE: the target's test.xml is this script's). LEGION_LEAN_EXPECTED=1 tells
# each binary that this run expects its Lean copy (leanlink.Expected), so a comparison in a binary
# linked without it fails instead of skipping.
events=$TEST_TMPDIR/events
mkdir -p "$events"
remaining=$((deadline - ($(date +%s) - start)))
run() { # <index of the binary> <output name> <argument>...: the binary, from its package's directory
  run_binary "${binaries[$1]}" "$@"
}
run_env=() # more VAR=value pairs for the binary run_binary starts
run_binary() { # <binary> <index of the binary of its package> <output name> <argument>...
  local binary=$1 index=$2 name=$3 status=0
  shift 3
  (
    cd "$root/_main/${packages[$index]}"
    env -u XML_OUTPUT_FILE -u RUNFILES_MANIFEST_FILE TEST_SRCDIR="$root" RUNFILES_DIR="$root" LEGION_LEAN_EXPECTED=1 \
      GO_TEST_RUN_FROM_BAZEL=1 GO_TEST_WRAP=0 "${run_env[@]}" "$TEST_SRCDIR/$binary" \
      -test.timeout="${remaining}s" "$@" > "$events/$name.out" 2>&1
  ) || status=$?
  echo "$status" > "$events/$name.status"
}
fuzz_index=
for index in "${!binaries[@]}"; do
  [ "${packages[$index]}" != "$fuzz_package" ] || fuzz_index=$index
done
fuzz() { # <fuzz time> <workers>: the entry's fuzz target, in the binary built with coverage
  # instrumentation (FUZZ_BINARY, cores.bzl's lean_fuzz_binary), from its package's directory.
  # The workers are given, and GOMAXPROCS with them: by default the engine starts a worker, each a
  # process with the Lean runtime, for every CPU Go counts, and Go counts the machine's CPUs where a
  # cgroup grants fewer (288 workers on a box whose cpu.max grants 8, which filled its 24 GiB and
  # stalled the 30 minutes' run at 28).
  local time=$1 workers=$2
  local run_env=("GOMAXPROCS=$workers")
  run_binary "${FUZZ_BINARY:?cores.bzl names the instrumented fuzz binary in FUZZ_BINARY}" "$fuzz_index" fuzz \
    -test.run '^$' -test.fuzz "^$fuzz_target\$" -test.fuzztime "$time" -test.parallel "$workers" \
    -test.fuzzcachedir "$TEST_TMPDIR/fuzzcache"
}
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR/outputs}
mkdir -p "$outputs"
case $mode in
  entry | harness)
    for index in "${!binaries[@]}"; do run "$index" "$index" -test.v=test2json & done
    # The entry's fuzz target for 60 s, beside the tests, as ci-job-lean-cores' ci depth fuzzed it,
    # with two workers, so the tests keep the cores (with a worker for every CPU Go counted,
    # step_daemon_test's checks took 279 s of their 300, from 191).
    [ "$mode" != entry ] || [ -z "$fuzz_index" ] || fuzz 60s 2 &
    ;;
  fixed-seed | seeded)
    # The fixed seeds, or seeds of this run's own: a failing seed is printed and kept, so it runs
    # again by hand, and becomes a fixed seed as cores.bzl says. A count, where given, runs that
    # many seeds instead of running for a time, which is how the leancompare line's range runs again.
    if [ "$mode" = fixed-seed ]; then
      export LEANCOPY_SEED=$fixed_base LEANCOPY_COUNT=$fixed_count
    else
      export LEANCOPY_SEED=${LEANCOPY_SEED:-$(date +%s)}
    fi
    # The Go tests refuse LEANCOPY_COUNT beside LEANCOPY_DURATION, so a count unsets a duration the
    # caller's environment holds.
    if [ -n "${LEANCOPY_COUNT:-}" ]; then unset LEANCOPY_DURATION; else export LEANCOPY_DURATION=${LEANCOPY_DURATION:-20m}; fi
    # The Go tests append to the file: one an earlier run left in the same outputs directory
    # (LEANCOMPARE_OUTPUTS given twice) would count as this run's differences.
    export LEANCOPY_FAILURES=$outputs/failures.txt
    rm -f "$LEANCOPY_FAILURES"
    echo "LEANCOPY_SEED=$LEANCOPY_SEED LEANCOPY_COUNT=${LEANCOPY_COUNT:-} LEANCOPY_DURATION=${LEANCOPY_DURATION:-}"
    for index in "${!binaries[@]}"; do run "$index" "$index" -test.v=test2json -test.skip '^TestLean_' & done
    ;;
  # Four workers on any box, the CPUs of the hosted runner the daily run takes: each worker is a
  # process with the Lean runtime, and one for each CPU a large box reports (nproc reads 288 on a
  # dev box with no CPU limit) fills its memory and stalls the run.
  fuzz) [ -z "$fuzz_index" ] || fuzz "${LEANCOMPARE_FUZZTIME:-30m}" 4 & ;;
esac
wait

failed=0
all=$events/all.jsonl
: > "$all"
for index in "${!binaries[@]}"; do
  [ -f "$events/$index.status" ] || continue
  package=${packages[$index]}
  (cd "$TEST_TMPDIR" && GOTOOLCHAIN=local go tool test2json -t -p "$package" < "$events/$index.out") > "$events/$index.jsonl"
  echo "=== $package"
  "$leancores" output "$events/$index.jsonl"
  cat "$events/$index.jsonl" >> "$all"
  read -r status < "$events/$index.status"
  if ((status != 0)); then
    echo "FAIL: the tests of $package exited $status" >&2
    failed=1
  fi
done

if [ "$mode" = entry ] || [ "$mode" = fuzz ]; then
  if [ -z "$fuzz_index" ]; then
    echo "FAIL: entry $id fuzzes $fuzz_target in $fuzz_package, and its target runs no binary of that package" >&2
    failed=1
  else
    echo "=== $fuzz_package -fuzz ^$fuzz_target\$"
    cat "$events/fuzz.out"
    read -r status < "$events/fuzz.status"
    if ((status != 0)); then
      echo "FAIL: $fuzz_target exited $status" >&2
      # The engine writes a failing input it found under testdata/fuzz; a failing f.Add entry gets none.
      cp -R "$root/_main/$fuzz_package/testdata/fuzz/$fuzz_target" "$outputs/" 2> /dev/null || true
      failed=1
    fi
  fi
fi

if [ "$mode" = entry ] || [ "$mode" = harness ]; then
  "$leancores" verdict "$entry" "$all" "${packages[@]}" || failed=1
fi
if [ "$mode" = entry ]; then
  elapsed=$(($(date +%s) - start))
  echo "$elapsed s from the first check to the last, limit $limit_seconds s"
  if ((elapsed > limit_seconds)); then
    echo "FAIL: entry $id's checks took $elapsed s, past its limit of $limit_seconds s" >&2
    failed=1
  fi
fi

# seeds_of: the range the core's seed comparison reports (its `leancopy seeds: first=<s>
# count=<n>` line, one in the run's binaries), as "<s> <n>"; nothing where no binary, or more than
# one, reports it.
seeds_of() {
  local lines
  lines=$(grep -h -o 'leancopy seeds: first=[0-9]* count=[0-9]*' "$events"/[0-9]*.out || true)
  [ -n "$lines" ] && [ "$(wc -l <<< "$lines")" -eq 1 ] || return 0
  sed -E 's/.*first=([0-9]+) count=([0-9]+)/\1 \2/' <<< "$lines"
}
# differences_in <failures file>: the seeds the file names, once each, in the order of their numbers.
differences_in() {
  [ ! -s "$1" ] || sort -n -u "$1"
}
# report <seeds> <differences> <first seed> <last seed>: the run's verdict, the line the kit reads,
# last on stdout, and the exit status, non-zero on a difference, any other failure or no seed.
report() {
  local seeds=$1 differences=$2 first=$3 last=$4
  if ((seeds == 0)); then
    echo "FAIL: $id: the run compared no seed, so it shows no agreement" >&2
    failed=1
  fi
  if ((differences > 0)); then
    echo "FAIL: $id: Go and its Lean copy differ at $differences seed(s), kept in $outputs" >&2
    failed=1
  fi
  # The target: compare.sh names a run target's; Bazel names a test's in TEST_TARGET, its label.
  local target=${LEANCOMPARE_TARGET:-${TEST_TARGET:-$id}}
  echo "leancompare: target=${target##*:} seeds=$seeds differences=$differences first_seed=$first last_seed=$last seconds=$(($(date +%s) - start))"
  exit "$failed"
}
case $mode in
  fixed-seed | seeded)
    read -r first count < <(seeds_of) || true
    first=${first:-$LEANCOPY_SEED} count=${count:-0}
    found=$(differences_in "$LEANCOPY_FAILURES")
    for seed in $found; do echo "difference at seed $seed (LEANCOPY_SEED=$seed LEANCOPY_COUNT=1 runs it again)" >&2; done
    if [ "$mode" = fixed-seed ]; then
      if ((count != fixed_count)); then
        echo "FAIL: $id: the seed comparison reported $count seeds from $first, not the $fixed_count from $fixed_base this test fixes" >&2
        failed=1
      fi
      # The control: the core's seed comparison over the first seed with one difference planted
      # must report that seed, or this test could not fail on a difference. Its output is
      # control-<index>.out beside the binaries'.
      control=$TEST_TMPDIR/control
      mkdir -p "$control"
      run_env=(LEANCOMPARE_PLANT=1 "LEANCOPY_SEED=$fixed_base" LEANCOPY_COUNT=1 "LEANCOPY_FAILURES=$control/failures.txt")
      for index in "${!binaries[@]}"; do run "$index" "control-$index" -test.run "$fixed_test"; done
      planted=$(differences_in "$control/failures.txt")
      if [ "$planted" = "$fixed_base" ]; then
        echo "control: the planted difference at seed $fixed_base was reported ($fixed_test, LEANCOMPARE_PLANT=1)"
      else
        echo "FAIL: $id: with one difference planted at seed $fixed_base, $fixed_test reported [${planted//$'\n'/ }]: the comparison cannot fail on a difference" >&2
        cat "$events"/control-*.out >&2
        failed=1
      fi
    fi
    # No arithmetic on a range of no seed: its first seed is LEANCOPY_SEED as given, which may be
    # no number at all.
    last=$first
    ((count == 0)) || last=$((first + count - 1))
    report "$count" "$(wc -w <<< "$found")" "$first" "$last"
    ;;
  fuzz)
    executions=$(grep -o 'execs: [0-9]*' "$events/fuzz.out" 2> /dev/null | tail -n 1 | grep -o '[0-9]*$' || true)
    read -r status < "$events/fuzz.status" || status=1
    seed=none differences=0
    if ((status != 0)); then
      seed=$(sed -n '/--- FAIL/,$p' "$events/fuzz.out" | grep -E -o -m 1 'seed [0-9]+' | grep -o '[0-9]*$' || true)
      seed=${seed:-none}
      # A difference is an input the engine kept or a seed a comparison named. A run that failed
      # with neither (its timeout, a crash before it fuzzed) failed, and found no difference.
      if [ "$seed" != none ] ||
        grep -q -e 'Failing input written to ' -e 'failure while testing seed corpus entry: ' "$events/fuzz.out" 2> /dev/null; then
        differences=1
        # The failing seed as the corpus file that makes it a fixed seed, kept beside any input the
        # engine wrote: Go writes no file for a failing f.Add entry, so without this the run would
        # keep nothing to commit.
        if [ "$seed" != none ]; then
          mkdir -p "$outputs/$fuzz_target"
          printf 'go test fuzz v1\nuint64(%s)\n' "$seed" > "$outputs/$fuzz_target/seed-$seed"
        fi
        n=${seed/#none/<n>}
        kept="it kept no input"
        [ -z "$(ls -A "$outputs/$fuzz_target" 2> /dev/null)" ] || kept="its input is kept in $outputs/$fuzz_target"
        echo "difference at seed $seed: $kept; as a fixed seed it is the file $fuzz_package/testdata/fuzz/$fuzz_target/seed-$n holding 'go test fuzz v1' and 'uint64($n)'" >&2
      else
        echo "FAIL: $id: the fuzz run exited $status and kept no failing input, so it failed without finding a difference" >&2
      fi
    fi
    report "${executions:-0}" "$differences" "$seed" "$seed"
    ;;
esac
exit "$failed"
