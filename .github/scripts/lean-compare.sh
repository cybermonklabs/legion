#!/usr/bin/env bash
# The lean-compare job of .github/workflows/ci.yaml, on the daily run: every run target of the daemon
# cores' Lean copies (packages/daemon/internal/core/lean/cores.bzl: <core>_seeded_compare, the
# comparison over fresh seeds for 20 minutes, and <core>_fuzz_compare, the fuzz target for 30), found
# in the graph by name, so a new core's targets join with no line here. A core's two run at once, the
# cores one after another, each under `bazel run --config=ci` with LEANCOMPARE_OUTPUTS set to
# <outputs>/<target>, where the run keeps its failing seeds and inputs, and its log in
# <outputs>/<target>.log; the job keeps <outputs> as its artifact whatever the verdict.
#
# It fails, naming each core and target, where a target exits non-zero: a difference between Go and
# the copy, a run of no seed or no execution, or any other failure (entry-test.sh's leancompare
# line, the last line of each log, says which). It fails as UNKNOWN where the graph holds no such
# target, since a run of nothing compared nothing.
#
# Usage: .github/scripts/lean-compare.sh <outputs directory>
# BAZEL names the Bazel command (default: bazel).
set -euo pipefail

out=${1:?usage: lean-compare.sh <outputs directory>}
bazel=${BAZEL:-bazel}
mkdir -p "$out"
targets=$("$bazel" query --output=label \
  'attr(name, "_(seeded|fuzz)_compare$", kind("sh_binary rule", //packages/daemon/internal/core/lean:all))')
if [ -z "$targets" ]; then
  echo "::error::lean-compare: UNKNOWN: the graph holds no <core>_seeded_compare or <core>_fuzz_compare target under //packages/daemon/internal/core/lean, so nothing was compared"
  exit 1
fi
cores=$(sed -E 's/.*:(.*)_(seeded|fuzz)_compare$/\1/' <<< "$targets" | sort -u)
echo "lean-compare: the run targets of the cores $(paste -sd ' ' <<< "$cores")"

failed=()
for core in $cores; do
  pids=() names=()
  for label in $(grep -E ":${core}_(seeded|fuzz)_compare$" <<< "$targets"); do
    name=${label##*:}
    names+=("$name")
    LEANCOMPARE_OUTPUTS="$out/$name" "$bazel" run --config=ci "$label" > "$out/$name.log" 2>&1 &
    pids+=("$!")
  done
  for index in "${!pids[@]}"; do
    name=${names[$index]}
    status=0
    wait "${pids[$index]}" || status=$?
    echo "::group::$name (exit $status)"
    cat "$out/$name.log"
    echo "::endgroup::"
    line=$(grep '^leancompare: ' "$out/$name.log" | tail -n 1 || true)
    echo "lean-compare: $core: $name exited $status: ${line:-no leancompare line}"
    if ((status != 0)); then
      echo "::error::lean-compare: core $core: $name exited $status (${line:-no leancompare line}); its failing seeds and inputs are in this run's lean-compare artifact, under $name/"
      failed+=("$core:$name")
    fi
  done
done
if ((${#failed[@]})); then
  echo "lean-compare: failed: ${failed[*]}" >&2
  exit 1
fi
echo "lean-compare: every run target compared its seeds and found no difference"
