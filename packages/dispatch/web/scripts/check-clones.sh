#!/usr/bin/env bash
# Run the clone gate (`bun run check:clones`, clone-gate.ts) for //packages/dispatch:check_clones,
# started from the checkout's root (checkout.sh), with Bazel's pinned Bun first on PATH and the jscpd
# of Bazel's install, which JSCPD_BIN names: a checkout with no node_modules of its own, such as a
# private worktree, runs the gate unchanged.
# The gate reads its base's baseline out of git history, so it runs in the checkout and not a copy.
# BASE becomes --base only on a local run, one with no CI_COMPARISON_KIND and no GITHUB_EVENT_NAME;
# the gate reads its base from the event on CI, and decides what CI_COMPARISON_KIND says.
#
# Usage (the target's args): check-clones.sh <bun> <@bun_deps package.json>, two runfiles paths.
set -euo pipefail

usage='usage: check-clones.sh <bun> <@bun_deps package.json>'
bun="$TEST_SRCDIR/${1:?$usage}"
deps=$(dirname "$(readlink -f "$TEST_SRCDIR/${2:?$usage}")")

jscpd=$deps/packages/dispatch/node_modules/.bin/jscpd
if [ ! -x "$jscpd" ]; then
  jscpd=$deps/node_modules/.bin/jscpd
fi
if [ ! -x "$jscpd" ]; then
  echo "check-clones.sh: Bazel's install ($deps) holds no jscpd in packages/dispatch/node_modules/.bin or node_modules/.bin" >&2
  exit 2
fi
export JSCPD_BIN=$jscpd
PATH="$(dirname "$bun"):$PATH"
export PATH

cd packages/dispatch
if [ "${CI_COMPARISON_KIND+set}" != set ] && [ -z "${GITHUB_EVENT_NAME:-}" ] && [ -n "${BASE:-}" ]; then
  exec bun run check:clones --base "$BASE"
fi
exec bun run check:clones
