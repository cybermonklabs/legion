#!/usr/bin/env bash
# Run the clone scan in the Bun runner's copy against the change base's clone baseline, which the
# target declares: @dispatch_clone_base (bazel/change_base.bzl) holds the baseline's bytes at the
# change base, or the no-base fact, and CHANGE_BASE_STATE names its state file as a runfiles path.
# The gate asks git for its files and for its base, so the copy becomes a repository of its own,
# with an empty index: the scan's `git ls-files --others` then lists every file the target declares
# under its roots, as the checkout's index would, since the target declares no .gitignore. This
# script commits the base's baseline, at its path and alone, through an index of its own, and
# hands the gate that commit. It reads no history or index of the checkout's and fetches nothing.
set -euo pipefail

baseline=packages/dispatch/web/scripts/jscpd-baseline.json
fail() {
  echo "check-clones-ci.sh: $*" >&2
  exit 2
}
[ -n "${TEST_SRCDIR:-}" ] || fail "TEST_SRCDIR is unset: the script runs as the check_clones target"
[ -n "${CHANGE_BASE_STATE:-}" ] ||
  fail "CHANGE_BASE_STATE must name the change-base repository's state file, as a runfiles path"
state_file=$TEST_SRCDIR/$CHANGE_BASE_STATE
[ -f "$state_file" ] || fail "the change-base repository's state file $state_file is missing"
base=$(dirname "$state_file")
state=$(< "$state_file")
cd "$(dirname "${BASH_SOURCE[0]}")/../../.."
git init -q
args=()
case "$state" in
  none)
    export CI_COMPARISON_KIND=none
    ;;
  unset)
    fail "no change base: LEGION_BASE_SHA is unset in Bazel's environment, which the change-base repository reads. CI's test legs export it (.github/scripts/ci-leg.sh); outside CI, run LEGION_BASE_SHA=<commit> bazel test //packages/dispatch:check_clones, or pass --repo_env=LEGION_BASE_SHA=<commit>"
    ;;
  base)
    read_paths=$(< "$base/paths")
    [ "$read_paths" = "$baseline" ] ||
      fail "the change-base repository reads $(paste -sd ' ' <<< "$read_paths") at the base, and the gate's baseline is $baseline: name that path in MODULE.bazel's dispatch_clone_base"
    # A baseline the head moved away from the path the repository reads would leave the ratchet a
    # base with no baseline, which passes any head.
    [ -f "$baseline" ] ||
      fail "the head holds no $baseline, the path the change-base repository reads at the base: a moved baseline moves in MODULE.bazel's dispatch_clone_base too, and a missing one is written with \`bun run check:clones --update-baseline\`"
    index=$(mktemp -d)
    if [ -f "$base/files/$baseline" ]; then
      blob=$(git hash-object -w --stdin < "$base/files/$baseline")
      GIT_INDEX_FILE=$index/index git update-index --add --cacheinfo "100644,$blob,$baseline"
      holds="the base's $baseline alone"
    else
      holds="no file, as the base holds no $baseline"
    fi
    tree=$(GIT_INDEX_FILE=$index/index git write-tree)
    rm -rf -- "$index"
    commit=$(GIT_AUTHOR_NAME=check-clones-ci.sh GIT_AUTHOR_EMAIL=check-clones-ci.sh@example.invalid \
      GIT_AUTHOR_DATE='@0 +0000' GIT_COMMITTER_NAME=check-clones-ci.sh \
      GIT_COMMITTER_EMAIL=check-clones-ci.sh@example.invalid GIT_COMMITTER_DATE='@0 +0000' \
      git commit-tree -m "the change base's clone baseline" "$tree")
    echo "check-clones-ci.sh: the gate reads the change base's clone baseline (@dispatch_clone_base) at commit $commit, which holds $holds"
    args=(--base "$commit")
    ;;
  *)
    fail "the change-base repository's state file $state_file holds \"$state\", not base, none or unset"
    ;;
esac
cd packages/dispatch
exec bun run check:clones "${args[@]}"
