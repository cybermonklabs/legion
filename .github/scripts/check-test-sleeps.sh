#!/usr/bin/env bash
# check-test-sleeps.sh: testsleep's rule over the tests of the Go modules of go.work (packages/daemon,
# packages/envoy, packages/envoy/infra, tools, and the root module once go.work names it): no
# real-clock sleep past the list packages/envoy/internal/lint/testsleep/sleeps.txt, and a list that
# only gets shorter. The command sleeplist (packages/envoy/internal/lint/testsleep/sleeplist) reads
# each test file by its syntax, follows the structural moves of tools/moves/registry in the order
# main's first-parent history applies them, which it reads with git, and judges the tree against
# the list and the list against the list and the seed at the change's base, TEST_SLEEPS_BASE, which
# this script reads out of git and hands it as files: the base's paths, its go.work, go.mod files
# and maps, the renames git finds between the base and HEAD (git diff -M), and, where the base holds
# #6934's list and no seed (the list's first expansion), the seed's files at the commit whose census
# bounds the seed, with that commit's paths, go.work, go.mod files and maps where it is not the
# base. That commit is the base, or, on a run that checks a merged range (REGISTRY_MODE=merged-range,
# which ci-leg.sh exports on a merge group, a dispatch of main and the merge bot's group route), the
# commit that the first first-parent entry of base..HEAD that adds the seed was merged onto, its
# first parent. There the script also hands sleeplist that entry, found whether or not HEAD still
# holds the seed, with its list, seed and tree and git's renames from the base to it and from it to
# HEAD: the list and the seed the entry added are judged against the base, its seed against that
# census, as its own pull request's would be, and HEAD's list and seed against the entry's, which
# only get shorter. From them sleeplist composes the relation from the base to HEAD, so
# a file the rule read at the base is counted and must be read wherever it went, and a line follows
# its file. Each finding is a line "<file>:<line>[:<column>]: testsleep: <detail>".
#
# The Bazel test //.github/scripts:check_test_sleeps runs it through with-legion-base.sh, which sets
# TEST_SLEEPS_BASE from LEGION_BASE_SHA, or sets nothing where the run carries the no-base fact
# CI_COMPARISON_KIND=none; then the list is judged against the seed alone, which proves no
# shrink-only result. The target gives the sleeplist that Bazel built in TEST_SLEEPS_CHECK, a path
# of its runfiles, and this script hands sleeplist the runfiles' root, where each module root of
# go.work must be, so that a target whose data leave a module out fails naming it; without it, as
# in a run by hand, this script builds sleeplist with the host go. Either way sleeplist refuses a
# go.work that drops one of the four modules the rule was widened to, and a module root that gave
# it no test file to read. The target inherits REGISTRY_MODE from the test leg.
# git fetches a file of the base that the blobless checkout lacks as it reads it.
#
# Exits 0 with no finding, 1 with one, and 2 when it has neither a base nor the no-base fact, when
# the base holds no list, or when it cannot read the base's list, seed, files or renames, the entry
# that adds the seed, or the files of the commit under it.
#
# Run in the checkout: [REGISTRY_MODE=merged-range] TEST_SLEEPS_BASE=<commit>
# .github/scripts/check-test-sleeps.sh, or CI_COMPARISON_KIND=none .github/scripts/check-test-sleeps.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../.." && pwd)
cd "$root"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

args=(check -root "$root")
if [ -n "${TEST_SLEEPS_CHECK:-}" ]; then
  sleeplist=${TEST_SRCDIR:?check-test-sleeps.sh: TEST_SLEEPS_CHECK names a runfile, and TEST_SRCDIR is unset}/_main/$TEST_SLEEPS_CHECK
  args+=(-data "$TEST_SRCDIR/_main")
else
  sleeplist=$work/sleeplist
  (cd packages/envoy && go build -o "$sleeplist" ./internal/lint/testsleep/sleeplist)
fi

list=packages/envoy/internal/lint/testsleep/sleeps.txt
seed=packages/envoy/internal/lint/testsleep/seed.txt

