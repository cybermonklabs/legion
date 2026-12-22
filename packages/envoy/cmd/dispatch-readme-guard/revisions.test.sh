#!/usr/bin/env bash
# Harness for revisions.sh over scratch repositories: no base (unset) and the no-base fact (none)
# write no revision and no step, and the fact beside a base is refused; a README unchanged since the
# base writes none; a run of one change writes the base and one step, the base's build against the
# working tree's; a run of a merged range writes the revisions below and at each entry that edits
# the README beside other files, and a step for each that names the entry by its commit and subject,
# though a later entry puts the README back, none for an entry that edits the README alone, and none
# for the working tree; each step lists the migrations its change adds and not one it edits; each
# tree holds the commit's packages/envoy and its module files, leaves out a symbolic link, and is the
# same bytes for the same files at another commit and on another run; a blobless clone's trees are
# read in full; and a base no one holds, a base that is no commit id and bad arguments are refused.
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
# status in $status, its stderr in $err, the commits it wrote in $revisions and their keys in $keys.
run() {
  local checkout=$1 out=$2
  shift 2
  status=0
  env -u LEGION_BASE_SHA -u CI_COMPARISON_KIND -u REGISTRY_MODE "$@" bash "$tool" "$checkout" "$out" \
    > "$work/stdout" 2> "$work/stderr" || status=$?
  err=$(cat "$work/stderr")
  revisions=$(cut -d ' ' -f 1 "$out/revisions" 2> /dev/null | paste -sd ' ' || true)
  keys=$(cut -d ' ' -f 2 "$out/revisions" 2> /dev/null | paste -sd ' ' || true)
  steps=$(cat "$out/steps" 2> /dev/null || true)
}

# step <below> <at> <migrations> <name>: the line of steps for a change from the revision below to
# the one at it (empty for the working tree), as the run into $out keyed them.
step() {
  local below_key at_key="" below_label=$1 at_label=head
  below_key=$(key_of "$out" "$1")
  [ "$1" != "$base" ] || below_label=base
  if [ -n "$2" ]; then
    at_key=$(key_of "$out" "$2") at_label=$2
  fi
  printf '%s\t%s\t%s\t%s\t%s\t%s' "$below_key" "$at_key" "$below_label" "$at_label" "$3" "$4"
}

# key_of <out> <commit>: the key the run into out wrote for the commit.
key_of() { awk -v c="$2" '$1 == c {print $2}' "$1/revisions"; }

# tar_of <out> <commit>: the tree the run into out wrote for the commit.
tar_of() { echo "$1/trees/$(key_of "$1" "$2").tar"; }

# mods_of <out> <commit>: the module key the run into out wrote for the commit.
mods_of() { awk -v c="$2" '$1 == c {print $3}' "$1/revisions"; }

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
check "it writes no step" "$(is "$steps" "")"
out=$work/none
run "$repo" "$out" CI_COMPARISON_KIND=none
check "the fact: it exits 0" "$(is "$status" 0)"
check "the state is none" "$(is "$(cat "$out/state")" none)"
check "it writes no revision" "$(is "$revisions" "")"
check "it writes no step" "$(is "$steps" "")"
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
check "it writes no step, so it names no commit" "$(is "$steps" "")"
check "it writes no tree" "$(is "$(find "$out" -name '*.tar' | wc -l)" 0)"

echo "case: one change that edits the README beside code"
printf '# Dispatch\n\nEdited.\n' > "$repo/$readme"
readme_commit=$(commit "README and code")
out=$work/one
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=head
check "it exits 0" "$(is "$status" 0)"
check "it writes the base alone" "$(is "$revisions" "$base")"
check "it writes one step, the base's build against the working tree's, with no name" "$(is "$steps" "$(step "$base" "" "" "")")"
tar=$(tar_of "$out" "$base")
check "the base's key is a sha256" "$([[ $(key_of "$out" "$base") =~ ^[0-9a-f]{64}$ ]] && echo true || echo false)"
check "and is the sha256 of its tree's bytes" \
  "$(is "$(key_of "$out" "$base")" "$(sha256sum "$tar" | cut -d ' ' -f 1)")"
check "no tree is named by a commit" "$(is "$(find "$out" -name "$base*" | wc -l)" 0)"
check "the tree holds the base's packages/envoy and no symbolic link" \
  "$(is "$(tar -tf "$tar" | grep -v '/$' | sort | paste -sd ' ')" "./cmd/dispatch/README.md ./cmd/dispatch/main.go ./go.mod ./go.sum ./run.sh")"
