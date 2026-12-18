#!/usr/bin/env bash
# Harness for revisions.sh over scratch repositories: no base (unset) and the no-base fact (none)
# write no revision, and the fact beside a base is refused; a README unchanged since the base writes
# none; a run of one change writes the base; a run of a merged range writes the revisions below and
# at each entry that edits the README beside other files, none for an entry that edits the README
# alone, and none for the working tree; each tree holds the commit's packages/envoy and its module
# files, leaves out a symbolic link, and is the same bytes for the same files at another commit and
# on another run; a blobless clone's trees are read in full; and a base no one holds, a base that is
# no commit id and bad arguments are refused.
#
# Run from anywhere: bash packages/envoy/cmd/dispatch-readme-guard/revisions.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../../../.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"
tool=$script_dir/revisions.sh

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}" LEGION_BASE_SHA CI_COMPARISON_KIND REGISTRY_MODE
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
readme=packages/envoy/cmd/dispatch/README.md

# commit <message>: commits every change of the scratch repository and prints the id.
commit() {
  git -C "$repo" add -A
  git -C "$repo" -c user.name=fixture -c user.email=fixture@example.invalid commit -q --allow-empty -m "$1"
  git -C "$repo" rev-parse HEAD
}

# run <checkout> <out> [<variable>=<value>...]: the tool, with only those of its variables set; its
# status in $status, its stderr in $err and the revisions it wrote in $revisions.
run() {
  local checkout=$1 out=$2
  shift 2
  status=0
  env -u LEGION_BASE_SHA -u CI_COMPARISON_KIND -u REGISTRY_MODE "$@" bash "$tool" "$checkout" "$out" \
    > "$work/stdout" 2> "$work/stderr" || status=$?
  err=$(cat "$work/stderr")
  revisions=$(paste -sd ' ' "$out/revisions" 2> /dev/null || true)
}

# listing <tar>: the tar's members with their modes, one a line.
listing() { tar -tvf "$1" | awk '{print $1, $NF}'; }

repo=$work/repo
mkdir -p "$repo/packages/envoy/cmd/dispatch" "$repo/other"
printf 'module example.invalid/envoy\n\ngo 1.27\n' > "$repo/packages/envoy/go.mod"
printf '' > "$repo/packages/envoy/go.sum"
printf 'package main\n' > "$repo/packages/envoy/cmd/dispatch/main.go"
printf '# Dispatch\n' > "$repo/$readme"
printf '#!/bin/sh\n' > "$repo/packages/envoy/run.sh"
chmod +x "$repo/packages/envoy/run.sh"
ln -s cmd/dispatch/main.go "$repo/packages/envoy/link.go"
printf 'outside\n' > "$repo/other/x.txt"
git -C "$repo" init -q
base=$(commit base)

echo "case: no base, and the no-base fact"
out=$work/unset
run "$repo" "$out"
check "no base: it exits 0" "$(is "$status" 0)"
check "the state is unset" "$(is "$(cat "$out/state")" unset)"
check "it writes no revision" "$(is "$revisions" "")"
out=$work/none
run "$repo" "$out" CI_COMPARISON_KIND=none
check "the fact: it exits 0" "$(is "$status" 0)"
check "the state is none" "$(is "$(cat "$out/state")" none)"
check "it writes no revision" "$(is "$revisions" "")"
out=$work/both
run "$repo" "$out" CI_COMPARISON_KIND=none LEGION_BASE_SHA="$base"
check "the fact beside a base: it exits 1" "$(is "$status" 1)"
check "it names both" "$(contains "$err" "CI_COMPARISON_KIND is 'none' and LEGION_BASE_SHA is '$base'")"

echo "case: a README unchanged since the base"
printf 'package main // edited\n' > "$repo/packages/envoy/cmd/dispatch/main.go"
commit "code alone" > /dev/null
out=$work/unchanged
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=head
check "it exits 0" "$(is "$status" 0)"
check "the state is base" "$(is "$(cat "$out/state")" base)"
check "it writes no revision" "$(is "$revisions" "")"
check "it writes no tree" "$(is "$(find "$out" -name '*.tar' | wc -l)" 0)"

echo "case: one change that edits the README beside code"
printf '# Dispatch\n\nEdited.\n' > "$repo/$readme"
readme_commit=$(commit "README and code")
out=$work/one
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=head
check "it exits 0" "$(is "$status" 0)"
check "it writes the base alone" "$(is "$revisions" "$base")"
tar=$out/trees/$base.tar
check "the tree holds the base's packages/envoy and no symbolic link" \
  "$(is "$(tar -tf "$tar" | grep -v '/$' | sort | paste -sd ' ')" "./cmd/dispatch/README.md ./cmd/dispatch/main.go ./go.mod ./go.sum ./run.sh")"
check "a file holds the base's bytes" "$(is "$(tar -xOf "$tar" ./cmd/dispatch/main.go)" "package main")"
check "the executable file keeps its executable bit" "$(contains "$(listing "$tar")" '^-rwxr-xr-x ./run.sh$')"
check "the module files are beside it" \
  "$(cmp -s "$out/mods/$base/packages/envoy/go.mod" "$repo/packages/envoy/go.mod" && echo true || echo false)"
