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
printf 'full-suite cgroup resource tests passed\n'

if [[ $(full_suite_ref_args c0ffee c0ffee) != --repo_env=GITHUB_REF=refs/heads/main ]]; then
  echo 'a run of a commit on main does not say so to the repository rules' >&2
  exit 1
fi
if [[ -n $(full_suite_ref_args c0ffee decade) ]]; then
  echo 'a run of a commit that main does not hold says that it is of main' >&2
  exit 1
fi
printf 'full-suite ref tests passed\n'
