#!/usr/bin/env bash
# .github/actions/kind/cluster.sh DIR ARCHIVE
#
# Brings a kind leg's cluster up before its test process starts, beside the leg's other set-up:
# .github/actions/kind/build starts it in the background right after the checkout, as the runner's
# user and outside the test fence, and a step of .github/actions/kind before the fence waits for
# it. It runs the pieces of scripts/e2e/lib/kind-sandbox.sh that need no test process, each timed
# by name: fetch (kind_sandbox_fetch into DIR/fetched), cluster (kind_sandbox_create, with its API
# server on a free port of 127.0.0.1 and its files in DIR), gvisor (kind_sandbox_install_gvisor),
# then agent-sandbox (kind_sandbox_install_agent_sandbox) beside image-import
# (kind_sandbox_import_image of ARCHIVE by the manifest digest in ARCHIVE.digest). The import
# starts after gvisor, which restarts the node's containerd, and after DIR/image-downloaded
# exists: the step after the image's download and the join of its parts writes that file once
# ARCHIVE is whole.
#
# What it leaves in DIR is what packages/daemon/internal/kindtest's Start adopts where
# LEGION_TEST_KIND_PREPARED names DIR: the cluster's name in the file name, its API server's port
# in port, the image the import put on the node (kind.local/legion-worker@<digest>) in image, and
# one `<piece> <seconds>` line in pieces for each piece, written when the piece passes. Each line
# a piece prints goes to standard output behind the piece's name. It exits 0 when every piece
# passed; the step that starts it writes its status to DIR/status.
set -euo pipefail

[ $# -eq 2 ] || { echo "usage: cluster.sh DIR ARCHIVE" >&2; exit 2; }
dir=$1 archive=$2
note() { printf '   %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
# shellcheck source=scripts/e2e/lib/kind-sandbox.sh
. "$(dirname "$0")/../../../scripts/e2e/lib/kind-sandbox.sh"

# piece NAME COMMAND... runs COMMAND as the piece NAME, each line it prints behind NAME, and adds
# the piece's time to DIR/pieces when it passes. COMMAND runs in a subshell of the pipeline, so
# the state the library's functions keep in its variables is set here first, for every piece.
piece() {
  local name=$1 started
  shift
  started=$(date +%s.%N)
  "$@" 2>&1 | sed -u "s/^/$name: /"
  awk -v piece="$name" -v started="$started" -v ended="$(date +%s.%N)" \
    'BEGIN { printf "%s %.1f\n", piece, ended - started }' >>"$dir/pieces"
}

name=legion-rig-setup
port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
mkdir -p "$dir"
echo "$name" >"$dir/name"
echo "$port" >"$dir/port"
kind_sandbox_use "$name" "$dir"
kind_bin=$dir/fetched/kind

piece fetch kind_sandbox_fetch "$dir/fetched"
piece cluster kind_sandbox_create "$name" "$dir" "$port"
piece gvisor kind_sandbox_install_gvisor "$dir/fetched" "$dir"
piece agent-sandbox kind_sandbox_install_agent_sandbox &
sandbox=$!

# The download and the join of its parts are steps of ci.yaml with bounds of their own, 10 and 3
# minutes, which start after this script; 15 minutes from here bound a wait whose file no step
# will write. agent-sandbox runs in the background meanwhile: once it has ended, its status is
# read, and a failure ends the wait.
waited=$SECONDS
sandbox_status=
until [ -e "$dir/image-downloaded" ]; do
  if [ -z "$sandbox_status" ] && ! kill -0 "$sandbox" 2>/dev/null; then
    sandbox_status=0
    wait "$sandbox" || sandbox_status=$?
    [ "$sandbox_status" = 0 ] || fail "agent-sandbox exited $sandbox_status before $dir/image-downloaded was written"
  fi
  [ $((SECONDS - waited)) -lt 900 ] || fail "no step wrote $dir/image-downloaded within 15 minutes of gvisor's end"
  sleep 1
done
note "waited $((SECONDS - waited)) s after gvisor for the worker image's download"
digest=$(<"$archive.digest")
piece image-import kind_sandbox_import_image "$archive" "$digest" kind.local/legion-worker
echo "kind.local/legion-worker@$digest" >"$dir/image"
[ -n "$sandbox_status" ] || wait "$sandbox"
