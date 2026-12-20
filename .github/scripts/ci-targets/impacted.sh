#!/usr/bin/env bash
# impacted: the Bazel targets a change impacts, by bazel-diff between the change's base and HEAD.
# The `targets` job of .github/workflows/ci.yaml runs it on the pull_request route alone (the route
# .github/scripts/ci-route.sh names), with the base .github/scripts/edited-migrations-base.sh
# printed, and .github/scripts/ci-targets/targets.py reads what it writes; every other route selects
# from //... without it.
#
# It is the invocation the configured planner made before the Bazel graph chose CI's work, moved
# here whole: both commits are hashed in this run, the base in a worktree
# of its own under the scratch directory, so the checkout is never replaced; no hash file of
# another run takes part. The head's hashes are a partial graph rebuilt where go.mod, go.sum or
# go.work.sum changed, as there. The base's worktree and its Bazel output base are removed at the
# end, pass or fail. The checkout holds the base's history without file contents, so git fetches
# the files of the base that HEAD does not share, in one batch, as it makes the worktree.
#
# Where the two commits cannot be compared, the base holding no MODULE.bazel or the two naming
# different Bazel versions in .bazelversion, bazel-diff's hashes of one would not be the other's,
# so it writes the one pattern //... and targets.py selects every test, as the planner did.
#
# Usage: impacted.sh <base sha> <out file>   (run from the repository's root, HEAD checked out)
# BAZEL names the Bazel command (default: the bazel on PATH); BAZEL_DIFF the bazel-diff command
# (default: bazel-diff, which setup-bazel installs with `bazel-diff: true`). The out file holds one
# label per line.
. "$(dirname "${BASH_SOURCE[0]}")/../ci-log-command.sh" || exit "$?"
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: $0 <base sha> <out file>" >&2
  exit 2
fi
base=$1
out=$2
root=$(pwd)
bazel=${BAZEL:-$(command -v bazel)}
tool=${BAZEL_DIFF:-bazel-diff}
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(dirname "${BASH_SOURCE[0]}")/../ci-log-guard.sh"

git cat-file -e "$base^{commit}" 2>/dev/null || {
  { printf '%s' "impacted.sh: the base $base is not a commit the checkout holds; the targets job's step \"Fetch HEAD's and main's history, without their files\" (.github/scripts/fetch-main-history.sh) fetches the history it is in" | ci_log_command error || exit "$?"; }
  exit 1
}

if ! git cat-file -e "$base:MODULE.bazel" 2>/dev/null ||
  [ "$(git show "$base:.bazelversion" 2>/dev/null)" != "$(git show HEAD:.bazelversion 2>/dev/null)" ]; then
  echo "impacted.sh: the base $base has no MODULE.bazel or another .bazelversion than HEAD, so bazel-diff cannot compare them: every test is selected" >&2
  echo '//...' > "$out"
  exit 0
fi

scratch=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/impacted.XXXXXX")
worktree=$scratch/base
cleanup() {
  if [ -d "$worktree" ]; then
    (cd "$worktree" && "$bazel" clean --expunge 1>&2) || true
    git -C "$root" worktree remove --force "$worktree" 1>&2 || true
  fi
  rm -rf "$scratch"
}
trap cleanup EXIT

ci_log_guard git -C "$root" worktree add --quiet --detach "$worktree" "$base"
ci_log_guard "$tool" generate-hashes --workspacePath "$worktree" --bazelPath "$bazel" --partialGraph "$scratch/base.json"
ci_log_guard "$tool" generate-hashes --workspacePath "$root" --bazelPath "$bazel" --partialGraph --baseHashes "$scratch/base.json" \
  --partialGraphRebuildPattern go.mod --partialGraphRebuildPattern go.sum --partialGraphRebuildPattern go.work.sum \
  "$scratch/head.json"
"$tool" get-impacted-targets --startingHashes "$scratch/base.json" --finalHashes "$scratch/head.json" \
  --output "$scratch/impacted.txt" >&2
tr -s ' \t' '\n\n' < "$scratch/impacted.txt" | sed '/^$/d' > "$out"
echo "impacted.sh: bazel-diff found $(wc -l < "$out") impacted targets between $base and HEAD" >&2
