#!/usr/bin/env bash
# Run the checkout's clone gate with Bazel's existing pinned Bun and jscpd install.
# The gate needs Git history, so checkout.sh starts this wrapper at the checkout root.
# Usage: check-clones.sh <bun runfile> <@bun_deps package.json runfile>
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
