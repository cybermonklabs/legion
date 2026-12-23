#!/usr/bin/env bash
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
  if [ -d "$worktree" ]; then
    (cd "$worktree" && "$bazel" clean --expunge 1>&2) || true
    git -C "$root" worktree remove --force "$worktree" 1>&2 || true
  fi
  rm -rf "$scratch"
}
trap cleanup EXIT

git -C "$root" worktree add --quiet --detach "$worktree" "$base" >&2
"$tool" generate-hashes --workspacePath "$worktree" --bazelPath "$bazel" --partialGraph "$scratch/base.json" >&2
"$tool" generate-hashes --workspacePath "$root" --bazelPath "$bazel" --partialGraph --baseHashes "$scratch/base.json" \
  --partialGraphRebuildPattern go.mod --partialGraphRebuildPattern go.sum --partialGraphRebuildPattern go.work.sum \
  "$scratch/head.json" >&2
"$tool" get-impacted-targets --startingHashes "$scratch/base.json" --finalHashes "$scratch/head.json" \
  --output "$scratch/impacted.txt" >&2
tr -s ' \t' '\n\n' < "$scratch/impacted.txt" | sed '/^$/d' > "$out"
echo "impacted.sh: bazel-diff found $(wc -l < "$out") impacted targets between $base and HEAD" >&2
