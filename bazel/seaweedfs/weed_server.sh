#!/usr/bin/env bash


set -euo pipefail

: "${WEED:?weed_server.sh: WEED names no runfiles path of weed}"
: "${LOG:?weed_server.sh: LOG names no file for the log of the server}"
: "${SOCKETS:?weed_server.sh: SOCKETS names no directory for the unix sockets of the server}"
: "${FILER_COLLECTION:?weed_server.sh: FILER_COLLECTION names no collection for the filer to write its own files into}"
: "${TEST_TMPDIR:?weed_server.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}"
runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:-}}
if [ -z "$runfiles" ]; then
  echo "weed_server.sh: neither RUNFILES_DIR nor TEST_SRCDIR is set, so weed is not found" >&2
  exit 2
fi
data=$TEST_TMPDIR/seaweedfs
began=${EPOCHREALTIME/[.,]/}

rm -rf -- "$data" "$data.started" "$data.timed" "$data.timing-error"
mkdir -p -- "$data"
if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  started=${EPOCHREALTIME/[.,]/}
  printf '%s %s %s\n' "$$" "$began" "$started" >"$data.started"
fi
exec "$runfiles/$WEED" server -dir="$data" -ip=127.0.0.1 -s3 \
  -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 \
  -master.raftHashicorp -master.raftBootstrap -filer.collection="$FILER_COLLECTION" \
  -filer.localSocket="$SOCKETS/seaweedfs-filer.sock" -s3.localSocket="$SOCKETS/seaweedfs-s3.sock" \
  "$@" >>"$LOG" 2>&1
