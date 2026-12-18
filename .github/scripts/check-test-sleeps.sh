#!/usr/bin/env bash
# check-test-sleeps.sh: testsleep's rule over the tests of the Go modules of go.work (packages/daemon,
# packages/envoy, packages/envoy/infra, tools, and the root module once go.work names it): no
# real-clock sleep past the list packages/envoy/internal/lint/testsleep/sleeps.txt, and a list that
# only gets shorter. The command sleeplist (packages/envoy/internal/lint/testsleep/sleeplist) reads
# each test file by its syntax, follows the structural moves of tools/moves/registry in the order
# main's first-parent history applies them, which it reads with git, and judges the tree against
# the list and the list against the list and the seed at the change's base, TEST_SLEEPS_BASE, which
# this script reads out of git and hands it as files: the base's paths, its go.work, go.mod files
# and maps (and, where the base holds #6934's list and no seed, the list's first expansion, the
# seed's files, whose census there bounds the seed), and the renames git finds between the base and
# HEAD (git diff -M). From them sleeplist composes the relation from the base to HEAD, so a file
# the rule read at the base is counted and must be read wherever it went, and a line follows its
# file. Each finding is a line "<file>:<line>[:<column>]: testsleep: <detail>".
#
# The Bazel test //.github/scripts:check_test_sleeps runs it through with-legion-base.sh, which sets
# TEST_SLEEPS_BASE from LEGION_BASE_SHA, or sets nothing where the run carries the no-base fact
# CI_COMPARISON_KIND=none; then the list is judged against the seed alone, which proves no
# shrink-only result. The target gives the sleeplist that Bazel built in TEST_SLEEPS_CHECK, a path
# of its runfiles, and this script hands sleeplist the runfiles' root, where each module root of
# go.work must be, so that a target whose data leave a module out fails naming it; without it, as
# in a run by hand, this script builds sleeplist with the host go. Either way sleeplist refuses a
# go.work that drops one of the four modules the rule was widened to, and a module root that gave
# it no test file to read.
# git fetches a file of the base that the blobless checkout lacks as it reads it.
#
# Exits 0 with no finding, 1 with one, and 2 when it has neither a base nor the no-base fact, when
# the base holds no list, or when it cannot read the base's list, seed, files or renames.
#
# Run in the checkout: TEST_SLEEPS_BASE=<commit> .github/scripts/check-test-sleeps.sh, or
# CI_COMPARISON_KIND=none .github/scripts/check-test-sleeps.sh.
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
  if grep -qxF "$seed" <<<"$held"; then
    if ! git show "$base:$seed" >"$work/seed"; then
      echo "::error::check-test-sleeps.sh: git cannot read $seed at the base $base" >&2
      exit 2
    fi
    args+=(-base-seed "$work/seed")
  elif [ -f "$seed" ]; then
    mapfile -t seeded < <(awk '!/^#/ && NF {print $1}' "$seed")
    extract+=("${seeded[@]}")
  fi
  if ! git ls-tree -r --name-only "$base" >"$work/base-files"; then
    echo "::error::check-test-sleeps.sh: git cannot read the tree of the base $base" >&2
    exit 2
  fi
  printf '%s\n' go.work "${extract[@]}" >"$work/wanted"
  mapfile -t present < <(grep -xF -f "$work/wanted" "$work/base-files" || true; grep -E '(^|/)go\.mod$|^tools/moves/registry/[^/]+/manifest\.json$' "$work/base-files" || true)
  mkdir "$work/tree"
  if ! git archive "$base" -- "${present[@]}" >"$work/tree.tar" || ! tar -x -C "$work/tree" -f "$work/tree.tar"; then
    echo "::error::check-test-sleeps.sh: git cannot read go.work, the go.mod files, the maps or the seed's files at the base $base" >&2
    exit 2
  fi
  args+=(-base-tree "$work/tree" -base-files "$work/base-files")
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
