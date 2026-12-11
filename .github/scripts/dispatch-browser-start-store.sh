#!/usr/bin/env bash
# Start the browser shard's S3-compatible store in the background.
# Its readiness and storage checks remain separate workflow steps.
# why: .github/ci-notes/dispatch-browser.md#file-store
set -euo pipefail

mkdir -p "$RUNNER_TEMP/weed"
nohup weed server -s3 -dir="$RUNNER_TEMP/weed" -ip=127.0.0.1 -s3.port=18333 \
  -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 \
  -master.raftHashicorp -master.raftBootstrap \
  > "$RUNNER_TEMP/weed.log" 2>&1 &
