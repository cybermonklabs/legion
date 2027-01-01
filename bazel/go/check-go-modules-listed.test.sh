#!/usr/bin/env bash
set -euo pipefail

inventory=$TEST_SRCDIR/$1
shift
checker=$PWD/bazel/go/check-go-modules-listed.sh
fixture=bazel/go/testdata/node_modules/hidden/go.mod
work=$(mktemp -d "$TEST_TMPDIR/module-list.XXXXXX")

if ! grep -Fzxq -- "$fixture" "$inventory"; then
  printf '%s: missing from the tracked manifest inventory\n' "$fixture" >&2
  exit 1
fi
for path in "$@"; do
  if [[ $path == "$fixture" ]]; then
    printf '%s: Bazel included the excluded fixture in the module tree\n' "$fixture" >&2
    exit 1
  fi
done

cp -- "$fixture" "$work/hidden.go.mod"
cd "$work"
mkdir -p workspace testdata/member node_modules/hidden
printf 'module example.com/workspace\n\ngo 1.27.3\n' > workspace/go.mod
printf 'module example.com/member\n\ngo 1.27.3\n' > testdata/member/go.mod
printf 'go 1.27.3\n\nuse ./workspace\n' > go.work
mv hidden.go.mod node_modules/hidden/go.mod
printf '%s\0' workspace/go.mod "${fixture#bazel/go/testdata/}" > tracked

status=0
"$checker" "$work/tracked" -- workspace/go.mod > result 2>&1 || status=$?
cat result
[[ $status == 1 ]]
grep -Fxq 'node_modules/hidden/go.mod: tracked go.mod is missing from the Bazel test inputs' result

status=0
"$checker" "$work/tracked" -- workspace/go.mod node_modules/hidden/go.mod > result 2>&1 || status=$?
cat result
[[ $status == 1 ]]
grep -Fq 'node_modules/hidden/go.mod: replaces a module with a local directory, so its directory must be in TIDY_MODULES_OUTSIDE_WORK' result

printf '%s\0' workspace/go.mod testdata/member/go.mod > tracked
for use in ./workspace/. ./workspace/; do
  printf 'go 1.27.3\n\nuse (\n\t%s\n\t./testdata/member\n)\n' "$use" > go.work
  "$checker" "$work/tracked" -- ./workspace/./go.mod testdata/member/go.mod
done
