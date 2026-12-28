#!/usr/bin/env bash
set -euo pipefail

provider=$(cd "$(dirname "${BASH_SOURCE[0]}")/../session-front-door" && pwd -P)
metafiles=${1:-}
mkdir -p dist bin

metadata=()
if [ -n "$metafiles" ]; then metadata=("--metafile=$metafiles/session-front-door.json"); fi
bun build "$provider/provider.ts" --outfile dist/session-front-door.js --target bun --format esm "${metadata[@]}"
for command in lease-check canary check; do
  name=omp-session-store-$command
  metadata=()
  if [ -n "$metafiles" ]; then metadata=("--metafile=$metafiles/$name.json"); fi
  bun build "$provider/$command.ts" --outfile "bin/$name" --target bun --format esm \
    --banner '#!/usr/bin/env bun' "${metadata[@]}"
  chmod 0755 "bin/$name"
done
