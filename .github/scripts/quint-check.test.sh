#!/usr/bin/env bash
# Run in CI or a build Job with the pinned Quint, JRE and Apalache already installed.
# These are real checker invocations, not stand-ins that print expected verdicts.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
: "${QUINT_HOME:?install the pinned tools with --java}"
: "${JAVA_HOME:?run this checker harness in CI or a build Job}"
: "${APALACHE_VERSION:?install the pinned tools with --java}"
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/quint-selector-test.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
export RUNNER_TEMP="$work"
export GITHUB_OUTPUT="$work/output"
model="$script_dir/testdata/quint-selectors/selectors.qnt"
check="$script_dir/quint-check.sh"

echo 'case: explicit main, ordinary init and default step remain clean in TLC'
bash "$check" tlc hold "$model" "$work/default.json" safe --main selector_fixture --heap 2G --workers 1 --timeout 60 --transpile-timeout 120

echo 'case: both selector orders keep the bad and stuttering operators distinct'
for order in good-first bad-first; do
  if [[ $order == good-first ]]; then selectors=(step badStep); else selectors=(badStep step); fi
  for step in "${selectors[@]}"; do
    expected=hold
    [[ $step != badStep ]] || expected=violation
    bash "$check" tlc "$expected" "$model" "$work/$order-$step.json" safe --main selector_fixture --init inductiveInit --step "$step" --heap 2G --workers 1 --timeout 60 --transpile-timeout 120
  done
done

echo 'case: ordinary and inductive starts reach different bounded outcomes'
bash "$check" verify hold "$model" safe --main selector_fixture --init init --step badStep --steps 1 --heap 2G --timeout 120
bash "$check" verify violation "$model" safe --main selector_fixture --init inductiveInit --step badStep --steps 1 --heap 2G --timeout 120

echo 'case: an explicit zero-step bound does not execute the bad step'
bash "$check" verify hold "$model" safe --main selector_fixture --init inductiveInit --step badStep --steps 0 --heap 2G --timeout 120

echo 'case: an empty start cannot pass its nonvacuity control'
: > "$GITHUB_OUTPUT"
if bash "$check" verify violation "$model" never --main selector_fixture --init emptyInit --step step --steps 0 --heap 2G --timeout 120; then
  echo 'FAIL: an empty start supplied a counterexample' >&2
  exit 1
fi
if ! grep -Eq '^verdict=(none|fail)$' "$GITHUB_OUTPUT"; then
  echo 'FAIL: empty-start control wrote no non-passing verdict' >&2
  exit 1
fi

echo 'case: a real deadline writes none, never a property failure'
: > "$GITHUB_OUTPUT"
if bash "$check" verify hold "$model" safe --main selector_fixture --init inductiveInit --step badStep --steps 1 --heap 2G --timeout 1; then
  echo 'FAIL: expired verification passed' >&2
  exit 1
fi
grep -qx 'verdict=none' "$GITHUB_OUTPUT"
grep -qx 'result_kind=timeout' "$GITHUB_OUTPUT"
echo 'PASS: native selector, zero-bound, nonvacuity and timeout controls'
