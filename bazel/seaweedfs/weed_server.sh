#!/usr/bin/env bash
# The SeaweedFS server of //bazel/seaweedfs:server (itest_service): one `weed server`, which runs a
# master, a volume server, a filer and the S3 gateway, on the ports svcinit assigned, on 127.0.0.1
# alone, from a new data directory in $TEST_TMPDIR. internal/tests3's one-collection.sh drives it
# through its master and filer and reads its log (tests3.Start, with the variables
# bazel/go/services.bzl's seaweedfs service gives the test).
#
# Its flags are those of the server tests3 starts for itself (startServer in
# packages/envoy/internal/tests3/seaweedfs.go), which were the SeaweedFS image's: that image's
# entrypoint added -volume.max=0 -master.volumePreallocate -master.volumeSizeLimitMB=1024 to every
# `server` it ran, and -master.raftHashicorp -master.raftBootstrap make a one-node master its own
# leader within a second rather than about 19 s
# (.github/ci-notes/dispatch-browser.md, "The file store the shard job starts, and the flags it
# needs"). The filer's and the S3 gateway's unix sockets go in svcinit's short socket directory,
# not weed's default /tmp/seaweedfs-<name>-<port>.sock, so no run leaves one behind.
#
# Usage: WEED=<runfiles path of weed> LOG=<file> SOCKETS=<directory> FILER_COLLECTION=<name> \
#     weed_server.sh <flag>...
#   Each flag goes on weed server's command line after the settings above: the itest_service
#   passes one for each port, each gRPC port among them, since weed's default gRPC port, the HTTP
#   port plus 10000, can pass 65535 for a port svcinit assigns. The log of the server, which
#   one-collection.sh reads, is the file LOG names, and the runfiles are $RUNFILES_DIR's, which
#   svcinit sets, else $TEST_SRCDIR's. FILER_COLLECTION is the server's -filer.collection, the
#   collection its filer writes its own files into (bazel/seaweedfs/collection.bzl).
#
# With TEST_UNDECLARED_OUTPUTS_DIR set, tools/testservices/seaweedready appends this start's
# process-start and process-ready parts to services-start.jsonl. The handoff beside the data
# directory holds this script's pid (weed takes it over at exec), the beginning of preparation
# and the exec boundary.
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

# The data of an earlier start (svcinit restarts a service under ibazel) is replaced: the master's
# one-node raft bootstraps only an empty directory. Its timing handoff and readiness marker go
# too, so the new process gets its own pair, even on the same ports.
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
