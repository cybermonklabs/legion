#!/usr/bin/env bash
# Run the clone scan in the Bun runner's copy, with the exact comparison base from CI.
# Borrow only git objects from the checkout; the copy's index and fetches stay private.
set -euo pipefail

: "${LEGION_BASE_SHA:?check-clones-ci.sh: LEGION_BASE_SHA must name the change base}"
cd "$(dirname "${BASH_SOURCE[0]}")/../../.."
pin=$(readlink -e "$TEST_SRCDIR/_main/.bazelversion") || {
  echo "check-clones-ci.sh: missing .bazelversion runfile" >&2
  exit 2
}
checkout=$(dirname "$pin")
git_root=$(git -C "$checkout" rev-parse --show-toplevel) || {
  echo "check-clones-ci.sh: $checkout is not a git checkout" >&2
  exit 2
}
[[ "$git_root" == "$checkout" ]] || {
  echo "check-clones-ci.sh: $checkout is not the checkout root ($git_root)" >&2
  exit 2
}
objects=$(git -C "$checkout" rev-parse --path-format=absolute --git-common-dir)/objects
printf '%s\n' "$objects" > .git/objects/info/alternates
# The leg's validate step has checked that its checkout holds the base, so a base the copy cannot
# reach is a fault to name rather than one to fetch. The look runs before the promisor remote
# below, and with lazy fetching off, so it answers with the objects the copy holds.
if ! GIT_NO_LAZY_FETCH=1 git cat-file -e "$LEGION_BASE_SHA^{commit}" 2> /dev/null; then
  echo "check-clones-ci.sh: LEGION_BASE_SHA ($LEGION_BASE_SHA) names no commit the checkout holds: the job's step that runs .github/scripts/fetch-main-history.sh fetches HEAD's and main's whole history, and the base is a commit of it" >&2
  exit 2
fi
# The checkout holds the base's commits and trees without their files, so a base file the scan
# reads (`git cat-file blob <base>:<path>` for the clone baseline) is in none of the objects the
# copy borrows. The checkout's origin is the copy's promisor remote too, so git fetches that one
# file into the copy as the scan reads it, and the checkout's own object store is left as it is.
origin=$(git -C "$checkout" remote get-url origin)
git config remote.origin.url "$origin"
git config remote.origin.fetch '+refs/heads/*:refs/remotes/origin/*'
git config remote.origin.promisor true
git config remote.origin.partialclonefilter blob:none
git config core.repositoryformatversion 1
git config extensions.partialClone origin
cd packages/dispatch
exec bun run check:clones --base "$LEGION_BASE_SHA"
