#!/usr/bin/env bash
set -euo pipefail

bun --bun run build --emptyOutDir --outDir ../preview/web
# server/build.ts prints its files, the service first: the executable takes each one as an entry
# point, so it holds the surface launcher's worker script beside the service.
server=$(bun run build:server .preview-bundle)
mapfile -t server_files <<<"$server"
bun build "${server_files[@]}" --compile \
  --reject-unresolved --no-compile-autoload-dotenv --no-compile-autoload-bunfig \
  --outfile preview/activity-server
install -m 0755 deploy/activity-preview.sh preview/activity-preview.sh
install -m 0644 deploy/legion-activity-preview.service deploy/legion-activity-preview.slice \
  deploy/legion-activity-git-token.service deploy/legion-activity-git-token.timer preview/