check "a file holds the base's bytes" "$(is "$(tar -xOf "$tar" ./cmd/dispatch/main.go)" "package main")"
check "the executable file keeps its executable bit" "$(contains "$(listing "$tar")" '^-rwxr-xr-x ./run.sh$')"
check "its module key is a sha256" "$([[ $(mods_of "$out" "$base") =~ ^[0-9a-f]{64}$ ]] && echo true || echo false)"
check "and its module files are under that key" \
  "$(cmp -s "$out/mods/$(mods_of "$out" "$base")/packages/envoy/go.mod" "$repo/packages/envoy/go.mod" && echo true || echo false)"
check "the checkout's index and work tree are as they were" "$(is "$(git -C "$repo" status --porcelain)" "")"
check "no scratch tree is left" "$(is "$(find "$out" -maxdepth 1 -name '.tree.*' | wc -l)" 0)"
again=$work/one-again
run "$repo" "$again" LEGION_BASE_SHA="$base" REGISTRY_MODE=head
check "another run writes the same tree bytes under the same key" \
  "$(cmp -s "$tar" "$(tar_of "$again" "$base")" && echo true || echo false)"
check "the tar holds regular files alone, with no directory entry and no set-id or sticky bit" \
  "$(is "$(tar -tvf "$tar" | awk '$1 !~ /^-/ || $1 ~ /[sStT]/' | wc -l)" 0)"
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
check "its key and tree's name are the base's: the same files are one build" \
  "$(is "$(key_of "$out" "$outside")" "$(key_of "$work/one" "$base")")"
check "its tree is the base's bytes" \
  "$(cmp -s "$(tar_of "$work/one" "$base")" "$(tar_of "$out" "$outside")" && echo true || echo false)"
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
check "it writes no step" "$(is "$steps" "")"
out=$work/readme-alone-head
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=head
check "the same commits as one change write the base" "$(is "$revisions" "$base")"
check "and one step, with no name" "$(is "$steps" "$(step "$base" "" "" "")")"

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
check "each has its own key and tree" "$(is "$(find "$out/trees" -name '*.tar' | wc -l)" 2)"
check "the entry's tree holds the entry's bytes" \
  "$(is "$(tar -xOf "$(tar_of "$out" "$first")" ./cmd/dispatch/main.go)" "package main // first")"
check "it writes one step, the base's build against the entry's, named by its commit and subject" \
  "$(is "$steps" "$(step "$base" "$first" "" "$first (entry 1: README and code)")")"

echo "case: a merged range whose README edit beside code a later entry puts back"
# HEAD's README is the base's, so a run of one change builds nothing; a merged range judges the
# first entry all the same, and the guard reads the builds below and at it.
git -C "$repo" checkout -q "$base"
printf 'package main // put back\n' > "$repo/packages/envoy/cmd/dispatch/main.go"
printf '# Dispatch\n\nEdited, then put back.\n' > "$repo/$readme"
edited=$(commit "entry 1: README and code")
git -C "$repo" show "$base:$readme" > "$repo/$readme"
commit "entry 2: the README put back" > /dev/null
check "HEAD's README is the base's" "$(git -C "$repo" diff --quiet "$base" HEAD -- "$readme" && echo true || echo false)"
out=$work/put-back
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=merged-range
check "it exits 0" "$(is "$status" 0)"
check "it writes the base and the entry that edits the README" "$(is "$revisions" "$base $edited")"
check "and the entry's step" "$(is "$steps" "$(step "$base" "$edited" "" "$edited (entry 1: README and code)")")"
out=$work/put-back-head
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=head
check "the same commits as one change write none" "$(is "$revisions" "")"
check "and no step" "$(is "$steps" "")"

echo "case: a merged range whose last entry edits the README beside code"
git -C "$repo" checkout -q "$route"
printf 'package main // last\n' > "$repo/packages/envoy/cmd/dispatch/main.go"
printf '# Dispatch\n\nLast.\n' > "$repo/$readme"
last=$(commit "entry 2: README and code")
out=$work/last-entry
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=merged-range
check "it writes the entry below it alone: the working tree's build is the workspace's" \
  "$(is "$revisions" "$route")"
check "its step is the entry below against the working tree's build, named by the last entry" \
  "$(is "$steps" "$(step "$route" "" "" "$last (entry 2: README and code)")")"

echo "case: a merged range with no entry, whose README edit is the working tree's"
git -C "$repo" checkout -q "$base"
printf '# Dispatch\n\nUncommitted.\n' > "$repo/$readme"
out=$work/no-entry
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=merged-range
check "it writes the base" "$(is "$revisions" "$base")"
check "and one step, with no name" "$(is "$steps" "$(step "$base" "" "" "")")"
git -C "$repo" checkout -q -- "$readme"

