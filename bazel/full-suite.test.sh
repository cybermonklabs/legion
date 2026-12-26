#!/usr/bin/env bash
set -euo pipefail

source "${BASH_SOURCE[0]%/*}/full-suite.sh"

fixture=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/bazel-cgroup.XXXXXX")
trap 'rm -f -- "$fixture/cpu.max" "$fixture/memory.max"; rmdir -- "$fixture"' EXIT

check() {
  local cpu=$1 memory=$2 expected=$3 actual
  printf '%s\n' "$cpu" > "$fixture/cpu.max"
  printf '%s\n' "$memory" > "$fixture/memory.max"
  actual=$(full_suite_resource_args "$fixture")
  if [[ "$actual" != "$expected" ]]; then
    printf 'expected:\n%s\ngot:\n%s\n' "$expected" "$actual" >&2
    exit 1
  fi
}

reject() {
  local cpu=$1 memory=$2
  printf '%s\n' "$cpu" > "$fixture/cpu.max"
  printf '%s\n' "$memory" > "$fixture/memory.max"
  if full_suite_resource_args "$fixture"; then
    printf 'accepted cpu.max=%s memory.max=%s\n' "$cpu" "$memory" >&2
    exit 1
  fi
}

check '6000000 100000' 246960619520 $'--local_resources=cpu=60.000\n--local_resources=memory=157798'
check '150000 100000' 8589934592 $'--local_resources=cpu=1.500\n--local_resources=memory=5488'
reject 'max 100000' 8589934592
reject '150000 100000' max
reject '150000 0' 8589934592
reject '150000 100000' 1
rm -- "$fixture/cpu.max"
if full_suite_resource_args "$fixture"; then
  echo 'accepted missing cpu.max' >&2
  exit 1
fi

base=1111111111111111111111111111111111111111
previous=2222222222222222222222222222222222222222
actual=$(full_suite_base_args "$base" "$previous" /snapshots)
expected=$'--repo_env=LEGION_BASE_SHA=1111111111111111111111111111111111111111\n--repo_env=LEGION_BASE_KIND=merged-range\n--repo_env=LEGION_PREVIOUS_RELEASE_SHA=2222222222222222222222222222222222222222\n--repo_env=LEGION_BASE_SNAPSHOTS=/snapshots'
if [[ "$actual" != "$expected" ]]; then
  printf 'expected:\n%s\ngot:\n%s\n' "$expected" "$actual" >&2
  exit 1
fi
for previous in '' legion-envoy-v45.0.2 222222222222222222222222222222222222222; do
  if full_suite_base_args "$base" "$previous" /snapshots 2> /dev/null; then
    printf 'accepted the previous release "%s"\n' "$previous" >&2
    exit 1
  fi
done
printf 'full-suite cgroup resource and change-base tests passed\n'
