#!/usr/bin/env bash
# base-tool.sh <frozen rc> <label> [<argument>...]: runs the Bazel binary target <label>, built from
# the change base, with the arguments; the tool's standard output is this script's, and its exit
# status is this script's. leg-failed-targets.sh always runs merge-bot-check failed-targets through
# it. ci-leg.sh's verdict step runs the verdict reader (bazel-cache verdict) through it only where
# the reader does not build from the tree under test, so the common path keeps the leg's warm
# server. Its tests are in ci-leg.test.sh. Run it from the checkout's root.
#
# A tool built from the tree under test cannot run where the group breaks the compile of a package
# the tool depends on. The leg would then have no verdict, or no failed-target file, exactly when
# its failed targets name the member that broke the build (staging run 51114548132, where
# packages/envoy/internal/bus did not compile, so neither did merge-bot-check). The change base is
# the commit base.txt names (LEGION_BASE_SHA, which ci-leg.sh exports): a commit of main that every
# leg of the run shares, so each leg builds the same tool. An argument a caller adds therefore works
# only once main's tool takes it.
#
# The script checks the base out in a worktree of its own under RUNNER_TEMP. The checkout holds the
# base's history without its files, so git fetches the files of the base that HEAD does not share
# as it makes the worktree. There it runs `bazel --bazelrc=<frozen rc> run --config=ci`. That Bazel
# reads ~/.bazelrc, as every Bazel command of the job does, so it has setup-bazel's repository cache
# and remote cache. The frozen rc's lines are all test:ci, so they reach no `run`. The worktree has
# an output base of its own, under the same output root. At exit, pass or fail, the script expunges
# that output base and removes the worktree. The tool's working directory is not the checkout's, so
# a caller passes it absolute paths only. Under that `bazel run`, BUILD_WORKSPACE_DIRECTORY names the
# base worktree, not the checkout: merge-bot-check's --workspace default (failed_targets.go) and its
# checkoutDir() (main_history.go) would read the base. So a caller names the checkout itself, as
# leg-failed-targets.sh does with --workspace.
#
# A run outside GitHub Actions with no change base (CI_COMPARISON_KIND=none, the fact ci-leg.sh
# exports in place of LEGION_BASE_SHA) has nothing else to build the tool from, so it builds it from
# the checkout, under the frozen rc, as the leg's own Bazel server. Any other LEGION_BASE_SHA that is
# not one 40-hex commit id, an unset one included, fails the script by name before it runs Bazel or
# git.
set -euo pipefail
shopt -s inherit_errexit

[ "$#" -ge 2 ] || { echo "usage: base-tool.sh <frozen rc> <label> [<argument>...]" >&2; exit 2; }
rc=$1 label=$2
shift 2
temp="${RUNNER_TEMP:?RUNNER_TEMP must name the runner temporary directory}"
base=${LEGION_BASE_SHA:-}

fail() {
  echo "::error::base-tool.sh: $label: $*" >&2
  exit 1
}

if [ -z "$base" ] && [ "${CI_COMPARISON_KIND:-}" = none ]; then
  echo "base-tool.sh: $label: no change base (CI_COMPARISON_KIND=none), so it is built from the checkout" >&2
  exec bazel --bazelrc="$rc" run --config=ci "$label" -- "$@"
fi
[[ $base =~ ^[0-9a-f]{40}$ ]] ||
  fail "no change base to build it from: LEGION_BASE_SHA is \"$base\", not the commit id base.txt names"

dir=$(mktemp -d "$temp/base-tool.XXXXXX")
tree=$dir/base
cleanup() {
  if [ -d "$tree" ]; then
    (cd "$tree" && bazel --bazelrc="$rc" clean --expunge) >&2 || true
    git worktree remove --force "$tree" >&2 || true
  fi
  rm -rf "$dir"
}
trap cleanup EXIT
git worktree add --quiet --detach "$tree" "$base" >&2 ||
  fail "git could not check out the change base $base"
(
  cd "$tree"
  bazel --bazelrc="$rc" run --config=ci "$label" -- "$@"
)
