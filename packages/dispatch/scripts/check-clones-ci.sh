#!/usr/bin/env bash
# Run the clone scan in the Bun runner's copy, with the exact comparison base from CI.
# Borrow only git objects from the checkout; the copy's index and fetches stay private.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../../.."
export JSCPD_BIN="$PWD/packages/dispatch/node_modules/.bin/jscpd"
if [ "${CI_COMPARISON_KIND+set}" = set ] && [ -z "${LEGION_BASE_SHA:-}" ]; then
  cd packages/dispatch
  exec bun run check:clones
fi
: "${LEGION_BASE_SHA:?check-clones-ci.sh: LEGION_BASE_SHA must name the change base}"
checkout=$(dirname "$(readlink -f "$TEST_SRCDIR/_main/.bazelrc")")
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
