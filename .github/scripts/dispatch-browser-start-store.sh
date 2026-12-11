#!/bin/sh
# Start the S3-compatible server the shard job's browser legs upload files through
# (.github/workflows/dispatch-browser.yaml), in the background, on 127.0.0.1:18333. The image's
# weed binary takes the image entrypoint's three flags and this job's two raft flags
# (.github/ci-notes/dispatch-browser.md#file-store says why each is there). Its data directory and
# its log, weed.log, go under $RUNNER_TEMP; the next step, dispatch-browser-wait-for-store.sh, waits
# for it to answer, and the job's file-store check (`one-collection.sh check`) reads the log.
set -eu
mkdir -p "$RUNNER_TEMP/weed"
nohup weed server -s3 -dir="$RUNNER_TEMP/weed" -ip=127.0.0.1 -s3.port=18333 \
  -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 \
  -master.raftHashicorp -master.raftBootstrap \
  > "$RUNNER_TEMP/weed.log" 2>&1 &
