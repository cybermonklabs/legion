#!/usr/bin/env bash
# Run the daemon cores' Lean comparisons under the declared Lean, Lake and Go tools.
# LEANCORES reads the entries and verdicts. Only the explicit fuzz command uses FUZZ_BINARY,
# the coverage-instrumented Go test binary. compare.sh supplies the test environment for bazel run.
#
# Binaries run from a writable copy of their runfiles, linked with the entry's Lean archive.
# LEGION_LEAN_BUILT points theorem checks at Bazel's prebuilt Lean modules.
# go tool test2json converts the Go test binaries' output to events for leancores verdict.
# - entry: run the named tests with fixed seeds and require a pass for each file in the checked-in
#   fuzz corpus, without generating new inputs. Check the packages and the entry's deadline.
# - harness: the binaries run, and `leancores verdict` holds them to the harness's go.packages.
# - fixed-seed: run the Go binaries except their TestLean_ tests, comparing <count> seeds from
#   <base> and replaying the checked-in fuzz corpus. Run <test> at <base> with LEANCOMPARE_PLANT=1;
#   the control must report the planted difference.
# - seeded: skip TestLean_ and compare seeds from this run's clock (or LEANCOPY_SEED) for
#   LEANCOPY_DURATION (default 20m), or compare LEANCOPY_COUNT seeds. Save failing seeds in
#   failures.txt (LEANCOPY_FAILURES).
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

# Copy the Lean project and any module builds, then each binary's package runfiles without
# the binary itself. Go needs a writable package directory to save new fuzz inputs.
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

# Run the binaries in parallel, as go test does. Keep Bazel's report path for this wrapper, and
# set LEGION_LEAN_EXPECTED=1 so tests fail rather than skip if the Lean copy did not link.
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
    env -u XML_OUTPUT_FILE -u RUNFILES_MANIFEST_FILE -u LEANCOPY_SEED -u LEANCOPY_DURATION \
      -u LEANCOPY_COUNT -u LEANCOPY_FAILURES -u LEANCOMPARE_PLANT \
      TEST_SRCDIR="$root" RUNFILES_DIR="$root" LEGION_LEAN_EXPECTED=1 \
      LEGION_LEAN_BUILT="$root/_main/$lean_package" \
      GO_TEST_RUN_FROM_BAZEL=1 GO_TEST_WRAP=0 "${run_env[@]}" "$TEST_SRCDIR/$binary" \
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
    for index in "${!binaries[@]}"; do run "$index" "$index" -test.v=test2json & done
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
    for index in "${!binaries[@]}"; do run "$index" "$index" -test.v=test2json -test.skip '^TestLean_' & done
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
      if [ "$first" != "$fixed_base" ] || ((count != fixed_count)); then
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
    ((count == 0)) || printf -v last '%u' "$((first + count - 1))"
    report "$count" "$(wc -w <<< "$found")" "$first" "$last"
    ;;
  fuzz)
    executions=$(grep -o 'execs: [0-9]*' "$events/fuzz.out" 2> /dev/null | tail -n 1 | grep -o '[0-9]*$' || true)
    read -r status < "$events/fuzz.status" || status=1
    seed=none differences=0
    if ((status != 0)); then
      IFS= read -r byte_input < <(sed -n 's/^.*: leancopy fuzz input: \(\[\]byte(".*")\)$/\1/p' "$events/fuzz.out") || true
      if [ -z "$byte_input" ]; then
        seed=$(sed -n '/--- FAIL/,$p' "$events/fuzz.out" | grep -E -o -m 1 'seed [0-9]+' | grep -o '[0-9]*$' || true)
        seed=${seed:-none}
      fi
      # Go does not write a corpus file for a failing f.Add input. Keep its reported
      # value so it can be replayed alongside any corpus file the engine did write.
      if [ -n "$byte_input" ] || [ "$seed" != none ] ||
        grep -q -e 'Failing input written to ' -e 'failure while testing seed corpus entry: ' "$events/fuzz.out" 2> /dev/null; then
        differences=1
        if [ -n "$byte_input" ]; then
          mkdir -p "$outputs/$fuzz_target"
          printf 'go test fuzz v1\n%s\n' "$byte_input" > "$outputs/$fuzz_target/seed-bytes"
        elif [ "$seed" != none ]; then
          mkdir -p "$outputs/$fuzz_target"
          printf 'go test fuzz v1\nuint64(%s)\n' "$seed" > "$outputs/$fuzz_target/seed-$seed"
        fi
        if [ -n "$byte_input" ]; then
          echo "difference on a byte input: add $outputs/$fuzz_target/seed-bytes to $fuzz_package/testdata/fuzz/$fuzz_target to replay it" >&2
        else
          n=${seed/#none/<n>}
          kept="it kept no input"
          [ -z "$(ls -A "$outputs/$fuzz_target" 2> /dev/null)" ] || kept="its input is kept in $outputs/$fuzz_target"
          echo "difference at seed $seed: $kept; as a fixed seed it is the file $fuzz_package/testdata/fuzz/$fuzz_target/seed-$n holding 'go test fuzz v1' and 'uint64($n)'" >&2
        fi
      else
        echo "FAIL: $id: the fuzz run exited $status and kept no failing input, so it failed without finding a difference" >&2
      fi
    fi
    report "${executions:-0}" "$differences" "$seed" "$seed"
    ;;
esac
exit "$failed"
