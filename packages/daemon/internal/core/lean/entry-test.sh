#!/usr/bin/env bash
# Run the daemon cores' Lean comparisons under the declared Lean, Lake and Go tools.
# LEANCORES reads the entries and verdicts. Only the explicit fuzz command uses FUZZ_BINARY,
# the coverage-instrumented Go test binary. compare.sh supplies the test environment for bazel run.
#
# The Go binaries run from a writable copy of their runfiles, with the entry's Lean archive linked.
# - entry: run the named tests with fixed seeds and require a pass for each file in the checked-in
#   fuzz corpus, without generating new inputs.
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

limit_seconds='' fuzz_package='' fuzz_target=''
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

corpus=()
if [ "$mode" != harness ]; then
  corpus_dir=$root/_main/$fuzz_package/testdata/fuzz/$fuzz_target
  # An entry may declare corpus files here instead of adding data to the Go package's own test.
  replay_dir=$root/_main/$lean_package/replay/$id
  shopt -s nullglob
  if [ -d "$replay_dir" ]; then
    mkdir -p "$corpus_dir"
    for input in "$replay_dir/"*; do
      destination=$corpus_dir/${input##*/}
      if [[ -e $destination || -L $destination ]]; then
        printf 'FAIL: duplicate replay filename %s: %s and %s\n' "${input##*/}" "$input" "$destination" >&2
        exit 1
      fi
      cp -- "$input" "$destination"
    done
  fi
  corpus=("$corpus_dir/"*)
  shopt -u nullglob
  ((${#corpus[@]})) || { echo "FAIL: no checked-in replay corpus for $fuzz_package/$fuzz_target" >&2; exit 1; }
fi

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
  local -a command=("$TEST_SRCDIR/$binary") case_env=(GO_TEST_WRAP=0)
  shift 3
  case "$mode:$name" in
    fixed-seed:control-*) ;; # Negative control, not a case of the public target.
    entry:*|harness:*|fixed-seed:*)
      command=("$TEST_SRCDIR/${LEAN_GO_WRAPPER:?cores.bzl declares the Go wrapper}" "${command[@]}")
      case_env=("LEGION_GO_CASE_RUNFILES=$TEST_SRCDIR" "LEGION_GO_CASE_EVENTS=$events/$name.jsonl"
        "LEGION_GO_CASE_EVENT_PACKAGE=${packages[$index]}")
      ;;
  esac
  (
    cd "$root/_main/${packages[$index]}"
    env -u XML_OUTPUT_FILE -u RUNFILES_MANIFEST_FILE -u LEANCOPY_SEED -u LEANCOPY_DURATION \
      -u LEANCOPY_COUNT -u LEANCOPY_FAILURES -u LEANCOMPARE_PLANT \
      TEST_SRCDIR="$root" RUNFILES_DIR="$root" LEGION_LEAN_EXPECTED=1 \
      GO_TEST_RUN_FROM_BAZEL=1 "${case_env[@]}" "${run_env[@]}" "${command[@]}" \
      -test.timeout="${remaining}s" "$@" > "$events/$name.out" 2>&1
  ) || status=$?
  echo "$status" > "$events/$name.status"
}
fuzz_index=
for index in "${!binaries[@]}"; do
  [ "${packages[$index]}" != "$fuzz_package" ] || fuzz_index=$index
done
if [ "$mode" != harness ] && [ -z "$fuzz_index" ]; then
  echo "FAIL: entry $id names $fuzz_target in $fuzz_package, and its target runs no binary of that package" >&2
  exit 1
fi
fuzz() { # <fuzz time> <workers>: the entry's fuzz target, in the binary built with coverage
  # instrumentation (FUZZ_BINARY, cores.bzl's lean_fuzz_binary), from its package's directory.
  # The workers are given, and GOMAXPROCS with them: by default the engine starts a worker, each a
  # process with the Lean runtime, for every CPU Go counts, and Go counts the machine's CPUs where a
  # cgroup grants fewer (288 workers on a box whose cpu.max grants 8, which filled its 24 GiB and
  # stalled the 30 minutes' run at 28).
  local time=$1 workers=$2
  local run_env=("GOMAXPROCS=$workers")
  if [ -n "${LEANCOMPARE_PLANT:-}" ]; then
    run_env+=("LEANCOMPARE_PLANT=$LEANCOMPARE_PLANT")
  fi
  run_binary "${FUZZ_BINARY:?cores.bzl names the instrumented fuzz binary in FUZZ_BINARY}" "$fuzz_index" fuzz \
    -test.run '^$' -test.fuzz "^$fuzz_target\$" -test.fuzztime "$time" -test.parallel "$workers" \
    -test.fuzzcachedir "$TEST_TMPDIR/fuzzcache"
}
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR/outputs}
mkdir -p "$outputs"
case $mode in
  entry | harness)
    for index in "${!binaries[@]}"; do run "$index" "$index" & done
    ;;
  fixed-seed | seeded)
    if [ "$mode" = fixed-seed ]; then
      seed=$fixed_base count=$fixed_count
    else
      seed=${LEANCOPY_SEED:-$(date +%s)} count=${LEANCOPY_COUNT:-}
    fi
    failures=$outputs/failures.txt
    rm -f "$failures"
    run_env=("LEANCOPY_SEED=$seed" "LEANCOPY_FAILURES=$failures")
    if [ -n "$count" ]; then
      run_env+=("LEANCOPY_COUNT=$count")
    else
      run_env+=("LEANCOPY_DURATION=${LEANCOPY_DURATION:-20m}")
    fi
    if [ "$mode" = seeded ] && [ -n "${LEANCOMPARE_PLANT:-}" ]; then
      run_env+=("LEANCOMPARE_PLANT=$LEANCOMPARE_PLANT")
    fi
    printf '%s\n' "${run_env[@]}"
    args=(-test.skip '^TestLean_')
    [ "$mode" = fixed-seed ] || args+=(-test.v=test2json)
    for index in "${!binaries[@]}"; do run "$index" "$index" "${args[@]}" & done
    ;;
  # Each worker starts its own Lean runtime. Do not size the pool from the host CPU count.
  fuzz) fuzz "${LEANCOMPARE_FUZZTIME:-30m}" 4 ;;
