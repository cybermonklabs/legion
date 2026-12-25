#!/usr/bin/env bash
set -euo pipefail

bun --bun run build --emptyOutDir --outDir ../preview/web
bun run build:server .preview-bundle
bun build .preview-bundle/activity-server.js --compile --reject-unresolved \
  --no-compile-autoload-dotenv --no-compile-autoload-bunfig \
  --outfile preview/activity-server
install -m 0755 deploy/activity-preview.sh preview/activity-preview.sh
install -m 0644 deploy/legion-activity-preview.service deploy/legion-activity-preview.slice \
  deploy/legion-activity-git-token.service deploy/legion-activity-git-token.timer preview/
