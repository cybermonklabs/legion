#!/usr/bin/env bash
# The lean-compare job of .github/workflows/ci.yaml, on the daily run: every run target of the daemon
# cores' Lean copies (packages/daemon/internal/core/lean/cores.bzl: <core>_seeded_compare, the
# comparison over fresh seeds for 20 minutes, and <core>_fuzz_compare, the fuzz target for 30), found
# in the graph by name, so a new core's targets join with no line here. A core's two run at once, the
# cores one after another, each under `bazel run --config=ci` with LEANCOMPARE_OUTPUTS set to
# <outputs>/<target>, where the run keeps its failing seeds and inputs; its stdout goes to
# <outputs>/<target>.out and its stderr, Bazel's lines among them, to <outputs>/<target>.log. The
# job keeps <outputs> as its artifact whatever the verdict.
#
# A target passes only when it exits 0 and the last line of its stdout is its own leancompare line
# (entry-test.sh), `leancompare: target=<target> seeds=<n> differences=<k> first_seed=<s>
# last_seed=<e> seconds=<t>`, whole. It fails, naming the core and target, on any other exit (a
# difference between Go and the copy, a run of no seed or no execution, any other failure) or any
# other last line. It fails as UNKNOWN where the graph query fails, where it holds
# no such target, and where a core has one of its two targets and not the other, since a run of
# nothing compares nothing. It builds every target first, so neither of a core's two waits on the
# other's build within the job's time.
#
# Usage: .github/scripts/lean-compare.sh <outputs directory>
# BAZEL names the Bazel command (default: bazel).
set -euo pipefail

out=${1:?usage: lean-compare.sh <outputs directory>}
bazel=${BAZEL:-bazel}
mkdir -p "$out"
if ! targets=$("$bazel" query --output=label \
  'attr(name, "_(seeded|fuzz)_compare$", kind("sh_binary rule", //packages/daemon/internal/core/lean:all))'); then
  echo "::error::lean-compare: UNKNOWN: the query for the run targets failed, so nothing was compared"
  exit 1
fi
if [ -z "$targets" ]; then
  echo "::error::lean-compare: UNKNOWN: the graph holds no <core>_seeded_compare or <core>_fuzz_compare target under //packages/daemon/internal/core/lean, so nothing was compared"
  exit 1
fi
cores=$(sed -E 's/.*:(.*)_(seeded|fuzz)_compare$/\1/' <<< "$targets" | sort -u)
for core in $cores; do
  if [ "$(grep -c -E ":${core}_(seeded|fuzz)_compare$" <<< "$targets")" != 2 ]; then
    echo "::error::lean-compare: UNKNOWN: core $core has one of <core>_seeded_compare and <core>_fuzz_compare and not the other: $(grep -E ":${core}_" <<< "$targets" | paste -sd ' ')"
    exit 1
  fi
done
echo "lean-compare: the run targets of the cores $(paste -sd ' ' <<< "$cores")"
# shellcheck disable=SC2086 # one label a line, none with a space
"$bazel" build --config=ci $targets

failed=()
for core in $cores; do
  pids=() names=()
  for label in $(grep -E ":${core}_(seeded|fuzz)_compare$" <<< "$targets"); do
    name=${label##*:}
    names+=("$name")
    # stdout alone holds the run's result line, its last; Bazel's own lines go to stderr.
    LEANCOMPARE_OUTPUTS="$out/$name" "$bazel" run --config=ci "$label" > "$out/$name.out" 2> "$out/$name.log" &
    pids+=("$!")
  done
  for index in "${!pids[@]}"; do
    name=${names[$index]}
    status=0
    wait "${pids[$index]}" || status=$?
    echo "::group::$name (exit $status)"
    cat "$out/$name.log" "$out/$name.out"
    echo "::endgroup::"
    # The target passes only on exit 0 with its own result line last on stdout, in the line's form.
    line=$(tail -n 1 "$out/$name.out")
    form="^leancompare: target=$name seeds=[0-9]+ differences=[0-9]+ first_seed=([0-9]+|none) last_seed=([0-9]+|none) seconds=[0-9]+\$"
    passed=false
    [[ ! $line =~ $form ]] || ((status != 0)) || passed=true
    [[ $line == leancompare:* ]] || line="no leancompare line last on stdout"
    echo "lean-compare: $core: $name exited $status: $line"
    if [ "$passed" = false ]; then
      echo "::error::lean-compare: core $core: $name exited $status ($line); its failing seeds and inputs are in this run's lean-compare artifact, under $name/"
      failed+=("$core:$name")
    fi
  done
done
if ((${#failed[@]})); then
  echo "lean-compare: failed: ${failed[*]}" >&2
  exit 1
fi
echo "lean-compare: every run target compared its seeds and found no difference"