esac
wait

failed=0
all=$events/all.jsonl
: > "$all"
for index in "${!binaries[@]}"; do
  [ -f "$events/$index.status" ] || continue
  package=${packages[$index]}
  if [ "$mode" = seeded ]; then
    (cd "$TEST_TMPDIR" && GOTOOLCHAIN=local go tool test2json -t -p "$package" < "$events/$index.out") > "$events/$index.jsonl"
  fi
  if [ ! -s "$events/$index.jsonl" ]; then
    echo "FAIL: the Go converter wrote no events for $package" >&2
    cat "$events/$index.out" >&2
    failed=1
    continue
  fi
  echo "=== $package"
  "$leancores" output "$events/$index.jsonl"
  cat "$events/$index.jsonl" >> "$all"
  read -r status < "$events/$index.status"
  if ((status != 0)); then
    echo "FAIL: the tests of $package exited $status" >&2
    failed=1
  fi
done

if [ "$mode" = fuzz ]; then
  read -r status < "$events/fuzz.status"
  if ((status != 0)); then
    declare -A checked_in=()
    for input in "${corpus[@]}"; do checked_in["$input"]=1; done
    new_inputs=()
    for input in "$corpus_dir/"*; do
      if [ -f "$input" ] && [ -z "${checked_in[$input]+x}" ]; then
        new_inputs+=("$input")
      fi
    done
    if ((${#new_inputs[@]})); then
      mkdir -p "$outputs/$fuzz_target"
      cp "${new_inputs[@]}" "$outputs/$fuzz_target/"
    else
      echo "No new reproducer was written; see the fuzz output for the error." >&2
    fi
    echo "FAIL: $fuzz_target exited $status" >&2
    failed=1
  fi
  echo "=== $fuzz_package -fuzz ^$fuzz_target\$"
  cat "$events/fuzz.out"
fi

if [ "$mode" = entry ] || [ "$mode" = harness ]; then
  replay=()
  if [ "$mode" = entry ]; then
    replay=(--replay)
    for input in "${corpus[@]}"; do replay+=("${input##*/}"); done
  fi
  "$leancores" verdict "$entry" "$all" "${packages[@]}" "${replay[@]}" || failed=1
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
    first=${first:-$seed} count=${count:-0}
    found=$(differences_in "$failures")
    for seed in $found; do echo "difference at seed $seed (LEANCOPY_SEED=$seed LEANCOPY_COUNT=1 runs it again)" >&2; done
    if [ "$mode" = fixed-seed ]; then
      if ((count != fixed_count || first != fixed_base)); then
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
