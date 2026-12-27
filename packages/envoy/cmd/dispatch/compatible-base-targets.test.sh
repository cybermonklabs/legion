#!/usr/bin/env bash
set -euo pipefail
export LC_ALL=C

[[ $# -eq 1 && "$1" =~ ^Test[A-Za-z0-9_]+(,Test[A-Za-z0-9_]+)*$ ]] || {
  echo "usage: compatible-base-targets.test.sh <Test>[,<Test>]..." >&2
  exit 2
}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
tr ',' '\n' <<<"$1" | sort >"$work/targets"
sed -nE 's/^func (Test[A-Za-z0-9_]+)\(.*/\1/p' "$here"/twobuild_compatible_*_test.go | sort >"$work/tests"
without=$(comm -13 "$work/targets" "$work/tests")
stale=$(comm -23 "$work/targets" "$work/tests")
for test in $without; do
  echo "compatible-base-targets: $test has no target in compatible_base_tests.bzl, so it runs in dispatch_twobuild_*_test, which passes when it skips" >&2
done
for test in $stale; do
  echo "compatible-base-targets: compatible_base_tests.bzl names $test, which twobuild_compatible_*_test.go does not declare" >&2
done
[[ -z "$without$stale" ]] || exit 1
echo "compatible-base-targets: each of the $(wc -l <"$work/tests") tests has its target"
