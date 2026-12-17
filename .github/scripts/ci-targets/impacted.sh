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
# IMPACTED_STATE, which bazel/prepush.sh sets and CI does not, names a directory this script keeps
# between its runs on one machine: <dir>/base, a worktree it checks out at each run's base and
# leaves, so its Bazel server and output base stay warm, and <dir>/hashes/<base sha>.json, the
# base's hashes, which it writes once and reads in each later run with that base. The caller names
# a directory of its own for each bazel-diff and each set of Bazel options, as the hashes depend on
# both. Without it, each run hashes its base in a worktree it makes and removes.
#
# Usage: impacted.sh <base sha> <out file>   (run from the repository's root, HEAD checked out)
# BAZEL names the Bazel command (default: the bazel on PATH); BAZEL_DIFF the bazel-diff command
# (default: bazel-diff, which setup-bazel installs with `bazel-diff: true`); BAZEL_STARTUP_OPTIONS,
# which bazel/prepush.sh sets and CI does not, the space-separated startup options of every Bazel
# command it and bazel-diff run. The out file holds one label per line.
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
startup=()
read -r -a startup_words <<< "${BAZEL_STARTUP_OPTIONS:-}"
[ "${#startup_words[@]}" -eq 0 ] || startup=(--bazelStartupOptions "${startup_words[*]}")

git cat-file -e "$base^{commit}" 2>/dev/null || {
  echo "::error::impacted.sh: the base $base is not a commit the checkout holds; the targets job's step \"Fetch HEAD's and main's history, without their files\" (.github/scripts/fetch-main-history.sh) fetches the history it is in" >&2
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
  if [ -d "$worktree" ] && [ -z "${IMPACTED_STATE:-}" ]; then
    (cd "$worktree" && "$bazel" ${startup_words[@]+"${startup_words[@]}"} clean --expunge 1>&2) || true
    git -C "$root" worktree remove --force "$worktree" 1>&2 || true
  fi
  rm -rf "$scratch"
}
trap cleanup EXIT

base_hashes=$scratch/base.json
if [ -n "${IMPACTED_STATE:-}" ]; then
  mkdir -p "$IMPACTED_STATE/hashes"
  base_hashes=$IMPACTED_STATE/hashes/$base.json
  worktree=$IMPACTED_STATE/base
fi
if [ -s "$base_hashes" ]; then
  echo "impacted.sh: the base's hashes are those an earlier run wrote, $base_hashes" >&2
else
  if [ -z "${IMPACTED_STATE:-}" ]; then
    git -C "$root" worktree add --quiet --detach "$worktree" "$base" >&2
  # A linked worktree's .git is a file; a directory without one, or another repository's
  # worktree, is made again.
  elif [ -f "$worktree/.git" ] &&
    [ "$(git -C "$worktree" rev-parse --show-toplevel 2>/dev/null)" = "$(cd "$worktree" && pwd -P)" ]; then
    rm -f "$(git -C "$worktree" rev-parse --absolute-git-dir)/index.lock"
    git -C "$worktree" checkout --quiet --detach --force "$base" >&2
    git -C "$worktree" clean -ffdq >&2
  else
    rm -rf "$worktree"
    git -C "$root" worktree add --quiet --force --detach "$worktree" "$base" >&2
  fi
  "$tool" generate-hashes --workspacePath "$worktree" --bazelPath "$bazel" ${startup[@]+"${startup[@]}"} \
    --partialGraph "$scratch/base.json" >&2
  [ "$base_hashes" = "$scratch/base.json" ] || mv -f "$scratch/base.json" "$base_hashes"
fi
"$tool" generate-hashes --workspacePath "$root" --bazelPath "$bazel" ${startup[@]+"${startup[@]}"} --partialGraph --baseHashes "$base_hashes" \
  --partialGraphRebuildPattern go.mod --partialGraphRebuildPattern go.sum --partialGraphRebuildPattern go.work.sum \
  "$scratch/head.json" >&2
"$tool" get-impacted-targets --startingHashes "$base_hashes" --finalHashes "$scratch/head.json" \
  --output "$scratch/impacted.txt" >&2
tr -s ' \t' '\n\n' < "$scratch/impacted.txt" | sed '/^$/d' > "$out"
echo "impacted.sh: bazel-diff found $(wc -l < "$out") impacted targets between $base and HEAD" >&2
