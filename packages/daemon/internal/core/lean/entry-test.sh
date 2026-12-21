#!/usr/bin/env bash
# The tests of the daemon cores' Lean copies (cores.bzl, lean_cores), run under with-tools.sh with
# the declared lean, lake and go first on PATH; LEANCORES is leancores, which reads the entries and
# the runs, and FUZZ_BINARY, for entry and fuzz, the test binary of the entry's fuzz package built
# with coverage instrumentation (cores.bzl's lean_fuzz_binary), which every fuzz run runs.
#
# entry, harness, seeded and fuzz run the Go test binaries lean_go_tests built with the tag
# leancopy, each linked with its entry's archive. Each runs from its package's directory of a copy
# of the runfiles tree in real, writable files, which holds the Lake project with the build of each
# of the entry's modules (their lean_module targets), so the `lake build` each TestLean_ test runs
# (leanlink's Theorems) finds every module built and writes only in the copy. go tool test2json
# reads each binary's -test.v=test2json output into the events go test -json gives.
# - entry: the entry's limit is the target's deadline; the binaries run, and the entry's fuzz target
#   (go.fuzz) fuzzes for 60 s with no failure beside them; `leancores verdict` holds the run to the
#   entry (each test it names passed by a pass event of its own with no fail or skip, so a
#   TestLean_ test whose function is gone fails; each package passed a test; every package is one
#   of go.packages and every pattern has a package); and the run ends within the limit.
# - harness: the binaries run, and `leancores verdict` holds them to the harness's go.packages.
# - seeded: the deep comparison: the binaries but their TestLean_ tests run over seeds from this
#   run's clock (LEANCOPY_SEED) for 20 minutes (LEANCOPY_DURATION); the seeds that fail are kept in
#   the test's undeclared outputs (LEANCOPY_FAILURES).
# - fuzz: the deep fuzz: the entry's fuzz target for 30 minutes with four workers; a failing input
#   is kept in the test's undeclared outputs.
# - models: the model entries' modules are built (their lean_module targets are this test's data);
#   no model entry at all fails, as UNKNOWN: no model was built.
#
# Usage (the target's args):
#   entry-test.sh entry <deadline seconds> <entry> <binary>...
#   entry-test.sh (harness | seeded | fuzz) <entry> <binary>...
#   entry-test.sh models <module>...
# Each path is a runfile's path below the runfiles root.
set -euo pipefail

usage='usage: entry-test.sh (entry <deadline> | harness | seeded | fuzz) <entry> <binary>... | models <module>...'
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
  harness | seeded | fuzz) deadline=${TEST_TIMEOUT:?Bazel sets TEST_TIMEOUT} ;;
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

# Materialize the writable Lake project and Go packages. Link the remaining declared runfiles
# from the original tree so tests can also read fixtures outside their package.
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
(
  shopt -s nullglob dotglob
  declare -A linked=()
  for writable in "_main/$lean_package" "${packages[@]/#/_main/}"; do
    while :; do
      case $writable in
        */*) writable=${writable%/*} ;;
        *) writable=. ;;
      esac
      if [[ ! ${linked[$writable]+seen} ]]; then
        linked[$writable]=1
        for original in "$TEST_SRCDIR/$writable"/*; do
          copied=$root/$writable/${original##*/}
          if [[ ! -e $copied && ! -L $copied ]]; then
            ln -s -- "$original" "$copied"
          fi
        done
      fi
      [[ $writable != . ]] || break
    done
  done
)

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
  seeded)
    # Seeds of this run's own: a failing seed is printed and kept, so it runs again by hand.
    export LEANCOPY_SEED=$(date +%s) LEANCOPY_DURATION=20m LEANCOPY_FAILURES=$outputs/failures.txt
    echo "LEANCOPY_SEED=$LEANCOPY_SEED LEANCOPY_DURATION=$LEANCOPY_DURATION"
    for index in "${!binaries[@]}"; do run "$index" "$index" -test.v=test2json -test.skip '^TestLean_' & done
    ;;
  # Four workers on any box, the CPUs of the hosted runner the scheduled run takes: each worker is
  # a process with the Lean runtime, and one for each CPU a large box reports (nproc reads 288 on a
  # dev box with no CPU limit) fills its memory and stalls the run.
  fuzz) [ -z "$fuzz_index" ] || fuzz 30m 4 & ;;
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
      echo "FAIL: $fuzz_target exited $status; its failing input is kept in the test's undeclared outputs" >&2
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
exit "$failed"