echo "case: a merged range whose revisions hold the same files at two commits"
# Entry 1 edits the README beside code (the base and entry 1 are built), entry 2 changes only a
# file outside packages/envoy, entry 3 edits the README beside code (entries 2 and 3 are built),
# and entry 4, the last, changes nothing the README step reads. Entries 1 and 2 hold the same
# packages/envoy.
git -C "$repo" checkout -q "$base"
printf 'package main // one\n' > "$repo/packages/envoy/cmd/dispatch/main.go"
printf '# Dispatch\n\nOne.\n' > "$repo/$readme"
one=$(commit "entry 1: README and code")
printf 'outside, two\n' > "$repo/other/x.txt"
two=$(commit "entry 2: outside packages/envoy")
printf 'package main // three\n' > "$repo/packages/envoy/cmd/dispatch/main.go"
printf '# Dispatch\n\nThree.\n' > "$repo/$readme"
printf 'example.invalid/three v0.0.1 h1:three\n' > "$repo/packages/envoy/go.sum"
three=$(commit "entry 3: README, code and go.sum")
printf 'outside, four\n' > "$repo/other/x.txt"
commit "entry 4: outside packages/envoy" > /dev/null
out=$work/shared
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=merged-range
check "it exits 0" "$(is "$status" 0)"
check "it writes the four revisions in the guard's order" "$(is "$revisions" "$base $one $two $three")"
check "the two commits of the same files share one key" \
  "$([[ $(key_of "$out" "$one") =~ ^[0-9a-f]{64}$ ]] && [ "$(key_of "$out" "$one")" = "$(key_of "$out" "$two")" ] && echo true || echo false)"
check "which names one tree" "$([ -f "$(tar_of "$out" "$one")" ] && echo true || echo false)"
check "so the four revisions write three trees" "$(is "$(find "$out/trees" -name '*.tar' | wc -l)" 3)"
check "a change to a file the build reads makes another key" \
  "$(is "$(printf '%s\n' $keys | sort -u | wc -l)" 3)"
check "the three revisions of the same go.mod and go.sum share one module key" \
  "$([ "$(mods_of "$out" "$base")" = "$(mods_of "$out" "$one")" ] && [ "$(mods_of "$out" "$one")" = "$(mods_of "$out" "$two")" ] && echo true || echo false)"
check "a change to go.sum makes another module key, so two module trees" \
  "$([ "$(mods_of "$out" "$three")" != "$(mods_of "$out" "$two")" ] && [ "$(find "$out/mods" -mindepth 1 -maxdepth 1 -type d | wc -l)" = 2 ] && echo true || echo false)"
check "it writes a step for each entry that edits the README, in order" \
  "$(is "$steps" "$(step "$base" "$one" "" "$one (entry 1: README and code)")
$(step "$two" "$three" "" "$three (entry 3: README, code and go.sum)")")"

echo "case: the migrations a change adds"
migrations=packages/envoy/internal/dispatch/store/migrations
git -C "$repo" checkout -q "$base"
mkdir -p "$repo/$migrations"
printf 'SELECT 1;\n' > "$repo/$migrations/0001_held.up.sql"
saved_base=$base
base=$(commit "a base that holds a migration")
printf '# Dispatch\n\nMigrations.\n' > "$repo/$readme"
printf -- '-- edited\nSELECT 1;\n' > "$repo/$migrations/0001_held.up.sql"
printf 'SELECT 2;\n' > "$repo/$migrations/0002_added.up.sql"
printf 'SELECT 3;\n' > "$repo/$migrations/0003_added.up.sql"
git -C "$repo" add -- "$migrations"
out=$work/migrations
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=head
check "it exits 0" "$(is "$status" 0)"
check "its step lists the migrations the change adds, and not the one it edits" \
  "$(is "$steps" "$(step "$base" "" "0002_added.up.sql/0003_added.up.sql" "")")"
entry=$(commit "entry 1: README and migrations")
out=$work/migrations-entry
run "$repo" "$out" LEGION_BASE_SHA="$base" REGISTRY_MODE=merged-range
check "an entry's step lists the migrations the entry adds" \
  "$(is "$steps" "$(step "$base" "" "0002_added.up.sql/0003_added.up.sql" "$entry (entry 1: README and migrations)")")"
git -C "$repo" checkout -q "$saved_base"
base=$saved_base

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
check "its tree is the full checkout's bytes, under the same key" \
  "$(cmp -s "$(tar_of "$work/one" "$base")" "$(tar_of "$out" "$base")" && echo true || echo false)"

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

summary "revisions.sh writes the changes dispatch-readme-guard judges and the trees it builds"