# read_tree <commit> <name> [<file>...]: writes the paths of commit to $work/<name>-files, and its
# go.work, go.mod files and maps, and each of the files that it holds, to the directory $work/<name>.
read_tree() {
  local commit=$1 name=$2
  local -a present
  shift 2
  if ! git ls-tree -r --name-only "$commit" >"$work/$name-files"; then
    echo "::error::check-test-sleeps.sh: git cannot read the tree of $commit" >&2
    exit 2
  fi
  printf '%s\n' go.work "$@" >"$work/$name-wanted"
  mapfile -t present < <(grep -xF -f "$work/$name-wanted" "$work/$name-files" || true; grep -E '(^|/)go\.mod$|^tools/moves/registry/[^/]+/manifest\.json$' "$work/$name-files" || true)
  mkdir "$work/$name"
  if ! git archive "$commit" -- "${present[@]}" >"$work/$name.tar" || ! tar -x -C "$work/$name" -f "$work/$name.tar"; then
    echo "::error::check-test-sleeps.sh: git cannot read go.work, the go.mod files, the maps or the seed's files at $commit" >&2
    exit 2
  fi
}

if [ -n "${TEST_SLEEPS_BASE:-}" ]; then
  base=$TEST_SLEEPS_BASE
  args+=(-base "$base")
  if ! held=$(git ls-tree --name-only "$base" -- "$list" "$seed"); then
    echo "::error::check-test-sleeps.sh: git cannot read the tree of the base $base" >&2
    exit 2
  fi
  if ! grep -qxF "$list" <<<"$held"; then
    echo "::error::check-test-sleeps.sh: the base $base holds no $list: a base holds the list, and only a run with no base (CI_COMPARISON_KIND=none) judges the seed alone" >&2
    exit 2
  fi
  if ! git show "$base:$list" >"$work/list"; then
    echo "::error::check-test-sleeps.sh: git cannot read $list at the base $base" >&2
    exit 2
  fi
  args+=(-base-list "$work/list")
  extract=()
  census=$base
  if grep -qxF "$seed" <<<"$held"; then
    if ! git show "$base:$seed" >"$work/seed"; then
      echo "::error::check-test-sleeps.sh: git cannot read $seed at the base $base" >&2
      exit 2
    fi
    args+=(-base-seed "$work/seed")
  else
    seeding=
    if [ -f "$seed" ]; then
      seeding=$seed
    fi
    if [ "${REGISTRY_MODE:-}" = merged-range ]; then
      if ! entries=$(git log --first-parent --diff-merges=first-parent --diff-filter=A --no-patch --format=%H "$base..HEAD" -- "$seed"); then
        echo "::error::check-test-sleeps.sh: git cannot read which first-parent entry of $base..HEAD adds $seed" >&2
        exit 2
      fi
      entry=${entries##*$'\n'}
      if [ -n "$entry" ]; then
        if ! census=$(git rev-parse --verify --end-of-options "$entry^1") ||
          ! git show "$entry:$list" >"$work/entry-list" || ! git show "$entry:$seed" >"$work/entry-seed" ||
          ! git diff -M --diff-filter=R --name-status "$base" "$entry" >"$work/entry-renames" ||
          ! git diff -M --diff-filter=R --name-status "$entry" HEAD >"$work/after-entry-renames"; then
          echo "::error::check-test-sleeps.sh: git cannot read the first parent, the list, the seed or the renames of $entry, the entry that adds $seed" >&2
          exit 2
        fi
        read_tree "$entry" entry
        args+=(-entry "$entry" -entry-list "$work/entry-list" -entry-seed "$work/entry-seed" -entry-tree "$work/entry"
          -entry-files "$work/entry-files" -entry-renames "$work/entry-renames" -after-entry-renames "$work/after-entry-renames")
        seeding=$work/entry-seed
      fi
    fi
    if [ -n "$seeding" ]; then
      mapfile -t seeded < <(awk '!/^#/ && NF {print $1}' "$seeding")
      extract+=("${seeded[@]}")
    fi
  fi
  if [ "$census" = "$base" ]; then
    read_tree "$base" base "${extract[@]}"
  else
    read_tree "$base" base
    read_tree "$census" census "${extract[@]}"
    args+=(-census "$census" -census-tree "$work/census" -census-files "$work/census-files")
  fi
  args+=(-base-tree "$work/base" -base-files "$work/base-files")
  if ! git diff -M --diff-filter=R --name-status "$base" HEAD >"$work/renames"; then
    echo "::error::check-test-sleeps.sh: git cannot read the renames between the base $base and HEAD" >&2
    exit 2
  fi
  args+=(-renames "$work/renames")
elif [ "${CI_COMPARISON_KIND:-}" = none ]; then
  args+=(-no-base)
else
  echo "::error::check-test-sleeps.sh: TEST_SLEEPS_BASE is not set and the run carries no CI_COMPARISON_KIND=none: with-legion-base.sh sets one of them" >&2
  exit 2
fi
"$sleeplist" "${args[@]}"
