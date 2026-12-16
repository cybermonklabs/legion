#!/usr/bin/env bash
# The dispatch-ui job's build of the dashboard and the checks over it, in their order
# (//packages/dispatch:build, which runs it from this package's directory of its copy; run it from
# packages/dispatch). It changes no directory itself, so the census of the package's scripts
# (web/scripts/census/groups/scripts.ts) reads each command it runs from that directory.
#
# The build writes web/dist/THIRD_PARTY_NOTICES.txt, failing on a bundled package whose license
# cannot be determined; the listing shows the build shipped it. Every build writes each chunk's
# hidden source map to web/dist/source-maps (web/vite.config.ts). `--manifest` is for the chunk
# check: it writes web/dist/.vite/manifest.json, which no later check reads. The server refuses
# to boot on a build holding a file over 8 MiB in web/dist/assets or web/dist/source-maps (it
# publishes both to its database at boot), which would stall a roll; the size check refuses the
# build here instead. The build runs with --bun, which runs vite (a node_modules/.bin program whose
# first line is `#!/usr/bin/env node`) in Bun's own runtime, so //packages/dispatch:build starts no
# host node and holds none of its bytes in its key (tools/bazelci/runtimeinputs/named_runner_tools.txt).
set -euo pipefail

bun run --bun build:web -- --manifest
ls -l web/dist/THIRD_PARTY_NOTICES.txt
bun web/scripts/today-chunks.ts dist
bun run check:classes
bun run check:asset-sizes
