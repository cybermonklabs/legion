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
if ! git cat-file -e "$LEGION_BASE_SHA^{commit}"; then
  # Like the native gate, fetch a base absent from a shallow checkout. This repository is the
  # test's throwaway copy, so a depth never changes the checkout's view of history.
  origin=$(git -C "$checkout" remote get-url origin)
  git fetch --no-tags --depth=1 "$origin" "$LEGION_BASE_SHA"
fi
cd packages/dispatch
exec bun run check:clones --base "$LEGION_BASE_SHA"
