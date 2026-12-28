#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/tester-13417.6eBC1NYI
legion=/work/src/legion-wt/cap-stack-13417-sparse-X6LKC1GY
inputs=/work/.tmp/parallel-clock.HqVWQ9UD
patches=/work/.tmp/cap-stack.X6LKC1GY
head=459594208370b26f5612a66b392cef2b341a69d7
approved=3d98dc47884e082c3a0cc88e78f343c02282830d
base=39ea9d3668e9c8d0b9e4feb621363d3bd65f56dc
main=e34b3db9e38bd453e1345e68adfaa5867c33747d
casepatch=patches/rules_go-case-cap.patch
from_git() { git -C "$legion" show "$1:$2"; }
private_git() { env GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 LC_ALL=C git "$@"; }
expect_equal() { cmp "$1" "$2"; printf 'Identical: %s = %s\n' "$1" "$2"; }
expected_different() {
    local status=0
    cmp -s "$1" "$2" || status=$?
    test "$status" -eq 1
    printf 'Expected unequal bytes: %s vs %s (status %s)\n' "$1" "$2" "$status"
}
sri() { printf 'sha256-%s' "$(openssl dgst -sha256 -binary "$1" | openssl base64 -A)"; }
mkdir "$root/src" "$root/gotmp" "$root/objects"
actual=$(git -C "$legion" rev-parse HEAD)
test "$actual" = "$head"
git -C "$legion" show -s --format='Testing %H; tree %T; parents %P' "$actual"
git -C "$legion" diff --name-status "$base" "$head"
git -C "$legion" archive "$head" MODULE.bazel MODULE.bazel.lock .bazelrc .github/workflows/ci.yaml bazel packages/envoy/testwait patches go.work | tar -x -C "$root/src"
from_git "$approved" "$casepatch" > "$root/approved.patch"
from_git "$base" "$casepatch" > "$root/parent.patch"
from_git "$approved" patches/rules_go-action-memory.patch > "$root/approved-memory.patch"
expect_equal "$root/src/patches/rules_go-action-memory.patch" "$root/approved-memory.patch"
expect_equal "$patches/parallel.patch" "$patches/parallel.repeat.patch"
expect_equal "$patches/parallel.patch" "$root/src/$casepatch"
expected_different "$root/approved.patch" "$root/src/$casepatch"
sha256sum "$root/src/$casepatch" "$inputs/rules_go-v0.65.0.zip" "$inputs/source.json"
actual_archive=$(sri "$inputs/rules_go-v0.65.0.zip")
actual_registry_patch=$(sri "$inputs/module_dot_bazel_version.patch")
jq -e --arg archive "$actual_archive" --arg regpatch "$actual_registry_patch" '.integrity == $archive and .strip_prefix == "" and .patch_strip == 1 and .patches == {"module_dot_bazel_version.patch": $regpatch}' "$inputs/source.json"
printf 'Archive %s; registry prerequisite %s\n' "$actual_archive" "$actual_registry_patch"
for variant in parent approved exact; do
    src="$root/$variant"
    mkdir "$src"
    unzip -q "$inputs/rules_go-v0.65.0.zip" -d "$src"
    cd "$src"
    private_git apply --check -p1 "$inputs/module_dot_bazel_version.patch"
    private_git apply -p1 "$inputs/module_dot_bazel_version.patch"
    private_git apply --check "$root/src/patches/rules_go-action-memory.patch"
    private_git apply "$root/src/patches/rules_go-action-memory.patch"
    patch="$root/$variant.patch"
    if [[ $variant == exact ]]; then patch="$root/src/$casepatch"; fi
    test -s "$patch"
    private_git apply --check "$patch"
    private_git apply "$patch"
    printf '%s: applied %s\n' "$variant" "$patch"
done
cd "$root"
wrong=0
private_git -C "$root/parent" apply --check "$root/src/$casepatch" > "$root/wrong-tree.log" 2>&1 || wrong=$?
cat "$root/wrong-tree.log"
printf 'Wrong tree: expected git apply status 1; actual %s\n' "$wrong"
test "$wrong" -eq 1
wrong=0
private_git diff --no-index --name-status "$root/parent" "$root/exact" > "$root/parent-clock-files.txt" || wrong=$?
cat "$root/parent-clock-files.txt"
printf 'Parent without clock: expected different trees (1); actual %s\n' "$wrong"
test "$wrong" -eq 1
test -s "$root/parent-clock-files.txt"
private_git apply --numstat "$root/src/$casepatch" > "$root/patch-files.txt"
test -s "$root/patch-files.txt"
cat "$root/patch-files.txt"
private_git diff --no-index --exit-code "$root/approved" "$root/exact"
printf 'Full patched trees at approved and exact heads are identical; applied patch enumerated %s files.\n' "$(wc -l < "$root/patch-files.txt")"
for path in bazel/go/wrapper.sh bazel/go/testdata/wrapped/case_cap_test.go bazel/go/testdata/wrapped/case-cap-check.sh bazel/go/testdata/case_cap_reexec_test.go bazel/casecap/check.go bazel/go/testdata/wrapped/BUILD.bazel .bazelrc go.work; do
    from_git "$approved" "$path" > "$root/approved-input"
    expect_equal "$root/src/$path" "$root/approved-input"
done
for path in bazel/test-size-exceptions.tsv bazel/test-case-exceptions.tsv; do
    from_git "$base" "$path" > "$root/base-input"
    expect_equal "$root/src/$path" "$root/base-input"
    count=$(wc -l < "$root/src/$path")
    test "$count" -gt 1
    printf '%s: %s lines\n' "$path" "$count"
done
printf 'Rules_go module and patch-list lock keys:\n'
jq -e '.registryFileHashes | to_entries | map(select(.key | contains("/modules/rules_go/0.65.0/"))) | if length > 0 then . else error("UNKNOWN: no rules_go lock entries") end' "$root/src/MODULE.bazel.lock"
objects=$(git -C "$legion" rev-parse --path-format=absolute --git-path objects)
merged=$(env GIT_OBJECT_DIRECTORY="$root/objects" GIT_ALTERNATE_OBJECT_DIRECTORIES="$objects" git -C "$legion" merge-tree --write-tree --name-only "$main" "$head")
printf 'Merge against %s returned %s\n' "$main" "$merged"
test "$merged" = 21b3786b24672a703e1f21e1e28b764683aed668
