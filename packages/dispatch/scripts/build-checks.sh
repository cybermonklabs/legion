#!/usr/bin/env bash
# The build of the dashboard and the checks over it, in their order, as //packages/dispatch:build
# runs them in a test-arm64 leg of ci.yaml (from this package's directory of its copy; run it from
# packages/dispatch). It changes no directory itself, so the census of the package's scripts
# (web/scripts/census/groups/scripts.ts) reads each command it runs from that directory.
#
# The build writes web/dist/THIRD_PARTY_NOTICES.txt, failing on a bundled package whose license
# cannot be determined; the listing shows the build shipped it. Every build writes each chunk's
# hidden source map to web/dist/source-maps (web/vite.config.ts). `--manifest` writes
# web/dist/.vite/manifest.json, which the chunk check and the route budgets read. The server refuses
# to boot on a build holding a file over 8 MiB in web/dist/assets or web/dist/source-maps (it
# publishes both to its database at boot), which would stall a roll; the size check refuses the
# build here instead.
set -euo pipefail

bun run build:web -- --manifest
ls -l web/dist/THIRD_PARTY_NOTICES.txt
bun web/scripts/today-chunks.ts dist
# A production build carries no test hook: main.tsx puts the page's query activity on the window
# (web/src/api/query-activity.ts) only in the test build (package.json's build:web:test), which
# this build is not, so it drops it. This reads the window property alone; the live feed's count
# of what it holds is dropped by the same switch (`TEST_HOOKS`) and has no name a chunk keeps.
# A build with no chunk to read is no pass.
if ! compgen -G 'web/dist/assets/*.js' >/dev/null; then
  echo "build-checks: web/dist/assets holds no .js chunk to read for the test hook" >&2
  exit 1
fi
if grep -l -- __dispatchQueryActivity web/dist/assets/*.js; then
  echo "build-checks: the chunks above carry the test build's __dispatchQueryActivity" >&2
  exit 1
fi
bun run check:bundle-budget
bun run check:classes
bun run check:asset-sizes
