#!/usr/bin/env bash
# From the checkout root, print the browser identities as environment assignments.
# With --bazelrc <path>, write them as Bazel test environment options instead.
set -euo pipefail

fail() { printf 'dispatch-browser-runtime-inputs: %s\n' "$*" >&2; exit 1; }

rc=''
if (($# != 0)); then
  [[ $# = 2 && $1 = --bazelrc && -n $2 ]] ||
    fail 'usage: dispatch-browser-runtime-inputs.sh [--bazelrc <path>]'
  rc=$2
fi

label=//tools/bazelci/cmd/runtime-inputs
bazel build --config=ci "$label" >&2 || fail "building $label failed"
root=$(bazel info --config=ci execution_root) || fail 'reading the execution root for runtime-inputs failed'
file=$(bazel cquery --config=ci --output=files "$label") || fail "reading the output of $label failed"
lines=$("$root/$file" browser) || fail 'runtime-inputs browser failed (its error is above)'
want='^LEGION_SERVICE_IMAGES=[^[:space:]]+'$'\n''LEGION_SERVICE_SETTINGS=[^[:space:]]+$'
[[ $lines =~ $want ]] ||
  fail "runtime-inputs browser printed \"$lines\", not the two assignments LEGION_SERVICE_IMAGES=<identity> and LEGION_SERVICE_SETTINGS=<identity>"
if [ -n "$rc" ]; then
  sed 's/^/test:ci --test_env=/' <<< "$lines" > "$rc"
else
  printf '%s\n' "$lines"
fi