check "the checkout's index and work tree are as they were" "$(is "$(git -C "$repo" status --porcelain)" "")"
check "no scratch tree is left" "$(is "$(find "$out" -maxdepth 1 -name '.tree.*' | wc -l)" 0)"
again=$work/one-again
run "$repo" "$again" LEGION_BASE_SHA="$base" REGISTRY_MODE=head
check "another run writes the same tree bytes" \
  "$(cmp -s "$tar" "$again/trees/$base.tar" && echo true || echo false)"
out=$work/no-mode
run "$repo" "$out" LEGION_BASE_SHA="$base"
check "a run with no REGISTRY_MODE is one change too" "$(is "$revisions" "$base")"

echo "case: the same files at another commit"
git -C "$repo" checkout -q "$base"
printf 'changed\n' > "$repo/other/x.txt"
outside=$(commit "outside packages/envoy")
printf '# Dispatch\n\nEdited.\n' > "$repo/$readme"
out=$work/outside
run "$repo" "$out" LEGION_BASE_SHA="$outside"
check "it writes that commit" "$(is "$revisions" "$outside")"
check "its tree is the base's bytes" \
  "$(cmp -s "$work/one/trees/$base.tar" "$out/trees/$outside.tar" && echo true || echo false)"
git -C "$repo" checkout -q -- "$readme"
git -C "$repo" checkout -q "$readme_commit"

echo "case: a merged range whose README entry edits the README alone"
git -C "$repo" checkout -q "$base"
printf 'package main // route\n' > "$repo/packages/envoy/cmd/dispatch/main.go"
route=$(commit "entry 1: a route")
printf '# Dispatch\n\nEdited.\n' > "$repo/$readme"
commit "entry 2: the README alone" > /dev/null
out=$work/readme-alone
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=merged-range
check "it exits 0" "$(is "$status" 0)"
check "it writes no revision" "$(is "$revisions" "")"
out=$work/readme-alone-head
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=head
check "the same commits as one change write the base" "$(is "$revisions" "$base")"

echo "case: a merged range whose first entry edits the README beside code"
git -C "$repo" checkout -q "$base"
printf 'package main // first\n' > "$repo/packages/envoy/cmd/dispatch/main.go"
printf '# Dispatch\n\nFirst.\n' > "$repo/$readme"
first=$(commit "entry 1: README and code")
printf 'changed again\n' > "$repo/other/x.txt"
commit "entry 2: outside" > /dev/null
out=$work/first-entry
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=merged-range
check "it writes the base and the first entry" "$(is "$revisions" "$base $first")"
check "each has its tree" "$(is "$(find "$out/trees" -name '*.tar' | wc -l)" 2)"
check "the entry's tree holds the entry's bytes" \
  "$(is "$(tar -xOf "$out/trees/$first.tar" ./cmd/dispatch/main.go)" "package main // first")"

echo "case: a merged range whose last entry edits the README beside code"
git -C "$repo" checkout -q "$route"
printf 'package main // last\n' > "$repo/packages/envoy/cmd/dispatch/main.go"
printf '# Dispatch\n\nLast.\n' > "$repo/$readme"
commit "entry 2: README and code" > /dev/null
out=$work/last-entry
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=merged-range
check "it writes the entry below it alone: the working tree's build is the workspace's" \
  "$(is "$revisions" "$route")"

echo "case: a merged range with no entry, whose README edit is the working tree's"
git -C "$repo" checkout -q "$base"
printf '# Dispatch\n\nUncommitted.\n' > "$repo/$readme"
out=$work/no-entry
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=merged-range
check "it writes the base" "$(is "$revisions" "$base")"
git -C "$repo" checkout -q -- "$readme"

echo "case: a blobless clone"
git -C "$repo" config uploadpack.allowFilter true
git -C "$repo" config uploadpack.allowAnySHA1InWant true
clone=$work/clone
git clone -q --filter=blob:none --no-checkout "file://$repo" "$clone"
git -C "$clone" checkout -q "$readme_commit"
check "the clone lacks a blob of the base's tree" \
  "$(GIT_NO_LAZY_FETCH=1 git -C "$clone" cat-file -e "$base:packages/envoy/cmd/dispatch/main.go" 2> /dev/null && echo false || echo true)"
out=$work/blobless
run "$clone" "$out" LEGION_BASE_SHA="$base"
check "it exits 0" "$(is "$status" 0)"
check "its tree is the full checkout's bytes" \
  "$(cmp -s "$work/one/trees/$base.tar" "$out/trees/$base.tar" && echo true || echo false)"

echo "case: refusals"
out=$work/absent
run "$repo" "$out" LEGION_BASE_SHA=0123456789abcdef0123456789abcdef01234567
check "a base no one holds: it exits 1" "$(is "$status" 1)"
check "it names the base" "$(contains "$err" "the checkout holds no commit 0123456789abcdef0123456789abcdef01234567")"
out=$work/branch
run "$repo" "$out" LEGION_BASE_SHA=main
check "a branch name for a commit id: it exits 1" "$(is "$status" 1)"
check "it says it is no full commit id" "$(contains "$err" "LEGION_BASE_SHA main is not a full commit id")"
mkdir -p "$work/plain"
out=$work/plain-out
run "$work/plain" "$out" LEGION_BASE_SHA="$base"
check "a directory that is no checkout: it exits 1" "$(is "$status" 1)"
status=0
bash "$tool" "$repo" > /dev/null 2>&1 || status=$?
check "one argument: it exits 2" "$(is "$status" 2)"

summary "revisions.sh writes the trees dispatch-readme-guard builds, as the guard picks them"
