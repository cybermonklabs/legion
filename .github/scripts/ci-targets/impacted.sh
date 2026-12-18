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
# With a third argument, it also writes there the base's tests, each with its size, tags and
# timeout (`bazel query 'tests(//...)' --output=streamed_jsonproto` in the base's worktree, whose
# Bazel server bazel-diff left loaded), for .github/scripts/ci-targets/timeout_raises.py to compare
# the head's with. Where the commits cannot be compared, it writes no such file.
#
# Usage: impacted.sh <base sha> <out file> [<base tests file>]   (run from the repository's root,
# HEAD checked out). BAZEL names the Bazel command (default: the bazel on PATH); BAZEL_DIFF the
# bazel-diff command (default: bazel-diff, which setup-bazel installs with `bazel-diff: true`). The
# out file holds one label per line.
set -euo pipefail

if [ "$#" -ne 2 ] && [ "$#" -ne 3 ]; then
  echo "usage: $0 <base sha> <out file> [<base tests file>]" >&2
  exit 2
fi
base=$1
out=$2
base_tests=${3:-}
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
if [ -n "$base_tests" ]; then
  (cd "$worktree" && "$bazel" query 'tests(//...)' --output=streamed_jsonproto --noproto:rule_inputs_and_outputs \
    --noproto:locations --proto:output_rule_attrs=size,tags,timeout) > "$scratch/base-tests.jsonl"
  mv "$scratch/base-tests.jsonl" "$base_tests"
  echo "impacted.sh: wrote the base's $(grep -c '"RULE"' "$base_tests" || true) test rules to $base_tests" >&2
fi
"$tool" generate-hashes --workspacePath "$root" --bazelPath "$bazel" --partialGraph --baseHashes "$scratch/base.json" \
  --partialGraphRebuildPattern go.mod --partialGraphRebuildPattern go.sum --partialGraphRebuildPattern go.work.sum \
  "$scratch/head.json" >&2
"$tool" get-impacted-targets --startingHashes "$scratch/base.json" --finalHashes "$scratch/head.json" \
  --output "$scratch/impacted.txt" >&2
tr -s ' \t' '\n\n' < "$scratch/impacted.txt" | sed '/^$/d' > "$out"
echo "impacted.sh: bazel-diff found $(wc -l < "$out") impacted targets between $base and HEAD" >&2
