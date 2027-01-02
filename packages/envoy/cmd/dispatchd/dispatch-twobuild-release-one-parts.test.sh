#!/usr/bin/env bash
set -euo pipefail

tagged_tests=${1:?usage: dispatch-twobuild-release-one-parts.test.sh <tagged-tests> <test names>...}
shift
package=packages/envoy/cmd/dispatchd
pattern=$("$tagged_tests" --tag twobuild_release_one "$package")
[[ "$pattern" == '^('*')$' ]] || { echo "unexpected tagged-tests pattern: $pattern" >&2; exit 1; }
pattern=${pattern#'^('}
pattern=${pattern%')$'}
IFS='|' read -r -a actual <<<"$pattern"
declared=("$@")

check_parts() {
  local name failed=0
  local -A rows=() parts=()
  for name in "${actual[@]}"; do rows["$name"]=1; done
  for name in "$@"; do
    if [[ -n "${parts[$name]:-}" ]]; then
      echo "duplicate release-one part: $name" >&2
      failed=1
    fi
    parts["$name"]=1
    if [[ -z "${rows[$name]:-}" ]]; then
      echo "release-one part has no tagged test: $name" >&2
      failed=1
    fi
  done
  for name in "${actual[@]}"; do
    if [[ -z "${parts[$name]:-}" ]]; then
      echo "tagged test has no release-one part: $name" >&2
      failed=1
    fi
  done
  return "$failed"
}

check_parts "${declared[@]}"
echo "PASS: every tagged test has exactly one release-one part (${#actual[@]} tests)"
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/release-one-parts.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
if check_parts "${declared[@]:1}" >"$work/dropped.out" 2>&1; then
  echo 'a dropped release-one test name was accepted' >&2
  exit 1
fi
grep -qF "tagged test has no release-one part: ${declared[0]}" "$work/dropped.out"
echo "PASS: dropping ${declared[0]} fails and names it"
