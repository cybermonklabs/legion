#!/usr/bin/env bash
# The dispatch-ui job's build of the dashboard and the checks over it, in their order
# (//packages/dispatch:build, which runs it from this package's directory of its copy).
#
# The build writes web/dist/THIRD_PARTY_NOTICES.txt, failing on a bundled package whose license
# cannot be determined; the listing shows the build shipped it. The two flags are for the chunk
# check alone: `--manifest` writes web/dist/.vite/manifest.json, and `--sourcemap hidden` writes
# each chunk's .js.map and adds no sourceMappingURL comment to the chunk. `build:web` itself and
# every other build stay without them. What the two flags added is deleted before the class and
# size checks, so they read the files of a build without them: a source map can pass the 8 MiB
# the size check holds each file of web/dist/assets to. The server refuses to boot on a build
# holding an asset over 8 MiB (it publishes every asset to its database at boot), which would
# stall a roll; the size check refuses the build here instead.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

bun run build:web -- --manifest --sourcemap hidden
ls -l web/dist/THIRD_PARTY_NOTICES.txt
bun web/scripts/today-chunks.ts dist
find web/dist -type f -name '*.map' -delete
rm -rf web/dist/.vite
bun run check:classes
bun run check:asset-sizes
