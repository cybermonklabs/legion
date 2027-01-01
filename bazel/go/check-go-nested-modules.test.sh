#!/usr/bin/env bash
set -euo pipefail

inventory=$TEST_SRCDIR/$1
shift
checker=$PWD/bazel/go/check-go-nested-modules.sh
fixture=bazel/go/testdata/node_modules/hidden/go.mod
work=$(mktemp -d "$TEST_TMPDIR/nested-modules.XXXXXX")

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

mkdir -p "$work"/{nested,testdata/member,node_modules/hidden}
cp -- "$fixture" "$work/node_modules/hidden/go.mod"
cp -- "$fixture" "$work/testdata/member/go.mod"
cd "$work"
printf 'module example.com/root\n\ngo 1.27.3\n\nreplace example.com/nested => ./nested\n' > go.mod
printf 'module example.com/nested\n\ngo 1.27.3\n\nreplace example.com/dependency => example.com/fork v1.0.0\n' > nested/go.mod
modules=(./go.mod nested/go.mod testdata/member/go.mod)

refuses() {
  local message=$1 status=0
  shift
  "$checker" "$work/tracked" "$@" > result 2>&1 || status=$?
  cat result
  [[ $status == 1 && $(wc -l < result) == 1 ]] && grep -Fq -- "$message" result
}

printf '%s\0' "${modules[@]#./}" node_modules/hidden/go.mod > tracked
refuses 'node_modules/hidden/go.mod: tracked go.mod is missing from the Bazel test inputs' "${modules[@]}"
refuses 'node_modules/hidden/go.mod: replace example.com/dependency => ../../workspace: ' "${modules[@]}" node_modules/hidden/go.mod
printf '%s\0' "${modules[@]#./}" > tracked
"$checker" "$work/tracked" "${modules[@]}"
